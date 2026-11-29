package report

import (
	"fmt"
	"strings"
)

// cleanText makes server-controlled text safe for a terminal. Table, column, index and
// account names and error log lines come from the server, so they can hold an ESC that
// starts an escape sequence. Each C0 control character except the newline, DEL and each
// C1 control character becomes a visible \xNN or \uNNNN. A tab becomes a space.
func cleanText(s string) string {
	clean := true
	for _, r := range s {
		if isControl(r) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r >= 0x80 && r <= 0x9f:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isControl(r rune) bool {
	return (r < 0x20 && r != '\n') || r == 0x7f || (r >= 0x80 && r <= 0x9f)
}
