package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TwiN/gatus/v5/alerting"
	"github.com/TwiN/gatus/v5/alerting/alert"
	"github.com/TwiN/gatus/v5/alerting/provider/discord"
	"github.com/TwiN/gatus/v5/config"
	"github.com/TwiN/gatus/v5/config/controlapi"
	"github.com/TwiN/gatus/v5/config/endpoint"
	"github.com/TwiN/gatus/v5/config/maintenance"
	"github.com/TwiN/gatus/v5/storage"
	"github.com/TwiN/gatus/v5/storage/store"
)

func TestControlAPI_Disabled(t *testing.T) {
	defer store.Get().Clear()
	defer cache.Clear()
	cfg := &config.Config{
		Endpoints: []*endpoint.Endpoint{{Name: "n", Group: "g"}},
	}
	router := New(cfg).Router()
	for _, scenario := range []struct{ method, path string }{
		{"POST", "/api/v1/endpoints/g_n/pause"},
		{"POST", "/api/v1/endpoints/g_n/resume"},
		{"GET", "/api/v1/endpoints/paused"},
	} {
		request := httptest.NewRequest(scenario.method, scenario.path, http.NoBody)
		request.Header.Set("Authorization", "Bearer secret")
		response, err := router.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode == 200 {
			t.Errorf("%s %s should not be available when the control API is not configured", scenario.method, scenario.path)
		}
	}
	if paused, _ := store.Get().IsEndpointPaused("g_n"); paused {
		t.Error("endpoint should not have been paused")
	}
}

func TestControlAPI_PauseAndResume(t *testing.T) {
	defer store.Get().Clear()
	defer cache.Clear()
	cfg := &config.Config{
		ControlAPI: &controlapi.Config{Token: "secret"},
		Alerting: &alerting.Config{
			Discord: &discord.AlertProvider{},
		},
		Endpoints: []*endpoint.Endpoint{{Name: "n", Group: "g"}},
		ExternalEndpoints: []*endpoint.ExternalEndpoint{
			{
				Name:  "ext",
				Group: "g",
				Token: "token",
				Alerts: []*alert.Alert{
					{
						Type:             alert.TypeDiscord,
						FailureThreshold: 2,
						SuccessThreshold: 2,
					},
				},
			},
		},
		Maintenance: &maintenance.Config{},
		Storage:     &storage.Config{MaximumNumberOfResults: storage.DefaultMaximumNumberOfResults, MaximumNumberOfEvents: storage.DefaultMaximumNumberOfEvents},
	}
	router := New(cfg).Router()
	do := func(method, path, authorization string) (int, []byte) {
		request := httptest.NewRequest(method, path, http.NoBody)
		if len(authorization) > 0 {
			request.Header.Set("Authorization", authorization)
		}
		response, err := router.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, body
	}
	t.Run("authorization", func(t *testing.T) {
		scenarios := []struct {
			name, method, path, authorization string
			expectedCode                      int
		}{
			{"pause-no-token", "POST", "/api/v1/endpoints/g_n/pause", "", 401},
			{"pause-bad-token", "POST", "/api/v1/endpoints/g_n/pause", "Bearer bad", 401},
			{"pause-external-endpoint-token", "POST", "/api/v1/endpoints/g_ext/pause", "Bearer token", 401},
			{"pause-basic-auth", "POST", "/api/v1/endpoints/g_n/pause", "Basic c2VjcmV0", 401},
			{"resume-no-token", "POST", "/api/v1/endpoints/g_n/resume", "", 401},
			{"list-no-token", "GET", "/api/v1/endpoints/paused", "", 401},
			{"list-bad-token", "GET", "/api/v1/endpoints/paused", "Bearer bad", 401},
			{"pause-unknown-key", "POST", "/api/v1/endpoints/g_unknown/pause", "Bearer secret", 404},
			{"resume-unknown-key", "POST", "/api/v1/endpoints/g_unknown/resume", "Bearer secret", 404},
		}
		for _, scenario := range scenarios {
			t.Run(scenario.name, func(t *testing.T) {
				if code, _ := do(scenario.method, scenario.path, scenario.authorization); code != scenario.expectedCode {
					t.Errorf("expected %d, got %d", scenario.expectedCode, code)
				}
			})
		}
		if pausedEndpoints, _ := store.Get().GetPausedEndpoints(); len(pausedEndpoints) != 0 {
			t.Errorf("expected no paused endpoints, got %v", pausedEndpoints)
		}
	})
	t.Run("pause", func(t *testing.T) {
		for _, key := range []string{"g_n", "g_ext"} {
			code, body := do("POST", "/api/v1/endpoints/"+key+"/pause", "Bearer secret")
			if code != 200 {
				t.Fatalf("expected 200, got %d", code)
			}
			var state EndpointPauseState
			if err := json.Unmarshal(body, &state); err != nil {
				t.Fatal(err)
			}
			if state.Key != key || !state.Paused || state.PausedAt == nil {
				t.Errorf("unexpected pause state for key=%s: %s", key, body)
			}
			// Pausing twice must be idempotent
			if code, body = do("POST", "/api/v1/endpoints/"+key+"/pause", "Bearer secret"); code != 200 {
				t.Fatalf("expected 200, got %d", code)
			}
			var secondState EndpointPauseState
			_ = json.Unmarshal(body, &secondState)
			if !secondState.PausedAt.Equal(*state.PausedAt) {
				t.Errorf("expected pausedAt to be kept, got %s and %s", state.PausedAt, secondState.PausedAt)
			}
		}
	})
	t.Run("list", func(t *testing.T) {
		code, body := do("GET", "/api/v1/endpoints/paused", "Bearer secret")
		if code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		var states []EndpointPauseState
		if err := json.Unmarshal(body, &states); err != nil {
			t.Fatal(err)
		}
		if len(states) != 2 || states[0].Key != "g_ext" || states[1].Key != "g_n" || !states[0].Paused || states[0].PausedAt == nil {
			t.Errorf("unexpected paused endpoints: %s", body)
		}
	})
	t.Run("push-while-paused-does-not-alert", func(t *testing.T) {
		for i := 0; i < 3; i++ {
			if code, _ := do("POST", "/api/v1/endpoints/g_ext/external?success=false", "Bearer token"); code != 200 {
				t.Fatalf("expected 200, got %d", code)
			}
		}
		externalEndpoint := cfg.GetExternalEndpointByKey("g_ext")
		if externalEndpoint.NumberOfFailuresInARow != 0 {
			t.Errorf("expected failures not to be counted while paused, got %d", externalEndpoint.NumberOfFailuresInARow)
		}
		if externalEndpoint.Alerts[0].Triggered {
			t.Error("expected alert not to be triggered while paused")
		}
	})
	t.Run("statuses-show-paused", func(t *testing.T) {
		code, body := do("GET", "/api/v1/endpoints/g_ext/statuses", "")
		if code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		var status endpoint.Status
		_ = json.Unmarshal(body, &status)
		if !status.Paused || len(status.Results) != 3 {
			t.Errorf("expected endpoint status to be paused with 3 results, got %s", body)
		}
		code, body = do("GET", "/api/v1/endpoints/statuses", "")
		if code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		var statuses []endpoint.Status
		_ = json.Unmarshal(body, &statuses)
		if len(statuses) != 1 || !statuses[0].Paused {
			t.Errorf("expected endpoint statuses to show paused endpoint, got %s", body)
		}
	})
	t.Run("resume", func(t *testing.T) {
		code, body := do("POST", "/api/v1/endpoints/g_ext/resume", "Bearer secret")
		if code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		var state EndpointPauseState
		_ = json.Unmarshal(body, &state)
		if state.Key != "g_ext" || state.Paused || state.PausedAt != nil {
			t.Errorf("unexpected pause state: %s", body)
		}
		// Resuming twice must be idempotent
		if code, _ = do("POST", "/api/v1/endpoints/g_ext/resume", "Bearer secret"); code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		// The other endpoint must still be paused
		if paused, _ := store.Get().IsEndpointPaused("g_n"); !paused {
			t.Error("expected g_n to still be paused")
		}
		// The status cache must have been invalidated
		_, body = do("GET", "/api/v1/endpoints/statuses", "")
		var statuses []endpoint.Status
		_ = json.Unmarshal(body, &statuses)
		if len(statuses) != 1 || statuses[0].Paused {
			t.Errorf("expected endpoint statuses not to show resumed endpoint as paused, got %s", body)
		}
	})
	t.Run("push-after-resume-is-evaluated", func(t *testing.T) {
		if code, _ := do("POST", "/api/v1/endpoints/g_ext/external?success=false", "Bearer token"); code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		if externalEndpoint := cfg.GetExternalEndpointByKey("g_ext"); externalEndpoint.NumberOfFailuresInARow != 1 {
			t.Errorf("expected 1 failure in a row after resume, got %d", externalEndpoint.NumberOfFailuresInARow)
		}
	})
}
