package traffic

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gondar/db"
)

func storageGuard(p db.TrafficProtection) func(context.Context, func(db.TrafficProtection) error) error {
	return func(ctx context.Context, apply func(db.TrafficProtection) error) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		return apply(p)
	}
}

func TestStoragePressureEvictsOnlyUnreferencedExchanges(t *testing.T) {
	tr, _ := openTraffic(t)
	for _, host := range []string{"keep.test", "discard-a.test", "discard-b.test"} {
		tr.record(newFlow(host, "GET", "/", nil, bytes.Repeat([]byte(host), 60000)))
	}
	var keep string
	if e := tr.db.QueryRow(`SELECT id FROM exchanges WHERE host='keep.test'`).Scan(&keep); e != nil {
		t.Fatal(e)
	}
	used, e := DiskUsage(tr.dir)
	if e != nil {
		t.Fatal(e)
	}
	p := DefaultStoragePolicy()
	p.Compress = false
	p.MaxBytes = used - 1
	tr.ConfigureStorage(p, storageGuard(db.TrafficProtection{IDs: map[string]bool{keep: true}}), nil)
	if e = tr.MaintainStorage(t.Context(), time.Now()); e != nil {
		t.Fatal(e)
	}
	tr.reaping.Wait()
	count, _ := tr.Count()
	if count != 1 || tr.StorageStatus().DeletedExchanges != 2 {
		t.Fatalf("quota cleanup ignored exact references: %+v", tr.StorageStatus())
	}
	if e = tr.ReadEvidence(t.Context(), []string{keep}, func(ex EvidenceExchange) error {
		all, e := io.ReadAll(ex.Response)
		if e != nil || !bytes.Equal(all, bytes.Repeat([]byte("keep.test"), 60000)) {
			t.Fatal("quota cleanup deleted protected original")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}

func TestStorageDiskSpacePauseAndRecovery(t *testing.T) {
	tr, _ := openTraffic(t)
	var free atomic.Uint64
	free.Store(64 << 20)
	tr.storage.freeSpace = func(string) (uint64, error) { return free.Load(), nil }
	tr.ConfigureStorage(DefaultStoragePolicy(), storageGuard(db.TrafficProtection{}), nil)
	if e := tr.MaintainStorage(t.Context(), time.Now()); e != nil {
		t.Fatal(e)
	}
	if s := tr.StorageStatus(); !s.Paused || s.Reason != "disk_space" {
		t.Fatalf("filesystem headroom was ignored: %+v", s)
	}
	tr.record(newFlow("not-recorded.test", "GET", "/", nil, []byte("original")))
	if n, _ := tr.Count(); n != 0 || tr.StorageStatus().DroppedStorage != 1 {
		t.Fatal("low disk capture was not explicitly skipped")
	}
	free.Store(2 << 30)
	if e := tr.MaintainStorage(t.Context(), time.Now()); e != nil {
		t.Fatal(e)
	}
	if tr.StorageStatus().Paused {
		t.Fatal("disk space recovery did not clear storage pause")
	}
}

func TestStoragePolicyPersistenceWaitsForOldSweep(t *testing.T) {
	tr, _ := openTraffic(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var returned atomic.Bool
	tr.ConfigureStorage(DefaultStoragePolicy(), func(ctx context.Context, apply func(db.TrafficProtection) error) error {
		close(entered)
		<-release
		e := apply(db.TrafficProtection{})
		returned.Store(true)
		return e
	}, nil)
	done := make(chan error, 1)
	go func() { done <- tr.MaintainStorage(t.Context(), time.Now()) }()
	<-entered
	updated := make(chan error, 1)
	p := DefaultStoragePolicy()
	p.RetentionDays = 7
	go func() {
		updated <- tr.UpdateStoragePolicy(p, func() error {
			if !returned.Load() {
				return errors.New("new policy persisted before old sweep finished")
			}
			return nil
		})
	}()
	// A queued writer prevents new read-lock acquisition. Wait for the actual
	// contention rather than relying on a scheduler-dependent millisecond sleep.
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
waiting:
	for {
		select {
		case <-deadline.C:
			close(release)
			t.Fatal("policy writer did not queue")
		case <-ticker.C:
			if !tr.storage.policyMu.TryRLock() {
				break waiting
			}
			tr.storage.policyMu.RUnlock()
		}
	}
	close(release)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	if e := <-updated; e != nil {
		t.Fatal(e)
	}
	if tr.StorageStatus().Policy.RetentionDays != 7 {
		t.Fatal("new policy not published")
	}
}

func TestStorageRetentionProtectsSourcesTasksAndUnknownRows(t *testing.T) {
	tr, _ := openTraffic(t)
	body := bytes.Repeat([]byte("shared original\n"), 30000)
	for _, host := range []string{"ordinary.test", "bound.test", "paused.test", "during.test", "unknown.test"} {
		tr.record(newFlow(host, "GET", "/", nil, body))
	}
	if _, e := tr.db.Exec(`UPDATE exchanges SET ts=?`, time.Now().Add(-6*24*time.Hour).Unix()); e != nil {
		t.Fatal(e)
	}
	var bound string
	if e := tr.db.QueryRow(`SELECT id FROM exchanges WHERE host='bound.test'`).Scan(&bound); e != nil {
		t.Fatal(e)
	}
	if _, e := tr.db.Exec(`UPDATE exchanges SET ts=? WHERE host='during.test'`, time.Now().Unix()); e != nil {
		t.Fatal(e)
	}
	if _, e := tr.db.Exec(`UPDATE exchanges SET ts=0 WHERE host='unknown.test'`); e != nil {
		t.Fatal(e)
	}
	tr.ConfigureStorage(DefaultStoragePolicy(), storageGuard(db.TrafficProtection{IDs: map[string]bool{bound: true}, Hosts: map[string]bool{"paused.test": true}, CaptureSince: time.Now().Add(-time.Hour).Unix(), Tasks: 1}), nil)
	if e := tr.MaintainStorage(t.Context(), time.Now()); e != nil {
		t.Fatal(e)
	}
	tr.reaping.Wait()
	var ordinary int
	if e := tr.db.QueryRow(`SELECT count(*) FROM exchanges WHERE host='ordinary.test'`).Scan(&ordinary); e != nil {
		t.Fatal(e)
	}
	status := tr.StorageStatus()
	if ordinary != 0 || status.DeletedExchanges != 1 || status.ProtectedExchanges != 4 || status.Paused {
		t.Fatalf("protection/expiry incorrect: %+v", status)
	}
	if e := tr.ReadEvidence(t.Context(), []string{bound}, func(ex EvidenceExchange) error {
		all, e := io.ReadAll(ex.Response)
		if e != nil || !bytes.Equal(all, body) {
			t.Fatal("shared protected original lost")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if e := tr.MaintainStorage(t.Context(), time.Now()); e != nil {
		t.Fatal(e)
	}
	if tr.StorageStatus().DeletedExchanges != 1 {
		t.Fatal("repeat maintenance deleted protected history")
	}
}

func TestStorageCapacityPauseAndRecoveryPreserveOriginal(t *testing.T) {
	tr, _ := openTraffic(t)
	tr.record(newFlow("protected.test", "GET", "/", nil, []byte("original")))
	var original string
	if e := tr.db.QueryRow(`SELECT id FROM exchanges`).Scan(&original); e != nil {
		t.Fatal(e)
	}
	used, e := DiskUsage(tr.dir)
	if e != nil {
		t.Fatal(e)
	}
	p := DefaultStoragePolicy()
	p.MaxBytes = used
	tr.ConfigureStorage(p, storageGuard(db.TrafficProtection{IDs: map[string]bool{original: true}}), nil)
	if e = tr.MaintainStorage(t.Context(), time.Now()); e != nil {
		t.Fatal(e)
	}
	tr.reaping.Wait()
	if !tr.StorageStatus().Paused || !tr.StorageStatus().Warning {
		t.Fatal("over-capacity protected store did not pause")
	}
	tr.record(newFlow("new.test", "GET", "/", nil, []byte("must not record")))
	count, _ := tr.Count()
	if count != 1 || tr.StorageStatus().DroppedStorage != 1 {
		t.Fatal("paused recorder admitted new data or hid the gap")
	}
	p.MaxBytes = 10_000_000
	tr.SetStoragePolicy(p)
	if e = tr.MaintainStorage(t.Context(), time.Now()); e != nil {
		t.Fatal(e)
	}
	if tr.StorageStatus().Paused {
		t.Fatal("space/config recovery did not release storage pause")
	}
	tr.record(newFlow("new.test", "GET", "/", nil, []byte("new original")))
	count, _ = tr.Count()
	if count != 2 {
		t.Fatal("recording did not recover")
	}
	if e = tr.ReadEvidence(t.Context(), []string{original}, func(ex EvidenceExchange) error {
		all, _ := io.ReadAll(ex.Response)
		if string(all) != "original" {
			t.Fatal("protected source changed")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}

func TestStorageProtectionFailureAndBusyWriterFailClosed(t *testing.T) {
	tr, _ := openTraffic(t)
	tr.record(newFlow("old.test", "GET", "/", nil, []byte("old original")))
	tr.db.Exec(`UPDATE exchanges SET ts=?`, time.Now().Add(-30*24*time.Hour).Unix())
	p := DefaultStoragePolicy()
	tr.ConfigureStorage(p, func(context.Context, func(db.TrafficProtection) error) error {
		return errors.New("synthetic protection unavailable")
	}, nil)
	if e := tr.MaintainStorage(t.Context(), time.Now()); e == nil {
		t.Fatal("reference failure ignored")
	}
	count, _ := tr.Count()
	if count != 1 || !tr.StorageStatus().Paused {
		t.Fatal("uncertain reference data caused deletion")
	}
	tr.ConfigureStorage(p, storageGuard(db.TrafficProtection{}), nil)
	tr.wmu.Lock()
	done := make(chan error, 1)
	go func() { done <- tr.MaintainStorage(t.Context(), time.Now()) }()
	select {
	case e := <-done:
		if !errors.Is(e, errStorageBusy) {
			t.Errorf("busy writer: %v", e)
		}
	case <-time.After(3 * time.Second):
		t.Error("storage checker deadlocked on archive writer")
	}
	tr.wmu.Unlock()
}

func TestCompressedCaptureSearchArchiveAndRestore(t *testing.T) {
	tr, _ := openTraffic(t)
	tr.ConfigureStorage(DefaultStoragePolicy(), storageGuard(db.TrafficProtection{}), nil)
	if e := tr.MaintainStorage(t.Context(), time.Now()); e != nil {
		t.Fatal(e)
	}
	body := append(bytes.Repeat([]byte("compression-search-marker Ω\n"), 20000), []byte("late-original-marker")...)
	tr.record(newFlow("compressed.test", "POST", "/", []byte(strings.Repeat("request", 700)), body))
	id := onlyExchangeID(t, tr)
	if e := tr.ReadEvidence(t.Context(), []string{id}, func(ex EvidenceExchange) error {
		all, e := io.ReadAll(ex.Response)
		if e != nil || !bytes.Equal(all, body) {
			t.Fatal("compressed capture changed body")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if _, n, e := tr.Page(PageQuery{Body: "late-original-marker", RespMin: -1, RespMax: -1}, 0, 10); e != nil || n != 1 {
		t.Fatalf("compressed original search lost non-preview body: %d %v", n, e)
	}
	archive := t.TempDir()
	if _, e := tr.ExportHosts([]string{"compressed.test"}, archive); e != nil {
		t.Fatal(e)
	}
	other, _ := openTraffic(t)
	other.ConfigureStorage(DefaultStoragePolicy(), storageGuard(db.TrafficProtection{}), nil)
	if _, e := other.ImportArchive(archive); e != nil {
		t.Fatal(e)
	}
	if e := other.ReadEvidence(t.Context(), []string{id}, func(ex EvidenceExchange) error {
		all, e := io.ReadAll(ex.Response)
		if e != nil || !bytes.Equal(all, body) {
			t.Fatal("portable archive lost original compressed bytes")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if _, n, e := other.Page(PageQuery{Body: "late-original-marker", RespMin: -1, RespMax: -1}, 0, 10); e != nil || n != 1 {
		t.Fatalf("archive restore only indexed the preview: %d %v", n, e)
	}
}

func TestCompressionPreservesSmallPacketViewerAndToolContent(t *testing.T) {
	tr, _ := openTraffic(t)
	tr.ConfigureStorage(DefaultStoragePolicy(), storageGuard(db.TrafficProtection{}), nil)
	if e := tr.MaintainStorage(t.Context(), time.Now()); e != nil {
		t.Fatal(e)
	}
	req := strings.Repeat("saved request\n", 5000) + "request-tail"
	resp := strings.Repeat("saved response\n", 6000) + "response-tail"
	tr.record(newFlow("small-original.test", "POST", "/", []byte(req), []byte(resp)))
	id := onlyExchangeID(t, tr)
	request, response, e := tr.Get(id)
	if e != nil || !strings.Contains(request, req) || !strings.Contains(response, resp) || strings.Contains(request, "[truncated]") || strings.Contains(response, "[truncated]") {
		t.Fatalf("compression changed the packet/tool visibility contract: %v", e)
	}
}
