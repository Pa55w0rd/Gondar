package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetryAfterDelay(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 2, 3, 0, time.UTC)
	for _, tc := range []struct {
		value string
		want  time.Duration
		valid bool
	}{
		{"", 0, false}, {"garbage", 0, false}, {"-1", 0, false},
		{"0", 0, true}, {" 12 ", 12 * time.Second, true},
		{now.Add(25 * time.Second).Format(http.TimeFormat), 25 * time.Second, true},
		{now.Add(-time.Hour).Format(http.TimeFormat), 0, true},
		{"3600", maxRetryAfterWait + time.Second, true},
		{"9223372036854775807", maxRetryAfterWait + time.Second, true},
		{strings.Repeat("9", 80), maxRetryAfterWait + time.Second, true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			got, valid := retryAfterDelay(http.Header{"Retry-After": {tc.value}}, now)
			if got != tc.want || valid != tc.valid {
				t.Fatalf("delay=%v/%v, want %v/%v", got, valid, tc.want, tc.valid)
			}
		})
	}
}

func TestDefaultRetryJitterBoundsAndOverflow(t *testing.T) {
	for _, attempt := range []int{0, 1, 4, 64, 1000} {
		base := expBackoff(attempt)
		if base <= 0 || base > 8*time.Second {
			t.Fatalf("attempt %d overflowed: %v", attempt, base)
		}
		for range 100 {
			if delay := jitterDelay(base); delay < base/2 || delay > base {
				t.Fatalf("delay %v outside [%v,%v]", delay, base/2, base)
			}
		}
	}
}

func TestHTTPRetryPolicyAndTypedErrors(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		policy      func(int) (bool, bool)
		wantCalls   int32
		wantAllowed bool
	}{
		{"default transient", 503, nil, 2, true},
		{"policy rejects transient", 503, func(int) (bool, bool) { return false, true }, 1, false},
		{"policy permits conflict", 409, func(int) (bool, bool) { return true, true }, 2, true},
		{"unmatched keeps default", 429, func(int) (bool, bool) { return false, false }, 2, true},
		{"bad request cannot be forced", 400, func(int) (bool, bool) { return true, true }, 1, false},
		{"credentials cannot be forced", 401, func(int) (bool, bool) { return true, true }, 1, false},
		{"forbidden cannot be forced", 403, func(int) (bool, bool) { return true, true }, 1, false},
		{"payload cannot be forced", 413, func(int) (bool, bool) { return true, true }, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("X-Failure", "fixture")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, " fixture failure \n")
			}))
			defer srv.Close()
			_, err := doStream(t.Context(), Config{HTTPClient: srv.Client(), MaxRetries: 1, RetryInterval: time.Millisecond, HTTPRetryPolicy: tc.policy}, srv.URL, []byte(`{}`), func(*http.Request) {}, "openai")
			var failure *HTTPError
			if !errors.As(err, &failure) || failure.StatusCode != tc.status || failure.Header.Get("X-Failure") != "fixture" || failure.Body != "fixture failure" || failure.Retryable() != tc.wantAllowed {
				t.Fatalf("typed failure=%+v, err=%v", failure, err)
			}
			if !strings.HasPrefix(err.Error(), "openai: status ") || !strings.HasSuffix(err.Error(), ": fixture failure") || calls.Load() != tc.wantCalls {
				t.Fatalf("err=%v calls=%d, want %d", err, calls.Load(), tc.wantCalls)
			}
		})
	}
}

func TestRetryAfterBeyondBudgetReturnsOriginalFailure(t *testing.T) {
	for _, value := range []string{"3600", strings.Repeat("9", 40), time.Now().Add(2 * time.Hour).UTC().Format(http.TimeFormat), "10"} {
		t.Run(value, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", value)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, "cool down")
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, err := doStream(ctx, Config{HTTPClient: srv.Client(), MaxRetries: 3, RetryInterval: time.Millisecond}, srv.URL, []byte(`{}`), func(*http.Request) {}, "openai")
			var failure *HTTPError
			if !errors.As(err, &failure) || failure.Header.Get("Retry-After") != value || calls.Load() != 1 {
				t.Fatalf("failure=%+v err=%v calls=%d", failure, err, calls.Load())
			}
		})
	}
}

func TestRetryAfterIsMinimumEvenWithConfiguredInterval(t *testing.T) {
	var calls atomic.Int32
	first := make(chan time.Time, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			first <- time.Now()
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if elapsed := time.Since(<-first); elapsed < time.Second {
			t.Errorf("retried before server cooldown: %v", elapsed)
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	resp, err := doStream(ctx, Config{HTTPClient: srv.Client(), MaxRetries: 1, RetryInterval: time.Millisecond}, srv.URL, []byte(`{}`), func(*http.Request) {}, "openai")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if calls.Load() != 2 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestLocalRetryBackoffPreservesDeadlineCause(t *testing.T) {
	for _, tc := range []struct {
		name       string
		retryAfter string
		timeout    time.Duration
	}{
		{"ordinary backoff", "", time.Second},
		{"zero server cooldown", "0", time.Second},
		{"server cooldown fits but local interval does not", "1", 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, "temporary")
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
			defer cancel()
			_, err := doStream(ctx, Config{HTTPClient: srv.Client(), MaxRetries: 5, RetryInterval: 3 * time.Second}, srv.URL, []byte(`{}`), func(*http.Request) {}, "openai")
			var failure *HTTPError
			if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &failure) || calls.Load() != 1 {
				t.Fatalf("local backoff lost deadline or replayed: err=%v calls=%d", err, calls.Load())
			}
		})
	}
}

func TestCancellationNeverRetries(t *testing.T) {
	var calls atomic.Int32
	entered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		entered <- struct{}{}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := doStream(ctx, Config{HTTPClient: srv.Client(), MaxRetries: 5, RetryInterval: time.Hour}, srv.URL, []byte(`{}`), func(*http.Request) {}, "openai")
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("request never arrived")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
			t.Fatalf("err=%v calls=%d", err, calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not interrupt retry wait")
	}
	_, err := doStream(ctx, Config{HTTPClient: srv.Client()}, srv.URL, nil, func(*http.Request) {}, "openai")
	if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
		t.Fatalf("already cancelled request was sent: err=%v calls=%d", err, calls.Load())
	}
}
