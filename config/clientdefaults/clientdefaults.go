package clientdefaults

import (
	"github.com/TwiN/gatus/v5/client"
)

// Config is the configuration of the default values of the client configuration of every endpoint (including the
// endpoints of suites) that does not set them itself.
//
// It does not apply to the clients used by alerting providers, remote instances or the connectivity checker.
type Config struct {
	// NetworkPolicy is the default network policy of endpoints (allow-all, allow-private or public-only)
	NetworkPolicy string `yaml:"network-policy,omitempty"`

	// MaxBodySize is the default maximum number of bytes of a response body that are read
	MaxBodySize int64 `yaml:"max-body-size,omitempty"`
}

// ValidateAndSetDefaults validates the client defaults configuration
func (c *Config) ValidateAndSetDefaults() error {
	if !client.IsValidNetworkPolicy(c.NetworkPolicy) {
		return client.ErrInvalidNetworkPolicy
	}
	if c.MaxBodySize < 0 {
		return client.ErrInvalidMaxBodySize
	}
	return nil
}

// ApplyTo sets the values of the client configuration passed that are not set to the configured default values
func (c *Config) ApplyTo(clientConfig *client.Config) {
	if c == nil || clientConfig == nil {
		return
	}
	if len(clientConfig.NetworkPolicy) == 0 {
		clientConfig.NetworkPolicy = c.NetworkPolicy
	}
	if clientConfig.MaxBodySize == 0 {
		clientConfig.MaxBodySize = c.MaxBodySize
	}
}
