package goxlinttest_test

import (
	"go/ast"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/goxlinttest"
)

func TestRunNeedsSSA(t *testing.T) {
	t.Parallel()
	goxlinttest.Run(t, auditRule(), goxlinttest.Cases{
		Valid: []goxlinttest.Case{
			{Name: "calls audit", Code: "func audit() {}\nfunc HandlerOK() { audit() }\n"},
			{Name: "other function", Code: "func audit() {}\nfunc work() {}\n"},
		},
		Invalid: []goxlinttest.Case{{
			Name:   "missing audit",
			Code:   "func audit() {}\nfunc HandlerBad() { work() }\nfunc work() {}",
			Errors: []goxlinttest.Error{{MessageID: "miss", Line: 2}},
		}},
	})
}

func TestRunNeedsSSAImpliesTypesAndLits(t *testing.T) {
	t.Parallel()
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", NeedsSSA: true, Messages: map[string]string{"found": "found {{name}}"}},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			if ctx.Pkg == nil || ctx.TypesInfo == nil {
				t.Error("NeedsSSA did not provide type information")
			}
			return goxlint.Visit(
				goxlint.On(func(fn *ast.FuncDecl) {
					if ctx.SSA(fn) == nil {
						ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "missing decl"})
					}
				}),
				goxlint.On(func(lit *ast.FuncLit) {
					if ctx.SSAFuncLit(lit) == nil {
						ctx.Report(goxlint.Diagnostic{Node: lit, Message: "missing lit"})
					}
				}),
			)
		},
	}
	goxlinttest.Run(t, rule, goxlinttest.Cases{
		Valid: []goxlinttest.Case{{
			Code: "func f() { _ = func() { _ = func() {} } }\nfunc g[T any](v T) T { return v }\n",
		}},
	})
}

func TestRunWithoutNeedsSSAHasNoSSA(t *testing.T) {
	t.Parallel()
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{NeedsTypes: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(goxlint.On(func(fn *ast.FuncDecl) {
				if ctx.SSA(fn) != nil || ctx.SSAPackage() != nil {
					ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "unexpected ssa"})
				}
			}))
		},
	}
	goxlinttest.Run(t, rule, goxlinttest.Cases{
		Valid: []goxlinttest.Case{{Code: "func f() {}"}},
	})
}

func TestRunPackageNeedsSSA(t *testing.T) {
	t.Parallel()
	goxlinttest.RunPackage(t, auditRule(), goxlinttest.PackageCases{
		Invalid: []goxlinttest.PackageCase{{
			Files: map[string]string{
				"a.go": "func audit() {}\nfunc HandlerBad() {}\n",
				"b.go": "package p\nfunc HandlerOK() { audit() }\n",
			},
			Errors: []goxlinttest.PackageError{{Filename: "a.go", MessageID: "miss", Line: 2}},
		}},
	})
}

func auditRule() *goxlint.Rule {
	return &goxlint.Rule{
		Meta: goxlint.Meta{NeedsSSA: true, Messages: map[string]string{"miss": "{{name}} misses audit"}},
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
