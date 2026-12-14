package traffic

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gondar/blobstore"
	"gondar/db"
)

type StoragePolicy struct {
	RetentionDays int   `json:"retention_days"`
	MaxBytes      int64 `json:"max_bytes"`
	Compress      bool  `json:"compress"`
	WarnPercent   int   `json:"warn_percent"`
}

func DefaultStoragePolicy() StoragePolicy {
	return StoragePolicy{RetentionDays: 3, MaxBytes: 20_000_000_000, Compress: true, WarnPercent: 80}
}
func (p StoragePolicy) Validate() error {
	if p.RetentionDays < 1 || p.RetentionDays > 3650 {
		return errors.New("普通流量保留天数须为1至3650的整数")
	}
	if p.MaxBytes < 1<<20 || p.MaxBytes > 1<<50 {
		return errors.New("流量存储上限须为1MiB至1PiB的整数字节值")
	}
	if p.WarnPercent < 1 || p.WarnPercent > 99 {
		return errors.New("容量告警阈值须为1至99的整数百分比")
	}
	return nil
}

type StorageStatus struct {
	Policy               StoragePolicy `json:"policy"`
	Managed              bool          `json:"managed"`
	CheckedAt            int64         `json:"checked_at"`
	TrafficBytes         int64         `json:"traffic_bytes"`
	EvidenceBytes        int64         `json:"evidence_bytes"`
	UsedBytes            int64         `json:"used_bytes"`
	FreeBytes            uint64        `json:"free_bytes"`
	ProtectedExchanges   int64         `json:"protected_exchanges"`
	ProtectedTasks       int           `json:"protected_tasks"`
	DeletedExchanges     int64         `json:"deleted_exchanges"`
	CompressedSavedBytes int64         `json:"compressed_saved_bytes"`
	DroppedStorage       int64         `json:"dropped_storage"`
	Warning              bool          `json:"warning"`
	Paused               bool          `json:"paused"`
	Reason               string        `json:"reason"`
	Error                string        `json:"error,omitempty"`
}
type storageGovernance struct {
	policyMu      sync.RWMutex
	freeSpace     func(string) (uint64, error)
	mu            sync.Mutex
	policy        StoragePolicy
	status        StorageStatus
	guard         func(context.Context, func(db.TrafficProtection) error) error
	extraUsage    func() (int64, error)
	nonIndexBytes int64
	wake          chan struct{}
	running       atomic.Bool
}

var errStorageBusy = errors.New("流量写入繁忙，本次维护延后")

func (t *Traffic) ConfigureStorage(p StoragePolicy, guard func(context.Context, func(db.TrafficProtection) error) error, extra func() (int64, error)) {
	t.storage.mu.Lock()
	defer t.storage.mu.Unlock()
	t.storage.policy = p
	t.storage.guard = guard
	t.storage.extraUsage = extra
	if t.storage.freeSpace == nil {
		t.storage.freeSpace = availableDiskSpace
	}
	if t.storage.wake == nil {
		t.storage.wake = make(chan struct{}, 1)
	}
	t.storage.status.Policy = p
	t.storage.status.Managed = true
	t.storage.status.Paused = true
	t.storage.status.Reason = "checking"
}
func (t *Traffic) SetStoragePolicy(p StoragePolicy) {
	_ = t.UpdateStoragePolicy(p, func() error { return nil })
}

// Policy persistence waits for a sweep using the preceding retention policy.
func (t *Traffic) UpdateStoragePolicy(p StoragePolicy, persist func() error) error {
	t.storage.policyMu.Lock()
	defer t.storage.policyMu.Unlock()
	if e := persist(); e != nil {
		return e
	}
	t.storage.mu.Lock()
	t.storage.policy = p
	t.storage.status.Policy = p
	t.storage.mu.Unlock()
	t.RequestStorageCheck()
	return nil
}
func (t *Traffic) StorageStatus() StorageStatus {
	t.storage.mu.Lock()
	defer t.storage.mu.Unlock()
	return t.storage.status
}
func (t *Traffic) CompressionEnabled() bool {
	t.storage.mu.Lock()
	defer t.storage.mu.Unlock()
	return t.storage.guard != nil && t.storage.policy.Compress
}
func (t *Traffic) RequestStorageCheck() {
	t.storage.mu.Lock()
	wake := t.storage.wake
	t.storage.mu.Unlock()
	if wake != nil {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

// DiskUsage does not follow links or devices. Uncertain accounting is an error,
// so a failed filesystem scan can never authorize deletion or recording.
func DiskUsage(root string) (int64, error) {
	var size int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if os.IsNotExist(err) && path == root {
			return nil
		}
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("存储目录含链接，未进行容量推定: %s", path)
		}
		if d.IsDir() {
			return nil
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if !info.Mode().IsRegular() {
			return errors.New("存储目录含特殊文件")
		}
		size += info.Size()
		return nil
	})
	return size, err
}
func (t *Traffic) NoteEvidenceStorage(delta int64) {
	t.storage.mu.Lock()
	defer t.storage.mu.Unlock()
	if t.storage.guard == nil {
		return
	}
	t.storage.status.EvidenceBytes += delta
	if t.storage.status.EvidenceBytes < 0 {
		t.storage.status.EvidenceBytes = 0
	}
	t.storage.status.UsedBytes = t.storage.status.TrafficBytes + t.storage.status.EvidenceBytes
}
func (t *Traffic) noteTrafficStorage(delta int64) {
	t.storage.mu.Lock()
	defer t.storage.mu.Unlock()
	t.storage.nonIndexBytes += delta
}
func (t *Traffic) setStoragePause(reason, detail string) {
	t.storage.mu.Lock()
	changed := !t.storage.status.Paused || t.storage.status.Reason != reason
	t.storage.status.Paused = true
	t.storage.status.Warning = true
	t.storage.status.Reason = reason
	t.storage.status.Error = detail
	t.storage.mu.Unlock()
	if changed {
		log.Printf("[traffic-storage] 已暂停新增录制：%s；%s；既有证据保留", reason, detail)
	}
}
func (t *Traffic) storageAdmission(cost int64) bool {
	index := t.indexBytes()
	t.storage.mu.Lock()
	if t.storage.guard == nil {
		t.storage.mu.Unlock()
		return true
	}
	freeFn := t.storage.freeSpace
	t.storage.mu.Unlock()
	free, e := freeFn(t.dir)
	if e != nil || free < uint64(max(cost, 0))*3+(128<<20) {
		detail := "可用磁盘空间不足以安全保存完整交换"
		if e != nil {
			detail = e.Error()
		}
		t.setStoragePause("disk_space", detail)
		t.storage.mu.Lock()
		t.storage.status.FreeBytes = free
		t.storage.status.DroppedStorage++
		t.storage.mu.Unlock()
		t.captureLastLoss.Store(time.Now().Unix())
		t.RequestStorageCheck()
		return false
	}
	t.storage.mu.Lock()
	t.storage.status.FreeBytes = free
	t.storage.status.TrafficBytes = t.storage.nonIndexBytes + index
	t.storage.status.UsedBytes = t.storage.status.TrafficBytes + t.storage.status.EvidenceBytes
	blocked := t.storage.status.Paused || t.storage.status.CheckedAt == 0
	over := cost < 0 || cost > t.storage.policy.MaxBytes-t.storage.status.UsedBytes
	if blocked || over {
		t.storage.status.DroppedStorage++
		t.captureLastLoss.Store(time.Now().Unix())
		t.storage.mu.Unlock()
		if over {
			t.setStoragePause("capacity", "需要为完整交换与索引保留空间")
		}
		t.RequestStorageCheck()
		return false
	}
	t.storage.mu.Unlock()
	return true
}

// The precommit page count includes the new index pages. WAL/checkpoint and
// compression staging need transient filesystem headroom beyond the quota.
func (t *Traffic) storageCommitAllowed(tx *sql.Tx) bool {
	t.storage.mu.Lock()
	managed := t.storage.guard != nil
	p := t.storage.policy
	extra := t.storage.status.EvidenceBytes
	nonIndex := t.storage.nonIndexBytes
	t.storage.mu.Unlock()
	if !managed {
		return true
	}
	var pages, pageSize int64
	if e := tx.QueryRow(`PRAGMA page_count`).Scan(&pages); e != nil {
		t.setStoragePause("accounting_error", e.Error())
		return false
	}
	if e := tx.QueryRow(`PRAGMA page_size`).Scan(&pageSize); e != nil {
		t.setStoragePause("accounting_error", e.Error())
		return false
	}
	// Count the larger committed/projected index plus the current WAL. This is
	// deliberately conservative; it never relies on an optimistic compression ratio.
	var cacheSize int64
	if e := tx.QueryRow(`PRAGMA cache_size`).Scan(&cacheSize); e != nil {
		t.setStoragePause("accounting_error", e.Error())
		return false
	}
	cacheBytes := cacheSize * pageSize
	if cacheSize < 0 {
		cacheBytes = -cacheSize * 1024
	}
	base := filepath.Join(t.dir, "_index", "index.sqlite")
	baseInfo, e := os.Stat(base)
	if e != nil {
		t.setStoragePause("accounting_error", e.Error())
		return false
	}
	projected := max(pages*pageSize, baseInfo.Size()) + max(t.indexBytes()-baseInfo.Size(), 0) + max(cacheBytes, pageSize*2)
	projected += (max(cacheBytes, pageSize*2)/pageSize+1)*24 + 32
	if projected+nonIndex+extra > p.MaxBytes {
		t.setStoragePause("capacity", "完整交换与索引超过存储上限，未提交截断记录")
		t.storage.mu.Lock()
		t.storage.status.DroppedStorage++
		t.storage.mu.Unlock()
		t.RequestStorageCheck()
		return false
	}
	return true
}
func (t *Traffic) refreshStorageAfterRecord() {
	t.storage.mu.Lock()
	defer t.storage.mu.Unlock()
	if t.storage.guard == nil {
		return
	}
	t.storage.status.TrafficBytes = t.storage.nonIndexBytes + t.indexBytes()
	t.storage.status.UsedBytes = t.storage.status.TrafficBytes + t.storage.status.EvidenceBytes
	wasWarning := t.storage.status.Warning
	t.storage.status.Warning = t.storage.status.UsedBytes >= t.storage.policy.MaxBytes*int64(t.storage.policy.WarnPercent)/100
	if !wasWarning && t.storage.status.Warning {
		log.Printf("[traffic-storage] 容量告警：已用%d字节，上限%d字节，受保护证据不会自动删除", t.storage.status.UsedBytes, t.storage.policy.MaxBytes)
	}
}

func (t *Traffic) MaintainStorage(ctx context.Context, now time.Time) error {
	if !t.storage.running.CompareAndSwap(false, true) {
		return nil
	}
	defer t.storage.running.Store(false)
	t.storage.policyMu.RLock()
	defer t.storage.policyMu.RUnlock()
	t.storage.mu.Lock()
	guard, extra, p := t.storage.guard, t.storage.extraUsage, t.storage.policy
	wasPaused := t.storage.status.Paused && t.storage.status.Reason == "capacity"
	t.storage.mu.Unlock()
	if guard == nil {
		return nil
	}
	err := guard(ctx, func(protection db.TrafficProtection) error {
		if !t.wmu.TryLock() {
			return errStorageBusy
		}
		defer t.wmu.Unlock()
		evidenceBytes := int64(0)
		if extra != nil {
			var e error
			evidenceBytes, e = extra()
			if e != nil {
				return e
			}
		}
		trafficBytes, e := DiskUsage(t.dir)
		if e != nil {
			return e
		}
		saved := int64(0)
		if p.Compress {
			saved, e = t.compressStorageBlobs(ctx, 32<<20)
			if e != nil {
				return e
			}
			if saved > 0 {
				trafficBytes, e = DiskUsage(t.dir)
				if e != nil {
					return e
				}
			}
		}
		type row struct {
			id, host string
			ts       int64
		}
		var eligible []row
		var protected int64
		rows, e := t.db.QueryContext(ctx, `SELECT id,COALESCE(host,''),COALESCE(ts,0) FROM exchanges ORDER BY ts,id`)
		if e != nil {
			return e
		}
		for rows.Next() {
			var r row
			if e = rows.Scan(&r.id, &r.host, &r.ts); e != nil {
				rows.Close()
				return e
			}
			if protection.Protects(r.id, r.host, r.ts) {
				protected++
			} else {
				if len(eligible) < 1024 {
					eligible = append(eligible, r)
				}
			}
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		pressure := trafficBytes+evidenceBytes >= p.MaxBytes || wasPaused
		var ids []any
		cutoff := now.Add(-time.Duration(p.RetentionDays) * 24 * time.Hour).Unix()
		for _, r := range eligible {
			if len(ids) >= 1024 {
				break
			}
			if r.ts < cutoff || pressure {
				ids = append(ids, r.id)
			}
		}
		deleted := int64(0)
		if len(ids) > 0 {
			marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
			tx, e := t.db.BeginTx(ctx, nil)
			if e != nil {
				return e
			}
			defer tx.Rollback()
			deleted, e = t.deleteWhere(tx, "id IN ("+marks+")", ids...)
			if e != nil {
				return e
			}
			if e = ctx.Err(); e != nil {
				return e
			}
			if e = tx.Commit(); e != nil {
				return e
			}
			if e = t.gcBlobs(); e != nil {
				return e
			}
			t.reclaim()
			trafficBytes, e = DiskUsage(t.dir)
			if e != nil {
				return e
			}
		}
		used := trafficBytes + evidenceBytes
		if used >= p.MaxBytes {
			t.reclaim()
		}
		t.storage.mu.Lock()
		defer t.storage.mu.Unlock()
		if t.storage.policy != p {
			return nil
		}
		free, e := t.storage.freeSpace(t.dir)
		if e != nil {
			return e
		}
		old := t.storage.status
		t.storage.nonIndexBytes = trafficBytes - t.indexBytes()
		paused := used >= p.MaxBytes || (wasPaused && used > p.MaxBytes*90/100) || free < 128<<20
		t.storage.status = StorageStatus{Policy: p, Managed: true, CheckedAt: now.Unix(), TrafficBytes: trafficBytes, EvidenceBytes: evidenceBytes, UsedBytes: used, FreeBytes: free, ProtectedExchanges: protected, ProtectedTasks: protection.Tasks, DeletedExchanges: old.DeletedExchanges + deleted, CompressedSavedBytes: old.CompressedSavedBytes + saved, DroppedStorage: old.DroppedStorage, Warning: used >= p.MaxBytes*int64(p.WarnPercent)/100, Paused: paused}
		if paused {
			t.storage.status.Reason = "capacity"
			if free < 128<<20 {
				t.storage.status.Reason = "disk_space"
				t.storage.status.Error = "可用磁盘空间低于128MiB安全余量"
			}
		}
		if old.Paused != paused || old.Warning != t.storage.status.Warning {
			log.Printf("[traffic-storage] used=%d limit=%d warning=%t paused=%t protected=%d deleted=%d", used, p.MaxBytes, t.storage.status.Warning, paused, protected, deleted)
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStorageBusy) && !errors.Is(err, context.Canceled) {
		t.setStoragePause("protection_unavailable", err.Error())
	}
	return err
}

func (t *Traffic) RunStorage(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	t.storage.mu.Lock()
	wake := t.storage.wake
	t.storage.mu.Unlock()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.closed:
			return
		case <-ticker.C:
		case <-wake:
		}
		if time.Since(last) < 10*time.Second {
			continue
		}
		last = time.Now()
		step, cancel := context.WithTimeout(ctx, 20*time.Second)
		_ = t.MaintainStorage(step, time.Now())
		cancel()
	}
}
func (t *Traffic) compressStorageBlobs(ctx context.Context, budget int64) (int64, error) {
	rows, e := t.db.QueryContext(ctx, `SELECT hash FROM blob_refs GROUP BY hash ORDER BY hash`)
	if e != nil {
		return 0, e
	}
	var hashes []string
	for rows.Next() {
		var h string
		if e = rows.Scan(&h); e != nil {
			rows.Close()
			return 0, e
		}
		hashes = append(hashes, h)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return 0, e
	}
	var saved int64
	for _, h := range hashes {
		if e = ctx.Err(); e != nil {
			return saved, e
		}
		path, e := t.blobPath(h)
		if e != nil {
			return saved, e
		}
		if strings.HasSuffix(path, ".gz") {
			continue
		}
		st, e := os.Stat(path)
		if e != nil {
			return saved, e
		}
		if st.Size() > budget {
			continue
		}
		n, e := blobstore.CompressExisting(path, h, st.Size())
		if e != nil {
			return saved, e
		}
		saved += n
		budget -= st.Size()
		if budget <= 0 {
			break
		}
	}
	return saved, nil
}
