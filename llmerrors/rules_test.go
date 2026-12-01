package llmerrors

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
)

func TestRulesValidationAndInheritance(t *testing.T) {
	global := Rules{{503, RetrySame}, {429, Failover}}
	if err := global.Validate(); err != nil {
		t.Fatal(err)
	}
	inherited := Rules(nil).Resolve(global)
	inherited[0].Status = 500
	if global[0].Status != 503 {
		t.Fatal("resolved rules alias persisted configuration")
	}
	if got := (Rules{}).Resolve(global); got == nil || len(got) != 0 {
		t.Fatalf("explicit empty rules inherited: %+v", got)
	}
	for _, bad := range []Rules{
		{{399, Failover}}, {{600, Reject}}, {{429, "invalid"}}, {{503, Failover}, {503, Reject}},
		{{400, RetrySame}}, {{401, RetrySame}}, {{403, RetrySame}}, {{413, RetrySame}},
	} {
		if bad.Validate() == nil {
			t.Fatalf("accepted invalid rules: %+v", bad)
		}
	}
	for _, tc := range []struct {
		status         int
		retry, matched bool
	}{{503, true, true}, {429, false, true}, {500, false, false}} {
		retry, matched := global.HTTPRetryPolicy(tc.status)
		if retry != tc.retry || matched != tc.matched {
			t.Fatalf("status %d=%v/%v", tc.status, retry, matched)
		}
	}
}

func TestServerCooldownValuesHaveBoundedMeaning(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 2, 3, 0, time.UTC)
	for _, tc := range []struct {
		value   string
		status  int
		delay   time.Duration
		blocked bool
	}{
		{"3600", 503, time.Hour, false}, {now.Add(30 * time.Minute).Format(http.TimeFormat), 429, 30 * time.Minute, false},
		{"0", 503, 0, false}, {"-1", 503, 0, false}, {"invalid", 503, 0, false}, {"3600", 401, 0, false},
		{strings.Repeat("9", 80), 503, 0, true}, {"604801", 429, 0, true}, {now.Add(8 * 24 * time.Hour).Format(http.TimeFormat), 503, 0, true},
	} {
		until, blocked := ServerCooldown(&llm.HTTPError{StatusCode: tc.status, Header: http.Header{"Retry-After": {tc.value}}}, now)
		if blocked != tc.blocked || (tc.delay > 0 && !until.Equal(now.Add(tc.delay))) || (tc.delay == 0 && until.After(now)) {
			t.Fatalf("value=%q until=%v blocked=%v", tc.value, until, blocked)
		}
	}
}

func TestTypedStatusAndRejectionRetainCause(t *testing.T) {
	cause := &llm.HTTPError{StatusCode: 403, Body: "misleading status 503"}
	err := Rejected(fmt.Errorf("wrapped: %w", cause))
	var typed *llm.HTTPError
	if StatusOf(err) != 403 || !errors.As(err, &typed) || !errors.Is(err, ErrRejected) || err.Error() != "wrapped: "+cause.Error() {
		t.Fatalf("lost cause: %v", err)
	}
	if StatusOf(errors.New("openai: status 429: limited")) != 429 || StatusOf(nil) != 0 {
		t.Fatal("legacy status fallback changed")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !Cancelled(ctx, cause) || !Cancelled(t.Context(), context.Canceled) {
		t.Fatal("cancellation must precede rules")
	}
}
