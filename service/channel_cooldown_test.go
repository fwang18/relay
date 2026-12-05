package service

import (
	"errors"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChannelCooldownSkipsUnreachableChannelUntilAllCool(t *testing.T) {
	t.Setenv("RELAY_CHANNEL_COOLDOWN_FAILURES", "3")
	t.Cleanup(func() {
		channelCooldowns.Lock()
		channelCooldowns.byChannel = map[int]*channelCooldownState{}
		channelCooldowns.Unlock()
	})
	db := setupChannelSelectAutoGroupsTest(t)
	createChannelSelectAutoGroupsChannel(t, db, 7201, "default", "cool-model")
	createChannelSelectAutoGroupsChannel(t, db, 7202, "default", "cool-model")
	model.InitChannelCache()
	now := time.Now()

	NoteChannelOutcome(7201, true, now)
	NoteChannelOutcome(7201, true, now)
	NoteChannelOutcome(7201, false, now)
	NoteChannelOutcome(7201, true, now)
	assert.False(t, isChannelCoolingDown(7201, now), "an answer resets the count")
	NoteChannelOutcome(7201, true, now)
	NoteChannelOutcome(7201, true, now)
	require.True(t, isChannelCoolingDown(7201, now))
	assert.False(t, isChannelCoolingDown(7201, now.Add(channelCooldownDuration+time.Second)))

	for range 20 {
		channel, err := satisfiedChannelOutsideCooldown("default", "cool-model", 0, nil)
		require.NoError(t, err)
		assert.Equal(t, 7202, channel.Id)
	}
	for range 3 {
		NoteChannelOutcome(7202, true, now)
	}
	channel, err := satisfiedChannelOutsideCooldown("default", "cool-model", 0, nil)
	require.NoError(t, err)
	assert.NotNil(t, channel, "all cooling: cooldown is ignored")

	t.Setenv("RELAY_CHANNEL_COOLDOWN_FAILURES", "0")
	NoteChannelOutcome(7203, true, now)
	NoteChannelOutcome(7203, true, now)
	NoteChannelOutcome(7203, true, now)
	assert.False(t, isChannelCoolingDown(7203, now), "switched off")
}

func TestChannelAvoidedForModelAfterUpstreamOverload(t *testing.T) {
	t.Cleanup(func() {
		channelAvoids.Lock()
		channelAvoids.byChannelModel = map[channelModelKey]time.Time{}
		channelAvoids.Unlock()
	})
	db := setupChannelSelectAutoGroupsTest(t)
	createChannelSelectAutoGroupsChannel(t, db, 7211, "default", "avoid-model")
	createChannelSelectAutoGroupsChannel(t, db, 7212, "default", "avoid-model")
	model.InitChannelCache()
	now := time.Now()
	overloaded := types.WithOpenAIError(types.OpenAIError{Message: "Our servers are currently overloaded.", Code: "server_error"}, 502)
	local := types.NewErrorWithStatusCode(errors.New("first response timeout"), types.ErrorCode("first_response_timeout"), 504)

	NoteChannelModelOutcome(7211, "avoid-model", local, now)
	assert.False(t, isChannelAvoided(7211, "avoid-model", now), "a local failure is not an upstream overload")
	NoteChannelModelOutcome(7211, "avoid-model", types.WithOpenAIError(types.OpenAIError{Message: "bad request"}, 400), now)
	assert.False(t, isChannelAvoided(7211, "avoid-model", now), "a 400 is not an overload")
	NoteChannelModelOutcome(7213, "avoid-model", types.NewErrorWithStatusCode(errors.New("Service Unavailable"), types.ErrorCodeBadResponseStatusCode, 503), now)
	assert.True(t, isChannelAvoided(7213, "avoid-model", now), "an unparsed upstream 503 counts")

	NoteChannelModelOutcome(7211, "avoid-model", overloaded, now)
	require.True(t, isChannelAvoided(7211, "avoid-model", now))
	assert.False(t, isChannelAvoided(7211, "other-model", now), "only the failing model is avoided")
	assert.False(t, isChannelAvoided(7211, "avoid-model", now.Add(181*time.Second)))
	for range 20 {
		channel, err := satisfiedChannelOutsideCooldown("default", "avoid-model", 0, nil)
		require.NoError(t, err)
		assert.Equal(t, 7212, channel.Id)
	}

	NoteChannelModelOutcome(7212, "avoid-model", types.WithOpenAIError(types.OpenAIError{Message: "rate limited"}, 429), now)
	channel, err := satisfiedChannelOutsideCooldown("default", "avoid-model", 0, nil)
	require.NoError(t, err)
	assert.NotNil(t, channel, "all avoided: the mark is ignored")

	NoteChannelModelOutcome(7211, "avoid-model", nil, now)
	assert.False(t, isChannelAvoided(7211, "avoid-model", now), "a success clears the mark")

	t.Setenv("RELAY_CHANNEL_AVOID_SECONDS", "0")
	NoteChannelModelOutcome(7214, "avoid-model", overloaded, now)
	assert.False(t, isChannelAvoided(7214, "avoid-model", now), "switched off")
}

func TestStreamOverloadErrorFrames(t *testing.T) {
	cases := []struct {
		fields common.UpstreamErrorFields
		want   bool
	}{
		{common.UpstreamErrorFields{Code: "server_error", Message: "Our servers are currently overloaded. Please try again later."}, true},
		{common.UpstreamErrorFields{Type: "overloaded_error", Message: "Overloaded"}, true},
		{common.UpstreamErrorFields{Type: "api_error", Message: "Internal server error"}, true},
		{common.UpstreamErrorFields{Code: "rate_limit_exceeded", Message: "slow down"}, true},
		{common.UpstreamErrorFields{Status: 503, Message: "busy"}, true},
		{common.UpstreamErrorFields{Code: "context_length_exceeded", Message: "Your input exceeds the context window"}, false},
		{common.UpstreamErrorFields{Type: "invalid_request_error", Message: "messages: text content blocks must be non-empty"}, false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, IsStreamOverloadError(tc.fields), tc.fields)
	}
}
