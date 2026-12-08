package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// bifrost429 is a rate limit error as bifrost passes it on from Groq.
func bifrost429(ms int) string {
	return fmt.Sprintf(`{"status_code":429,"error":{"type":"tokens","code":"rate_limit_exceeded",`+
		`"message":"Rate limit reached. Please try again in 2.9976s. "},"extra_fields":{"provider":"groq","retry_after_ms":%d}}`, ms)
}

// limitedClient talks to a server that answers the first n requests with
// the status, Retry-After header and body, then with "ok". It returns the
// waits the client makes and the requests the server got.
func limitedClient(t *testing.T, n, status int, after, body string) (c *Client, waits *[]time.Duration, requests *int) {
	t.Helper()
	requests, waits = new(int), new([]time.Duration)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*requests++
		if *requests > n {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
			return
		}
		if after != "" {
			w.Header().Set("Retry-After", after)
		}
		http.Error(w, body, status)
	}))
	t.Cleanup(srv.Close)
	c = NewClient(srv.URL, nil)
	c.sleep = func(d time.Duration) { *waits = append(*waits, d) }
	return c, waits, requests
}

func chat(c *Client, h StreamHandler) (*ChatResult, error) {
	return c.ChatStream("m", []Message{{Role: "user", Content: "hi"}}, nil, h)
}

// checkWaits compares waits to want, allowing for the jitter on top.
func checkWaits(t *testing.T, name string, waits []time.Duration, want ...time.Duration) {
	t.Helper()
	if len(waits) != len(want) {
		t.Errorf("%s: waits = %v, want %v", name, waits, want)
		return
	}
	for i, w := range waits {
		if w < want[i] || float64(w) > float64(want[i])*(1+jitter) {
			t.Errorf("%s: wait %d = %v, want %v to 20%% more", name, i, w, want[i])
		}
	}
}

func TestRateLimitIsRetried(t *testing.T) {
	tests := []struct {
		name, after, body string
		want              time.Duration
	}{
		{"retry_after_ms", "", bifrost429(3000), 3 * time.Second},
		{"retry_after_ms before Retry-After", "40", bifrost429(3000), 3 * time.Second},
		{"Retry-After in seconds", "7", "slow down", 7 * time.Second},
		{"no hint", "", "slow down", 2 * time.Second},
		{"hint of 0", "0", bifrost429(0), 2 * time.Second},
		{"unreadable hint", "soon", "slow down", 2 * time.Second},
	}
	for _, tt := range tests {
		c, waits, _ := limitedClient(t, 1, 429, tt.after, tt.body)
		var retries []Retry
		res, err := chat(c, StreamHandler{OnRetry: func(r Retry) { retries = append(retries, r) }})
		if err != nil || res.Content != "ok" || res.Attempts != 2 {
			t.Errorf("%s: result = %+v, %v", tt.name, res, err)
		}
		checkWaits(t, tt.name, *waits, tt.want)
		if len(retries) != 1 || retries[0].Attempt != 1 || retries[0].Wait != (*waits)[0] ||
			!strings.Contains(retries[0].Err.Error(), "API error 429") {
			t.Errorf("%s: retries = %+v", tt.name, retries)
		}
	}
}

func TestRetryAfterDate(t *testing.T) {
	h := http.Header{"Retry-After": {time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)}}
	if d := newRateLimitError(h, nil).hint; d < 25*time.Second || d > 30*time.Second {
		t.Errorf("hint = %v, want about 30s", d)
	}
	h = http.Header{"Retry-After": {time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)}}
	if d := newRateLimitError(h, nil).hint; d != 0 {
		t.Errorf("hint of a past date = %v, want none", d)
	}
}

// Without a hint the waits double, and the fifth 429 is the error.
func TestRateLimitGivesUp(t *testing.T) {
	c, waits, requests := limitedClient(t, 100, 429, "", "slow down")
	res, err := chat(c, StreamHandler{})
	if err == nil || !strings.Contains(err.Error(), "slow down") || !strings.Contains(err.Error(), "after 5 attempts") {
		t.Errorf("error = %v", err)
	}
	if *requests != 5 || res.Attempts != 5 {
		t.Errorf("%d requests, %d attempts, want 5", *requests, res.Attempts)
	}
	checkWaits(t, "backoff", *waits, 2*time.Second, 4*time.Second, 8*time.Second, 16*time.Second)
}

func TestLongRateLimitIsNotRetried(t *testing.T) {
	c, waits, requests := limitedClient(t, 1, 429, "", bifrost429(3_600_000))
	_, err := chat(c, StreamHandler{})
	if err == nil || !strings.Contains(err.Error(), "wait 1h0m0s") {
		t.Errorf("error = %v", err)
	}
	if *requests != 1 || len(*waits) != 0 {
		t.Errorf("%d requests, waits %v, want one request", *requests, *waits)
	}

	c, waits, _ = limitedClient(t, 1, 429, "60", "")
	if _, err := chat(c, StreamHandler{}); err != nil {
		t.Errorf("60s: %v", err)
	}
	checkWaits(t, "60s", *waits, 60*time.Second)
}

// The duration counts from sending the request, as the times to the first
// token and content do: fetching the key comes before.
func TestDurationStartsWithTheRequest(t *testing.T) {
	c, _, _ := limitedClient(t, 0, 0, "", "")
	c.Key = func(context.Context) (string, error) {
		time.Sleep(200 * time.Millisecond)
		return "k", nil
	}
	res, err := chat(c, StreamHandler{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Duration >= 200*time.Millisecond || res.FirstContent == nil || *res.FirstContent > res.Duration {
		t.Errorf("duration %v, first content %v", res.Duration, res.FirstContent)
	}
}

func TestOtherErrorsAreNotRetried(t *testing.T) {
	for _, status := range []int{400, 401, 500, 503} {
		c, _, requests := limitedClient(t, 1, status, "1", bifrost429(1000))
		res, err := chat(c, StreamHandler{})
		if err == nil || *requests != 1 || res.Attempts != 1 {
			t.Errorf("%d: %d requests, result %+v, error %v", status, *requests, res, err)
		}
	}
}
