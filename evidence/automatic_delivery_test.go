package evidence

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"gondar/db"
)

func TestAutomaticDeliveryPersistsBoundSourcesWithoutExplorationProgress(t *testing.T) {
	s, in, _ := evidenceFixture(t)
	seedExchange(t, s, "saved-source", []byte("already saved response"), false)
	r, err := s.Record(t.Context(), in, []db.TrafficRef{{TrafficID: "saved-source", Role: "supporting", Note: "已有材料用途"}})
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.DB.GetFinding(r.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	var nodes int
	if err = s.DB.QueryRow(`SELECT count(*) FROM exploration_nodes`).Scan(&nodes); err != nil {
		t.Fatal(err)
	}
	delivery, err := s.DB.GetFindingDelivery(t.Context(), r.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	if delivery.Details == nil || len(delivery.Details.Steps) == 0 {
		t.Fatal("binding a saved packet did not automatically persist structured steps")
	}
	var persisted []byte
	if err = s.DB.QueryRow(`SELECT delivery_details FROM findings WHERE id=$1`, r.FindingID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(persisted, []byte("recorded_evidence")) {
		t.Fatal("automatic steps were only projected, not persisted at record time")
	}
	want := strconv.FormatInt(r.Traffic.Bindings[0].ID, 10)
	found := false
	for _, step := range delivery.Details.Steps {
		for _, id := range step.BindingIDs {
			found = found || id == want
		}
	}
	if !found {
		t.Fatal("automatic material lost the explicit original binding")
	}
	old, _ := json.Marshal(delivery.Details)
	if err = s.StageFindingsExport(t.Context(), []*db.DBFinding{before}, "", false); err != nil {
		t.Fatal(err)
	}
	again, err := s.DB.GetFindingDelivery(t.Context(), r.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	newJSON, _ := json.Marshal(again.Details)
	var after int
	if err = s.DB.QueryRow(`SELECT count(*) FROM exploration_nodes`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if string(old) != string(newJSON) || again.Version != delivery.Version || nodes != after {
		t.Fatal("refresh changed material/version repeatedly or emitted exploration progress")
	}
	if err = s.DB.EditFindingTraffic(t.Context(), r.FindingID, r.Traffic.Bindings[0].ID, again.Version, nil, nil, true, nil); err != nil {
		t.Fatal(err)
	}
	afterRemoval, err := s.DB.GetFindingDelivery(t.Context(), r.FindingID)
	if err != nil || len(afterRemoval.MissingBindingIDs) != 1 || afterRemoval.MissingBindingIDs[0] != want || len(afterRemoval.Details.Steps) != len(delivery.Details.Steps) {
		t.Fatalf("removing an original erased its historical reference instead of showing the gap: %v", err)
	}
}

func TestLegacyExportProjectionDoesNotWriteSourceMaterial(t *testing.T) {
	s, in, _ := evidenceFixture(t)
	seedExchange(t, s, "legacy", []byte("old original"), false)
	r, err := s.Record(t.Context(), in, []db.TrafficRef{{TrafficID: "legacy"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`UPDATE findings SET delivery_details='{}'::jsonb WHERE id=$1`, r.FindingID); err != nil {
		t.Fatal(err)
	}
	f, _ := s.DB.GetFinding(r.FindingID)
	if err = s.StageFindingsExport(t.Context(), []*db.DBFinding{f}, "", false); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err = s.DB.QueryRow(`SELECT delivery_details::text FROM findings WHERE id=$1`, r.FindingID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != "{}" || f.DeliveryDetails == nil || len(f.DeliveryDetails.Steps) == 0 {
		t.Fatal("legacy read/export mutated the source or lost its derived view")
	}
}

func TestAutomaticDeliveryDoesNotOverwriteManualOrClearedMaterial(t *testing.T) {
	s, in, _ := evidenceFixture(t)
	seedExchange(t, s, "first", []byte("saved first"), false)
	seedExchange(t, s, "next", []byte("saved next"), false)
	r, err := s.Record(t.Context(), in, []db.TrafficRef{{TrafficID: "first", Role: "supporting"}})
	if err != nil {
		t.Fatal(err)
	}
	current, err := s.DB.GetFindingDelivery(t.Context(), r.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	manual := &db.FindingDeliveryDetails{EntryPoint: "人工入口", Steps: []db.FindingDeliveryStep{{Observation: "人工观察保持原文"}}}
	if _, err = s.DB.SaveFindingDelivery(t.Context(), r.FindingID, current.Version, manual); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Bind(t.Context(), r.FindingID, []db.TrafficRef{{TrafficID: "next"}}); err != nil {
		t.Fatal(err)
	}
	current, err = s.DB.GetFindingDelivery(t.Context(), r.FindingID)
	if err != nil || current.Details.EntryPoint != manual.EntryPoint || current.Details.Steps[0].Observation != manual.Steps[0].Observation {
		t.Fatalf("manual material overwritten: %v", err)
	}
	if _, err = s.DB.SaveFindingDelivery(t.Context(), r.FindingID, current.Version, nil); err != nil {
		t.Fatal(err)
	}
	f, _ := s.DB.GetFinding(r.FindingID)
	if err = s.StageFindingsExport(t.Context(), []*db.DBFinding{f}, "", false); err != nil {
		t.Fatal(err)
	}
	current, err = s.DB.GetFindingDelivery(t.Context(), r.FindingID)
	if err != nil || current.Details == nil || len(current.Details.Steps) != 0 {
		t.Fatalf("explicitly cleared card was re-created: %v", err)
	}
}

func TestReportBodiesUseCompleteSpilledOriginalAndRejectCorruption(t *testing.T) {
	s, in, _ := evidenceFixture(t)
	body := append(bytes.Repeat([]byte("完整正文π"), 90000), []byte("原件尾部")...)
	seedExchange(t, s, "spilled", body, true)
	r, err := s.Record(t.Context(), in, []db.TrafficRef{{TrafficID: "spilled"}})
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.DB.GetFinding(r.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.StageFindingsExport(t.Context(), []*db.DBFinding{f}, "", false); err != nil {
		t.Fatal(err)
	}
	if err = s.LoadReportBodies(t.Context(), []*db.DBFinding{f}); err != nil {
		t.Fatal(err)
	}
	binding := f.TrafficBindings[0]
	if !bytes.Equal(f.ReportBodies[binding.ID].Response, body) {
		t.Fatal("report loaded a preview instead of the original blob")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = s.LoadReportBodies(ctx, []*db.DBFinding{f}); err != context.Canceled {
		t.Fatalf("cancel ignored: %v", err)
	}
	path, err := hashPath(s.Dir, binding.Snapshot.RespHash)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.LoadReportBodies(t.Context(), []*db.DBFinding{f}); err == nil {
		t.Fatal("corrupt original accepted for a complete report")
	}
}

func TestReportBodiesRejectOversizedExportBeforeReadingOriginal(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	f := &db.DBFinding{ID: 1, TrafficBindings: []db.FindingTrafficBinding{{ID: 2, Snapshot: db.TrafficEvidenceSnapshot{ReqLen: maxReportBodyBytes + 1}}}}
	err := s.LoadReportBodies(t.Context(), []*db.DBFinding{f})
	if err == nil || !strings.Contains(err.Error(), "64MiB") || len(f.ReportBodies) != 0 {
		t.Fatalf("oversized body must fail explicitly before reading or truncating: %v", err)
	}
}
