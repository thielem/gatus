package watchdog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TwiN/gatus/v5/alerting"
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
	_ = store.Get().ResumeEndpoint(ep.Key())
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
	_ = store.Get().ResumeEndpoint(ee.Key())
	MarkEndpointAsResumed(ee.Key())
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
