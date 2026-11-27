package textdoc

import "testing"

func TestColumnConversions(t *testing.T) {
	line := "aé😀b"
	cases := []struct {
		encoding string
		column   int
		byteOff  int
	}{
		{EncodingUTF8, 0, 0},
		{EncodingUTF8, 3, 3},
		{EncodingUTF8, 7, 7},
		{EncodingUTF8, 99, len(line)},
		{EncodingUTF16, 2, 3},
		{EncodingUTF16, 4, 7},
		{EncodingUTF16, 5, 8},
		{EncodingUTF32, 2, 3},
		{EncodingUTF32, 3, 7},
		{EncodingUTF32, 4, 8},
	}
	for _, testCase := range cases {
		if got := ColumnToByte(line, testCase.column, testCase.encoding); got != testCase.byteOff {
			t.Errorf("ColumnToByte(%s, %d) = %d, want %d", testCase.encoding, testCase.column, got, testCase.byteOff)
		}
		if testCase.column > 5 {
			continue
		}
		if got := ByteToColumn(line, testCase.byteOff, testCase.encoding); got != testCase.column {
			t.Errorf("ByteToColumn(%s, %d) = %d, want %d", testCase.encoding, testCase.byteOff, got, testCase.column)
		}
	}
}

func TestColumnToByteSnapsToRuneStart(t *testing.T) {
	if got := ColumnToByte("aé", 2, EncodingUTF8); got != 1 {
		t.Fatalf("a column inside é must snap back to its start, got %d", got)
	}
}

func TestApplyChange(t *testing.T) {
	text := "package main\n\nfunc main() {\n}\n"
	replaced := ApplyChange(text, &Range{Start: Position{2, 5}, End: Position{2, 9}}, "run", EncodingUTF16)
	if replaced != "package main\n\nfunc run() {\n}\n" {
		t.Fatalf("range edit: %q", replaced)
	}
	if full := ApplyChange(text, nil, "x", EncodingUTF16); full != "x" {
		t.Fatalf("full replacement: %q", full)
	}
	inserted := ApplyChange("a\nb", &Range{Start: Position{1, 1}, End: Position{1, 1}}, "\nc", EncodingUTF8)
	if inserted != "a\nb\nc" {
		t.Fatalf("insert at end: %q", inserted)
	}
}

func TestSplitLinesDropsCarriageReturns(t *testing.T) {
	lines := SplitLines("one\r\ntwo\n")
	if len(lines) != 3 || lines[0] != "one" || lines[1] != "two" || lines[2] != "" {
		t.Fatalf("lines = %q", lines)
	}
}

func TestFirstDifferentLine(t *testing.T) {
	if line := FirstDifferentLine("a\nb\nc", "a\nB\nc"); line != 1 {
		t.Fatalf("changed line = %d", line)
	}
	if line := FirstDifferentLine("a\nb", "a\nb\nc"); line != 1 {
		t.Fatalf("appended line = %d", line)
	}
	if line := FirstDifferentLine("same", "same"); line != -1 {
		t.Fatalf("equal texts = %d", line)
	}
}
