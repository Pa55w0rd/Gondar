package report

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"gondar/db"
)

func TestFindingDeliveryPreservesOriginalIdentityAndVersions(t *testing.T) {
	taskID := int64(23)
	f := &db.DBFinding{ID: 14, TaskID: &taskID, Name: "合成记录", Report: "原报告保持", Evidence: "原件保持", EvidenceVersion: 3, ReportEvidenceVersion: 2, AssetIDs: []int64{8, 9}}
	for _, body := range []string{SingleFindingMarkdown(f, time.Unix(0, 0)), FindingsMarkdown([]*db.DBFinding{f}, time.Unix(0, 0))} {
		for _, want := range []string{"原报告编号:#14", "原任务编号:#23", "当前证据版本:3 · 报告依据版本:2", "证据已更新", "原报告保持", "原件保持", "影响资产:资产 #8、资产 #9"} {
			if !strings.Contains(body, want) {
				t.Fatalf("delivery lost %q", want)
			}
		}
	}
	for _, doc := range []*Docx{BuildFindingDocx(FindingDocxInput{Finding: f}), BuildTaskDocx(TaskDocxInput{Findings: []*db.DBFinding{f}})} {
		body := findingDeliveryDocXML(t, doc)
		if strings.Contains(body, "全程流量经记录代理留痕") || strings.Contains(body, "结合业务影响人工校准") {
			t.Fatal("delivery asserted unrecorded methodology or manual scoring")
		}
		for _, want := range []string{"原报告编号:#14", "原任务编号:#23", "报告依据版本:2", "证据已更新"} {
			if !strings.Contains(body, want) {
				t.Fatalf("Word delivery lost %q", want)
			}
		}
		if strings.Count(body, "影响资产:") != 1 {
			t.Fatal("Word must list the finding's assets once")
		}
	}
}

func findingDeliveryDocXML(t *testing.T, doc *Docx) string {
	t.Helper()
	var out bytes.Buffer
	if err := doc.Encode(&out); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil {
		t.Fatal(err)
	}
	file, err := archive.Open("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	raw, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestFindingDeliveryMissingReportDoesNotClaimBoundVersion(t *testing.T) {
	f := &db.DBFinding{ID: 1, EvidenceVersion: 0, ReportEvidenceVersion: 0}
	body := SingleFindingMarkdown(f, time.Unix(0, 0))
	if !strings.Contains(body, "报告依据版本:未绑定") || !strings.Contains(body, "尚无详细报告") {
		t.Fatal("empty legacy report claimed a version or complete delivery")
	}
	if f.Report != "" {
		t.Fatal("rendering changed stored report")
	}
}

func TestFindingMarkdownDeliveryUsesKnownAssetNames(t *testing.T) {
	f := &db.DBFinding{ID: 14, AssetIDs: []int64{8, 9}}
	names := map[int64]string{8: "标记[合成].test\n报告范围", 99: "未关联合成资产.test"}
	now := time.Unix(0, 0)
	for _, body := range []string{
		SingleFindingMarkdown(f, now, names),
		FindingsMarkdown([]*db.DBFinding{f}, now, names),
		Markdown(Input{Deliveries: []*db.DBFinding{f}, AssetNames: names}),
	} {
		if !strings.Contains(body, `影响资产:标记\[合成\].test 报告范围（资产 #8）、资产 #9`) || strings.Contains(body, names[99]) {
			t.Errorf("asset display lost association or literal label: %s", body)
		}
	}
}

func TestUnboundFindingReportDoesNotClaimEvidenceChanged(t *testing.T) {
	f := &db.DBFinding{
		ID: 14, Report: "合成旧报告", EvidenceVersion: 2, ReportEvidenceVersion: -1,
		TrafficBindings: []db.FindingTrafficBinding{{ID: 3}},
	}
	for _, body := range []string{
		SingleFindingMarkdown(f, time.Unix(0, 0)),
		findingDeliveryDocXML(t, BuildFindingDocx(FindingDocxInput{Finding: f})),
	} {
		if !strings.Contains(body, "未绑定证据版本") || strings.Contains(body, "证据已变更") {
			t.Error("unbound report should not claim that evidence has changed")
		}
	}
}

func TestTaskMarkdownDeliveryStates(t *testing.T) {
	taskID := int64(23)
	for _, tc := range []struct {
		name      string
		report    string
		current   int64
		basis     int64
		wantBasis string
		wantState string
	}{
		{name: "missing", report: " \t", wantBasis: "未绑定", wantState: "尚无详细报告"},
		{name: "unbound", report: "合成旧报告", current: 2, basis: -1, wantBasis: "未绑定", wantState: "未绑定证据版本"},
		{name: "stale", report: "合成报告", current: 2, basis: 1, wantBasis: "1", wantState: "证据已更新"},
		{name: "bound zero", report: "合成报告", current: 0, basis: 0, wantBasis: "0", wantState: "详细报告已交付"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &db.DBFinding{ID: 14, TaskID: &taskID, Report: tc.report, EvidenceVersion: tc.current, ReportEvidenceVersion: tc.basis}
			body := Markdown(Input{Deliveries: []*db.DBFinding{f}})
			for _, want := range []string{"原任务编号:#23", "报告依据版本:" + tc.wantBasis, tc.wantState} {
				if !strings.Contains(body, want) {
					t.Errorf("delivery omitted %q: %s", want, body)
				}
			}
			if tc.name != "bound zero" && strings.Contains(body, "详细报告已交付") {
				t.Error("delivery claimed the report was current")
			}
		})
	}
}

func TestFindingWordExplainsMissingReviewAndRetest(t *testing.T) {
	f := &db.DBFinding{ID: 14, Status: db.FindingPending}
	body := findingDeliveryDocXML(t, BuildFindingDocx(FindingDocxInput{Finding: f}))
	if !strings.Contains(body, "尚无登记复测") || !strings.Contains(body, "尚无 AI 复核记录") || strings.Contains(body, "现有结论及缺口见已有证据复核") {
		t.Fatal("Word references missing review instead of reporting its absence")
	}
}

func TestTaskWordAppendixReportsScopedTotalBeyondPreview(t *testing.T) {
	body := findingDeliveryDocXML(t, BuildTaskDocx(TaskDocxInput{
		AssetCounts: map[string]int{"ip": 3}, AppendixAssets: map[string][]string{"ip": {"192.0.2.1"}},
	}))
	for _, want := range []string{"(共 3)", "192.0.2.1", "其余 2 条略"} {
		if !strings.Contains(body, want) {
			t.Errorf("Word appendix omitted %q", want)
		}
	}
}
