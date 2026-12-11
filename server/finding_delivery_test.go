package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"

	"gondar/db"
)

func TestFindingDeliveryManualCASAndEvidenceOwnership(t *testing.T) {
	s, record, request := trafficEvidenceServer(t)
	base := fmt.Sprintf("/api/exploration/findings/%d/delivery", record.FindingID)
	var empty db.FindingDelivery
	w := request("GET", base, "")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &empty) != nil || empty.Details != nil || empty.Version != 0 {
		t.Fatalf("legacy detail: %d %s", w.Code, w.Body)
	}
	seedServerEvidenceFlow(t, s, "delivery-fixture", []byte(strings.Repeat("x", 9000)+"original response π\r\n"))
	trafficPath := fmt.Sprintf("/api/exploration/findings/%d/traffic", record.FindingID)
	w = request("POST", trafficPath, `{"traffic_refs":[{"traffic_id":"delivery-fixture","role":"supporting"}]}`)
	var traffic db.FindingTraffic
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &traffic) != nil || len(traffic.Bindings) != 1 {
		t.Fatalf("bind fixture: %d %s", w.Code, w.Body)
	}
	searchPath := fmt.Sprintf("%s/%d/search?side=response&q=ORIGINAL", trafficPath, traffic.Bindings[0].ID)
	w = request("GET", searchPath, "")
	var found evidenceSearch
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &found) != nil || found.TotalMatches != 1 || found.Offsets[0] != 9000 || !found.Complete {
		t.Fatalf("full-body search beyond initial preview: %d %s", w.Code, w.Body)
	}
	if w = request("GET", strings.Replace(searchPath, "q=ORIGINAL", "q=", 1), ""); w.Code != 400 {
		t.Fatal("empty search accepted")
	}
	details := &db.FindingDeliveryDetails{EntryPoint: "已有合成材料", Prerequisites: []string{"仅核对原件"}, Steps: []db.FindingDeliveryStep{{Title: "核对响应", Expected: "保留已存结果", Observation: "已存正文含π", BindingIDs: []string{strconv.FormatInt(traffic.Bindings[0].ID, 10)}}}, Provenance: "人工整理"}
	sourceFinding, err := s.m.pg.GetFinding(record.FindingID)
	if err != nil || sourceFinding.TaskID == nil {
		t.Fatal(err)
	}
	image := &db.TaskArtifact{TaskID: strconv.FormatInt(*sourceFinding.TaskID, 10), FindingID: record.FindingID, Name: "synthetic.png", Kind: "image", Storage: "synthetic-missing-file.png"}
	if err := s.m.pg.InsertTaskArtifact(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM task_artifacts WHERE id=$1`, image.ID) })
	details.Steps[0].ArtifactIDs = []string{strconv.FormatInt(image.ID, 10)}
	body := func(version int64, details *db.FindingDeliveryDetails) string {
		b, _ := json.Marshal(map[string]any{"version": version, "details": details})
		return string(b)
	}
	var beforeNodes int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes`).Scan(&beforeNodes); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`UPDATE findings SET report='old report',report_evidence_version=$2 WHERE id=$1`, record.FindingID, traffic.Version); err != nil {
		t.Fatal(err)
	}
	w = request("PUT", base, body(traffic.Version, details))
	var saved db.FindingDelivery
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &saved) != nil || !saved.Changed || saved.Version != traffic.Version+1 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	f, err := s.m.pg.GetFinding(record.FindingID)
	if err != nil || f.DeliveryDetails == nil || f.Report != "old report" || f.EvidenceVersion == f.ReportEvidenceVersion {
		t.Fatalf("details did not invalidate old report safely: %+v %v", f, err)
	}
	for _, locale := range []string{"zh-CN", "zh-TW", "en-US"} {
		w = request("GET", fmt.Sprintf("/api/findings/%d/export?locale=%s", record.FindingID, locale), "")
		if w.Code != 200 {
			t.Fatalf("localized Word %s: %d %s", locale, w.Code, w.Body)
		}
		word, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
		if err != nil {
			t.Fatal(err)
		}
		xml, err := word.Open("word/document.xml")
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(xml)
		xml.Close()
		if err != nil || !bytes.Contains(text, []byte("old report")) || !bytes.Contains(text, []byte("已存正文含π")) {
			t.Fatal("localized export lost original body or structured observation")
		}
		if locale == "en-US" && !bytes.Contains(text, []byte("no full-text translation")) {
			t.Fatal("layout language misreported as translated body")
		}
	}
	if w = request("GET", fmt.Sprintf("/api/findings/%d/export?locale=unknown", record.FindingID), ""); w.Code != 400 {
		t.Fatal("unknown report locale accepted")
	}
	w = request("GET", fmt.Sprintf("/api/report?task=%d", *sourceFinding.TaskID), "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "已存正文含π") || !strings.Contains(w.Body.String(), "old report") {
		t.Fatalf("task Markdown omitted current delivery: %d %s", w.Code, w.Body)
	}
	var afterNodes int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes`).Scan(&afterNodes); err != nil || beforeNodes != afterNodes {
		t.Fatal("manual report edit manufactured exploration progress")
	}
	w = request("PUT", base, body(saved.Version, details))
	var same db.FindingDelivery
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &same) != nil || same.Changed || same.Version != saved.Version {
		t.Fatalf("idempotent save: %d %s", w.Code, w.Body)
	}
	if w = request("PUT", base, body(traffic.Version, details)); w.Code != 409 {
		t.Fatalf("stale version accepted: %d %s", w.Code, w.Body)
	}
	if w = request("PUT", base, `{"details":null}`); w.Code != 400 {
		t.Fatal("versionless update accepted")
	}
	if w = request("PUT", base, body(saved.Version, details)+` {}`); w.Code != 400 {
		t.Fatal("trailing JSON accepted")
	}
	if w = request("PUT", base, `{"version":2,"details":{"steps":[],"run":true}}`); w.Code != 400 {
		t.Fatal("unknown execution field accepted")
	}
	otherID, err := s.m.pg.AddFinding(0, 0, "fixture", "other", "low", "saved fixture", "material", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.DeleteFinding(otherID) })
	if _, err := s.m.pg.SaveFindingDelivery(t.Context(), otherID, 0, details); err == nil {
		t.Fatal("cross-finding evidence accepted")
	}
	artifactOnly := &db.FindingDeliveryDetails{Steps: []db.FindingDeliveryStep{{ArtifactIDs: details.Steps[0].ArtifactIDs}}}
	if _, err := s.m.pg.SaveFindingDelivery(t.Context(), otherID, 0, artifactOnly); err == nil {
		t.Fatal("cross-finding screenshot accepted")
	}
	child, err := s.m.CreateTaskWithOptions("合成交付继承任务", "", db.TaskCreateOptions{SourceTaskIDs: []int64{*sourceFinding.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	childID, _ := strconv.ParseInt(child.ID, 10, 64)
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(childID) })
	if w = request("GET", base+"?context_task="+child.ID, ""); w.Code != 200 {
		t.Fatal("inherited delivery not readable")
	}
	if w = request("PUT", base+"?context_task="+child.ID, body(saved.Version, details)); w.Code != 403 {
		t.Fatal("inherited delivery write accepted")
	}
	if w = request("GET", searchPath+"&context_task="+child.ID, ""); w.Code != 200 {
		t.Fatal("inherited body search not readable")
	}
	if _, err = s.m.pg.UpdateTaskArtifactFinding(image.ID, 0); err != nil {
		t.Fatal(err)
	}
	if w = request("GET", strings.Replace(searchPath, trafficPath, fmt.Sprintf("/api/exploration/findings/%d/traffic", otherID), 1), ""); w.Code != 404 {
		t.Fatalf("search exposed another finding's body: %d", w.Code)
	}
	if _, err := s.m.pg.Exec(`DELETE FROM finding_traffic_bindings WHERE finding_id=$1`, record.FindingID); err != nil {
		t.Fatal(err)
	}
	w = request("GET", base, "")
	var missing db.FindingDelivery
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &missing) != nil || len(missing.MissingBindingIDs) != 1 || len(missing.MissingArtifactIDs) != 1 || missing.Details == nil {
		t.Fatalf("missing material hidden or deleted: %d %s", w.Code, w.Body)
	}
}
