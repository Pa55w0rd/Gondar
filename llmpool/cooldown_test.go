package llmpool

import (
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"gondar/llmerrors"
)

func cooldownFailure(value string) error {
	return &llm.HTTPError{StatusCode: 503, Header: http.Header{"Retry-After": {value}}, Body: "fixture outage"}
}

func TestServerCooldownSurvivesPassTripAndDisabledBreaker(t *testing.T) {
	reg := NewRegistry(nil, nil)
	reg.SetPolicy(-1, time.Millisecond)
	reg.Restore(1, State{Fails: 2, Trips: 1, LastError: "old failure"})
	reg.DeferError(1, cooldownFailure("3600"))
	first := reg.Get(1)
	if !first.ServerCooling() || first.Fails != 2 || first.Trips != 1 {
		t.Fatalf("cooldown reset fault history: %+v", first)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { reg.Pass(1); reg.Trip(1, "concurrent failure", true) })
	}
	wg.Wait()
	after := reg.Get(1)
	if after.OpenUntil.Before(first.OpenUntil) || !after.ServerCooling() {
		t.Fatalf("pass/trip shortened server cooldown: before=%+v after=%+v", first, after)
	}
	reg.DeferError(1, cooldownFailure("1"))
	if reg.Get(1).OpenUntil.Before(first.OpenUntil) {
		t.Fatal("shorter response replaced longer cooldown")
	}
	reg.Reset(1)
	if reg.IsOpen(1) {
		t.Fatal("explicit Reset did not recover profile")
	}
}

func TestServerCooldownBlocksProbeAndOversizedValueWithoutTimestamp(t *testing.T) {
	for _, value := range []string{"3600", "999999999999999999999999999999999999999999"} {
		reg := NewRegistry(nil, nil)
		prov := &fakeProv{errs: []error{cooldownFailure(value)}}
		guarded := WithServerCooldown(prov, 1, reg)
		_, _, _, first := guarded.Complete(t.Context(), llm.CompletionRequest{})
		_, _, _, second := guarded.Complete(t.Context(), llm.CompletionRequest{})
		if first == nil || !errors.Is(second, llmerrors.ErrCooling) || prov.calls != 1 {
			t.Fatalf("cooldown re-probed: %v/%v calls=%d", first, second, prov.calls)
		}
		if value != "3600" {
			st := reg.Get(1)
			if st.RetryAfterMode != "blocked" || !st.OpenUntil.IsZero() {
				t.Fatalf("overflow written as a future timestamp: %+v", st)
			}
		}
		// A pool with every member cooling must not use its old last-resort probe
		// to evade the server's instruction.
		pool := New([]*Member{member(1, "fixture", 1, prov)}, reg)
		_, _, _, err := pool.Complete(t.Context(), llm.CompletionRequest{})
		if !errors.Is(err, llmerrors.ErrCooling) || prov.calls != 1 {
			t.Fatal("last resort bypassed server cooldown")
		}
		reg.Reset(1)
		_, _, _, _ = guarded.Complete(t.Context(), llm.CompletionRequest{})
		if prov.calls != 2 {
			t.Fatal("explicit Reset did not enable a new probe")
		}
	}
}
