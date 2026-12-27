// Package lintrun lints one overlay buffer. The CLI --stdin-filename path and
// later editor integrations share this entry point so they load the same
// files and report the same diagnostics.
package lintrun

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/internal/config"
	"github.com/egoisutolabs/goxlint/internal/engine"
)

// Request is one overlay buffer to lint. Filename may be relative to Dir.
type Request struct {
	Dir                      string
	Filename                 string
	Source                   []byte
	ConfigPath               string
	Tags                     []string
	Overrides                [][2]string
	ReportUnusedSuppressions string
	Registry                 *config.Registry
	// Timing measures engine.Load. OnTiming receives rule callback totals
	// from LintAll. Both are unused when Timing is false.
	Timing   bool
	OnTiming func(map[string]time.Duration)
}

// Result is the outcome of Lint. Diagnostics are the findings for Filename
// plus internal-error diagnostics from other files. Ignored is true when
// resolved.Ignored excludes the file; then nothing is loaded.
type Result struct {
	Diagnostics []engine.Diagnostic
	File        *engine.File
	Files       []engine.File
	AllResults  [][]engine.Diagnostic
	LoadErrors  []error
	Ignored     bool
	Typed       bool
	Resolved    *config.Resolved
	LoadTime    time.Duration
}

// Lint loads config, resolves rules, and lints the overlay buffer in req.
func Lint(req Request) (*Result, error) {
	cfg, root, err := LoadConfig(req.ConfigPath, req.Dir)
	if err != nil {
		return nil, err
	}
	if err := ApplySeverityFlags(cfg, req.Overrides); err != nil {
		return nil, err
	}
	if req.ReportUnusedSuppressions != "" {
		if _, err := config.ParseSeverity(req.ReportUnusedSuppressions); err != nil {
			return nil, fmt.Errorf("report-unused-suppressions: %w", err)
		}
		cfg.ReportUnusedSuppressions = req.ReportUnusedSuppressions
	}
	resolved, err := config.Resolve(cfg, req.Registry, root)
	if err != nil {
		return nil, err
	}

	typed := resolved.AnyOverrideNeedsTypes(req.Registry) || slices.ContainsFunc(resolved.AllRules(), func(r *goxlint.Rule) bool { return r.Meta.NeedsTypes || r.Meta.NeedsSSA })
	path, err := ResolvePath(req.Dir, req.Filename)
	if err != nil {
		return nil, err
	}
	out := &Result{Typed: typed, Resolved: resolved}
	if resolved.Ignored(path, false) {
		out.Ignored = true
		return out, nil
	}

	opts := engine.LoadOptions{
		Dir:      req.Dir,
		Patterns: []string{path},
		Typed:    typed,
		Tags:     req.Tags,
		Ignore:   resolved.Ignored,
		Overlay:  map[string][]byte{path: req.Source},
	}
	// Syntax loading needs sibling files for package rules. An unsaved file
	// in a new directory can still be parsed on its own.
	if !typed {
		if info, err := os.Stat(filepath.Dir(path)); err == nil && info.IsDir() {
			opts.Patterns = append(opts.Patterns, filepath.Dir(path))
		}
	}

	var files []engine.File
	var loadErrs []error
	if req.Timing {
		start := time.Now()
		files, loadErrs = engine.Load(opts)
		out.LoadTime = time.Since(start)
	} else {
		files, loadErrs = engine.Load(opts)
	}

	knownRules := make(map[string]bool, len(req.Registry.IDs))
	for _, id := range req.Registry.IDs {
		knownRules[id] = true
	}
	lintOpts := engine.LintOptions{ReportUnusedSuppressions: resolved.ReportUnusedSuppressions, KnownRules: knownRules}
	if req.Timing {
		lintOpts.Timing = true
		lintOpts.OnTiming = req.OnTiming
	}
	results := engine.LintAll(files, func(name string) []engine.ConfiguredRule {
		return resolved.RulesFor(name, req.Registry)
	}, lintOpts)

	out.Files = files
	out.AllResults = results
	out.LoadErrors = loadErrs
	for i, f := range files {
		if f.Filename == path {
			out.File = &out.Files[i]
		}
		for _, d := range results[i] {
			if f.Filename != path && !d.IsInternalError() {
				continue
			}
			out.Diagnostics = append(out.Diagnostics, d)
		}
	}
	return out, nil
}

// ApplySeverityFlags applies -D, -W, and -A overrides to cfg.
func ApplySeverityFlags(cfg *config.Config, flags [][2]string) error {
	if len(flags) == 0 {
		return nil
	}
	cfg.Categories = maps.Clone(cfg.Categories)
	cfg.Rules = maps.Clone(cfg.Rules)
	if cfg.Categories == nil {
		cfg.Categories = map[goxlint.Category]string{}
	}
	if cfg.Rules == nil {
		cfg.Rules = map[string]config.RuleSetting{}
	}
	for _, f := range flags {
		sev, target := f[0], f[1]
		if slices.Contains(goxlint.Categories, goxlint.Category(target)) {
			cfg.Categories[goxlint.Category(target)] = sev
			continue
		}
		s, err := config.ParseSeverity(sev)
		if err != nil {
			return err
		}
		setting := cfg.Rules[target]
		setting.Severity = s
		cfg.Rules[target] = setting
	}
	return nil
}

// ResolveRulesConfig loads config and resolves it against reg.
func ResolveRulesConfig(configPath, dir string, reg *config.Registry) (*config.Resolved, error) {
	cfg, root, err := LoadConfig(configPath, dir)
	if err != nil {
		return nil, err
	}
	return config.Resolve(cfg, reg, root)
}

// RepoRoot returns the nearest directory at or above dir that contains .git.
// A worktree or submodule has a .git file, not a .git directory.
// The result is empty when no .git exists.
func RepoRoot(dir string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// ResolvePath makes a relative path absolute from dir. Absolute paths stay
// absolute, so -c and --stdin-filename can name a file outside that directory.
func ResolvePath(dir, path string) (string, error) {
	if !filepath.IsAbs(path) {
		if !filepath.IsAbs(dir) {
			var err error
			dir, err = filepath.Abs(dir)
			if err != nil {
				return "", err
			}
		}
		path = filepath.Join(dir, path)
	}
	return filepath.Abs(path)
}

// LoadConfig reads the config file for dir. An empty configPath searches
// for the nearest .goxlintrc.json. root is the directory that contains the
// file, or dir when no file is found.
func LoadConfig(configPath, dir string) (*config.Config, string, error) {
	cfg, root := config.Default(), dir
	if configPath == "" {
		configPath = config.Find(dir)
	} else {
		resolved, err := ResolvePath(dir, configPath)
		if err != nil {
			return nil, "", err
		}
		configPath = resolved
	}
	if configPath != "" {
		var err error
		cfg, err = config.Load(configPath)
		if err != nil {
			return nil, "", err
		}
		abs, err := filepath.Abs(configPath)
		if err != nil {
			return nil, "", err
		}
		root = filepath.Dir(abs)
	}
	return cfg, root, nil
}

// SplitTags splits a comma-separated --tags value.
func SplitTags(s string) []string {
	var tags []string
	for t := range strings.SplitSeq(s, ",") {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	return tags
}
