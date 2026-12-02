package api

import (
	"sort"
	"time"

	"github.com/TwiN/gatus/v5/config"
	"github.com/TwiN/gatus/v5/watchdog"
	"github.com/TwiN/logr"
	"github.com/gofiber/fiber/v2"
)

// EndpointMuteState is the representation of an endpoint's mute state returned by the control API
type EndpointMuteState struct {
	Key     string     `json:"key"`
	Muted   bool       `json:"muted"`
	MutedAt *time.Time `json:"mutedAt,omitempty"`
}

// MuteEndpoint handles requests to mute the alerts of an endpoint or an external endpoint.
// While muted, an endpoint keeps being monitored and its results keep being stored, but it does not trigger or
// resolve alerts.
func MuteEndpoint(cfg *config.Config) fiber.Handler {
	return func(c *fiber.Ctx) error {
		key, found, err := resolvePausableEndpointKey(cfg, c)
		if err != nil {
			return c.Status(400).SendString("invalid key encoding")
		}
		if !found {
			return c.Status(404).SendString("not found")
		}
		if !watchdog.IsEndpointMuted(key) {
			watchdog.MuteEndpoint(key, time.Now().UTC())
			logr.Infof("[api.MuteEndpoint] Muted endpoint with key=%s", key)
			_ = cache.DeleteKeysByPattern("endpoint-status-*")
		}
		return sendEndpointMuteState(c, key)
	}
}

// UnmuteEndpoint handles requests to unmute the alerts of a muted endpoint or external endpoint
func UnmuteEndpoint(cfg *config.Config) fiber.Handler {
	return func(c *fiber.Ctx) error {
		key, found, err := resolvePausableEndpointKey(cfg, c)
		if err != nil {
			return c.Status(400).SendString("invalid key encoding")
		}
		if !found {
			return c.Status(404).SendString("not found")
		}
		// Unmuting an endpoint that is not muted does nothing
		if watchdog.UnmuteEndpoint(key) {
			logr.Infof("[api.UnmuteEndpoint] Unmuted endpoint with key=%s", key)
			_ = cache.DeleteKeysByPattern("endpoint-status-*")
		}
		return sendEndpointMuteState(c, key)
	}
}

// MutedEndpoints handles requests to list all muted endpoints
func MutedEndpoints(c *fiber.Ctx) error {
	mutedEndpoints := watchdog.GetMutedEndpoints()
	states := make([]EndpointMuteState, 0, len(mutedEndpoints))
	for key, mutedAt := range mutedEndpoints {
		mutedAt = mutedAt.UTC()
		states = append(states, EndpointMuteState{Key: key, Muted: true, MutedAt: &mutedAt})
	}
	sort.Slice(states, func(i, j int) bool {
		return states[i].Key < states[j].Key
	})
	return c.Status(200).JSON(states)
}

func sendEndpointMuteState(c *fiber.Ctx, key string) error {
	state := EndpointMuteState{Key: key}
	if mutedAt, muted := watchdog.GetMutedEndpointMuteTime(key); muted {
		mutedAt = mutedAt.UTC()
		state.Muted, state.MutedAt = true, &mutedAt
	}
	return c.Status(200).JSON(state)
}
