package evidence

import (
	"bytes"
	"gondar/db"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestCompressedEvidenceSurvivesRawCleanupAndPortableExport(t *testing.T) {
	s, in, _ := evidenceFixture(t)
	s.Compress = true
	body := bytes.Repeat([]byte("已保存原始正文Ω\x00\xff\n"), 20000)
	seedExchange(t, s, "compressed-original", body, true)
	r, e := s.Record(t.Context(), in, []db.TrafficRef{{TrafficID: "compressed-original", Role: "supporting"}})
	if e != nil {
		t.Fatal(e)
	}
	snapshot := r.Traffic.Bindings[0].Snapshot
	path, e := hashPath(s.Dir, snapshot.RespHash)
	if e != nil {
		t.Fatal(e)
	}
	st, e := os.Stat(path + ".gz")
	if e != nil || st.Size() >= int64(len(body)) {
		t.Fatal("evidence original was not compressed losslessly")
	}
	if _, _, e = s.Traffic.DeleteAll(); e != nil {
		t.Fatal(e)
	}
	f, n, e := s.OpenBody(snapshot, "response")
	if e != nil {
		t.Fatal(e)
	}
	all, e := io.ReadAll(f)
	f.Close()
	if e != nil || n != int64(len(body)) || !bytes.Equal(all, body) {
		t.Fatal("raw cleanup changed bound original")
	}
	stage := t.TempDir()
	if e = s.CopySnapshots(t.Context(), []db.TrafficEvidenceSnapshot{snapshot}, stage); e != nil {
		t.Fatal(e)
	}
	portable := filepath.Join(stage, "blobs", snapshot.RespHash[:2], snapshot.RespHash+".bin")
	raw, e := os.ReadFile(portable)
	if e != nil || !bytes.Equal(raw, body) {
		t.Fatal("portable evidence contains compressed bytes instead of the original")
	}
	if e = os.WriteFile(path+".gz", []byte("damaged gzip"), 0600); e != nil {
		t.Fatal(e)
	}
	if f, _, e = s.OpenBody(snapshot, "response"); e == nil {
		f.Close()
		t.Fatal("damaged compressed evidence accepted")
	}
}
