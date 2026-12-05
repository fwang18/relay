package common

import (
	"bytes"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Some upstreams put their own price of a request into usage (buyer_cost_micro,
// cost), and the gateway's internal billing_usage carries a copy of the
// upstream usage. Neither may reach the customer: it would show the site's
// purchase cost. They are removed from every body and stream event written to
// the client; billing reads the parsed usage before writing, and logs keep
// their own fields.
var (
	upstreamCostUsagePaths = []string{"usage", "response.usage", "message.usage", "usageMetadata", "usage_metadata"}
	upstreamCostKeys       = []string{"cost", "buyer_cost_micro", "cost_details", "billing_usage", "is_byok"}
	upstreamCostMarkers    = [][]byte{[]byte(`"cost`), []byte(`"buyer_cost`), []byte(`"billing_usage"`), []byte(`"is_byok"`)}
)

// StripUpstreamCost removes upstream price fields from the usage objects of a
// JSON body or stream event. Other content, invalid JSON and bodies without
// those fields come back unchanged.
func StripUpstreamCost(data []byte) []byte {
	marked := false
	for _, marker := range upstreamCostMarkers {
		if bytes.Contains(data, marker) {
			marked = true
			break
		}
	}
	if !marked || !gjson.ValidBytes(data) {
		return data
	}
	out := data
	for _, base := range upstreamCostUsagePaths {
		usage := gjson.GetBytes(out, base)
		if !usage.IsObject() {
			continue
		}
		for _, key := range upstreamCostKeys {
			if !usage.Get(key).Exists() {
				continue
			}
			if stripped, err := sjson.DeleteBytes(out, base+"."+key); err == nil {
				out = stripped
			}
		}
	}
	return out
}

// StripUpstreamCostString is StripUpstreamCost for a stream event string; an
// event without the markers is returned without copying.
func StripUpstreamCostString(data string) string {
	if !strings.Contains(data, `"cost`) && !strings.Contains(data, `"buyer_cost`) &&
		!strings.Contains(data, `"billing_usage"`) && !strings.Contains(data, `"is_byok"`) {
		return data
	}
	return string(StripUpstreamCost([]byte(data)))
}
