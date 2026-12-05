package service

import (
	"math"
	"slices"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
)

// Speed routing keeps the last answers of every channel × model in memory:
// the time to the first output and the output tokens per second. Channel
// selection lowers the weight of a slow channel (never below a fifth, never
// excluded), and the first-response deadline of a model follows its own
// recent first-output times instead of one global number.
// RELAY_SPEED_ROUTING=0 turns both off.
const (
	speedWindowSize   = 50
	speedWindowAge    = 30 * time.Minute
	speedMinSamples   = 5
	speedTypicalOut   = 400 // output tokens of a typical answer, to weigh output speed against first-output time
	speedMinFactor    = 0.2
	speedTimeoutMin   = 30 * time.Second
	speedTimeoutExtra = 10 * time.Second
	speedTimeoutSamps = 20
	attemptStartKey   = "relay:attempt-start"
)

type speedSample struct {
	firstMs float64
	tps     float64 // 0 when the answer was too short to measure
	at      time.Time
}

var channelSpeeds = struct {
	sync.Mutex
	byChannelModel map[channelModelKey][]speedSample
}{byChannelModel: map[channelModelKey][]speedSample{}}

func init() {
	model.ChannelSpeedFactors = ChannelSpeedFactors
}

func speedRoutingEnabled() bool {
	return common.GetEnvOrDefault("RELAY_SPEED_ROUTING", 1) > 0
}

// MarkRelayAttemptStart records when the current channel attempt began, so the
// first-output time of a retried request is measured from its own attempt.
func MarkRelayAttemptStart(c *gin.Context) {
	c.Set(attemptStartKey, time.Now())
}

// ObserveChannelSpeed records the first-output time and output speed of a
// streamed answer for the channel that produced it.
func ObserveChannelSpeed(c *gin.Context, info *relaycommon.RelayInfo, completionTokens int) {
	if c == nil || info == nil || !info.IsStream || !info.HasSendResponse() {
		return
	}
	start := info.StartTime
	if value, ok := c.Get(attemptStartKey); ok {
		if t, ok := value.(time.Time); ok {
			start = t
		}
	}
	if !info.FirstResponseTime.After(start) {
		return
	}
	now := time.Now()
	sample := speedSample{firstMs: float64(info.FirstResponseTime.Sub(start).Milliseconds()), at: now}
	if generating := now.Sub(info.FirstResponseTime).Seconds(); completionTokens >= 20 && generating >= 0.5 {
		sample.tps = float64(completionTokens) / generating
	}
	noteSpeedSample(common.GetContextKeyInt(c, constant.ContextKeyChannelId), info.OriginModelName, sample)
}

func noteSpeedSample(channelID int, modelName string, sample speedSample) {
	if channelID <= 0 || modelName == "" {
		return
	}
	key := channelModelKey{channelID: channelID, model: modelName}
	channelSpeeds.Lock()
	defer channelSpeeds.Unlock()
	samples := append(channelSpeeds.byChannelModel[key], sample)
	if len(samples) > speedWindowSize {
		samples = samples[len(samples)-speedWindowSize:]
	}
	channelSpeeds.byChannelModel[key] = samples
}

// freshSpeedSamples returns copies of the samples younger than the window age.
func freshSpeedSamples(channelID int, modelName string, now time.Time) []speedSample {
	channelSpeeds.Lock()
	defer channelSpeeds.Unlock()
	var fresh []speedSample
	for _, s := range channelSpeeds.byChannelModel[channelModelKey{channelID: channelID, model: modelName}] {
		if now.Sub(s.at) <= speedWindowAge {
			fresh = append(fresh, s)
		}
	}
	return fresh
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	return sorted[min(max(idx, 0), len(sorted)-1)]
}

// expectedAnswerMs estimates how long a typical answer takes on a channel:
// median first-output time plus a typical answer at the median output speed.
func expectedAnswerMs(samples []speedSample) (float64, bool) {
	if len(samples) < speedMinSamples {
		return 0, false
	}
	var firsts, speeds []float64
	for _, s := range samples {
		firsts = append(firsts, s.firstMs)
		if s.tps > 0 {
			speeds = append(speeds, s.tps)
		}
	}
	expected := percentile(firsts, 0.5)
	if len(speeds) >= speedMinSamples {
		expected += speedTypicalOut / percentile(speeds, 0.5) * 1000
	}
	return expected, true
}

// ChannelSpeedFactors returns a weight multiplier per candidate channel: 1 for
// the fastest measured channel and for channels without enough samples, down to
// speedMinFactor for the slow ones.
func ChannelSpeedFactors(modelName string, channelIDs []int) []float64 {
	if !speedRoutingEnabled() || len(channelIDs) < 2 {
		return nil
	}
	now := time.Now()
	expected := make([]float64, len(channelIDs))
	best := math.Inf(1)
	for i, id := range channelIDs {
		if ms, ok := expectedAnswerMs(freshSpeedSamples(id, modelName, now)); ok && ms > 0 {
			expected[i] = ms
			best = min(best, ms)
		}
	}
	if math.IsInf(best, 1) {
		return nil
	}
	factors := make([]float64, len(channelIDs))
	for i := range channelIDs {
		factors[i] = 1
		if expected[i] > 0 {
			factors[i] = max(best/expected[i], speedMinFactor)
		}
	}
	return factors
}

// learnedFirstResponseTimeout is p99 of the model's recent first-output times
// on all channels × 1.5 plus 10 s, at least 30 s and never above the global
// deadline.
func learnedFirstResponseTimeout(modelName string, global time.Duration) (time.Duration, bool) {
	now := time.Now()
	var firsts []float64
	channelSpeeds.Lock()
	for key, samples := range channelSpeeds.byChannelModel {
		if key.model != modelName {
			continue
		}
		for _, s := range samples {
			if now.Sub(s.at) <= speedWindowAge {
				firsts = append(firsts, s.firstMs)
			}
		}
	}
	channelSpeeds.Unlock()
	if len(firsts) < speedTimeoutSamps {
		return 0, false
	}
	learned := time.Duration(percentile(firsts, 0.99)*1.5)*time.Millisecond + speedTimeoutExtra
	return min(max(learned, speedTimeoutMin), global), true
}

// AttemptFirstResponseTimeout is the first-output deadline of this attempt. It
// is the model's learned deadline only while a timeout can still move the
// request to another channel; otherwise the global one.
func AttemptFirstResponseTimeout(c *gin.Context, info *relaycommon.RelayInfo) time.Duration {
	policy := firstResponse(c)
	if policy == nil {
		return 0
	}
	if info == nil || !speedRoutingEnabled() || !policy.replay || policy.attempts >= policy.budget ||
		GetChannelConstraints(c).SuppressesRetry() || (ShouldSkipRetryAfterChannelAffinityFailure(c) && !policy.stateless) {
		return policy.timeout
	}
	learned, ok := learnedFirstResponseTimeout(info.OriginModelName, policy.timeout)
	if !ok || learned >= policy.timeout {
		return policy.timeout
	}
	group := common.GetContextKeyString(c, constant.ContextKeyAutoGroup)
	if group == "" {
		group = info.UsingGroup
	}
	current := common.GetContextKeyInt(c, constant.ContextKeyChannelId)
	filters := append(slices.Clone(GetChannelConstraints(c).Filters), dto.ChannelFilter{Kind: dto.FilterFailedResponseChannel, ExcludedChannelID: current})
	if other, err := model.GetRandomSatisfiedChannel(group, info.OriginModelName, 0, filters); err != nil || other == nil {
		return policy.timeout
	}
	return learned
}
