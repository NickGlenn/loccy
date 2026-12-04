// Command loccy counts lines of code in files, folders and globs.
//
// Usage:
//
//	loccy [-no-blank] [-no-comments] [-report total|files|ext|breakdown]
//	      [-x PATTERN]... [-gitignore=false] [PATH|GLOB...]
//
// Defaults come from loccy.toml in the current folder, if present:
//
//	paths = ["src/", "tests/", "example/**/*.c"]
//	exclude = ["vendor/", "*.gen.go"]
//	report = "breakdown"
//	no_blank = true
//	no_comments = false
//	gitignore = true
//
// Flags and path arguments override the file, except -x, which adds to its
// exclude list.
//
// Folders are searched recursively, skipping hidden entries such as .git.
// Globs support ** for any number of directories, e.g. "src/**/*.go".
// Binary files are skipped. Files inside folders and glob matches are
// skipped if they match an exclude pattern or a .gitignore rule; paths named
// directly are always counted, including everything in a named folder.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/bmatcuk/doublestar/v4"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"
	ignore "github.com/sabhiram/go-gitignore"
)

// commentSyntax describes how a language writes comments.
type commentSyntax struct {
	line       []string // line comment prefixes
	blockStart string
	blockEnd   string
}

var (
	cStyle    = commentSyntax{line: []string{"//"}, blockStart: "/*", blockEnd: "*/"}
	hashStyle = commentSyntax{line: []string{"#"}}
	luaStyle  = commentSyntax{line: []string{"--"}, blockStart: "--[[", blockEnd: "]]"}
	sqlStyle  = commentSyntax{line: []string{"--"}, blockStart: "/*", blockEnd: "*/"}
	htmlStyle = commentSyntax{blockStart: "<!--", blockEnd: "-->"}
	cssStyle  = commentSyntax{blockStart: "/*", blockEnd: "*/"}
	pyStyle   = commentSyntax{line: []string{"#"}, blockStart: `"""`, blockEnd: `"""`}
)

var syntaxByExt = map[string]commentSyntax{
	".c": cStyle, ".h": cStyle, ".cc": cStyle, ".cpp": cStyle, ".cxx": cStyle, ".hpp": cStyle,
	".go": cStyle, ".rs": cStyle, ".java": cStyle, ".kt": cStyle, ".swift": cStyle, ".cs": cStyle,
	".js": cStyle, ".jsx": cStyle, ".ts": cStyle, ".tsx": cStyle, ".mjs": cStyle, ".d": cStyle,
	".zig": cStyle, ".glsl": cStyle, ".hlsl": cStyle, ".wgsl": cStyle, ".scss": cStyle,
	".css": cssStyle,
	".sh":  hashStyle, ".bash": hashStyle, ".zsh": hashStyle, ".rb": hashStyle, ".pl": hashStyle,
	".yaml": hashStyle, ".yml": hashStyle, ".toml": hashStyle, ".gd": hashStyle, ".cmake": hashStyle,
	".py":   pyStyle,
	".lua":  luaStyle,
	".sql":  sqlStyle,
	".html": htmlStyle, ".xml": htmlStyle, ".svelte": htmlStyle, ".vue": htmlStyle, ".md": htmlStyle,
}

// stats holds the line counts of one file or a group of files.
type stats struct{ files, blank, comment, code int }

func (s *stats) add(o stats) {
	s.files += o.files
	s.blank += o.blank
	s.comment += o.comment
	s.code += o.code
}

type file struct {
	path string
	stats
}

var reports = []string{"total", "files", "ext", "breakdown"}

// config is loccy.toml. Its values are the defaults that flags and path
// arguments override.
type config struct {
	Paths      []string `toml:"paths"`
	Report     string   `toml:"report"`
	NoBlank    bool     `toml:"no_blank"`
	NoComments bool     `toml:"no_comments"`
	Exclude    []string `toml:"exclude"`
	Gitignore  bool     `toml:"gitignore"`
}

// listFlag is a flag that can be given more than once.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ", ") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	cfg := config{Report: "ext", Gitignore: true}
	if md, err := toml.DecodeFile("loccy.toml", &cfg); err == nil {
		if keys := md.Undecoded(); len(keys) > 0 {
			fatalf("loccy.toml: unknown key %q", keys[0].String())
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		fatalf("%v", err)
	}

	noBlank := flag.Bool("no-blank", cfg.NoBlank, "don't count blank lines")
	noComments := flag.Bool("no-comments", cfg.NoComments, "don't count comment-only lines")
	report := flag.String("report", cfg.Report, "report to print:\n"+
		"  total      just the line count\n"+
		"  files      lines per file\n"+
		"  ext        files and lines per extension\n"+
		"  breakdown  code, comment and blank lines")
	gitignore := flag.Bool("gitignore", cfg.Gitignore, "skip files ignored by .gitignore")
	excludes := listFlag(cfg.Exclude)
	flag.Var(&excludes, "x", "skip files matching a .gitignore-style `pattern` (repeatable)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: loccy [flags] [PATH|GLOB...]\n\nexample: loccy -no-blank -report files src/ tests/ 'example/**/*.c'\n\n"+
			"Settings in ./loccy.toml (paths, exclude, report, no_blank, no_comments,\n"+
			"gitignore) are used as defaults; flags and path arguments override them,\n"+
			"and -x adds to exclude.\n\nflags:")
		flag.PrintDefaults()
	}
	flag.Parse()
	paths := flag.Args()
	if len(paths) == 0 {
		paths = cfg.Paths
	}
	if len(paths) == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if !slices.Contains(reports, *report) {
		fatalf("unknown report %q (want one of %s)", *report, strings.Join(reports, ", "))
	}

	// Collect files from every argument, deduplicated so overlapping arguments
	// don't double count.
	cwd, err := os.Getwd()
	if err != nil {
		fatalf("%v", err)
	}
	ig := &ignorer{cwd: cwd, gitignore: *gitignore, dirs: map[string]*ignoreDir{}}
	if len(excludes) > 0 {
		ig.excludes = ignore.CompileIgnoreLines(excludes...)
	}
	seen := map[string]string{} // absolute path -> path as shown
	for _, arg := range paths {
		if err := collect(arg, seen, ig); err != nil {
			fatalf("%s: %v", arg, err)
		}
	}

	var files []file
	var total stats
	for _, path := range seen {
		s, err := countFile(path)
		if err != nil {
			fatalf("%v", err)
		}
		if s.files == 0 {
			continue // binary
		}
		// Excluded categories are dropped here so every report agrees on the total.
		if *noBlank {
			s.blank = 0
		}
		if *noComments {
			s.comment = 0
		}
		files = append(files, file{path, s})
		total.add(s)
	}

	switch *report {
	case "total":
		fmt.Println(total.lines())
	case "files":
		slices.SortFunc(files, func(a, b file) int { return cmp.Or(b.lines()-a.lines(), strings.Compare(a.path, b.path)) })
		rows := make([][]string, 0, len(files)+1)
		for _, f := range files {
			rows = append(rows, []string{f.path, num(f.lines())})
		}
		rows = append(rows, []string{"total", num(total.lines())})
		printTable([]string{"file", "lines"}, rows)
	case "ext":
		byExt := map[string]*stats{}
		for _, f := range files {
			ext := filepath.Ext(f.path)
			if ext == "" {
				ext = "(none)"
			}
			if byExt[ext] == nil {
				byExt[ext] = &stats{}
			}
			byExt[ext].add(f.stats)
		}
		exts := slices.Collect(maps.Keys(byExt))
		slices.SortFunc(exts, func(a, b string) int { return cmp.Or(byExt[b].lines()-byExt[a].lines(), strings.Compare(a, b)) })
		rows := make([][]string, 0, len(exts)+1)
		for _, ext := range exts {
			rows = append(rows, []string{ext, num(byExt[ext].files), num(byExt[ext].lines())})
		}
		rows = append(rows, []string{"total", num(total.files), num(total.lines())})
		printTable([]string{"ext", "files", "lines"}, rows)
	case "breakdown":
		rows := [][]string{{"code", num(total.code), pct(total.code, total.lines())}}
		if !*noComments {
			rows = append(rows, []string{"comment", num(total.comment), pct(total.comment, total.lines())})
		}
		if !*noBlank {
			rows = append(rows, []string{"blank", num(total.blank), pct(total.blank, total.lines())})
		}
		rows = append(rows, []string{"total", num(total.lines()), pct(total.lines(), total.lines())})
		printTable([]string{"lines", "count", "%"}, rows)
	}
}

func (s stats) lines() int { return s.blank + s.comment + s.code }

var (
	headerStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212")).Padding(0, 1)
	cellStyle   = lipgloss.NewStyle().Padding(0, 1)
	totalStyle  = cellStyle.Bold(true)
)

// printTable prints rows under headers. The last row is the total and is
// bolded; every column after the first holds numbers and is right aligned.
func printTable(headers []string, rows [][]string) {
	t := table.New().
		Border(lipgloss.RoundedBorder()).
		BorderStyle(lipgloss.NewStyle().Foreground(lipgloss.Color("240"))).
		Headers(headers...).
		Rows(rows...).
		StyleFunc(func(row, col int) lipgloss.Style {
			s := cellStyle
			switch row {
			case table.HeaderRow:
				s = headerStyle
			case len(rows) - 1:
				s = totalStyle
			}
			if col > 0 {
				s = s.Align(lipgloss.Right)
			}
			return s
		})
	fmt.Println(t)
}

// num formats n with thousands separators.
func num(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func pct(n, of int) string {
	if of == 0 {
		return "0.0%"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(of))
}

// collect adds the files named by arg to seen, keyed by absolute path.
// Files found inside folders or by globs are skipped if ig ignores them,
// unless the folder (or the glob's fixed folder prefix) is itself ignored:
// naming it directly means count what's in it. arg is a file, a folder
// (searched recursively, skipping hidden entries) or a glob.
func collect(arg string, seen map[string]string, ig *ignorer) error {
	add := func(path string) {
		abs, err := filepath.Abs(path)
		if err != nil {
			abs = path
		}
		if _, ok := seen[abs]; !ok {
			seen[abs] = filepath.Clean(path)
		}
	}

	info, err := os.Stat(arg)
	if err != nil {
		// Not an existing path, so treat it as a glob.
		if !doublestar.ValidatePattern(filepath.ToSlash(arg)) {
			return fmt.Errorf("invalid glob")
		}
		base, pattern := doublestar.SplitPattern(filepath.ToSlash(arg))
		if base != "." && ig.ignored(base, true) {
			ig = &ignorer{}
		}
		matched := false
		err := doublestar.GlobWalk(os.DirFS(base), pattern, func(path string, d fs.DirEntry) error {
			matched = true
			if path := filepath.Join(base, path); !d.IsDir() && !ig.ignored(path, false) {
				add(path)
			}
			return nil
		})
		if err == nil && !matched {
			err = fmt.Errorf("no such file, folder or glob match")
		}
		return err
	}
	if !info.IsDir() {
		add(arg)
		return nil
	}
	if ig.ignored(arg, true) {
		ig = &ignorer{}
	}
	return filepath.WalkDir(arg, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != arg && (strings.HasPrefix(d.Name(), ".") || ig.ignored(path, d.IsDir())) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			add(path)
		}
		return nil
	})
}

// ignorer decides which files to skip, from exclude patterns and .gitignore
// files.
type ignorer struct {
	excludes  *ignore.GitIgnore // matched against paths relative to cwd; nil if none
	cwd       string
	gitignore bool
	dirs      map[string]*ignoreDir // absolute dir -> its .gitignore info
}

type ignoreDir struct {
	rules    *ignore.GitIgnore // the dir's .gitignore; nil if none
	repoRoot bool              // the dir contains .git
}

func (ig *ignorer) dir(d string) *ignoreDir {
	if info, ok := ig.dirs[d]; ok {
		return info
	}
	info := &ignoreDir{}
	if rules, err := ignore.CompileIgnoreFile(filepath.Join(d, ".gitignore")); err == nil {
		info.rules = rules
	}
	if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
		info.repoRoot = true
	}
	ig.dirs[d] = info
	return info
}

// ignored reports whether path matches an exclude pattern or, inside a git
// repository, a .gitignore rule. The nearest .gitignore with a matching rule
// decides, so deeper files override shallower ones.
func (ig *ignorer) ignored(path string, isDir bool) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	suffix := "" // a trailing slash lets dir-only rules like "build/" match
	if isDir {
		suffix = "/"
	}
	if ig.excludes != nil {
		if rel, err := filepath.Rel(ig.cwd, abs); err == nil && ig.excludes.MatchesPath(filepath.ToSlash(rel)+suffix) {
			return true
		}
	}
	if !ig.gitignore {
		return false
	}

	// Dirs from the file's folder up to the repository root. Outside a
	// repository, .gitignore files don't apply.
	var chain []string
	for d := filepath.Dir(abs); ; {
		chain = append(chain, d)
		if ig.dir(d).repoRoot {
			break
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false
		}
		d = parent
	}
	for _, d := range chain {
		rules := ig.dir(d).rules
		if rules == nil {
			continue
		}
		rel, err := filepath.Rel(d, abs)
		if err != nil {
			continue
		}
		if matched, how := rules.MatchesPathHow(filepath.ToSlash(rel) + suffix); how != nil {
			return matched
		}
	}
	return false
}

// countFile counts the blank, comment-only and code lines in path. Comment
// detection is line based and only works for extensions in syntaxByExt: a line
// is a comment if it is entirely inside a comment. Comment markers inside
// string literals are not recognized. Binary files (a NUL byte in the first
// 8 KiB) return zero stats, including files.
func countFile(path string) (stats, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return stats{}, err
	}
	if bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0 {
		return stats{}, nil
	}
	s := stats{files: 1}

	syntax, known := syntaxByExt[strings.ToLower(filepath.Ext(path))]
	inBlock := false

	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			s.blank++
			continue
		}
		if known {
			var isComment bool
			isComment, inBlock = commentOnly(line, syntax, inBlock)
			if isComment {
				s.comment++
				continue
			}
		}
		s.code++
	}
	return s, sc.Err()
}

// commentOnly reports whether a trimmed, non-empty line contains only comments,
// and whether a block comment is still open at the end of the line.
func commentOnly(line string, s commentSyntax, inBlock bool) (bool, bool) {
	for line != "" {
		if inBlock {
			end := strings.Index(line, s.blockEnd)
			if end < 0 {
				return true, true
			}
			line = strings.TrimSpace(line[end+len(s.blockEnd):])
			inBlock = false
			continue
		}
		if s.blockStart != "" && strings.HasPrefix(line, s.blockStart) {
			line = line[len(s.blockStart):]
			inBlock = true
			continue
		}
		for _, p := range s.line {
			if strings.HasPrefix(line, p) {
				return true, false
			}
		}
		// Code on this line. Still track a block comment opened after the code.
		if s.blockStart != "" {
			if start := strings.Index(line, s.blockStart); start >= 0 {
				rest := line[start+len(s.blockStart):]
				return false, !strings.Contains(rest, s.blockEnd)
			}
		}
		return false, false
	}
	return true, inBlock
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "loccy: "+format+"\n", args...)
	os.Exit(1)
}
