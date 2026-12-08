package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"time"
)

var ErrCoveragePlanRevisionConflict = errors.New("覆盖计划版本已变化，请读取最新计划后再提交")

type CoveragePlanCell struct {
	ID     string             `json:"id"`
	Target VerificationTarget `json:"target"`
}

// Plans are append-only, inferred graph facts without evidence. They survive
// archive/restore, but never count as execution or reset no-progress protection.
type CoveragePlan struct {
	SchemaVersion  int                `json:"schema_version"`
	Revision       int64              `json:"revision"`
	PreviousNodeID int64              `json:"previous_node_id,omitempty"`
	Cells          []CoveragePlanCell `json:"cells"`
	ChangeReason   string             `json:"change_reason"`
	RemovedIDs     []string           `json:"removed_ids,omitempty"`
	NodeID         int64              `json:"node_id"`
	NodeState      string             `json:"node_state"`
}

type CoveragePlanUpdate struct {
	Add              []VerificationTarget `json:"add"`
	Remove           []string             `json:"remove"`
	ExpectedRevision int64                `json:"expected_revision"`
	ChangeReason     string               `json:"change_reason"`
}

type CoverageCase struct {
	CoveragePlanCell
	Planned bool                `json:"planned"`
	State   string              `json:"state"`
	Record  *VerificationRecord `json:"record,omitempty"`
}

type CoverageReconciliation struct {
	PlanDeclared       bool           `json:"plan_declared"`
	PlanRevision       int64          `json:"plan_revision"`
	PlanNodeID         int64          `json:"plan_node_id,omitempty"`
	PlanChangeReason   string         `json:"plan_change_reason,omitempty"`
	RemovedInRevision  int            `json:"removed_in_revision"`
	Planned            int            `json:"planned"`
	WithRecords        int            `json:"with_records"`
	Verified           int            `json:"verified"`
	Gaps               int            `json:"gaps"`
	Recorded           int            `json:"recorded"`
	UnplannedRecorded  int            `json:"unplanned_recorded"`
	States             map[string]int `json:"states"`
	PlanSatisfied      bool           `json:"plan_satisfied"`
	UnrecordedCases    string         `json:"unrecorded_cases"`
	Scope              string         `json:"scope"`
	Cases              []CoverageCase `json:"cases,omitempty"`
	HasMore            bool           `json:"has_more"`
	NextOffset         int            `json:"next_offset,omitempty"`
	FollowupCandidates []CoverageCase `json:"followup_candidates,omitempty"`
}

type coverageReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readCoveragePlan(ctx context.Context, reader coverageReader, expID int64) (*CoveragePlan, error) {
	var id int64
	var raw []byte
	var state string
	err := reader.QueryRowContext(ctx, `SELECT id,payload,state FROM exploration_nodes
		WHERE exploration_id=$1 AND kind='fact' AND payload ? 'coverage_plan' ORDER BY id DESC LIMIT 1`, expID).Scan(&id, &raw, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var payload struct {
		Plan *CoveragePlan `json:"coverage_plan"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	p := payload.Plan
	if p == nil || p.SchemaVersion != 1 || p.Revision < 1 {
		return nil, fmt.Errorf("覆盖计划格式异常，未覆盖原计划")
	}
	p.NodeID, p.NodeState = id, state
	return p, nil
}

// UpdateCoveragePlan changes only the declared denominator. It neither sends
// requests nor creates verification evidence, findings, scope or active intents.
func (s *ExplorationStore) UpdateCoveragePlan(ctx context.Context, in CoveragePlanUpdate, origin string) (*CoveragePlan, bool, error) {
	in.ChangeReason = verificationText(in.ChangeReason)
	if len(in.Add)+len(in.Remove) == 0 || len(in.Add) > 64 || len(in.Remove) > 64 || in.ExpectedRevision < 0 || in.ChangeReason == "" || len(in.ChangeReason) > 2048 {
		return nil, false, fmt.Errorf("计划每次需1至64项新增或移除（各最多64），非负修订号及简短change_reason")
	}
	adds := map[string]CoveragePlanCell{}
	for _, target := range in.Add {
		target, id, err := NormalizeVerificationTarget(target)
		if err != nil {
			return nil, false, err
		}
		adds[id] = CoveragePlanCell{ID: id, Target: target}
	}
	removed := map[string]bool{}
	for _, id := range in.Remove {
		if _, ok := adds[id]; ok {
			return nil, false, fmt.Errorf("不能同时新增和移除同一格")
		}
		if len(id) != 68 || id[:4] != "vfy_" {
			return nil, false, fmt.Errorf("移除需使用计划中的稳定验证id")
		}
		removed[id] = true
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := s.lockPlannerTask(tx); err != nil {
		return nil, false, err
	}
	var expID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM explorations WHERE id=$1 FOR UPDATE`, s.expID).Scan(&expID); err != nil {
		return nil, false, err
	}
	previous, err := readCoveragePlan(ctx, tx, s.expID)
	if err != nil {
		return nil, false, err
	}
	cells := map[string]CoveragePlanCell{}
	plan := &CoveragePlan{SchemaVersion: 1, Revision: 1, Cells: []CoveragePlanCell{}, ChangeReason: in.ChangeReason, NodeState: "confirmed"}
	if previous != nil {
		plan.Revision, plan.PreviousNodeID = previous.Revision+1, previous.NodeID
		for _, cell := range previous.Cells {
			cells[cell.ID] = cell
		}
	}
	for id, cell := range adds {
		cells[id] = cell
	}
	for id := range removed {
		if _, exists := cells[id]; exists {
			plan.RemovedIDs = append(plan.RemovedIDs, id)
		} else {
			alreadyRemoved := false
			if previous != nil {
				for _, oldID := range previous.RemovedIDs {
					alreadyRemoved = alreadyRemoved || oldID == id
				}
			}
			if !alreadyRemoved {
				return nil, false, fmt.Errorf("移除的验证格不在本任务当前计划中：%s", id)
			}
		}
		delete(cells, id)
	}
	for _, cell := range cells {
		plan.Cells = append(plan.Cells, cell)
	}
	sort.Slice(plan.Cells, func(i, j int) bool { return plan.Cells[i].ID < plan.Cells[j].ID })
	sort.Strings(plan.RemovedIDs)
	if previous != nil && previous.NodeState != "dismissed" && reflect.DeepEqual(previous.Cells, plan.Cells) {
		return previous, false, tx.Commit()
	}
	if (previous == nil && in.ExpectedRevision != 0) || (previous != nil && in.ExpectedRevision != previous.Revision) {
		return nil, false, ErrCoveragePlanRevisionConflict
	}
	payload, err := json.Marshal(map[string]any{"summary": fmt.Sprintf("覆盖计划修订%d：%d格", plan.Revision, len(plan.Cells)), "confidence": "inferred", "coverage_plan": plan})
	if err != nil {
		return nil, false, err
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO exploration_nodes(exploration_id,kind,payload,priority,state,origin)
		VALUES($1,'fact',$2,5,'confirmed',$3) RETURNING id`, s.expID, string(payload), utf8Clean(origin)).Scan(&plan.NodeID); err != nil {
		return nil, false, err
	}
	return plan, true, tx.Commit()
}

// ReconcileCoverage reads one snapshot. Its bounded candidates come from ALL
// current planned/recorded cases, not the newest overview page. Offset pages are
// stable within a snapshot; callers should restart paging after plan/result edits.
func (s *ExplorationStore) ReconcileCoverage(ctx context.Context, offset, limit int) (*CoverageReconciliation, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := reconcileCoverage(ctx, tx, s.expID, offset, limit)
	if err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

func reconcileCoverage(ctx context.Context, reader coverageReader, expID int64, offset, limit int) (*CoverageReconciliation, error) {
	plan, err := readCoveragePlan(ctx, reader, expID)
	if err != nil {
		return nil, err
	}
	q := &CoverageReconciliation{States: map[string]int{}, UnrecordedCases: "unknown", Scope: "declared_plan_only; unplanned_and_undiscovered_conditions_unknown"}
	cases := map[string]CoverageCase{}
	if plan != nil {
		q.PlanRevision, q.PlanNodeID = plan.Revision, plan.NodeID
		q.PlanDeclared = plan.NodeState != "dismissed"
		q.PlanChangeReason, q.RemovedInRevision = plan.ChangeReason, len(plan.RemovedIDs)
		if q.PlanDeclared {
			for _, cell := range plan.Cells {
				cases[cell.ID] = CoverageCase{CoveragePlanCell: cell, Planned: true, State: VerificationNotTested}
			}
		}
	}
	rows, err := reader.QueryContext(ctx, `SELECT id,payload,created_at,node_state FROM `+verificationLatestSQL+` WHERE node_state<>'dismissed'`, expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw []byte
		var created time.Time
		var state string
		if err := rows.Scan(&id, &raw, &created, &state); err != nil {
			return nil, err
		}
		r, err := decodeVerification(id, raw, created, state)
		if err != nil {
			return nil, err
		}
		cell := cases[r.ID]
		cell.ID, cell.Target, cell.State, cell.Record = r.ID, r.Target, r.State, r
		cases[r.ID] = cell
		q.Recorded++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	all := make([]CoverageCase, 0, len(cases))
	for _, cell := range cases {
		if cell.Planned {
			q.Planned++
			q.States[cell.State]++
			if cell.Record != nil {
				q.WithRecords++
			}
			if cell.State == VerificationConfirmed || cell.State == VerificationNegative {
				q.Verified++
			} else {
				q.Gaps++
			}
		} else {
			q.UnplannedRecorded++
		}
		all = append(all, cell)
	}
	q.PlanSatisfied = q.PlanDeclared && q.Planned > 0 && q.Gaps == 0
	// Untested conditions first, then oldest unresolved observations. A recent
	// stream of completed records cannot hide an older gap from this selection.
	rank := func(c CoverageCase) int {
		if c.State == VerificationNotTested {
			return 0
		}
		if c.State != VerificationConfirmed && c.State != VerificationNegative {
			return 1
		}
		return 2
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		var ai, bi int64
		if a.Record != nil {
			ai = a.Record.NodeID
		}
		if b.Record != nil {
			bi = b.Record.NodeID
		}
		if ai != bi {
			return ai < bi
		}
		return a.ID < b.ID
	})
	for _, cell := range all {
		if rank(cell) < 2 && len(q.FollowupCandidates) < 6 {
			q.FollowupCandidates = append(q.FollowupCandidates, cell)
		}
	}
	if limit > 0 {
		limit = min(limit, 50)
		offset = max(0, offset)
		if offset >= len(all) {
			return q, nil
		}
		end := offset + min(len(all)-offset, limit)
		if offset < len(all) {
			q.Cases = all[offset:end]
		}
		q.HasMore = end < len(all)
		if q.HasMore {
			q.NextOffset = end
		}
	}
	return q, nil
}
