//go:build !windows

package git

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// installScriptGit puts a fake git first on PATH whose script is body.
func installScriptGit(t *testing.T, body string) {
	t.Helper()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// orphanWitness owns the PID file until its writer has finished.
type orphanWitness struct {
	path       string
	writerDone chan struct{}
	claimed    bool
}

func parseOrphanPID(data []byte) (int, error) {
	if len(data) == 0 || data[len(data)-1] != '\n' {
		return 0, io.ErrUnexpectedEOF
	}
	digits := data[:len(data)-1]
	if len(digits) == 0 {
		return 0, errors.New("empty pid")
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, errors.New("invalid pid")
		}
	}
	n, err := strconv.ParseInt(string(digits), 10, 32)
	if err != nil || n <= 0 {
		return 0, errors.New("invalid pid")
	}
	return int(n), nil
}

func TestParseOrphanPID(t *testing.T) {
	for _, tc := range []struct {
		input      string
		want       int
		incomplete bool
	}{
		{"123\n", 123, false},
		{"123", 0, true},
		{"", 0, true},
		{"0\n", 0, false},
		{"-1\n", 0, false},
		{"1x\n", 0, false},
		{"2147483648\n", 0, false},
	} {
		got, err := parseOrphanPID([]byte(tc.input))
		if got != tc.want || (tc.want > 0) != (err == nil) || (tc.incomplete && !errors.Is(err, io.ErrUnexpectedEOF)) {
			t.Errorf("parse %q = %d, %v", tc.input, got, err)
		}
	}
}

// unclaimedPID refuses to read until writer completion is proven.
func (w *orphanWitness) unclaimedPID() (int, error) {
	select {
	case <-w.writerDone:
	default:
		return 0, errors.New("writer not finished")
	}
	if w.claimed {
		return 0, nil
	}
	data, err := os.ReadFile(w.path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	pid, err := parseOrphanPID(data)
	if err != nil {
		return 0, err
	}
	w.claimed = true
	return pid, nil
}

func TestOrphanFallbackRequiresWriterDone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pid")
	if err := os.WriteFile(path, []byte("123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &orphanWitness{path: path, writerDone: make(chan struct{})}
	if _, err := w.unclaimedPID(); err == nil {
		t.Fatal("unfinished writer accepted")
	}
	close(w.writerDone)
	if pid, err := w.unclaimedPID(); err != nil || pid != 123 {
		t.Fatalf("first: %d %v", pid, err)
	}
	if pid, err := w.unclaimedPID(); err != nil || pid != 0 {
		t.Fatalf("second: %d %v", pid, err)
	}
}

func startOrphanFake(t *testing.T, body string) *orphanWitness {
	t.Helper()
	w := &orphanWitness{path: filepath.Join(t.TempDir(), "ready"), writerDone: make(chan struct{})}
	installScriptGit(t, body)
	t.Setenv("GC_TEST_READY_FIFO", w.path)
	t.Cleanup(func() {
		select {
		case <-w.writerDone:
		case <-time.After(5 * time.Second):
			t.Error("writer did not finish; cannot safely clean orphan")
			return
		}
		pid, err := w.unclaimedPID()
		if err != nil {
			t.Errorf("orphan cleanup: %v", err)
			return
		}
		if pid > 0 {
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
		}
	})
	return w
}

func readOrphanPID(ctx context.Context, path string) (int, error) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		data, err := os.ReadFile(path)
		if err == nil {
			pid, err := parseOrphanPID(data)
			if err == nil {
				if err := ctx.Err(); err != nil {
					return 0, err
				}
				return pid, nil
			}
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				return 0, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-ticker.C:
		}
	}
}

func waitOrphanPid(t *testing.T, w *orphanWitness) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pid, err := readOrphanPID(ctx, w.path)
	if err != nil {
		t.Fatalf("fake git did not report its orphan pid: %v", err)
	}
	w.claimed = true
	t.Cleanup(func() {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})
	return pid
}

func TestReadOrphanPIDWhileWriterOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pid")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString("12"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readOrphanPID(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("partial: %v", err)
	}
	if _, err := f.WriteString("3\n"); err != nil {
		t.Fatal(err)
	}
	if pid, err := readOrphanPID(ctx, path); pid != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("complete with canceled context: %d %v", pid, err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	if pid, err := readOrphanPID(ctx2, path); err != nil || pid != 123 {
		t.Fatalf("open writer: %d %v", pid, err)
	}
}

// A ctx that carries a deadline must not leave runCtx waiting on a descendant
// that inherited the output pipe: the deadline kills git, then WaitDelay bounds
// the wait. The orphan lives 30s; the call must return in well under that.
func TestRunCtx_DeadlineBoundsWaitForPipeHoldingOrphanElapsed(t *testing.T) {
	w := startOrphanFake(t,
		"sleep 30 &\n"+
			"echo $! > \"$GC_TEST_READY_FIFO\"\n"+
			"exec sleep 60\n")

	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	done := make(chan error, 1)
	workDir := t.TempDir()
	t.Cleanup(func() {
		cancel()
		select {
		case <-w.writerDone:
		case <-time.After(20 * time.Second):
			t.Error("writer join timed out")
		}
	})
	go func() {
		defer close(w.writerDone)
		_, err := New(workDir).runCtx(ctx, "status")
		done <- err
	}()

	waitOrphanPid(t, w)
	start := time.Now()
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runCtx err = %v, want errors.Is(context.Canceled)", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("runCtx still waiting %s after cancel: a deadline-carrying ctx must bound the wait for a pipe holder", time.Since(start))
	}
	if elapsed := time.Since(start); elapsed >= 10*time.Second {
		t.Fatalf("runCtx returned %s after cancel, want under 10s (WaitDelay bound, orphan lives 30s)", elapsed)
	}
}

// Without a deadline runCtx keeps the plain exec behavior: it waits for the
// pipe holder, so a slow-but-finishing git (a helper still writing) is not
// truncated. The orphan holds the pipe for 4s after git itself has exited.
func TestRunCtx_WithoutDeadlineStillWaitsForPipeHolder(t *testing.T) {
	installScriptGit(t,
		"sleep 4 &\n"+
			"echo ok\n"+
			"exit 0\n")

	start := time.Now()
	out, err := New(t.TempDir()).runCtx(context.Background(), "status")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("runCtx: %v", err)
	}
	if !strings.Contains(out, "ok") {
		t.Fatalf("out = %q, want the script output", out)
	}
	if elapsed < 3*time.Second {
		t.Fatalf("runCtx returned after %s, want it to wait out the 4s pipe holder (no WaitDelay without a deadline)", elapsed)
	}
}

// A git that exits while a descendant still holds its output pipe is an
// incomplete probe even under a live ctx: WaitDelay expires, and
// DefaultBranchCtx must return that error rather than walk on to a guessed
// "main". The orphan lives 30s; the call must return in well under that.
func TestDefaultBranchCtx_PipeHeldAfterExitReturnsErrorNotMain(t *testing.T) {
	holdPipe := "sleep 30 &\n" +
		"echo $! > \"$GC_TEST_READY_FIFO\"\n"
	cases := []struct {
		name string
		body string
	}{
		{
			name: "symbolic-ref",
			body: "case \"$1\" in symbolic-ref) " + holdPipe + "exit 0 ;; esac\n" +
				"exit 1\n",
		},
		{
			name: "show-ref",
			body: "case \"$1\" in symbolic-ref) exit 1 ;; show-ref) " + holdPipe + "exit 0 ;; esac\n" +
				"exit 1\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := startOrphanFake(t, tc.body)
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()

			start := time.Now()
			branch, err := New(t.TempDir()).DefaultBranchCtx(ctx)
			close(w.writerDone)
			elapsed := time.Since(start)
			t.Logf("DefaultBranchCtx before orphan readiness: branch=%q err=%v elapsed=%s", branch, err, elapsed)
			pid := waitOrphanPid(t, w)

			if !errors.Is(err, exec.ErrWaitDelay) {
				t.Fatalf("DefaultBranchCtx = %q, %v; want errors.Is(exec.ErrWaitDelay)", branch, err)
			}
			if branch != "" {
				t.Fatalf("branch = %q, want empty: an incomplete probe must not fall back to a guessed main", branch)
			}
			if elapsed >= 10*time.Second {
				t.Fatalf("DefaultBranchCtx returned after %s, want under 10s (WaitDelay bound, orphan lives 30s)", elapsed)
			}
			if err := syscall.Kill(pid, 0); err != nil {
				t.Fatalf("orphan %d gone when DefaultBranchCtx returned (%v): the pipe was not still held", pid, err)
			}
		})
	}
}
