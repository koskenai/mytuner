package main

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
)

func TestRunVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-version"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code: got %d want 0 (stderr: %s)", code, stderr.String())
	}
	got := strings.TrimSpace(stdout.String())
	if !strings.HasPrefix(got, "mytuner ") || !strings.Contains(got, runtime.GOOS+"/"+runtime.GOARCH) {
		t.Errorf("version output: got %q", got)
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected stderr: %q", stderr.String())
	}
}

func TestRunFormatBogus(t *testing.T) {
	var stdout, stderr bytes.Buffer
	// An invalid -format must exit with code 2 before any connection attempt.
	code := run([]string{"-format", "bogus"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit code: got %d want 2 (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "-format") {
		t.Errorf("expected stderr to mention -format, got: %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("unexpected stdout: %q", stdout.String())
	}
}
