package db

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestFindingDeliveryArchiveRoundTripAndFreeze(t *testing.T) {
	d, task, _, intent, _ := provenanceFixture(t)
	for _, ensure := range []func() error{d.EnsureLLMRecordsTable, d.EnsureLLMUsageTable} {
		if err := ensure(); err != nil {
			t.Fatal(err)
		}
	}
	f, err := d.Exploration(task.ExplorationID).RecordFinding(t.Context(), RecordFindingInput{TaskID: task.ID, IntentID: intent, Summary: "已有合成材料", Severity: "low"})
	if err != nil {
		t.Fatal(err)
	}
	image := &TaskArtifact{TaskID: strconv.FormatInt(task.ID, 10), FindingID: f.FindingID, Name: "saved.png", Kind: "image", Storage: "synthetic"}
	if err = d.InsertTaskArtifact(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	details := &FindingDeliveryDetails{EntryPoint: "原入口", Prerequisites: []string{"完整身份环境条件"}, Steps: []FindingDeliveryStep{{Observation: "已有观察", ArtifactIDs: []string{strconv.FormatInt(image.ID, 10)}}}}
	saved, err := d.SaveFindingDelivery(t.Context(), f.FindingID, 0, details)
	if err != nil {
		t.Fatal(err)
	}
	if err = d.SetPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	archive, err := d.QueueTaskArchive(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM task_archives WHERE task_id=$1`, task.ID) })
	if _, err = d.SaveFindingDelivery(t.Context(), f.FindingID, saved.Version, nil); !errors.Is(err, ErrTaskArchiveState) {
		t.Fatalf("archive admission allowed edit: %v", err)
	}
	if _, err = d.ClaimTaskArchiveJob(t.Context()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := d.SnapshotTaskArchive(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = d.CompleteTaskArchive(archive.ID, snapshot, "synthetic-delivery.tar.zst", "synthetic", 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = d.QueueTaskArchiveRestore(archive.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = d.ClaimTaskArchiveJob(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err = d.RestoreTaskArchive(archive.ID, snapshot, 0); err != nil {
		t.Fatal(err)
	}
	if err = d.CompleteTaskArchiveRestore(archive.ID); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetFindingDelivery(t.Context(), f.FindingID)
	if err != nil || got.Version != saved.Version || got.Details == nil || got.Details.Prerequisites[0] != "完整身份环境条件" || got.Details.Steps[0].ArtifactIDs[0] != strconv.FormatInt(image.ID, 10) || len(got.MissingArtifactIDs) != 0 {
		t.Fatalf("archive lost delivery or reassigned evidence: %+v %v", got, err)
	}
}

func TestFindingDeliveryNormalizePreservesMaterial(t *testing.T) {
	in := &FindingDeliveryDetails{EntryPoint: " fixture ", Prerequisites: []string{"原件已保存"}, Steps: []FindingDeliveryStep{{Title: "核对已有记录", Request: "GET /fixture HTTP/1.1\r\n\r\n", BindingIDs: []string{"01", "1", "2"}}}}
	raw, _ := json.Marshal(in)
	out, err := normalizeFindingDelivery(in)
	if err != nil {
		t.Fatal(err)
	}
	if out.EntryPoint != "fixture" || out.Steps[0].Request != "GET /fixture HTTP/1.1\r\n\r\n" || strings.Join(out.Steps[0].BindingIDs, ",") != "1,2" {
		t.Fatalf("material changed: %+v", out)
	}
	again, _ := json.Marshal(in)
	if string(raw) != string(again) {
		t.Fatal("normalization mutated caller")
	}
	for _, bad := range []*FindingDeliveryDetails{
		{SchemaVersion: 2}, {Steps: make([]FindingDeliveryStep, 65)},
		{Steps: []FindingDeliveryStep{{Title: "fixture", BindingIDs: []string{"-1"}}}},
		{Steps: []FindingDeliveryStep{{Title: "fixture", BindingIDs: []string{"9223372036854775808"}}}},
		{Steps: []FindingDeliveryStep{{}}},
		{Steps: []FindingDeliveryStep{{Request: strings.Repeat("x", 32769)}}},
	} {
		if _, err := normalizeFindingDelivery(bad); err == nil {
			t.Fatalf("invalid details accepted: %+v", bad)
		}
	}
}

func TestFindingDeliveryLegacyArchiveDefaults(t *testing.T) {
	raw, err := normalizeArchivedFindingVersions(json.RawMessage(`[{"id":7},{"id":8,"delivery_details":null}]`))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if string(row["delivery_details"]) != "{}" {
			t.Fatalf("legacy archive has no valid delivery default: %s", raw)
		}
	}
	if _, err := normalizeArchivedFindingVersions(json.RawMessage(`[{"delivery_details":[]}]`)); err == nil {
		t.Fatal("malformed archived details accepted")
	}
}
