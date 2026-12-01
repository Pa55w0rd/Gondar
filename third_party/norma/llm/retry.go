package llm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// doStream sends the streaming request with retries on transient failures and
// returns a 200 response (caller reads + closes the body). Only the request
// establishment phase is retried — connection reset / timeout / 429 / 5xx before
// any stream data is consumed — so retrying is safe (it can't duplicate
// partially-streamed assistant output). A mid-stream drop is the caller's to
// surface. Context cancellation is never retried and interrupts the backoff.
// Count comes from cfg.retries(), the wait between attempts from
// cfg.retryDelay() (exponential by default, fixed when Config.RetryInterval is set).
func doStream(ctx context.Context, cfg Config, url string, body []byte, setHeaders func(*http.Request), errPrefix string) (*http.Response, error) {
	// Rate limit once per logical request (outside the retry loop, so retries do
	// not consume additional tokens). Shared across all callers of this provider.
	if err := cfg.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	retries := cfg.retries()
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		setHeaders(req)

		resp, err := cfg.HTTPClient.Do(req)
		if err == nil && resp.StatusCode == http.StatusOK {
			return resp, nil
		}

		var failure error = err
		var httpFailure *HTTPError
		if resp != nil {
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err == nil {
				retryable := cfg.retryHTTPStatus(resp.StatusCode)
				httpFailure = &HTTPError{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), Body: strings.TrimSpace(string(data)), prefix: errPrefix, retryable: &retryable}
				failure = httpFailure
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt >= retries || errors.Is(failure, context.Canceled) || (httpFailure != nil && !httpFailure.Retryable()) {
			return nil, failure
		}
		delay := cfg.retryDelay(attempt)
		if cfg.RetryInterval <= 0 {
			delay = jitterDelay(delay)
		}
		if httpFailure != nil {
			if cooldown, valid := retryAfterDelay(httpFailure.Header, time.Now()); valid {
				// Never shorten a server cooldown to our local limit. Hand the
				// original failure to the host instead of retrying too early.
				if cooldown > maxRetryAfterWait {
					return nil, failure
				}
				if end, ok := ctx.Deadline(); ok && cooldown > 0 && cooldown >= time.Until(end) {
					return nil, failure
				}
				if cooldown > delay {
					delay = cooldown
				}
			}
		}
		// An operator/default backoff may outlive this call. Let cancellation
		// interrupt that wait so the host retains its timeout diagnosis; only
		// an unserviceable server cooldown above returns the HTTP failure early.
		if !backoffSleep(ctx, delay) {
			return nil, ctx.Err() // context cancelled during backoff
		}
	}
}

func (cfg Config) retryHTTPStatus(code int) bool {
	if code < 400 || code > 599 || code == 400 || code == 401 || code == 403 || code == 413 {
		return false
	}
	if cfg.HTTPRetryPolicy != nil {
		if retry, matched := cfg.HTTPRetryPolicy(code); matched {
			return retry
		}
	}
	return isRetryableStatus(code)
}

func isRetryableStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout, // 408
		http.StatusTooManyRequests,     // 429
		http.StatusInternalServerError, // 500
		http.StatusBadGateway,          // 502
		http.StatusServiceUnavailable,  // 503
		http.StatusGatewayTimeout:      // 504
		return true
	}
	return false
}

// expBackoff is the default retry ladder: 0.5s, 1s, 2s, … capped at 8s. Used
// whenever the caller did not pin a fixed interval on the Config.
func expBackoff(attempt int) time.Duration {
	if attempt >= 4 {
		return 8 * time.Second
	}
	if attempt < 0 {
		attempt = 0
	}
	return 500 * time.Millisecond << attempt
}

// maxRetryAfterWait bounds only how long this layer accepts a server-supplied
// cooldown. A longer cooldown is returned to the host unchanged, never clamped.
const maxRetryAfterWait = 60 * time.Second

func retryAfterDelay(header http.Header, now time.Time) (time.Duration, bool) {
	v := strings.TrimSpace(header.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	digits := true
	for _, r := range v {
		if r < '0' || r > '9' {
			digits = false
			break
		}
	}
	if digits {
		seconds, err := strconv.ParseUint(v, 10, 64)
		if err != nil || seconds > uint64(maxRetryAfterWait/time.Second) {
			// Compare before converting seconds to a duration: a valid, very
			// large delta must not overflow into an immediate retry.
			return maxRetryAfterWait + time.Second, true
		}
		return time.Duration(seconds) * time.Second, true
	}
	if date, err := http.ParseTime(v); err == nil {
		return max(0, date.Sub(now)), true
	}
	return 0, false
}

// jitterDelay uses equal jitter only for the default retry ladder. Explicit
// operator intervals remain fixed, and a valid Retry-After remains a minimum.
func jitterDelay(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	half := base / 2
	return half + time.Duration(rand.Int64N(int64(base-half)+1))
}

// backoffSleep waits d, interruptible by ctx. Returns false if the context was
// cancelled (or d is non-positive, which never happens for a real wait).
func backoffSleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
