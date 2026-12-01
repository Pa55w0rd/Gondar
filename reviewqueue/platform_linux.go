//go:build linux

package reviewqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var errUncontained = errors.New("CLI任务子进程未收敛")

func secureConfig(path string) error {
	if !filepath.IsAbs(path) {
		return ErrUnavailable
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != filepath.Clean(path) {
		return ErrUnavailable
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != 0 || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 {
		return ErrUnavailable
	}
	return nil
}

func checkIsolation() error {
	if os.Geteuid() != 0 || os.Getpid() != 1 {
		return fmt.Errorf("离线复核worker必须作为隔离Linux PID 1以root启动")
	}
	self, err := os.Readlink("/proc/self")
	if err != nil || self != "1" {
		return fmt.Errorf("复核worker的proc必须属于当前PID命名空间")
	}
	ifs, err := net.Interfaces()
	if err != nil || len(ifs) == 0 {
		return fmt.Errorf("无法核实网络隔离")
	}
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 {
			return fmt.Errorf("复核worker存在非回环网络接口")
		}
	}
	return nil
}

func secureQueue(r *os.Root) error {
	if os.Geteuid() != 0 {
		return ErrUnavailable
	}
	st, err := r.Stat(".")
	if err != nil {
		return err
	}
	info, ok := st.Sys().(*syscall.Stat_t)
	if !ok || info.Uid != 0 || st.Mode().Perm()&0022 != 0 {
		return ErrUnavailable
	}
	if err = initializeQueue(r); err != nil {
		return err
	}
	if err = r.Chmod(".", 0700); err != nil {
		return err
	}
	st, err = r.Stat(".")
	if err != nil || st.Mode().Perm() != 0700 {
		return ErrUnavailable
	}
	return nil
}

func queuePlatform() bool { return os.Geteuid() == 0 }
func safeQueueParent(st os.FileInfo) bool {
	if st == nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return false
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && s.Uid == 0 && (st.Mode().Perm()&0022 == 0 || st.Mode()&os.ModeSticky != 0)
}
func safeQueueEntry(st os.FileInfo, dir bool) bool {
	if st.Mode()&os.ModeSymlink != 0 || st.IsDir() != dir || (!dir && !st.Mode().IsRegular()) || st.Mode().Perm()&0022 != 0 {
		return false
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && s.Uid == 0
}

func syncQueue(r *os.Root) error {
	f, err := r.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func lockQueue(r *os.Root) (func(), error) {
	f, err := r.OpenFile("worker.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("队列已有worker")
	}
	return func() { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN); f.Close() }, nil
}

func nextUID(r *os.Root) (uint32, error) {
	var n uint32 = 200000
	var saved struct {
		Next uint32 `json:"next"`
	}
	if err := readJSON(r, "uid.json", &saved, 1024); err == nil {
		n = saved.Next
	} else if !os.IsNotExist(err) {
		return 0, err
	}
	if n < 200000 || n >= 1000000000 {
		return 0, fmt.Errorf("复核身份分配已耗尽")
	}
	saved.Next = n + 1
	if err := writeJSON(r, "uid.json", saved); err != nil {
		return 0, err
	}
	return n, nil
}

func openProgram(argv []string) (*os.File, error) {
	if len(argv) == 0 || len(argv) > 64 || !filepath.IsAbs(argv[0]) {
		return nil, fmt.Errorf("CLI argv必须使用管理员预配置的绝对程序路径")
	}
	for _, a := range argv {
		if len(a) > 8192 || strings.ContainsRune(a, 0) {
			return nil, ErrProtocol
		}
	}
	real, err := filepath.EvalSymlinks(argv[0])
	if err != nil || real != filepath.Clean(argv[0]) {
		return nil, fmt.Errorf("CLI程序路径不能包含符号链接")
	}
	f, err := os.Open(argv[0])
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != 0 || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 || st.Mode().Perm()&0022 != 0 || st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		f.Close()
		return nil, fmt.Errorf("CLI程序必须为root拥有且不可由任务身份修改的普通可执行文件")
	}
	return f, nil
}

func startNoNewPrivileges(cmd *exec.Cmd) error {
	// prctl is per-thread. Keep fork/exec on precisely the checked thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	return cmd.Start()
}

func cleanEnv(home, tmp string) []string {
	return []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8", "LC_ALL=C.UTF-8", "HOME=" + home, "TMPDIR=" + tmp, "TMP=" + tmp, "TEMP=" + tmp}
}

type identityProbe struct {
	UID, GID        int
	Groups          []int
	NoNewPrivileges bool
	NoCapabilities  bool
}

func noCapabilities() bool {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	seen := 0
	for _, line := range strings.Split(string(b), "\n") {
		for _, key := range []string{"CapEff:", "CapPrm:", "CapAmb:"} {
			if strings.HasPrefix(line, key) {
				seen++
				value := strings.TrimSpace(strings.TrimPrefix(line, key))
				if strings.Trim(value, "0") != "" {
					return false
				}
			}
		}
	}
	return seen == 3
}

// Internal is recognized before the normal application/PG/JWT initialization.
// An unprivileged caller can only print its own already-applied identity.
func Internal(args []string) (bool, error) {
	if len(args) == 0 || (args[0] != "review-worker-probe" && args[0] != "review-worker-exec") {
		return false, nil
	}
	if (args[0] == "review-worker-probe" && len(args) != 2) || (args[0] == "review-worker-exec" && len(args) != 3) {
		return true, ErrProtocol
	}
	n, err := strconv.Atoi(args[1])
	if err != nil || n < 200000 {
		return true, ErrProtocol
	}
	groups, err := os.Getgroups()
	if err != nil {
		return true, err
	}
	nnp, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0)
	if err != nil || os.Getuid() != n || os.Geteuid() != n || os.Getgid() != n || len(groups) != 0 || nnp != 1 || !noCapabilities() {
		return true, fmt.Errorf("实际降权/禁止提权探针未通过")
	}
	if args[0] == "review-worker-exec" {
		var argv []string
		if strictJSON([]byte(args[2]), &argv, 64<<10) != nil || len(argv) == 0 {
			return true, ErrProtocol
		}
		dir := os.NewFile(3, "job-work")
		program := os.NewFile(4, "cli-program")
		defer dir.Close()
		defer program.Close()
		d, err := dir.Stat()
		if err != nil {
			return true, err
		}
		p, err := program.Stat()
		if err != nil {
			return true, err
		}
		in, err := os.Stdin.Stat()
		if err != nil {
			return true, err
		}
		mode, err := unix.FcntlInt(os.Stdin.Fd(), unix.F_GETFL, 0)
		if err != nil || mode&unix.O_ACCMODE != unix.O_RDONLY || !d.IsDir() || d.Sys().(*syscall.Stat_t).Uid != uint32(n) || !p.Mode().IsRegular() || p.Sys().(*syscall.Stat_t).Uid != 0 || p.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 || p.Mode().Perm()&0022 != 0 || in.Sys().(*syscall.Stat_t).Uid != 0 || in.Mode().Perm() != 0400 {
			return true, ErrUnavailable
		}
		if err = syscall.Fchdir(3); err != nil {
			return true, err
		}
		return true, syscall.Exec("/proc/self/fd/4", argv, cleanEnv("/proc/self/fd/3/home", "/proc/self/fd/3/tmp"))
	}
	return true, json.NewEncoder(os.Stdout).Encode(identityProbe{UID: n, GID: n, Groups: groups, NoNewPrivileges: true, NoCapabilities: true})
}

func probeIdentity(ctx context.Context, uid uint32) error {
	cmd := exec.CommandContext(ctx, "/proc/self/exe", "review-worker-probe", strconv.FormatUint(uint64(uid), 10))
	cmd.Env = cleanEnv("/", "/")
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid, Groups: []uint32{}}, Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.WaitDelay = time.Second
	var output limitedBuffer
	output.limit = 2048
	cmd.Stdout = &output
	cmd.Stderr = io.Discard
	if err := startNoNewPrivileges(cmd); err != nil {
		return err
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("实际降权探针失败: %w", err)
	}
	var p identityProbe
	if strictJSON(output.bytes(), &p, 2048) != nil || p.UID != int(uid) || p.GID != int(uid) || !p.NoNewPrivileges || !p.NoCapabilities || len(p.Groups) != 0 {
		return ErrUnavailable
	}
	return nil
}

type limitedBuffer struct {
	mu     sync.Mutex
	b      []byte
	limit  int
	cancel context.CancelFunc
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.b)+len(p) > b.limit {
		if b.cancel != nil {
			b.cancel()
		}
		return 0, fmt.Errorf("CLI输出超过上限")
	}
	b.b = append(b.b, p...)
	return len(p), nil
}
func (b *limitedBuffer) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.b...)
}

func execute(parent context.Context, r *os.Root, cfg Config, program *os.File, req Request, uid uint32) (*CLIResult, error) {
	work := req.Nonce + "/work"
	if err := r.Mkdir(work, 0700); err != nil {
		return nil, err
	}
	canRemove := true
	defer func() {
		if canRemove {
			_ = r.RemoveAll(work)
		}
	}()
	for _, dir := range []string{work, work + "/home", work + "/tmp"} {
		if dir != work {
			if err := r.Mkdir(dir, 0700); err != nil {
				return nil, err
			}
		}
		if err := r.Chown(dir, int(uid), int(uid)); err != nil {
			return nil, err
		}
		st, err := r.Stat(dir)
		if err != nil {
			return nil, err
		}
		owner, ok := st.Sys().(*syscall.Stat_t)
		if !ok || owner.Uid != uid || st.Mode().Perm() != 0700 {
			return nil, fmt.Errorf("任务文件系统不能实施UID隔离")
		}
	}
	dir, err := r.Open(work)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	input, err := r.Open(req.Nonce + "/request.json")
	if err != nil {
		return nil, err
	}
	defer input.Close()
	ctx, cancel := context.WithTimeout(parent, time.Duration(req.CallLimitNS))
	defer cancel()
	argv, _ := json.Marshal(cfg.Argv)
	cmd := exec.CommandContext(ctx, "/proc/self/exe", "review-worker-exec", strconv.FormatUint(uint64(uid), 10), string(argv))
	cmd.ExtraFiles = []*os.File{dir, program}
	cmd.Stdin = input
	cmd.Env = cleanEnv("/proc/self/fd/3/home", "/proc/self/fd/3/tmp")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL, Credential: &syscall.Credential{Uid: uid, Gid: uid, Groups: []uint32{}}}
	stdout := &limitedBuffer{limit: MaxResult, cancel: cancel}
	stderr := &limitedBuffer{limit: 8192, cancel: cancel}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = time.Second
	if err = startNoNewPrivileges(cmd); err != nil {
		return nil, err
	}
	canRemove = false
	err = cmd.Wait()
	// Even a successful CLI may leave descendants or create a new session. The
	// verified private PID namespace and never-reused UID make this cleanup local.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if cleanErr := reapUID(uid); cleanErr != nil {
		return nil, fmt.Errorf("%w: %v", errUncontained, cleanErr)
	}
	canRemove = true
	if ctx.Err() == context.DeadlineExceeded && parent.Err() == nil {
		return nil, ErrCallTimeout
	}
	if err != nil || parent.Err() != nil {
		return nil, ErrExecution
	}
	return validResult(stdout.bytes(), req.Identity)
}

func reapUID(uid uint32) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return err
		}
		found := false
		for _, e := range entries {
			pid, err := strconv.Atoi(e.Name())
			if err != nil || pid <= 1 {
				continue
			}
			st, err := os.Stat("/proc/" + e.Name())
			if err != nil {
				continue
			}
			owner, ok := st.Sys().(*syscall.Stat_t)
			if ok && owner.Uid == uid {
				found = true
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		for {
			var status syscall.WaitStatus
			pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
			if err != nil || pid <= 0 {
				break
			}
		}
		if !found {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("任务子进程未收敛，worker必须退出")
		}
		time.Sleep(10 * time.Millisecond) // bounded process reap, not a model runtime cap
	}
}
