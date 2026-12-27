package engine

import (
	"go/ast"
	"go/token"
	"go/types"
	"sync"

	"golang.org/x/tools/go/ssa"

	"github.com/egoisutolabs/goxlint"
)

// ssaIndex is one types.Package's SSA. The first lookup builds it. After that
// it is read-only. Rules of one package share the index, and once publishes
// the maps to callers that run at the same time.
type ssaIndex struct {
	once     sync.Once
	fset     *token.FileSet
	pkg      *types.Package
	info     *types.Info
	syntax   []*ast.File
	prebuilt *ssa.Package
	ssapkg   *ssa.Package
	decls    map[*ast.FuncDecl]*ssa.Function
	lits     map[*ast.FuncLit]*ssa.Function
	builds   int
}

func newSSAIndex(files []File, prebuilt *ssa.Package) *ssaIndex {
	idx := &ssaIndex{prebuilt: prebuilt}
	for _, f := range files {
		if f.Pkg == nil || f.Info == nil || f.AST == nil {
			continue
		}
		if idx.pkg == nil {
			idx.fset, idx.pkg, idx.info = f.Fset, f.Pkg, f.Info
			if len(f.PackageSyntax) > 0 {
				idx.syntax = f.PackageSyntax
			}
		}
		if len(f.PackageSyntax) == 0 {
			idx.syntax = append(idx.syntax, f.AST)
		}
	}
	return idx
}

func (s *ssaIndex) pkgValue() *ssa.Package {
	if s == nil {
		return nil
	}
	s.build()
	return s.ssapkg
}

func (s *ssaIndex) decl(fn *ast.FuncDecl) *ssa.Function {
	if s == nil || fn == nil {
		return nil
	}
	s.build()
	return s.decls[fn]
}

func (s *ssaIndex) lit(lit *ast.FuncLit) *ssa.Function {
	if s == nil || lit == nil {
		return nil
	}
	s.build()
	return s.lits[lit]
}

func (s *ssaIndex) build() {
	s.once.Do(func() {
		s.builds++
		s.decls = map[*ast.FuncDecl]*ssa.Function{}
		s.lits = map[*ast.FuncLit]*ssa.Function{}
		defer func() {
			// A malformed package must not stop the run.
			if recover() != nil {
				s.ssapkg = nil
				s.decls = map[*ast.FuncDecl]*ssa.Function{}
				s.lits = map[*ast.FuncLit]*ssa.Function{}
			}
		}()
		pkg := s.prebuilt
		if pkg == nil {
			pkg = buildSSA(s.fset, s.pkg, s.info, s.syntax)
		}
		if pkg == nil {
			return
		}
		s.ssapkg = pkg
		indexSSA(pkg, s.syntax, s.info, s.decls, s.lits)
	})
}

// buildSSA constructs SSA for one typed package. The builder mode matches
// golang.org/x/tools/go/analysis/passes/buildssa.
func buildSSA(fset *token.FileSet, pkg *types.Package, info *types.Info, files []*ast.File) *ssa.Package {
	if fset == nil || pkg == nil || info == nil || len(files) == 0 {
		return nil
	}
	prog := ssa.NewProgram(fset, ssa.BuilderMode(0))
	for _, imp := range pkg.Imports() {
		prog.CreatePackage(imp, nil, nil, true)
	}
	ssapkg := prog.CreatePackage(pkg, files, info, false)
	ssapkg.Build()
	return ssapkg
}

func indexSSA(pkg *ssa.Package, files []*ast.File, info *types.Info, decls map[*ast.FuncDecl]*ssa.Function, lits map[*ast.FuncLit]*ssa.Function) {
	if pkg == nil {
		return
	}
	seen := map[*ssa.Function]bool{}
	var walk func(*ssa.Function)
	walk = func(fn *ssa.Function) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		switch syn := fn.Syntax().(type) {
		case *ast.FuncDecl:
			decls[syn] = fn
		case *ast.FuncLit:
			lits[syn] = fn
		}
		for _, anon := range fn.AnonFuncs {
			walk(anon)
		}
	}
	walk(pkg.Func("init"))
	if info == nil {
		return
	}
	for _, file := range files {
		if file == nil {
			continue
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Name == nil {
				continue
			}
			obj, _ := info.Defs[fd.Name].(*types.Func)
			if obj == nil {
				continue
			}
			fn := pkg.Prog.FuncValue(obj)
			if fn == nil {
				continue
			}
			decls[fd] = fn
			walk(fn)
		}
	}
}

func ruleNeedsTypes(rule *goxlint.Rule) bool {
	return rule != nil && (rule.Meta.NeedsTypes || rule.Meta.NeedsSSA)
}

func attachSSA(files []File, rules [][]ConfiguredRule, groups [][]int, prebuilt *ssa.Package) {
	needed := map[*types.Package]bool{}
	for i, f := range files {
		if f.Pkg == nil {
			continue
		}
		for _, cr := range rules[i] {
			if cr.Severity != Off && cr.Rule != nil && cr.Rule.Meta.NeedsSSA {
				needed[f.Pkg] = true
				break
			}
		}
	}
	// A package rule can use a disabled file as evidence. Production files and
	// internal tests belong to different types.Package values, so enable SSA
	// for every typed package in the analysis group.
	for _, group := range groups {
		if !packageNeedsSSA(rules, group) {
			continue
		}
		for _, i := range group {
			if files[i].Pkg != nil {
				needed[files[i].Pkg] = true
			}
		}
	}
	if len(needed) == 0 {
		return
	}
	grouped := map[*types.Package][]File{}
	for _, f := range files {
		if f.Pkg != nil && needed[f.Pkg] {
			grouped[f.Pkg] = append(grouped[f.Pkg], f)
		}
	}
	indexes := map[*types.Package]*ssaIndex{}
	for pkg, members := range grouped {
		indexes[pkg] = newSSAIndex(members, prebuilt)
	}
	for i := range files {
		if idx := indexes[files[i].Pkg]; idx != nil {
			files[i].ssa = idx
		}
	}
}

func packageNeedsSSA(rules [][]ConfiguredRule, group []int) bool {
	for _, i := range group {
		for _, cr := range rules[i] {
			if cr.Severity != Off && cr.Rule != nil && cr.Rule.Meta.NeedsSSA && cr.Rule.AnalyzePackage != nil {
				return true
			}
		}
	}
	return false
}

func bindSSA(ctx *goxlint.Context, rule *goxlint.Rule, idx *ssaIndex) {
	if ctx == nil || rule == nil || !rule.Meta.NeedsSSA || idx == nil {
		return
	}
	ctx.BindSSA(idx.pkgValue, idx.decl, idx.lit)
}
