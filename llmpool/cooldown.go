package llmpool

import (
	"context"
	"fmt"
	"iter"

	"github.com/Autumn-27/norma/llm"
	"gondar/llmerrors"
)

type cooldownProvider struct {
	llm.Provider
	id     int64
	health *Registry
}

// WithServerCooldown shares provider throttling across all callers of a cached
// profile, including explicit task chains and the pool's last-resort probe.
func WithServerCooldown(prov llm.Provider, id int64, health *Registry) llm.Provider {
	if health == nil {
		return prov
	}
	if existing, ok := prov.(*cooldownProvider); ok && existing.id == id && existing.health == health {
		return prov
	}
	return &cooldownProvider{Provider: prov, id: id, health: health}
}

func (p *cooldownProvider) blocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	st := p.health.Get(p.id)
	if !st.ServerCooling() {
		return nil
	}
	if st.RetryAfterMode == "blocked" {
		return fmt.Errorf("%w：异常 Retry-After 值，配置已隔离，可在修复后恢复；%s", llmerrors.ErrCooling, st.LastError)
	}
	return fmt.Errorf("%w至 %s：%s", llmerrors.ErrCooling, st.OpenUntil.Format("2006-01-02T15:04:05Z07:00"), st.LastError)
}

func (p *cooldownProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if err := p.blocked(ctx); err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		for ev, err := range p.Provider.Stream(ctx, req) {
			if err != nil {
				p.health.DeferError(p.id, err)
			}
			if !yield(ev, err) {
				return
			}
		}
	}
}

func (p *cooldownProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if err := p.blocked(ctx); err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	msg, stop, usage, err := p.Provider.Complete(ctx, req)
	if err != nil {
		p.health.DeferError(p.id, err)
	}
	return msg, stop, usage, err
}
