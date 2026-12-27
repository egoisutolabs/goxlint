// Package cli implements the goxlint command. Repositories that vendor their own
// rules build a binary that registers them:
//
//	package main
//
//	import (
//		"github.com/egoisutolabs/goxlint/cli"
//		"example.com/repo/tools/goxlint/antislop"
//	)
//
//	func main() { cli.Main(antislop.Plugin) }
package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	goformat "go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/internal/config"
	"github.com/egoisutolabs/goxlint/internal/engine"
	"github.com/egoisutolabs/goxlint/internal/lintrun"
	"github.com/egoisutolabs/goxlint/internal/output"
)

// Main runs goxlint with the given plugins and exits.
func Main(plugins ...goxlint.Plugin) {
	os.Exit(Run(os.Args[1:], os.Stdout, os.Stderr, plugins...))
}

// Run runs goxlint and returns the exit code: 0 success, 1 lint failure,
// 2 usage or operational error (including incomplete loading).
// With --stdin-filename, it reads source from os.Stdin.
// The lsp subcommand reads JSON-RPC from os.Stdin and writes it to stdout.
// lsp returns 0 after a clean shutdown and exit, and 1 on a protocol or flag error.
func Run(args []string, stdout, stderr io.Writer, plugins ...goxlint.Plugin) int {
	return run(args, os.Stdin, stdout, stderr, plugins...)
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, plugins ...goxlint.Plugin) int {
	reg := config.NewRegistry(plugins...)
	if len(args) > 0 {
		switch args[0] {
		case "rules":
			return listRulesCommand(args[1:], stdout, stderr, reg)
		case "init":
			return initConfig(args[1:], stdout, stderr, reg)
		case "lsp":
			return lspCommand(args[1:], stdin, stdout, stderr, reg)
		}
	}
	code, err := lint(args, stdin, stdout, stderr, reg)
	if err != nil {
		fmt.Fprintln(stderr, "goxlint:", err)
		return 2
	}
	return code
}

const maxFixPasses = 10

type fixedFile struct {
	format   bool
	rejected bool
	ruleIDs  []string
}

type severityFlag struct {
	sev  string
	list *[][2]string
}

func (f severityFlag) String() string { return "" }
func (f severityFlag) Set(v string) error {
	*f.list = append(*f.list, [2]string{f.sev, v})
	return nil
}

func lint(args []string, stdin io.Reader, stdout, stderr io.Writer, reg *config.Registry) (int, error) {
	fs := flag.NewFlagSet("goxlint", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		chdir         = fs.String("C", "", "change to `dir` before loading config and packages; -c selects the config file")
		configPath    = fs.String("c", "", "path to config file (default: nearest "+config.FileName+")")
		stdinFilename = fs.String("stdin-filename", "", "read stdin as this Go file; with fixes, write source to stdout")
		format        = fs.String("format", "default", "output format: "+strings.Join(output.Formats, ", "))
		fix           = fs.Bool("fix", false, "apply safe fixes")
		fixSuggest    = fs.Bool("fix-suggestions", false, "apply safe and suggested fixes")
		fixDangerous  = fs.Bool("fix-dangerously", false, "apply all fixes, including dangerous ones")
		timing        = fs.Bool("timing", false, "show the 10 slowest rules and load time on stderr")
		quiet         = fs.Bool("quiet", false, "report errors only")
		denyWarnings  = fs.Bool("deny-warnings", false, "exit with 1 when there are warnings")
		maxWarnings   = fs.Int("max-warnings", -1, "exit with 1 when warnings exceed this number")
		tags          = fs.String("tags", "", "comma-separated build tags for type-aware loading, as in go build -tags")
		unused        = fs.String("report-unused-suppressions", "", "unused suppression severity: off, warn, error (default: config or warn)")
		overrides     [][2]string
	)
	fs.Var(severityFlag{"error", &overrides}, "D", "deny a rule or category (repeatable)")
	fs.Var(severityFlag{"warn", &overrides}, "W", "warn on a rule or category (repeatable)")
	fs.Var(severityFlag{"off", &overrides}, "A", "allow (disable) a rule or category (repeatable)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: goxlint [flags] [packages]\n       goxlint rules\n       goxlint init\n       goxlint lsp    experimental language server over stdio\n\nflags:")
		fs.PrintDefaults()
	}

	// Allow flags after package patterns, like oxlint.
	var patterns []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0, nil
			}
			return 2, nil
		}
		if fs.NArg() == 0 {
			break
		}
		patterns = append(patterns, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if err := output.ValidateFormat(*format); err != nil {
		return 0, err
	}
	stdinSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "stdin-filename" {
			stdinSet = true
		}
	})
	if stdinSet && (*stdinFilename == "" || len(patterns) > 0) {
		return 0, fmt.Errorf("--stdin-filename needs a filename and cannot be used with patterns")
	}

	// -C is applied before config discovery. Patterns and output paths are
	// relative to that directory, as with go -C.
	cwd, err := workingDir(fs, *chdir)
	if err != nil {
		return 0, err
	}
	cfg, root, err := lintrun.LoadConfig(*configPath, cwd)
	if err != nil {
		return 0, err
	}
	if err := lintrun.ApplySeverityFlags(cfg, overrides); err != nil {
		return 0, err
	}
	var unusedSet bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "report-unused-suppressions" {
			unusedSet = true
		}
	})
	if unusedSet {
		if _, err := config.ParseSeverity(*unused); err != nil {
			return 0, fmt.Errorf("report-unused-suppressions: %w", err)
		}
		cfg.ReportUnusedSuppressions = *unused
	}
	resolved, err := config.Resolve(cfg, reg, root)
	if err != nil {
		return 0, err
	}

	maxFix := goxlint.FixNone
	switch {
	case *fixDangerous:
		maxFix = goxlint.FixDangerous
	case *fixSuggest:
		maxFix = goxlint.FixSuggestion
	case *fix:
		maxFix = goxlint.FixSafe
	}

	typed := resolved.AnyOverrideNeedsTypes(reg) || slices.ContainsFunc(resolved.AllRules(), func(r *goxlint.Rule) bool { return r.Meta.NeedsTypes || r.Meta.NeedsSSA })
	opts := engine.LoadOptions{Dir: cwd, Patterns: patterns, Typed: typed, Tags: lintrun.SplitTags(*tags), Ignore: resolved.Ignored}
	var stdinPath string
	var stdinSrc []byte
	stdinIgnored := false
	if stdinSet {
		stdinPath, err = lintrun.ResolvePath(cwd, *stdinFilename)
		if err != nil {
			return 0, err
		}
		stdinSrc, err = io.ReadAll(stdin)
		if err != nil {
			return 0, fmt.Errorf("read stdin: %w", err)
		}
		opts.Overlay = map[string][]byte{stdinPath: stdinSrc}
		opts.Patterns = []string{stdinPath}
		stdinIgnored = resolved.Ignored(stdinPath, false)
		// Syntax loading needs sibling files for package rules. An unsaved file
		// in a new directory can still be parsed on its own.
		if !typed {
			if info, err := os.Stat(filepath.Dir(stdinPath)); err == nil && info.IsDir() {
				opts.Patterns = append(opts.Patterns, filepath.Dir(stdinPath))
			}
		}
	}
	selected := func(name string) bool { return stdinPath == "" || name == stdinPath }
	writeSource := func(name string, src []byte) error {
		if stdinSet {
			if name != stdinPath {
				return fmt.Errorf("cannot write a different file while fixing stdin: %s", name)
			}
			opts.Overlay[name] = src
			return nil
		}
		return os.WriteFile(name, src, 0o644)
	}
	rulesFor := func(name string) []engine.ConfiguredRule { return resolved.RulesFor(name, reg) }

	start := time.Now()
	var loadTime time.Duration
	load := func() ([]engine.File, []error) {
		if stdinIgnored {
			return nil, nil
		}
		if !*timing {
			return engine.Load(opts)
		}
		start := time.Now()
		files, errs := engine.Load(opts)
		loadTime += time.Since(start)
		return files, errs
	}
	knownRules := make(map[string]bool, len(reg.IDs))
	for _, id := range reg.IDs {
		knownRules[id] = true
	}
	lintOpts := engine.LintOptions{ReportUnusedSuppressions: resolved.ReportUnusedSuppressions, KnownRules: knownRules}
	var ruleTimes map[string]time.Duration
	if *timing {
		ruleTimes = make(map[string]time.Duration)
		lintOpts.Timing = true
		lintOpts.OnTiming = func(measured map[string]time.Duration) {
			for id, elapsed := range measured {
				ruleTimes[id] += elapsed
			}
		}
	}
	var files []engine.File
	var loadErrs []error
	var results [][]engine.Diagnostic
	if stdinSet {
		req := lintrun.Request{
			Dir:        cwd,
			Filename:   *stdinFilename,
			Source:     stdinSrc,
			ConfigPath: *configPath,
			Tags:       lintrun.SplitTags(*tags),
			Overrides:  overrides,
			Registry:   reg,
			Timing:     *timing,
			OnTiming:   lintOpts.OnTiming,
		}
		if unusedSet {
			req.ReportUnusedSuppressions = *unused
		}
		result, err := lintrun.Lint(req)
		if err != nil {
			return 0, err
		}
		files, loadErrs, results = result.Files, result.LoadErrors, result.AllResults
		if *timing {
			loadTime += result.LoadTime
		}
	} else {
		files, loadErrs = load()
		results = engine.LintAll(files, rulesFor, lintOpts)
	}

	fixFailed := false
	if maxFix != goxlint.FixNone {
		fixed, passes := 0, 0
		fixedFiles := map[string]*fixedFile{}
		for passes < maxFixPasses {
			appliedInPass := 0
			for i, f := range files {
				// An incomplete package may leave rules without the context needed for safe fixes.
				if f.Incomplete || !selected(f.Filename) {
					continue
				}
				state := fixedFiles[f.Filename]
				if state != nil && state.rejected {
					continue
				}
				src, applied := engine.ApplyFixes(f.Source, results[i], maxFix)
				if len(applied) == 0 {
					continue
				}
				if state == nil {
					original, err := goformat.Source(f.Source)
					state = &fixedFile{format: err == nil && bytes.Equal(original, f.Source)}
					fixedFiles[f.Filename] = state
				}
				ids := fixRuleIDs(applied)
				// Validate each pass before writing, but leave formatting until the end.
				if err := validateFixedSource(f.Filename, src); err != nil {
					reportInvalidFix(stderr, f.Filename, ids, err)
					state.rejected, fixFailed = true, true
					continue
				}
				if err := writeSource(f.Filename, src); err != nil {
					return 0, err
				}
				state.ruleIDs = ids
				appliedInPass += len(applied)
			}
			if appliedInPass == 0 {
				break
			}
			fixed += appliedInPass
			passes++
			files, loadErrs = load()
			results = engine.LintAll(files, rulesFor, lintOpts)
		}
		formatted := false
		for _, f := range files {
			state := fixedFiles[f.Filename]
			if f.Incomplete || !selected(f.Filename) || state == nil || !state.format || len(state.ruleIDs) == 0 {
				continue
			}
			src, err := goformat.Source(f.Source)
			if err != nil {
				reportInvalidFix(stderr, f.Filename, state.ruleIDs, err)
				state.rejected, fixFailed = true, true
				continue
			}
			if bytes.Equal(src, f.Source) {
				continue
			}
			if err := writeSource(f.Filename, src); err != nil {
				return 0, err
			}
			formatted = true
		}
		if formatted {
			files, loadErrs = load()
			results = engine.LintAll(files, rulesFor, lintOpts)
		}
		if fixed > 0 {
			fmt.Fprintf(stderr, "Applied %d fix(es) in %d pass(es).\n", fixed, passes)
		}
		if passes == maxFixPasses {
			// Check the final diagnostics without writing an eleventh pass.
			var unstable []string
			for i, f := range files {
				if f.Incomplete || !selected(f.Filename) || (fixedFiles[f.Filename] != nil && fixedFiles[f.Filename].rejected) {
					continue
				}
				if _, applied := engine.ApplyFixes(f.Source, results[i], maxFix); len(applied) > 0 {
					unstable = append(unstable, f.Filename)
				}
			}
			if len(unstable) > 0 {
				slices.Sort(unstable)
				fmt.Fprintf(stderr, "goxlint: warning: fixes did not stabilize after %d passes in files: %q\n", passes, unstable)
			}
		}
	}

	for _, e := range loadErrs {
		fmt.Fprintln(stderr, "goxlint: load:", e)
	}

	var diags []engine.Diagnostic
	sources := map[string][]byte{}
	warnings, errs := 0, 0
	fileCount := 0
	for i, ds := range results {
		if selected(files[i].Filename) {
			fileCount++
		}
		for _, d := range ds {
			if !selected(files[i].Filename) && !d.IsInternalError() {
				continue
			}
			if d.Severity == engine.Warn {
				warnings++
				if *quiet {
					continue
				}
			} else {
				errs++
			}
			diags = append(diags, d)
		}
		sources[files[i].Filename] = files[i].Source
	}

	diagnosticOut := stdout
	stdinFix := stdinSet && maxFix != goxlint.FixNone
	if stdinFix {
		diagnosticOut = stderr
	}
	// GitHub code scanning reads SARIF paths from the repository root.
	// The search starts in the directory of the run, after -C.
	// With no .git marker, keep that directory.
	outputRoot := cwd
	if *format == "sarif" {
		if repo := lintrun.RepoRoot(cwd); repo != "" {
			outputRoot = repo
		}
	}
	p := &output.Printer{W: diagnosticOut, Format: *format, Color: colorEnabled(diagnosticOut), Root: outputRoot, Sources: sources}
	// AllRules omits rules that only an override enables, and it still counts a
	// rule that overrides disable for every file in the run.
	rulesRun := enabledRules(files, selected, rulesFor)
	if *format == "sarif" {
		p.Rules = maps.Clone(rulesRun)
		// Supporting-file failures can name rules disabled for the stdin file.
		for _, d := range diags {
			if rule := reg.Rules[d.RuleID]; rule != nil {
				p.Rules[d.RuleID] = rule.Meta
			}
		}
		if lintOpts.ReportUnusedSuppressions != engine.Off {
			p.Rules[engine.UnusedSuppressionRuleID] = goxlint.Meta{
				Description: "Report unused suppression targets.", Category: goxlint.Correctness,
			}
		}
	}
	if err := p.Print(diags); err != nil {
		return 0, err
	}
	if *format == "" || *format == "default" {
		ruleCount := len(rulesRun)
		fmt.Fprintf(diagnosticOut, "\nFound %d warning%s and %d error%s.\nFinished in %s on %d file%s with %d rule%s using %d threads (%s mode).\n",
			warnings, plural(warnings), errs, plural(errs), time.Since(start).Round(time.Millisecond),
			fileCount, plural(fileCount), ruleCount, plural(ruleCount), runtime.GOMAXPROCS(0), mode(typed))
	}

	if *timing {
		printTiming(stderr, ruleTimes, loadTime, typed)
	}
	if stdinFix {
		if _, err := stdout.Write(opts.Overlay[stdinPath]); err != nil {
			return 0, err
		}
	}

	switch {
	case len(loadErrs) > 0 || fixFailed:
		return 2, nil
	case errs > 0, *denyWarnings && warnings > 0, *maxWarnings >= 0 && warnings > *maxWarnings:
		return 1, nil
	}
	return 0, nil
}

func validateFixedSource(filename string, src []byte) error {
	fset := token.NewFileSet()
	_, err := parser.ParseFile(fset, filename, src, parser.ParseComments|parser.SkipObjectResolution)
	var parseErrors scanner.ErrorList
	if errors.As(err, &parseErrors) {
		// Parser errors retain byte offsets even when //line changes their positions.
		fset.Iterate(func(file *token.File) bool {
			for _, e := range parseErrors {
				e.Pos = fset.PositionFor(file.Pos(e.Pos.Offset), false)
			}
			return false
		})
		parseErrors.Sort()
	}
	return err
}

func fixRuleIDs(applied []engine.Diagnostic) []string {
	ids := make([]string, 0, len(applied))
	for _, d := range applied {
		ids = append(ids, d.RuleID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func reportInvalidFix(w io.Writer, filename string, ids []string, err error) {
	fmt.Fprintf(w, "goxlint: fix: %s: fixes from %s produced invalid Go; file not written: %v\n", filepath.ToSlash(filename), strings.Join(ids, ", "), err)
}

func listRules(w io.Writer, reg *config.Registry) int {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RULE\tCATEGORY\tSCOPE\tFIX\tTYPES\tDESCRIPTION")
	for _, id := range reg.IDs {
		m := reg.Rules[id].Meta
		scope := ruleScope(reg.Rules[id])
		types := ""
		if m.NeedsTypes || m.NeedsSSA {
			types = "yes"
		}
		fix := ""
		if m.Fixable != goxlint.FixNone {
			fix = m.Fixable.String()
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", id, m.Category, scope, fix, types, m.Description)
	}
	tw.Flush()
	fmt.Fprintf(w, "\n%d rules.\n", len(reg.IDs))
	return 0
}

func listRulesCommand(args []string, stdout, stderr io.Writer, reg *config.Registry) int {
	fs := flag.NewFlagSet("goxlint rules", flag.ContinueOnError)
	fs.SetOutput(stderr)
	format := fs.String("format", "table", "output format: table or json")
	chdir := fs.String("C", "", "change to `dir` before reading the config file; -c selects the config file")
	configPath := fs.String("c", "", "config file for resolved rule severity in JSON output")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: goxlint rules [--format table|json] [-C dir] [-c path]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "goxlint rules: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *format != "table" && *format != "json" {
		fmt.Fprintf(stderr, "goxlint rules: unknown format %q (use table or json)\n", *format)
		return 2
	}
	if *format == "table" {
		configFlagSet := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "c" {
				configFlagSet = true
			}
		})
		if configFlagSet {
			fmt.Fprintln(stderr, "goxlint rules: -c is only supported with --format json")
			return 2
		}
	}
	dir, err := workingDir(fs, *chdir)
	if err != nil {
		fmt.Fprintln(stderr, "goxlint:", err)
		return 2
	}
	if *format == "table" {
		return listRules(stdout, reg)
	}
	resolved, err := lintrun.ResolveRulesConfig(*configPath, dir, reg)
	if err != nil {
		fmt.Fprintln(stderr, "goxlint:", err)
		return 2
	}
	return listRulesJSON(stdout, stderr, reg, resolved)
}

// repoRoot keeps the helper name that package tests call.
var repoRoot = lintrun.RepoRoot

// workingDir is the directory for this run. -C is resolved before config
// discovery so a relative config path starts in that directory.
func workingDir(fs *flag.FlagSet, chdir string) (string, error) {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "C" {
			set = true
		}
	})
	if !set {
		return os.Getwd()
	}
	if chdir == "" {
		return "", errors.New("-C: directory is empty")
	}
	dir, err := filepath.Abs(chdir)
	if err != nil {
		return "", fmt.Errorf("-C: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("-C: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("-C: %s is not a directory", chdir)
	}
	return dir, nil
}

type ruleJSON struct {
	ID          string            `json:"id"`
	Plugin      string            `json:"plugin"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Category    goxlint.Category  `json:"category"`
	Scope       string            `json:"scope"`
	Fixable     string            `json:"fixable"`
	NeedsTypes  bool              `json:"needsTypes"`
	NeedsSSA    bool              `json:"needsSSA"`
	Messages    map[string]string `json:"messages"`
	Enabled     string            `json:"enabled"`
}

func listRulesJSON(w, stderr io.Writer, reg *config.Registry, resolved *config.Resolved) int {
	rules := make([]ruleJSON, 0, len(reg.IDs))
	for _, id := range reg.IDs {
		rule := reg.Rules[id]
		plugin, name, _ := strings.Cut(id, "/")
		messages := rule.Meta.Messages
		if messages == nil {
			messages = map[string]string{}
		}
		rules = append(rules, ruleJSON{
			ID:          id,
			Plugin:      plugin,
			Name:        name,
			Description: rule.Meta.Description,
			Category:    rule.Meta.Category,
			Scope:       ruleScope(rule),
			Fixable:     rule.Meta.Fixable.String(),
			NeedsTypes:  rule.Meta.NeedsTypes,
			NeedsSSA:    rule.Meta.NeedsSSA,
			Messages:    messages,
			Enabled:     resolved.Severity(id),
		})
	}

	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(rules); err != nil {
		fmt.Fprintln(stderr, "goxlint: write rules JSON:", err)
		return 2
	}
	return 0
}

func ruleScope(rule *goxlint.Rule) string {
	if rule.AnalyzePackage != nil {
		if rule.Create != nil {
			return "file+package"
		}
		return "package"
	}
	return "file"
}

func initConfig(args []string, stdout, stderr io.Writer, reg *config.Registry) int {
	fs := flag.NewFlagSet("goxlint init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	chdir := fs.String("C", "", "change to `dir` before writing the config file")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: goxlint init [-C dir]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "goxlint init: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	dir, err := workingDir(fs, *chdir)
	if err != nil {
		fmt.Fprintln(stderr, "goxlint:", err)
		return 2
	}
	path := filepath.Join(dir, config.FileName)
	if _, err := os.Stat(path); err == nil {
		fmt.Fprintf(stderr, "goxlint: %s already exists\n", config.FileName)
		return 2
	}
	cfg := config.Default()
	cfg.Rules = map[string]config.RuleSetting{}
	for _, id := range reg.IDs {
		cfg.Rules[id] = config.RuleSetting{Severity: engine.Error}
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, "goxlint:", err)
		return 2
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		fmt.Fprintln(stderr, "goxlint:", err)
		return 2
	}
	fmt.Fprintf(stdout, "Created %s with %d rules enabled.\n", config.FileName, len(reg.IDs))
	return 0
}

func colorEnabled(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func mode(typed bool) string {
	if typed {
		return "typed"
	}
	return "syntax"
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// enabledRules returns the rules enabled for at least one selected file.
func enabledRules(files []engine.File, selected func(string) bool, rulesFor func(string) []engine.ConfiguredRule) map[string]goxlint.Meta {
	out := map[string]goxlint.Meta{}
	for _, f := range files {
		if !selected(f.Filename) {
			continue
		}
		for _, cr := range rulesFor(f.Filename) {
			out[cr.ID] = cr.Rule.Meta
		}
	}
	return out
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
