package controlapi

import (
	"errors"
	"testing"
)

func TestConfig_ValidateAndSetDefaults(t *testing.T) {
	scenarios := []struct {
		name          string
		token         string
		expectedToken string
		expectedErr   error
	}{
		{name: "valid", token: "secret", expectedToken: "secret"},
		{name: "valid-with-whitespace", token: "  secret \n", expectedToken: "secret"},
		{name: "empty", token: "", expectedErr: ErrEmptyToken},
		{name: "whitespace-only", token: "   ", expectedErr: ErrEmptyToken},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			cfg := &Config{Token: scenario.token}
			err := cfg.ValidateAndSetDefaults()
			if !errors.Is(err, scenario.expectedErr) {
				t.Fatalf("expected error %v, got %v", scenario.expectedErr, err)
			}
			if err == nil && cfg.Token != scenario.expectedToken {
				t.Errorf("expected token %q, got %q", scenario.expectedToken, cfg.Token)
			}
		})
	}
}

func TestConfig_IsValidToken(t *testing.T) {
	cfg := &Config{Token: "secret"}
	if !cfg.IsValidToken("secret") {
		t.Error("expected token to be valid")
	}
	if cfg.IsValidToken("Secret") {
		t.Error("expected token to be invalid")
	}
	if cfg.IsValidToken("") {
		t.Error("expected empty token to be invalid")
	}
	if (&Config{}).IsValidToken("") {
		t.Error("expected empty token to be invalid when no token is configured")
	}
}
