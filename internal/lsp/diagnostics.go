package lsp

import (
	"encoding/json"
	"go/token"
	"path/filepath"
	"strconv"

	"github.com/egoisutolabs/goxlint/internal/engine"
)

// toDiagnostics maps engine findings for filename onto LSP diagnostics.
// files supplies source for related locations in other loaded files.
func toDiagnostics(src []byte, diags []engine.Diagnostic, files []engine.File, filename string) []Diagnostic {
	mapper := NewMapper(src)
	out := make([]Diagnostic, 0, len(diags))
	want := filepath.Clean(filename)
	for i, d := range diags {
		sameFile := filepath.Clean(d.Filename) == want
		if !sameFile && !d.IsInternalError() {
			continue
		}
		diag := Diagnostic{
			Severity: lspSeverity(d.Severity),
			Code:     d.RuleID,
			Source:   "goxlint",
			Message:  d.Message,
			Data:     json.RawMessage(strconv.Itoa(i)),
		}
		if d.Help != "" {
			diag.Message += "\n" + d.Help
		}
		if sameFile {
			diag.Range = mapperRange(mapper, d.Start, d.End)
			diag.RelatedInformation = relatedInformation(d.Related, files, filename, mapper)
		} else {
			diag.Range = Range{}
		}
		out = append(out, diag)
	}
	return out
}

func relatedInformation(related []engine.Related, files []engine.File, filename string, buffer *Mapper) []DiagnosticRelatedInformation {
	if len(related) == 0 {
		return nil
	}
	out := make([]DiagnosticRelatedInformation, 0, len(related))
	want := filepath.Clean(filename)
	for _, r := range related {
		info := DiagnosticRelatedInformation{
			Location: Location{URI: PathToURI(r.Filename)},
			Message:  r.Message,
		}
		switch {
		case filepath.Clean(r.Filename) == want:
			info.Location.Range = mapperRange(buffer, r.Start, r.End)
		default:
			if src, ok := fileSource(files, r.Filename); ok {
				info.Location.Range = mapperRange(NewMapper(src), r.Start, r.End)
			} else {
				info.Location.Range = lineOnlyRange(r.Start)
			}
		}
		out = append(out, info)
	}
	return out
}

func fileSource(files []engine.File, filename string) ([]byte, bool) {
	want := filepath.Clean(filename)
	for _, f := range files {
		if filepath.Clean(f.Filename) == want {
			return f.Source, true
		}
	}
	return nil, false
}

func mapperRange(m *Mapper, start, end token.Position) Range {
	return Range{
		Start: m.Position(m.OffsetOf(start.Line, start.Column)),
		End:   m.Position(m.OffsetOf(end.Line, end.Column)),
	}
}

func lineOnlyRange(start token.Position) Range {
	line := start.Line
	if line < 1 {
		line = 1
	}
	pos := Position{Line: uint32(line - 1)}
	return Range{Start: pos, End: pos}
}

func lspSeverity(sev engine.Severity) int {
	switch sev {
	case engine.Error:
		return SeverityError
	case engine.Warn:
		return SeverityWarning
	default:
		return 0
	}
}
