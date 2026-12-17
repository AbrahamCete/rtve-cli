package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildTestBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "rtve")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}
	return bin
}

func TestMainExplicitBlankBaseURLFailsClosed(t *testing.T) {
	bin := buildTestBinary(t)

	for _, val := range []string{"", "   "} {
		t.Run("RTVE_BASE_URL="+val, func(t *testing.T) {
			cmd := exec.Command(bin, "version")
			cmd.Env = append(os.Environ(), "RTVE_BASE_URL="+val)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			err := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
				t.Fatalf("expected exit code 2 for blank RTVE_BASE_URL, got err=%v stderr=%s", err, stderr.String())
			}
			if !strings.Contains(stderr.String(), "RTVE_BASE_URL must not be empty") {
				t.Fatalf("unexpected stderr: %s", stderr.String())
			}
		})
	}
}

func TestMainClosedStdoutPipeExitsOneNotSIGPIPE(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGPIPE closed-pipe test is Unix-specific")
	}
	bin := buildTestBinary(t)

	for _, args := range [][]string{{"version"}, {"help"}} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe failed: %v", err)
			}
			_ = r.Close() // close read end before launching child
			defer w.Close()

			cmd := exec.Command(bin, args...)
			cmd.Stdout = w
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			err = cmd.Run()

			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("expected ExitError on closed pipe, got %v", err)
			}
			if exitErr.ExitCode() != 1 {
				t.Fatalf("expected exit code 1 (not SIGPIPE), got exit=%d stderr=%s", exitErr.ExitCode(), stderr.String())
			}
			if !strings.Contains(strings.ToLower(stderr.String()), "broken pipe") {
				t.Fatalf("expected broken pipe diagnostic on stderr, got: %s", stderr.String())
			}
		})
	}
}
