package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gondar/db"
)

func TestTaskArtifactsZIPReportsActualContents(t *testing.T) {
	taskID := "101"
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	registered := []byte("approved sample\n")
	sum := sha256.Sum256(registered)
	sha := hex.EncodeToString(sum[:])
	newArtifact := func(id int64, filename, name string) db.TaskArtifact {
		return db.TaskArtifact{ID: id, TaskID: taskID, Name: name, Storage: filepath.Join("tasks", taskID, "artifacts", filename), SizeBytes: int64(len(registered)), SHA256: sha}
	}
	for name, body := range map[string][]byte{
		"one.txt":   registered,
		"two.txt":   registered,
		"three.txt": registered,
		"stale.txt": []byte("modified sample\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outOfTask := newArtifact(7, "one.txt", "foreign.txt")
	outOfTask.Storage = filepath.Join("tasks", "102", "artifacts", "one.txt")
	unknownDigest := newArtifact(8, "one.txt", "old.txt")
	unknownDigest.SHA256 = ""
	list := []db.TaskArtifact{
		newArtifact(1, "one.txt", "sample.txt"),
		newArtifact(2, "two.txt", "sample-2.txt"),
		newArtifact(3, "three.txt", "sample.txt"),
		newArtifact(4, "stale.txt", "changed.txt"),
		newArtifact(5, "missing.txt", "missing.txt"),
		newArtifact(6, "another.txt", "other.txt"),
		outOfTask,
		unknownDigest,
	}
	if err := os.Mkdir(filepath.Join(dir, "another.txt"), 0o700); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := writeTaskArtifactsZIP(t.Context(), &buf, root, taskID, list); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	contents := make(map[string][]byte)
	for _, entry := range archive.File {
		if _, exists := contents[entry.Name]; exists {
			t.Fatalf("duplicate archive entry %q", entry.Name)
		}
		data, err := fs.ReadFile(archive, entry.Name)
		if err != nil {
			t.Fatal(err)
		}
		contents[entry.Name] = data
	}
	var manifest struct {
		Complete  bool `json:"complete"`
		Artifacts []struct {
			File      string `json:"file"`
			SizeBytes int64  `json:"size_bytes"`
			SHA256    string `json:"sha256"`
		} `json:"artifacts"`
		Omitted []struct {
			ID     int64  `json:"id"`
			Reason string `json:"reason"`
		} `json:"omitted_artifacts"`
	}
	if err := json.Unmarshal(contents["manifest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Complete || len(contents) != 4 || len(manifest.Artifacts) != 3 || len(manifest.Omitted) != 5 {
		t.Fatalf("wrong archive membership or completion state: %+v", manifest)
	}
	for _, artifact := range manifest.Artifacts {
		body := contents[artifact.File]
		sum := sha256.Sum256(body)
		if !bytes.Equal(body, registered) || artifact.SizeBytes != int64(len(body)) || artifact.SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatalf("manifest does not describe %q", artifact.File)
		}
	}
	reasons := map[int64]string{4: "digest_mismatch", 5: "missing_or_unreadable", 6: "not_regular_file", 7: "outside_task_artifacts", 8: "digest_unavailable"}
	for _, item := range manifest.Omitted {
		if reasons[item.ID] != item.Reason {
			t.Fatalf("wrong reason for record %d: %s", item.ID, item.Reason)
		}
		delete(reasons, item.ID)
	}
	if len(reasons) != 0 {
		t.Fatalf("missing omission reasons: %v", reasons)
	}
}

type brokenArtifactArchiveWriter struct{}

func (brokenArtifactArchiveWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestTaskArtifactsZIPReturnsStreamError(t *testing.T) {
	if err := writeTaskArtifactsZIP(t.Context(), brokenArtifactArchiveWriter{}, nil, "101", nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("expected output failure, got %v", err)
	}
}

func TestTaskArtifactsZIPReturnsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var buf bytes.Buffer
	if err := writeTaskArtifactsZIP(ctx, &buf, nil, "101", nil); !errors.Is(err, context.Canceled) || buf.Len() != 0 {
		t.Fatalf("canceled export yielded %d bytes and %v", buf.Len(), err)
	}
}

func TestTaskArtifactsZIPDownloadKeepsVerifiedAttachment(t *testing.T) {
	if _, _, err := db.DSN(); err != nil {
		t.Skip("需要独立测试数据库")
	}
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	task, err := m.CreateTask("artifact ZIP fixture", "本地合成附件", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	s := newAdmissionTestServer(m, nil)
	if err := os.MkdirAll(s.taskArtifactsDir(task.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("reviewed fixture\n")
	sum := sha256.Sum256(content)
	storage := filepath.Join("tasks", task.ID, "artifacts", "review.txt")
	if err := os.WriteFile(filepath.Join(m.dir, storage), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.PG().InsertTaskArtifact(t.Context(), &db.TaskArtifact{
		TaskID: task.ID, Name: "review.txt", Kind: "log", Storage: storage,
		SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(content)),
	}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.SetPathValue("id", task.ID)
	w := httptest.NewRecorder()
	s.exportTaskArtifacts(w, r)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("wrong download response: %d %v", w.Code, w.Header())
	}
	archive, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := fs.ReadFile(archive, "artifacts/review.txt")
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("valid attachment not delivered: %v", err)
	}
	if data, err := fs.ReadFile(archive, "manifest.json"); err != nil || !bytes.Contains(data, []byte(`"complete": true`)) {
		t.Fatalf("valid archive was not marked complete: %s %v", data, err)
	}
	if s.engine.taskFileReadCount(task.ID) != 0 {
		t.Fatal("download did not release its reader")
	}
}
