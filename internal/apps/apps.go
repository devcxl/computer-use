package apps

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// Entry describes a launchable XDG desktop application.
type Entry struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	NameDefault    string   `json:"name_default,omitempty"`
	Exec           string   `json:"exec"`
	Icon           string   `json:"icon,omitempty"`
	Categories     []string `json:"categories,omitempty"`
	Terminal       bool     `json:"terminal,omitempty"`
	StartupWMClass string   `json:"startup_wm_class,omitempty"`
	Path           string   `json:"path,omitempty"`
	DesktopFile    string   `json:"-"`
	Hidden         bool     `json:"hidden,omitempty"`
	NoDisplay      bool     `json:"no_display,omitempty"`
}

// ResolveError reports that a launch query matched zero or multiple entries.
type ResolveError struct {
	Query      string
	Candidates []Entry
	Ambiguous  bool
}

func (e *ResolveError) Error() string {
	if len(e.Candidates) == 0 {
		return fmt.Sprintf("no launchable application matches %q; call desktop_apps to list installed applications", e.Query)
	}
	names := make([]string, 0, len(e.Candidates))
	for _, c := range e.Candidates {
		names = append(names, fmt.Sprintf("%s (%s)", c.Name, c.ID))
	}
	return fmt.Sprintf("application query %q is ambiguous; candidates: %s", e.Query, strings.Join(names, ", "))
}

// DefaultDirs returns the XDG application directories in precedence order.
func DefaultDirs() []string {
	var dirs []string
	home, _ := os.UserHomeDir()
	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" && home != "" {
		dataHome = filepath.Join(home, ".local", "share")
	}
	if dataHome != "" {
		dirs = append(dirs, filepath.Join(dataHome, "applications"))
	}
	dataDirs := os.Getenv("XDG_DATA_DIRS")
	if dataDirs == "" {
		dataDirs = "/usr/local/share:/usr/share"
	}
	for _, d := range strings.Split(dataDirs, ":") {
		d = strings.TrimSpace(d)
		if d != "" {
			dirs = append(dirs, filepath.Join(d, "applications"))
		}
	}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "share", "flatpak", "exports", "share", "applications"))
	}
	dirs = append(dirs,
		"/var/lib/flatpak/exports/share/applications",
		"/var/lib/snapd/desktop/applications",
	)
	return dedupeDirs(dirs)
}

func dedupeDirs(dirs []string) []string {
	seen := make(map[string]bool, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// List scans the default XDG application directories.
func List(includeHidden bool) ([]Entry, error) {
	return ListFromDirs(DefaultDirs(), includeHidden)
}

// ListFromDirs scans the provided application directories, with earlier
// directories taking precedence for duplicate desktop IDs.
func ListFromDirs(dirs []string, includeHidden bool) ([]Entry, error) {
	entries := make([]Entry, 0, 64)
	seenIDs := make(map[string]bool)
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		err = filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(d.Name()), ".desktop") {
				return nil
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return nil
			}
			id := strings.TrimSuffix(strings.ReplaceAll(filepath.ToSlash(rel), "/", "-"), ".desktop")
			if id == "" || seenIDs[id] {
				return nil
			}
			entry, ok, err := ParseDesktopFile(path, id)
			if err != nil || !ok {
				return nil
			}
			seenIDs[id] = true
			if !includeHidden && (entry.Hidden || entry.NoDisplay) {
				return nil
			}
			entries = append(entries, entry)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		ni := strings.ToLower(entries[i].Name)
		nj := strings.ToLower(entries[j].Name)
		if ni == nj {
			return entries[i].ID < entries[j].ID
		}
		return ni < nj
	})
	return entries, nil
}

// ParseDesktopFile parses a .desktop file's [Desktop Entry] group.
func ParseDesktopFile(path, id string) (Entry, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return Entry{}, false, err
	}
	defer f.Close()

	entry := Entry{ID: id, DesktopFile: path}
	values := make(map[string]string)
	section := ""
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if section != "Desktop Entry" {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.TrimSpace(val)
	}
	if err := scanner.Err(); err != nil {
		return Entry{}, false, err
	}
	if values["Type"] != "Application" {
		return Entry{}, false, nil
	}
	execLine := values["Exec"]
	if execLine == "" {
		return Entry{}, false, nil
	}
	if tryExec := values["TryExec"]; tryExec != "" {
		if !executableExists(tryExec) {
			return Entry{}, false, nil
		}
	}
	entry.NameDefault = values["Name"]
	entry.Name = localizedValue(values, "Name", entry.NameDefault)
	if entry.Name == "" {
		entry.Name = id
	}
	entry.Exec = execLine
	entry.Icon = values["Icon"]
	entry.Terminal = strings.EqualFold(values["Terminal"], "true")
	entry.StartupWMClass = values["StartupWMClass"]
	entry.Path = values["Path"]
	entry.Hidden = strings.EqualFold(values["Hidden"], "true")
	entry.NoDisplay = strings.EqualFold(values["NoDisplay"], "true")
	if cats := values["Categories"]; cats != "" {
		for _, c := range strings.Split(cats, ";") {
			c = strings.TrimSpace(c)
			if c != "" {
				entry.Categories = append(entry.Categories, c)
			}
		}
	}
	return entry, true, nil
}

func executableExists(name string) bool {
	if strings.ContainsRune(name, os.PathSeparator) {
		info, err := os.Stat(name)
		return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
	}
	_, err := exec.LookPath(name)
	return err == nil
}

func localizedValue(values map[string]string, base, fallback string) string {
	locales := []string{}
	for _, env := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		v := strings.TrimSpace(os.Getenv(env))
		if v == "" {
			continue
		}
		v = strings.TrimSuffix(v, ".UTF-8")
		v = strings.TrimSuffix(v, ".utf8")
		if i := strings.IndexAny(v, ".@"); i >= 0 {
			v = v[:i]
		}
		if v != "" {
			locales = append(locales, v)
		}
	}
	for _, loc := range locales {
		if v := values[base+"["+loc+"]"]; v != "" {
			return v
		}
		if i := strings.IndexByte(loc, '_'); i > 0 {
			if v := values[base+"["+loc[:i]+"]"]; v != "" {
				return v
			}
		}
	}
	if v := values[base]; v != "" {
		return v
	}
	return fallback
}

// SearchText returns a lower-cased haystack for query filtering.
func (e Entry) SearchText() string {
	return strings.ToLower(strings.Join([]string{
		e.ID, e.Name, e.NameDefault, e.Exec, e.StartupWMClass, strings.Join(e.Categories, " "),
	}, "\x00"))
}

// MatchesWindow reports whether the entry corresponds to an X11 window's class/instance.
func (e Entry) MatchesWindow(wmClass, instance string) bool {
	wc := strings.ToLower(strings.TrimSpace(wmClass))
	inst := strings.ToLower(strings.TrimSpace(instance))
	if wc == "" && inst == "" {
		return false
	}
	var candidates []string
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.TrimSuffix(s, ".desktop")
		if s != "" {
			candidates = append(candidates, s)
		}
	}
	add(e.StartupWMClass)
	add(e.ID)
	add(e.Name)
	add(e.NameDefault)
	if e.DesktopFile != "" {
		add(filepath.Base(e.DesktopFile))
	}
	if argv, err := ParseExec(e.Exec); err == nil && len(argv) > 0 {
		add(filepath.Base(argv[0]))
	}
	for _, c := range candidates {
		if c == wc || c == inst {
			return true
		}
	}
	return false
}

// Resolve finds a single application matching query by id, name, wm_class, or exec.
func Resolve(entries []Entry, query string) (Entry, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return Entry{}, &ResolveError{Query: query}
	}
	var exact, partial []Entry
	for _, e := range entries {
		fields := []string{e.ID, e.Name, e.NameDefault, e.StartupWMClass}
		isExact := false
		for _, f := range fields {
			if strings.ToLower(strings.TrimSpace(f)) == q {
				isExact = true
				break
			}
		}
		if isExact {
			exact = append(exact, e)
			continue
		}
		if strings.Contains(e.SearchText(), q) {
			partial = append(partial, e)
		}
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(exact) > 1 {
		return Entry{}, &ResolveError{Query: query, Candidates: exact, Ambiguous: true}
	}
	if len(partial) == 1 {
		return partial[0], nil
	}
	if len(partial) > 1 {
		return Entry{}, &ResolveError{Query: query, Candidates: partial, Ambiguous: true}
	}
	return Entry{}, &ResolveError{Query: query}
}

var fieldCodeTokens = map[string]bool{
	"%f": true, "%F": true, "%u": true, "%U": true,
	"%d": true, "%D": true, "%n": true, "%N": true,
	"%v": true, "%m": true,
}

// ParseExec tokenizes a desktop Exec value and removes file/URL field codes.
func ParseExec(execLine string) ([]string, error) {
	tokens, err := splitExec(execLine)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if fieldCodeTokens[tok] {
			continue
		}
		tok = strings.ReplaceAll(tok, "%%", "\x00")
		for code := range fieldCodeTokens {
			tok = strings.ReplaceAll(tok, code, "")
		}
		tok = strings.ReplaceAll(tok, "%i", "")
		tok = strings.ReplaceAll(tok, "%c", "")
		tok = strings.ReplaceAll(tok, "%k", "")
		tok = strings.ReplaceAll(tok, "\x00", "%")
		if tok == "" {
			continue
		}
		out = append(out, tok)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("desktop Exec has no executable command: %q", execLine)
	}
	return out, nil
}

// BuildCommand returns the argv to execute for entry, including extra args and
// terminal wrapping when Terminal=true.
func BuildCommand(entry Entry, extraArgs []string) ([]string, error) {
	argv, err := ParseExec(entry.Exec)
	if err != nil {
		return nil, err
	}
	// Expand %c and %k with entry metadata; ParseExec stripped them above, so
	// handle the raw tokens here for entries that rely on them.
	rawTokens, err := splitExec(entry.Exec)
	if err == nil && (strings.Contains(entry.Exec, "%c") || strings.Contains(entry.Exec, "%k") || strings.Contains(entry.Exec, "%i")) {
		expanded := make([]string, 0, len(rawTokens))
		for _, tok := range rawTokens {
			if fieldCodeTokens[tok] {
				continue
			}
			switch tok {
			case "%c":
				if entry.Name != "" {
					expanded = append(expanded, entry.Name)
				}
				continue
			case "%k":
				if entry.DesktopFile != "" {
					expanded = append(expanded, entry.DesktopFile)
				}
				continue
			case "%i":
				if entry.Icon != "" {
					expanded = append(expanded, "--icon", entry.Icon)
				}
				continue
			}
			tok = strings.ReplaceAll(tok, "%%", "\x00")
			tok = strings.ReplaceAll(tok, "%c", entry.Name)
			tok = strings.ReplaceAll(tok, "%k", entry.DesktopFile)
			for code := range fieldCodeTokens {
				tok = strings.ReplaceAll(tok, code, "")
			}
			tok = strings.ReplaceAll(tok, "%i", "")
			tok = strings.ReplaceAll(tok, "\x00", "%")
			if tok != "" {
				expanded = append(expanded, tok)
			}
		}
		if len(expanded) > 0 {
			argv = expanded
		}
	}
	argv = append(argv, extraArgs...)
	if entry.Terminal {
		return wrapTerminal(argv)
	}
	return argv, nil
}

func wrapTerminal(argv []string) ([]string, error) {
	if _, err := exec.LookPath("xfce4-terminal"); err == nil {
		return append([]string{"xfce4-terminal", "-x"}, argv...), nil
	}
	if _, err := exec.LookPath("x-terminal-emulator"); err == nil {
		return append([]string{"x-terminal-emulator", "-e"}, argv...), nil
	}
	if _, err := exec.LookPath("xterm"); err == nil {
		return append([]string{"xterm", "-e"}, argv...), nil
	}
	return nil, fmt.Errorf("desktop entry requires a terminal but no supported terminal emulator was found")
}

// Start launches entry detached from the server process and returns its PID.
func Start(entry Entry, extraArgs []string) (int, error) {
	argv, err := BuildCommand(entry, extraArgs)
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if entry.Path != "" {
		cmd.Dir = entry.Path
	}
	cmd.Env = os.Environ()
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start %q: %w", argv[0], err)
	}
	pid := cmd.Process.Pid
	go func() {
		_ = cmd.Wait()
	}()
	return pid, nil
}

func splitExec(s string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	inToken := false
	var quote rune
	escaped := false
	flush := func() {
		if inToken {
			tokens = append(tokens, cur.String())
			cur.Reset()
			inToken = false
		}
	}
	for _, r := range s {
		if escaped {
			cur.WriteRune(r)
			inToken = true
			escaped = false
			continue
		}
		if quote != 0 {
			if r == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if r == quote {
				quote = 0
				inToken = true
				continue
			}
			cur.WriteRune(r)
			inToken = true
			continue
		}
		switch r {
		case '\\':
			escaped = true
			inToken = true
		case '\'', '"':
			quote = r
			inToken = true
		case ' ', '\t', '\n':
			flush()
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote in desktop Exec %q", s)
	}
	flush()
	return tokens, nil
}
