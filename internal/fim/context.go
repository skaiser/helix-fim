// Package fim builds fill-in-the-middle requests for llama-server's /infill endpoint:
// the local context around the cursor, a ring buffer of extra context chunks, a result
// cache and an HTTP client with endpoint fallback. The approach follows ggml-org/llama.vim.
package fim

import (
	"strings"
)

// Local is the context around the cursor, split the way /infill wants it:
// Prefix = whole lines above the cursor, Middle = the current line up to the cursor
// (sent as "prompt", after the FIM middle token), Suffix = the rest of the current line
// and the lines below.
type Local struct {
	Prefix string
	Middle string
	Suffix string

	// Indent is the current line's leading whitespace, sent as n_indent so generation
	// stops when the model dedents past the current block.
	Indent int

	LineCur       string
	LineCurPrefix string
	LineCurSuffix string

	// BlankLine is true when the current line is only whitespace. The line is then sent as
	// empty and the completion replaces it from column 0, indentation included.
	BlankLine bool

	// SuffixLines are the whole lines below the cursor, used to trim completions that
	// repeat the existing code.
	SuffixLines []string
}

// BuildLocal cuts the context around (lineIndex, byteColumn) from lines.
func BuildLocal(lines []string, lineIndex int, byteColumn int, prefixLines int, suffixLines int) Local {
	if lineIndex < 0 {
		lineIndex = 0
	}
	if lineIndex >= len(lines) {
		lineIndex = len(lines) - 1
	}
	lineCur := ""
	if lineIndex >= 0 {
		lineCur = lines[lineIndex]
	}
	if byteColumn > len(lineCur) {
		byteColumn = len(lineCur)
	}
	if byteColumn < 0 {
		byteColumn = 0
	}

	local := Local{
		LineCur:       lineCur,
		LineCurPrefix: lineCur[:byteColumn],
		LineCurSuffix: lineCur[byteColumn:],
	}
	if strings.TrimSpace(lineCur) == "" {
		local.BlankLine = true
		local.LineCurPrefix = ""
		local.LineCurSuffix = ""
	} else {
		local.Indent = len(lineCur) - len(strings.TrimLeft(lineCur, " \t"))
	}

	firstPrefix := max(0, lineIndex-prefixLines)
	above := lines[firstPrefix:max(lineIndex, 0)]
	lastSuffix := min(len(lines), lineIndex+1+suffixLines)
	below := []string{}
	if lineIndex+1 < lastSuffix {
		below = lines[lineIndex+1 : lastSuffix]
	}
	local.SuffixLines = below

	if len(above) > 0 {
		local.Prefix = strings.Join(above, "\n") + "\n"
	}
	local.Middle = local.LineCurPrefix
	local.Suffix = local.LineCurSuffix + "\n" + strings.Join(below, "\n")
	if len(below) > 0 {
		local.Suffix += "\n"
	}
	return local
}
