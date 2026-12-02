package watchdog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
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

// alertRecorder is an HTTP server used as the URL of a custom alert provider, recording every alert sent to it
type alertRecorder struct {
	server *httptest.Server
	mutex  sync.Mutex
	states []string
}

func newAlertRecorder(t *testing.T) *alertRecorder {
	recorder := &alertRecorder{}
	recorder.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder.mutex.Lock()
		recorder.states = append(recorder.states, r.URL.Query().Get("state"))
		recorder.mutex.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(recorder.server.Close)
	return recorder
}

func (recorder *alertRecorder) provider() *custom.AlertProvider {
	return &custom.AlertProvider{DefaultConfig: custom.Config{URL: recorder.server.URL + "?state=[ALERT_TRIGGERED_OR_RESOLVED]", Method: "GET"}}
}

func (recorder *alertRecorder) sent() []string {
	recorder.mutex.Lock()
	defer recorder.mutex.Unlock()
	return append([]string(nil), recorder.states...)
}

func (recorder *alertRecorder) expect(t *testing.T, expected ...string) {
	t.Helper()
	sent := recorder.sent()
	if len(sent) != len(expected) {
		t.Fatalf("expected alerts %v to have been sent, got %v", expected, sent)
	}
	for i := range expected {
		if sent[i] != expected[i] {
			t.Fatalf("expected alerts %v to have been sent, got %v", expected, sent)
		}
	}
}

// newMuteTestEndpoint returns an endpoint whose health is controlled by the returned status code, along with a
// configuration in which its alerts are sent to the returned recorder
func newMuteTestEndpoint(t *testing.T, name string) (*endpoint.Endpoint, *config.Config, *atomic.Int32, *alertRecorder) {
	t.Setenv("MOCK_ALERT_PROVIDER", "false")
	ctx = context.Background()
	monitoringSemaphore = semaphore.NewWeighted(1)
	var statusCode atomic.Int32
	statusCode.Store(http.StatusInternalServerError)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(statusCode.Load()))
	}))
	t.Cleanup(server.Close)
	recorder := newAlertRecorder(t)
	enabled := true
	ep := &endpoint.Endpoint{
		Name:       name,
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
		ControlAPI:  &controlapi.Config{Token: "secret"},
		Alerting:    &alerting.Config{Custom: recorder.provider()},
		Endpoints:   []*endpoint.Endpoint{ep},
		Maintenance: &maintenance.Config{},
	}
	t.Cleanup(func() {
		UnmuteEndpoint(ep.Key())
		store.Get().Clear()
	})
	return ep, cfg, &statusCode, recorder
}

func numberOfStoredResults(t *testing.T, key string) int {
	status, err := store.Get().GetEndpointStatusByKey(key, paging.NewEndpointStatusParams().WithResults(1, 100))
	if err != nil {
		return 0
	}
	return len(status.Results)
}

func TestMuteEndpoint_Idempotent(t *testing.T) {
	defer UnmuteEndpoint("g_idempotent")
	mutedAt := time.Now().Add(-time.Minute)
	if actual := MuteEndpoint("g_idempotent", mutedAt); !actual.Equal(mutedAt) {
		t.Errorf("expected muted at %s, got %s", mutedAt, actual)
	}
	if actual := MuteEndpoint("g_idempotent", time.Now()); !actual.Equal(mutedAt) {
		t.Errorf("expected muting twice to keep the original mute time %s, got %s", mutedAt, actual)
	}
	if !IsEndpointMuted("g_idempotent") {
		t.Error("expected endpoint to be muted")
	}
	if _, muted := GetMutedEndpoints()["g_idempotent"]; !muted {
		t.Error("expected endpoint to be listed as muted")
	}
	if !UnmuteEndpoint("g_idempotent") {
		t.Error("expected endpoint to have been muted")
	}
	if UnmuteEndpoint("g_idempotent") {
		t.Error("expected unmuting twice to report that the endpoint was not muted")
	}
	if IsEndpointMuted("g_idempotent") {
		t.Error("expected endpoint not to be muted")
	}
}

func TestExecuteEndpoint_MuteSuppressesTrigger(t *testing.T) {
	ep, cfg, _, recorder := newMuteTestEndpoint(t, "mute-trigger")
	MuteEndpoint(ep.Key(), time.Now())
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	// The endpoint keeps being evaluated and its results stored, and its counters keep working
	verify(t, ep, 3, 0, false, "The alert must not be triggered while muted")
	if n := numberOfStoredResults(t, ep.Key()); n != 3 {
		t.Errorf("expected 3 results to be stored while muted, got %d", n)
	}
	recorder.expect(t)
	// Unmute while still failing: the alert triggers on the next result
	if !UnmuteEndpoint(ep.Key()) {
		t.Fatal("expected endpoint to have been muted")
	}
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 4, 0, true, "The alert should've triggered on the first result after unmuting")
	recorder.expect(t, "TRIGGERED")
}

func TestExecuteEndpoint_MuteSuppressesResolve(t *testing.T) {
	ep, cfg, statusCode, recorder := newMuteTestEndpoint(t, "mute-resolve")
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 2, 0, true, "The alert should've triggered")
	recorder.expect(t, "TRIGGERED")
	// Mute; the endpoint recovers while muted, which must neither resolve the alert nor send anything
	MuteEndpoint(ep.Key(), time.Now())
	statusCode.Store(http.StatusOK)
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 0, 3, true, "The alert must stay triggered while muted")
	recorder.expect(t, "TRIGGERED")
	// Unmute after recovery: the next successful result resolves the alert
	UnmuteEndpoint(ep.Key())
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 0, 4, false, "The alert should've been resolved on the first result after unmuting")
	recorder.expect(t, "TRIGGERED", "RESOLVED")
}

func TestExecuteEndpoint_MuteSuppressesReminders(t *testing.T) {
	ep, cfg, _, recorder := newMuteTestEndpoint(t, "mute-reminder")
	ep.Alerts[0].MinimumReminderInterval = time.Millisecond
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	recorder.expect(t, "TRIGGERED")
	MuteEndpoint(ep.Key(), time.Now())
	time.Sleep(5 * time.Millisecond)
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 4, 0, true, "The alert must stay triggered while muted")
	recorder.expect(t, "TRIGGERED")
}

func TestExecuteEndpoint_MutedAndPaused(t *testing.T) {
	ep, cfg, _, recorder := newMuteTestEndpoint(t, "mute-pause")
	MuteEndpoint(ep.Key(), time.Now())
	_ = store.Get().PauseEndpoint(ep.Key(), time.Now())
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 0, 0, false, "A paused endpoint must not be evaluated, even if muted")
	// Resuming does not unmute
	if _, err := store.Get().ResumeEndpoint(ep.Key()); err != nil {
		t.Fatal(err)
	}
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 2, 0, false, "A resumed endpoint that is still muted must be evaluated without alerting")
	recorder.expect(t)
	// Unmuting does not resume
	_ = store.Get().PauseEndpoint(ep.Key(), time.Now())
	UnmuteEndpoint(ep.Key())
	if paused, _ := store.Get().IsEndpointPaused(ep.Key()); !paused {
		t.Error("expected unmuting not to resume the endpoint")
	}
}

func TestExecuteExternalEndpointHeartbeat_Muted(t *testing.T) {
	defer store.Get().Clear()
	t.Setenv("MOCK_ALERT_PROVIDER", "false")
	ctx = context.Background()
	monitoringSemaphore = semaphore.NewWeighted(1)
	recorder := newAlertRecorder(t)
	ee := &endpoint.ExternalEndpoint{
		Name:      "ext-muted",
		Group:     "g",
		Token:     "token",
		Heartbeat: heartbeat.Config{Interval: time.Hour},
		Alerts: []*alert.Alert{
			{Type: alert.TypeCustom, FailureThreshold: 1, SuccessThreshold: 1},
		},
	}
	defer UnmuteEndpoint(ee.Key())
	cfg := &config.Config{
		ControlAPI:        &controlapi.Config{Token: "secret"},
		Alerting:          &alerting.Config{Custom: recorder.provider()},
		ExternalEndpoints: []*endpoint.ExternalEndpoint{ee},
		Maintenance:       &maintenance.Config{},
	}
	MuteEndpoint(ee.Key(), time.Now())
	executeExternalEndpointHeartbeat(ee, cfg, nil)
	if n := numberOfStoredResults(t, ee.Key()); n != 1 || ee.NumberOfFailuresInARow != 1 {
		t.Errorf("expected missed heartbeat to be recorded while muted, got %d results and %d failures in a row", n, ee.NumberOfFailuresInARow)
	}
	if ee.Alerts[0].Triggered {
		t.Error("expected alert not to be triggered while muted")
	}
	recorder.expect(t)
	UnmuteEndpoint(ee.Key())
	// Simulate the passing of another heartbeat interval: the missed heartbeat recorded above is the newest result
	store.Get().Clear()
	executeExternalEndpointHeartbeat(ee, cfg, nil)
	if !ee.Alerts[0].Triggered || ee.NumberOfFailuresInARow != 2 {
		t.Errorf("expected alert to be triggered after unmuting, got triggered=%v and %d failures in a row", ee.Alerts[0].Triggered, ee.NumberOfFailuresInARow)
	}
	recorder.expect(t, "TRIGGERED")
}

func TestPruneMutedEndpoints(t *testing.T) {
	defer UnmuteEndpoint("g_kept")
	defer UnmuteEndpoint("g_ext-kept")
	defer UnmuteEndpoint("g_removed")
	cfg := &config.Config{
		ControlAPI:        &controlapi.Config{Token: "secret"},
		Endpoints:         []*endpoint.Endpoint{{Name: "kept", Group: "g"}},
		ExternalEndpoints: []*endpoint.ExternalEndpoint{{Name: "ext-kept", Group: "g"}},
	}
	for _, key := range []string{"g_kept", "g_ext-kept", "g_removed"} {
		MuteEndpoint(key, time.Now())
	}
	pruneMutedEndpoints(cfg)
	if !IsEndpointMuted("g_kept") || !IsEndpointMuted("g_ext-kept") {
		t.Error("expected configured endpoints to stay muted")
	}
	if IsEndpointMuted("g_removed") {
		t.Error("expected endpoint removed from the configuration to be unmuted")
	}
	// Without the control API, nothing can stay muted
	cfg.ControlAPI = nil
	pruneMutedEndpoints(cfg)
	if len(GetMutedEndpoints()) != 0 {
		t.Errorf("expected no muted endpoints without the control API, got %v", GetMutedEndpoints())
	}
}

func TestExecuteEndpoint_UnmuteWithFailureReset(t *testing.T) {
	ep, cfg, _, recorder := newMuteTestEndpoint(t, "mute-reset")
	MuteEndpoint(ep.Key(), time.Now())
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 3, 0, false, "The alert must not be triggered while muted")
	if !UnmuteEndpointAndResetFailures(ep.Key()) {
		t.Fatal("expected endpoint to have been muted")
	}
	if IsEndpointMuted(ep.Key()) {
		t.Fatal("expected endpoint to be unmuted")
	}
	// The failure threshold (2) must be reached again with new failures
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 1, 0, false, "The alert must not trigger on the first failure after unmuting with a failure reset")
	recorder.expect(t)
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 2, 0, true, "The alert should've triggered once the failure threshold was reached again")
	recorder.expect(t, "TRIGGERED")
}

func TestExecuteEndpoint_UnmuteWithFailureResetKeepsTriggeredAlert(t *testing.T) {
	ep, cfg, statusCode, recorder := newMuteTestEndpoint(t, "mute-reset-triggered")
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 2, 0, true, "The alert should've triggered")
	MuteEndpoint(ep.Key(), time.Now())
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 3, 0, true, "The alert must stay triggered while muted")
	// The alert is triggered, so the failure counter must not be reset
	if !UnmuteEndpointAndResetFailures(ep.Key()) {
		t.Fatal("expected endpoint to have been muted")
	}
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 4, 0, true, "The failure counter of an endpoint with a triggered alert must not be reset")
	recorder.expect(t, "TRIGGERED")
	// Resolve semantics are unchanged: recover while muted, then unmute with a failure reset
	MuteEndpoint(ep.Key(), time.Now())
	statusCode.Store(http.StatusOK)
	executeEndpoint(ep, cfg, nil)
	UnmuteEndpointAndResetFailures(ep.Key())
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 0, 2, false, "The alert should've been resolved on the first result after unmuting")
	recorder.expect(t, "TRIGGERED", "RESOLVED")
}

func TestExecuteEndpoint_UnmuteWithFailureResetWhenNotMuted(t *testing.T) {
	ep, cfg, _, recorder := newMuteTestEndpoint(t, "mute-reset-not-muted")
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 1, 0, false, "")
	// Unmuting an endpoint that is not muted must not reset its failure counter, even when requested
	if UnmuteEndpointAndResetFailures(ep.Key()) {
		t.Fatal("expected endpoint not to have been muted")
	}
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 2, 0, true, "The alert should've triggered as if unmute had not been called")
	recorder.expect(t, "TRIGGERED")
}

func TestExecuteEndpoint_MutingAgainCancelsFailureReset(t *testing.T) {
	ep, cfg, _, recorder := newMuteTestEndpoint(t, "mute-reset-cancelled")
	MuteEndpoint(ep.Key(), time.Now())
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	UnmuteEndpointAndResetFailures(ep.Key())
	// Muted again before the next result: the reset no longer applies and the counters keep counting
	MuteEndpoint(ep.Key(), time.Now())
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 3, 0, false, "")
	UnmuteEndpoint(ep.Key())
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 4, 0, true, "The alert should've triggered on the first result after unmuting without a failure reset")
	recorder.expect(t, "TRIGGERED")
}

func TestExecuteEndpoint_UnmuteWithFailureResetConcurrently(t *testing.T) {
	ep, cfg, _, recorder := newMuteTestEndpoint(t, "mute-reset-race")
	// The threshold cannot be reached while racing
	ep.Alerts[0].FailureThreshold = 1_000_000
	MuteEndpoint(ep.Key(), time.Now())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			executeEndpoint(ep, cfg, nil)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			MuteEndpoint(ep.Key(), time.Now())
			if i%2 == 0 {
				UnmuteEndpointAndResetFailures(ep.Key())
			} else {
				UnmuteEndpoint(ep.Key())
			}
			_ = GetMutedEndpoints()
		}
	}()
	wg.Wait()
	recorder.expect(t)
	// Once the race is over, the reset must behave deterministically
	ep.Alerts[0].FailureThreshold = 3
	MuteEndpoint(ep.Key(), time.Now())
	executeEndpoint(ep, cfg, nil)
	if !UnmuteEndpointAndResetFailures(ep.Key()) {
		t.Fatal("expected endpoint to have been muted")
	}
	executeEndpoint(ep, cfg, nil)
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 2, 0, false, "The alert must not trigger before the failure threshold is reached again")
	recorder.expect(t)
	executeEndpoint(ep, cfg, nil)
	verify(t, ep, 3, 0, true, "The alert should've triggered")
	recorder.expect(t, "TRIGGERED")
}
