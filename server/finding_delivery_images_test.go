package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gondar/db"
)

func TestDeliveryArtifactIdentitySerializesWithoutBrowserRounding(t *testing.T) {
	raw, err := json.Marshal(deliveryArtifact{ID: "9007199254740993", TaskID: "19"})
	if err != nil || !strings.Contains(string(raw), `"id":"9007199254740993"`) {
		t.Fatal("artifact identity became a JSON number")
	}
}

func TestDeliveryScreenshotRejectsChangedOrForeignOriginal(t *testing.T) {
	s, record, _ := trafficEvidenceServer(t)
	f, err := s.m.pg.GetFinding(record.FindingID)
	if err != nil || f.TaskID == nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	if err = png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 4, 3))); err != nil {
		t.Fatal(err)
	}
	data := encoded.Bytes()
	digest := sha256.Sum256(data)
	a := &db.TaskArtifact{TaskID: strconv.FormatInt(*f.TaskID, 10), FindingID: f.ID, Kind: "image", Name: "synthetic.png", Storage: "synthetic-delivery.png", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(digest[:])}
	if err = os.WriteFile(filepath.Join(s.m.dir, a.Storage), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.m.pg.InsertTaskArtifact(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM task_artifacts WHERE id=$1`, a.ID) })
	got, _, ok := s.deliveryImage(a.TaskID, f.ID, a.ID)
	if !ok || !bytes.Equal(got, data) {
		t.Fatal("owned original image unavailable")
	}
	if _, _, ok = s.deliveryImage(a.TaskID, f.ID+1, a.ID); ok {
		t.Fatal("foreign finding image accepted")
	}
	if _, _, ok = s.deliveryImage("other-task", f.ID, a.ID); ok {
		t.Fatal("foreign task image accepted")
	}
	if err = os.WriteFile(filepath.Join(s.m.dir, a.Storage), append(append([]byte{}, data...), 0), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok = s.deliveryImage(a.TaskID, f.ID, a.ID); ok {
		t.Fatal("changed image accepted")
	}
	if err = os.WriteFile(filepath.Join(s.m.dir, a.Storage), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.m.pg.Exec(`UPDATE task_artifacts SET sha256='' WHERE id=$1`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, caption, ok := s.deliveryImage(a.TaskID, f.ID, a.ID); !ok || !strings.Contains(caption, "未登记内容摘要") {
		t.Fatal("legacy image overstated hash verification")
	}
	if err = os.Remove(filepath.Join(s.m.dir, a.Storage)); err != nil {
		t.Fatal(err)
	}
	if _, _, ok = s.deliveryImage(a.TaskID, f.ID, a.ID); ok {
		t.Fatal("missing original accepted")
	}
}
