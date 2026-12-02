package config

import (
	"errors"
	"testing"

	"github.com/TwiN/gatus/v5/client"
)

func TestParseAndValidateConfigBytesWithClientDefaults(t *testing.T) {
	config, err := parseAndValidateConfigBytes([]byte(`
client-defaults:
  network-policy: public-only
  max-body-size: 4096
endpoints:
  - name: default
    url: https://example.org
    conditions: ["[STATUS] == 200"]
  - name: with-client
    url: https://example.org
    client:
      timeout: 5s
    conditions: ["[STATUS] == 200"]
  - name: override
    url: http://10.0.0.1
    client:
      network-policy: allow-private
      max-body-size: 10
    conditions: ["[STATUS] == 200"]
suites:
  - name: suite
    endpoints:
      - name: step
        url: https://example.org
        conditions: ["[STATUS] == 200"]
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range config.Endpoints[:2] {
		if ep.ClientConfig.NetworkPolicy != client.NetworkPolicyPublicOnly || ep.ClientConfig.GetMaxBodySize() != 4096 {
			t.Errorf("expected endpoint %s to use the client defaults, got policy=%s and max-body-size=%d", ep.Name, ep.ClientConfig.NetworkPolicy, ep.ClientConfig.GetMaxBodySize())
		}
	}
	if config.Endpoints[1].ClientConfig.Timeout.String() != "5s" {
		t.Errorf("expected the client configuration of the endpoint to be kept, got timeout=%s", config.Endpoints[1].ClientConfig.Timeout)
	}
	if override := config.Endpoints[2].ClientConfig; override.NetworkPolicy != client.NetworkPolicyAllowPrivate || override.GetMaxBodySize() != 10 {
		t.Errorf("expected the endpoint to override the client defaults, got policy=%s and max-body-size=%d", override.NetworkPolicy, override.GetMaxBodySize())
	}
	if step := config.Suites[0].Endpoints[0].ClientConfig; step.NetworkPolicy != client.NetworkPolicyPublicOnly {
		t.Errorf("expected suite endpoints to use the client defaults, got policy=%s", step.NetworkPolicy)
	}
}

func TestParseAndValidateConfigBytesWithoutClientDefaults(t *testing.T) {
	config, err := parseAndValidateConfigBytes([]byte(`
endpoints:
  - name: default
    url: https://example.org
    conditions: ["[STATUS] == 200"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if clientConfig := config.Endpoints[0].ClientConfig; clientConfig.HasRestrictiveNetworkPolicy() || clientConfig.GetMaxBodySize() != client.DefaultMaxBodySize {
		t.Errorf("expected no network policy and the default maximum body size, got policy=%s and max-body-size=%d", clientConfig.NetworkPolicy, clientConfig.GetMaxBodySize())
	}
}

func TestParseAndValidateConfigBytesWithInvalidClientDefaults(t *testing.T) {
	for _, yaml := range []string{
		"client-defaults:\n  network-policy: private\n",
		"client-defaults:\n  max-body-size: -1\n",
		"",
	} {
		_, err := parseAndValidateConfigBytes([]byte(yaml + `
endpoints:
  - name: invalid
    url: https://example.org
    client:
      network-policy: none
    conditions: ["[STATUS] == 200"]
`))
		if err == nil {
			t.Errorf("expected an error for configuration %q", yaml)
		} else if yaml != "client-defaults:\n  max-body-size: -1\n" && !errors.Is(err, client.ErrInvalidNetworkPolicy) {
			t.Errorf("expected ErrInvalidNetworkPolicy, got %v", err)
		}
	}
}
