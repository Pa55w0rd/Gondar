package server

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"gondar/db"
)

func TestTaskArchivePackageSkipsSpecialEntries(t *testing.T) {
	root := t.TempDir()
	payload := filepath.Join(root, "p")
	if err := os.Mkdir(payload, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(payload, "proof.txt"), []byte("local evidence"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(payload, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket, err := net.Listen("unix", filepath.Join(payload, "sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	path := filepath.Join(root, "task.tar.zst")
	snapshot := &db.TaskArchiveSnapshot{TaskID: 1, FormatVersion: db.TaskArchiveFormatVersion}
	_, _, checksum, err := writeTaskArchivePackage(path, payload, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(root, "restored")
	if err := extractTaskArchivePackage(path, checksum, restored); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(restored, "proof.txt")); err != nil || string(got) != "local evidence" {
		t.Fatalf("regular file not restored: %q, %v", got, err)
	}
	for _, name := range []string{"pipe", "sock"} {
		if _, err := os.Lstat(filepath.Join(restored, name)); !os.IsNotExist(err) {
			t.Fatalf("special entry %q included: %v", name, err)
		}
	}
}
