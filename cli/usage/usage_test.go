package usage

import (
	"encoding/json"
	"testing"
)

func n(v int) *int { return &v }

func TestSum(t *testing.T) {
	full := &Usage{InputTokens: n(10), OutputTokens: n(2), TotalTokens: n(12), CachedTokens: n(0), ReasoningTokens: n(1)}
	noCache := &Usage{InputTokens: n(5), OutputTokens: n(1), TotalTokens: n(6)}

	tests := []struct {
		name  string
		parts []*Usage
		want  string
	}{
		{"nothing", nil, `null`},
		{"one unknown call makes the sum unknown", []*Usage{full, nil}, `null`},
		{"nothing known", []*Usage{{}}, `null`},
		{"reported zeros stay zero", []*Usage{full, full},
			`{"input_tokens":20,"output_tokens":4,"total_tokens":24,"cached_tokens":0,"reasoning_tokens":2}`},
		{"fields are unknown one by one", []*Usage{full, noCache},
			`{"input_tokens":15,"output_tokens":3,"total_tokens":18,"cached_tokens":null,"reasoning_tokens":null}`},
	}
	for _, tt := range tests {
		got, _ := json.Marshal(Sum(tt.parts))
		if string(got) != tt.want {
			t.Errorf("%s: got %s, want %s", tt.name, got, tt.want)
		}
	}
}
