package agent

import (
	"context"
	"time"
)

// WithModelCallLimit supplies an explicit run's single-call budget without
// removing the existing provider fault protection when the run is unlimited.
func WithModelCallLimit(ctx context.Context, limit time.Duration) context.Context {
	return withModelCallLimit(ctx, limit)
}

// ModelCallBudget returns the explicit run budget or the established ten-minute
// fault fallback. It does not impose a total deadline on a job or its queue wait.
func ModelCallBudget(ctx context.Context) time.Duration {
	if n, ok := ctx.Value(modelCallLimitKey{}).(time.Duration); ok && n > 0 {
		return n
	}
	return defaultModelCallTimeout
}
