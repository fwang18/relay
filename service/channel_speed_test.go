package service

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func resetChannelSpeeds(t *testing.T) {
	t.Helper()
	channelSpeeds.Lock()
	channelSpeeds.byChannelModel = map[channelModelKey][]speedSample{}
	channelSpeeds.Unlock()
}

func TestSpeedRoutingLowersSlowChannelWeight(t *testing.T) {
	resetChannelSpeeds(t)
	t.Cleanup(func() { resetChannelSpeeds(t) })
	db := setupChannelSelectAutoGroupsTest(t)
	createChannelSelectAutoGroupsChannel(t, db, 7301, "default", "speed-model")
	createChannelSelectAutoGroupsChannel(t, db, 7302, "default", "speed-model")
	model.InitChannelCache()
	now := time.Now()

	assert.Nil(t, ChannelSpeedFactors("speed-model", []int{7301, 7302}), "no samples: configured weights")
	for range 10 {
		noteSpeedSample(7301, "speed-model", speedSample{firstMs: 1000, tps: 100, at: now}) // 1 s + 4 s
		noteSpeedSample(7302, "speed-model", speedSample{firstMs: 5000, tps: 25, at: now})  // 5 s + 16 s
	}
	factors := ChannelSpeedFactors("speed-model", []int{7301, 7302, 7303})
	require.Len(t, factors, 3)
	assert.Equal(t, 1.0, factors[0])
	assert.InDelta(t, 5.0/21.0, factors[1], 0.001)
	assert.Equal(t, 1.0, factors[2], "a channel without samples keeps its weight")

	picks := map[int]int{}
	for range 2000 {
		channel, err := model.GetRandomSatisfiedChannel("default", "speed-model", 0, nil)
		require.NoError(t, err)
		picks[channel.Id]++
	}
	assert.Greater(t, picks[7302], 0, "a slow channel is weighted down, not excluded")
	assert.Greater(t, picks[7301], picks[7302]*2)

	for range 10 {
		noteSpeedSample(7302, "speed-model", speedSample{firstMs: 60000, tps: 1, at: now})
	}
	assert.Equal(t, speedMinFactor, ChannelSpeedFactors("speed-model", []int{7301, 7302})[1], "never below the floor")

	t.Setenv("RELAY_SPEED_ROUTING", "0")
	assert.Nil(t, ChannelSpeedFactors("speed-model", []int{7301, 7302}))
}

func TestLearnedFirstResponseTimeoutFollowsModelP99(t *testing.T) {
	resetChannelSpeeds(t)
	t.Cleanup(func() { resetChannelSpeeds(t) })
	now := time.Now()
	global := 60 * time.Second

	for i := range 19 {
		noteSpeedSample(7311, "fast-model", speedSample{firstMs: float64(1000 + i*100), at: now})
	}
	_, ok := learnedFirstResponseTimeout("fast-model", global)
	assert.False(t, ok, "too few samples")
	noteSpeedSample(7312, "fast-model", speedSample{firstMs: 20000, at: now})
	timeout, ok := learnedFirstResponseTimeout("fast-model", global)
	require.True(t, ok)
	assert.Equal(t, 40*time.Second, timeout, "p99 20 s x 1.5 + 10 s")

	for range 20 {
		noteSpeedSample(7313, "quick-model", speedSample{firstMs: 2000, at: now})
		noteSpeedSample(7314, "slow-model", speedSample{firstMs: 90000, at: now})
		noteSpeedSample(7315, "stale-model", speedSample{firstMs: 2000, at: now.Add(-speedWindowAge - time.Minute)})
	}
	timeout, _ = learnedFirstResponseTimeout("quick-model", global)
	assert.Equal(t, speedTimeoutMin, timeout, "floor")
	timeout, _ = learnedFirstResponseTimeout("slow-model", global)
	assert.Equal(t, global, timeout, "never above the global deadline")
	_, ok = learnedFirstResponseTimeout("stale-model", global)
	assert.False(t, ok, "old samples expire")
}
