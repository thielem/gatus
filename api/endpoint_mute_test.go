package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/TwiN/gatus/v5/alerting"
	"github.com/TwiN/gatus/v5/alerting/alert"
	"github.com/TwiN/gatus/v5/alerting/provider/custom"
	"github.com/TwiN/gatus/v5/config"
	"github.com/TwiN/gatus/v5/config/controlapi"
	"github.com/TwiN/gatus/v5/config/endpoint"
	"github.com/TwiN/gatus/v5/config/maintenance"
	"github.com/TwiN/gatus/v5/storage"
	"github.com/TwiN/gatus/v5/storage/store"
	"github.com/TwiN/gatus/v5/watchdog"
)

func TestControlAPI_MuteDisabled(t *testing.T) {
	defer store.Get().Clear()
	defer cache.Clear()
	cfg := &config.Config{
		Endpoints: []*endpoint.Endpoint{{Name: "n", Group: "g"}},
	}
	router := New(cfg).Router()
	for _, scenario := range []struct{ method, path string }{
		{"POST", "/api/v1/endpoints/g_n/mute"},
		{"POST", "/api/v1/endpoints/g_n/unmute"},
		{"GET", "/api/v1/endpoints/muted"},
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
	if watchdog.IsEndpointMuted("g_n") {
		t.Error("endpoint should not have been muted")
	}
}

func TestControlAPI_MuteAndUnmute(t *testing.T) {
	defer store.Get().Clear()
	defer cache.Clear()
	t.Setenv("MOCK_ALERT_PROVIDER", "false")
	var numberOfAlertsSent atomic.Int32
	alertServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		numberOfAlertsSent.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer alertServer.Close()
	sendOnResolved := true
	cfg := &config.Config{
		ControlAPI: &controlapi.Config{Token: "secret"},
		Alerting: &alerting.Config{
			Custom: &custom.AlertProvider{DefaultConfig: custom.Config{URL: alertServer.URL, Method: "GET"}},
		},
		Endpoints: []*endpoint.Endpoint{{Name: "n", Group: "g"}},
		ExternalEndpoints: []*endpoint.ExternalEndpoint{
			{
				Name:  "ext",
				Group: "g",
				Token: "token",
				Alerts: []*alert.Alert{
					{
						Type:             alert.TypeCustom,
						FailureThreshold: 2,
						SuccessThreshold: 2,
						SendOnResolved:   &sendOnResolved,
					},
				},
			},
		},
		Maintenance: &maintenance.Config{},
		Storage:     &storage.Config{MaximumNumberOfResults: storage.DefaultMaximumNumberOfResults, MaximumNumberOfEvents: storage.DefaultMaximumNumberOfEvents},
	}
	defer watchdog.UnmuteEndpoint("g_n")
	defer watchdog.UnmuteEndpoint("g_ext")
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
			{"mute-no-token", "POST", "/api/v1/endpoints/g_n/mute", "", 401},
			{"mute-bad-token", "POST", "/api/v1/endpoints/g_n/mute", "Bearer bad", 401},
			{"mute-external-endpoint-token", "POST", "/api/v1/endpoints/g_ext/mute", "Bearer token", 401},
			{"mute-basic-auth", "POST", "/api/v1/endpoints/g_n/mute", "Basic c2VjcmV0", 401},
			{"unmute-no-token", "POST", "/api/v1/endpoints/g_n/unmute", "", 401},
			{"unmute-bad-token", "POST", "/api/v1/endpoints/g_n/unmute", "Bearer bad", 401},
			{"list-no-token", "GET", "/api/v1/endpoints/muted", "", 401},
			{"list-bad-token", "GET", "/api/v1/endpoints/muted", "Bearer bad", 401},
			{"mute-unknown-key", "POST", "/api/v1/endpoints/g_unknown/mute", "Bearer secret", 404},
			{"unmute-unknown-key", "POST", "/api/v1/endpoints/g_unknown/unmute", "Bearer secret", 404},
		}
		for _, scenario := range scenarios {
			t.Run(scenario.name, func(t *testing.T) {
				if code, _ := do(scenario.method, scenario.path, scenario.authorization); code != scenario.expectedCode {
					t.Errorf("expected %d, got %d", scenario.expectedCode, code)
				}
			})
		}
		if mutedEndpoints := watchdog.GetMutedEndpoints(); len(mutedEndpoints) != 0 {
			t.Errorf("expected no muted endpoints, got %v", mutedEndpoints)
		}
	})
	t.Run("mute", func(t *testing.T) {
		for _, key := range []string{"g_n", "g_ext"} {
			code, body := do("POST", "/api/v1/endpoints/"+key+"/mute", "Bearer secret")
			if code != 200 {
				t.Fatalf("expected 200, got %d", code)
			}
			var state EndpointMuteState
			if err := json.Unmarshal(body, &state); err != nil {
				t.Fatal(err)
			}
			if state.Key != key || !state.Muted || state.MutedAt == nil {
				t.Errorf("unexpected mute state for key=%s: %s", key, body)
			}
			// Muting twice must be idempotent
			if code, body = do("POST", "/api/v1/endpoints/"+key+"/mute", "Bearer secret"); code != 200 {
				t.Fatalf("expected 200, got %d", code)
			}
			var secondState EndpointMuteState
			_ = json.Unmarshal(body, &secondState)
			if !secondState.Muted || !secondState.MutedAt.Equal(*state.MutedAt) {
				t.Errorf("expected mutedAt to be kept, got %s and %s", state.MutedAt, secondState.MutedAt)
			}
		}
		// Muting does not pause
		if pausedEndpoints, _ := store.Get().GetPausedEndpoints(); len(pausedEndpoints) != 0 {
			t.Errorf("expected muting not to pause, got paused endpoints %v", pausedEndpoints)
		}
	})
	t.Run("list", func(t *testing.T) {
		code, body := do("GET", "/api/v1/endpoints/muted", "Bearer secret")
		if code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		var states []EndpointMuteState
		if err := json.Unmarshal(body, &states); err != nil {
			t.Fatal(err)
		}
		if len(states) != 2 || states[0].Key != "g_ext" || states[1].Key != "g_n" || !states[0].Muted || states[0].MutedAt == nil {
			t.Errorf("unexpected muted endpoints: %s", body)
		}
	})
	t.Run("push-while-muted-does-not-alert", func(t *testing.T) {
		for i := 0; i < 3; i++ {
			if code, _ := do("POST", "/api/v1/endpoints/g_ext/external?success=false", "Bearer token"); code != 200 {
				t.Fatalf("expected 200, got %d", code)
			}
		}
		externalEndpoint := cfg.GetExternalEndpointByKey("g_ext")
		if externalEndpoint.NumberOfFailuresInARow != 3 {
			t.Errorf("expected failures to keep being counted while muted, got %d", externalEndpoint.NumberOfFailuresInARow)
		}
		if externalEndpoint.Alerts[0].Triggered {
			t.Error("expected alert not to be triggered while muted")
		}
		if n := numberOfAlertsSent.Load(); n != 0 {
			t.Errorf("expected no alert to be sent while muted, got %d", n)
		}
	})
	t.Run("statuses-show-muted", func(t *testing.T) {
		code, body := do("GET", "/api/v1/endpoints/g_ext/statuses", "")
		if code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		var status endpoint.Status
		_ = json.Unmarshal(body, &status)
		if !status.Muted || status.Paused || len(status.Results) != 3 {
			t.Errorf("expected endpoint status to be muted (and not paused) with 3 results, got %s", body)
		}
		code, body = do("GET", "/api/v1/endpoints/statuses", "")
		if code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		var statuses []endpoint.Status
		_ = json.Unmarshal(body, &statuses)
		if len(statuses) != 1 || !statuses[0].Muted {
			t.Errorf("expected endpoint statuses to show muted endpoint, got %s", body)
		}
	})
	t.Run("unmute", func(t *testing.T) {
		code, body := do("POST", "/api/v1/endpoints/g_ext/unmute", "Bearer secret")
		if code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		var state EndpointMuteState
		_ = json.Unmarshal(body, &state)
		if state.Key != "g_ext" || state.Muted || state.MutedAt != nil {
			t.Errorf("unexpected mute state: %s", body)
		}
		// Unmuting twice must be idempotent
		if code, _ = do("POST", "/api/v1/endpoints/g_ext/unmute", "Bearer secret"); code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		// The other endpoint must still be muted
		if !watchdog.IsEndpointMuted("g_n") {
			t.Error("expected g_n to still be muted")
		}
		// The status cache must have been invalidated
		_, body = do("GET", "/api/v1/endpoints/statuses", "")
		var statuses []endpoint.Status
		_ = json.Unmarshal(body, &statuses)
		if len(statuses) != 1 || statuses[0].Muted {
			t.Errorf("expected endpoint statuses not to show unmuted endpoint as muted, got %s", body)
		}
	})
	t.Run("push-after-unmute-triggers", func(t *testing.T) {
		if code, _ := do("POST", "/api/v1/endpoints/g_ext/external?success=false", "Bearer token"); code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		externalEndpoint := cfg.GetExternalEndpointByKey("g_ext")
		if externalEndpoint.NumberOfFailuresInARow != 4 || !externalEndpoint.Alerts[0].Triggered {
			t.Errorf("expected alert to be triggered by the first push after unmuting, got triggered=%v and %d failures in a row", externalEndpoint.Alerts[0].Triggered, externalEndpoint.NumberOfFailuresInARow)
		}
		if n := numberOfAlertsSent.Load(); n != 1 {
			t.Errorf("expected exactly one alert to be sent after unmuting, got %d", n)
		}
	})
	t.Run("push-while-muted-does-not-resolve", func(t *testing.T) {
		do("POST", "/api/v1/endpoints/g_ext/mute", "Bearer secret")
		for i := 0; i < 2; i++ {
			do("POST", "/api/v1/endpoints/g_ext/external?success=true", "Bearer token")
		}
		externalEndpoint := cfg.GetExternalEndpointByKey("g_ext")
		if !externalEndpoint.Alerts[0].Triggered || externalEndpoint.NumberOfSuccessesInARow != 2 {
			t.Errorf("expected alert to stay triggered while muted, got triggered=%v and %d successes in a row", externalEndpoint.Alerts[0].Triggered, externalEndpoint.NumberOfSuccessesInARow)
		}
		if n := numberOfAlertsSent.Load(); n != 1 {
			t.Errorf("expected no resolved alert to be sent while muted, got %d alerts", n)
		}
		do("POST", "/api/v1/endpoints/g_ext/unmute", "Bearer secret")
		do("POST", "/api/v1/endpoints/g_ext/external?success=true", "Bearer token")
		if externalEndpoint.Alerts[0].Triggered {
			t.Error("expected alert to be resolved by the first push after unmuting")
		}
		if n := numberOfAlertsSent.Load(); n != 2 {
			t.Errorf("expected the resolved alert to be sent after unmuting, got %d alerts", n)
		}
	})
}

func TestControlAPI_UnmuteWithFailureReset(t *testing.T) {
	defer store.Get().Clear()
	defer cache.Clear()
	t.Setenv("MOCK_ALERT_PROVIDER", "false")
	var numberOfAlertsSent atomic.Int32
	alertServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		numberOfAlertsSent.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer alertServer.Close()
	cfg := &config.Config{
		ControlAPI: &controlapi.Config{Token: "secret"},
		Alerting: &alerting.Config{
			Custom: &custom.AlertProvider{DefaultConfig: custom.Config{URL: alertServer.URL, Method: "GET"}},
		},
		ExternalEndpoints: []*endpoint.ExternalEndpoint{
			{
				Name:   "ext-reset",
				Group:  "g",
				Token:  "token",
				Alerts: []*alert.Alert{{Type: alert.TypeCustom, FailureThreshold: 2, SuccessThreshold: 2}},
			},
		},
		Maintenance: &maintenance.Config{},
		Storage:     &storage.Config{MaximumNumberOfResults: storage.DefaultMaximumNumberOfResults, MaximumNumberOfEvents: storage.DefaultMaximumNumberOfEvents},
	}
	const key = "g_ext-reset"
	defer watchdog.UnmuteEndpoint(key)
	externalEndpoint := cfg.GetExternalEndpointByKey(key)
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
	push := func(success bool) {
		path := "/api/v1/endpoints/" + key + "/external?success=false"
		if success {
			path = "/api/v1/endpoints/" + key + "/external?success=true"
		}
		if code, _ := do("POST", path, "Bearer token"); code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
	}
	unmute := func(query string) EndpointMuteState {
		code, body := do("POST", "/api/v1/endpoints/"+key+"/unmute"+query, "Bearer secret")
		if code != 200 {
			t.Fatalf("expected 200, got %d", code)
		}
		if len(query) == 0 && strings.Contains(string(body), "failuresResetPending") {
			t.Errorf("expected failuresResetPending to be omitted without reset-failures, got %s", body)
		}
		var state EndpointMuteState
		if err := json.Unmarshal(body, &state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	t.Run("unmute-without-reset-is-unchanged", func(t *testing.T) {
		do("POST", "/api/v1/endpoints/"+key+"/mute", "Bearer secret")
		push(false)
		push(false)
		if state := unmute(""); state.Muted || state.FailuresResetPending != nil {
			t.Errorf("unexpected mute state %+v", state)
		}
		push(false)
		if !externalEndpoint.Alerts[0].Triggered || numberOfAlertsSent.Load() != 1 {
			t.Fatalf("expected the first push after unmuting to trigger, got triggered=%v and %d alerts", externalEndpoint.Alerts[0].Triggered, numberOfAlertsSent.Load())
		}
		// Recover to start the next scenario from a resolved alert
		push(true)
		push(true)
		if externalEndpoint.Alerts[0].Triggered {
			t.Fatal("expected alert to have been resolved")
		}
	})
	t.Run("reset-needs-full-threshold", func(t *testing.T) {
		numberOfAlertsSent.Store(0)
		do("POST", "/api/v1/endpoints/"+key+"/mute", "Bearer secret")
		push(false)
		push(false)
		push(false)
		if externalEndpoint.NumberOfFailuresInARow != 3 {
			t.Fatalf("expected 3 failures in a row, got %d", externalEndpoint.NumberOfFailuresInARow)
		}
		state := unmute("?reset-failures=true")
		if state.Muted || state.FailuresResetPending == nil || !*state.FailuresResetPending {
			t.Errorf("expected reset to be pending, got %+v", state)
		}
		push(false)
		if externalEndpoint.NumberOfFailuresInARow != 1 || externalEndpoint.Alerts[0].Triggered || numberOfAlertsSent.Load() != 0 {
			t.Fatalf("expected the failure counter to start over, got %d failures, triggered=%v and %d alerts", externalEndpoint.NumberOfFailuresInARow, externalEndpoint.Alerts[0].Triggered, numberOfAlertsSent.Load())
		}
		push(false)
		if !externalEndpoint.Alerts[0].Triggered || numberOfAlertsSent.Load() != 1 {
			t.Fatalf("expected alert to trigger once the threshold was reached again, got triggered=%v and %d alerts", externalEndpoint.Alerts[0].Triggered, numberOfAlertsSent.Load())
		}
	})
	t.Run("reset-when-not-muted-does-nothing", func(t *testing.T) {
		state := unmute("?reset-failures=true")
		if state.FailuresResetPending == nil || *state.FailuresResetPending {
			t.Errorf("expected no reset to be pending for an endpoint that is not muted, got %+v", state)
		}
		push(false)
		if externalEndpoint.NumberOfFailuresInARow != 3 {
			t.Errorf("expected the failure counter not to be reset, got %d", externalEndpoint.NumberOfFailuresInARow)
		}
	})
	t.Run("reset-keeps-triggered-alert", func(t *testing.T) {
		do("POST", "/api/v1/endpoints/"+key+"/mute", "Bearer secret")
		push(false)
		unmute("?reset-failures=true")
		push(false)
		if externalEndpoint.NumberOfFailuresInARow != 5 || !externalEndpoint.Alerts[0].Triggered || numberOfAlertsSent.Load() != 1 {
			t.Errorf("expected counters and triggered alert to be left untouched, got %d failures, triggered=%v and %d alerts", externalEndpoint.NumberOfFailuresInARow, externalEndpoint.Alerts[0].Triggered, numberOfAlertsSent.Load())
		}
	})
	t.Run("concurrent-pushes-and-unmutes", func(t *testing.T) {
		externalEndpoint.Alerts[0].FailureThreshold = 1_000_000
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				// push cannot be used here, because t.Fatal must be called from the test goroutine
				if code, _ := do("POST", "/api/v1/endpoints/"+key+"/external?success=false", "Bearer token"); code != 200 {
					t.Errorf("expected 200, got %d", code)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				do("POST", "/api/v1/endpoints/"+key+"/mute", "Bearer secret")
				do("POST", "/api/v1/endpoints/"+key+"/unmute?reset-failures=true", "Bearer secret")
			}
		}()
		wg.Wait()
		if numberOfAlertsSent.Load() != 1 {
			t.Errorf("expected no new alert to be sent, got %d alerts", numberOfAlertsSent.Load())
		}
	})
}
