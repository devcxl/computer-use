package mcpserver

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"computer-use/internal/apps"
	"computer-use/internal/x11"
)

func (s *Server) handleApps(ctx context.Context, _ *mcp.CallToolRequest, in AppsInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	if err := s.acquireExec(ctx); err != nil {
		return nil, nil, err
	}
	defer s.releaseExec()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	includeHidden := in.IncludeHidden != nil && *in.IncludeHidden
	runningOnly := in.RunningOnly != nil && *in.RunningOnly
	limit := 50
	if in.Limit != nil {
		if *in.Limit < 0 || *in.Limit > 500 {
			return nil, nil, fmt.Errorf("limit must be in [0, 500], got %d", *in.Limit)
		}
		limit = *in.Limit
	}
	entries, err := apps.List(includeHidden)
	if err != nil {
		return nil, nil, fmt.Errorf("list applications: %w", err)
	}

	var windows []x11.AppWindow
	if wm, werr := s.windowManager(); werr == nil {
		if ws, lerr := wm.ListWindows(); lerr == nil {
			windows = ws
		}
	}

	q := ""
	if in.Query != nil {
		q = strings.ToLower(strings.TrimSpace(*in.Query))
	}
	out := make([]appEntry, 0, len(entries))
	for _, e := range entries {
		if q != "" && !strings.Contains(e.SearchText(), q) {
			continue
		}
		w := matchEntryWindow(e, windows)
		if runningOnly && w == nil {
			continue
		}
		wmClass := e.StartupWMClass
		if wmClass == "" {
			wmClass = e.ID
		}
		item := appEntry{
			ID:          e.ID,
			Name:        e.Name,
			NameDefault: e.NameDefault,
			Exec:        e.Exec,
			Icon:        e.Icon,
			Categories:  e.Categories,
			Terminal:    e.Terminal,
			WMClass:     wmClass,
			Running:     w != nil,
		}
		if w != nil {
			id := w.ID
			item.WindowID = &id
			item.WindowTitle = w.Title
			item.Minimized = w.Minimized
		}
		out = append(out, item)
	}

	// Running applications first, preserving the name-sorted order within each group.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Running != out[j].Running {
			return out[i].Running
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	total := len(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}

	halted, reason := s.IsHalted()
	payload := appsPayload{
		Halted:     halted,
		HaltReason: reason,
		Count:      len(out),
		Total:      total,
		Apps:       out,
	}
	s.writeAudit("desktop_apps", in, payload, start)
	return buildToolResult(payload, nil, false), nil, nil
}

func matchEntryWindow(entry apps.Entry, windows []x11.AppWindow) *x11.AppWindow {
	var best *x11.AppWindow
	for i := range windows {
		w := &windows[i]
		if !entry.MatchesWindow(w.WMClass, w.Instance) {
			continue
		}
		cp := *w
		if w.Active {
			return &cp
		}
		if best == nil || (best.Minimized && !w.Minimized) {
			best = &cp
		}
	}
	return best
}
