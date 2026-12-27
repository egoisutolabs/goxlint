package lsp

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/internal/engine"
	"github.com/egoisutolabs/goxlint/internal/lsp/jsonrpc"
)

const ignoreReason = "ignored from the editor"

//goxlint:ignore anti-slop/no-any-returns handlerFunc returns a JSON-RPC payload that encoding/json marshals
func (s *Server) handleCodeAction(params json.RawMessage) (any, *jsonrpc.Error) {
	var p CodeActionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.InvalidParams, Message: err.Error()}
	}
	actions := []CodeAction{}
	if !wantsQuickFix(p.Context.Only) {
		return actions, nil
	}
	doc := s.documents[p.TextDocument.URI]
	if doc == nil || !bytes.Equal(doc.text, doc.linted) {
		return actions, nil
	}
	mapper := NewMapper(doc.text)
	for _, ctxDiag := range p.Context.Diagnostics {
		d, ok := matchDiagnostic(doc, ctxDiag)
		if !ok {
			continue
		}
		if action, ok := fixAction(doc, mapper, d, ctxDiag); ok {
			actions = append(actions, action)
		}
		if action, ok := ignoreAction(doc, mapper, d, ctxDiag); ok {
			actions = append(actions, action)
		}
	}
	return actions, nil
}

func wantsQuickFix(only []string) bool {
	if len(only) == 0 {
		return true
	}
	for _, kind := range only {
		if kind == "" || kind == CodeActionQuickFix || strings.HasPrefix(CodeActionQuickFix, kind+".") || strings.HasPrefix(kind, CodeActionQuickFix+".") {
			return true
		}
	}
	return false
}

func matchDiagnostic(doc *document, ctxDiag Diagnostic) (engine.Diagnostic, bool) {
	index, ok := diagnosticIndex(ctxDiag.Data)
	if !ok || index < 0 || index >= len(doc.diags) {
		return engine.Diagnostic{}, false
	}
	d := doc.diags[index]
	if ctxDiag.Code != d.RuleID {
		return engine.Diagnostic{}, false
	}
	return d, true
}

func diagnosticIndex(data json.RawMessage) (int, bool) {
	if len(data) == 0 {
		return 0, false
	}
	var index int
	if err := json.Unmarshal(data, &index); err != nil {
		return 0, false
	}
	return index, true
}

func fixAction(doc *document, mapper *Mapper, d engine.Diagnostic, ctxDiag Diagnostic) (CodeAction, bool) {
	if d.Fix == nil || (d.Fix.Kind != goxlint.FixSafe && d.Fix.Kind != goxlint.FixSuggestion) {
		return CodeAction{}, false
	}
	edits, ok := lspEdits(mapper, doc.text, d.Fix.Edits)
	if !ok {
		return CodeAction{}, false
	}
	title := d.Fix.Message
	if title == "" {
		title = "Apply fix for " + d.RuleID
	}
	return CodeAction{
		Title:       title,
		Kind:        CodeActionQuickFix,
		Diagnostics: []Diagnostic{ctxDiag},
		IsPreferred: d.Fix.Kind == goxlint.FixSafe,
		Edit:        &WorkspaceEdit{Changes: map[string][]TextEdit{doc.uri: edits}},
	}, true
}

func lspEdits(mapper *Mapper, src []byte, edits []engine.Edit) ([]TextEdit, bool) {
	if len(edits) == 0 {
		return nil, false
	}
	out := make([]TextEdit, 0, len(edits))
	for _, e := range edits {
		if e.Start < 0 || e.End < e.Start || e.End > len(src) {
			return nil, false
		}
		out = append(out, TextEdit{
			Range:   mapper.Range(e.Start, e.End),
			NewText: e.NewText,
		})
	}
	return out, true
}

func ignoreAction(doc *document, mapper *Mapper, d engine.Diagnostic, ctxDiag Diagnostic) (CodeAction, bool) {
	if d.IsInternalError() || d.RuleID == "" || d.RuleID == engine.UnusedSuppressionRuleID {
		return CodeAction{}, false
	}
	lineStart := mapper.OffsetOf(d.Start.Line, 1)
	edit, ok := ignoreEdit(doc.text, mapper, lineStart, d.RuleID)
	if !ok {
		return CodeAction{}, false
	}
	return CodeAction{
		Title:       "Ignore " + d.RuleID + " on this line",
		Kind:        CodeActionQuickFix,
		Diagnostics: []Diagnostic{ctxDiag},
		Edit:        &WorkspaceEdit{Changes: map[string][]TextEdit{doc.uri: {edit}}},
	}, true
}

func ignoreEdit(src []byte, mapper *Mapper, lineStart int, ruleID string) (TextEdit, bool) {
	if start, end, ok := previousLineRange(src, lineStart); ok {
		edit, merged, directive := mergeIgnoreDirective(src, mapper, start, end, ruleID)
		if directive {
			return edit, merged
		}
	}
	indent := leadingIndent(src, lineStart)
	insert := indent + "//goxlint:ignore " + ruleID + " " + ignoreReason + lineBreak(src)
	pos := mapper.Position(lineStart)
	return TextEdit{Range: Range{Start: pos, End: pos}, NewText: insert}, true
}

func mergeIgnoreDirective(src []byte, mapper *Mapper, start, end int, ruleID string) (TextEdit, bool, bool) {
	line := string(src[start:end])
	indent := leadingIndent(src, start)
	body := strings.TrimPrefix(line, indent)
	if !strings.HasPrefix(body, "//goxlint:ignore ") {
		return TextEdit{}, false, false
	}
	rest := body[len("//goxlint:ignore "):]
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return TextEdit{}, false, false
	}
	for _, target := range strings.Split(fields[0], ",") {
		if target == ruleID {
			return TextEdit{}, false, true
		}
	}
	ruleStart := start + len(indent) + len("//goxlint:ignore ") + strings.Index(rest, fields[0])
	ruleEnd := ruleStart + len(fields[0])
	return TextEdit{
		Range:   mapper.Range(ruleStart, ruleEnd),
		NewText: fields[0] + "," + ruleID,
	}, true, true
}

func previousLineRange(src []byte, lineStart int) (int, int, bool) {
	if lineStart <= 0 || lineStart > len(src) {
		return 0, 0, false
	}
	end := lineStart
	if src[end-1] == '\n' {
		end--
	}
	if end > 0 && src[end-1] == '\r' {
		end--
	}
	start := end
	for start > 0 && src[start-1] != '\n' {
		start--
	}
	return start, end, true
}

func leadingIndent(src []byte, lineStart int) string {
	if lineStart < 0 {
		lineStart = 0
	}
	if lineStart > len(src) {
		lineStart = len(src)
	}
	i := lineStart
	for i < len(src) && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	return string(src[lineStart:i])
}

func lineBreak(src []byte) string {
	if bytes.Contains(src, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}
