package fim

import (
	"slices"
	"strings"
)

// Clean trims a raw completion for display: trailing whitespace, text that already follows
// the cursor on the current line, and trailing lines that repeat the code below the cursor.
// It returns "" when nothing useful is left.
func Clean(content string, local Local) string {
	content = strings.TrimRight(content, " \t\r\n")
	if strings.TrimSpace(content) == "" {
		return ""
	}

	lines := strings.Split(content, "\n")
	if len(lines) == 1 && local.LineCurSuffix != "" {
		lineSuffix := strings.TrimRight(local.LineCurSuffix, " \t")
		if lineSuffix != "" && strings.HasSuffix(content, lineSuffix) {
			content = strings.TrimSuffix(content, lineSuffix)
			lines = []string{content}
		}
	}

	below := nonEmptyTrimmed(local.SuffixLines)
	if len(lines) > 1 && len(below) > 0 {
		for repeat := min(len(below), len(lines)-1); repeat > 0; repeat-- {
			tail := nonEmptyTrimmed(lines[len(lines)-repeat:])
			if len(tail) == repeat && slices.Equal(tail, below[:repeat]) {
				lines = lines[:len(lines)-repeat]
				break
			}
		}
	}

	content = strings.TrimRight(strings.Join(lines, "\n"), " \t\r\n")
	if strings.TrimSpace(content) == "" {
		return ""
	}
	return content
}

func nonEmptyTrimmed(lines []string) []string {
	trimmed := []string{}
	for _, line := range lines {
		if text := strings.TrimSpace(line); text != "" {
			trimmed = append(trimmed, text)
		}
	}
	return trimmed
}
