// Package reviewqueue runs optional offline evidence review, never target tools.
package reviewqueue

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxRequest   = 96 << 10
	MaxResult    = 16 << 10
	parentGrace  = 30 * time.Second // liveness only, never a job runtime limit
	pollInterval = 100 * time.Millisecond
)

var (
	ErrUnavailable = errors.New("cli_review_unavailable")
	ErrProtocol    = errors.New("cli_review_invalid_result")
	ErrExecution   = errors.New("cli_review_execution_failed")
	ErrCallTimeout = errors.New("cli_review_call_timeout")
	idPattern      = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

type Review struct {
	State      string   `json:"state"`
	Reason     string   `json:"reason"`
	References []string `json:"references,omitempty"`
}

type Identity struct {
	Nonce    string `json:"nonce"`
	Attempt  int    `json:"attempt"`
	Snapshot string `json:"snapshot"`
}

type Request struct {
	Version int `json:"version"`
	Identity
	Worker      string          `json:"worker"`
	Instruction string          `json:"instruction"`
	Material    json.RawMessage `json:"material"`
	Deadline    *time.Time      `json:"deadline,omitempty"`
	CallLimitNS int64           `json:"call_limit_ns"`
}

// CLIResult has no task/finding identifiers or host status fields. The CLI may
// only echo the issued identity and return review material and optional cost.
type CLIResult struct {
	Version int `json:"version"`
	Identity
	Review  Review   `json:"review"`
	CostUSD *float64 `json:"cost_usd,omitempty"`
}

type outcome struct {
	Identity
	Result *CLIResult `json:"result,omitempty"`
	Error  string     `json:"error,omitempty"`
}

type heartbeat struct {
	Instance string    `json:"instance"`
	At       time.Time `json:"at"`
}

type Receipt struct {
	Identity
	CostUSD *float64
}

func Snapshot(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

func randomID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func strictJSON(raw []byte, dst any, limit int) error {
	if len(raw) == 0 || len(raw) > limit || !utf8.Valid(raw) {
		return ErrProtocol
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		return ErrProtocol
	}
	// Duplicate object keys are ambiguous across implementations. Reject them.
	if !uniqueKeys(json.NewDecoder(bytes.NewReader(raw))) {
		return ErrProtocol
	}
	return nil
}

func uniqueKeys(d *json.Decoder) bool {
	t, err := d.Token()
	if err != nil {
		return false
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return true
	}
	if delim == '{' {
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return false
			}
			s, ok := key.(string)
			if !ok || seen[s] {
				return false
			}
			seen[s] = true
			if !uniqueKeys(d) {
				return false
			}
		}
	} else if delim == '[' {
		for d.More() {
			if !uniqueKeys(d) {
				return false
			}
		}
	} else {
		return false
	}
	_, err = d.Token()
	return err == nil
}

func validResult(raw []byte, want Identity) (*CLIResult, error) {
	var r CLIResult
	if strictJSON(raw, &r, MaxResult) != nil || r.Version != 1 || r.Identity != want {
		return nil, ErrProtocol
	}
	if r.Review.State != "supported" && r.Review.State != "insufficient" && r.Review.State != "conflicting" {
		return nil, ErrProtocol
	}
	if strings.TrimSpace(r.Review.Reason) == "" || len(r.Review.Reason) > 4096 || strings.ContainsRune(r.Review.Reason, 0) || len(r.Review.References) > 5 {
		return nil, ErrProtocol
	}
	for _, ref := range r.Review.References {
		if len(ref) > 128 || strings.ContainsRune(ref, 0) {
			return nil, ErrProtocol
		}
	}
	if r.CostUSD != nil && (math.IsNaN(*r.CostUSD) || math.IsInf(*r.CostUSD, 0) || *r.CostUSD < 0 || *r.CostUSD > 1e6) {
		return nil, ErrProtocol
	}
	return &r, nil
}
