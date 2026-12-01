package llmpool

import (
	"context"
	"errors"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"gondar/llmerrors"
)

func TestHTTPRulesRouteWithoutExtraSameMemberLoop(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		for _, action := range []llmerrors.Action{llmerrors.RetrySame, llmerrors.Failover, llmerrors.Reject} {
			a, b := failProv("a", 503), okProv("b", "backup")
			first := member(1, "a", 10, a)
			first.ErrorRules = llmerrors.Rules{{Status: 503, Action: action}}
			pool := New([]*Member{first, member(2, "b", 5, b)}, nil)
			var err error
			if streaming {
				_, err = drain(pool.Stream(t.Context(), llm.CompletionRequest{}))
			} else {
				_, _, _, err = pool.Complete(t.Context(), llm.CompletionRequest{})
			}
			if action == llmerrors.Reject {
				if !errors.Is(err, llmerrors.ErrRejected) || b.calls != 0 {
					t.Fatalf("rejection tried backup: %v/%d", err, b.calls)
				}
			} else if err != nil || b.calls != 1 {
				t.Fatalf("failover err=%v backup=%d", err, b.calls)
			}
			if a.calls != 1 {
				t.Fatalf("outer same-member retry added: %d", a.calls)
			}
		}
	}
}

func TestHTTPRulesKeepCancellationOutputAndAuthBoundary(t *testing.T) {
	for _, emitted := range []bool{true, false} {
		a, b := failProv("a", 503), okProv("b", "backup")
		if emitted {
			a.events = [][]llm.StreamEvent{{{Type: llm.SETextDelta, Text: "once"}}}
		}
		ctx, cancel := context.WithCancel(t.Context())
		if !emitted {
			cancel()
		}
		defer cancel()
		first := member(1, "a", 10, a)
		first.ErrorRules = llmerrors.Rules{{Status: 503, Action: llmerrors.Failover}}
		_, err := drain(New([]*Member{first, member(2, "b", 5, b)}, nil).Stream(ctx, llm.CompletionRequest{}))
		wantCalls := 0
		if emitted {
			wantCalls = 1
		}
		if err == nil || b.calls != 0 || a.calls != wantCalls {
			t.Fatalf("boundary lost: %v calls=%d/%d", err, a.calls, b.calls)
		}
	}
	reg := NewRegistry(nil, nil)
	a, b := failProv("a", 401), okProv("b", "backup")
	first := member(1, "a", 10, a)
	first.ErrorRules = llmerrors.Rules{{Status: 401, Action: llmerrors.Reject}}
	_, err := drain(New([]*Member{first, member(2, "b", 5, b)}, reg).Stream(t.Context(), llm.CompletionRequest{}))
	if !errors.Is(err, llmerrors.ErrRejected) || b.calls != 0 || !reg.IsOpen(1) {
		t.Fatalf("auth rejection lost breaker diagnostic: %v", err)
	}
}
