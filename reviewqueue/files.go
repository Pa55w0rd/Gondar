package reviewqueue

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func openQueue(path string) (*os.Root, error) {
	if !queuePlatform() || !filepath.IsAbs(path) || path != filepath.Clean(path) || len(path) > 4096 {
		return nil, ErrUnavailable
	}
	// Check existing prefixes before making directories, then create from a
	// trusted open directory handle. Never MkdirAll through an unchecked link.
	ancestor := path
	for p := path; ; p = filepath.Dir(p) {
		st, err := os.Lstat(p)
		if err == nil && st.Mode()&os.ModeSymlink != 0 {
			return nil, ErrUnavailable
		}
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	for {
		if _, err := os.Lstat(ancestor); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		ancestor = filepath.Dir(ancestor)
	}
	base, err := os.OpenRoot(ancestor)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	st, err := base.Stat(".")
	if err != nil || !safeQueueParent(st) {
		return nil, ErrUnavailable
	}
	rel, err := filepath.Rel(ancestor, path)
	if err != nil {
		return nil, err
	}
	if rel != "." {
		current := ""
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			current = filepath.Join(current, part)
			if err = base.Mkdir(current, 0700); err != nil && !os.IsExist(err) {
				return nil, err
			}
			st, err = base.Lstat(current)
			if err != nil || !safeQueueParent(st) {
				return nil, ErrUnavailable
			}
		}
	}
	r, err := base.OpenRoot(rel)
	if err != nil {
		return nil, err
	}
	if err = secureQueue(r); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

const queueEntryLimit = 256

func queueEntries(r *os.Root) ([]os.DirEntry, error) {
	f, err := r.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(queueEntryLimit + 1)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(entries) > queueEntryLimit {
		return nil, ErrUnavailable
	}
	return entries, nil
}

func initializeQueue(r *os.Root) error {
	var format struct {
		Version int `json:"version"`
	}
	if err := readJSON(r, "queue.json", &format, 64); os.IsNotExist(err) {
		entries, err := queueEntries(r)
		if err != nil {
			return err
		}
		if len(entries) > 0 {
			marker := false
			for _, entry := range entries {
				if entry.Name() == "queue.json" {
					marker = true
				}
			}
			if !marker {
				return ErrUnavailable
			}
		} else {
			f, err := r.OpenFile("queue.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil && !os.IsExist(err) {
				return err
			}
			if err == nil {
				_, writeErr := f.WriteString(`{"version":1}`)
				if writeErr == nil {
					writeErr = f.Sync()
				}
				closeErr := f.Close()
				if writeErr != nil {
					return writeErr
				}
				if closeErr != nil {
					return closeErr
				}
				if err = syncQueue(r); err != nil {
					return err
				}
			}
		}
	}
	// A concurrent initializer may have created but not finished the small marker.
	until := now().Add(time.Second)
	for {
		err := readJSON(r, "queue.json", &format, 64)
		if err == nil {
			if format.Version != 1 {
				return ErrUnavailable
			}
			break
		}
		if now().After(until) {
			return ErrUnavailable
		}
		time.Sleep(10 * time.Millisecond)
	}
	entries, err := queueEntries(r)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		job := idPattern.MatchString(name)
		known := name == "queue.json" || name == "worker.json" || name == "uid.json" || name == "worker.lock"
		for _, base := range []string{"worker.json", "uid.json"} {
			if middle, ok := strings.CutPrefix(name, base+"."); ok {
				if id, ok := strings.CutSuffix(middle, ".tmp"); ok && idPattern.MatchString(id) {
					known = true
				}
			}
		}
		if !job && !known {
			return ErrUnavailable
		}
		st, err := r.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !safeQueueEntry(st, job) {
			return ErrUnavailable
		}
	}
	return nil
}

func writeJSON(r *os.Root, path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > MaxRequest {
		return ErrProtocol
	}
	id, err := randomID()
	if err != nil {
		return err
	}
	tmp := path + "." + id + ".tmp"
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer r.Remove(tmp)
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = r.Rename(tmp, path); err != nil {
		return err
	}
	return syncQueue(r)
}

func readJSON(r *os.Root, path string, v any, limit int) error {
	st, err := r.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 || st.Size() > int64(limit) {
		return ErrProtocol
	}
	f, err := r.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return err
	}
	return strictJSON(b, v, limit)
}

func fresh(r *os.Root, path, instance string) bool {
	var h heartbeat
	return readJSON(r, path, &h, 1024) == nil && h.Instance == instance && !h.At.IsZero() && h.At.After(now().Add(-parentGrace)) && h.At.Before(now().Add(parentGrace))
}

func removeJob(r *os.Root, id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid queue job")
	}
	return r.RemoveAll(id)
}
