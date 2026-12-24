package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"computer-use/internal/agent"
)

func TestRunOutcomeError(t *testing.T) {
	if err := runOutcomeError(agent.RunReport{StopReason: agent.StopDone}); err != nil {
		t.Fatalf("done should not error, got %v", err)
	}
	if err := runOutcomeError(agent.RunReport{StopReason: agent.StopMaxSteps, Message: "limit"}); err == nil {
		t.Fatal("max_steps must return an error")
	}
	if err := runOutcomeError(agent.RunReport{StopReason: agent.StopModelFail, Message: "bad"}); err == nil {
		t.Fatal("model_fail must return an error")
	}
}

func TestVerifySmokeLog(t *testing.T) {
	write := func(t *testing.T, lines ...string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	okDir := write(t,
		`{"step":1,"action":{"type":"type"},"outcome":"changed"}`,
		`{"step":2,"action":{"type":"key"},"outcome":"changed"}`,
	)
	if err := verifySmokeLog(okDir); err != nil {
		t.Fatalf("expected valid smoke log, got %v", err)
	}
	badDir := write(t,
		`{"step":1,"action":{"type":"type"},"outcome":"changed"}`,
		`{"step":2,"action":{"type":"key"},"outcome":"unchanged"}`,
	)
	if err := verifySmokeLog(badDir); err == nil {
		t.Fatal("expected unchanged key step to fail verification")
	}
	missingDir := write(t, `{"step":1,"action":{"type":"type"},"outcome":"changed"}`)
	if err := verifySmokeLog(missingDir); err == nil {
		t.Fatal("expected missing key step to fail verification")
	}
	if err := verifySmokeLog(t.TempDir()); err == nil {
		t.Fatal("expected missing log file to fail verification")
	}
}

func TestEnvHotkey(t *testing.T) {
	t.Setenv("CU_HOTKEY", "")
	if got := envHotkey("CU_HOTKEY", "super+f12"); got != "" {
		t.Fatalf("empty CU_HOTKEY should disable hotkey, got %q", got)
	}
	t.Setenv("CU_HOTKEY", "super+f9")
	if got := envHotkey("CU_HOTKEY", "super+f12"); got != "super+f9" {
		t.Fatalf("got %q", got)
	}
	if err := os.Unsetenv("CU_HOTKEY"); err != nil {
		t.Fatal(err)
	}
	if got := envHotkey("CU_HOTKEY", "super+f12"); got != "super+f12" {
		t.Fatalf("unset CU_HOTKEY should use fallback, got %q", got)
	}
}
