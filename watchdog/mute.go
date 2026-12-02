package watchdog

import (
	"sync"
	"time"

	"github.com/TwiN/gatus/v5/config"
	"github.com/TwiN/gatus/v5/config/endpoint"
	"github.com/TwiN/logr"
)

// mutedEndpoints maps the key of each muted endpoint to the time at which it was muted.
//
// Mute states are only kept in memory: they are lost when Gatus restarts, and are expected to be re-asserted by
// whoever muted the endpoints.
var mutedEndpoints sync.Map

// pendingFailureResets holds the key of each endpoint that was unmuted with a request to reset its failure counter.
//
// The reset is applied by HandleAlerting right before the next result of the endpoint is evaluated, i.e. by the same
// goroutine that updates the counters, so that the counters are never modified concurrently and so that, for external
// endpoints, the reset is synced back to the external endpoint along with the counters.
var pendingFailureResets sync.Map

// MuteEndpoint mutes the alerts of the endpoint with the given key and returns the time at which it was muted.
//
// While muted, an endpoint keeps being evaluated and its results keep being stored, but no alert is triggered,
// resolved or re-sent as a reminder. Muting an endpoint that is already muted keeps its original mute time.
func MuteEndpoint(key string, mutedAt time.Time) time.Time {
	// A failure reset requested when the endpoint was last unmuted no longer applies once it is muted again
	pendingFailureResets.Delete(key)
	actual, _ := mutedEndpoints.LoadOrStore(key, mutedAt)
	return actual.(time.Time)
}

// UnmuteEndpoint unmutes the alerts of the endpoint with the given key and returns whether the endpoint was muted
func UnmuteEndpoint(key string) bool {
	_, wasMuted := mutedEndpoints.LoadAndDelete(key)
	return wasMuted
}

// UnmuteEndpointAndResetFailures unmutes the alerts of the endpoint with the given key and returns whether the
// endpoint was muted.
//
// If the endpoint was muted, its failure counter is reset right before its next result is evaluated, unless one of its
// alerts is triggered at that time, so that its alerts need a full failure threshold of new failures before
// triggering. If one of its alerts is triggered, the counters are left untouched, so that the alert is resolved
// normally. If the endpoint was not muted, nothing happens: in particular, its failure counter is not reset, so that
// unmuting an endpoint repeatedly cannot prevent its alerts from ever triggering.
func UnmuteEndpointAndResetFailures(key string) bool {
	if !IsEndpointMuted(key) {
		return false
	}
	// Request the reset before unmuting, so that no result can be evaluated against the old counters once unmuted
	pendingFailureResets.Store(key, struct{}{})
	if _, wasMuted := mutedEndpoints.LoadAndDelete(key); !wasMuted {
		// Unmuted concurrently by another request without reset
		pendingFailureResets.Delete(key)
		return false
	}
	return true
}

// applyPendingFailureReset resets the failure counter of the endpoint if a reset was requested when it was unmuted and
// none of its alerts is triggered
func applyPendingFailureReset(ep *endpoint.Endpoint) {
	if _, pending := pendingFailureResets.LoadAndDelete(ep.Key()); !pending {
		return
	}
	for _, endpointAlert := range ep.Alerts {
		if endpointAlert.Triggered {
			logr.Infof("[watchdog.applyPendingFailureReset] Not resetting failure counter of endpoint with key=%s because one of its alerts is triggered", ep.Key())
			return
		}
	}
	logr.Infof("[watchdog.applyPendingFailureReset] Resetting failure counter of endpoint with key=%s from %d to 0", ep.Key(), ep.NumberOfFailuresInARow)
	ep.NumberOfFailuresInARow = 0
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
	// Endpoints are recreated with fresh counters when the configuration is reloaded, so pending resets are obsolete
	pendingFailureResets.Range(func(key, _ any) bool {
		pendingFailureResets.Delete(key)
		return true
	})
}
