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
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if handled, err := Internal(os.Args[1:]); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "__worker_fixture" {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
		defer stop()
		err := Run(ctx, Config{Queue: os.Args[2], Argv: []string{os.Args[3], "__cli_fixture", os.Args[4]}})
		if err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "__cli_fixture" {
		cliFixture(os.Args[2])
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "__producer_fixture" {
		_, _, err := (Client{Queue: os.Args[2], CallLimit: time.Hour}).Review(context.Background(), 1, strings.Repeat("a", 64), "合成", json.RawMessage(`{}`))
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "__grandchild_fixture" {
		for {
			time.Sleep(time.Hour)
		}
	}
	os.Exit(m.Run())
}

func cliFixture(mode string) {
	var req Request
	b, _ := io.ReadAll(io.LimitReader(os.Stdin, MaxRequest+1))
	if strictJSON(b, &req, MaxRequest) != nil {
		os.Exit(2)
	}
	if os.Getuid() == 0 || os.Getuid() != os.Getgid() || os.Getenv("GONDAR_FIXTURE_SECRET") != "" {
		os.Exit(3)
	}
	st, err := os.Stdin.Stat()
	if err != nil || st.Mode().Perm() != 0400 || st.Sys().(*syscall.Stat_t).Uid != 0 {
		os.Exit(4)
	}
	if _, err = os.Stdin.Write([]byte("mutate")); err == nil {
		os.Exit(5)
	}
	switch mode {
	case "hang":
		cmd := exec.Command("/proc/self/exe", "__grandchild_fixture", req.Nonce)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if cmd.Start() != nil {
			os.Exit(6)
		}
		_ = os.WriteFile("child-ready", []byte(req.Nonce), 0600)
		for {
			time.Sleep(time.Hour)
		}
	case "cross":
		var material struct {
			Foreign string `json:"foreign"`
		}
		_ = json.Unmarshal(req.Material, &material)
		if _, err := os.ReadFile(material.Foreign); err == nil {
			os.Exit(7)
		}
		if os.Symlink(material.Foreign, "cross-link") != nil {
			os.Exit(8)
		}
		if _, err := os.ReadFile("cross-link"); err == nil {
			os.Exit(9)
		}
	case "oversize":
		_, _ = os.Stdout.Write([]byte(strings.Repeat("x", MaxResult+1)))
		return
	}
	out := CLIResult{Version: 1, Identity: req.Identity, Review: Review{State: "insufficient", Reason: fmt.Sprintf("合成离线复核，身份%d", os.Getuid())}}
	switch mode {
	case "old_nonce":
		out.Nonce = strings.Repeat("f", 64)
	case "old_snapshot":
		out.Snapshot = strings.Repeat("f", 64)
	case "cost":
		n := 0.125
		out.CostUSD = &n
	}
	if mode == "schema" {
		fmt.Fprintf(os.Stdout, `{"version":1,"task_id":42}`)
		return
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
	if mode == "duplicate" {
		_ = json.NewEncoder(os.Stdout).Encode(out)
	}
}

func isolatedFixture(t *testing.T, mode string) (Client, *os.Root, context.CancelFunc) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("需要显式root隔离验收")
	}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 {
			t.Skip("只在独立unshare --net内运行")
		}
	}
	dir := t.TempDir()
	queue := filepath.Join(dir, "queue")
	r, err := openQueue(queue)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "fixture")
	if err = os.WriteFile(program, data, 0555); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, "/usr/bin/unshare", "--mount", "--pid", "--fork", "--mount-proc", "--kill-child=SIGKILL", self, "__worker_fixture", queue, program, mode)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = time.Second
	var stderr limitedBuffer
	stderr.limit = 8192
	cmd.Stderr = &stderr
	cmd.Env = append(os.Environ(), "GONDAR_FIXTURE_SECRET=must-not-reach-cli")
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("隔离worker退出未收敛")
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		var h heartbeat
		if readJSON(r, "worker.json", &h, 1024) == nil && fresh(r, "worker.json", h.Instance) {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("worker启动失败: %v %s", err, stderr.bytes())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker未就绪: %s", stderr.bytes())
		}
		time.Sleep(20 * time.Millisecond)
	}
	return Client{Queue: queue, CallLimit: time.Minute}, r, cancel
}

func waitQueueEmpty(t *testing.T, r *os.Root) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		f, _ := r.Open(".")
		entries, _ := f.ReadDir(-1)
		f.Close()
		pending := false
		for _, e := range entries {
			if idPattern.MatchString(e.Name()) {
				pending = true
			}
		}
		if !pending {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("父/worker ACK后仍残留输入副本")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOfflineWorkerSuccessCostAndFreshIdentities(t *testing.T) {
	c, r, _ := isolatedFixture(t, "cost")
	var last string
	for i := 0; i < 2; i++ {
		review, receipt, err := c.Review(t.Context(), i+1, strings.Repeat("a", 64), "合成指令", json.RawMessage(`{}`))
		if err != nil || receipt.CostUSD == nil || *receipt.CostUSD != 0.125 || review.Reason == last {
			t.Fatalf("真实降权任务失败或重用身份: %+v %+v %v", review, receipt, err)
		}
		last = review.Reason
		waitQueueEmpty(t, r)
	}
}

func TestOfflineWorkerRejectsInvalidAndLateResults(t *testing.T) {
	for _, mode := range []string{"schema", "old_nonce", "old_snapshot", "duplicate", "oversize"} {
		t.Run(mode, func(t *testing.T) {
			c, r, _ := isolatedFixture(t, mode)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if _, _, err := c.Review(ctx, 1, strings.Repeat("a", 64), "合成", json.RawMessage(`{}`)); err == nil || (mode != "oversize" && !errors.Is(err, ErrProtocol)) {
				t.Fatalf("无效结果被接纳或CLI根本未执行到协议检查: %v", err)
			}
			waitQueueEmpty(t, r)
		})
	}
}

func TestOfflineWorkerCrossJobDACIsolation(t *testing.T) {
	c, r, _ := isolatedFixture(t, "cross")
	foreign := strings.Repeat("c", 64)
	if err := r.Mkdir(foreign, 0700); err != nil {
		t.Fatal(err)
	}
	if err := r.Mkdir(foreign+"/work", 0700); err != nil {
		t.Fatal(err)
	}
	if err := r.Chown(foreign+"/work", 400001, 400001); err != nil {
		t.Fatal(err)
	}
	f, err := r.OpenFile(foreign+"/work/evidence", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("other-job-secret")
	f.Close()
	material, _ := json.Marshal(map[string]any{"foreign": filepath.Join(c.Queue, foreign, "work", "evidence")})
	_, receipt, err := c.Review(t.Context(), 1, strings.Repeat("a", 64), "合成", material)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := r.Lstat(receipt.Nonce); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("跨job链接清理未完成")
		}
		time.Sleep(20 * time.Millisecond)
	}
	check, err := r.Open(foreign + "/work/evidence")
	if err != nil {
		t.Fatal("清理跟随链接删除了其他job原件")
	}
	body, _ := io.ReadAll(check)
	check.Close()
	if string(body) != "other-job-secret" {
		t.Fatal("其他job原件被修改")
	}
	_ = removeJob(r, foreign)
	waitQueueEmpty(t, r)
}

func TestOfflineWorkerCallLimitDoesNotBecomeQueueTotal(t *testing.T) {
	c, r, _ := isolatedFixture(t, "hang")
	c.CallLimit = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, _, err := c.Review(ctx, 1, strings.Repeat("a", 64), "合成", json.RawMessage(`{}`))
	if !errors.Is(err, ErrCallTimeout) || ctx.Err() != nil {
		t.Fatalf("单次调用保护没有独立生效: %v parent=%v", err, ctx.Err())
	}
	waitQueueEmpty(t, r)
}

func TestOfflineWorkerCancellationKillsEscapedGrandchild(t *testing.T) {
	c, r, _ := isolatedFixture(t, "hang")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, _, err := c.Review(ctx, 1, strings.Repeat("a", 64), "合成", json.RawMessage(`{}`))
		done <- err
	}()
	pid := 0
	deadline := time.Now().Add(10 * time.Second)
	for pid == 0 {
		entries, _ := os.ReadDir("/proc")
		for _, e := range entries {
			p, err := strconv.Atoi(e.Name())
			if err != nil {
				continue
			}
			b, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
			if strings.Contains(string(b), "__grandchild_fixture") {
				pid = p
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("合成孙进程没有启动")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消原因错误: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("客户端取消未收敛")
	}
	waitQueueEmpty(t, r)
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); !os.IsNotExist(err) {
		t.Fatalf("取消后仍有孙进程: %d %v", pid, err)
	}
}

func TestWorkerRefusesUnisolatedStartup(t *testing.T) {
	if os.Getpid() != 1 && checkIsolation() == nil {
		t.Fatal("未隔离的进程启动了worker")
	}
}

func TestActualExternalNetworkRejected(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要root启动独立PID namespace")
	}
	ifs, _ := net.Interfaces()
	external := false
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 {
			external = true
		}
	}
	if !external {
		t.Skip("本组已net:none；该项另在WSL原网络只读验收")
	}
	self, _ := os.Executable()
	dir := t.TempDir()
	cmd := exec.Command("/usr/bin/unshare", "--mount", "--pid", "--fork", "--mount-proc", "--kill-child=SIGKILL", self, "__worker_fixture", dir, "/not-used", "success")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "非回环网络接口") {
		t.Fatalf("仅PID隔离却有网络的worker未拒绝: %v %s", err, out)
	}
}

func TestOfflineWorkerParentDisappearanceReclaimsJob(t *testing.T) {
	c, r, _ := isolatedFixture(t, "hang")
	self, _ := os.Executable()
	producer := exec.Command(self, "__producer_fixture", c.Queue)
	if err := producer.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = producer.Process.Kill()
			_ = producer.Wait()
		}
	})
	var id string
	deadline := time.Now().Add(10 * time.Second)
	for id == "" {
		f, _ := r.Open(".")
		entries, _ := f.ReadDir(-1)
		f.Close()
		for _, e := range entries {
			if idPattern.MatchString(e.Name()) {
				if _, err := r.Stat(e.Name() + "/work/child-ready"); err == nil {
					id = e.Name()
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("合成父端的CLI未启动")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = producer.Process.Kill()
	_ = producer.Wait()
	stopped = true
	// Advance only the liveness fixture; no short sleep claims to measure a lease.
	if err := writeJSON(r, id+"/parent.json", heartbeat{Instance: id, At: now().Add(-parentGrace - time.Second)}); err != nil {
		t.Fatal(err)
	}
	waitQueueEmpty(t, r)
}

func TestQueueRejectsEscapingSymlink(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要root专用临时目录")
	}
	outside := t.TempDir()
	link := filepath.Join(t.TempDir(), "queue-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if r, err := openQueue(link); err == nil {
		r.Close()
		t.Fatal("队列根跟随了符号链接")
	}
}

func TestQueueDoesNotAdoptBusinessDirectory(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要root独立临时目录")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "unrelated-evidence")
	if err := os.WriteFile(file, []byte("synthetic-original"), 0600); err != nil {
		t.Fatal(err)
	}
	if r, err := openQueue(dir); err == nil {
		r.Close()
		t.Fatal("既有非队列目录被收编")
	}
	st, err := os.Stat(dir)
	if err != nil || st.Mode().Perm() != 0755 {
		t.Fatal("非队列目录权限被修改")
	}
	b, err := os.ReadFile(file)
	if err != nil || string(b) != "synthetic-original" {
		t.Fatal("非队列原件被修改")
	}
}

func TestQueueConcurrentInitializationAndAtomicTemps(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要root独立临时目录")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	errs := make(chan error, 32)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r, err := openQueue(dir)
			if err == nil {
				for n := 0; n < 3 && err == nil; n++ {
					err = writeJSON(r, "worker.json", heartbeat{Instance: strings.Repeat("a", 64), At: now()})
				}
				r.Close()
			}
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("合法并发初始化或原子临时文件误拒绝: %v", err)
		}
	}
	for i := 0; i < 3; i++ {
		r, err := openQueue(dir)
		if err != nil {
			t.Fatal("初始化后无法重复打开", err)
		}
		r.Close()
	}
}

func TestQueueCreationRejectsSymlinkPrefixWithoutWritingOutside(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要root独立临时目录")
	}
	outside := t.TempDir()
	link := filepath.Join(t.TempDir(), "linked-parent")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if r, err := openQueue(filepath.Join(link, "new-queue")); err == nil {
		r.Close()
		t.Fatal("沿越界前缀创建了队列")
	}
	if _, err := os.Stat(filepath.Join(outside, "new-queue")); !os.IsNotExist(err) {
		t.Fatal("拒绝前已写入外部目录")
	}
}

func TestQueueInitializationDirectoryScanIsBounded(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要root独立临时目录")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < queueEntryLimit+1; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("unrelated-%d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if r, err := openQueue(dir); err == nil {
		r.Close()
		t.Fatal("超大非队列目录被收编")
	}
	if _, err := os.Stat(filepath.Join(dir, "queue.json")); !os.IsNotExist(err) {
		t.Fatal("超大目录拒绝前写入了marker")
	}
	st, _ := os.Stat(dir)
	if st.Mode().Perm() != 0755 {
		t.Fatal("超大目录权限被更改")
	}
}
