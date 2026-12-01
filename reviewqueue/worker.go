package reviewqueue

import (
	"context"
	"errors"
	"io"
	"os"
	"time"
)

type Config struct {
	Queue string   `json:"queue"`
	Argv  []string `json:"argv"`
}

func LoadConfig(path string) (Config, error) {
	var c Config
	if err := secureConfig(path); err != nil {
		return c, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if strictJSON(b, &c, 16<<10) != nil || len(c.Argv) == 0 || len(c.Argv) > 64 {
		return c, ErrProtocol
	}
	return c, nil
}

// Run requires an isolated PID1 and offline network. One worker owns each queue;
// every attempt receives a never-reused UID and its own process group/workspace.
func Run(ctx context.Context, cfg Config) error {
	if err := checkIsolation(); err != nil {
		return err
	}
	r, err := openQueue(cfg.Queue)
	if err != nil {
		return err
	}
	defer r.Close()
	unlock, err := lockQueue(r)
	if err != nil {
		return err
	}
	defer unlock()
	program, err := openProgram(cfg.Argv)
	if err != nil {
		return err
	}
	defer program.Close()
	uid, err := nextUID(r)
	if err != nil {
		return err
	}
	if err = probeIdentity(ctx, uid); err != nil {
		return err
	}
	instance, err := randomID()
	if err != nil {
		return err
	}
	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	beat := func() error { return writeJSON(r, "worker.json", heartbeat{Instance: instance, At: now()}) }
	if err = beat(); err != nil {
		return err
	}
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-workerCtx.Done():
				return
			case <-t.C:
				if beat() != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-heartbeatDone }()
	for workerCtx.Err() == nil {
		dir, err := r.Open(".")
		if err != nil {
			return err
		}
		entries, readErr := dir.ReadDir(256)
		dir.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) && len(entries) == 0 {
			return readErr
		}
		for _, entry := range entries {
			id := entry.Name()
			if !entry.IsDir() || !idPattern.MatchString(id) {
				continue
			}
			var req Request
			var ready Identity
			if readJSON(r, id+"/ready.json", &ready, 2048) != nil {
				continue
			}
			if readJSON(r, id+"/request.json", &req, MaxRequest) != nil || req.Version != 1 || req.Nonce != id || req.Identity != ready || !idPattern.MatchString(req.Snapshot) || req.Attempt < 1 || req.CallLimitNS <= 0 {
				continue
			}
			if err = serve(workerCtx, r, cfg, program, req, instance); err != nil {
				return err
			}
		}
		select {
		case <-workerCtx.Done():
		case <-time.After(pollInterval):
		}
	}
	return workerCtx.Err()
}

func serve(parent context.Context, r *os.Root, cfg Config, program *os.File, req Request, instance string) error {
	id := req.Nonce
	var ack Identity
	if readJSON(r, id+"/ack.json", &ack, 2048) == nil && ack == req.Identity {
		return removeJob(r, id)
	}
	if !fresh(r, id+"/parent.json", id) {
		return removeJob(r, id)
	}
	ctx, cancel := context.WithCancel(parent)
	if req.Deadline != nil {
		var deadlineCancel context.CancelFunc
		ctx, deadlineCancel = context.WithDeadline(ctx, *req.Deadline)
		defer deadlineCancel()
	}
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(pollInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				var stop Identity
				if !fresh(r, id+"/parent.json", id) || (readJSON(r, id+"/cancel.json", &stop, 2048) == nil && stop == req.Identity) {
					cancel()
					return
				}
			}
		}
	}()
	out := outcome{Identity: req.Identity}
	if req.Worker != instance {
		out.Error = "worker_restarted"
	} else {
		var old outcome
		if readJSON(r, id+"/result.json", &old, MaxResult+2048) == nil {
			out = old
		} else {
			uid, err := nextUID(r)
			if err != nil {
				cancel()
				<-done
				return err
			}
			result, err := execute(ctx, r, cfg, program, req, uid)
			if errors.Is(err, errUncontained) {
				cancel()
				<-done
				return err
			}
			if err != nil {
				out.Error = "execution_failed"
				if errors.Is(err, ErrProtocol) {
					out.Error = "invalid_result"
				}
				if errors.Is(err, ErrCallTimeout) {
					out.Error = "call_timeout"
				}
			} else {
				out.Result = result
			}
		}
	}
	cancel()
	<-done
	if err := writeJSON(r, id+"/result.json", out); err != nil {
		return err
	}
	// The producer acknowledges receipt, not semantic correctness or CAS success.
	// A missing producer is cleaned only after its liveness lease has expired.
	for parent.Err() == nil {
		if (readJSON(r, id+"/ack.json", &ack, 2048) == nil && ack == req.Identity) || !fresh(r, id+"/parent.json", id) {
			return removeJob(r, id)
		}
		select {
		case <-parent.Done():
		case <-time.After(pollInterval):
		}
	}
	return parent.Err()
}
