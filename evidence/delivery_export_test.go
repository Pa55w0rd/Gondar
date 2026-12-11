package evidence

import (
	"testing"

	"gondar/db"
)

func TestDeliveryExportUsesCurrentCoherentSnapshot(t *testing.T) {
	store, input, _ := evidenceFixture(t)
	recorded, err := store.Record(t.Context(), input, nil)
	if err != nil {
		t.Fatal(err)
	}
	old, err := store.DB.GetFinding(recorded.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.DB.SaveFindingDelivery(t.Context(), recorded.FindingID, old.EvidenceVersion, &db.FindingDeliveryDetails{EntryPoint: "new saved material", Steps: []db.FindingDeliveryStep{{Expected: "完整条件", Observation: "已有实际观察"}}}); err != nil {
		t.Fatal(err)
	}
	if err = store.StageFindingsExport(t.Context(), []*db.DBFinding{old}, t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	if old.DeliveryDetails == nil || old.DeliveryDetails.EntryPoint != "new saved material" || old.EvidenceVersion != 1 || old.DeliveryDetails.Steps[0].Expected != "完整条件" {
		t.Fatal("export mixed old details with a new evidence version")
	}
}
