//go:build integration && linux

package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gastownhall/gascity/internal/pidutil"
	"github.com/gastownhall/gascity/internal/runtime"
	"github.com/gastownhall/gascity/internal/runtime/proctable"
)

// waitFixtureStopped observes only the processes captured before termination.
// A reused PID is not the fixture process; an unreadable live PID stays live.
func waitFixtureStopped(identities map[int]string, grace time.Duration) error {
	timer := time.NewTimer(grace)
	defer timer.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		live := 0
		for pid, identity := range identities {
			if pidutil.AliveWithStartTime(pid, identity) {
				live = pid
				break
			}
		}
		if live == 0 {
			return nil
		}
		select {
		case <-timer.C:
			return fmt.Errorf("fixture PID %d still runnable after %s", live, grace)
		case <-ticker.C:
		}
	}
}

func TestWaitFixtureStoppedRejectsLiveProcess(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	identity, err := proctable.ProcessIdentity(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := waitFixtureStopped(map[int]string{cmd.Process.Pid: identity}, 50*time.Millisecond); err == nil {
		t.Fatal("wait accepted a still-running fixture process")
	}
	if err := waitFixtureStopped(map[int]string{cmd.Process.Pid: identity + "-reused"}, 0); err != nil {
		t.Fatalf("different identity must not hold the fixture open: %v", err)
	}
}

// captureFixtureIdentities records the root and children immediately after
// enumeration. A child already gone is complete; other read failures are not.
func captureFixtureIdentities(pids []int, read func(int) (string, error)) (map[int]string, error) {
	identities := make(map[int]string, len(pids))
	for i, pid := range pids {
		identity, err := read(pid)
		if i > 0 && errors.Is(err, proctable.ErrProcessGone) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("capture fixture PID %d identity: %w", pid, err)
		}
		if identity == "" {
			return nil, fmt.Errorf("empty identity for fixture PID %d", pid)
		}
		identities[pid] = identity
	}
	return identities, nil
}

func TestCaptureFixtureIdentitiesHandlesExitedChild(t *testing.T) {
	read := func(pid int) (string, error) {
		switch pid {
		case 1:
			return "root", nil
		case 2:
			return "", proctable.ErrProcessGone
		default:
			return "", os.ErrPermission
		}
	}
	got, err := captureFixtureIdentities([]int{1, 2}, read)
	if err != nil || len(got) != 1 || got[1] != "root" {
		t.Fatalf("capture = %v, %v", got, err)
	}
	if _, err := captureFixtureIdentities([]int{1, 3}, read); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("permission error = %v", err)
	}
	if _, err := captureFixtureIdentities([]int{2}, read); !errors.Is(err, proctable.ErrProcessGone) {
		t.Fatalf("missing root error = %v", err)
	}
}

// childPIDs returns pid's direct children from procfs.
func childPIDs(t *testing.T, pid int) []int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "task", strconv.Itoa(pid), "children"))
	if err != nil {
		t.Fatalf("read children of %d: %v", pid, err)
	}
	var out []int
	for _, field := range strings.Fields(string(data)) {
		child, err := strconv.Atoi(field)
		if err != nil {
			t.Fatalf("parse child pid %q: %v", field, err)
		}
		out = append(out, child)
	}
	return out
}

// TestACPOrphanReapedAfterProviderRestart runs the real fakeacp agent through
// the production (seam-backed) provider, drops the provider's in-process state
// and control-socket listener the way a supervisor death does, and proves a fresh provider on the same
// state directory reports the surviving runtime as an untracked orphan and
// terminates its whole process group.
func TestACPOrphanReapedAfterProviderRestart(t *testing.T) {
	var fixture acpConformanceFixture
	if err := prepareACPConformanceFixture(t, &fixture); err != nil {
		t.Fatal(err)
	}
	raw := NewProviderWithDir(fixture.dir, Config{})
	name := testName()
	sessionID := "sid-" + name
	city := t.TempDir()
	if err := seamBack(raw).Start(context.Background(), name, runtime.Config{
		Command: fixture.command,
		WorkDir: t.TempDir(),
		Env:     map[string]string{"GC_SESSION_ID": sessionID, "GC_CITY_PATH": city},
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = raw.Stop(name) })

	raw.mu.Lock()
	agentPID := raw.conns[name].cmd.Process.Pid
	raw.mu.Unlock()
	pids := append([]int{agentPID}, childPIDs(t, agentPID)...)
	identities, err := captureFixtureIdentities(pids, proctable.ProcessIdentity)
	if err != nil {
		t.Fatal(err)
	}

	var found []runtime.LiveRuntime
	scanSnapshot(t, func() { found = findOnly(t, seamBack(raw), sessionID) }, pids...)
	if len(found) != 1 || found[0].PID != agentPID || !found[0].IsTracked || found[0].City != city {
		t.Fatalf("live session found = %+v, want tracked root pid %d in city %s", found, agentPID, city)
	}

	simulateOwnerDeath(t, raw, name)
	restarted := NewSeamBackedWithDir(fixture.dir, Config{}).(runtime.ProcessTableScanner)
	scanSnapshot(t, func() { found = findOnly(t, restarted, sessionID) }, pids...)
	if len(found) != 1 || found[0].PID != agentPID || found[0].IsTracked {
		t.Fatalf("after restart found = %+v, want untracked root pid %d", found, agentPID)
	}
	target := found[0]
	if target.StartIdentity != identities[agentPID] {
		t.Fatalf("root identity changed: captured %s, scanned %s", identities[agentPID], target.StartIdentity)
	}
	if err := restarted.TerminateRuntime(target); err != nil {
		t.Fatalf("TerminateRuntime: %v", err)
	}
	if pidutil.AliveWithStartTime(agentPID, identities[agentPID]) {
		t.Fatalf("TerminateRuntime returned while root PID %d remains runnable", agentPID)
	}
	if err := waitFixtureStopped(identities, runtime.ManagedProcessReapGrace); err != nil {
		t.Fatalf("fixture process did not exit: %v", err)
	}
	scanSnapshot(t, func() { found = findOnly(t, restarted, sessionID) }, pids...)
	if len(found) != 0 {
		t.Fatalf("after terminate found = %+v, want the whole process group gone", found)
	}
}
