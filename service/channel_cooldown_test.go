package service

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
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
