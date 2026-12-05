package common

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStripUpstreamCost(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"chat usage",
			`{"id":"c1","choices":[],"usage":{"prompt_tokens":38,"completion_tokens":60,"buyer_cost_micro":10,"cost":1e-05}}`,
			`{"id":"c1","choices":[],"usage":{"prompt_tokens":38,"completion_tokens":60}}`},
		{"responses completed event",
			`{"type":"response.completed","response":{"id":"r1","usage":{"input_tokens":3,"output_tokens":2,"buyer_cost_micro":302,"cost":0.000302}}}`,
			`{"type":"response.completed","response":{"id":"r1","usage":{"input_tokens":3,"output_tokens":2}}}`},
		{"claude converted usage carries internal billing_usage",
			`{"type":"message","usage":{"input_tokens":5,"output_tokens":16,"billing_usage":{"source":"oai_chat","openai_usage":{"cost":1e-06}}}}`,
			`{"type":"message","usage":{"input_tokens":5,"output_tokens":16}}`},
		{"claude message_start",
			`{"type":"message_start","message":{"id":"m1","usage":{"input_tokens":5,"cost":0.1}}}`,
			`{"type":"message_start","message":{"id":"m1","usage":{"input_tokens":5}}}`},
		{"openrouter style",
			`{"usage":{"total_tokens":9,"cost":0.02,"is_byok":false,"cost_details":{"upstream_inference_cost":0.02}}}`,
			`{"usage":{"total_tokens":9}}`},
		{"answer text mentioning cost is untouched",
			`{"choices":[{"delta":{"content":"the \"cost\": 3 dollars"}}]}`,
			`{"choices":[{"delta":{"content":"the \"cost\": 3 dollars"}}]}`},
		{"a cost field outside usage is untouched",
			`{"data":[{"cost":1}],"usage":{"total_tokens":1}}`,
			`{"data":[{"cost":1}],"usage":{"total_tokens":1}}`},
	}
	for _, tc := range cases {
		assert.JSONEq(t, tc.want, string(StripUpstreamCost([]byte(tc.in))), tc.name)
		assert.Equal(t, string(StripUpstreamCost([]byte(tc.in))), StripUpstreamCostString(tc.in), tc.name)
	}
	for _, raw := range []string{`[DONE]`, `data: {"usage":{"cost":1}`, ``} {
		assert.Equal(t, raw, string(StripUpstreamCost([]byte(raw))), "not JSON: unchanged")
	}
}
