package service

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	hosttypes "github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func useNoUsageFreeChannels(t *testing.T, ids ...int) {
	t.Helper()
	noUsageFreeOnce.Do(func() {})
	previous := noUsageFreeChannels
	set := map[int]bool{}
	for _, id := range ids {
		set[id] = true
	}
	noUsageFreeChannels = set
	t.Cleanup(func() { noUsageFreeChannels = previous })
}

func TestParseChannelIDList(t *testing.T) {
	assert.Equal(t, map[int]bool{17: true, 19: true, 35: true}, parseChannelIDList(" 17,19 , 35,x,,-2,0"))
	assert.Empty(t, parseChannelIDList(""))
}

func TestResponsesAccumulatorMarksMissingUpstreamUsage(t *testing.T) {
	info := &relaycommon.RelayInfo{OriginModelName: "gpt-5.1", StreamStatus: relaycommon.NewStreamStatus()}
	accumulator := NewResponsesUsageAccumulator(info)
	accumulator.Observe(&dto.ResponsesStreamResponse{Type: "response.output_text.delta", Delta: "hello there"}, nil)
	usage := accumulator.Finish()
	assert.True(t, info.UpstreamUsageMissing)
	assert.Positive(t, usage.CompletionTokens, "the estimate still exists for channels that do charge")

	info = &relaycommon.RelayInfo{OriginModelName: "gpt-5.1", StreamStatus: relaycommon.NewStreamStatus()}
	accumulator = NewResponsesUsageAccumulator(info)
	accumulator.Observe(&dto.ResponsesStreamResponse{Type: "response.output_text.delta", Delta: "hello"}, nil)
	accumulator.Observe(&dto.ResponsesStreamResponse{Type: "response.completed", Response: &dto.OpenAIResponsesResponse{
		Usage: &dto.Usage{InputTokens: 20, OutputTokens: 5, TotalTokens: 25},
	}}, nil)
	accumulator.Finish()
	assert.False(t, info.UpstreamUsageMissing)
}

// On a channel whose upstream does not charge requests that end without
// usage, the relay charges nothing either; elsewhere the estimate is billed.
func TestPostTextConsumeQuotaWaivesMissingUsageOnListedChannels(t *testing.T) {
	const listed, unlisted = 63, 64
	useNoUsageFreeChannels(t, listed)
	gin.SetMode(gin.TestMode)

	run := func(t *testing.T, userID, channelID int, setup func(*gin.Context, *relaycommon.RelayInfo)) int {
		t.Helper()
		truncate(t)
		seedUser(t, userID, 1_000_000)
		seedChannel(t, channelID)
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest("POST", "/v1/responses", nil)
		info := &relaycommon.RelayInfo{
			UserId:          userID,
			OriginModelName: "no-usage-free-model",
			UsingGroup:      "default",
			IsStream:        true,
			StartTime:       time.Now(),
			ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: channelID},
			PriceData:       hosttypes.PriceData{ModelRatio: 1, CompletionRatio: 1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
		}
		setup(ctx, info)
		PostTextConsumeQuota(ctx, info, &dto.Usage{PromptTokens: 1000, CompletionTokens: 200, TotalTokens: 1200}, nil)
		log := getLastLog(t)
		require.NotNil(t, log)
		if log.Quota == 0 {
			assert.Equal(t, "Upstream returned no usage and this line does not charge for that, so nothing was charged", log.Content)
			assert.Zero(t, log.PromptTokens)
			assert.Zero(t, log.CompletionTokens)
		}
		return log.Quota
	}
	estimatedByResponses := func(_ *gin.Context, info *relaycommon.RelayInfo) { info.UpstreamUsageMissing = true }
	estimatedFromText := func(ctx *gin.Context, _ *relaycommon.RelayInfo) {
		common.SetContextKey(ctx, constant.ContextKeyLocalCountTokens, true)
	}
	reported := func(*gin.Context, *relaycommon.RelayInfo) {}

	cases := []struct {
		name      string
		userID    int
		channelID int
		setup     func(*gin.Context, *relaycommon.RelayInfo)
		free      bool
	}{
		{"responses stream without upstream usage", 71, listed, estimatedByResponses, true},
		{"chat or claude stream without upstream usage", 72, listed, estimatedFromText, true},
		{"upstream usage is billed as usual", 73, listed, reported, false},
		{"other channels bill the estimate", 74, unlisted, estimatedByResponses, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			quota := run(t, tc.userID, tc.channelID, tc.setup)
			if tc.free {
				assert.Zero(t, quota)
			} else {
				assert.Positive(t, quota)
			}
		})
	}
}

func TestResetAttemptUsageFactsClearsEarlierAttempt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	info := &relaycommon.RelayInfo{UpstreamUsageMissing: true, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 63}}
	common.SetContextKey(ctx, constant.ContextKeyLocalCountTokens, true)
	ResetAttemptUsageFacts(ctx, info)
	assert.False(t, info.UpstreamUsageMissing)
	assert.False(t, upstreamUsageMissing(ctx, info, &dto.Usage{PromptTokens: 1}))
}
