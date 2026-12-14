package blobstore

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLosslessBodyCompressionSeekingAndHTTPRange(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		t.Run(fmt.Sprint(compressed), func(t *testing.T) {
			data := bytes.Repeat([]byte("完整原件Ω\x00\xff\n"), 10000)
			hash := fmt.Sprintf("%x", sha256.Sum256(data))
			dir := t.TempDir()
			source := filepath.Join(dir, "input")
			path := filepath.Join(dir, hash+".bin")
			if e := os.WriteFile(source, data, 0600); e != nil {
				t.Fatal(e)
			}
			r, e := Install(source, path, hash, int64(len(data)), compressed)
			if e != nil {
				t.Fatal(e)
			}
			if compressed && (!r.Compressed || r.Bytes >= int64(len(data))) {
				t.Fatal("compressible body was not reduced")
			}
			f, n, e := Open(path, hash, int64(len(data)))
			if e != nil {
				t.Fatal(e)
			}
			defer f.Close()
			if n != int64(len(data)) {
				t.Fatal("raw length changed")
			}
			all, e := io.ReadAll(f)
			if e != nil || !bytes.Equal(all, data) {
				t.Fatalf("original bytes changed: %v", e)
			}
			if _, e = f.Seek(211, 0); e != nil {
				t.Fatal(e)
			}
			var buf [81]byte
			if _, e = f.ReadAt(buf[:], 912); e != nil || !bytes.Equal(buf[:], data[912:993]) {
				t.Fatalf("ReadAt lost bytes: %v", e)
			}
			position, e := f.Seek(0, io.SeekCurrent)
			if e != nil || position != 211 {
				t.Fatal("ReadAt changed stream offset")
			}
			if _, e = f.Seek(-93, io.SeekEnd); e != nil {
				t.Fatal(e)
			}
			tail, e := io.ReadAll(f)
			if e != nil || !bytes.Equal(tail, data[len(data)-93:]) {
				t.Fatal("seek from end lost tail")
			}
			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/body", nil)
			req.Header.Set("Range", "bytes=99-987")
			http.ServeContent(w, req, "body.bin", time.Time{}, f)
			if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), data[99:988]) {
				t.Fatal("HTTP byte range used compressed offsets")
			}
			again, e := Install(source, path, hash, int64(len(data)), !compressed)
			if e != nil || again.Created {
				t.Fatal("deduplication recreated original")
			}
		})
	}
}

func TestCompressionCompatibilityCorruptionAndNoExpansion(t *testing.T) {
	dir := t.TempDir()
	plain := bytes.Repeat([]byte("old raw original"), 4000)
	hash := fmt.Sprintf("%x", sha256.Sum256(plain))
	path := filepath.Join(dir, hash+".bin")
	if e := os.WriteFile(path, plain, 0600); e != nil {
		t.Fatal(e)
	}
	saved, e := CompressExisting(path, hash, int64(len(plain)))
	if e != nil || saved <= 0 {
		t.Fatalf("legacy compression failed: %v", e)
	}
	if _, e = os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("verified compressed replacement kept duplicate raw file")
	}
	f, _, e := Open(path, hash, int64(len(plain)))
	if e != nil {
		t.Fatal(e)
	}
	all, e := io.ReadAll(f)
	f.Close()
	if e != nil || !bytes.Equal(all, plain) {
		t.Fatal("legacy conversion changed bytes")
	}
	z, e := os.ReadFile(path + ".gz")
	if e != nil {
		t.Fatal(e)
	}
	z[len(z)-6] ^= 0xff
	if e = os.WriteFile(path+".gz", z, 0600); e != nil {
		t.Fatal(e)
	}
	if f, _, e = Open(path, hash, int64(len(plain))); e == nil {
		f.Close()
		t.Fatal("corrupt gzip accepted")
	}
	noise := make([]byte, 32000)
	if _, e = rand.Read(noise); e != nil {
		t.Fatal(e)
	}
	noiseHash := fmt.Sprintf("%x", sha256.Sum256(noise))
	source := filepath.Join(dir, "noise")
	if e = os.WriteFile(source, noise, 0600); e != nil {
		t.Fatal(e)
	}
	r, e := Install(source, filepath.Join(dir, noiseHash+".bin"), noiseHash, int64(len(noise)), true)
	if e != nil || r.Compressed || r.Bytes != int64(len(noise)) {
		t.Fatalf("compression expanded incompressible bytes: %+v %v", r, e)
	}
	if _, e = Install(source, filepath.Join(dir, "bad.bin"), noiseHash, int64(len(noise)+1), true); e == nil {
		t.Fatal("length mismatch committed")
	}
}
