package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func setupTestApps(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	dataHome := filepath.Join(home, ".local", "share")
	dataDir := filepath.Join(home, "sysdata")
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_DATA_DIRS", dataDir)
	t.Setenv("LANG", "zh_CN.UTF-8")
	appDir := filepath.Join(dataHome, "applications")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := `[Desktop Entry]
Type=Application
Name=testapp
Name[zh_CN]=测试应用
Exec=/bin/true %U
Icon=testapp
Categories=Utility;
StartupWMClass=testapp
`
	if err := os.WriteFile(filepath.Join(appDir, "testapp.desktop"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	hiddenDir := filepath.Join(dataDir, "applications")
	if err := os.MkdirAll(hiddenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hidden := "[Desktop Entry]\nType=Application\nName=Hidden Test\nExec=/bin/true\nNoDisplay=true\n"
	if err := os.WriteFile(filepath.Join(hiddenDir, "hiddentest.desktop"), []byte(hidden), 0o644); err != nil {
		t.Fatal(err)
	}
	alpha := "[Desktop Entry]\nType=Application\nName=Alpha App\nExec=/bin/true\nStartupWMClass=alphaapp\n"
	if err := os.WriteFile(filepath.Join(appDir, "alphaapp.desktop"), []byte(alpha), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopAppsToolListsAndMarksRunning(t *testing.T) {
	setupTestApps(t)
	srv, desk, _, _ := newLabelTestServer(t, false, nil, nil)
	desk.mu.Lock()
	desk.windows = []x11.AppWindow{
		{ID: 77, Title: "测试应用", WMClass: "testapp", Instance: "testapp", Active: true},
	}
	desk.win = x11.WindowInfo{ID: 77, Title: "测试应用", WMClass: "testapp", Instance: "testapp"}
	desk.mu.Unlock()

	p := callTool(t, srv, "desktop_apps", map[string]any{"query": "testapp"})
	if p["count"].(float64) != 1 {
		t.Fatalf("expected 1 app, got %v", p)
	}
	appsList := p["apps"].([]any)
	app := appsList[0].(map[string]any)
	if app["id"] != "testapp" || app["name"] != "测试应用" || app["running"] != true || app["window_id"].(float64) != 77 {
		t.Fatalf("unexpected app entry: %v", app)
	}

	// Hidden entries are excluded by default and available with include_hidden.
	p = callTool(t, srv, "desktop_apps", map[string]any{"query": "hiddentest"})
	if p["count"].(float64) != 0 {
		t.Fatalf("expected hidden app excluded, got %v", p)
	}
	p = callTool(t, srv, "desktop_apps", map[string]any{"query": "hiddentest", "include_hidden": true})
	if p["count"].(float64) != 1 {
		t.Fatalf("expected hidden app with include_hidden, got %v", p)
	}

	// running_only filters out non-running apps.
	p = callTool(t, srv, "desktop_apps", map[string]any{"query": "testapp", "running_only": true})
	if p["count"].(float64) != 1 {
		t.Fatalf("expected running app, got %v", p)
	}
	desk.mu.Lock()
	desk.windows = nil
	desk.mu.Unlock()
	p = callTool(t, srv, "desktop_apps", map[string]any{"query": "testapp", "running_only": true})
	if p["count"].(float64) != 0 {
		t.Fatalf("expected running_only to hide stopped app, got %v", p)
	}

	// Running apps sort first and limit/total report truncation.
	desk.mu.Lock()
	desk.windows = []x11.AppWindow{
		{ID: 77, Title: "测试应用", WMClass: "testapp", Instance: "testapp", Active: true},
	}
	desk.mu.Unlock()
	p = callTool(t, srv, "desktop_apps", map[string]any{"limit": 1})
	if p["count"].(float64) != 1 || p["total"].(float64) < 2 {
		t.Fatalf("expected limited result with total >= 2, got %v", p)
	}
	first := p["apps"].([]any)[0].(map[string]any)
	if first["id"] != "testapp" || first["running"] != true {
		t.Fatalf("expected running app first, got %v", first)
	}
}

func TestLaunchActionFocusesExistingWindow(t *testing.T) {
	setupTestApps(t)
	srv, desk, _, _ := newLabelTestServer(t, false, nil, nil)
	desk.mu.Lock()
	desk.windows = []x11.AppWindow{
		{ID: 77, Title: "测试应用", WMClass: "testapp", Instance: "testapp"},
	}
	desk.mu.Unlock()

	p := callTool(t, srv, "desktop_action", map[string]any{
		"type": "launch", "app": "testapp", "include_screenshot": false,
	})
	if p["status"] != statusOK {
		t.Fatalf("launch status=%v reason=%v", p["status"], p["reason"])
	}
	desk.mu.Lock()
	activated := append([]uint32(nil), desk.activated...)
	desk.mu.Unlock()
	if len(activated) != 1 || activated[0] != 77 {
		t.Fatalf("expected existing window 77 activated, got %v", activated)
	}

	// Unknown app must return an error result with guidance.
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type": "launch", "app": "definitely-not-installed", "include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected IsError=true for unknown launch app, got %+v", res.Content)
	}
}

func TestKeyboardFocusGuardAndKeysInputMode(t *testing.T) {
	setupTestApps(t)
	srv, desk, fi, _ := newLabelTestServer(t, false, nil, nil)
	desk.mu.Lock()
	desk.win = x11.WindowInfo{ID: 77, Title: "测试应用", WMClass: "testapp"}
	desk.mu.Unlock()

	// Wrong window_id: refuse to send input.
	p := callTool(t, srv, "desktop_action", map[string]any{
		"type": "type", "text": "secret", "window_id": 999, "include_screenshot": false,
	})
	if p["status"] != statusFocusMismatch {
		t.Fatalf("expected focus_mismatch, got %v", p)
	}
	if len(fi.typed) != 0 || len(fi.keys) != 0 {
		t.Fatalf("expected no input on focus mismatch, typed=%v keys=%v", fi.typed, fi.keys)
	}

	// Matching window_id: paste mode works.
	p = callTool(t, srv, "desktop_action", map[string]any{
		"type": "type", "text": "hello", "window_id": 77, "include_screenshot": false,
	})
	if p["status"] != statusOK {
		t.Fatalf("type with matching window failed: %v", p)
	}
	if len(fi.typed) != 1 || fi.typed[0] != "hello" {
		t.Fatalf("expected pasted text, got %v", fi.typed)
	}

	// keys input_mode sends individual key combos instead of clipboard paste.
	p = callTool(t, srv, "desktop_action", map[string]any{
		"type": "type", "text": "baidu", "input_mode": "keys", "window_id": 77, "include_screenshot": false,
	})
	if p["status"] != statusOK {
		t.Fatalf("keys type failed: %v", p)
	}
	if len(fi.typed) != 1 {
		t.Fatalf("keys mode should not use clipboard paste, typed=%v", fi.typed)
	}
	if got := strings.Join(fi.keys, ""); got != "baidu" {
		t.Fatalf("keys sent = %q, want baidu", got)
	}

	// Sequence step with wrong window_id also aborts with focus_mismatch.
	p = callTool(t, srv, "desktop_sequence", map[string]any{
		"steps": []any{
			map[string]any{"type": "type", "text": "x", "window_id": 1234},
		},
		"include_screenshot": false,
	})
	if p["status"] != statusFocusMismatch {
		t.Fatalf("expected sequence focus_mismatch, got %v", p)
	}
}
