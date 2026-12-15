package db

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	recoveryIntro   = "## 已有材料\n\n本报告以已保存的发现 #"
	recoveryVersion = " 和证据版本 "
	recoveryEnding  = " 为基础。登记摘要、原始证据及本次复核结果随报告展示。"
)

func FindingRecoveryPlaceholder(id, version int64) string {
	return fmt.Sprintf("%s%d%s%d%s", recoveryIntro, id, recoveryVersion, version, recoveryEnding)
}

func FindingNeedsReportDraft(f *DBFinding) bool {
	body := strings.Trim(f.Report, " \t\n\r")
	return body == "" || body == FindingRecoveryPlaceholder(f.ID, f.ReportEvidenceVersion)
}

// Same exact-body check as FindingNeedsReportDraft. Authored reports that
// extend the placeholder are kept.
const findingReportDraftSQL = `(` + reportRecoveryEmptySQL + ` OR btrim(f.report,E' \t\n\r')=concat(
 '` + recoveryIntro + `', f.id, '` + recoveryVersion + `', f.report_evidence_version, '` + recoveryEnding + `'))`

// FindingObservation is the report-facing portion of a completed historical
// retest. The source record retains its notes and evidence separately.
type FindingObservation struct {
	ID          int64     `json:"id,string"`
	Verdict     string    `json:"verdict"`
	RecordedAt  time.Time `json:"recorded_at"`
	HasEvidence bool      `json:"has_evidence"`
}

func (d *DB) LoadFindingObservations(ctx context.Context, findings []*DBFinding) error {
	if len(findings) == 0 {
		return nil
	}
	byID := make(map[int64]*DBFinding, len(findings))
	ids := make([]int64, 0, len(findings))
	for _, f := range findings {
		if _, ok := byID[f.ID]; !ok {
			ids = append(ids, f.ID)
		}
		byID[f.ID] = f
		f.Observations = nil
	}
	rows, err := d.QueryContext(ctx, `SELECT finding_id,id,verdict,COALESCE(finished_at,created_at),
 btrim(COALESCE(evidence,''), E' \t\n\r') <> ''
 FROM finding_retests WHERE finding_id=ANY($1::bigint[]) AND status='completed'
 AND verdict IN ('reproduced','fixed','inconclusive')
 ORDER BY finding_id,COALESCE(finished_at,created_at) DESC,id DESC`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var item FindingObservation
		if err := rows.Scan(&id, &item.ID, &item.Verdict, &item.RecordedAt, &item.HasEvidence); err != nil {
			return err
		}
		f := byID[id]
		f.Observations = append(f.Observations, item)
	}
	return rows.Err()
}
