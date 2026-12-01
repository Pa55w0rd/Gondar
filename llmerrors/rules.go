// Package llmerrors shares HTTP error routing rules between storage, the SDK
// configuration and failover callers. It never performs requests or retries.
package llmerrors

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
)

type Action string

const (
	RetrySame Action = "retry_same" // use the SDK's configured attempts, then allow failover
	Failover  Action = "failover"   // skip SDK HTTP retries, then allow failover
	Reject    Action = "reject"     // return immediately; do not replay the logical call
)

type Rule struct {
	Status int    `json:"status"`
	Action Action `json:"action"`
}

// Rules is nil when a profile inherits the global rules. A non-nil empty slice
// explicitly selects the built-in behavior. A custom list replaces the global
// list; unmatched HTTP statuses always retain the built-in behavior.
type Rules []Rule

func (r Rules) Validate() error {
	if len(r) > 200 {
		return fmt.Errorf("HTTP 错误规则不能超过 200 条")
	}
	seen := map[int]bool{}
	for _, rule := range r {
		if rule.Status < 400 || rule.Status > 599 || seen[rule.Status] {
			return fmt.Errorf("HTTP 错误状态码必须为不重复的 400–599：%d", rule.Status)
		}
		seen[rule.Status] = true
		switch rule.Action {
		case RetrySame:
			if !MayRetrySame(rule.Status) {
				return fmt.Errorf("HTTP %d 不能原样重试当前配置", rule.Status)
			}
		case Failover, Reject:
		default:
			return fmt.Errorf("HTTP %d 的错误动作无效：%q", rule.Status, rule.Action)
		}
	}
	return nil
}

func MayRetrySame(status int) bool {
	return status >= 400 && status <= 599 && status != 400 && status != 401 && status != 403 && status != 413
}

func (r Rules) Resolve(global Rules) Rules {
	if r == nil {
		r = global
	}
	if r == nil {
		return nil
	}
	return append(make(Rules, 0, len(r)), r...)
}

func (r Rules) Match(status int) (Action, bool) {
	for _, rule := range r {
		if rule.Status == status {
			return rule.Action, true
		}
	}
	return "", false
}

// HTTPRetryPolicy is consumed only by the SDK's pre-response retry loop.
// Failover and Reject suppress that loop; RetrySame never bypasses its count,
// cooldown, cancellation or non-retryable-status boundaries.
func (r Rules) HTTPRetryPolicy(status int) (bool, bool) {
	action, matched := r.Match(status)
	return action == RetrySame && MayRetrySame(status), matched
}

var statusRE = regexp.MustCompile(`\bstatus (\d{3})\b`)

// StatusOf prefers the SDK's structured failure, retaining the historical text
// fallback for older adapters and stream error messages.
func StatusOf(err error) int {
	var failure *llm.HTTPError
	if errors.As(err, &failure) {
		return failure.StatusCode
	}
	if err == nil {
		return 0
	}
	match := statusRE.FindStringSubmatch(err.Error())
	if match == nil {
		return 0
	}
	code, _ := strconv.Atoi(match[1])
	return code
}

func Cancelled(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// ErrRejected marks an explicit terminal rule, while retaining the provider's
// historical error text and unwrap chain for diagnostics.
var ErrRejected = errors.New("LLM HTTP 错误规则禁止重放")

var ErrCooling = errors.New("模型配置处于服务端冷却")

// MaxServerCooldown bounds accepted timestamps, not the server's instruction.
// Larger or overflowing values isolate the profile until an explicit Reset;
// they are never shortened into an automatic retry or an infinite timestamp.
const MaxServerCooldown = 7 * 24 * time.Hour

func ServerCooldown(err error, now time.Time) (until time.Time, blocked bool) {
	var failure *llm.HTTPError
	if !errors.As(err, &failure) {
		return
	}
	switch failure.StatusCode {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return
	}
	v := strings.TrimSpace(failure.Header.Get("Retry-After"))
	if v == "" {
		return
	}
	digits := true
	for _, r := range v {
		if r < '0' || r > '9' {
			digits = false
			break
		}
	}
	if digits {
		if len(v) > 20 {
			return time.Time{}, true
		}
		seconds, err := strconv.ParseUint(v, 10, 64)
		if err != nil || seconds > uint64(MaxServerCooldown/time.Second) {
			return time.Time{}, true
		}
		return now.Add(time.Duration(seconds) * time.Second), false
	}
	if len(v) > 128 {
		return
	}
	date, err := http.ParseTime(v)
	if err != nil {
		return
	}
	if date.After(now.Add(MaxServerCooldown)) {
		return time.Time{}, true
	}
	if date.After(now) {
		return date, false
	}
	return
}

type rejection struct{ cause error }

func (e *rejection) Error() string        { return e.cause.Error() }
func (e *rejection) Unwrap() error        { return e.cause }
func (e *rejection) Is(target error) bool { return target == ErrRejected }

func Rejected(err error) error {
	if err == nil || errors.Is(err, ErrRejected) {
		return err
	}
	return &rejection{cause: err}
}
