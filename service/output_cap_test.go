package service

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/tokenkit"

	"github.com/MoeForge/moego/ojson"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const capModel = "gpt-4o"

func newTestCap(format types.RelayFormat, limit int) *OutputCap {
	return &OutputCap{format: format, model: capModel, limit: limit, includeUsage: true, promptTokens: 10,
		claudeOpenBlock: -1, openIndex: -1}
}

// feed sends events through the cap and returns everything written to the client.
func feed(o *OutputCap, events []OutputEvent) []OutputEvent {
	var written []OutputEvent
	for _, event := range events {
		written = append(written, o.StreamEvent(event.Type, event.Data)...)
	}
	return written
}

const capDelta = "one two three four five "

func TestOutputCapChatStreamEndsWithLength(t *testing.T) {
	o := newTestCap(types.RelayFormatOpenAI, 12)
	chunk := `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"` + capDelta + `"},"finish_reason":null}]}`
	events := []OutputEvent{}
	for range 6 {
		events = append(events, OutputEvent{Data: chunk})
	}
	events = append(events, OutputEvent{Data: "[DONE]"})
	written := feed(o, events)

	require.True(t, o.Truncated())
	text := strings.Builder{}
	finish := ""
	for _, event := range written {
		if event.Data == "[DONE]" {
			continue
		}
		text.WriteString(ojson.Get(event.Data, "choices.0.delta.content").String())
		if reason := ojson.Get(event.Data, "choices.0.finish_reason").String(); reason != "" {
			finish = reason
		}
	}
	assert.Equal(t, "length", finish)
	assert.LessOrEqual(t, tokenkit.Estimate(capModel, text.String()), 12)
	assert.Equal(t, "[DONE]", written[len(written)-1].Data, "the stream ends once, with the cap's [DONE]")
	usageChunk := written[len(written)-2].Data
	assert.Equal(t, int64(12), ojson.Get(usageChunk, "usage.completion_tokens").Int())
	assert.Empty(t, o.StreamEvent("", chunk), "nothing is written after the cut")

	settled, cut := o.SettleUsage(&dto.Usage{PromptTokens: 30, CompletionTokens: 0})
	require.True(t, cut)
	assert.Equal(t, 30, settled.PromptTokens, "input is billed in full")
	assert.Equal(t, o.received, settled.CompletionTokens, "output is billed as received from upstream")
	assert.GreaterOrEqual(t, settled.CompletionTokens, 12)
}

func TestOutputCapStreamUnderLimitPassesThrough(t *testing.T) {
	o := newTestCap(types.RelayFormatOpenAI, 1000)
	chunk := `{"id":"c1","choices":[{"index":0,"delta":{"content":"` + capDelta + `"}}]}`
	written := feed(o, []OutputEvent{{Data: chunk}, {Data: "[DONE]"}})
	assert.Equal(t, []OutputEvent{{Data: chunk}, {Data: "[DONE]"}}, written)
	assert.False(t, o.Truncated())
	usage := &dto.Usage{PromptTokens: 5, CompletionTokens: 7}
	settled, cut := o.SettleUsage(usage)
	assert.False(t, cut)
	assert.Same(t, usage, settled)
}

func TestOutputCapClaudeStreamEndsWithMaxTokens(t *testing.T) {
	o := newTestCap(types.RelayFormatClaude, 12)
	delta := `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + capDelta + `"}}`
	events := []OutputEvent{
		{Type: "message_start", Data: `{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10}}}`},
		{Type: "content_block_start", Data: `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
	}
	for range 6 {
		events = append(events, OutputEvent{Type: "content_block_delta", Data: delta})
	}
	events = append(events, OutputEvent{Type: "content_block_stop", Data: `{"type":"content_block_stop","index":0}`},
		OutputEvent{Type: "message_delta", Data: `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`},
		OutputEvent{Type: "message_stop", Data: `{"type":"message_stop"}`})
	written := feed(o, events)

	require.True(t, o.Truncated())
	types := []string{}
	for _, event := range written {
		types = append(types, event.Type)
	}
	assert.Equal(t, []string{"content_block_stop", "message_delta", "message_stop"}, types[len(types)-3:])
	assert.Equal(t, "max_tokens", ojson.Get(written[len(written)-2].Data, "delta.stop_reason").String())
	assert.Equal(t, 1, strings.Count(strings.Join(types, ","), "message_stop"), "the upstream end_turn is never sent")
}

func TestOutputCapResponsesStreamEndsIncomplete(t *testing.T) {
	o := newTestCap(types.RelayFormatOpenAIResponses, 12)
	delta := `{"type":"response.output_text.delta","sequence_number":%d,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"` + capDelta + `"}`
	events := []OutputEvent{
		{Type: "response.created", Data: `{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","model":"m","status":"in_progress","output":[]}}`},
		{Type: "response.output_item.added", Data: `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress","content":[]}}`},
	}
	for i := range 6 {
		events = append(events, OutputEvent{Type: "response.output_text.delta", Data: strings.Replace(delta, "%d", string(rune('2'+i)), 1)})
	}
	written := feed(o, events)

	require.True(t, o.Truncated())
	last := written[len(written)-1]
	assert.Equal(t, "response.incomplete", last.Type)
	assert.Equal(t, "incomplete", ojson.Get(last.Data, "response.status").String())
	assert.Equal(t, "max_output_tokens", ojson.Get(last.Data, "response.incomplete_details.reason").String())
	assert.Equal(t, "resp_1", ojson.Get(last.Data, "response.id").String())
	assert.Equal(t, int64(12), ojson.Get(last.Data, "response.usage.output_tokens").Int())
	finalText := ojson.Get(last.Data, "response.output.0.content.0.text").String()
	assert.LessOrEqual(t, tokenkit.Estimate(capModel, finalText), 12)
	assert.NotEmpty(t, finalText)
	itemDone := written[len(written)-2]
	assert.Equal(t, "response.output_item.done", itemDone.Type)
	assert.Equal(t, "incomplete", ojson.Get(itemDone.Data, "item.status").String())
	assert.Greater(t, ojson.Get(last.Data, "sequence_number").Int(), ojson.Get(itemDone.Data, "sequence_number").Int())
}

func TestOutputCapBodies(t *testing.T) {
	long := strings.Repeat(capDelta, 6)
	cases := []struct {
		name    string
		format  types.RelayFormat
		body    string
		textAt  string
		endAt   string
		endWant string
	}{
		{"chat", types.RelayFormatOpenAI,
			`{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"` + long + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":40,"total_tokens":50}}`,
			"choices.0.message.content", "choices.0.finish_reason", "length"},
		{"claude", types.RelayFormatClaude,
			`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"` + long + `"},{"type":"tool_use","id":"t1","name":"f","input":{"a":1}}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":40}}`,
			"content.0.text", "stop_reason", "max_tokens"},
		{"responses", types.RelayFormatOpenAIResponses,
			`{"id":"resp_1","object":"response","status":"completed","output":[{"id":"msg_1","type":"message","status":"completed","content":[{"type":"output_text","text":"` + long + `"}]}],"usage":{"input_tokens":10,"output_tokens":40,"total_tokens":50}}`,
			"output.0.content.0.text", "incomplete_details.reason", "max_output_tokens"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := newTestCap(tc.format, 12)
			out := string(o.Body([]byte(tc.body)))
			assert.Equal(t, tc.endWant, ojson.Get(out, tc.endAt).String())
			text := ojson.Get(out, tc.textAt).String()
			assert.NotEmpty(t, text)
			assert.LessOrEqual(t, tokenkit.Estimate(capModel, text), 12)
			assert.JSONEq(t, ojson.Get(tc.body, "usage").Raw, ojson.Get(out, "usage").Raw,
				"the whole body was generated and billed upstream, so usage stays upstream's")
			_, cut := o.SettleUsage(&dto.Usage{PromptTokens: 10, CompletionTokens: 40})
			assert.False(t, cut, "a cut body is billed as upstream reported it")
			assert.True(t, o.CutAtLimit(), "the consume log still records the cut")

			roomy := newTestCap(tc.format, 1000)
			assert.Equal(t, tc.body, string(roomy.Body([]byte(tc.body))))
			assert.False(t, roomy.CutAtLimit())
		})
	}
	claude := string(newTestCap(types.RelayFormatClaude, 12).Body([]byte(cases[1].body)))
	assert.False(t, ojson.Get(claude, "content.1").Exists(), "content after the cut, including a whole tool call, is dropped")
}
