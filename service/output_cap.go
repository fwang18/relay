package service

import (
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/tokenkit"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

const outputCapContextKey = "relay_output_cap"

// OutputCapEnabled turns relay-side enforcement of the client's output limit
// on or off (RELAY_OUTPUT_CAP=0 turns it off).
var OutputCapEnabled = common.GetEnvOrDefaultBool("RELAY_OUTPUT_CAP", true)

// OutputEvent is one event written to the client: Type is the SSE event name
// (empty for chat completions), Data its payload.
type OutputEvent struct {
	Type string
	Data string
}

// OutputCap enforces the output limit the client asked for (chat
// max_completion_tokens / max_tokens, Responses max_output_tokens, Claude
// max_tokens) at the relay, because some upstreams ignore it. When the
// visible output would pass the limit, the answer ends the way the vendor ends
// a length stop (chat finish_reason "length", Claude stop_reason "max_tokens",
// Responses status "incomplete" with reason "max_output_tokens") and the
// stream stops reading upstream. Billing then charges the output received from
// upstream up to that point, not upstream's own count of a longer answer.
type OutputCap struct {
	mu           sync.Mutex
	format       types.RelayFormat
	model        string
	limit        int
	includeUsage bool
	sent         int
	received     int
	truncated    bool
	bodyCut      bool
	promptTokens int

	// chat completions stream
	chatID      string
	chatModel   string
	chatCreated int64

	// Claude stream
	claudeOpenBlock int64

	// Responses stream
	responseBase map[string]any
	sequence     int64
	doneItems    []any
	openItem     map[string]any
	openIndex    int64
	openText     map[int64]*strings.Builder
	openSummary  strings.Builder
	openArgs     strings.Builder
}

// StartOutputCap installs the cap for one relay attempt, replacing the cap of
// an earlier attempt. Requests without a client limit get none.
func StartOutputCap(c *gin.Context, format types.RelayFormat, info *relaycommon.RelayInfo) {
	if c == nil {
		return
	}
	c.Set(outputCapContextKey, (*OutputCap)(nil))
	if !OutputCapEnabled || info == nil {
		return
	}
	var limit *uint
	includeUsage := false
	switch req := info.Request.(type) {
	case *dto.GeneralOpenAIRequest:
		if format != types.RelayFormatOpenAI || info.RelayMode != relayconstant.RelayModeChatCompletions {
			return
		}
		limit = req.MaxTokens
		if req.MaxCompletionTokens != nil {
			limit = req.MaxCompletionTokens
		}
		includeUsage = req.StreamOptions != nil && req.StreamOptions.IncludeUsage
	case *dto.OpenAIResponsesRequest:
		if format != types.RelayFormatOpenAIResponses {
			return
		}
		limit = req.MaxOutputTokens
	case *dto.ClaudeRequest:
		if format != types.RelayFormatClaude {
			return
		}
		limit = req.MaxTokens
	}
	if limit == nil || *limit == 0 {
		return
	}
	c.Set(outputCapContextKey, &OutputCap{
		format:          format,
		model:           info.OriginModelName,
		limit:           int(*limit),
		includeUsage:    includeUsage,
		promptTokens:    info.GetEstimatePromptTokens(),
		claudeOpenBlock: -1,
		openIndex:       -1,
	})
}

// OutputCapOf returns the cap of the current attempt, or nil.
func OutputCapOf(c *gin.Context) *OutputCap {
	if c == nil {
		return nil
	}
	value, ok := c.Get(outputCapContextKey)
	if !ok {
		return nil
	}
	oc, _ := value.(*OutputCap)
	return oc
}

// Truncated reports whether the answer was cut at the limit.
func (o *OutputCap) Truncated() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.truncated
}

// CutAtLimit reports whether the answer, streamed or not, was cut at the
// client's limit. Unlike Truncated it includes a non-stream body cut, which
// keeps upstream's billing; it only feeds the consume log.
func (o *OutputCap) CutAtLimit() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.truncated || o.bodyCut
}

// SettleUsage returns the usage to bill when the answer was cut: input as
// upstream reported it (or the request estimate), output as the tokens
// received from upstream before the relay stopped reading. ok is false when
// the answer was not cut and the usage stays as it is.
func (o *OutputCap) SettleUsage(usage *dto.Usage) (*dto.Usage, bool) {
	if !o.Truncated() {
		return usage, false
	}
	o.mu.Lock()
	received := o.received
	o.mu.Unlock()
	settled := &dto.Usage{}
	if base := effectiveBillingUsage(usage); base != nil {
		*settled = *base
	}
	settled.BillingUsage = nil
	if settled.PromptTokens == 0 && settled.InputTokens == 0 {
		settled.PromptTokens = o.promptTokens
	}
	settled.CompletionTokens = received
	if settled.OutputTokens != 0 {
		settled.OutputTokens = received
	}
	settled.CompletionTokenDetails.ReasoningTokens = min(settled.CompletionTokenDetails.ReasoningTokens, received)
	if settled.OutputTokensDetails != nil {
		details := *settled.OutputTokensDetails
		details.ReasoningTokens = min(details.ReasoningTokens, received)
		settled.OutputTokensDetails = &details
	}
	settled.TotalTokens = settled.PromptTokens + received
	return settled, true
}

// textBudget walks the text pieces of one output in order and cuts the piece
// that passes the limit. It returns the kept text of each piece and whether
// the limit was reached.
func (o *OutputCap) textBudget(pieces []string) ([]string, bool) {
	kept := make([]string, len(pieces))
	cut := false
	for i, text := range pieces {
		if text == "" {
			continue
		}
		n := tokenkit.Estimate(o.model, text)
		o.received += n
		if cut {
			continue
		}
		if o.sent+n <= o.limit {
			o.sent += n
			kept[i] = text
			continue
		}
		kept[i] = prefixWithinTokens(o.model, text, o.limit-o.sent)
		o.sent = o.limit
		cut = true
	}
	return kept, cut
}

// prefixWithinTokens is the longest rune prefix of text whose estimate fits
// in budget tokens.
func prefixWithinTokens(model, text string, budget int) string {
	if budget <= 0 {
		return ""
	}
	runes := []rune(text)
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if tokenkit.Estimate(model, string(runes[:mid])) <= budget {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return string(runes[:lo])
}

// StreamEvent filters one outgoing stream event. It returns the events to
// write in its place: the event itself while under the limit, the cut event
// plus the protocol's closing events when the limit is reached, and nothing
// after that.
func (o *OutputCap) StreamEvent(eventType, data string) []OutputEvent {
	if o == nil {
		return []OutputEvent{{Type: eventType, Data: data}}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.truncated {
		return nil
	}
	switch o.format {
	case types.RelayFormatOpenAI:
		return o.chatStreamEvent(data)
	case types.RelayFormatClaude:
		return o.claudeStreamEvent(eventType, data)
	case types.RelayFormatOpenAIResponses:
		return o.responsesStreamEvent(eventType, data)
	}
	return []OutputEvent{{Type: eventType, Data: data}}
}

func (o *OutputCap) finish(model string) {
	o.truncated = true
	logger.LogInfo(nil, common.LogText("output cut at the client limit: model=%s limit=%d received=%d", model, o.limit, o.received))
}

func (o *OutputCap) chatStreamEvent(data string) []OutputEvent {
	pass := []OutputEvent{{Data: data}}
	if strings.TrimSpace(data) == "[DONE]" || !ojson.Valid(data) {
		return pass
	}
	if id := ojson.Get(data, "id").String(); id != "" {
		o.chatID = id
	}
	if model := ojson.Get(data, "model").String(); model != "" {
		o.chatModel = model
	}
	if created := ojson.Get(data, "created").Int(); created != 0 {
		o.chatCreated = created
	}
	paths := []string{}
	pieces := []string{}
	for _, field := range []string{"reasoning_content", "reasoning", "content"} {
		path := "choices.0.delta." + field
		if value := ojson.Get(data, path); value.Exists() && value.String() != "" {
			paths = append(paths, path)
			pieces = append(pieces, value.String())
		}
	}
	for i, call := range ojson.Get(data, "choices.0.delta.tool_calls").Array() {
		if args := call.Get("function.arguments").String(); args != "" {
			paths = append(paths, "choices.0.delta.tool_calls."+strconv.Itoa(i)+".function.arguments")
			pieces = append(pieces, args)
		}
	}
	if len(pieces) == 0 {
		return pass
	}
	kept, cut := o.textBudget(pieces)
	if !cut {
		return pass
	}
	out := []OutputEvent{}
	cutChunk := data
	for i, path := range paths {
		if updated, err := ojson.Set(cutChunk, path, kept[i]); err == nil {
			cutChunk = updated
		}
	}
	if updated, err := ojson.Set(cutChunk, "choices.0.finish_reason", "length"); err == nil {
		cutChunk = updated
	}
	out = append(out, OutputEvent{Data: cutChunk})
	if o.includeUsage {
		usage := map[string]any{
			"id": o.chatID, "object": "chat.completion.chunk", "created": o.chatCreated, "model": o.chatModel,
			"choices": []any{},
			"usage": map[string]any{
				"prompt_tokens": o.promptTokens, "completion_tokens": o.sent, "total_tokens": o.promptTokens + o.sent,
			},
		}
		if payload, err := common.Marshal(usage); err == nil {
			out = append(out, OutputEvent{Data: string(payload)})
		}
	}
	out = append(out, OutputEvent{Data: "[DONE]"})
	o.finish(o.chatModel)
	return out
}

func (o *OutputCap) claudeStreamEvent(eventType, data string) []OutputEvent {
	pass := []OutputEvent{{Type: eventType, Data: data}}
	if eventType == "" {
		eventType = ojson.Get(data, "type").String()
	}
	switch eventType {
	case "content_block_start":
		o.claudeOpenBlock = ojson.Get(data, "index").Int()
		return pass
	case "content_block_stop":
		o.claudeOpenBlock = -1
		return pass
	case "content_block_delta":
	default:
		return pass
	}
	path := ""
	for _, field := range []string{"delta.text", "delta.thinking", "delta.partial_json"} {
		if ojson.Get(data, field).Exists() {
			path = field
			break
		}
	}
	if path == "" {
		return pass
	}
	kept, cut := o.textBudget([]string{ojson.Get(data, path).String()})
	if !cut {
		return pass
	}
	out := []OutputEvent{}
	if kept[0] != "" {
		if updated, err := ojson.Set(data, path, kept[0]); err == nil {
			out = append(out, OutputEvent{Type: eventType, Data: updated})
		}
	}
	index := ojson.Get(data, "index").Int()
	out = append(out, o.claudeClosingEvents(index)...)
	o.finish(o.model)
	return out
}

func (o *OutputCap) claudeClosingEvents(index int64) []OutputEvent {
	events := []map[string]any{
		{"type": "content_block_stop", "index": index},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": "max_tokens", "stop_sequence": nil},
			"usage": map[string]any{"output_tokens": o.sent}},
		{"type": "message_stop"},
	}
	out := make([]OutputEvent, 0, len(events))
	for _, event := range events {
		if payload, err := common.Marshal(event); err == nil {
			out = append(out, OutputEvent{Type: event["type"].(string), Data: string(payload)})
		}
	}
	return out
}

func (o *OutputCap) responsesStreamEvent(eventType, data string) []OutputEvent {
	pass := []OutputEvent{{Type: eventType, Data: data}}
	if !ojson.Valid(data) {
		return pass
	}
	if eventType == "" {
		eventType = ojson.Get(data, "type").String()
	}
	if seq := ojson.Get(data, "sequence_number"); seq.Exists() {
		o.sequence = seq.Int()
	}
	switch eventType {
	case "response.created", "response.in_progress":
		var base map[string]any
		if raw := ojson.Get(data, "response").Raw; raw != "" && common.UnmarshalJsonStr(raw, &base) == nil {
			o.responseBase = base
		}
		return pass
	case "response.output_item.added":
		var item map[string]any
		_ = common.UnmarshalJsonStr(ojson.Get(data, "item").Raw, &item)
		o.openItem = item
		o.openIndex = ojson.Get(data, "output_index").Int()
		o.openText = map[int64]*strings.Builder{}
		o.openSummary.Reset()
		o.openArgs.Reset()
		return pass
	case "response.output_item.done":
		var item any
		if common.UnmarshalJsonStr(ojson.Get(data, "item").Raw, &item) == nil {
			o.doneItems = append(o.doneItems, item)
		}
		o.openItem = nil
		return pass
	case "response.output_text.delta", "response.refusal.delta", "response.reasoning_summary_text.delta",
		"response.reasoning_text.delta", "response.function_call_arguments.delta":
	default:
		return pass
	}
	delta := ojson.Get(data, "delta").String()
	kept, cut := o.textBudget([]string{delta})
	o.noteResponsesDelta(eventType, ojson.Get(data, "content_index").Int(), kept[0])
	if !cut {
		return pass
	}
	out := []OutputEvent{}
	if kept[0] != "" {
		if updated, err := ojson.Set(data, "delta", kept[0]); err == nil {
			out = append(out, OutputEvent{Type: eventType, Data: updated})
		}
	}
	out = append(out, o.responsesClosingEvents()...)
	o.finish(o.model)
	return out
}

func (o *OutputCap) noteResponsesDelta(eventType string, contentIndex int64, text string) {
	if o.openItem == nil || text == "" {
		return
	}
	switch eventType {
	case "response.output_text.delta", "response.refusal.delta":
		builder := o.openText[contentIndex]
		if builder == nil {
			builder = &strings.Builder{}
			o.openText[contentIndex] = builder
		}
		builder.WriteString(text)
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		o.openSummary.WriteString(text)
	case "response.function_call_arguments.delta":
		o.openArgs.WriteString(text)
	}
}

func (o *OutputCap) nextSequence() int64 {
	o.sequence++
	return o.sequence
}

// responsesClosingEvents closes the open output item and ends the response
// as incomplete, the way the Responses API ends a max_output_tokens stop.
func (o *OutputCap) responsesClosingEvents() []OutputEvent {
	events := []map[string]any{}
	if item := o.openItem; item != nil {
		itemID, _ := item["id"].(string)
		switch item["type"] {
		case "message":
			content := []any{}
			for index := int64(0); index < int64(len(o.openText))+1; index++ {
				builder := o.openText[index]
				if builder == nil {
					continue
				}
				part := map[string]any{"type": "output_text", "text": builder.String(), "annotations": []any{}}
				content = append(content, part)
				events = append(events,
					map[string]any{"type": "response.output_text.done", "item_id": itemID, "output_index": o.openIndex,
						"content_index": index, "text": builder.String()},
					map[string]any{"type": "response.content_part.done", "item_id": itemID, "output_index": o.openIndex,
						"content_index": index, "part": part})
			}
			item["content"] = content
			item["status"] = "incomplete"
		case "function_call":
			item["arguments"] = o.openArgs.String()
			item["status"] = "incomplete"
			events = append(events, map[string]any{"type": "response.function_call_arguments.done", "item_id": itemID,
				"output_index": o.openIndex, "arguments": o.openArgs.String()})
		case "reasoning":
			if o.openSummary.Len() > 0 {
				item["summary"] = []any{map[string]any{"type": "summary_text", "text": o.openSummary.String()}}
			}
		}
		events = append(events, map[string]any{"type": "response.output_item.done", "output_index": o.openIndex, "item": item})
		o.doneItems = append(o.doneItems, item)
		o.openItem = nil
	}
	response := map[string]any{}
	for key, value := range o.responseBase {
		response[key] = value
	}
	response["status"] = "incomplete"
	response["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
	response["output"] = append([]any{}, o.doneItems...)
	response["usage"] = map[string]any{
		"input_tokens": o.promptTokens, "input_tokens_details": map[string]any{"cached_tokens": 0},
		"output_tokens": o.sent, "output_tokens_details": map[string]any{"reasoning_tokens": 0},
		"total_tokens": o.promptTokens + o.sent,
	}
	events = append(events, map[string]any{"type": "response.incomplete", "response": response})
	out := make([]OutputEvent, 0, len(events))
	for _, event := range events {
		event["sequence_number"] = o.nextSequence()
		if payload, err := common.Marshal(event); err == nil {
			out = append(out, OutputEvent{Type: event["type"].(string), Data: string(payload)})
		}
	}
	return out
}

// Body cuts a complete (non-stream) answer at the limit. Bodies of another
// shape, or answers within the limit, are returned unchanged.
func (o *OutputCap) Body(data []byte) []byte {
	if o == nil || len(data) == 0 {
		return data
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.truncated {
		return data
	}
	var body map[string]any
	if err := common.Unmarshal(data, &body); err != nil {
		return data
	}
	var cut bool
	switch o.format {
	case types.RelayFormatOpenAI:
		cut = o.cutChatBody(body)
	case types.RelayFormatClaude:
		cut = o.cutClaudeBody(body)
	case types.RelayFormatOpenAIResponses:
		cut = o.cutResponsesBody(body)
	}
	if !cut {
		return data
	}
	payload, err := common.Marshal(body)
	if err != nil {
		return data
	}
	// The whole answer was already generated and billed upstream, so usage
	// and billing stay as upstream reported them; only the text is cut.
	model, _ := body["model"].(string)
	logger.LogInfo(nil, common.LogText("output cut at the client limit: model=%s limit=%d", model, o.limit))
	o.bodyCut = true
	return payload
}

// textSlot is one text field of a parsed body, in output order.
type textSlot struct {
	owner map[string]any
	key   string
}

func (o *OutputCap) cutSlots(slots []textSlot) (bool, int) {
	pieces := make([]string, len(slots))
	for i, slot := range slots {
		pieces[i], _ = slot.owner[slot.key].(string)
	}
	kept, cut := o.textBudget(pieces)
	if !cut {
		return false, -1
	}
	at := -1
	for i, slot := range slots {
		if pieces[i] == "" {
			continue
		}
		slot.owner[slot.key] = kept[i]
		if at < 0 && kept[i] != pieces[i] {
			at = i
		}
	}
	return true, at
}

func (o *OutputCap) cutChatBody(body map[string]any) bool {
	choices, _ := body["choices"].([]any)
	if len(choices) == 0 {
		return false
	}
	choice, _ := choices[0].(map[string]any)
	message, _ := choice["message"].(map[string]any)
	if message == nil {
		return false
	}
	slots := []textSlot{{message, "reasoning_content"}, {message, "reasoning"}, {message, "content"}}
	calls, _ := message["tool_calls"].([]any)
	for _, call := range calls {
		if callMap, ok := call.(map[string]any); ok {
			if function, ok := callMap["function"].(map[string]any); ok {
				slots = append(slots, textSlot{function, "arguments"})
			}
		}
	}
	cut, _ := o.cutSlots(slots)
	if !cut {
		return false
	}
	choice["finish_reason"] = "length"
	return true
}

func (o *OutputCap) cutClaudeBody(body map[string]any) bool {
	if body["type"] != "message" {
		return false
	}
	blocks, _ := body["content"].([]any)
	slots := []textSlot{}
	slotBlock := []int{}
	for i, block := range blocks {
		blockMap, ok := block.(map[string]any)
		if !ok {
			continue
		}
		switch blockMap["type"] {
		case "text":
			slots = append(slots, textSlot{blockMap, "text"})
		case "thinking":
			slots = append(slots, textSlot{blockMap, "thinking"})
		case "tool_use":
			// A tool call cannot be cut in half; it is kept or dropped whole.
			input, _ := common.Marshal(blockMap["input"])
			holder := map[string]any{"input": string(input)}
			slots = append(slots, textSlot{holder, "input"})
		default:
			continue
		}
		slotBlock = append(slotBlock, i)
	}
	cut, at := o.cutSlots(slots)
	if !cut {
		return false
	}
	keep := len(blocks)
	if at >= 0 {
		keep = slotBlock[at] + 1
		if block, ok := blocks[slotBlock[at]].(map[string]any); ok && block["type"] == "tool_use" {
			keep = slotBlock[at]
		}
	}
	body["content"] = blocks[:keep]
	body["stop_reason"] = "max_tokens"
	body["stop_sequence"] = nil
	return true
}

func (o *OutputCap) cutResponsesBody(body map[string]any) bool {
	if body["object"] != "response" {
		return false
	}
	items, _ := body["output"].([]any)
	slots := []textSlot{}
	slotItem := []int{}
	for i, item := range items {
		itemMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		switch itemMap["type"] {
		case "message":
			content, _ := itemMap["content"].([]any)
			for _, part := range content {
				if partMap, ok := part.(map[string]any); ok {
					key := "text"
					if partMap["type"] == "refusal" {
						key = "refusal"
					}
					slots = append(slots, textSlot{partMap, key})
					slotItem = append(slotItem, i)
				}
			}
		case "reasoning":
			summary, _ := itemMap["summary"].([]any)
			for _, part := range summary {
				if partMap, ok := part.(map[string]any); ok {
					slots = append(slots, textSlot{partMap, "text"})
					slotItem = append(slotItem, i)
				}
			}
		case "function_call":
			slots = append(slots, textSlot{itemMap, "arguments"})
			slotItem = append(slotItem, i)
		}
	}
	cut, at := o.cutSlots(slots)
	if !cut {
		return false
	}
	if at >= 0 {
		items = items[:slotItem[at]+1]
		if item, ok := items[slotItem[at]].(map[string]any); ok && item["type"] != "reasoning" {
			item["status"] = "incomplete"
		}
		body["output"] = items
	}
	body["status"] = "incomplete"
	body["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
	return true
}
