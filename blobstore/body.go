// Package blobstore keeps immutable body bytes in raw or lossless gzip form.
// Names and integrity hashes always describe the original, uncompressed bytes.
package blobstore

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// File provides bounded-memory seeking over either representation. Compressed
// seeks replay the decoder; no uncompressed temporary file is materialized.
type File struct {
	mu         sync.Mutex
	f          *os.File
	z          *gzip.Reader
	size, pos  int64
	compressed bool
}

func open(path string, compressed bool, length int64) (*File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	out := &File{f: f, compressed: compressed}
	if compressed {
		out.z, err = gzip.NewReader(f)
		if err == nil {
			if len(out.z.Extra) != 12 || string(out.z.Extra[:4]) != "GB01" {
				err = errors.New("正文压缩元数据无效")
			} else {
				n := binary.BigEndian.Uint64(out.z.Extra[4:])
				if n > 1<<50 {
					err = errors.New("正文原长度无效")
				} else {
					out.size = int64(n)
				}
			}
		}
	} else {
		var st os.FileInfo
		st, err = f.Stat()
		if err == nil {
			out.size = st.Size()
		}
	}
	if err == nil && length >= 0 && length != out.size {
		err = errors.New("正文原长度不匹配")
	}
	if err != nil {
		out.Close()
		return nil, err
	}
	return out, nil
}

func verify(f *File, hash string) error {
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, f.size+1))
	if err != nil {
		return err
	}
	if n != f.size || hex.EncodeToString(h.Sum(nil)) != hash {
		return errors.New("正文SHA-256或原长度校验失败")
	}
	_, err = f.Seek(0, io.SeekStart)
	return err
}

// Open accepts old raw files and new .gz files. A damaged representation fails;
// it is never silently substituted with a preview or an unchecked alternate.
func Open(path, hash string, length int64) (*File, int64, error) {
	compressed := false
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		path += ".gz"
		compressed = true
	} else if err != nil {
		return nil, 0, err
	}
	f, err := open(path, compressed, length)
	if err != nil {
		return nil, 0, err
	}
	if err = verify(f, hash); err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, f.size, nil
}

func (f *File) reader() io.Reader {
	if f.compressed {
		return f.z
	}
	return f.f
}
func (f *File) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, e := f.reader().Read(p)
	f.pos += int64(n)
	return n, e
}
func (f *File) seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += f.pos
	case io.SeekEnd:
		offset += f.size
	case io.SeekStart:
	default:
		return 0, errors.New("无效的正文seek模式")
	}
	if offset < 0 {
		return 0, errors.New("正文偏移不能为负数")
	}
	if !f.compressed {
		p, e := f.f.Seek(offset, io.SeekStart)
		if e == nil {
			f.pos = p
		}
		return p, e
	}
	if offset < f.pos {
		if _, e := f.f.Seek(0, io.SeekStart); e != nil {
			return 0, e
		}
		if e := f.z.Reset(f.f); e != nil {
			return 0, e
		}
		f.pos = 0
	}
	n, e := io.CopyN(io.Discard, f.z, offset-f.pos)
	f.pos += n
	if errors.Is(e, io.EOF) && offset > f.size {
		f.pos = offset
		e = nil
	}
	return f.pos, e
}
func (f *File) Seek(offset int64, whence int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seek(offset, whence)
}
func (f *File) ReadAt(p []byte, offset int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if offset < 0 {
		return 0, errors.New("正文偏移不能为负数")
	}
	if !f.compressed {
		return f.f.ReadAt(p, offset)
	}
	saved := f.pos
	if _, e := f.seek(offset, io.SeekStart); e != nil {
		return 0, e
	}
	n, e := io.ReadFull(f.z, p)
	f.pos += int64(n)
	_, restore := f.seek(saved, io.SeekStart)
	if errors.Is(e, io.ErrUnexpectedEOF) {
		e = io.EOF
	}
	return n, errors.Join(e, restore)
}
func (f *File) Close() error {
	if f == nil || f.f == nil {
		return nil
	}
	if f.z != nil {
		_ = f.z.Close()
	}
	return f.f.Close()
}

type Result struct {
	Path       string
	Bytes      int64
	Created    bool
	Compressed bool
}

// Install copies a validated staging file atomically. Existing originals are
// verified and reused. Compression is retained only when it saves space.
func Install(source, path, hash string, length int64, compress bool) (Result, error) {
	if f, _, e := Open(path, hash, length); e == nil {
		f.Close()
		return existing(path)
	} else if !os.IsNotExist(e) {
		return Result{}, e
	}
	return install(source, path, hash, length, compress, false)
}
func existing(path string) (Result, error) {
	compressed := false
	st, e := os.Stat(path)
	if os.IsNotExist(e) {
		path += ".gz"
		compressed = true
		st, e = os.Stat(path)
	}
	if e != nil {
		return Result{}, e
	}
	return Result{Path: path, Bytes: st.Size(), Compressed: compressed}, nil
}
func install(source, path, hash string, length int64, compress, replace bool) (Result, error) {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return Result{}, e
	}
	in, e := os.Open(source)
	if e != nil {
		return Result{}, e
	}
	defer in.Close()
	out, e := os.CreateTemp(filepath.Dir(path), ".body-")
	if e != nil {
		return Result{}, e
	}
	defer func() { out.Close(); os.Remove(out.Name()) }()
	compressed := compress && length >= 1024
	var writer io.Writer = out
	var z *gzip.Writer
	if compressed {
		z, e = gzip.NewWriterLevel(out, gzip.BestSpeed)
		if e != nil {
			return Result{}, e
		}
		extra := make([]byte, 12)
		copy(extra, "GB01")
		binary.BigEndian.PutUint64(extra[4:], uint64(length))
		z.Extra = extra
		writer = z
	}
	h := sha256.New()
	n, e := io.Copy(io.MultiWriter(writer, h), in)
	if z != nil {
		e = errors.Join(e, z.Close())
	}
	if e != nil {
		return Result{}, e
	}
	if n != length || hex.EncodeToString(h.Sum(nil)) != hash {
		return Result{}, errors.New("写入正文的原长度或摘要不匹配")
	}
	st, e := out.Stat()
	if e != nil {
		return Result{}, e
	}
	if compressed && st.Size()+32 >= length {
		if replace {
			return existing(path)
		}
		compressed = false
		if e = out.Truncate(0); e != nil {
			return Result{}, e
		}
		if _, e = out.Seek(0, 0); e != nil {
			return Result{}, e
		}
		if _, e = in.Seek(0, 0); e != nil {
			return Result{}, e
		}
		if _, e = io.Copy(out, in); e != nil {
			return Result{}, e
		}
	}
	if e = out.Sync(); e != nil {
		return Result{}, e
	}
	if e = in.Close(); e != nil {
		return Result{}, e
	}
	if e = out.Close(); e != nil {
		return Result{}, e
	}
	target := path
	if compressed {
		target += ".gz"
	}
	check, e := open(out.Name(), compressed, length)
	if e != nil {
		return Result{}, e
	}
	e = verify(check, hash)
	check.Close()
	if e != nil {
		return Result{}, e
	}
	if e = os.Rename(out.Name(), target); e != nil {
		return Result{}, fmt.Errorf("提交正文: %w", e)
	}
	if e = syncParent(filepath.Dir(target)); e != nil {
		return Result{}, e
	}
	if replace && compressed {
		if e = os.Remove(path); e != nil && !os.IsNotExist(e) {
			return Result{}, e
		}
		if e = syncParent(filepath.Dir(target)); e != nil {
			return Result{}, e
		}
	}
	r, e := existing(path)
	r.Created = true
	return r, e
}

func syncParent(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}

// CompressExisting changes only the representation after verifying a complete
// round trip. Open raw-file handles stay usable; a failed unlink keeps both.
func CompressExisting(path, hash string, length int64) (int64, error) {
	st, e := os.Lstat(path)
	if os.IsNotExist(e) {
		return 0, nil
	}
	if e != nil {
		return 0, e
	}
	if !st.Mode().IsRegular() {
		return 0, errors.New("正文不是普通文件")
	}
	if length < 0 {
		length = st.Size()
	}
	f, _, e := Open(path, hash, length)
	if e != nil {
		return 0, e
	}
	f.Close()
	r, e := install(path, path, hash, length, true, true)
	if e != nil {
		return 0, e
	}
	if r.Compressed {
		if e = os.Chtimes(r.Path, st.ModTime(), st.ModTime()); e != nil {
			return 0, e
		}
	}
	return st.Size() - r.Bytes, nil
}
