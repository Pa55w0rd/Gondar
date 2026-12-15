package db

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// TaskQuality is a read-only delivery snapshot, not a score or a completion rule.
// Its denominator is this task's recorded goals/findings, never all possible tests.
type TaskQuality struct {
	TaskID               string                  `json:"task_id"`
	GeneratedAt          time.Time               `json:"generated_at"`
	Goals                TaskQualityGoals        `json:"goals"`
	Findings             TaskQualityFindings     `json:"findings"`
	Reviews              TaskQualityReviews      `json:"reviews"`
	Resources            TaskQualityResources    `json:"resources"`
	VerificationCoverage *CoverageReconciliation `json:"verification_coverage,omitempty"`
	BlockerTotal         int64                   `json:"blocker_total"`
	Blockers             []TaskQualityBlocker    `json:"blockers"`
}

type TaskQualityGoals struct {
	Total        int64 `json:"total"`
	WithEvidence int64 `json:"with_evidence"`
	Unproven     int64 `json:"unproven"`
}

type TaskQualityFindings struct {
	Total           int64 `json:"total"`
	Active          int64 `json:"active"`
	Excluded        int64 `json:"excluded"`
	MissingEvidence int64 `json:"missing_evidence"`
	MissingReport   int64 `json:"missing_report"`
	StaleReport     int64 `json:"stale_report"`
}

type TaskQualityReviews struct {
	Confirmed    int64 `json:"confirmed"`
	Insufficient int64 `json:"insufficient"`
	Conflicting  int64 `json:"conflicting"`
	Error        int64 `json:"error"`
	Pending      int64 `json:"pending"`
	Stale        int64 `json:"stale"`
}

type TaskQualityResources struct {
	Total     int64 `json:"total"`
	Planned   int64 `json:"planned"`
	Uncleaned int64 `json:"uncleaned"`
	Cleaned   int64 `json:"cleaned"`
}

type TaskQualityBlocker struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Summary string `json:"summary"`
}

// Preserve the established direct-source evidence contract while rejecting
// unrelated, removed or dismissed proof. This does not change completion policy.
const taskQualityGoalProofSQL = provenGoalSQL + ` AND EXISTS (
 SELECT 1 FROM exploration_nodes proof JOIN exploration_edges edge
 ON edge.src_id=proof.id AND edge.dst_id=g.id AND edge.rel='proves'
 AND edge.exploration_id=g.exploration_id
 WHERE (proof.exploration_id=g.exploration_id OR EXISTS (
 SELECT 1 FROM tasks owner JOIN task_relations relation ON relation.task_id=owner.id
 JOIN tasks source ON source.id=relation.source_task_id AND source.deleted_at IS NULL
 WHERE owner.exploration_id=g.exploration_id AND owner.deleted_at IS NULL
 AND source.exploration_id=proof.exploration_id)) AND proof.kind IN ('fact','finding')
 AND proof.state<>'dismissed' AND proof.id::text=g.payload->>'proof_evidence_id')`

// Reuse the report review's exact snapshot identity. Triage is independent of
// evidence review: supported maps to confirmed here; unavailable maps to error.
const taskQualityFindingsSQL = `WITH source AS MATERIALIZED (
 SELECT f.id,
 f.status IN ('false_positive','ignored','duplicate','risk_accepted') AS excluded,
 ` + findingReportDraftSQL + ` AS missing_report,
 NOT ` + findingReportDraftSQL + ` AND f.report_evidence_version<>f.evidence_version AS stale_report,
 btrim(f.evidence,E' \t\n\r')='' AND NOT EXISTS (
  SELECT 1 FROM finding_traffic_bindings binding WHERE binding.finding_id=f.id)
 AND NOT EXISTS (SELECT 1 FROM task_artifacts artifact
  WHERE artifact.finding_id=f.id AND artifact.task_id=f.task_id::text) AS missing_evidence,
 f.report_review IS NOT NULL AS has_review, (` + reportReviewCurrentSQL + `) AS review,
 f.report_recovery_error AS recovery_error
 FROM findings f WHERE f.task_id=$1
), quality_findings AS (
 SELECT *,CASE
 WHEN recovery_error<>'' THEN 'error'
 WHEN review->>'state'='supported' THEN 'confirmed'
 WHEN review->>'state'='insufficient' THEN 'insufficient'
 WHEN review->>'state'='conflicting' THEN 'conflicting'
 WHEN review IS NOT NULL THEN 'error'
 WHEN has_review THEN 'stale' ELSE 'pending' END AS review_state
 FROM source
) `

// TaskQuality reads one consistent PG snapshot, including exact totals while
// returning at most twenty short gap/blocker examples. It performs no writes.
func (d *DB) TaskQuality(ctx context.Context, taskID int64) (*TaskQuality, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := &TaskQuality{TaskID: strconv.FormatInt(taskID, 10), Blockers: []TaskQualityBlocker{}}
	var expID int64
	err = tx.QueryRowContext(ctx, `SELECT exploration_id,now() FROM tasks
 WHERE id=$1 AND deleted_at IS NULL AND archived_at IS NULL`, taskID).Scan(&expID, &q.GeneratedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	q.VerificationCoverage, err = reconcileCoverage(ctx, tx, expID, 0, 0)
	if err != nil {
		return nil, err
	}
	q.VerificationCoverage.FollowupCandidates = nil // delivery needs totals; detailed evidence is read on demand
	err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE has_evidence),
 count(*) FILTER(WHERE NOT has_evidence) FROM (
 SELECT (`+taskQualityGoalProofSQL+`) AS has_evidence FROM exploration_nodes g
 WHERE g.exploration_id=$1 AND g.kind='goal') goals`, expID).
		Scan(&q.Goals.Total, &q.Goals.WithEvidence, &q.Goals.Unproven)
	if err != nil {
		return nil, err
	}
	err = tx.QueryRowContext(ctx, taskQualityFindingsSQL+`SELECT count(*),
 count(*) FILTER(WHERE NOT excluded),count(*) FILTER(WHERE excluded),
 count(*) FILTER(WHERE NOT excluded AND missing_evidence),
 count(*) FILTER(WHERE NOT excluded AND missing_report),
 count(*) FILTER(WHERE NOT excluded AND NOT missing_report AND stale_report),
 count(*) FILTER(WHERE NOT excluded AND review_state='confirmed'),
 count(*) FILTER(WHERE NOT excluded AND review_state='insufficient'),
 count(*) FILTER(WHERE NOT excluded AND review_state='conflicting'),
 count(*) FILTER(WHERE NOT excluded AND review_state='error'),
 count(*) FILTER(WHERE NOT excluded AND review_state='pending'),
 count(*) FILTER(WHERE NOT excluded AND review_state='stale') FROM quality_findings`, taskID).
		Scan(&q.Findings.Total, &q.Findings.Active, &q.Findings.Excluded,
			&q.Findings.MissingEvidence, &q.Findings.MissingReport, &q.Findings.StaleReport,
			&q.Reviews.Confirmed, &q.Reviews.Insufficient, &q.Reviews.Conflicting,
			&q.Reviews.Error, &q.Reviews.Pending, &q.Reviews.Stale)
	if err != nil {
		return nil, err
	}
	err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE state='planned'),
 count(*) FILTER(WHERE state NOT IN ('planned','cleaned')),count(*) FILTER(WHERE state='cleaned')
 FROM task_resources WHERE task_id=$1`, taskID).
		Scan(&q.Resources.Total, &q.Resources.Planned, &q.Resources.Uncleaned, &q.Resources.Cleaned)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, taskQualityFindingsSQL+`, latest_verifications AS (
 SELECT DISTINCT ON (payload->'verification'->>'id') id,payload,state
 FROM exploration_nodes WHERE exploration_id=$2 AND kind='fact'
 AND payload->'verification'->>'id' IS NOT NULL
 ORDER BY payload->'verification'->>'id',id DESC
), last_control AS (
 SELECT metadata FROM activity WHERE exploration_id=$2 AND worker='system' AND kind='text'
 AND (metadata ? 'planner_wait' OR metadata ? 'human_resume' OR metadata ? 'human_continue'
 OR metadata ? 'continuous_pause' OR metadata ? 'runtime_failure') ORDER BY id DESC LIMIT 1
), issues AS (
 SELECT 0 AS priority,'intent' AS kind,id,
 concat_ws('；',NULLIF(payload->>'summary',''),NULLIF(blocked_reason,'')) AS summary
 FROM exploration_nodes WHERE exploration_id=$2 AND kind='intent'
 AND (state IN ('blocked','exhausted') OR payload->'_execution'->>'uncertain'='true')
 UNION ALL
 SELECT 0,'verification',id,concat_ws('；',payload->'verification'->>'summary',
 NULLIF(payload->'verification'->>'blocker',''),
 NULLIF((payload->'verification'->'missing_prerequisites')::text,'[]'))
 FROM latest_verifications WHERE state<>'dismissed'
 AND payload->'verification'->>'state' IN ('blocked','missing_prerequisite','inconclusive')
 UNION ALL
 SELECT 0,'wait',$1,metadata->'planner_wait'->>'reason' FROM last_control
 WHERE COALESCE(metadata->'planner_wait'->>'reason','')<>''
 UNION ALL
 SELECT 1,'resource',id,concat_ws('；',name,'状态：'||state,NULLIF(note,''),'清理计划：'||cleanup)
 FROM task_resources WHERE task_id=$1 AND state NOT IN ('planned','cleaned')
 UNION ALL
 SELECT 2,'finding',id,concat_ws('；',
 CASE WHEN missing_evidence THEN '缺少已登记证据或关联原件' END,
 CASE WHEN missing_report THEN '详细报告尚未生成'
  WHEN stale_report THEN '报告未覆盖当前证据版本' END,
 CASE review_state WHEN 'insufficient' THEN '复核：材料不足'
 WHEN 'conflicting' THEN '复核：证据冲突' WHEN 'error' THEN '复核出错或不可用'
 WHEN 'pending' THEN '尚无当前证据版本的AI复核' WHEN 'stale' THEN '已有复核已过期' END,
 CASE WHEN review_state IN ('insufficient','conflicting','error') THEN NULLIF(review->>'reason','') END,
 NULLIF(recovery_error,'')) FROM quality_findings WHERE NOT excluded
 AND (missing_evidence OR missing_report OR stale_report OR review_state<>'confirmed')
 UNION ALL
 SELECT 3,'goal',g.id,concat_ws('；',NULLIF(g.payload->>'text',''),
 '尚无有效证明引用',NULLIF(g.payload->>'unverified_reason',''))
 FROM exploration_nodes g WHERE g.exploration_id=$2 AND g.kind='goal'
 AND NOT (`+taskQualityGoalProofSQL+`)
)
SELECT count(*) OVER(),kind,id::text,left(COALESCE(NULLIF(summary,''),'尚未记录具体原因'),500)
FROM issues ORDER BY priority,issues.id,kind LIMIT 20`, taskID, expID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var item TaskQualityBlocker
		if err := rows.Scan(&q.BlockerTotal, &item.Kind, &item.ID, &item.Summary); err != nil {
			rows.Close()
			return nil, err
		}
		q.Blockers = append(q.Blockers, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return q, nil
}
