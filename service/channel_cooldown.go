package service

import (
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
)

// A channel whose upstream does not answer (no first frame in time, the
// connection fails or drops before output) several times in a row within a
// minute is skipped for two minutes. When every candidate is cooling down the
// cooldown is ignored. RELAY_CHANNEL_COOLDOWN_FAILURES=0 turns it off.
const (
	channelCooldownWindow   = time.Minute
	channelCooldownDuration = 2 * time.Minute
)

type channelCooldownState struct {
	failures int
	first    time.Time
	until    time.Time
}

var channelCooldowns = struct {
	sync.Mutex
	byChannel map[int]*channelCooldownState
}{byChannel: map[int]*channelCooldownState{}}

func channelCooldownThreshold() int {
	return common.GetEnvOrDefault("RELAY_CHANNEL_COOLDOWN_FAILURES", 3)
}

// IsChannelUnreachableError reports a failure that says the upstream did not
// answer at all, as opposed to answering with an error.
func IsChannelUnreachableError(err *types.NewAPIError) bool {
	if err == nil {
		return false
	}
	switch err.GetErrorCode() {
	case FirstResponseTimeoutCode, FirstResponseDisconnectCode, types.ErrorCodeDoRequestFailed:
		return true
	}
	return false
}

// NoteChannelOutcome counts consecutive unreachable failures of a channel; any
// answer from the upstream resets the count.
func NoteChannelOutcome(channelID int, unreachable bool, now time.Time) {
	threshold := channelCooldownThreshold()
	if channelID <= 0 || threshold <= 0 {
		return
	}
	channelCooldowns.Lock()
	defer channelCooldowns.Unlock()
	if !unreachable {
		delete(channelCooldowns.byChannel, channelID)
		return
	}
	state := channelCooldowns.byChannel[channelID]
	if state == nil || now.Sub(state.first) > channelCooldownWindow {
		state = &channelCooldownState{first: now}
		channelCooldowns.byChannel[channelID] = state
	}
	state.failures++
	if state.failures >= threshold {
		state.until = now.Add(channelCooldownDuration)
		state.failures, state.first = 0, now
		common.SysLog(common.LogText("channel #%d cooling down until %s after repeated unreachable upstream", channelID, state.until.Format(time.RFC3339)))
	}
}

func isChannelCoolingDown(channelID int, now time.Time) bool {
	channelCooldowns.Lock()
	defer channelCooldowns.Unlock()
	state := channelCooldowns.byChannel[channelID]
	return state != nil && now.Before(state.until)
}

func coolingChannelFilters(now time.Time) []dto.ChannelFilter {
	channelCooldowns.Lock()
	defer channelCooldowns.Unlock()
	var filters []dto.ChannelFilter
	for id, state := range channelCooldowns.byChannel {
		if now.Before(state.until) {
			filters = append(filters, dto.ChannelFilter{Kind: dto.FilterFailedResponseChannel, ExcludedChannelID: id})
		}
	}
	return filters
}

// satisfiedChannelOutsideCooldown picks a channel as model.GetRandomSatisfiedChannel
// does, preferring channels that are not cooling down.
func satisfiedChannelOutsideCooldown(group, modelName string, retry int, filters []dto.ChannelFilter) (*model.Channel, error) {
	if cooling := coolingChannelFilters(time.Now()); len(cooling) > 0 {
		withCooldown := append(append([]dto.ChannelFilter{}, filters...), cooling...)
		if channel, err := model.GetRandomSatisfiedChannel(group, modelName, retry, withCooldown); err == nil && channel != nil {
			return channel, nil
		}
	}
	return model.GetRandomSatisfiedChannel(group, modelName, retry, filters)
}
