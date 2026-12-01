package server

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestJWTKeyPreservesExistingAndLegacyPriority(t *testing.T) {
	keyDir, legacyDir, dataDir := t.TempDir(), t.TempDir(), t.TempDir()
	old := bytes.Repeat([]byte("a"), 32)
	dataKey := bytes.Repeat([]byte("b"), 32)
	for dir, key := range map[string][]byte{legacyDir: old, dataDir: dataKey} {
		if err := os.WriteFile(filepath.Join(dir, jwtKeyFilename), key, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	key, err := loadOrCreateJWTKey(keyDir, dataDir, legacyDir)
	if err != nil || !bytes.Equal(key, old) {
		t.Fatalf("legacy executable-side key was not preserved: %v", err)
	}
	// The old location may be an existing bind mount. Do not unlink it.
	if got, err := os.ReadFile(filepath.Join(legacyDir, jwtKeyFilename)); err != nil || !bytes.Equal(got, old) {
		t.Fatal("legacy file bind was changed")
	}
	newExisting := bytes.Repeat([]byte("c"), 32)
	if err := os.WriteFile(filepath.Join(keyDir, jwtKeyFilename), newExisting, 0o600); err != nil {
		t.Fatal(err)
	}
	key, err = loadOrCreateJWTKey(keyDir, dataDir, legacyDir)
	if err != nil || !bytes.Equal(key, newExisting) {
		t.Fatalf("existing destination was overwritten: %v", err)
	}
}

func TestJWTKeyMigratesBrowsableLegacy(t *testing.T) {
	keyDir := filepath.Join(t.TempDir(), "private", "keys")
	dataDir := t.TempDir()
	old := bytes.Repeat([]byte("x"), 32)
	legacy := filepath.Join(dataDir, jwtKeyFilename)
	if err := os.WriteFile(legacy, old, 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := loadOrCreateJWTKey(keyDir, dataDir)
	if err != nil || !bytes.Equal(key, old) {
		t.Fatalf("key migration failed: %v", err)
	}
	token, err := signJWT(old)
	if err != nil || !verifyJWT(token, key) {
		t.Fatalf("migration invalidated an existing JWT: %v", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy workspace key still exists: %v", err)
	}
}

func TestJWTKeyReadOnlyExistingFileIsReused(t *testing.T) {
	keyDir := t.TempDir()
	path := filepath.Join(keyDir, jwtKeyFilename)
	want := bytes.Repeat([]byte("r"), 32)
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0o600)
	key, err := loadOrCreateJWTKey(keyDir, t.TempDir())
	if err != nil || !bytes.Equal(key, want) {
		t.Fatalf("existing read-only key was not reused: %v", err)
	}
}

func TestJWTKeyExistingReadFailureDoesNotRegenerate(t *testing.T) {
	for _, where := range []string{"destination", "legacy"} {
		t.Run(where, func(t *testing.T) {
			keyDir, legacyDir := t.TempDir(), t.TempDir()
			invalidDir := keyDir
			if where == "legacy" {
				invalidDir = legacyDir
			}
			// ReadFile of an existing directory fails on both Windows and Unix.
			invalid := filepath.Join(invalidDir, jwtKeyFilename)
			if err := os.Mkdir(invalid, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := loadOrCreateJWTKey(keyDir, t.TempDir(), legacyDir); err == nil {
				t.Fatal("unreadable existing key was treated as missing")
			}
			if where == "legacy" {
				if _, err := os.Stat(filepath.Join(keyDir, jwtKeyFilename)); !os.IsNotExist(err) {
					t.Fatal("a new identity was generated after a legacy read error")
				}
			}
		})
	}
	keyDir := t.TempDir()
	invalid := filepath.Join(keyDir, jwtKeyFilename)
	if err := os.WriteFile(invalid, []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateJWTKey(keyDir, t.TempDir()); err == nil {
		t.Fatal("invalid key silently regenerated")
	}
	got, _ := os.ReadFile(invalid)
	if string(got) != "invalid" {
		t.Fatal("invalid key was overwritten")
	}
}

func TestJWTKeyConcurrentCreationIsAtomic(t *testing.T) {
	keyDir, dataDir := t.TempDir(), t.TempDir()
	const writers = 12
	keys, errs := make([][]byte, writers), make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			keys[i], errs[i] = loadOrCreateJWTKey(keyDir, dataDir)
		}()
	}
	wg.Wait()
	for i := range writers {
		if errs[i] != nil || len(keys[i]) != 32 || !bytes.Equal(keys[i], keys[0]) {
			t.Fatalf("writer %d observed a different/partial key: %v", i, errs[i])
		}
	}
	entries, err := os.ReadDir(keyDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != jwtKeyFilename {
		t.Fatalf("temporary key files retained: %v %v", entries, err)
	}
}
