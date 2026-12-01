package reviewqueue

import (
	"context"
	"encoding/json"
	"os"
	"time"
)

func now() time.Time { return time.Now().UTC() }

type Client struct {
	Queue     string
	CallLimit time.Duration
}

func (c Client) Review(ctx context.Context, attempt int, snapshot, instruction string, material json.RawMessage) (Review, Receipt, error) {
	id, err := randomID()
	if err != nil {
		return Review{}, Receipt{}, err
	}
	identity := Identity{Nonce: id, Attempt: attempt, Snapshot: snapshot}
	receipt := Receipt{Identity: identity}
	if attempt < 1 || !idPattern.MatchString(snapshot) || !json.Valid(material) || c.CallLimit <= 0 {
		return Review{}, receipt, ErrProtocol
	}
	r, err := openQueue(c.Queue)
	if err != nil {
		return Review{}, receipt, ErrUnavailable
	}
	defer r.Close()
	var worker heartbeat
	if readJSON(r, "worker.json", &worker, 1024) != nil || !idPattern.MatchString(worker.Instance) || !fresh(r, "worker.json", worker.Instance) {
		return Review{}, receipt, ErrUnavailable
	}
	if err = r.Mkdir(id, 0700); err != nil {
		return Review{}, receipt, ErrUnavailable
	}
	req := Request{Version: 1, Identity: identity, Worker: worker.Instance, Instruction: instruction, Material: material, CallLimitNS: int64(c.CallLimit)}
	if deadline, ok := ctx.Deadline(); ok {
		req.Deadline = &deadline
	}
	// Input is immutable and root-owned. The child receives only an open read FD.
	if err = writeJSON(r, id+"/request.json", req); err != nil {
		removeJob(r, id)
		return Review{}, receipt, err
	}
	if err = r.Chmod(id+"/request.json", 0400); err != nil {
		removeJob(r, id)
		return Review{}, receipt, err
	}
	beat := func() error { return writeJSON(r, id+"/parent.json", heartbeat{Instance: id, At: now()}) }
	if err = beat(); err != nil {
		removeJob(r, id)
		return Review{}, receipt, err
	}
	if err = writeJSON(r, id+"/ready.json", identity); err != nil {
		removeJob(r, id)
		return Review{}, receipt, err
	}
	defer func() { _ = writeJSON(r, id+"/ack.json", identity) }()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	lastBeat := now()
	for {
		var out outcome
		err = readJSON(r, id+"/result.json", &out, MaxResult+2048)
		if err == nil {
			if out.Identity != identity {
				return Review{}, receipt, ErrProtocol
			}
			if out.Error == "call_timeout" {
				return Review{}, receipt, ErrCallTimeout
			}
			if out.Error == "invalid_result" {
				return Review{}, receipt, ErrProtocol
			}
			if out.Error != "" || out.Result == nil {
				return Review{}, receipt, ErrExecution
			}
			raw, _ := json.Marshal(out.Result)
			result, err := validResult(raw, identity)
			if err != nil {
				return Review{}, receipt, err
			}
			receipt.CostUSD = result.CostUSD
			return result.Review, receipt, nil
		}
		if !os.IsNotExist(err) {
			_ = writeJSON(r, id+"/cancel.json", identity)
			return Review{}, receipt, ErrProtocol
		}
		if !fresh(r, "worker.json", worker.Instance) {
			_ = writeJSON(r, id+"/cancel.json", identity)
			return Review{}, receipt, ErrUnavailable
		}
		if now().Sub(lastBeat) >= time.Second {
			if err = beat(); err != nil {
				return Review{}, receipt, ErrUnavailable
			}
			lastBeat = now()
		}
		select {
		case <-ctx.Done():
			_ = writeJSON(r, id+"/cancel.json", identity)
			return Review{}, receipt, ctx.Err()
		case <-ticker.C:
		}
	}
}
