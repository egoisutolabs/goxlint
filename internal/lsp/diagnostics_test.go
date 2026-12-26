package lsp

import (
	"encoding/json"
	"go/token"
	"path/filepath"
	"testing"

	"github.com/egoisutolabs/goxlint/internal/engine"
)

func TestToDiagnosticsMapsBufferFindings(t *testing.T) {
	src := []byte("package pkg\n\nvar label = \"日本語\"; var bad = 1\n")
	filename := filepath.Join("pkg", "buffer.go")
	sibling := filepath.Join("pkg", "sibling.go")
	diags := []engine.Diagnostic{{
		RuleID:   "test/file",
		Severity: engine.Error,
		Filename: filename,
		Start:    token.Position{Line: 3, Column: 30},
		End:      token.Position{Line: 3, Column: 33},
		Message:  "rename bad",
		Help:     "use good",
		Related: []engine.Related{{
			Filename: sibling,
			Start:    token.Position{Line: 3, Column: 7},
			End:      token.Position{Line: 3, Column: 20},
			Message:  "sibling marker",
		}},
	}}
	files := []engine.File{{
		Filename: sibling,
		Source:   []byte("package pkg\n\nconst SiblingMarker = true\n"),
	}}
	got := toDiagnostics(src, diags, files, filename)
	if len(got) != 1 {
		t.Fatalf("got %d diagnostics, want 1", len(got))
	}
	d := got[0]
	if d.Range.Start != (Position{Line: 2, Character: 23}) || d.Range.End != (Position{Line: 2, Character: 26}) {
		t.Errorf("range = %+v", d.Range)
	}
	if d.Severity != SeverityError || d.Code != "test/file" || d.Source != "goxlint" {
		t.Errorf("mapped diagnostic = %+v", d)
	}
	if d.Message != "rename bad\nuse good" {
		t.Errorf("Message = %q", d.Message)
	}
	if string(d.Data) != "0" {
		t.Errorf("Data = %s, want 0", d.Data)
	}
	if len(d.RelatedInformation) != 1 {
		t.Fatalf("related = %#v", d.RelatedInformation)
	}
	rel := d.RelatedInformation[0]
	if rel.Location.Range.Start != (Position{Line: 2, Character: 6}) {
		t.Errorf("related range = %+v", rel.Location.Range)
	}
}

func TestToDiagnosticsRelatedWithoutSource(t *testing.T) {
	src := []byte("package p\n")
	filename := "a.go"
	diags := []engine.Diagnostic{{
		RuleID:   "test/file",
		Severity: engine.Warn,
		Filename: filename,
		Start:    token.Position{Line: 1, Column: 1},
		End:      token.Position{Line: 1, Column: 8},
		Message:  "finding",
		Related: []engine.Related{{
			Filename: "missing.go",
			Start:    token.Position{Line: 4, Column: 2},
			End:      token.Position{Line: 4, Column: 5},
			Message:  "elsewhere",
		}},
	}}
	got := toDiagnostics(src, diags, nil, filename)
	if len(got) != 1 || len(got[0].RelatedInformation) != 1 {
		t.Fatalf("got %#v", got)
	}
	want := Range{Start: Position{Line: 3}, End: Position{Line: 3}}
	if got[0].RelatedInformation[0].Location.Range != want {
		t.Errorf("related range = %+v, want %+v", got[0].RelatedInformation[0].Location.Range, want)
	}
	if got[0].Severity != SeverityWarning {
		t.Errorf("Severity = %d, want warning", got[0].Severity)
	}
}

func TestToDiagnosticsEmptyIsNonNil(t *testing.T) {
	got := toDiagnostics([]byte("package p\n"), nil, nil, "a.go")
	if got == nil {
		t.Fatal("toDiagnostics returned nil, want empty slice")
	}
	raw, err := json.Marshal(PublishDiagnosticsParams{URI: "file:///a.go", Diagnostics: got})
	if err != nil {
		t.Fatal(err)
	}
	if !containsJSONEmptyDiagnostics(raw) {
		t.Fatalf("marshaled %s, want diagnostics []", raw)
	}
}
