package common

import (
	_ "embed"
	"regexp"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
)

//go:embed upstream_error_rules.json
var upstreamErrorRulesJSON []byte

// UpstreamErrorRule recognizes one official vendor sentence. Protocol is
// "claude" or "openai"; Status, Type and Code must match the upstream error
// when set; Message is a whole-sentence pattern with {N}-style placeholders.
type UpstreamErrorRule struct {
	ID          string `json:"id"`
	Protocol    string `json:"protocol"`
	Status      []int  `json:"status"`
	Type        string `json:"type"`
	Code        string `json:"code"`
	Message     string `json:"message"`
	Class       string `json:"class"`
	Fault       string `json:"fault"`
	Passthrough bool   `json:"passthrough"`
	Source      string `json:"source"`
	pattern     *regexp.Regexp
}

// UpstreamErrorRuleSet is the data file common/upstream_error_rules.json.
// Adding a sentence, deny word or brand is an edit of that file only.
type UpstreamErrorRuleSet struct {
	Placeholders         map[string]string   `json:"placeholders"`
	OfficialDomains      []string            `json:"official_domains"`
	Tails                []string            `json:"tails"`
	DenyWords            []string            `json:"deny_words"`
	Brands               []string            `json:"brands"`
	ClaudeTypes          []string            `json:"claude_types"`
	PassthroughDenyWords []string            `json:"passthrough_deny_words"`
	Rules                []UpstreamErrorRule `json:"rules"`
	tails                []*regexp.Regexp
}

var upstreamErrorRules = mustLoadUpstreamErrorRules(upstreamErrorRulesJSON)

func mustLoadUpstreamErrorRules(data []byte) *UpstreamErrorRuleSet {
	var set UpstreamErrorRuleSet
	if err := Unmarshal(data, &set); err != nil {
		panic("upstream_error_rules.json: " + err.Error())
	}
	for _, tail := range set.Tails {
		set.tails = append(set.tails, regexp.MustCompile(tail))
	}
	for i := range set.Rules {
		pattern := set.Rules[i].Message
		for key, value := range set.Placeholders {
			pattern = strings.ReplaceAll(pattern, key, value)
		}
		set.Rules[i].pattern = regexp.MustCompile(pattern)
	}
	for i, word := range set.DenyWords {
		set.DenyWords[i] = strings.ToLower(word)
	}
	for i, word := range set.Brands {
		set.Brands[i] = strings.ToLower(word)
	}
	return &set
}

// Upstream error origins, as logged in other.admin_info.upstream_origin.
const (
	UpstreamOriginOfficial = "official"
	UpstreamOriginRelay    = "relay"
)

// UpstreamErrorVerdict is the judgment of one upstream error.
type UpstreamErrorVerdict struct {
	Origin       string
	Rule         *UpstreamErrorRule
	Message      string // the message with known tails stripped
	StrippedTail bool
}

// Passthrough reports whether a direct client may see the official sentence
// unchanged.
func (v UpstreamErrorVerdict) Passthrough() bool {
	if v.Origin != UpstreamOriginOfficial || v.Rule == nil || !v.Rule.Passthrough || nonASCII.MatchString(v.Message) {
		return false
	}
	lower := strings.ToLower(v.Message)
	for _, marker := range upstreamErrorRules.PassthroughDenyWords {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	return true
}

var (
	nonASCII          = regexp.MustCompile(`[^\x00-\x7f]`)
	cjkText           = regexp.MustCompile(`[\x{3000}-\x{9fff}\x{ff00}-\x{ffef}]`)
	urlHost           = regexp.MustCompile(`https?://([^/\s)"]+)`)
	emailText         = regexp.MustCompile(`[\w.+-]+@[\w-]+\.[\w.]+`)
	keyText           = regexp.MustCompile(`\b(sk|cr|key)-[A-Za-z0-9]{6,}`)
	officialEnvelopes = map[string][]string{
		"claude":       {"type", "error", "request_id"},
		"claude.error": {"type", "message", "details"},
		"openai":       {"error"},
		"openai.error": {"message", "type", "param", "code"},
		"failed.error": {"code", "message"},
	}
)

// JudgeUpstreamError follows §3.2 of the judgment rules: envelope, deny
// words, known tails, then a whole-sentence official rule. Anything else is
// another gateway's wording. raw.Body is checked when known; status 0 is a
// stream frame and matches the rules' 200.
func JudgeUpstreamError(protocol string, raw UpstreamErrorFields) UpstreamErrorVerdict {
	relay := UpstreamErrorVerdict{Origin: UpstreamOriginRelay, Message: raw.Message}
	kind, code, message := raw.Type, raw.Code, raw.Message
	if raw.Body != "" {
		var ok bool
		kind, code, message, ok = officialEnvelopeFields(protocol, raw.Body)
		if !ok {
			return relay
		}
	}
	if message == "" || upstreamMessageDenied(message) {
		return relay
	}
	stripped := false
	for changed := true; changed; {
		changed = false
		for _, tail := range upstreamErrorRules.tails {
			if next := tail.ReplaceAllString(message, ""); next != message {
				message, stripped, changed = next, true, true
			}
		}
	}
	status := raw.Status
	if status == 0 {
		status = 200
	}
	for i := range upstreamErrorRules.Rules {
		rule := &upstreamErrorRules.Rules[i]
		if rule.Protocol != protocol || !slices.Contains(rule.Status, status) ||
			rule.Type != "" && rule.Type != kind || rule.Code != "" && rule.Code != code {
			continue
		}
		if rule.pattern.MatchString(message) {
			return UpstreamErrorVerdict{Origin: UpstreamOriginOfficial, Rule: rule, Message: message, StrippedTail: stripped}
		}
	}
	relay.StrippedTail = stripped
	return relay
}

// officialEnvelopeFields reads type, code and message from a body that has
// only the vendor's own envelope fields.
func officialEnvelopeFields(protocol, body string) (string, string, string, bool) {
	if strings.HasPrefix(body, "event:") {
		if _, data, found := strings.Cut(body, "data:"); found {
			body = strings.TrimSpace(data)
		}
	}
	if !gjson.Valid(body) {
		return "", "", "", false
	}
	root := gjson.Parse(body)
	onlyKeys := func(value gjson.Result, allowed []string) bool {
		if !value.IsObject() {
			return false
		}
		ok := true
		value.ForEach(func(key, _ gjson.Result) bool {
			ok = slices.Contains(allowed, key.String())
			return ok
		})
		return ok
	}
	errValue := root.Get("error")
	if protocol == "claude" {
		if root.Get("type").String() != "error" || !onlyKeys(root, officialEnvelopes["claude"]) ||
			!onlyKeys(errValue, officialEnvelopes["claude.error"]) ||
			!slices.Contains(upstreamErrorRules.ClaudeTypes, errValue.Get("type").String()) {
			return "", "", "", false
		}
		return errValue.Get("type").String(), "", errValue.Get("message").String(), true
	}
	if root.Get("type").String() == "response.failed" {
		errValue = root.Get("response.error")
		if !onlyKeys(errValue, officialEnvelopes["failed.error"]) {
			return "", "", "", false
		}
		return "", errValue.Get("code").String(), errValue.Get("message").String(), true
	}
	if !onlyKeys(root, officialEnvelopes["openai"]) || !onlyKeys(errValue, officialEnvelopes["openai.error"]) {
		return "", "", "", false
	}
	return errValue.Get("type").String(), errValue.Get("code").String(), errValue.Get("message").String(), true
}

// upstreamMessageDenied reports a trace of another gateway: CJK text, an
// e-mail, a key, a non-official URL, a deny word, a brand or nested JSON.
func upstreamMessageDenied(message string) bool {
	if cjkText.MatchString(message) || emailText.MatchString(message) || keyText.MatchString(message) ||
		strings.Contains(message, `{"`) {
		return true
	}
	for _, match := range urlHost.FindAllStringSubmatch(message, -1) {
		if !slices.Contains(upstreamErrorRules.OfficialDomains, strings.ToLower(match[1])) {
			return true
		}
	}
	lower := strings.ToLower(message)
	for _, words := range [][]string{upstreamErrorRules.DenyWords, upstreamErrorRules.Brands} {
		for _, word := range words {
			if containsWord(lower, word) {
				return true
			}
		}
	}
	return false
}

// containsWord finds word in text with no ASCII letter right before or after.
func containsWord(text, word string) bool {
	isLetter := func(b byte) bool { return b >= 'a' && b <= 'z' }
	for start := 0; ; {
		index := strings.Index(text[start:], word)
		if index < 0 {
			return false
		}
		index += start
		end := index + len(word)
		if (index == 0 || !isLetter(text[index-1])) && (end == len(text) || !isLetter(text[end])) {
			return true
		}
		start = index + 1
	}
}
