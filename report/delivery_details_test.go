package report

import (
	"bytes"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"gondar/db"
)

func TestDeliveryScreenshotUsesFindingScopedResolver(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 4, 3))); err != nil {
		t.Fatal(err)
	}
	f := &db.DBFinding{ID: 71, DeliveryDetails: &db.FindingDeliveryDetails{Steps: []db.FindingDeliveryStep{{Title: "已有截图", ArtifactIDs: []string{"7", "8"}}}}}
	for _, locale := range []Locale{LocaleZhCN, LocaleZhTW, LocaleEnUS} {
		doc := BuildFindingDocx(FindingDocxInput{Locale: locale, Finding: f, DeliveryImage: func(findingID, artifactID int64) ([]byte, string, bool) {
			if findingID != 71 {
				t.Fatal("wrong finding identity")
			}
			if artifactID == 7 {
				return encoded.Bytes(), "已有截图原文", true
			}
			return nil, "", false
		}})
		xml := findingDeliveryDocXML(t, doc)
		if !strings.Contains(xml, "w:drawing") || !strings.Contains(xml, "已有截图原文") || !strings.Contains(xml, "8") || len(doc.images) != 1 {
			t.Fatal("missing screenshot or silent foreign-image fallback")
		}
	}
}

func TestStructuredDeliveryAcrossLayoutsPreservesSavedMaterial(t *testing.T) {
	taskID := int64(19)
	f := &db.DBFinding{ID: 71, TaskID: &taskID, Name: "原始标题", Summary: "原始摘要", Report: "# 原始报告\n保留修复建议", Evidence: "original bytes <tag>", EvidenceVersion: 5, ReportEvidenceVersion: 4,
		DeliveryDetails: &db.FindingDeliveryDetails{SchemaVersion: 1, EntryPoint: "已有入口", Prerequisites: []string{"登录身份为只读合成用户", "环境和输入范围不变"}, Provenance: "人工核对已有记录；未追加测试", Steps: []db.FindingDeliveryStep{{Title: "已有步骤", Expected: "完整验证条件", Observation: "实际观察π", Proves: "只支持已存结论", Request: "POST /saved HTTP/1.1\r\n\r\n```\n# literal", Response: "HTTP/1.1 200 OK\r\n\r\n原文", BindingIDs: []string{"42", "43"}}}},
		TrafficBindings: []db.FindingTrafficBinding{{ID: 42, Snapshot: db.TrafficEvidenceSnapshot{ID: "fixture-snapshot", Method: "POST", URL: "https://example.test/saved", ReqHead: "POST /saved HTTP/1.1", RespHead: "HTTP/1.1 200 OK"}}},
		ReportReview:    &db.FindingReportReview{State: "insufficient", Reason: "保留缺口原因", References: []string{"original-ref"}},
		Observations:    []db.FindingObservation{{ID: 625, Verdict: "reproduced", RecordedAt: time.Unix(1, 0), HasEvidence: true}},
	}
	for _, body := range []string{SingleFindingMarkdown(f, time.Time{}), FindingsMarkdown([]*db.DBFinding{f}, time.Time{}), Markdown(Input{Deliveries: []*db.DBFinding{f}})} {
		for _, want := range []string{"完整验证条件", "实际观察π", "原始报告", "保留修复建议", "````\nPOST /saved", "缺口：证据 #43", "证据 #42", "证据与观察", "历史复测 #625"} {
			if !strings.Contains(body, want) {
				t.Fatalf("Markdown dropped %q", want)
			}
		}
	}
	for _, locale := range []Locale{LocaleZhCN, LocaleZhTW, LocaleEnUS} {
		for _, doc := range []*Docx{
			BuildFindingDocx(FindingDocxInput{Locale: locale, Finding: f}),
			BuildTaskDocx(TaskDocxInput{Locale: locale, TaskID: taskID, Findings: []*db.DBFinding{f}, Goal: "保留目标原文"}),
		} {
			xml := findingDeliveryDocXML(t, doc)
			for _, want := range []string{"原始标题", "原始摘要", "原始报告", "保留修复建议", "完整验证条件", "实际观察π", "只支持已存结论", "POST /saved", "保留缺口原因", "#625", "43"} {
				if !strings.Contains(xml, want) {
					t.Fatalf("%s dropped %q", locale, want)
				}
			}
			if strings.Contains(xml, "复测记录") || strings.Contains(xml, "複測紀錄") || strings.Contains(xml, "Retest records") {
				t.Fatal("unexpected standalone retest section")
			}
			if locale == LocaleEnUS && (!strings.Contains(xml, "no full-text translation") || !strings.Contains(xml, "original unavailable") || !strings.Contains(xml, "Step 1")) {
				t.Fatal("English layout misrepresents translation or missing originals")
			}
			if locale == LocaleZhTW && !strings.Contains(xml, "驗證條件與預期") {
				t.Fatal("Traditional Chinese labels missing")
			}
		}
	}
	if f.DeliveryDetails.Steps[0].Request != "POST /saved HTTP/1.1\r\n\r\n```\n# literal" {
		t.Fatal("export modified saved material")
	}
}

func TestReportLocaleValidation(t *testing.T) {
	for _, input := range []string{"", "zh-CN", "zh-TW", "en-US"} {
		if _, err := ParseLocale(input); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ParseLocale("automatic"); err == nil {
		t.Fatal("unknown locale accepted")
	}
}
