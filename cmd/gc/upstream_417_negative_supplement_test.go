package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gastownhall/gascity/internal/beads"
	"github.com/gastownhall/gascity/internal/config"
	"github.com/gastownhall/gascity/internal/runtime"
	"github.com/gastownhall/gascity/internal/session"
)

func TestUpstream417BaselineLiveClaimContinuity(t *testing.T) {
	old := beads.Bead{ID: "gw-old", Title: "done", Type: "task", Status: "closed", Assignee: "gc-1", Metadata: map[string]string{"gc.routed_to": "worker", "closed_at": rowAt(-time.Hour)}}
	held := beads.Bead{ID: "gw-held", Title: "claimed", Type: "task", Status: "in_progress", Assignee: "gc-1", Metadata: map[string]string{"gc.routed_to": "worker"}}
	row := poolRow("gc-1", "worker", 1, "active", "instance_token", "tok-1", "session_key", "k-1",
		"last_woke_at", rowAt(-2*time.Hour), "wake_mode", "fresh", "awake_started_at", rowAt(-2*time.Hour),
		session.CurrentBeadIDKey, "gw-old")
	next := beads.Bead{ID: "gw-new", Title: "work", Type: "task", Status: "open", Assignee: "gc-1", Metadata: map[string]string{"gc.routed_to": "worker"}}
	s := scripted(t, []string{"gc-1"}, row, old, next, held)
	s.cfg.Agents[0].WakeMode = "fresh"
	s.settle()
	s.advance(simPatrol)
	s.settle()
	s.settle()
	kills := func() int {
		s.sp.mu.Lock()
		defer s.sp.mu.Unlock()
		return len(s.sp.kills)
	}
	for range 8 {
		s.settle()
		s.advance(simPatrol)
	}
	deferred := false
	for _, r := range s.round {
		deferred = deferred || r.it.Reason == decideFreshCycle && r.res.Outcome == settledRefused && r.res.Cause == causeFreshCycleDefer
	}
	if !deferred || kills() != 0 || s.gc1()[session.CurrentBeadIDKey] != "gw-old" {
		t.Fatalf("deferred %t, kills %d, row %v; want the cycle deferred over the held claim, nothing stopped", deferred, kills(), s.gc1())
	}
	if err := s.legs[0].backing.Close("gw-held"); err != nil {
		t.Fatal(err)
	}
	for range 40 { // past the defer's backoff (10s doubling to 5m)
		s.settle()
		s.advance(simPatrol)
		if kills() > 0 {
			break
		}
	}
	for range 3 {
		s.settle()
	}
	if got := s.gc1(); kills() != 1 || got[session.CurrentBeadIDKey] != "gw-new" {
		t.Fatalf("kills %d, row %v; want one cycle onto gw-new after the claim closed", kills(), got)
	}
	s.noViolations(t)
}

func TestUpstream417BaselineSameWorkflowContinuity(t *testing.T) {
	env := newRestartRequestTestEnv(t)
	env.cfg = &config.City{
		Workspace:     config.Workspace{Name: "test-city"},
		Agents:        []config.Agent{{Name: "witness", StartCommand: "true", MaxActiveSessions: restartRequestTestIntPtr(1)}},
		NamedSessions: []config.NamedSession{{Template: "witness", Mode: "on_demand"}},
	}
	sessionName := config.NamedSessionRuntimeName(env.cfg.Workspace.Name, env.cfg.Workspace, "witness")
	env.desiredState[sessionName] = TemplateParams{
		Command:      "true",
		SessionName:  sessionName,
		TemplateName: "witness",
		ResolvedProvider: &config.ResolvedProvider{
			SessionIDFlag: "--session-id",
		},
	}

	sessionBead := env.createSessionBead(sessionName)
	env.setSessionMetadata(&sessionBead, map[string]string{
		namedSessionMetadataKey:      "true",
		namedSessionIdentityMetadata: "witness",
		namedSessionModeMetadata:     "on_demand",
		"template":                   "witness",
		"state":                      "active",
		"wake_mode":                  "fresh",
		"session_key":                "conversation-A",
	})
	if err := env.sp.Start(context.Background(), sessionName, runtime.Config{Command: "true"}); err != nil {
		t.Fatalf("start session: %v", err)
	}
	if err := env.sp.SetMeta(sessionName, "GC_SESSION_ID", sessionBead.ID); err != nil {
		t.Fatalf("SetMeta(GC_SESSION_ID): %v", err)
	}

	// Reconcile the first step before closing it so each version records its
	// own assignment metadata through the normal session store.
	env.store.(*beads.MemStore).HonorExplicitIDs = true
	step1, err := env.store.Create(beads.Bead{ID: "step-1", Title: "Plan", Type: "task", Assignee: "witness", Metadata: map[string]string{"gc.root_bead_id": "root-1", "gc.step_ref": "mol-x.plan"}})
	if err != nil {
		t.Fatal(err)
	}
	// Feed the store's readiness into the bridge just as the live caller does.
	// An open assignment without its readiness flag is deliberately ignored.
	reconcile := func(work ...beads.Bead) {
		t.Helper()
		ready, err := env.store.Ready()
		if err != nil {
			t.Fatal(err)
		}
		readyIDs := make(map[string]bool, len(ready))
		for _, bead := range ready {
			readyIDs[bead.ID] = true
		}
		readyFlags := make([]bool, len(work))
		for index, bead := range work {
			readyFlags[index] = readyIDs[bead.ID]
			if !readyFlags[index] {
				t.Fatalf("fixture work %s is not ready in the store", bead.ID)
			}
		}
		reconcileSessionBeadsAtPath(
			context.Background(), env.city, []beads.Bead{sessionBead}, env.desiredState,
			configuredSessionNames(env.cfg, "", env.store), env.cfg, env.sp, env.store,
			nil, work, nil, nil, env.dt, map[string]int{"witness": 1}, false, nil, "",
			nil, env.clk, env.rec, 0, 0, &env.stdout, &env.stderr,
			withAsyncDrainAckStopTracker(env.stops), withReadyAssignedFlags(readyFlags),
		)
	}
	reconcile(step1)
	sessionBead, err = env.store.Get(sessionBead.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !env.sp.IsRunning(sessionName) || sessionBead.Metadata[session.CurrentBeadIDKey] != step1.ID {
		t.Fatalf("first step did not anchor on the running session: %v", sessionBead.Metadata)
	}
	if _, err := env.store.CloseAll([]string{step1.ID}, map[string]string{"closed_at": env.clk.Now().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}

	// Both next steps are ready and assigned, with no live claim to defer a cycle.
	step2, err := env.store.Create(beads.Bead{ID: "step-2", Title: "Verify pre-flights", Type: "task", Assignee: "witness", Metadata: map[string]string{"gc.root_bead_id": "root-1", "gc.step_ref": "mol-x.preflight"}})
	if err != nil {
		t.Fatal(err)
	}
	step3, err := env.store.Create(beads.Bead{ID: "step-3", Title: "Implement", Type: "task", Assignee: "witness", Metadata: map[string]string{"gc.root_bead_id": "root-1", "gc.step_ref": "mol-x.implement"}})
	if err != nil {
		t.Fatal(err)
	}

	reconcile(step2, step3)

	if !env.sp.IsRunning(sessionName) {
		t.Fatal("session was cycled on a step transition within the same workflow")
	}
	got, err := env.store.Get(sessionBead.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Metadata[session.CurrentBeadIDKey] != "step-2" {
		t.Fatalf("%s = %q, want step-2 (re-anchored on the next step)", session.CurrentBeadIDKey, got.Metadata[session.CurrentBeadIDKey])
	}
	if got.Metadata["currently_processing_workflow_root"] != "root-1" {
		t.Fatalf("%s = %q, want root-1", "currently_processing_workflow_root", got.Metadata["currently_processing_workflow_root"])
	}
	if got.Metadata["session_key"] != "conversation-A" {
		t.Fatalf("session_key = %q, want conversation-A preserved", got.Metadata["session_key"])
	}
}

func TestUpstream417BaselineReportOnlyQueueCheck(t *testing.T) {
	cityDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cityDir, "city.toml"), []byte("[workspace]\nname = \"demo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GC_DOLT", "skip")
	cfg := &config.City{Workspace: config.Workspace{Name: "demo"}}
	old := doctorBeadStorePreflight
	doctorBeadStorePreflight = func(string, func(string) (beads.Store, error)) error { return nil }
	t.Cleanup(func() { doctorBeadStorePreflight = old })

	for _, check := range buildDoctorChecks(cityDir, cfg, nil, buildDoctorChecksOpts{
		SkipCityDoltCheck: true, SkipManagedDoltCheck: true,
	}) {
		if check.Name() == "unreachable-routed-work" {
			if check.CanFix() {
				t.Fatal("routed-work diagnostic permits writes")
			}
			return
		}
	}
	t.Fatal("report-only unreachable-routed-work check is absent")
}
