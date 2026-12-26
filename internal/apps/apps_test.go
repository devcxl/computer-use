package apps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeDesktop(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListFromDirsParsesLocalizedEntriesAndPrecedence(t *testing.T) {
	userDir := t.TempDir()
	sysDir := t.TempDir()
	writeDesktop(t, userDir, "baidunetdisk.desktop", `[Desktop Entry]
Type=Application
Name=baidunetdisk
Name[zh_CN]=百度网盘
Exec=/usr/lib/baidunetdisk/baidunetdisk --no-sandbox %U
Icon=baidunetdisk
Categories=Network;
StartupWMClass=baidunetdisk
`)
	// Duplicate id in lower-precedence dir must be ignored.
	writeDesktop(t, sysDir, "baidunetdisk.desktop", "[Desktop Entry]\nType=Application\nName=Wrong\nExec=/bin/false\n")
	writeDesktop(t, sysDir, "hidden.desktop", "[Desktop Entry]\nType=Application\nName=Hidden\nExec=/bin/true\nNoDisplay=true\n")
	writeDesktop(t, sysDir, "link.desktop", "[Desktop Entry]\nType=Link\nName=Link\nURL=https://example.com\n")
	writeDesktop(t, sysDir, "tools/editor.desktop", "[Desktop Entry]\nType=Application\nName=Editor\nExec=editor --new %F\nTerminal=true\n")

	t.Setenv("LANG", "zh_CN.UTF-8")
	entries, err := ListFromDirs([]string{userDir, sysDir}, false)
	if err != nil {
		t.Fatalf("ListFromDirs: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 visible entries, got %d: %+v", len(entries), entries)
	}
	byID := map[string]Entry{}
	for _, e := range entries {
		byID[e.ID] = e
	}
	baidu, ok := byID["baidunetdisk"]
	if !ok {
		t.Fatalf("missing baidunetdisk: %+v", entries)
	}
	if baidu.Name != "百度网盘" || baidu.NameDefault != "baidunetdisk" {
		t.Fatalf("unexpected localized name: %+v", baidu)
	}
	if baidu.StartupWMClass != "baidunetdisk" || len(baidu.Categories) != 1 || baidu.Categories[0] != "Network" {
		t.Fatalf("unexpected metadata: %+v", baidu)
	}
	editor, ok := byID["tools-editor"]
	if !ok || !editor.Terminal || editor.Exec != "editor --new %F" {
		t.Fatalf("subdir desktop id not handled: %+v", entries)
	}

	all, err := ListFromDirs([]string{userDir, sysDir}, true)
	if err != nil {
		t.Fatalf("ListFromDirs include hidden: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected hidden entry included, got %d: %+v", len(all), all)
	}
}

func TestResolveAndWindowMatching(t *testing.T) {
	entries := []Entry{
		{ID: "baidunetdisk", Name: "百度网盘", NameDefault: "baidunetdisk", Exec: "/usr/lib/baidunetdisk/baidunetdisk --no-sandbox", StartupWMClass: "baidunetdisk"},
		{ID: "firefox", Name: "Firefox", NameDefault: "Firefox", Exec: "/usr/lib/firefox/firefox %u"},
		{ID: "firefox-esr", Name: "Firefox ESR", NameDefault: "Firefox ESR", Exec: "/usr/lib/firefox-esr/firefox %u"},
	}
	got, err := Resolve(entries, "baidunetdisk")
	if err != nil || got.ID != "baidunetdisk" {
		t.Fatalf("Resolve exact id: got %+v err=%v", got, err)
	}
	got, err = Resolve(entries, "百度网盘")
	if err != nil || got.ID != "baidunetdisk" {
		t.Fatalf("Resolve Chinese name: got %+v err=%v", got, err)
	}
	if _, err := Resolve(entries, "fire"); err == nil {
		t.Fatalf("expected ambiguous fire query")
	} else if re, ok := err.(*ResolveError); !ok || !re.Ambiguous || len(re.Candidates) < 2 {
		t.Fatalf("expected ResolveError with candidates, got %T %v", err, err)
	}
	if _, err := Resolve(entries, "no-such-app"); err == nil {
		t.Fatalf("expected not-found error")
	}

	baidu := entries[0]
	if !baidu.MatchesWindow("baidunetdisk", "baidunetdisk") {
		t.Fatal("expected wm_class match")
	}
	if !entries[1].MatchesWindow("firefox", "Navigator") {
		t.Fatal("expected exec basename match")
	}
	if baidu.MatchesWindow("dev.zed.Zed", "dev.zed.Zed") {
		t.Fatal("unexpected match")
	}
}

func TestParseExecAndBuildCommand(t *testing.T) {
	argv, err := ParseExec(`/usr/bin/app --flag "hello world" --file=%U %F %i %%`)
	if err != nil {
		t.Fatalf("ParseExec: %v", err)
	}
	want := []string{"/usr/bin/app", "--flag", "hello world", "--file=", "%"}
	if strings.Join(argv, "|") != strings.Join(want, "|") {
		t.Fatalf("ParseExec = %#v, want %#v", argv, want)
	}

	entry := Entry{Name: "My App", Icon: "my-icon", Exec: `/usr/bin/app %i %c %k "x y" %F`}
	argv, err = BuildCommand(entry, []string{"extra"})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	joined := strings.Join(argv, "|")
	for _, part := range []string{"/usr/bin/app", "--icon|my-icon", "My App", `x y`, "extra"} {
		if !strings.Contains(joined, part) {
			t.Fatalf("BuildCommand missing %q: %s", part, joined)
		}
	}
}
