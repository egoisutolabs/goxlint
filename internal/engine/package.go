package engine

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/internal/pattern"
)

// LintAll runs file visitors in parallel, then package analyzers, then applies
// suppressions once to the combined findings. Results retain the input order.
func LintAll(files []File, rulesFor func(filename string) []ConfiguredRule, opts LintOptions) [][]Diagnostic {
	for i := range files {
		// One index for the file phase and the package phase. It stays unbuilt
		// until a rule calls UsesOf.
		files[i].uses = newUseIndex(files[i].AST, files[i].Info)
	}
	out := make([][]Diagnostic, len(files))
	rules := make([][]ConfiguredRule, len(files))
	fileOpts := make([]LintOptions, len(files))
	for i := range files {
		rules[i] = rulesFor(files[i].Filename)
	}
	groups := packageGroups(files, opts.SinglePackage)
	attachSSA(files, rules, groups, opts.SSA)
	// A FileSet can also contain dependencies, excluded files, or old parses.
	// Allow only the actual token files loaded for this package, not just names.
	packageFiles := make([]map[*token.File]File, len(files))
	for _, group := range groups {
		members := make(map[*token.File]File, len(group))
		for _, i := range group {
			members[files[i].Fset.File(files[i].AST.FileStart)] = files[i]
			packageFiles[i] = members
		}
	}
	var timings []map[string]time.Duration
	if opts.Timing {
		timings = make([]map[string]time.Duration, len(files)+len(groups))
	}
	parallel(len(files), func(i int) {
		var measured map[string]time.Duration
		if opts.Timing {
			measured = make(map[string]time.Duration)
			timings[i] = measured
		}
		out[i], fileOpts[i] = lintFile(files[i], rules[i], opts, measured, packageFiles[i])
	})
	parallel(len(groups), func(i int) {
		var measured map[string]time.Duration
		if opts.Timing {
			measured = make(map[string]time.Duration)
			timings[len(files)+i] = measured
		}
		lintPackage(files, groups[i], rules, out, fileOpts, measured, packageFiles[groups[i][0]])
	})
	parallel(len(files), func(i int) {
		out[i] = finish(files[i], out[i], rules[i], fileOpts[i])
	})
	if opts.Timing && opts.OnTiming != nil {
		totals := make(map[string]time.Duration)
		for _, measured := range timings {
			for id, elapsed := range measured {
				totals[id] += elapsed
			}
		}
		opts.OnTiming(totals)
	}
	return out
}

func packageGroups(files []File, singlePackage bool) [][]int {
	type packageKey struct{ dir, name string }
	byPackage := map[packageKey]int{}
	var groups [][]int
	for i, f := range files {
		key := packageKey{filepath.Dir(f.Filename), f.AST.Name.Name}
		if singlePackage {
			key = packageKey{}
		}
		group, ok := byPackage[key]
		if !ok {
			group = len(groups)
			byPackage[key] = group
			groups = append(groups, nil)
		}
		groups[group] = append(groups[group], i)
	}
	for _, group := range groups {
		slices.SortFunc(group, func(a, b int) int {
			return strings.Compare(files[a].Filename, files[b].Filename)
		})
	}
	return groups
}

func lintPackage(files []File, group []int, rules [][]ConfiguredRule, out [][]Diagnostic, opts []LintOptions, timings map[string]time.Duration, packageFiles map[*token.File]File) {
	byID := map[string]ConfiguredRule{}
	var ids []string
	for _, i := range group {
		for _, cr := range rules[i] {
			if cr.Severity == Off || cr.Rule.AnalyzePackage == nil {
				continue
			}
			if _, ok := byID[cr.ID]; !ok {
				byID[cr.ID] = cr
				ids = append(ids, cr.ID)
			}
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		cr := byID[id]
		incomplete := false
		for _, i := range group {
			incomplete = incomplete || files[i].Incomplete || (ruleNeedsTypes(cr.Rule) && files[i].Info == nil)
		}
		if incomplete {
			disableSuppressionAudit(group, opts)
			continue
		}
		contexts := make([]*goxlint.Context, len(group))
		pending := make([][]Diagnostic, len(group))
		firstEnabled := -1
		for j, i := range group {
			configured := cr
			configured.Severity, configured.Options = Off, nil
			for _, candidate := range rules[i] {
				if candidate.ID == id {
					configured = candidate
					break
				}
			}
			if firstEnabled == -1 && configured.Severity != Off {
				firstEnabled = j
			}
			f := files[i]
			var stack []ast.Node
			var pkg *types.Package
			var info *types.Info
			if ruleNeedsTypes(cr.Rule) {
				pkg, info = f.Pkg, f.Info
			}
			report := func(d goxlint.Diagnostic) {
				if configured.Severity != Off {
					pending[j] = append(pending[j], resolve(f, f.Fset.File(f.AST.FileStart), &configured, d, packageFiles))
				}
			}
			ctx := goxlint.NewContext(cr.Rule, id, f.Fset, f.AST, f.Filename, f.Source, pkg, info, configured.Options, &stack, report, f.uses.lookup)
			bindSSA(ctx, cr.Rule, f.ssa)
			ctx.Enabled = configured.Severity != Off
			contexts[j] = ctx
		}
		// Package analysis does not build visitors. Drop the Create binding.
		pattern.UnbindCreate()
		ctx := &goxlint.PackageContext{Name: files[group[0]].AST.Name.Name, Files: contexts}
		var start time.Time
		if timings != nil {
			start = time.Now()
		}
		err := analyzePackage(cr.Rule, ctx)
		if timings != nil {
			timings[id] += time.Since(start)
		}
		if err != nil {
			i := group[firstEnabled]
			out[i] = append(out[i], internalError(files[i], &cr, err))
			disableSuppressionAudit(group, opts)
			continue
		}
		for j, i := range group {
			for _, d := range pending[j] {
				if d.internal {
					disableSuppressionAudit(group, opts)
				}
			}
			out[i] = append(out[i], pending[j]...)
		}
	}
}

func disableSuppressionAudit(group []int, opts []LintOptions) {
	for _, i := range group {
		opts[i].ReportUnusedSuppressions = Off
	}
}

func analyzePackage(rule *goxlint.Rule, ctx *goxlint.PackageContext) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic in AnalyzePackage: %v", r)
		}
	}()
	rule.AnalyzePackage(ctx)
	return nil
}
