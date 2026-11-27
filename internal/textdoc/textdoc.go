// Package textdoc holds open documents and converts LSP positions to byte offsets.
package textdoc

import (
	"strings"
	"unicode/utf8"
)

// Position encodings defined by LSP 3.17. UTF-16 is the default when the client offers nothing.
const (
	EncodingUTF8  = "utf-8"
	EncodingUTF16 = "utf-16"
	EncodingUTF32 = "utf-32"
)

// Position is an LSP position: a zero-based line and a column counted in the negotiated encoding.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Range is an LSP range.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Document is one open text document.
type Document struct {
	URI          string
	LanguageID   string
	Version      int
	Text         string
	LastEditLine int
}

// SplitLines splits text into lines without their line terminators ("\n" or "\r\n").
func SplitLines(text string) []string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		lines[index] = strings.TrimSuffix(line, "\r")
	}
	return lines
}

// ColumnToByte converts a column in the given encoding to a byte offset within line,
// clamped to the line length.
func ColumnToByte(line string, column int, encoding string) int {
	if column <= 0 {
		return 0
	}
	if encoding == EncodingUTF8 {
		if column > len(line) {
			return len(line)
		}
		for column > 0 && column < len(line) && !utf8.RuneStart(line[column]) {
			column--
		}
		return column
	}
	units := 0
	for offset, char := range line {
		if units >= column {
			return offset
		}
		units += unitsOf(char, encoding)
	}
	return len(line)
}

// ByteToColumn converts a byte offset within line to a column in the given encoding.
func ByteToColumn(line string, offset int, encoding string) int {
	if offset > len(line) {
		offset = len(line)
	}
	if encoding == EncodingUTF8 {
		return offset
	}
	units := 0
	for index, char := range line {
		if index >= offset {
			break
		}
		units += unitsOf(char, encoding)
	}
	return units
}

func unitsOf(char rune, encoding string) int {
	if encoding == EncodingUTF16 && char >= 0x10000 {
		return 2
	}
	return 1
}

// OffsetOf converts a position to a byte offset in the whole text.
func OffsetOf(text string, position Position, encoding string) int {
	lineStart := 0
	for line := 0; line < position.Line; line++ {
		next := strings.IndexByte(text[lineStart:], '\n')
		if next < 0 {
			return len(text)
		}
		lineStart += next + 1
	}
	lineEnd := strings.IndexByte(text[lineStart:], '\n')
	if lineEnd < 0 {
		lineEnd = len(text)
	} else {
		lineEnd += lineStart
	}
	lineText := strings.TrimSuffix(text[lineStart:lineEnd], "\r")
	return lineStart + ColumnToByte(lineText, position.Character, encoding)
}

// ApplyChange applies one content change: a full replacement when changeRange is nil,
// otherwise a replacement of the given range.
func ApplyChange(text string, changeRange *Range, newText string, encoding string) string {
	if changeRange == nil {
		return newText
	}
	start := OffsetOf(text, changeRange.Start, encoding)
	end := OffsetOf(text, changeRange.End, encoding)
	if end < start {
		start, end = end, start
	}
	return text[:start] + newText + text[end:]
}

// FirstDifferentLine returns the first line where the two texts differ, or -1 if they are equal.
func FirstDifferentLine(before string, after string) int {
	if before == after {
		return -1
	}
	beforeLines := strings.Split(before, "\n")
	afterLines := strings.Split(after, "\n")
	for index := 0; index < len(beforeLines) && index < len(afterLines); index++ {
		if beforeLines[index] != afterLines[index] {
			return index
		}
	}
	if len(beforeLines) < len(afterLines) {
		return len(beforeLines) - 1
	}
	return len(afterLines) - 1
}
