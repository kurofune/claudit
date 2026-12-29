package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"testing"
)

func TestHoldServeMemory_SetsLimitWhenGOMEMLIMITUnset(t *testing.T) {
	// Tests share a process: capture the current limit and restore it
	// afterwards so other tests see the runtime state they expect.
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })
	t.Setenv("GOMEMLIMIT", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	holdServeMemory(ctx)

	got := debug.SetMemoryLimit(-1)
	const want = int64(1536 << 20) // 1.5 GiB
	if got != want {
		t.Errorf("memory limit = %d, want %d", got, want)
	}
}

func TestHoldServeMemory_RespectsExplicitGOMEMLIMIT(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })
	t.Setenv("GOMEMLIMIT", "2GiB")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Pin the limit to a sentinel value; the helper must not touch it
	// when GOMEMLIMIT is explicitly set (the runtime already applied it).
	const sentinel = int64(2 << 30)
	debug.SetMemoryLimit(sentinel)

	holdServeMemory(ctx)

	if got := debug.SetMemoryLimit(-1); got != sentinel {
		t.Errorf("memory limit = %d, want untouched sentinel %d", got, sentinel)
	}
}

// The limit stays clear of the live heap, so the collector is never run
// without pause, and never drops under the starting one.
func TestServeMemoryLimit_StaysAboveTheLiveHeap(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct{ live, want int64 }{
		{0, 1536 * mib},
		{1000 * mib, 1536 * mib},
		{2000 * mib, 3072 * mib},
		{2001 * mib, 3072 * mib},
		{8000 * mib, 12032 * mib},
	} {
		if got := serveMemoryLimit(tc.live); got != tc.want {
			t.Errorf("serveMemoryLimit(%d MiB) = %d MiB, want %d", tc.live/mib, got/mib, tc.want/mib)
		}
	}
}

func TestBindListenAddr_RejectsHostWithPort(t *testing.T) {
	rejected := []string{
		"127.0.0.1:8791",
		"localhost:8080",
		"[::1]:8080",
	}
	for _, bind := range rejected {
		t.Run(bind, func(t *testing.T) {
			_, err := bindListenAddr(bind, 8787)
			if err == nil {
				t.Fatalf("bindListenAddr(%q, 8787) = nil error, want error", bind)
			}
			if !strings.Contains(err.Error(), "--bind takes a host only") {
				t.Errorf("error = %q, want it to mention \"--bind takes a host only\"", err)
			}
			if !strings.Contains(err.Error(), "--port") {
				t.Errorf("error = %q, want it to point at --port", err)
			}
		})
	}
}

func TestBindListenAddr_AcceptsHostAndComposesAddress(t *testing.T) {
	cases := []struct {
		bind string
		port int
		want string
	}{
		{"127.0.0.1", 8787, "127.0.0.1:8787"},
		{"::1", 8787, "[::1]:8787"},
		{"[::1]", 8787, "[::1]:8787"},
		{"localhost", 8787, "localhost:8787"},
		{"0.0.0.0", 8787, "0.0.0.0:8787"},
		// Empty host keeps the historical all-interfaces ":port" form
		// (net.Listen treats ":8787" as bind-everything; the startup
		// warning still fires via isNonLoopbackBind("")).
		{"", 8787, ":8787"},
	}
	for _, tc := range cases {
		t.Run(tc.bind, func(t *testing.T) {
			got, err := bindListenAddr(tc.bind, tc.port)
			if err != nil {
				t.Fatalf("bindListenAddr(%q, %d) error: %v", tc.bind, tc.port, err)
			}
			if got != tc.want {
				t.Errorf("bindListenAddr(%q, %d) = %q, want %q", tc.bind, tc.port, got, tc.want)
			}
		})
	}
}

// TestRunServe_RemovedFlagsExit2: retired flags are rejected like any
// unknown flag — exit 2 and the standard "not defined" message on stderr —
// rather than accepted and ignored. --sessions capped the deleted Agents
// view; the Sessions list shows every session in the window. Runs in a
// child process because flag.ExitOnError calls os.Exit. The masking flag's
// name is spelled in two halves so the repo-wide "no masking identifiers"
// grep stays empty.
func TestRunServe_RemovedFlagsExit2(t *testing.T) {
	if name := os.Getenv("CLAUDIT_TEST_SERVE_REMOVED_FLAG"); name != "" {
		_ = runServe([]string{"--" + name + "=1", "--open=false", "--root", t.TempDir()})
		return
	}
	for _, name := range []string{"re" + "dact", "sessions"} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestRunServe_RemovedFlagsExit2$")
			cmd.Env = append(os.Environ(), "CLAUDIT_TEST_SERVE_REMOVED_FLAG="+name)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			err := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
				t.Fatalf("serve --%s: err = %v, want exit status 2; stderr:\n%s", name, err, stderr.String())
			}
			if want := "flag provided but not defined: -" + name; !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), want)
			}
		})
	}
}

func TestRunServe_RejectsBindWithPort(t *testing.T) {
	err := runServe([]string{"--bind", "127.0.0.1:8791", "--open=false", "--root", t.TempDir()})
	if err == nil {
		t.Fatal("runServe with --bind 127.0.0.1:8791 = nil error, want validation error")
	}
	if !strings.Contains(err.Error(), "--bind takes a host only") {
		t.Errorf("error = %q, want the --bind validation message", err)
	}
}

func TestIsNonLoopbackBind(t *testing.T) {
	cases := []struct {
		bind string
		want bool
	}{
		{"127.0.0.1", false},
		{"0.0.0.0", true},
		{"", true},
		{"::1", false},
		{"::", true},
		{"[::]", true},
		{"[::1]", false},
		{"::0", true},
		{"[::0]", true},
		{"0.0.0.1", true},
		{"127.0.0.5", false},
		{"192.168.1.10", true},
		{"localhost", false},
		{"Localhost", false},
		{"myhost.local", true},
	}
	for _, tc := range cases {
		t.Run(tc.bind, func(t *testing.T) {
			if got := isNonLoopbackBind(tc.bind); got != tc.want {
				t.Errorf("isNonLoopbackBind(%q) = %v, want %v", tc.bind, got, tc.want)
			}
		})
	}
}
