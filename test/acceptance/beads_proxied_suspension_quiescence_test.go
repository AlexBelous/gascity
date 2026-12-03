//go:build acceptance_a

// Suspension is quiescence: a suspended rig, and every scope of a suspended
// city, gets no bd call from gc at all — no cache scan, no order sweep, no
// health ping, no maintenance order — and its bd-owned proxy and Dolt child are
// stopped on suspend, the same `bd dolt stop` gc stop runs last. Measured
// through a BD_BIN shim that records every fork with the scope it targeted,
// over a window long enough for every periodic backstop to come round.
package acceptance_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/gastownhall/gascity/internal/clock"
	helpers "github.com/gastownhall/gascity/test/acceptance/helpers"
)

// realQuiescenceWindow is long enough for every periodic backstop that
// touches a scope on a running city (the 30s beads-health, the 1m
// order-tracking sweep, the controller's reconcile and demand passes) to come
// round several times.
const realQuiescenceWindow = 3 * time.Minute

// backstopSpeedup is the factor this test runs under: clock.BackstopSpeedupEnv
// parsed the way a test-hooks gc parses it, or 1 when unset. Bazel's PR
// targets set it (and run the testhooks-stamped gc); the nightly
// *_realtime_test targets leave it unset and run the real three minutes.
func backstopSpeedup() int {
	n, _, ok := clock.ParseBackstopSpeedup(os.Getenv(clock.BackstopSpeedupEnv))
	if !ok {
		return 1
	}
	return n
}

// quiescenceWindow is realQuiescenceWindow divided by backstopSpeedup. gc
// divides the backstop cadences that go through clock.Backstop (listed in
// clock.BackstopSpeedupEnv's doc) by the same factor, so each of those still
// comes round as many times inside the window. A cadence outside that list
// keeps its real period and comes round fewer times; the nightly
// *_realtime_test targets, which run the full window, cover it.
func quiescenceWindow() time.Duration { return realQuiescenceWindow / time.Duration(backstopSpeedup()) }

// forwardBackstopSpeedup hands this process's clock.BackstopSpeedupEnv, if
// any, to the gc processes env starts (the supervisor and its controller
// inherit it), so the window and gc's divided cadences shrink together. Those
// backstops come round as many times in the shortened window as in the real
// one only if gc really divided them, so with a factor above 1 it requires
// gc's active-hook notice: a gc without test hooks ignores the variable and
// fails the test here.
func forwardBackstopSpeedup(t *testing.T, env *helpers.Env) *helpers.Env {
	t.Helper()
	v, ok := os.LookupEnv(clock.BackstopSpeedupEnv)
	if !ok {
		return env.Without(clock.BackstopSpeedupEnv)
	}
	env = env.With(clock.BackstopSpeedupEnv, v)
	if backstopSpeedup() > 1 {
		_, stderr, _ := helpers.RunGCStreams(env, "", "version")
		if !strings.Contains(stderr, clock.BackstopActiveNotice) {
			t.Fatalf("%s=%s but gc did not report %q (a gc without test hooks ignores it, so its backstops would come round "+
				"fewer times in the shortened window); gc stderr:\n%s", clock.BackstopSpeedupEnv, v, clock.BackstopActiveNotice, stderr)
		}
	}
	return env
}

// minLiveCityCalls is the fewest bd calls the suspended-rig row expects its
// running, unsuspended city to get over the window. The backstops whose visits
// to the rig the row counts visit the city too; a city they left alone would
// make the rig's zero vacuous. beads-health alone comes round six times in
// realQuiescenceWindow, and as often in the divided window under a speedup.
const minLiveCityCalls = 3

// suspendDrainWait bounds how long a suspend takes to reach quiescence: the
// controller stops the suspended scope's sessions over its next ticks, then
// stops the scope's bd pair.
const suspendDrainWait = 3 * time.Minute

// scopeRecordingBD is a BD_BIN shim that records, per fork, the scope it
// targets (BEADS_DIR and the working directory), its argv, when it ran and
// the processes that called it, then execs the real bd.
type scopeRecordingBD struct {
	path      string
	logPath   string
	tracePath string
}

func newScopeRecordingBD(t *testing.T, realBD string) *scopeRecordingBD {
	t.Helper()
	dir := filepath.Join(helpers.TempDir(t), "scope-recording-bd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &scopeRecordingBD{path: filepath.Join(dir, "bd"), logPath: filepath.Join(dir, "calls.log"), tracePath: filepath.Join(dir, "stop-trace.log")}
	script := fmt.Sprintf(`#!/bin/sh
# The calling process chain (parent, grandparent, great-grandparent) names
# whatever made a call the row did not expect.
callers=""
pid=$PPID
for _ in 1 2 3; do
	case "$pid" in ''|0|1) break ;; esac
	callers="$callers [$(ps -o args= -p "$pid" 2>/dev/null | cut -c1-200)]"
	pid=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ')
done
record="ts=$(date +%%s) pid=$$ beads_dir=${BEADS_DIR:-} pwd=$(pwd) argv=$* callers=$callers"
printf '%%s\n' "$record" >>%s 2>/dev/null || true
real=%s
if [ "${1:-} ${2:-}" = "dolt stop" ]; then
	"$real" "$@"
	rc=$?
	if [ "$rc" -eq 0 ]; then
		printf '%%s\n' "completed_stop pid=$$ beads_dir=${BEADS_DIR:-} pwd=$(pwd)" >>%s
	fi
	exit "$rc"
fi
exec "$real" "$@"
`, shellQuoteArg(r.logPath), shellQuoteArg(realBD), shellQuoteArg(r.logPath))
	if err := os.WriteFile(r.path, []byte(script), 0o755); err != nil { //nolint:gosec // the shim must be executable
		t.Fatal(err)
	}
	return r
}

func shellQuoteArg(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// callsUnder returns the recorded calls that targeted a scope under root.
func (r *scopeRecordingBD) callsUnder(t *testing.T, root string) []string {
	t.Helper()
	data, err := os.ReadFile(r.logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var hits []string
	for _, line := range strings.Split(string(data), "\n") {
		// The callers only explain a call; the scope is what it targeted.
		target, _, _ := strings.Cut(line, " callers=")
		if line != "" && strings.Contains(target, root) {
			hits = append(hits, line)
		}
	}
	return hits
}

func recordingPID(line string) string {
	for _, field := range strings.Fields(line) {
		if value, ok := strings.CutPrefix(field, "pid="); ok {
			return value
		}
	}
	return ""
}

// waitForStopCompletion returns the byte position after a successful stop
// recorded after start. Calls after that position remain visible to the test.
func (r *scopeRecordingBD) waitForStopCompletion(t *testing.T, ctx context.Context, watcher *fsnotify.Watcher, root string, start int) int {
	t.Helper()
	for {
		// Reread before waiting, including the first pass after the subscription:
		// a completed stop cannot be lost between the trigger and this check.
		data, err := os.ReadFile(r.logPath)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if len(data) >= start {
			pos := start
			started := make(map[string]bool)
			for _, line := range strings.SplitAfter(string(data[start:]), "\n") {
				pos += len(line)
				target, _, _ := strings.Cut(line, " callers=")
				pid := recordingPID(target)
				if pid != "" && strings.HasSuffix(line, "\n") && strings.Contains(target, root) && strings.Contains(target, " argv=dolt stop") {
					started[pid] = true
				}
				if pid != "" && started[pid] && strings.HasSuffix(line, "\n") && strings.HasPrefix(line, "completed_stop ") && strings.Contains(line, root) {
					return pos
				}
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("no successful bd dolt stop completion for %s: %v", root, ctx.Err())
		case _, ok := <-watcher.Events:
			if !ok {
				t.Fatal("stop completion watcher closed")
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				t.Fatal("stop completion watcher error channel closed")
			}
			t.Fatalf("stop completion watcher: %v", err)
		}
	}
}

func (r *scopeRecordingBD) callsUnderAfter(t *testing.T, root string, offset int) []string {
	t.Helper()
	data, err := os.ReadFile(r.logPath)
	if err != nil {
		t.Fatal(err)
	}
	if offset > len(data) {
		t.Fatal("recording log shrank after stop completion")
	}
	var hits []string
	for _, line := range strings.Split(string(data[offset:]), "\n") {
		target, _, _ := strings.Cut(line, " callers=")
		if line != "" && strings.Contains(target, root) {
			hits = append(hits, line)
		}
	}
	return hits
}

// invocationsUnderAfter excludes completion records, which are not bd calls;
// every invocation, including a new dolt stop, remains visible.
func (r *scopeRecordingBD) invocationsUnderAfter(t *testing.T, root string, offset int) []string {
	t.Helper()
	var calls []string
	for _, line := range r.callsUnderAfter(t, root, offset) {
		if !strings.HasPrefix(line, "completed_stop ") {
			calls = append(calls, line)
		}
	}
	return calls
}

func TestSuspendedCityStopCompletionBoundary(t *testing.T) {
	dir := t.TempDir()
	r := &scopeRecordingBD{logPath: filepath.Join(dir, "calls.log")}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watcher.Close() }()
	if err := watcher.Add(dir); err != nil {
		t.Fatal(err)
	}
	// A completion written after the old reset was counted as a call.
	oldMarker := "completed_stop pid=3 beads_dir=/city/.beads pwd=/city\n"
	if err := os.WriteFile(r.logPath, []byte(oldMarker), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(r.callsUnder(t, "/city")) != 1 {
		t.Fatal("old reset-based check did not reproduce the marker-only failure")
	}
	log := "ts=1 pid=1 beads_dir=/city/.beads pwd=/city argv=dolt stop callers=\n" +
		"ts=1 pid=2 beads_dir=/rig/.beads pwd=/rig argv=dolt stop callers=\n" +
		"completed_stop pid=99 beads_dir=/city/.beads pwd=/city\n" +
		"completed_stop pid=1 beads_dir=/city/.beads pwd=/city\n" +
		"completed_stop pid=2 beads_dir=/rig/.beads pwd=/rig\n" + oldMarker
	if err := os.WriteFile(r.logPath, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cityAck := r.waitForStopCompletion(t, ctx, watcher, "/city", 0)
	rigAck := r.waitForStopCompletion(t, ctx, watcher, "/rig", 0)
	cityCompletion := "completed_stop pid=1 beads_dir=/city/.beads pwd=/city\n"
	if want := strings.Index(log, cityCompletion) + len(cityCompletion); cityAck != want {
		t.Fatalf("city acknowledgement = %d, want matched stop completion at %d", cityAck, want)
	}
	if got := r.invocationsUnderAfter(t, "/city", cityAck); len(got) != 0 {
		t.Fatalf("completion records counted as calls: %v", got)
	}
	if got := r.invocationsUnderAfter(t, "/rig", rigAck); len(got) != 0 {
		t.Fatalf("unexpected rig calls: %v", got)
	}
	f, err := os.OpenFile(r.logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("ts=2 pid=4 beads_dir=/city/.beads pwd=/city argv=dolt stop callers=\n" +
		"ts=2 pid=5 beads_dir=/rig/.beads pwd=/rig argv=dolt stop callers=\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := r.invocationsUnderAfter(t, "/city", cityAck); len(got) != 1 || !strings.Contains(got[0], "argv=dolt stop") {
		t.Fatalf("genuine late stop was not retained: %v", got)
	}
	if got := r.invocationsUnderAfter(t, "/rig", rigAck); len(got) != 1 || !strings.Contains(got[0], "argv=dolt stop") {
		t.Fatalf("genuine late rig stop was not retained: %v", got)
	}
}

// runEveryCityOrder runs each city-level order once with `gc order run`, all
// at once (one after another they took half a minute), and returns their
// names. A failing order fails the test: an order that stopped short never
// reached the scopes it would touch, so the caller's assertion on which scopes
// the orders touched would pass without measuring it.
func runEveryCityOrder(t *testing.T, city *helpers.City) []string {
	t.Helper()
	out, err := city.GCStdout("order", "list", "--json")
	if err != nil {
		t.Fatalf("gc order list --json: %v\n%s", err, out)
	}
	var list struct {
		Orders []struct {
			Name string `json:"name"`
			Rig  string `json:"rig"`
		} `json:"orders"`
	}
	lastJSONLine(t, out, &list)
	var ran []string
	var wg sync.WaitGroup
	for _, order := range list.Orders {
		if order.Rig != "" {
			continue
		}
		ran = append(ran, order.Name)
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			if out, err := city.GC("order", "run", name); err != nil {
				t.Errorf("gc order run %s: %v\n%s", name, err, out)
			}
		}(order.Name)
	}
	wg.Wait()
	if len(ran) == 0 {
		t.Fatal("the city has no city-level orders to run")
	}
	return ran
}

// quiescenceCity is a running city with one rig, both bd-owned proxied
// scopes with their pairs up, whose bd forks go through a scopeRecordingBD.
type quiescenceCity struct {
	city    *helpers.City
	rigDir  string
	rigName string
	shim    *scopeRecordingBD
}

// newQuiescenceCity starts the city each suspension row measures. Each row
// gets its own: the two quiescence windows are minutes of waiting each, and
// as independent top-level tests the sharded Bazel lane runs them at once.
func newQuiescenceCity(t *testing.T) *quiescenceCity {
	t.Helper()
	// Multi-minute quiescence windows over a running city: not Tier A smoke
	// material. Bazel's acceptance lane sets the switch and runs each row as
	// a target of its own.
	helpers.RequireTopologyMatrix(t)
	bdPath, doltPath := requireProxiedTooling(t)
	env, wrappedBD := proxiedEnvWithBD(t, bdPath, doltPath)
	shim := newScopeRecordingBD(t, wrappedBD)
	env = forwardBackstopSpeedup(t, env.With("BD_BIN", shim.path))
	// The orders the rows run, and the controller's, call bare `gc` through
	// PATH: unless that gc is the binary under test, they never start or run
	// another gc, and a row measures nothing or the wrong binary.
	if err := helpers.VerifyPathGC(env); err != nil {
		t.Fatal(err)
	}

	rigDir := createGitRig(t)
	env = env.With("GC_TEST_RIG_STOP_TRACE", shim.tracePath).With("GC_TEST_RIG_STOP_ROOT", rigDir)
	city := helpers.NewCity(t, env)
	cityRoot := city.Dir
	t.Cleanup(func() {
		// The city's own cleanups (helpers.City) have stopped it by now, so
		// only a pair still running calls for a further gc stop.
		stopIfPairsRemain(t, env, cityRoot, rigDir)
		helpers.RunGC(env, "", "supervisor", "stop", "--wait") //nolint:errcheck // best effort
		for _, root := range []string{cityRoot, rigDir} {
			if leaked := waitForNoDoltProcesses(t, root, 20*time.Second); len(leaked) > 0 {
				t.Errorf("%d processes under %s outlived the test", len(leaked), root)
			}
		}
	})
	city.Init("claude")
	city.RigAdd(rigDir, "")
	const rigName = "testrig"
	if len(doltProcessesUnder(t, rigDir)) == 0 {
		if out, err := city.GC("bd", "--rig", rigName, "list", "--json"); err != nil {
			t.Fatalf("gc bd --rig %s list: %v\n%s", rigName, err, out)
		}
	}
	return &quiescenceCity{city: city, rigDir: rigDir, rigName: rigName, shim: shim}
}

func TestProxiedSuspensionIsQuiescenceSuspendedRig(t *testing.T) {
	q := newQuiescenceCity(t)
	city, rigDir, rigName, shim := q.city, q.rigDir, q.rigName, q.shim
	if running := doltProcessesUnder(t, rigDir); len(running) == 0 {
		t.Fatal("rig pair was not live before suspension")
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatalf("create stop completion watcher: %v", err)
	}
	defer func() { _ = watcher.Close() }()
	if err := watcher.Add(filepath.Dir(shim.logPath)); err != nil {
		t.Fatalf("watch stop completion: %v", err)
	}
	before, err := os.ReadFile(shim.logPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}

	if out, err := city.GC("rig", "suspend", rigName); err != nil {
		t.Fatalf("gc rig suspend: %v\n%s", err, out)
	}
	drainDeadline := time.Now().Add(suspendDrainWait)
	drainCtx, cancel := context.WithDeadline(context.Background(), drainDeadline)
	defer cancel()
	ack := shim.waitForStopCompletion(t, drainCtx, watcher, rigDir, len(before))
	t.Logf("stop completion boundary: %s", time.Now().UTC().Format(time.RFC3339Nano))
	if leaked := waitForNoDoltProcesses(t, rigDir, time.Until(drainDeadline)); len(leaked) > 0 {
		t.Fatalf("the suspended rig has %d processes still running", len(leaked))
	}
	start := time.Now()
	// Every city-level order once, so no order's cadence can hide a
	// visit to the suspended rig behind the window.
	ran := runEveryCityOrder(t, city)
	t.Logf("ran %d city-level orders from %s to %s", len(ran), start.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
	window := quiescenceWindow()
	t.Logf("quiescence window %s (backstop speedup %d)", window, backstopSpeedup())
	// The window starts once the orders are done, so the periodic backstops
	// get all of it.
	cityCallsBefore := len(shim.callsUnder(t, city.Dir))
	t.Logf("quiescence window starts: %s", time.Now().UTC().Format(time.RFC3339Nano))
	time.Sleep(window)
	t.Logf("quiescence window ends: %s", time.Now().UTC().Format(time.RFC3339Nano))
	// The city itself is not suspended, so its controller keeps touching it
	// through the window: a city that went quiet would make the rig's zero
	// below vacuous.
	if n := len(shim.callsUnder(t, city.Dir)) - cityCallsBefore; n < minLiveCityCalls {
		t.Fatalf("gc touched the running city %d time(s) in the %s window, want at least %d: its periodic backstops did not run", n, window, minLiveCityCalls)
	} else {
		t.Logf("gc touched the running city %d time(s) in the %s window", n, window)
	}
	if calls := shim.callsUnderAfter(t, rigDir, ack); len(calls) > 0 {
		// Do not print calls: they contain arguments and process command lines.
		data, err := os.ReadFile(shim.tracePath)
		if err != nil {
			t.Logf("stop chronology unavailable: %v", err)
		} else {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			const maxStopRecords = 30
			if len(lines) > maxStopRecords {
				lines = append(lines[:maxStopRecords-1], lines[len(lines)-1])
				t.Logf("stop chronology truncated to %d records", maxStopRecords)
			}
			t.Logf("rig stop chronology:\n%s", strings.Join(lines, "\n"))
		}
		t.Fatalf("gc touched the suspended rig %d time(s) in %s after stop completion", len(calls), time.Since(start).Round(time.Second))
	}
	if started := doltProcessesUnder(t, rigDir); len(started) > 0 {
		t.Fatalf("the suspended rig has %d processes after stopping", len(started))
	}
	if out, err := city.GC("rig", "resume", rigName); err != nil {
		t.Fatalf("gc rig resume: %v\n%s", err, out)
	}
	if out, err := city.GC("bd", "--rig", rigName, "list", "--json"); err != nil {
		t.Fatalf("gc bd --rig %s list after resume: %v\n%s", rigName, err, out)
	}
}

func TestProxiedSuspensionIsQuiescenceSuspendedCity(t *testing.T) {
	q := newQuiescenceCity(t)
	city, rigDir, shim := q.city, q.rigDir, q.shim
	cityRoot := city.Dir
	for _, root := range []string{cityRoot, rigDir} {
		if len(doltProcessesUnder(t, root)) == 0 {
			t.Fatalf("pair under %s was not live before suspension", root)
		}
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatalf("create stop completion watcher: %v", err)
	}
	defer func() { _ = watcher.Close() }()
	if err := watcher.Add(filepath.Dir(shim.logPath)); err != nil {
		t.Fatalf("watch stop completion: %v", err)
	}
	before, err := os.ReadFile(shim.logPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}

	if out, err := city.GC("suspend"); err != nil {
		t.Fatalf("gc suspend: %v\n%s", err, out)
	}
	// The controller stops the city's sessions first and only then the
	// pairs, so this waits for the whole drain.
	drainDeadline := time.Now().Add(suspendDrainWait)
	drainCtx, cancel := context.WithDeadline(context.Background(), drainDeadline)
	defer cancel()
	acks := make(map[string]int)
	for _, root := range []string{cityRoot, rigDir} {
		acks[root] = shim.waitForStopCompletion(t, drainCtx, watcher, root, len(before))
	}
	for _, root := range []string{cityRoot, rigDir} {
		if leaked := waitForNoDoltProcesses(t, root, time.Until(drainDeadline)); len(leaked) > 0 {
			t.Fatalf("a suspended city has %d processes still running under %s", len(leaked), root)
		}
	}
	window := quiescenceWindow()
	t.Logf("quiescence window %s (backstop speedup %d)", window, backstopSpeedup())
	time.Sleep(window)
	for _, root := range []string{cityRoot, rigDir} {
		if calls := shim.invocationsUnderAfter(t, root, acks[root]); len(calls) > 0 {
			t.Errorf("gc touched %s %d time(s) in %s while the city was suspended", root, len(calls), window)
		}
		if started := doltProcessesUnder(t, root); len(started) > 0 {
			t.Errorf("%d processes under %s came back while the city was suspended", len(started), root)
		}
	}
	if out, err := city.GC("resume"); err != nil {
		t.Fatalf("gc resume: %v\n%s", err, out)
	}
	if out, err := city.GC("bd", "list", "--json"); err != nil {
		t.Fatalf("gc bd list after resume: %v\n%s", err, out)
	}
}
