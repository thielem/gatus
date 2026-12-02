package watchdog

import (
	"sync"
	"time"

	"github.com/TwiN/gatus/v5/config"
)

// mutedEndpoints maps the key of each muted endpoint to the time at which it was muted.
//
// Mute states are only kept in memory: they are lost when Gatus restarts, and are expected to be re-asserted by
// whoever muted the endpoints.
var mutedEndpoints sync.Map

// MuteEndpoint mutes the alerts of the endpoint with the given key and returns the time at which it was muted.
//
// While muted, an endpoint keeps being evaluated and its results keep being stored, but no alert is triggered,
// resolved or re-sent as a reminder. Muting an endpoint that is already muted keeps its original mute time.
func MuteEndpoint(key string, mutedAt time.Time) time.Time {
	actual, _ := mutedEndpoints.LoadOrStore(key, mutedAt)
	return actual.(time.Time)
}

// UnmuteEndpoint unmutes the alerts of the endpoint with the given key and returns whether the endpoint was muted
func UnmuteEndpoint(key string) bool {
	_, wasMuted := mutedEndpoints.LoadAndDelete(key)
	return wasMuted
}

// IsEndpointMuted returns whether the alerts of the endpoint with the given key are muted
func IsEndpointMuted(key string) bool {
	_, muted := mutedEndpoints.Load(key)
	return muted
}

// GetMutedEndpointMuteTime returns the time at which the endpoint with the given key was muted, if it is muted
func GetMutedEndpointMuteTime(key string) (time.Time, bool) {
	if mutedAt, muted := mutedEndpoints.Load(key); muted {
		return mutedAt.(time.Time), true
	}
	return time.Time{}, false
}

// GetMutedEndpoints returns the key of every muted endpoint mapped to the time at which it was muted
func GetMutedEndpoints() map[string]time.Time {
	muted := make(map[string]time.Time)
	mutedEndpoints.Range(func(key, mutedAt any) bool {
		muted[key.(string)] = mutedAt.(time.Time)
		return true
	})
	return muted
}

// pruneMutedEndpoints removes the mute state of every endpoint that no longer exists in the configuration.
// If the control API is not configured, every mute state is removed, so that removing the control API configuration
// cannot leave endpoints muted with no way of unmuting them.
func pruneMutedEndpoints(cfg *config.Config) {
	mutedEndpoints.Range(func(key, _ any) bool {
		if cfg == nil || cfg.ControlAPI == nil || (cfg.GetEndpointByKey(key.(string)) == nil && cfg.GetExternalEndpointByKey(key.(string)) == nil) {
			mutedEndpoints.Delete(key)
		}
		return true
	})
}
