package db

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

func TestTrafficProtectionPreservesPausedPendingAndInheritedSources(t *testing.T) {
	d, e := Open(testDSN(t))
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	var tasks []*Task
	create := func(name string) *Task {
		task, e := d.CreateTask("storage "+name, "synthetic material only", nil, 0, 0)
		if e != nil {
			t.Fatal(e)
		}
		tasks = append(tasks, task)
		return task
	}
	source := create("source")
	paused := create("paused")
	pending := create("pending")
	ordinary := create("ordinary")
	verification := create("pending verification")
	defer func() {
		for i := len(tasks) - 1; i >= 0; i-- {
			d.DeleteTask(tasks[i].ID)
		}
	}()
	for _, task := range tasks {
		if _, e = d.Exec(`UPDATE tasks SET status='done' WHERE id=$1`, task.ID); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = d.Exec(`UPDATE tasks SET paused=true WHERE id=$1`, paused.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = d.Exec(`INSERT INTO task_relations(task_id,source_task_id) VALUES($1,$2)`, paused.ID, source.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = d.Exec(`INSERT INTO exploration_nodes(exploration_id,kind,state,payload,origin) VALUES($1,'hint','active',$2::jsonb,'fixture')`, pending.ExplorationID, `{"traffic_refs":[{"traffic_id":"pending-explicit-id"}]}`); e != nil {
		t.Fatal(e)
	}
	if _, e = d.Exec(`INSERT INTO exploration_nodes(exploration_id,kind,state,payload,origin) VALUES($1,'fact','confirmed','{"verification":{"state":"blocked"}}','fixture')`, verification.ExplorationID); e != nil {
		t.Fatal(e)
	}
	standalone, e := d.AddFinding(0, 0, "fixture", "standalone original", "low", "existing", "material", "fixture", nil)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Exec(`DELETE FROM findings WHERE id=$1`, standalone)
	empty := fmt.Sprintf("%x", sha256.Sum256(nil))
	snapshot := TrafficEvidenceSnapshot{SourceTrafficID: "standalone-bound-flow", Method: "GET", URL: "https://fixture.test/", ReqHash: empty, RespHash: empty}
	snapshot.ID = TrafficSnapshotID(snapshot)
	if e = d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		return AddFindingTrafficTx(tx, standalone, []PreparedTrafficEvidence{{Snapshot: snapshot, Ref: TrafficRef{Role: "supporting"}}})
	}); e != nil {
		t.Fatal(e)
	}
	var assetID int64
	if e = d.QueryRow(`INSERT INTO assets(type,domain,task_ids) VALUES('subdomain','paused.fixture.test',ARRAY[$1]::bigint[]) RETURNING id`, paused.ID).Scan(&assetID); e != nil {
		t.Fatal(e)
	}
	defer d.Exec(`DELETE FROM assets WHERE id=$1`, assetID)
	if _, e = d.Exec(`INSERT INTO task_scope(task_id,kind,domain) VALUES($1,'root_domain','scoped.fixture.test')`, paused.ID); e != nil {
		t.Fatal(e)
	}
	var got TrafficProtection
	if e = d.WithTrafficProtection(t.Context(), func(p TrafficProtection) error { got = p; return nil }); e != nil {
		t.Fatal(e)
	}
	if got.Tasks < 4 || !got.Hosts["paused.fixture.test"] || !got.IDs["pending-explicit-id"] || !got.IDs["standalone-bound-flow"] || got.CaptureSince == 0 {
		t.Fatalf("protected sources missing: %+v", got)
	}
	old := time.Now().Add(-30 * 24 * time.Hour).Unix()
	foundDomain := false
	for _, domain := range got.Domains {
		foundDomain = foundDomain || domain == "scoped.fixture.test"
	}
	if !foundDomain {
		t.Fatal("saved scope was omitted from protection")
	}
	// Other tests legitimately leave active scopes in this shared integration
	// database. Assert domain boundaries independently of their broader pins.
	onlyDomain := TrafficProtection{Domains: []string{"scoped.fixture.test"}}
	if !onlyDomain.Protects("", "api.scoped.fixture.test", old) || onlyDomain.Protects("", "scoped.fixture.test.evil", old) {
		t.Fatal("scope protection used a substring or missed a subdomain")
	}
	if !got.Protects("new-unknown-host", "unregistered.fixture.test", time.Now().Unix()) {
		t.Fatal("in-flight unregistered host was treated as disposable")
	}
	if got.IDs[fmt.Sprint(ordinary.ID)] {
		t.Fatal("task ID was confused with a traffic reference")
	}
}
