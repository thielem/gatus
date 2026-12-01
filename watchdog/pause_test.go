package watchdog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TwiN/gatus/v5/alerting"
	"github.com/TwiN/gatus/v5/alerting/alert"
	"github.com/TwiN/gatus/v5/alerting/provider/custom"
	"github.com/TwiN/gatus/v5/config"
	"github.com/TwiN/gatus/v5/config/controlapi"
	"github.com/TwiN/gatus/v5/config/endpoint"
	"github.com/TwiN/gatus/v5/config/endpoint/heartbeat"
	"github.com/TwiN/gatus/v5/config/maintenance"
	"github.com/TwiN/gatus/v5/storage/store"
	"github.com/TwiN/gatus/v5/storage/store/common/paging"
	"golang.org/x/sync/semaphore"
)

func TestExecuteEndpoint_Paused(t *testing.T) {
	defer store.Get().Clear()
	ctx = context.Background()
	monitoringSemaphore = semaphore.NewWeighted(1)
	var numberOfRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		numberOfRequests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	ep := &endpoint.Endpoint{
		Name:       "n",
		Group:      "g",
		URL:        server.URL,
		Conditions: []endpoint.Condition{"[STATUS] == 200"},
	}
	if err := ep.ValidateAndSetDefaults(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		ControlAPI:  &controlapi.Config{Token: "secret"},
		Alerting:    &alerting.Config{},
		Endpoints:   []*endpoint.Endpoint{ep},
		Maintenance: &maintenance.Config{},
	}
	ep.NumberOfFailuresInARow = 1
	_ = store.Get().PauseEndpoint(ep.Key(), time.Now())
	executeEndpoint(ep, cfg, nil)
	if numberOfRequests.Load() != 0 {
		t.Error("expected paused endpoint not to be executed")
	}
	if _, err := store.Get().GetEndpointStatusByKey(ep.Key(), paging.NewEndpointStatusParams()); err == nil {
		t.Error("expected no result to be stored for paused endpoint")
	}
	if ep.NumberOfFailuresInARow != 1 {
		t.Errorf("expected failure counter to be left untouched while paused, got %d", ep.NumberOfFailuresInARow)
	}
	// Without the control API, pause states are ignored
	executeEndpoint(ep, &config.Config{Alerting: &alerting.Config{}, Endpoints: []*endpoint.Endpoint{ep}, Maintenance: &maintenance.Config{}}, nil)
	if numberOfRequests.Load() != 1 {
		t.Errorf("expected endpoint to be executed when the control API is disabled, got %d requests", numberOfRequests.Load())
	}
	// Resume
	_, _ = store.Get().ResumeEndpoint(ep.Key())
	executeEndpoint(ep, cfg, nil)
	if numberOfRequests.Load() != 2 {
		t.Errorf("expected resumed endpoint to be executed, got %d requests", numberOfRequests.Load())
	}
	if ep.NumberOfFailuresInARow != 3 {
		t.Errorf("expected failure counter to continue after resume, got %d", ep.NumberOfFailuresInARow)
	}
}

func TestExecuteExternalEndpointHeartbeat_Paused(t *testing.T) {
	defer store.Get().Clear()
	ctx = context.Background()
	monitoringSemaphore = semaphore.NewWeighted(1)
	ee := &endpoint.ExternalEndpoint{
		Name:      "ext",
		Group:     "g",
		Token:     "token",
		Heartbeat: heartbeat.Config{Interval: time.Hour},
	}
	cfg := &config.Config{
		ControlAPI:        &controlapi.Config{Token: "secret"},
		Alerting:          &alerting.Config{},
		ExternalEndpoints: []*endpoint.ExternalEndpoint{ee},
		Maintenance:       &maintenance.Config{},
	}
	numberOfResults := func() int {
		status, err := store.Get().GetEndpointStatusByKey(ee.Key(), paging.NewEndpointStatusParams().WithResults(1, 10))
		if err != nil {
			return 0
		}
		return len(status.Results)
	}
	_ = store.Get().PauseEndpoint(ee.Key(), time.Now())
	executeExternalEndpointHeartbeat(ee, cfg, nil)
	if numberOfResults() != 0 || ee.NumberOfFailuresInARow != 0 {
		t.Error("expected missed heartbeat not to be recorded while paused")
	}
	// Right after resuming, the heartbeat interval must start over
	if wasPaused, err := ResumeEndpoint(ee.Key()); err != nil || !wasPaused {
		t.Fatalf("expected endpoint to have been paused, got wasPaused=%v and err=%v", wasPaused, err)
	}
	executeExternalEndpointHeartbeat(ee, cfg, nil)
	if numberOfResults() != 0 || ee.NumberOfFailuresInARow != 0 {
		t.Error("expected missed heartbeat not to be recorded right after resuming")
	}
	// Once the endpoint has been resumed for longer than the heartbeat interval, missed heartbeats count again
	lastResumeTimestamps.Store(ee.Key(), time.Now().Add(-2*time.Hour))
	executeExternalEndpointHeartbeat(ee, cfg, nil)
	if numberOfResults() != 1 || ee.NumberOfFailuresInARow != 1 {
		t.Errorf("expected missed heartbeat to be recorded, got %d results and %d failures in a row", numberOfResults(), ee.NumberOfFailuresInARow)
	}
}

func TestExecuteExternalEndpointHeartbeat_ResumingEndpointThatIsNotPaused(t *testing.T) {
	defer store.Get().Clear()
	ctx = context.Background()
	monitoringSemaphore = semaphore.NewWeighted(1)
	ee := &endpoint.ExternalEndpoint{
		Name:      "ext-not-paused",
		Group:     "g",
		Token:     "token",
		Heartbeat: heartbeat.Config{Interval: time.Hour},
	}
	defer lastResumeTimestamps.Delete(ee.Key())
	cfg := &config.Config{
		ControlAPI:        &controlapi.Config{Token: "secret"},
		Alerting:          &alerting.Config{},
		ExternalEndpoints: []*endpoint.ExternalEndpoint{ee},
		Maintenance:       &maintenance.Config{},
	}
	numberOfResults := func() int {
		status, err := store.Get().GetEndpointStatusByKey(ee.Key(), paging.NewEndpointStatusParams().WithResults(1, 10))
		if err != nil {
			return 0
		}
		return len(status.Results)
	}
	// Resuming an endpoint that is not paused does nothing, so it must not restart the heartbeat interval
	if wasPaused, err := ResumeEndpoint(ee.Key()); err != nil || wasPaused {
		t.Fatalf("expected endpoint not to have been paused, got wasPaused=%v and err=%v", wasPaused, err)
	}
	executeExternalEndpointHeartbeat(ee, cfg, nil)
	if numberOfResults() != 1 || ee.NumberOfFailuresInARow != 1 {
		t.Errorf("expected missed heartbeat to be recorded, got %d results and %d failures in a row", numberOfResults(), ee.NumberOfFailuresInARow)
	}
	if _, exists := lastResumeTimestamps.Load(ee.Key()); exists {
		t.Error("expected endpoint that was not paused not to be marked as resumed")
	}
	// Resuming an endpoint a second time must not move its resume timestamp either
	_ = store.Get().PauseEndpoint(ee.Key(), time.Now())
	if wasPaused, err := ResumeEndpoint(ee.Key()); err != nil || !wasPaused {
		t.Fatalf("expected endpoint to have been paused, got wasPaused=%v and err=%v", wasPaused, err)
	}
	resumedAt := time.Now().Add(-2 * time.Hour)
	lastResumeTimestamps.Store(ee.Key(), resumedAt)
	if wasPaused, err := ResumeEndpoint(ee.Key()); err != nil || wasPaused {
		t.Fatalf("expected endpoint not to have been paused anymore, got wasPaused=%v and err=%v", wasPaused, err)
	}
	if lastResumeTimestamp, _ := lastResumeTimestamps.Load(ee.Key()); !lastResumeTimestamp.(time.Time).Equal(resumedAt) {
		t.Error("expected resuming an endpoint that is no longer paused not to restart its heartbeat interval")
	}
}

func TestExecuteEndpoint_PausedWhileInFlight(t *testing.T) {
	defer store.Get().Clear()
	t.Setenv("MOCK_ALERT_PROVIDER", "true")
	ctx = context.Background()
	monitoringSemaphore = semaphore.NewWeighted(1)
	enabled := true
	ep := &endpoint.Endpoint{
		Name:       "in-flight",
		Group:      "g",
		Conditions: []endpoint.Condition{"[STATUS] == 200"},
		Alerts: []*alert.Alert{
			{Type: alert.TypeCustom, Enabled: &enabled, FailureThreshold: 1, SuccessThreshold: 1},
		},
	}
	var numberOfRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		numberOfRequests.Add(1)
		// The endpoint is paused while its check is in flight
		_ = store.Get().PauseEndpoint(ep.Key(), time.Now())
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	ep.URL = server.URL
	if err := ep.ValidateAndSetDefaults(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		ControlAPI: &controlapi.Config{Token: "secret"},
		Alerting: &alerting.Config{
			Custom: &custom.AlertProvider{DefaultConfig: custom.Config{URL: "https://example.org", Method: "GET"}},
		},
		Endpoints:   []*endpoint.Endpoint{ep},
		Maintenance: &maintenance.Config{},
	}
	executeEndpoint(ep, cfg, nil)
	if numberOfRequests.Load() != 1 {
		t.Fatalf("expected the endpoint to have been executed once, got %d requests", numberOfRequests.Load())
	}
	if _, err := store.Get().GetEndpointStatusByKey(ep.Key(), paging.NewEndpointStatusParams()); err == nil {
		t.Error("expected the result of the in-flight check to have been discarded")
	}
	verify(t, ep, 0, 0, false, "expected the alert not to be triggered by the discarded result")
}

func TestExecuteEndpoint_TriggeredAlertSurvivesPauseAndResume(t *testing.T) {
	defer store.Get().Clear()
	t.Setenv("MOCK_ALERT_PROVIDER", "true")
	ctx = context.Background()
	monitoringSemaphore = semaphore.NewWeighted(1)
	var statusCode atomic.Int32
	statusCode.Store(http.StatusInternalServerError)
	var numberOfRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		numberOfRequests.Add(1)
		w.WriteHeader(int(statusCode.Load()))
	}))
	defer server.Close()
	enabled := true
	ep := &endpoint.Endpoint{
		Name:       "triggered",
		Group:      "g",
		URL:        server.URL,
		Conditions: []endpoint.Condition{"[STATUS] == 200"},
		Alerts: []*alert.Alert{
			{Type: alert.TypeCustom, Enabled: &enabled, FailureThreshold: 2, SuccessThreshold: 2, SendOnResolved: &enabled},
		},
	}
	if err := ep.ValidateAndSetDefaults(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		ControlAPI: &controlapi.Config{Token: "secret"},
		Alerting: &alerting.Config{
			Custom: &custom.AlertProvider{DefaultConfig: custom.Config{URL: "https://example.org", Method: "GET"}},
		},
		Endpoints:   []*endpoint.Endpoint{ep},
		Maintenance: &maintenance.Config{},
	}
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 1, 0, false, "The alert shouldn't have triggered yet")
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 2, 0, true, "The alert should've triggered")
	// Pause; the endpoint recovers while paused, but nothing is evaluated, so the alert must stay triggered
	_ = store.Get().PauseEndpoint(ep.Key(), time.Now())
	statusCode.Store(http.StatusOK)
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 2, 0, true, "The alert should still be triggered while paused")
	if numberOfRequests.Load() != 2 {
		t.Errorf("expected paused endpoint not to be executed, got %d requests", numberOfRequests.Load())
	}
	// Resume; the alert must still be triggered and resolve normally once the success threshold is reached
	if wasPaused, err := ResumeEndpoint(ep.Key()); err != nil || !wasPaused {
		t.Fatalf("expected endpoint to have been paused, got wasPaused=%v and err=%v", wasPaused, err)
	}
	defer lastResumeTimestamps.Delete(ep.Key())
	verify(t, ep, 2, 0, true, "The alert should still be triggered right after resuming")
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 0, 1, true, "The alert should still be triggered (success threshold is 2)")
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 0, 2, false, "The alert should've been resolved")
}
