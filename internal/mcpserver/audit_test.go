package mcpserver

import (
	"context"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"computer-use/internal/action"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAuditRedactsSecretsAndRotates(t *testing.T) {
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 1000, Height: 1000, Primary: true},
		frame:   solidRGBA(1000, 1000, color.RGBA{240, 240, 240, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "Test", WMClass: "test", Bounds: &x11.WindowBounds{X: 0, Y: 0, Width: 1000, Height: 1000}},
		cursorX: 500,
		cursorY: 500,
	}
	fi := &fakeInput{}
	clip := &fakeClipboard{text: "clip-secret-value"}
	logDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CoordScale = action.ScaleGrid1000
	cfg.LogDir = logDir
	srv, err := New(cfg, Dependencies{
		Env:       desk,
		Backend:   fi,
		Text:      fi,
		Clipboard: clip,
		Waiter:    fastMCPWaiter(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	ctx := context.Background()

	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "type",
			"text":               "super-secret-password",
			"include_screenshot": false,
		},
	}); err != nil {
		t.Fatalf("type action: %v", err)
	}
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"include_clipboard":  true,
			"include_screenshot": false,
		},
	}); err != nil {
		t.Fatalf("state: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(logDir, "session.jsonl"))
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	text := string(data)
	if strings.Contains(text, "super-secret-password") {
		t.Fatal("audit log leaked typed text")
	}
	if strings.Contains(text, "clip-secret-value") {
		t.Fatal("audit log leaked clipboard content")
	}
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("expected redaction marker in audit log: %s", text)
	}

	// Force rotation on the next write with a tiny threshold.
	srv.logMu.Lock()
	srv.auditMaxBytes = 1
	srv.logMu.Unlock()
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"include_screenshot": false,
		},
	}); err != nil {
		t.Fatalf("state 2: %v", err)
	}
	if _, err := os.Stat(filepath.Join(logDir, "session.jsonl.1")); err != nil {
		t.Fatalf("expected rotated session.jsonl.1: %v", err)
	}
}
