// Package llm provides an OpenAI-compatible LLM client with streaming support.
package llm

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/openfloorcontrol/ofc/secret"
	"github.com/openfloorcontrol/ofc/usage"
)

// Message represents a chat message
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Name       string     `json:"name,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// Images go to the model after Content. A message with images is
	// sent with content as a list of parts; see MarshalJSON.
	Images []Image `json:"-"`
}

// Image is an image in a message, for models that take images.
type Image struct {
	MIME string
	Data []byte
}

// MarshalJSON writes content as a string, or, when the message has
// images, as a list of parts: the text, then each image as a data URL.
func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message // without this method
	if len(m.Images) == 0 {
		return json.Marshal(plain(m))
	}
	type imageURL struct {
		URL string `json:"url"`
	}
	type part struct {
		Type     string    `json:"type"`
		Text     string    `json:"text,omitempty"`
		ImageURL *imageURL `json:"image_url,omitempty"`
	}
	parts := []part{{Type: "text", Text: m.Content}}
	for _, img := range m.Images {
		url := "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
		parts = append(parts, part{Type: "image_url", ImageURL: &imageURL{URL: url}})
	}
	return json.Marshal(struct {
		plain
		Content []part `json:"content"`
	}{plain(m), parts})
}

// ToolCall represents a tool invocation
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// Tool definition for the API
type Tool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string                 `json:"name"`
		Description string                 `json:"description"`
		Parameters  map[string]interface{} `json:"parameters"`
	} `json:"function"`
}

// ChatRequest is the request to the chat API
type ChatRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Temperature *float64  `json:"temperature,omitempty"`
	Stream      bool      `json:"stream"`
	MaxTokens   int       `json:"max_tokens,omitempty"`

	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	ResponseFormat  json.RawMessage `json:"response_format,omitempty"`
	// StreamOptions asks for token usage, which a stream may otherwise
	// leave out.
	StreamOptions StreamOptions `json:"stream_options"`
	Tools         []Tool        `json:"tools,omitempty"`
}

// StreamOptions are the options of a streaming request.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// ChatResponse is a non-streaming response
type ChatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

// StreamChunk is a chunk from streaming response
type StreamChunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
			// Servers that separate reasoning server-side put it here.
			// reasoning_content is DeepSeek/vLLM; reasoning is OpenRouter.
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	// Usage comes with one of the last chunks, which may have no choices.
	Usage *wireUsage `json:"usage"`
}

// wireUsage is token usage as the API reports it.
type wireUsage struct {
	PromptTokens        *int `json:"prompt_tokens"`
	CompletionTokens    *int `json:"completion_tokens"`
	TotalTokens         *int `json:"total_tokens"`
	PromptTokensDetails struct {
		CachedTokens *int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens *int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (w wireUsage) usage() *usage.Usage {
	return &usage.Usage{
		InputTokens:     w.PromptTokens,
		OutputTokens:    w.CompletionTokens,
		TotalTokens:     w.TotalTokens,
		CachedTokens:    w.PromptTokensDetails.CachedTokens,
		ReasoningTokens: w.CompletionTokensDetails.ReasoningTokens,
	}
}

// ChatResult contains the response and any tool calls
type ChatResult struct {
	Content   string
	Reasoning string
	ToolCalls []ToolCall
	// FinishReason is why the model stopped, as the API reports it;
	// empty if it didn't.
	FinishReason string
	// Usage is nil if the API didn't report any.
	Usage *usage.Usage
	// FirstToken is the time from the request to the first reasoning,
	// content or tool call; nil if none arrived. Like Duration, it is of
	// the last attempt.
	FirstToken *time.Duration
	// FirstContent is the time to the first content or tool call, not
	// counting reasoning; nil if none arrived.
	FirstContent *time.Duration
	// Duration is from sending the request to the end of the reply.
	Duration time.Duration
	// Attempts is how often the request was sent, and RetryTime the time
	// from the first attempt to the start of the last.
	Attempts  int
	RetryTime time.Duration
}

// CutOff reports whether the reply ended at a token limit: MaxTokens, or
// one of the model's own.
func (r *ChatResult) CutOff() bool { return r.FinishReason == "length" }

// StreamHandler receives the response as it arrives. Reasoning is delivered
// separately from answer content so callers never have to unpick one from the
// other. OnRetry is called before the wait for another attempt. Any callback
// may be nil.
type StreamHandler struct {
	OnToken   func(string)
	OnThought func(string)
	OnRetry   func(Retry)
}

// Client is an OpenAI-compatible API client
type Client struct {
	Endpoint string
	// Key is fetched before every request; nil sends no Authorization
	// header.
	Key secret.Source

	// Thinking controls reasoning separation. The zero value means auto.
	Thinking Thinking

	// MaxTokens is where a reply is cut off; 0 sends no limit.
	MaxTokens int

	// Temperature is the sampling temperature; nil sends none, which
	// leaves it to the model.
	Temperature *float64

	// ReasoningEffort is how much the model reasons, in the provider's
	// terms; empty sends none.
	ReasoningEffort string

	// ResponseFormat is the JSON of the format replies must have, e.g.
	// {"type": "json_object"}; nil sends none.
	ResponseFormat json.RawMessage

	sleep func(time.Duration) // time.Sleep, except in tests
}

// NewClient creates a new LLM client
func NewClient(endpoint string, key secret.Source) *Client {
	return &Client{
		Endpoint: strings.TrimSuffix(endpoint, "/"),
		Key:      key,
		sleep:    time.Sleep,
	}
}

// authorize sets the Bearer header from a freshly fetched key.
func (c *Client) authorize(req *http.Request) error {
	key, err := c.Key.Get(req.Context())
	if err != nil {
		return fmt.Errorf("api key: %w", err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return nil
}

// Model is one entry from the /models listing.
type Model struct {
	ID      string `json:"id"`
	OwnedBy string `json:"owned_by"`
}

// ListModels calls GET /models and returns the ids the endpoint advertises.
// A non-200 response is surfaced verbatim so callers can distinguish auth
// failures from a wrong URL from a model that just isn't there.
func (c *Client) ListModels() ([]Model, error) {
	httpReq, err := http.NewRequest("GET", c.Endpoint+"/models", nil)
	if err != nil {
		return nil, err
	}
	if err := c.authorize(httpReq); err != nil {
		return nil, err
	}

	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API error %d: %s", resp.StatusCode, string(body))
	}

	var out struct {
		Data []Model `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode /models response: %w", err)
	}
	return out.Data, nil
}

// ChatStream sends a chat request and streams the response, sending it
// again if it is rate limited. The result is never nil: with an error, it
// has what arrived, if anything, and the attempts made.
func (c *Client) ChatStream(model string, messages []Message, tools []Tool, h StreamHandler) (*ChatResult, error) {
	req := ChatRequest{
		Model:       model,
		Messages:    messages,
		Temperature: c.Temperature,
		Stream:      true,
		MaxTokens:   c.MaxTokens,
		Tools:       tools,

		ReasoningEffort: c.ReasoningEffort,
		ResponseFormat:  c.ResponseFormat,
		StreamOptions:   StreamOptions{IncludeUsage: true},
	}

	body, err := json.Marshal(req)
	if err != nil {
		return &ChatResult{}, err
	}

	start := time.Now()
	for attempt := 1; ; attempt++ {
		attemptStart := time.Now()
		result, err := c.stream(body, h)
		result.Attempts = attempt
		result.RetryTime = attemptStart.Sub(start)
		if err == nil {
			return result, nil
		}
		wait, giveUp := retryWait(err, attempt)
		if giveUp != nil {
			return result, giveUp
		}
		if h.OnRetry != nil {
			h.OnRetry(Retry{Attempt: attempt, Wait: wait, Err: err})
		}
		c.sleep(wait)
	}
}

// stream sends a request body once and streams the response. The result
// is never nil. Its Duration, FirstToken and FirstContent count from when
// the request is sent; a request that wasn't sent has a Duration of 0.
func (c *Client) stream(body []byte, h StreamHandler) (result *ChatResult, err error) {
	httpReq, err := http.NewRequest("POST", c.Endpoint+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return &ChatResult{}, err
	}

	httpReq.Header.Set("Content-Type", "application/json")
	if err := c.authorize(httpReq); err != nil {
		return &ChatResult{}, err
	}

	start := time.Now()
	defer func() { result.Duration = time.Since(start) }()
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return &ChatResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == http.StatusTooManyRequests {
			return &ChatResult{}, newRateLimitError(resp.Header, body)
		}
		return &ChatResult{}, fmt.Errorf("API error %d: %s", resp.StatusCode, string(body))
	}

	var tokens *usage.Usage
	var firstToken, firstContent *time.Duration
	var finishReason string
	// sawContent notes the time of the first content or tool call.
	sawContent := func() {
		if firstContent == nil {
			d := time.Since(start)
			firstContent = &d
		}
	}

	// Parse SSE stream
	var fullContent, fullReasoning strings.Builder
	toolCalls := make(map[int]*ToolCall) // Index -> ToolCall
	reader := bufio.NewReader(resp.Body)

	thinking := c.Thinking.normalize()
	onContent := func(s string) {
		sawContent()
		fullContent.WriteString(s)
		if h.OnToken != nil {
			h.OnToken(s)
		}
	}
	onThought := func(s string) {
		fullReasoning.WriteString(s)
		if h.OnThought != nil {
			h.OnThought(s)
		}
	}
	var split *splitter
	if thinking.scansTags() {
		split = &splitter{openTag: thinking.OpenTag, closeTag: thinking.CloseTag}
	}

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				break
			}
			return &ChatResult{
				Content:    fullContent.String(),
				Reasoning:  fullReasoning.String(),
				Usage:      tokens,
				FirstToken: firstToken,

				FirstContent: firstContent,
			}, err
		}

		line = strings.TrimSpace(line)
		if line == "" || line == "data: [DONE]" {
			continue
		}

		if !strings.HasPrefix(line, "data: ") {
			continue
		}

		data := strings.TrimPrefix(line, "data: ")
		var chunk StreamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}

		if chunk.Usage != nil {
			tokens = chunk.Usage.usage()
		}

		if len(chunk.Choices) > 0 {
			delta := chunk.Choices[0].Delta

			if r := chunk.Choices[0].FinishReason; r != "" {
				finishReason = r
			}

			if firstToken == nil && (delta.Content != "" || delta.ReasoningContent != "" ||
				delta.Reasoning != "" || len(delta.ToolCalls) > 0) {
				d := time.Since(start)
				firstToken = &d
			}

			// Reasoning the server already separated for us
			if thinking.readsField() {
				if r := delta.ReasoningContent; r != "" {
					onThought(r)
				} else if r := delta.Reasoning; r != "" {
					onThought(r)
				}
			}

			// Handle content
			if delta.Content != "" {
				if split != nil {
					split.Write(delta.Content, onContent, onThought)
				} else {
					onContent(delta.Content)
				}
			}

			// Handle tool calls
			if len(delta.ToolCalls) > 0 {
				sawContent()
			}
			for _, tc := range delta.ToolCalls {
				if _, exists := toolCalls[tc.Index]; !exists {
					toolCalls[tc.Index] = &ToolCall{
						ID:   tc.ID,
						Type: tc.Type,
					}
				}
				call := toolCalls[tc.Index]
				if tc.ID != "" {
					call.ID = tc.ID
				}
				if tc.Type != "" {
					call.Type = tc.Type
				}
				if tc.Function.Name != "" {
					call.Function.Name = tc.Function.Name
				}
				call.Function.Arguments += tc.Function.Arguments
			}
		}
	}

	if split != nil {
		split.Close(onContent, onThought)
	}

	// Convert tool calls map to slice
	var resultToolCalls []ToolCall
	for i := 0; i < len(toolCalls); i++ {
		if tc, ok := toolCalls[i]; ok {
			resultToolCalls = append(resultToolCalls, *tc)
		}
	}

	return &ChatResult{
		Content:    fullContent.String(),
		Reasoning:  fullReasoning.String(),
		ToolCalls:  resultToolCalls,
		Usage:      tokens,
		FirstToken: firstToken,

		FirstContent: firstContent,
		FinishReason: finishReason,
	}, nil
}
