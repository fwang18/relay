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

func coolingChannelFilters(modelName string, now time.Time) []dto.ChannelFilter {
	var filters []dto.ChannelFilter
	channelCooldowns.Lock()
	for id, state := range channelCooldowns.byChannel {
		if now.Before(state.until) {
			filters = append(filters, dto.ChannelFilter{Kind: dto.FilterFailedResponseChannel, ExcludedChannelID: id})
		}
	}
	channelCooldowns.Unlock()
	channelAvoids.Lock()
	for key, until := range channelAvoids.byChannelModel {
		if key.model == modelName && now.Before(until) {
			filters = append(filters, dto.ChannelFilter{Kind: dto.FilterFailedResponseChannel, ExcludedChannelID: key.channelID})
		}
	}
	channelAvoids.Unlock()
	return filters
}

// A channel whose upstream just answered a model with an overload, a rate
// limit or a server error (before or after output started) is avoided for that
// model for a few minutes, so the next request of a session bound to it moves
// to another channel. When every candidate is avoided the mark is ignored.
// RELAY_CHANNEL_AVOID_SECONDS=0 turns it off.
type channelModelKey struct {
	channelID int
	model     string
}

var channelAvoids = struct {
	sync.Mutex
	byChannelModel map[channelModelKey]time.Time
}{byChannelModel: map[channelModelKey]time.Time{}}

// IsUpstreamOverloadError reports an upstream answer that says the channel
// cannot serve right now: HTTP 429 or any 5xx returned by the upstream.
func IsUpstreamOverloadError(err *types.NewAPIError) bool {
	if err == nil {
		return false
	}
	fromUpstream := err.GetErrorType() != types.ErrorTypeNewAPIError || err.GetErrorCode() == types.ErrorCodeBadResponseStatusCode
	return fromUpstream && (err.StatusCode == 429 || err.StatusCode >= 500)
}

// NoteChannelModelOutcome marks a channel as avoided for a model after an
// upstream overload; a successful answer clears the mark.
func NoteChannelModelOutcome(channelID int, modelName string, err *types.NewAPIError, now time.Time) {
	seconds := common.GetEnvOrDefault("RELAY_CHANNEL_AVOID_SECONDS", 180)
	if channelID <= 0 || seconds <= 0 {
		return
	}
	key := channelModelKey{channelID: channelID, model: modelName}
	channelAvoids.Lock()
	defer channelAvoids.Unlock()
	if err == nil {
		delete(channelAvoids.byChannelModel, key)
		return
	}
	if !IsUpstreamOverloadError(err) {
		return
	}
	channelAvoids.byChannelModel[key] = now.Add(time.Duration(seconds) * time.Second)
	common.SysLog(common.LogText("channel #%d avoided for model %s for %ds after upstream status %d", channelID, modelName, seconds, err.StatusCode))
}

func isChannelAvoided(channelID int, modelName string, now time.Time) bool {
	channelAvoids.Lock()
	defer channelAvoids.Unlock()
	until, ok := channelAvoids.byChannelModel[channelModelKey{channelID: channelID, model: modelName}]
	return ok && now.Before(until)
}

// satisfiedChannelOutsideCooldown picks a channel as model.GetRandomSatisfiedChannel
// does, preferring channels that are neither cooling down nor avoided for the model.
func satisfiedChannelOutsideCooldown(group, modelName string, retry int, filters []dto.ChannelFilter) (*model.Channel, error) {
	if cooling := coolingChannelFilters(modelName, time.Now()); len(cooling) > 0 {
		withCooldown := append(append([]dto.ChannelFilter{}, filters...), cooling...)
		if channel, err := model.GetRandomSatisfiedChannel(group, modelName, retry, withCooldown); err == nil && channel != nil {
			return channel, nil
		}
	}
	return model.GetRandomSatisfiedChannel(group, modelName, retry, filters)
}
