package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TwiN/gatus/v5/config"
	"github.com/TwiN/gatus/v5/config/controlapi"
	"github.com/TwiN/gatus/v5/config/endpoint"
	"github.com/TwiN/gatus/v5/config/maintenance"
	"github.com/TwiN/gatus/v5/metrics"
	"github.com/TwiN/gatus/v5/storage"
	"github.com/TwiN/gatus/v5/storage/store"
	"github.com/TwiN/gatus/v5/watchdog"
	"github.com/prometheus/client_golang/prometheus"
)

func newReadAPIProtectionTestConfig(controlAPI *controlapi.Config) *config.Config {
	return &config.Config{
		ControlAPI:        controlAPI,
		Metrics:           true,
		Endpoints:         []*endpoint.Endpoint{{Name: "n", Group: "g", URL: "https://example.org"}},
		ExternalEndpoints: []*endpoint.ExternalEndpoint{{Name: "ext", Group: "g", Token: "external-token"}},
		Maintenance:       &maintenance.Config{},
		Storage:           &storage.Config{MaximumNumberOfResults: storage.DefaultMaximumNumberOfResults, MaximumNumberOfEvents: storage.DefaultMaximumNumberOfEvents},
	}
}

func TestReadAPIProtection(t *testing.T) {
	defer store.Get().Clear()
	defer cache.Clear()
	cfg := newReadAPIProtectionTestConfig(&controlapi.Config{Token: "secret", ProtectReadAPI: true})
	metrics.InitializePrometheusMetrics(cfg, prometheus.NewRegistry())
	defer metrics.UnregisterPrometheusMetrics()
	watchdog.UpdateEndpointStatus(cfg.Endpoints[0], &endpoint.Result{Success: true})
	router := New(cfg).Router()
	scenarios := []struct {
		name, method, path, authorization string
		expectedCode                      int
	}{
		{"statuses-no-token", "GET", "/api/v1/endpoints/statuses", "", 401},
		{"statuses-bad-token", "GET", "/api/v1/endpoints/statuses", "Bearer bad", 401},
		{"statuses-external-token", "GET", "/api/v1/endpoints/statuses", "Bearer external-token", 401},
		{"statuses-basic-auth", "GET", "/api/v1/endpoints/statuses", "Basic c2VjcmV0", 401},
		{"statuses-token", "GET", "/api/v1/endpoints/statuses", "Bearer secret", 200},
		{"statuses-uppercase-path-no-token", "GET", "/API/V1/ENDPOINTS/STATUSES", "", 404},
		{"statuses-trailing-slash-no-token", "GET", "/api/v1/endpoints/statuses/", "", 401},
		{"endpoint-statuses-no-token", "GET", "/api/v1/endpoints/g_n/statuses", "", 401},
		{"endpoint-statuses-token", "GET", "/api/v1/endpoints/g_n/statuses", "Bearer secret", 200},
		{"suite-statuses-no-token", "GET", "/api/v1/suites/statuses", "", 401},
		{"uptime-no-token", "GET", "/api/v1/endpoints/g_n/uptimes/7d", "", 401},
		{"uptime-badge-no-token", "GET", "/api/v1/endpoints/g_n/uptimes/7d/badge.svg", "", 401},
		{"health-badge-no-token", "GET", "/api/v1/endpoints/g_n/health/badge.svg", "", 401},
		{"response-time-history-no-token", "GET", "/api/v1/endpoints/g_n/response-times/24h/history", "", 401},
		{"config-no-token", "GET", "/api/v1/config", "", 401},
		{"metrics-no-token", "GET", "/metrics", "", 401},
		{"metrics-token", "GET", "/metrics", "Bearer secret", 200},
		{"paused-token", "GET", "/api/v1/endpoints/paused", "Bearer secret", 200},
		{"ui-no-token", "GET", "/", "", 404},
		{"ui-token", "GET", "/", "Bearer secret", 404},
		{"ui-endpoint-no-token", "GET", "/endpoints/g_n", "", 404},
		{"static-no-token", "GET", "/index.html", "", 404},
		{"custom-css-no-token", "GET", "/css/custom.css", "", 404},
		{"health", "GET", "/health", "", 200},
		// Pushing results of external endpoints keeps requiring the token of the external endpoint only
		{"external-push-external-token", "POST", "/api/v1/endpoints/g_ext/external?success=true", "Bearer external-token", 200},
		{"external-push-no-token", "POST", "/api/v1/endpoints/g_ext/external?success=true", "", 401},
		{"external-push-control-token", "POST", "/api/v1/endpoints/g_ext/external?success=true", "Bearer secret", 401},
		{"external-push-get-no-token", "GET", "/api/v1/endpoints/g_ext/external", "", 401},
		{"external-push-traversal-no-token", "POST", "/api/v1/endpoints/g_n/statuses/../external", "", 401},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			request := httptest.NewRequest(scenario.method, scenario.path, http.NoBody)
			if len(scenario.authorization) > 0 {
				request.Header.Set("Authorization", scenario.authorization)
			}
			response, err := router.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != scenario.expectedCode {
				t.Errorf("expected %d, got %d", scenario.expectedCode, response.StatusCode)
			}
		})
	}
}

func TestReadAPIProtection_Disabled(t *testing.T) {
	defer store.Get().Clear()
	defer cache.Clear()
	for name, controlAPI := range map[string]*controlapi.Config{
		"without-control-api":      nil,
		"without-protect-read-api": {Token: "secret"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := newReadAPIProtectionTestConfig(controlAPI)
			watchdog.UpdateEndpointStatus(cfg.Endpoints[0], &endpoint.Result{Success: true})
			router := New(cfg).Router()
			for _, path := range []string{"/api/v1/endpoints/statuses", "/api/v1/endpoints/g_n/statuses", "/api/v1/endpoints/g_n/health/badge.svg", "/metrics", "/", "/health"} {
				response, err := router.Test(httptest.NewRequest("GET", path, http.NoBody))
				if err != nil {
					t.Fatal(err)
				}
				_ = response.Body.Close()
				if response.StatusCode != 200 {
					t.Errorf("expected %s to be available without token, got %d", path, response.StatusCode)
				}
			}
		})
	}
}
