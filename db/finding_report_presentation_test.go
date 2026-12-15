package db

import (
	"context"
	"testing"
)

func TestFindingReportPresentation(t *testing.T) {
	d, task := qualityFixture(t)
	add := func(name string) int64 {
		t.Helper()
		id, err := d.AddFinding(task.ID, 0, "fixture", name, "low", name, "", "fixture", nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	blank := add("空正文")
	placeholder := add("历史模板")
	authored := add("已补充的报告")
	body := FindingRecoveryPlaceholder(placeholder, 0)
	qualityExec(t, d, `UPDATE findings SET report=$2,report_evidence_version=0 WHERE id=$1`, placeholder, body)
	qualityExec(t, d, `UPDATE findings SET report=$2,report_evidence_version=0 WHERE id=$1`, authored, FindingRecoveryPlaceholder(authored, 0)+"\n人工补充材料。")
	for _, tc := range []struct {
		id   int64
		want bool
	}{{blank, true}, {placeholder, true}, {authored, false}} {
		f, err := d.GetFinding(tc.id)
		if err != nil || f == nil || FindingNeedsReportDraft(f) != tc.want {
			t.Fatalf("draft classification for %d: %v, %v", tc.id, f, err)
		}
		var fromSQL bool
		if err := d.QueryRow(`SELECT `+findingReportDraftSQL+` FROM findings f WHERE id=$1`, tc.id).Scan(&fromSQL); err != nil || fromSQL != tc.want {
			t.Fatalf("SQL classification for %d: %v, %v", tc.id, fromSQL, err)
		}
	}

	qualityExec(t, d, `INSERT INTO finding_retests(finding_id,status,verdict,summary,evidence,snapshot,created_at,finished_at)
	VALUES ($1,'completed','fixed','source text','saved fixture','{}','2026-12-01','2026-12-02'),
	       ($1,'completed','inconclusive','','','{}','2026-12-03','2026-12-04'),
	       ($1,'failed','','','','{}','2026-12-05','2026-12-06'),
	       ($2,'completed','reproduced','','','{}','2026-12-01','2026-12-03')`, placeholder, authored)
	f := &DBFinding{ID: placeholder}
	g := &DBFinding{ID: blank}
	if err := d.LoadFindingObservations(context.Background(), []*DBFinding{f, g}); err != nil {
		t.Fatal(err)
	}
	if len(f.Observations) != 2 || f.Observations[0].Verdict != "inconclusive" ||
		f.Observations[0].HasEvidence || f.Observations[1].Verdict != "fixed" ||
		!f.Observations[1].HasEvidence || len(g.Observations) != 0 {
		t.Fatalf("observations were lost, out of order, or mixed across findings: %+v %+v", f.Observations, g.Observations)
	}
}
