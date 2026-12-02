// Modified by Kestrel contributors, 2026: endpoint mute/unmute and read API protection (control API).

package api

import (
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/TwiN/gatus/v5/config"
	"github.com/TwiN/gatus/v5/config/endpoint"
	"github.com/TwiN/gatus/v5/storage/store"
	"github.com/TwiN/gatus/v5/watchdog"
	"github.com/TwiN/logr"
	"github.com/gofiber/fiber/v2"
)

// EndpointPauseState is the representation of an endpoint's pause state returned by the control API
type EndpointPauseState struct {
	Key      string     `json:"key"`
	Paused   bool       `json:"paused"`
	PausedAt *time.Time `json:"pausedAt,omitempty"`
}

// ControlAPIAuthorization is a middleware that requires the bearer token configured in control-api.token
func ControlAPIAuthorization(cfg *config.Config) fiber.Handler {
	return func(c *fiber.Ctx) error {
		authorizationHeader := string(c.Request().Header.Peek("Authorization"))
		if !strings.HasPrefix(authorizationHeader, "Bearer ") {
			return c.Status(401).SendString("invalid Authorization header")
		}
		token := strings.TrimSpace(strings.TrimPrefix(authorizationHeader, "Bearer "))
		if cfg.ControlAPI == nil || !cfg.ControlAPI.IsValidToken(token) {
			logr.Errorf("[api.ControlAPIAuthorization] Invalid token for request to path=%s", c.Path())
			return c.Status(401).SendString("invalid token")
		}
		return c.Next()
	}
}

// PauseEndpoint handles requests to pause an endpoint or an external endpoint.
// While paused, an endpoint is not monitored and does not trigger or resolve alerts.
func PauseEndpoint(cfg *config.Config) fiber.Handler {
	return func(c *fiber.Ctx) error {
		key, found, err := resolvePausableEndpointKey(cfg, c)
		if err != nil {
			return c.Status(400).SendString("invalid key encoding")
		}
		if !found {
			return c.Status(404).SendString("not found")
		}
		if err := store.Get().PauseEndpoint(key, time.Now().UTC()); err != nil {
			logr.Errorf("[api.PauseEndpoint] Failed to pause endpoint with key=%s: %s", key, err.Error())
			return c.Status(500).SendString(err.Error())
		}
		logr.Infof("[api.PauseEndpoint] Paused endpoint with key=%s", key)
		_ = cache.DeleteKeysByPattern("endpoint-status-*")
		return sendEndpointPauseState(c, key)
	}
}

// ResumeEndpoint handles requests to resume a paused endpoint or external endpoint
func ResumeEndpoint(cfg *config.Config) fiber.Handler {
	return func(c *fiber.Ctx) error {
		key, found, err := resolvePausableEndpointKey(cfg, c)
		if err != nil {
			return c.Status(400).SendString("invalid key encoding")
		}
		if !found {
			return c.Status(404).SendString("not found")
		}
		wasPaused, err := watchdog.ResumeEndpoint(key)
		if err != nil {
			logr.Errorf("[api.ResumeEndpoint] Failed to resume endpoint with key=%s: %s", key, err.Error())
			return c.Status(500).SendString(err.Error())
		}
		// Resuming an endpoint that is not paused does nothing
		if wasPaused {
			logr.Infof("[api.ResumeEndpoint] Resumed endpoint with key=%s", key)
			_ = cache.DeleteKeysByPattern("endpoint-status-*")
		}
		return sendEndpointPauseState(c, key)
	}
}

// PausedEndpoints handles requests to list all paused endpoints
func PausedEndpoints(c *fiber.Ctx) error {
	pausedEndpoints, err := store.Get().GetPausedEndpoints()
	if err != nil {
		logr.Errorf("[api.PausedEndpoints] Failed to retrieve paused endpoints: %s", err.Error())
		return c.Status(500).SendString(err.Error())
	}
	states := make([]EndpointPauseState, 0, len(pausedEndpoints))
	for key, pausedAt := range pausedEndpoints {
		pausedAt = pausedAt.UTC()
		states = append(states, EndpointPauseState{Key: key, Paused: true, PausedAt: &pausedAt})
	}
	sort.Slice(states, func(i, j int) bool {
		return states[i].Key < states[j].Key
	})
	return c.Status(200).JSON(states)
}

// resolvePausableEndpointKey returns the key of the endpoint or external endpoint referenced by the key parameter
func resolvePausableEndpointKey(cfg *config.Config, c *fiber.Ctx) (key string, found bool, err error) {
	key, err = url.QueryUnescape(c.Params("key"))
	if err != nil {
		return "", false, err
	}
	if ep := cfg.GetEndpointByKey(key); ep != nil {
		return ep.Key(), true, nil
	}
	if ee := cfg.GetExternalEndpointByKey(key); ee != nil {
		return ee.Key(), true, nil
	}
	return "", false, nil
}

func sendEndpointPauseState(c *fiber.Ctx, key string) error {
	pausedEndpoints, err := store.Get().GetPausedEndpoints()
	if err != nil {
		logr.Errorf("[api.sendEndpointPauseState] Failed to retrieve paused endpoints: %s", err.Error())
		return c.Status(500).SendString(err.Error())
	}
	state := EndpointPauseState{Key: key}
	if pausedAt, paused := pausedEndpoints[key]; paused {
		pausedAt = pausedAt.UTC()
		state.Paused, state.PausedAt = true, &pausedAt
	}
	return c.Status(200).JSON(state)
}

// markControlledEndpointStatuses sets the Paused and Muted fields of each endpoint status whose endpoint is paused or
// muted.
//
// Because endpoint statuses may be shared with the storage's cache, a copy of the status is created rather than
// modifying the status in place.
func markControlledEndpointStatuses(cfg *config.Config, endpointStatuses []*endpoint.Status) {
	if cfg.ControlAPI == nil || len(endpointStatuses) == 0 {
		return
	}
	pausedEndpoints, err := store.Get().GetPausedEndpoints()
	if err != nil {
		logr.Errorf("[api.markControlledEndpointStatuses] Failed to retrieve paused endpoints: %s", err.Error())
		pausedEndpoints = nil
	}
	mutedEndpoints := watchdog.GetMutedEndpoints()
	for i, endpointStatus := range endpointStatuses {
		_, paused := pausedEndpoints[endpointStatus.Key]
		_, muted := mutedEndpoints[endpointStatus.Key]
		if paused || muted {
			endpointStatusCopy := *endpointStatus
			endpointStatusCopy.Paused = paused
			endpointStatusCopy.Muted = muted
			endpointStatuses[i] = &endpointStatusCopy
		}
	}
}

// ReadAPIProtection is a middleware used when control-api.protect-read-api is enabled.
//
// It requires the control API token for every route under /api (and /metrics), with the exception of the route used to
// push results of external endpoints, which requires the token of the external endpoint instead. The health endpoint
// remains available without token, and every other route (web UI, static files) returns 404, because browsers cannot
// send the token.
func ReadAPIProtection(cfg *config.Config) fiber.Handler {
	controlAPIAuthorization := ControlAPIAuthorization(cfg)
	return func(c *fiber.Ctx) error {
		path := c.Path()
		switch {
		case path == "/health":
			return c.Next()
		case c.Method() == fiber.MethodPost && isExternalEndpointResultPath(path):
			return c.Next()
		case path == "/api" || strings.HasPrefix(path, "/api/") || path == "/metrics":
			return controlAPIAuthorization(c)
		default:
			return c.Status(404).SendString("not found")
		}
	}
}

// isExternalEndpointResultPath returns whether the path is the one used to push results of external endpoints,
// i.e. /api/v1/endpoints/{key}/external
func isExternalEndpointResultPath(path string) bool {
	const prefix, suffix = "/api/v1/endpoints/", "/external"
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, suffix) || len(path) <= len(prefix)+len(suffix) {
		return false
	}
	key := path[len(prefix) : len(path)-len(suffix)]
	return !strings.ContainsAny(key, "/\\") && !strings.Contains(key, "..")
}
