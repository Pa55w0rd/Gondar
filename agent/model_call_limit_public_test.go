package agent

import (
	"context"
	"testing"
	"time"
)

func TestReportPublicCallBudgetKeepsFaultFallbackAndExplicitOverride(t *testing.T) {
	for _, limit := range []time.Duration{0, 25 * time.Minute} {
		ctx := WithModelCallLimit(context.Background(), limit)
		if _, ok := ctx.Deadline(); ok {
			t.Fatal("调用预算错误地变成整job期限")
		}
		want := defaultModelCallTimeout
		if limit > 0 {
			want = limit
		}
		if ModelCallBudget(ctx) != want {
			t.Fatal("调用预算与既有故障保护不一致")
		}
		call, cancel, actual := modelCallContext(ctx, 0)
		defer cancel()
		deadline, ok := call.Deadline()
		if !ok || actual > want || time.Until(deadline) < want-time.Second {
			t.Fatalf("显式预算或故障兜底失效: %v %v", deadline, actual)
		}
	}
}
