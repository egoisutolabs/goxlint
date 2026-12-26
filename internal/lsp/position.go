package lsp

import (
	"sort"
	"unicode/utf16"
	"unicode/utf8"
)

// Mapper converts between byte offsets in src and LSP UTF-16 positions.
// Line breaks are `\n`. A `\r` before `\n` stays on the line and counts as
// one UTF-16 unit.
type Mapper struct {
	src    []byte
	starts []int
}

// NewMapper records the byte offset of each line start in src.
func NewMapper(src []byte) *Mapper {
	starts := []int{0}
	for i, b := range src {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &Mapper{src: src, starts: starts}
}

// Position returns the LSP position of a byte offset. Offsets below 0 clamp
// to 0. Offsets past the end of the source clamp to the end.
func (m *Mapper) Position(offset int) Position {
	if offset < 0 {
		offset = 0
	}
	if offset > len(m.src) {
		offset = len(m.src)
	}
	line := sort.Search(len(m.starts), func(i int) bool {
		return m.starts[i] > offset
	}) - 1
	start := m.starts[line]
	return Position{Line: uint32(line), Character: uint32(utf16Len(m.src[start:offset]))}
}

// Offset returns the byte offset of p. A character past the end of the line
// clamps to the line end. A line past the last line clamps to len(src).
func (m *Mapper) Offset(p Position) int {
	if int(p.Line) >= len(m.starts) {
		return len(m.src)
	}
	start := m.starts[p.Line]
	end := m.lineEnd(int(p.Line))
	remain := int(p.Character)
	off := start
	for off < end && remain > 0 {
		r, size := utf8.DecodeRune(m.src[off:end])
		units := utf16Units(r)
		if units > remain {
			break
		}
		remain -= units
		off += size
	}
	return off
}

// Range returns the LSP range from start to end byte offsets.
func (m *Mapper) Range(start, end int) Range {
	return Range{Start: m.Position(start), End: m.Position(end)}
}

// OffsetOf returns the byte offset of a 1-based line and 1-based byte column,
// as token.Position reports them from PositionFor(pos, false).
func (m *Mapper) OffsetOf(line, column int) int {
	if line < 1 {
		line = 1
	}
	if line > len(m.starts) {
		return len(m.src)
	}
	if column < 1 {
		column = 1
	}
	start := m.starts[line-1]
	offset := start + column - 1
	end := m.lineEnd(line - 1)
	if offset > end {
		return end
	}
	return offset
}

func (m *Mapper) lineEnd(line int) int {
	if line+1 < len(m.starts) {
		return m.starts[line+1] - 1
	}
	return len(m.src)
}

func utf16Len(b []byte) int {
	n := 0
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		n += utf16Units(r)
		b = b[size:]
	}
	return n
}

func utf16Units(r rune) int {
	n := utf16.RuneLen(r)
	if n < 1 {
		return 1
	}
	return n
}
