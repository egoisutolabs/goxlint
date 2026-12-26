package lsp

import (
	"testing"
	"unicode/utf8"
)

func TestMapperPosition(t *testing.T) {
	tests := []struct {
		name   string
		src    string
		offset int
		want   Position
	}{
		{"ascii start", "abc", 0, Position{Line: 0, Character: 0}},
		{"ascii middle", "abc", 2, Position{Line: 0, Character: 2}},
		{"ascii second line", "ab\ncd", 4, Position{Line: 1, Character: 1}},
		{"e acute before offset", "café", 5, Position{Line: 0, Character: 4}},
		{"e acute after", "café!", 6, Position{Line: 0, Character: 5}},
		{"japanese", "日本語", 6, Position{Line: 0, Character: 2}},
		{"japanese end", "日本語", 9, Position{Line: 0, Character: 3}},
		{"emoji outside BMP", "a😀b", 1, Position{Line: 0, Character: 1}},
		{"emoji after", "a😀b", 5, Position{Line: 0, Character: 3}},
		{"emoji end", "a😀b", 6, Position{Line: 0, Character: 4}},
		{"CRLF at CR", "ab\r\ncd", 2, Position{Line: 0, Character: 2}},
		{"CRLF at LF", "ab\r\ncd", 3, Position{Line: 0, Character: 3}},
		{"CRLF next line", "ab\r\ncd", 4, Position{Line: 1, Character: 0}},
		{"offset at len", "ab\n", 3, Position{Line: 1, Character: 0}},
		{"offset past end", "ab", 9, Position{Line: 0, Character: 2}},
		{"negative offset", "ab", -3, Position{Line: 0, Character: 0}},
		{"empty source", "", 0, Position{Line: 0, Character: 0}},
		{"empty source past end", "", 4, Position{Line: 0, Character: 0}},
		{"invalid UTF-8", "a\xffb", 2, Position{Line: 0, Character: 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewMapper([]byte(tt.src)).Position(tt.offset)
			if got != tt.want {
				t.Errorf("Position(%d) = %+v, want %+v", tt.offset, got, tt.want)
			}
		})
	}
}

func TestMapperOffset(t *testing.T) {
	tests := []struct {
		name string
		src  string
		pos  Position
		want int
	}{
		{"ascii", "abc", Position{Line: 0, Character: 2}, 2},
		{"e acute", "café", Position{Line: 0, Character: 4}, 5},
		{"japanese", "日本語", Position{Line: 0, Character: 2}, 6},
		{"emoji", "a😀b", Position{Line: 0, Character: 3}, 5},
		{"CRLF line end", "ab\r\ncd", Position{Line: 0, Character: 3}, 3},
		{"past line end", "ab\ncd", Position{Line: 0, Character: 9}, 2},
		{"past last line", "ab\ncd", Position{Line: 4, Character: 0}, 5},
		{"empty source", "", Position{Line: 0, Character: 0}, 0},
		{"empty source past line", "", Position{Line: 2, Character: 1}, 0},
		{"second line", "ab\ncd", Position{Line: 1, Character: 1}, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewMapper([]byte(tt.src)).Offset(tt.pos)
			if got != tt.want {
				t.Errorf("Offset(%+v) = %d, want %d", tt.pos, got, tt.want)
			}
		})
	}
}

func TestMapperRange(t *testing.T) {
	m := NewMapper([]byte("café\n😀"))
	got := m.Range(3, 10)
	want := Range{
		Start: Position{Line: 0, Character: 3},
		End:   Position{Line: 1, Character: 2},
	}
	if got != want {
		t.Errorf("Range = %+v, want %+v", got, want)
	}
}

func TestMapperOffsetOf(t *testing.T) {
	tests := []struct {
		name         string
		src          string
		line, column int
		want         int
	}{
		{"first byte", "abc", 1, 1, 0},
		{"ascii column", "abc", 1, 3, 2},
		{"e acute column is bytes", "café", 1, 4, 3},
		{"second line", "ab\ncd", 2, 2, 4},
		{"CRLF column counts CR", "ab\r\ncd", 1, 4, 3},
		{"column past line", "ab\ncd", 1, 9, 2},
		{"line past end", "ab\ncd", 9, 1, 5},
		{"empty source", "", 1, 1, 0},
		{"zero line clamps", "abc", 0, 1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewMapper([]byte(tt.src)).OffsetOf(tt.line, tt.column)
			if got != tt.want {
				t.Errorf("OffsetOf(%d, %d) = %d, want %d", tt.line, tt.column, got, tt.want)
			}
		})
	}
}

func TestMapperRoundTripRuneBoundaries(t *testing.T) {
	src := []byte("a\né日本語😀\r\nx\xffz")
	m := NewMapper(src)
	for offset := 0; offset <= len(src); {
		if got := m.Offset(m.Position(offset)); got != offset {
			t.Errorf("Offset(Position(%d)) = %d", offset, got)
		}
		if offset == len(src) {
			break
		}
		_, size := utf8.DecodeRune(src[offset:])
		offset += size
	}
}
