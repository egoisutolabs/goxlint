package lintrun

import (
	"go/ast"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/internal/config"
	"github.com/egoisutolabs/goxlint/internal/engine"
)

func TestLintNeedsSSAEnablesTypedMode(t *testing.T) {
	dir := testdataModule(t)
	src := []byte("package pkg\n\nfunc f() {}\n")
	rule := &goxlint.Rule{
		Meta: goxlint.Meta{Name: "ssa", Category: goxlint.Correctness, NeedsSSA: true},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(goxlint.On(func(fn *ast.FuncDecl) {
				if ctx.TypesInfo == nil || ctx.SSA(fn) == nil {
					ctx.Report(goxlint.Diagnostic{Node: fn.Name, Message: "missing ssa"})
				}
			}))
		},
	}
	cfg := filepath.Join(t.TempDir(), ".goxlintrc.json")
	if err := os.WriteFile(cfg, []byte(`{"rules":{"test/ssa":"error"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Lint(Request{
		Dir:        dir,
		Filename:   filepath.Join("pkg", "buffer.go"),
		Source:     src,
		ConfigPath: cfg,
		Registry:   config.NewRegistry(goxlint.Plugin{Name: "test", Rules: []*goxlint.Rule{rule}}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Typed {
		t.Fatal("NeedsSSA did not enable typed mode")
	}
	if len(result.Diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", result.Diagnostics)
	}
}

func TestLintOverlayBuffer(t *testing.T) {
	dir := testdataModule(t)
	src := []byte("package pkg\n\nvar bad = 1\nvar typed = \"buffer\"\n")
	result, err := Lint(Request{
		Dir:      dir,
		Filename: filepath.Join("pkg", "buffer.go"),
		Source:   src,
		Registry: config.NewRegistry(testPlugin()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Ignored || !result.Typed || result.File == nil {
		t.Fatalf("ignored=%t typed=%t file=%v", result.Ignored, result.Typed, result.File)
	}
	if string(result.File.Source) != string(src) {
		t.Fatalf("lint used disk contents: %q", result.File.Source)
	}
	if len(result.LoadErrors) != 0 {
		t.Fatalf("load errors: %v", result.LoadErrors)
	}

	got := map[string]engine.Diagnostic{}
	for _, d := range result.Diagnostics {
		got[d.RuleID] = d
	}
	for _, id := range []string{"test/file", "test/typed", "test/pkg"} {
		d, ok := got[id]
		if !ok {
			t.Fatalf("missing %s in %#v", id, result.Diagnostics)
		}
		if filepath.Base(d.Filename) != "buffer.go" {
			t.Fatalf("%s reported %s, want buffer.go", id, filepath.ToSlash(d.Filename))
		}
	}
	if len(result.Files) < 2 {
		t.Fatalf("package rule needs the sibling file, got %d files", len(result.Files))
	}
}

func TestLintIgnoredFileSkipsLoad(t *testing.T) {
	dir := testdataModule(t)
	result, err := Lint(Request{
		Dir:      dir,
		Filename: "ignored.go",
		Source:   []byte("this is not valid Go"),
		Registry: config.NewRegistry(testPlugin()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Ignored {
		t.Fatal("want Ignored")
	}
	if result.File != nil || len(result.Files) != 0 || len(result.AllResults) != 0 || len(result.Diagnostics) != 0 || len(result.LoadErrors) != 0 {
		t.Fatalf("ignored file was loaded: %+v", result)
	}
}

func TestLintMissingDirectoryStillParses(t *testing.T) {
	dir := testdataModule(t)
	src := []byte("package fresh\n\nvar bad = 1\n")
	result, err := Lint(Request{
		Dir:        dir,
		Filename:   filepath.Join("missing", "buffer.go"),
		Source:     src,
		ConfigPath: "syntax.json",
		Registry:   config.NewRegistry(syntaxPlugin()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Ignored || result.Typed || result.File == nil {
		t.Fatalf("ignored=%t typed=%t file=%v", result.Ignored, result.Typed, result.File)
	}
	if len(result.LoadErrors) != 0 {
		t.Fatalf("missing directory failed to parse: %v", result.LoadErrors)
	}
	if len(result.Diagnostics) != 1 || result.Diagnostics[0].RuleID != "test/file" {
		t.Fatalf("want one file-rule diagnostic, got %#v", result.Diagnostics)
	}
	if _, err := os.Stat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Fatalf("created missing directory: %v", err)
	}
}

func testdataModule(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", "mod"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func testPlugin() goxlint.Plugin {
	return goxlint.Plugin{Name: "test", Rules: []*goxlint.Rule{
		fileRule(false),
		{
			Meta: goxlint.Meta{Name: "typed", Category: goxlint.Correctness, NeedsTypes: true},
			Create: func(ctx *goxlint.Context) goxlint.Visitor {
				return goxlint.Visit(goxlint.On(func(id *ast.Ident) {
					if id.Name == "typed" && ctx.TypesInfo != nil && ctx.TypesInfo.TypeOf(id).String() == "string" {
						ctx.Report(goxlint.Diagnostic{Node: id, Message: "typed buffer"})
					}
				}))
			},
		},
		{
			Meta: goxlint.Meta{Name: "pkg", Category: goxlint.Correctness, NeedsTypes: true},
			AnalyzePackage: func(pkg *goxlint.PackageContext) {
				found := false
				for _, file := range pkg.Files {
					ast.Inspect(file.File, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok && id.Name == "SiblingMarker" {
							found = true
						}
						return true
					})
				}
				if !found {
					return
				}
				for _, file := range pkg.Files {
					if filepath.Base(file.Filename) == "buffer.go" {
						file.Report(goxlint.Diagnostic{Node: file.File.Name, Message: "saw sibling"})
					}
				}
			},
		},
	}}
}

func syntaxPlugin() goxlint.Plugin {
	return goxlint.Plugin{Name: "test", Rules: []*goxlint.Rule{fileRule(false)}}
}

func fileRule(typed bool) *goxlint.Rule {
	return &goxlint.Rule{
		Meta: goxlint.Meta{Name: "file", Category: goxlint.Correctness, NeedsTypes: typed},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(goxlint.On(func(id *ast.Ident) {
				if id.Name == "bad" {
					ctx.Report(goxlint.Diagnostic{Node: id, Message: "rename bad"})
				}
			}))
		},
	}
}
