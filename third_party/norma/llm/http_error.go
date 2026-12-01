package llm

import (
	"fmt"
	"net/http"
)

// HTTPError preserves a provider's HTTP failure for callers that need to
// distinguish rate limits, credentials and transient service failures. Header
// is a copy of the response headers; Error retains the historical text format.
type HTTPError struct {
	StatusCode int
	Header     http.Header
	Body       string
	prefix     string
	retryable  *bool
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s: status %d: %s", e.prefix, e.StatusCode, e.Body)
}

// Retryable reports whether the status permits an establishment retry. It does
// not override a request's cancellation, configured attempt count or cooldown.
func (e *HTTPError) Retryable() bool {
	if e.retryable != nil {
		return *e.retryable
	}
	return isRetryableStatus(e.StatusCode)
}
