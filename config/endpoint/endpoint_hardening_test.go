package endpoint

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TwiN/gatus/v5/client"
)

func TestEndpoint_EvaluateHealthWithMaxBodySize(t *testing.T) {
	const bodySize = 3 << 20 // larger than the default maximum body size
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":"`))
		_, _ = w.Write([]byte(strings.Repeat("x", bodySize)))
		_, _ = w.Write([]byte(`","status":"ok"}`))
	}))
	defer server.Close()
	scenarios := []struct {
		name           string
		maxBodySize    int64
		expectedLength int
	}{
		{"default", 0, int(client.DefaultMaxBodySize)},
		{"custom", 1024, 1024},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			ep := Endpoint{
				Name:         "body-size",
				URL:          server.URL,
				Conditions:   []Condition{"[STATUS] == 200", "len([BODY]) > 0", "[BODY].status == ok"},
				ClientConfig: &client.Config{MaxBodySize: scenario.maxBodySize},
			}
			if err := ep.ValidateAndSetDefaults(); err != nil {
				t.Fatal(err)
			}
			result := ep.EvaluateHealth()
			if len(result.Body) != scenario.expectedLength {
				t.Errorf("expected the body to be truncated to %d bytes, got %d", scenario.expectedLength, len(result.Body))
			}
			if !result.ConditionResults[0].Success || !result.ConditionResults[1].Success {
				t.Errorf("expected status and length conditions to succeed, got %+v", result.ConditionResults)
			}
			// The truncated JSON cannot be parsed, which must fail the condition rather than panic
			if result.ConditionResults[2].Success || result.Success {
				t.Error("expected the condition on the truncated JSON body to fail")
			}
		})
	}
}

func TestEndpoint_EvaluateHealthWithNetworkPolicy(t *testing.T) {
	var numberOfRequests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		numberOfRequests++
		_, _ = w.Write([]byte("secret"))
	}))
	defer server.Close()
	port := server.URL[strings.LastIndex(server.URL, ":")+1:]
	for _, url := range []string{server.URL + "/api/v1/endpoints/statuses", "http://localhost:" + port + "/api/v1/endpoints/statuses"} {
		for _, policy := range []string{client.NetworkPolicyPublicOnly, client.NetworkPolicyAllowPrivate} {
			ep := Endpoint{
				Name:         "policy",
				URL:          url,
				Conditions:   []Condition{"[BODY] == secret", "[IP] == 127.0.0.1"},
				ClientConfig: &client.Config{NetworkPolicy: policy},
			}
			if err := ep.ValidateAndSetDefaults(); err != nil {
				t.Fatal(err)
			}
			result := ep.EvaluateHealth()
			if result.Success || result.Connected {
				t.Errorf("%s %s: expected the check to fail", policy, url)
			}
			if len(result.Errors) != 1 || result.Errors[0] != client.ErrDestinationNotAllowed.Error() {
				t.Errorf("%s %s: expected only the generic network policy error, got %v", policy, url, result.Errors)
			}
			for _, conditionResult := range result.ConditionResults {
				if conditionResult.Success || strings.Contains(conditionResult.Condition, "secret (") || strings.Contains(conditionResult.Condition, "127.0.0.1 ==") {
					t.Errorf("%s %s: expected condition not to succeed nor to expose anything, got %+v", policy, url, conditionResult)
				}
			}
			if len(result.Body) != 0 {
				t.Errorf("%s %s: expected no body, got %q", policy, url, result.Body)
			}
		}
	}
	if numberOfRequests != 0 {
		t.Errorf("expected no request to reach the server, got %d", numberOfRequests)
	}
	// The default network policy does not restrict anything
	ep := Endpoint{Name: "no-policy", URL: server.URL, Conditions: []Condition{"[BODY] == secret"}}
	if err := ep.ValidateAndSetDefaults(); err != nil {
		t.Fatal(err)
	}
	if result := ep.EvaluateHealth(); !result.Success {
		t.Errorf("expected the check to succeed without network policy, got %v", result.Errors)
	}
}

func TestEndpoint_ValidateAndSetDefaultsWithInvalidNetworkPolicy(t *testing.T) {
	ep := Endpoint{Name: "invalid", URL: "https://example.org", Conditions: []Condition{"[STATUS] == 200"}, ClientConfig: &client.Config{NetworkPolicy: "private"}}
	if err := ep.ValidateAndSetDefaults(); err != client.ErrInvalidNetworkPolicy {
		t.Errorf("expected ErrInvalidNetworkPolicy, got %v", err)
	}
}
