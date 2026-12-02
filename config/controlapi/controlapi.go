// Modified by Kestrel contributors, 2026: read API protection.

package controlapi

import (
	"crypto/subtle"
	"errors"
	"strings"
)

var (
	ErrEmptyToken = errors.New("control-api.token must not be empty")
)

// Config is the configuration for the control API, which exposes routes that change Gatus' runtime state
// (e.g. pausing and resuming endpoints).
//
// The control API is disabled unless this configuration is provided.
type Config struct {
	// Token is the bearer token that must be provided in the Authorization header of every control API request
	Token string `yaml:"token"`

	// ProtectReadAPI makes every route of the API (except pushing results of external endpoints, which requires the
	// token of the external endpoint) as well as /metrics require the token, and disables the web UI and badges
	// that cannot send it.
	ProtectReadAPI bool `yaml:"protect-read-api,omitempty"`
}

// ValidateAndSetDefaults validates the control API configuration
func (c *Config) ValidateAndSetDefaults() error {
	c.Token = strings.TrimSpace(c.Token)
	if len(c.Token) == 0 {
		return ErrEmptyToken
	}
	return nil
}

// IsValidToken returns whether the token passed matches the configured token
func (c *Config) IsValidToken(token string) bool {
	if len(c.Token) == 0 || len(token) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Token), []byte(token)) == 1
}
