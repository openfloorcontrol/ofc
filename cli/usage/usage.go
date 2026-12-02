// Package usage holds token counts as model providers and agents report
// them. Every count may be unknown, which is different from zero.
package usage

// Usage is the tokens of one or several model calls. A nil field is a
// count that wasn't reported, and a nil *Usage means none was.
//
// Counts are as reported: whether InputTokens includes CachedTokens, and
// OutputTokens includes ReasoningTokens, is up to the provider or agent.
type Usage struct {
	InputTokens     *int `json:"input_tokens"`
	OutputTokens    *int `json:"output_tokens"`
	TotalTokens     *int `json:"total_tokens"`
	CachedTokens    *int `json:"cached_tokens"`
	ReasoningTokens *int `json:"reasoning_tokens"`
}

// Sum adds up the parts, field by field. A field that is unknown in one
// part is unknown in the sum; a sum without known fields is nil.
func Sum(parts []*Usage) *Usage {
	if len(parts) == 0 {
		return nil
	}
	for _, p := range parts {
		if p == nil {
			return nil
		}
	}
	sum := func(field func(*Usage) *int) *int {
		total := 0
		for _, p := range parts {
			n := field(p)
			if n == nil {
				return nil
			}
			total += *n
		}
		return &total
	}
	u := Usage{
		InputTokens:     sum(func(u *Usage) *int { return u.InputTokens }),
		OutputTokens:    sum(func(u *Usage) *int { return u.OutputTokens }),
		TotalTokens:     sum(func(u *Usage) *int { return u.TotalTokens }),
		CachedTokens:    sum(func(u *Usage) *int { return u.CachedTokens }),
		ReasoningTokens: sum(func(u *Usage) *int { return u.ReasoningTokens }),
	}
	if u == (Usage{}) {
		return nil
	}
	return &u
}
