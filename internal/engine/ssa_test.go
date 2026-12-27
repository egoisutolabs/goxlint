package engine

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"

	"github.com/egoisutolabs/goxlint"
)

func TestNeedsSSAImpliesTypes(t *testing.T) {
	src := `package p

func f() int { return 1 }
`
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			if ctx.Pkg == nil || ctx.TypesInfo == nil {
				t.Error("NeedsSSA did not provide type information")
			}
			return goxlint.Visit(goxlint.On(func(fn *ast.FuncDecl) {
				if ctx.SSA(fn) == nil {
					ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "missing ssa"})
					return
				}
				ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "typed ssa"})
			}))
		},
	}
	_, diags := lintOne(t, src, rule)
	requireMessages(t, diags, []string{"typed ssa"})
}

func TestSSAResolvesDeclsMethodsAndLits(t *testing.T) {
	src := `package p

type T struct{}

func (T) Method() {
	inner := func() {
		nested := func() {}
		nested()
	}
	inner()
}

func Decl() {
	lit := func() {}
	lit()
}

func Generic[V any](v V) V {
	f := func() V { return v }
	return f()
}

var Init = func() int { return 1 }
`
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(
				goxlint.On(func(fn *ast.FuncDecl) {
					ssaFn := ctx.SSA(fn)
					if ssaFn == nil || ssaFn.Syntax() != fn {
						ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "decl " + fn.Name.Name})
					}
				}),
				goxlint.On(func(lit *ast.FuncLit) {
					ssaFn := ctx.SSAFuncLit(lit)
					if ssaFn == nil || ssaFn.Syntax() != lit {
						ctx.Report(goxlint.Diagnostic{Node: lit, Message: "lit"})
					}
				}),
				goxlint.On(func(file *ast.File) {
					if ctx.SSAPackage() == nil {
						ctx.Report(goxlint.Diagnostic{Node: file.Name, Message: "package"})
					}
				}),
			)
		},
	}
	_, diags := lintOne(t, src, rule)
	if len(diags) != 0 {
		t.Fatalf("unresolved SSA: %+v", diags)
	}
}

func TestSSANilWithoutNeedsSSA(t *testing.T) {
	src := `package p

func f() {
	_ = func() {}
}
`
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "plain", NeedsTypes: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(
				goxlint.On(func(fn *ast.FuncDecl) {
					if ctx.SSA(fn) != nil || ctx.SSAPackage() != nil {
						ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "ssa without NeedsSSA"})
					}
				}),
				goxlint.On(func(lit *ast.FuncLit) {
					if ctx.SSAFuncLit(lit) != nil {
						ctx.Report(goxlint.Diagnostic{Node: lit, Message: "lit without NeedsSSA"})
					}
				}),
			)
		},
	}
	files, diags := lintOne(t, src, rule)
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if files[0].ssa != nil {
		t.Fatalf("SSA index created without NeedsSSA, builds=%d", files[0].ssa.builds)
	}
}

func TestSSASharedAcrossRules(t *testing.T) {
	src := `package p

func f() {}
`
	rule := func(name string) *goxlint.Rule {
		return &goxlint.Rule{
			Meta: goxlint.Meta{Name: name, NeedsSSA: true},
			Create: func(ctx *goxlint.Context) goxlint.Visitor {
				return goxlint.Visit(goxlint.On(func(fn *ast.FuncDecl) {
					if ctx.SSA(fn) == nil {
						ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: name + " missing"})
					}
				}))
			},
		}
	}
	files, diags := lintOne(t, src, rule("one"), rule("two"))
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if files[0].ssa == nil || files[0].ssa.builds != 1 {
		builds := 0
		if files[0].ssa != nil {
			builds = files[0].ssa.builds
		}
		t.Fatalf("builds = %d, want 1", builds)
	}
}

func TestSSASharedAcrossPackageFiles(t *testing.T) {
	files := map[string]string{
		"a.go": "package p\nfunc A() {}\n",
		"b.go": "package p\nfunc B() {}\n",
	}
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(goxlint.On(func(fn *ast.FuncDecl) {
				if ctx.SSA(fn) == nil {
					ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "missing"})
				}
			}))
		},
	}
	parsed, out := lintTyped(t, files, func(string) []ConfiguredRule {
		return []ConfiguredRule{{ID: "t/ssa", Plugin: "t", Rule: rule, Severity: Error}}
	})
	for _, diags := range out {
		if len(diags) != 0 {
			t.Fatalf("unexpected diagnostics: %+v", diags)
		}
	}
	if parsed[0].ssa == nil || parsed[0].ssa != parsed[1].ssa || parsed[0].ssa.builds != 1 {
		t.Fatalf("package files did not share one SSA build")
	}
}

func TestSSAInstructionPositionsIgnoreLineDirectives(t *testing.T) {
	src := `package p

//line virtual.go:900:20
func f() {
	panic("boom")
}
`
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(goxlint.On(func(fn *ast.FuncDecl) {
				ssaFn := ctx.SSA(fn)
				if ssaFn == nil {
					ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "missing ssa"})
					return
				}
				for _, block := range ssaFn.Blocks {
					for _, instr := range block.Instrs {
						if _, ok := instr.(*ssa.Panic); !ok {
							continue
						}
						ctx.Report(goxlint.Diagnostic{Pos: instr.Pos(), Message: "panic"})
					}
				}
			}))
		},
	}
	files, diags := lintOne(t, src, rule)
	if len(diags) != 1 {
		t.Fatalf("got %+v", diags)
	}
	var panicPos token.Pos
	ast.Inspect(files[0].AST, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
			panicPos = call.Pos()
		}
		return true
	})
	want := files[0].Fset.PositionFor(panicPos, false)
	adjusted := files[0].Fset.PositionFor(panicPos, true)
	if diags[0].Start.Line != want.Line {
		t.Fatalf("line = %d, want physical line %d", diags[0].Start.Line, want.Line)
	}
	if diags[0].Start.Column < want.Column {
		t.Fatalf("column = %d, want a physical column on the panic call", diags[0].Start.Column)
	}
	if adjusted.Line == want.Line {
		t.Fatal("test source did not apply a //line directive")
	}
	if diags[0].Start.Line == adjusted.Line {
		t.Fatalf("used //line position %d", adjusted.Line)
	}
}

func TestSSAPackageRule(t *testing.T) {
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		AnalyzePackage: func(pkg *goxlint.PackageContext) {
			for _, file := range pkg.Files {
				if file.SSAPackage() == nil {
					file.Report(goxlint.Diagnostic{Node: file.File.Name, Message: "missing package"})
					continue
				}
				for _, decl := range file.File.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok {
						continue
					}
					if file.SSA(fn) == nil {
						file.Report(goxlint.Diagnostic{Node: fn.Name, Message: "missing decl"})
					}
				}
			}
		},
	}
	parsed, out := lintTyped(t, map[string]string{"p.go": "package p\nfunc f() {}\n"}, func(string) []ConfiguredRule {
		return []ConfiguredRule{{ID: "t/ssa", Plugin: "t", Rule: rule, Severity: Error}}
	})
	if len(out[0]) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", out[0])
	}
	if parsed[0].ssa == nil || parsed[0].ssa.builds != 1 {
		t.Fatal("package rule did not build SSA once")
	}
}

func TestAuditPathsRule(t *testing.T) {
	src := `package p

func audit() {}
func work()  {}

func HandlerOK() {
	audit()
	work()
}

func HandlerBad() {
	work()
}

func HandlerBranch(ok bool) {
	if ok {
		audit()
	}
	work()
}
`
	_, diags := lintOne(t, src, auditRule())
	requireMessages(t, diags, []string{"HandlerBad misses audit", "HandlerBranch misses audit"})
}

func TestSSAReusesPrebuiltPackage(t *testing.T) {
	src := "package p\nfunc f() {}\n"
	files, _ := lintTyped(t, map[string]string{"p.go": src}, func(string) []ConfiguredRule { return nil })
	prebuilt := buildSSA(files[0].Fset, files[0].Pkg, files[0].Info, []*ast.File{files[0].AST})
	if prebuilt == nil {
		t.Fatal("prebuilt SSA is nil")
	}
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(goxlint.On(func(fn *ast.FuncDecl) {
				if ctx.SSAPackage() != prebuilt {
					ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "rebuilt"})
				}
			}))
		},
	}
	out := LintAll(files, func(string) []ConfiguredRule {
		return []ConfiguredRule{{ID: "t/ssa", Plugin: "t", Rule: rule, Severity: Error}}
	}, LintOptions{SSA: prebuilt})
	if len(out[0]) != 0 {
		t.Fatalf("did not reuse prebuilt SSA: %+v", out[0])
	}
	if files[0].ssa == nil || files[0].ssa.builds != 1 {
		t.Fatal("prebuilt SSA was not indexed once")
	}
}

func TestSSAMissingTypesReturnsNil(t *testing.T) {
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		Create: func(*goxlint.Context) goxlint.Visitor {
			t.Fatal("NeedsSSA rule ran without types")
			return nil
		},
	}
	diags, _ := lintSource(t, "package p\nfunc f() {}\n", rule)
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
}

func auditRule() *goxlint.Rule {
	return &goxlint.Rule{
		Meta: goxlint.Meta{Name: "audit", NeedsSSA: true, Messages: map[string]string{"miss": "{{name}} misses audit"}},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(goxlint.On(func(fn *ast.FuncDecl) {
				if !strings.HasPrefix(fn.Name.Name, "Handler") {
					return
				}
				ssaFn := ctx.SSA(fn)
				if ssaFn == nil {
					return
				}
				if missesCall(ssaFn, "audit") {
					ctx.Report(goxlint.Diagnostic{
						Node: fn.Name, MessageID: "miss", Data: goxlint.Data{"name": fn.Name.Name},
					})
				}
			}))
		},
	}
}

func missesCall(fn *ssa.Function, name string) bool {
	if fn == nil || len(fn.Blocks) == 0 {
		return false
	}
	type state struct {
		block *ssa.BasicBlock
		seen  bool
	}
	queue := []state{{block: fn.Blocks[0]}}
	visited := map[state]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if visited[cur] {
			continue
		}
		visited[cur] = true
		seen := cur.seen
		for _, instr := range cur.block.Instrs {
			if call, ok := instr.(ssa.CallInstruction); ok {
				if callee := call.Common().StaticCallee(); callee != nil && callee.Name() == name {
					seen = true
				}
			}
			if _, ok := instr.(*ssa.Return); ok && !seen {
				return true
			}
		}
		for _, succ := range cur.block.Succs {
			queue = append(queue, state{block: succ, seen: seen})
		}
	}
	return false
}

func TestSSALookupNilInputs(t *testing.T) {
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			if ctx.SSA(nil) != nil || ctx.SSAFuncLit(nil) != nil {
				t.Error("nil lookup returned a function")
			}
			return nil
		},
	}
	lintOne(t, "package p\n", rule)
}

func TestSSABuildFailureIsSafe(t *testing.T) {
	idx := newSSAIndex([]File{{}}, nil)
	if idx.pkgValue() != nil || idx.decl(&ast.FuncDecl{Name: ast.NewIdent("f")}) != nil {
		t.Fatal("empty index built SSA")
	}
}

func TestSSAUsesCompleteTypedPackageSyntax(t *testing.T) {
	root := t.TempDir()
	for name, src := range map[string]string{
		"go.mod":       "module test.local/ssafiles\n\ngo 1.26.0\n",
		"prod.go":      "package p\n\nfunc Prod() int { return 1 }\n",
		"prod_test.go": "package p\n\nfunc checkProd() int { return Prod() }\n",
		"generated.go": "// Code generated by test. DO NOT EDIT.\npackage p\n\nfunc Generated() int { return 2 }\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, errs := Load(LoadOptions{Dir: root, Patterns: []string{"./..."}, Typed: true})
	if len(errs) != 0 {
		t.Fatalf("load errors: %v", errs)
	}
	var missing []string
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(goxlint.On(func(fn *ast.FuncDecl) {
				if ctx.SSA(fn) == nil {
					missing = append(missing, filepath.Base(ctx.Filename)+"."+fn.Name.Name)
				}
			}))
		},
	}
	LintAll(files, func(string) []ConfiguredRule {
		return []ConfiguredRule{{ID: "t/ssa", Plugin: "t", Rule: rule, Severity: Error}}
	}, LintOptions{})
	if len(missing) != 0 {
		t.Fatalf("SSA lookup failed for %v", missing)
	}
}

func TestSSAPackageRuleUsesDisabledEvidenceFiles(t *testing.T) {
	root := t.TempDir()
	for name, src := range map[string]string{
		"go.mod":       "module test.local/ssaevidence\n\ngo 1.26.0\n",
		"prod.go":      "package p\n\nfunc Prod() int { return 1 }\n",
		"prod_test.go": "package p\n\nfunc checkProd() int { return Prod() }\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, errs := Load(LoadOptions{Dir: root, Patterns: []string{"./..."}, Typed: true})
	if len(errs) != 0 {
		t.Fatalf("load errors: %v", errs)
	}
	var missing []string
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		AnalyzePackage: func(pkg *goxlint.PackageContext) {
			for _, file := range pkg.Files {
				if file.SSAPackage() == nil {
					missing = append(missing, filepath.Base(file.Filename)+":package")
				}
				for _, decl := range file.File.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok {
						continue
					}
					if file.SSA(fn) == nil {
						missing = append(missing, filepath.Base(file.Filename)+"."+fn.Name.Name)
					}
				}
			}
		},
	}
	run := func(enabled func(string) bool) {
		missing = missing[:0]
		for i := range files {
			files[i].ssa = nil
		}
		LintAll(files, func(filename string) []ConfiguredRule {
			severity := Off
			if enabled(filename) {
				severity = Error
			}
			return []ConfiguredRule{{ID: "t/ssa", Plugin: "t", Rule: rule, Severity: severity}}
		}, LintOptions{})
		if len(missing) != 0 {
			t.Fatalf("SSA lookup failed for disabled evidence: %v", missing)
		}
	}
	run(func(filename string) bool { return strings.HasSuffix(filename, "_test.go") })
	run(func(filename string) bool { return !strings.HasSuffix(filename, "_test.go") })
}

func TestSSAFileRuleDoesNotAttachDisabledPackageFiles(t *testing.T) {
	root := t.TempDir()
	for name, src := range map[string]string{
		"go.mod":       "module test.local/ssafileonly\n\ngo 1.26.0\n",
		"prod.go":      "package p\n\nfunc Prod() int { return 1 }\n",
		"prod_test.go": "package p\n\nfunc checkProd() int { return Prod() }\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, errs := Load(LoadOptions{Dir: root, Patterns: []string{"./..."}, Typed: true})
	if len(errs) != 0 {
		t.Fatalf("load errors: %v", errs)
	}
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(goxlint.On(func(fn *ast.FuncDecl) {
				if ctx.SSA(fn) == nil {
					ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "missing"})
				}
			}))
		},
	}
	LintAll(files, func(filename string) []ConfiguredRule {
		severity := Off
		if strings.HasSuffix(filename, "_test.go") {
			severity = Error
		}
		return []ConfiguredRule{{ID: "t/ssa", Plugin: "t", Rule: rule, Severity: severity}}
	}, LintOptions{})
	for _, f := range files {
		if strings.HasSuffix(f.Filename, "_test.go") {
			if f.ssa == nil {
				t.Fatal("enabled test file has no SSA index")
			}
			continue
		}
		if f.ssa != nil {
			t.Fatalf("file rule attached SSA to disabled production file %s", filepath.Base(f.Filename))
		}
	}
}
