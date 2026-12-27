// Package engine runs goxlint rules over parsed files.
package engine

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"sort"
	"time"

	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/ssa"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/internal/pattern"
)

// Severity is how a configured rule's diagnostics are treated.
type Severity int

const (
	Off Severity = iota
	Warn
	Error
)

func (s Severity) String() string {
	switch s {
	case Warn:
		return "warning"
	case Error:
		return "error"
	default:
		return "off"
	}
}

// ConfiguredRule is a rule enabled with a severity and options.
type ConfiguredRule struct {
	ID       string // "<plugin>/<rule>"
	Plugin   string
	Rule     *goxlint.Rule
	Severity Severity
	Options  json.RawMessage
}

// Diagnostic is a reported problem with resolved positions.
type Diagnostic struct {
	RuleID   string
	Severity Severity
	Filename string
	Start    token.Position
	End      token.Position
	Message  string
	Help     string
	Related  []Related
	Fix      *Fix
	internal bool // rule failures make unused-suppression analysis unreliable
}

// Related is a validated supporting location in a loaded package file.
type Related struct {
	Filename   string
	Start, End token.Position
	Message    string
}

// IsInternalError distinguishes rule failures from ordinary lint findings.
// Callers must retain these errors when filtering results to selected files.
func (d Diagnostic) IsInternalError() bool { return d.internal }

// LintOptions controls engine diagnostics independently of plugin rules.
// The zero value disables unused-suppression reporting for isolated rule tests.
type LintOptions struct {
	// Timing measures time in rule callbacks. OnTiming receives their totals
	// once, after all workers finish. It is not called when Timing is false.
	Timing   bool
	OnTiming func(map[string]time.Duration)
	// KnownRules contains registered rule IDs. True entries let the suppression
	// audit retain targets for rules disabled in a file. Nil keeps the legacy
	// audit behavior. The caller must not mutate this map while linting.
	KnownRules map[string]bool
	// SinglePackage treats all input files as one package, as in an analysis.Pass.
	SinglePackage            bool
	ReportUnusedSuppressions Severity
	// SSA is a prebuilt SSA package from an analysis driver. Nil means the
	// engine builds SSA itself when a rule needs it.
	SSA *ssa.Package
}

// Fix is a resolved fix with byte-offset edits.
type Fix struct {
	Kind    goxlint.FixKind
	Message string
	Edits   []Edit
}

// Edit replaces Source[Start:End] with NewText.
type Edit struct {
	Start, End int
	NewText    string
}

// File is one file ready to lint.
type File struct {
	Fset     *token.FileSet
	AST      *ast.File
	Filename string
	Source   []byte
	// Pkg and Info are nil in syntax-only mode.
	Pkg  *types.Package
	Info *types.Info
	// PackageSyntax is the complete syntax used to type-check Pkg. It can
	// include generated files, ignored files, and production files that belong
	// to a test variant. SSA construction needs this list. Nil means use AST.
	PackageSyntax []*ast.File
	// Incomplete marks a file whose package, or a dependency, failed to load.
	// Package rules and the unused-suppression audit skip it, and the CLI
	// applies no fixes to it.
	Incomplete bool
	// uses is the per-file use index. LintAll sets it. File rules and package
	// rules share it, and the index is built on the first UsesOf call.
	uses *useIndex
	// ssa is the per-package SSA index. LintAll sets it when an enabled rule
	// has NeedsSSA, and also on disabled files that a NeedsSSA package rule
	// can use as evidence. Files that share a types.Package share the index.
	ssa *ssaIndex
}

type handler struct {
	rule *ConfiguredRule
	fn   func(ast.Node)
}

// observeWalk, when set, receives every node the walk callback sees.
// Tests set it to check the type filter. It stays nil in normal runs.
var observeWalk func(n ast.Node, push bool)

// LintFile runs rules over f in a single AST walk and returns unsuppressed
// diagnostics sorted by position.
func LintFile(f File, rules []ConfiguredRule, opts LintOptions) []Diagnostic {
	return LintAll([]File{f}, func(string) []ConfiguredRule { return rules }, opts)[0]
}

// lintFile collects raw diagnostics. Suppressions run only after package analysis.
func lintFile(f File, rules []ConfiguredRule, opts LintOptions, timings map[string]time.Duration, packageFiles map[*token.File]File) ([]Diagnostic, LintOptions) {
	var (
		diags   []Diagnostic
		stack   []ast.Node
		enter   = map[reflect.Type][]handler{}
		exit    = map[reflect.Type][]handler{}
		ifaces  []ifaceHandler // handlers for interface types such as ast.Stmt
		filter  []ast.Node
		seen    = map[reflect.Type]bool{}
		tokFile = f.Fset.File(f.AST.FileStart)
	)
	if f.Incomplete {
		opts.ReportUnusedSuppressions = Off
	}
	for i := range rules {
		cr := &rules[i]
		if cr.Severity == Off {
			continue
		}
		if cr.Rule.Create == nil {
			continue
		}
		if ruleNeedsTypes(cr.Rule) && f.Info == nil {
			opts.ReportUnusedSuppressions = Off
			continue
		}
		var pkg *types.Package
		var info *types.Info
		if ruleNeedsTypes(cr.Rule) {
			pkg, info = f.Pkg, f.Info
		}
		report := func(d goxlint.Diagnostic) {
			diags = append(diags, resolve(f, tokFile, cr, d, packageFiles))
		}
		ctx := goxlint.NewContext(cr.Rule, cr.ID, f.Fset, f.AST, f.Filename, f.Source, pkg, info, cr.Options, &stack, report, f.uses.lookup)
		bindSSA(ctx, cr.Rule, f.ssa)
		var start time.Time
		if timings != nil {
			start = time.Now()
		}
		visitor, err := create(cr, ctx)
		if timings != nil {
			timings[cr.ID] += time.Since(start)
		}
		if err != nil {
			diags = append(diags, internalError(f, cr, err))
			continue
		}
		for _, h := range visitor {
			if timings != nil {
				h.Fn = timedHandler(h.Fn, cr.ID, timings)
			}
			if h.NodeType.Kind() == reflect.Interface {
				ifaces = append(ifaces, ifaceHandler{handler{rule: cr, fn: h.Fn}, h.NodeType, h.Exit})
				continue
			}
			m := enter
			if h.Exit {
				m = exit
			}
			addHandler(m, seen, &filter, h.NodeType, handler{rule: cr, fn: h.Fn})
		}
	}
	// Concrete handlers are already stored in rule order. Appending interface
	// handlers after them keeps that order: for each node, concrete handlers
	// run first, then interface handlers.
	expandInterfaceHandlers(ifaces, enter, exit, seen, &filter)
	if len(filter) == 0 {
		return diags, opts
	}

	failed := map[*ConfiguredRule]bool{}
	call := func(h handler, n ast.Node) {
		if failed[h.rule] {
			return
		}
		defer func() {
			if r := recover(); r != nil {
				failed[h.rule] = true
				diags = append(diags, internalError(f, h.rule, fmt.Errorf("panic: %v", r)))
			}
		}()
		h.fn(n)
	}
	inspector.New([]*ast.File{f.AST}).WithStack(filter, func(n ast.Node, push bool, s []ast.Node) bool {
		stack = s
		if observeWalk != nil {
			observeWalk(n, push)
		}
		t := reflect.TypeOf(n)
		hs := exit[t]
		if push {
			hs = enter[t]
		}
		for _, h := range hs {
			call(h, n)
		}
		return true
	})
	return diags, opts
}

// expandInterfaceHandlers appends each interface handler to the concrete node
// types that implement it. Expansion runs once per file, not once per node.
func expandInterfaceHandlers(ifaces []ifaceHandler, enter, exit map[reflect.Type][]handler, seen map[reflect.Type]bool, filter *[]ast.Node) {
	for _, ih := range ifaces {
		m := enter
		if ih.exit {
			m = exit
		}
		for _, nodeType := range concreteNodeTypes {
			if nodeType.Implements(ih.iface) {
				addHandler(m, seen, filter, nodeType, ih.handler)
			}
		}
	}
}

func addHandler(m map[reflect.Type][]handler, seen map[reflect.Type]bool, filter *[]ast.Node, nodeType reflect.Type, h handler) {
	m[nodeType] = append(m[nodeType], h)
	if seen[nodeType] {
		return
	}
	seen[nodeType] = true
	// SAFETY: nodeType is a concrete pointer type that implements ast.Node,
	// either from goxlint.On or from concreteNodeTypes.
	*filter = append(*filter, reflect.Zero(nodeType).Interface().(ast.Node))
}

type ifaceHandler struct {
	handler
	iface reflect.Type
	exit  bool
}

func create(cr *ConfiguredRule, ctx *goxlint.Context) (v goxlint.Visitor, err error) {
	// Create calls OnMatch, which reads the type info bound by NewContext.
	defer pattern.UnbindCreate()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic in Create: %v", r)
		}
	}()
	return cr.Rule.Create(ctx), nil
}

func resolve(f File, tf *token.File, cr *ConfiguredRule, d goxlint.Diagnostic, packageFiles map[*token.File]File) Diagnostic {
	pos, end := d.Pos, d.End
	if d.Node != nil {
		pos, end = d.Node.Pos(), d.Node.End()
	}
	if !end.IsValid() {
		end = pos
	}
	if !pos.IsValid() || pos < token.Pos(tf.Base()) || end < pos || end > token.Pos(tf.Base()+tf.Size()) {
		return internalError(f, cr, fmt.Errorf("diagnostic positions must be ordered and within the current file"))
	}
	out := Diagnostic{
		RuleID:   cr.ID,
		Severity: cr.Severity,
		Filename: f.Filename,
		// Physical positions match Source, the code frame and suppressions;
		// //line directives would point outside this file.
		Start:   f.Fset.PositionFor(pos, false),
		End:     f.Fset.PositionFor(end, false),
		Message: d.Message,
		Help:    d.Help,
	}
	out.Start.Filename, out.End.Filename = f.Filename, f.Filename
	for _, related := range d.Related {
		location, err := resolveRelated(f.Fset, related, packageFiles)
		if err != nil {
			return internalError(f, cr, err)
		}
		out.Related = append(out.Related, location)
	}
	if d.Fix != nil {
		fix := &Fix{Kind: d.Fix.Kind, Message: d.Fix.Message}
		for _, e := range d.Fix.Edits {
			// token.File.Offset clamps invalid positions, which could turn a
			// broken plugin edit into an unintended change at a file boundary.
			if !e.Pos.IsValid() || e.Pos < token.Pos(tf.Base()) || e.End < e.Pos || e.End > token.Pos(tf.Base()+tf.Size()) {
				return internalError(f, cr, fmt.Errorf("invalid fix edit: positions must be ordered and within the current file"))
			}
			fix.Edits = append(fix.Edits, Edit{Start: tf.Offset(e.Pos), End: tf.Offset(e.End), NewText: e.NewText})
		}
		out.Fix = fix
	}
	return out
}

func internalError(f File, cr *ConfiguredRule, err error) Diagnostic {
	pos := f.Fset.PositionFor(f.AST.Package, false)
	pos.Filename = f.Filename
	return Diagnostic{
		RuleID:   cr.ID,
		Severity: Error,
		Filename: f.Filename,
		Start:    pos,
		End:      pos,
		Message:  fmt.Sprintf("internal error in rule: %v", err),
		internal: true,
	}
}

func finish(f File, diags []Diagnostic, rules []ConfiguredRule, opts LintOptions) []Diagnostic {
	for _, d := range diags {
		if d.internal {
			opts.ReportUnusedSuppressions = Off
			break
		}
	}
	diags = applySuppressions(f, diags, rules, opts)
	sort.SliceStable(diags, func(i, j int) bool {
		a, b := diags[i].Start, diags[j].Start
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Column < b.Column
	})
	return diags
}
