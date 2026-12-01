package watchdog

import (
	"sync"
	"time"

	"github.com/TwiN/gatus/v5/config"
	"github.com/TwiN/gatus/v5/storage/store"
	"github.com/TwiN/logr"
)

// lastResumeTimestamps keeps track of when each endpoint was last resumed, so that external endpoints using heartbeat
// are not considered to have missed their heartbeat while they were paused.
var lastResumeTimestamps sync.Map

// IsEndpointPaused returns whether the endpoint with the given key has been paused through the control API.
//
// Pause states are only taken into consideration if the control API is enabled, so that removing the control API
// configuration cannot leave endpoints paused with no way of resuming them.
// If the pause state cannot be retrieved, the endpoint is assumed not to be paused so that monitoring keeps working.
func IsEndpointPaused(cfg *config.Config, key string) bool {
	if cfg == nil || cfg.ControlAPI == nil {
		return false
	}
	paused, err := store.Get().IsEndpointPaused(key)
	if err != nil {
		logr.Errorf("[watchdog.IsEndpointPaused] Failed to retrieve pause state of endpoint with key=%s: %s", key, err.Error())
		return false
	}
	return paused
}

// ResumeEndpoint removes the paused mark of the endpoint with the given key and returns whether the endpoint was
// paused.
//
// Only if the endpoint was actually paused is it marked as resumed, so that resuming an endpoint that is not paused
// does not restart the heartbeat interval of an external endpoint.
func ResumeEndpoint(key string) (bool, error) {
	wasPaused, err := store.Get().ResumeEndpoint(key)
	if err != nil {
		return false, err
	}
	if wasPaused {
		MarkEndpointAsResumed(key)
	}
	return wasPaused, nil
}

// MarkEndpointAsResumed records that the endpoint with the given key has just been resumed
func MarkEndpointAsResumed(key string) {
	lastResumeTimestamps.Store(key, time.Now())
}

// hasBeenResumedSince returns whether the endpoint with the given key has been resumed after the provided timestamp
func hasBeenResumedSince(key string, timestamp time.Time) bool {
	if lastResumeTimestamp, exists := lastResumeTimestamps.Load(key); exists {
		return lastResumeTimestamp.(time.Time).After(timestamp)
	}
	return false
}
