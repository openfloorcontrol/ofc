package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

// A rate-limited request (HTTP 429) is sent again after a wait. Nothing
// has been streamed at that point, so the caller sees only the reply of
// the last attempt. Other errors are not retried.

const (
	// maxAttempts is how often a request is sent before its 429 is
	// returned as an error.
	maxAttempts = 5
	// firstBackoff is the wait after the first attempt when the server
	// doesn't say how long to wait; it doubles with every attempt.
	firstBackoff = 2 * time.Second
	// maxHint is the longest wait a server may ask for; beyond it the 429
	// is returned right away.
	maxHint = 60 * time.Second
	// jitter is the largest random addition to a wait, as a fraction of
	// it, so that requests sharing a limit don't all come back at once.
	jitter = 0.2
)

// Retry is a rate-limited attempt that will be repeated.
type Retry struct {
	Attempt int           // the attempt that was rejected, from 1
	Wait    time.Duration // until the next one
	Err     error
}

// rateLimitError is a 429 response.
type rateLimitError struct {
	body string
	hint time.Duration // how long the server asks to wait; 0 if it doesn't say
}

func (e *rateLimitError) Error() string {
	return fmt.Sprintf("API error %d: %s", http.StatusTooManyRequests, e.body)
}

func newRateLimitError(h http.Header, body []byte) *rateLimitError {
	e := &rateLimitError{body: string(body)}
	var fields struct {
		ExtraFields struct {
			RetryAfterMS float64 `json:"retry_after_ms"`
		} `json:"extra_fields"`
	}
	if json.Unmarshal(body, &fields) == nil && fields.ExtraFields.RetryAfterMS > 0 {
		e.hint = milliseconds(fields.ExtraFields.RetryAfterMS)
		return e
	}
	after := h.Get("Retry-After")
	if s, err := strconv.ParseFloat(after, 64); err == nil && s > 0 {
		e.hint = milliseconds(s * 1000)
	} else if at, err := http.ParseTime(after); err == nil {
		e.hint = max(0, time.Until(at))
	}
	return e
}

// milliseconds is ms as a Duration, limited to a day so that no hint
// overflows.
func milliseconds(ms float64) time.Duration {
	return time.Duration(min(ms, 24*3600*1000) * float64(time.Millisecond))
}

// retryWait is how long to wait after the given attempt failed with err,
// or why the request isn't sent again.
func retryWait(err error, attempt int) (time.Duration, error) {
	var limited *rateLimitError
	if !errors.As(err, &limited) {
		return 0, err
	}
	if limited.hint > maxHint {
		return 0, fmt.Errorf("%w (not retried: the server asks to wait %s)", err, limited.hint.Round(time.Second))
	}
	if attempt >= maxAttempts {
		return 0, fmt.Errorf("%w (after %d attempts)", err, attempt)
	}
	wait := limited.hint
	if wait == 0 {
		wait = firstBackoff << (attempt - 1)
	}
	return wait + time.Duration(rand.Float64()*jitter*float64(wait)), nil
}
