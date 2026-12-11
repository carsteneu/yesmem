package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/verify"
)

func TestVerifyProveIsAFlag(t *testing.T) {
	flags, err := parseVerifyClaimsFlags([]string{"--prove", "--repo", "/somewhere"}, io.Discard)
	if err != nil {
		t.Fatalf("parseVerifyClaimsFlags: %v", err)
	}
	if flags == nil || !flags.prove {
		t.Fatal("--prove was not parsed into the flag set")
	}
	if err := verifyInitConflict(flags); err != nil {
		t.Fatalf("--prove alone was refused: %v", err)
	}
}

// The two profile modes write different things, so asking for both is a
// misunderstanding, not an order of precedence.
func TestVerifyInitAndProveAreExclusive(t *testing.T) {
	flags, err := parseVerifyClaimsFlags([]string{"--init", "--prove"}, io.Discard)
	if err != nil || flags == nil {
		t.Fatalf("parse: %v", err)
	}
	if err := verifyInitConflict(flags); err == nil {
		t.Fatal("--init --prove was accepted")
	}
}

// A green run is the only thing that lets a profile be committed, and the line
// says which run it was.
func TestVerifyProveReportsAGreenRun(t *testing.T) {
	var stdout, stderr bytes.Buffer
	result := verify.InitResult{
		Detected: []verify.InitDetection{{Name: "rust", Manifest: ".yesmem/verify.yaml"}},
		Proven:   &verify.InitProof{Command: "cargo test --offline", Exit: 0, Sandboxed: true},
	}

	if code := reportVerifyProve(result, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0\nstdout: %s\nstderr: %s", code, stdout.String(), stderr.String())
	}
	for _, want := range []string{
		"profile: rust (.yesmem/verify.yaml)",
		"proven: cargo test --offline -> exit 0 (sandboxed)",
		"the profile's command is proven",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout %q does not carry %q", stdout.String(), want)
		}
	}
	if strings.Contains(stdout.String(), "written") || strings.Contains(stderr.String(), "written") {
		t.Errorf("--prove spoke of writing: stdout %q stderr %q", stdout.String(), stderr.String())
	}
}

// A gap in the machine is not a red suite, and a profile that was never proved
// must not be committed: both leave the run at exit 1, and the line says which.
func TestVerifyProveSeparatesAGapFromARedRun(t *testing.T) {
	cases := []struct {
		name     string
		proof    *verify.InitProof
		wantLine string
	}{
		{
			name:     "red suite",
			proof:    &verify.InitProof{Command: "cargo test --offline", Exit: 1, Sandboxed: true, Output: "test failed"},
			wantLine: "proof failed: cargo test --offline -> exit 1 (sandboxed)",
		},
		{
			name: "never started",
			proof: &verify.InitProof{
				Command: "cargo test --offline",
				Reason:  "sandbox required but bubblewrap is not available in PATH",
				Class:   verify.ClassEnvironment,
			},
			wantLine: "proof: not run: sandbox required but bubblewrap is not available in PATH",
		},
		{
			name:     "not sandboxed",
			proof:    &verify.InitProof{Command: "cargo test --offline", Exit: 0, Sandboxed: false, Class: verify.ClassEnvironment},
			wantLine: "proven: cargo test --offline -> exit 0 (NOT sandboxed, environment gap)",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			result := verify.InitResult{
				Detected: []verify.InitDetection{{Name: "rust", Manifest: ".yesmem/verify.yaml"}},
				Proven:   test.proof,
			}
			if code := reportVerifyProve(result, &stdout, &stderr); code != 1 {
				t.Fatalf("exit = %d, want 1 for an unproven command", code)
			}
			if !strings.Contains(stdout.String(), test.wantLine) {
				t.Errorf("stdout %q does not carry %q", stdout.String(), test.wantLine)
			}
			if !strings.Contains(stderr.String(), "do not commit") {
				t.Errorf("stderr %q does not warn against committing", stderr.String())
			}
		})
	}
}
