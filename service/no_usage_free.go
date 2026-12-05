package service

import (
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/gin-gonic/gin"
)

// Some upstream sites charge nothing for a request whose own upstream
// returned no usage (a stream the client left, or one cut mid-way). The relay
// bills what its upstream bills, so on the channels listed in
// RELAY_NO_USAGE_FREE_CHANNELS (comma-separated channel ids) a request that
// ended without upstream usage is not charged either.
var (
	noUsageFreeOnce     sync.Once
	noUsageFreeChannels map[int]bool
)

func noUsageFreeChannelSet() map[int]bool {
	noUsageFreeOnce.Do(func() {
		noUsageFreeChannels = parseChannelIDList(common.GetEnvOrDefaultString("RELAY_NO_USAGE_FREE_CHANNELS", ""))
	})
	return noUsageFreeChannels
}

func parseChannelIDList(raw string) map[int]bool {
	set := map[int]bool{}
	for _, part := range strings.Split(raw, ",") {
		if id, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && id > 0 {
			set[id] = true
		}
	}
	return set
}

// upstreamUsageMissing reports whether upstream gave no usage for this
// attempt, so the usage about to be billed is the relay's own estimate.
func upstreamUsageMissing(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, usage *dto.Usage) bool {
	if usage == nil || relayInfo.UpstreamUsageMissing {
		return true
	}
	return common.GetContextKeyBool(ctx, constant.ContextKeyLocalCountTokens)
}

// waiveUnbilledUpstreamUsage reports whether this request is free because its
// channel's upstream does not charge requests that end without usage.
func waiveUnbilledUpstreamUsage(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, usage *dto.Usage) bool {
	if relayInfo == nil || !noUsageFreeChannelSet()[relayInfo.ChannelId] {
		return false
	}
	return upstreamUsageMissing(ctx, relayInfo, usage)
}

// ResetAttemptUsageFacts clears the "usage was estimated" marks a previous
// attempt left, so a retry is billed by its own upstream's usage.
func ResetAttemptUsageFacts(c *gin.Context, relayInfo *relaycommon.RelayInfo) {
	if relayInfo != nil {
		relayInfo.UpstreamUsageMissing = false
	}
	if c != nil {
		common.SetContextKey(c, constant.ContextKeyLocalCountTokens, false)
	}
}
