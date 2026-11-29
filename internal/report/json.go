// Package report provides output renderers for a mytuner Report.
package report

import (
	"encoding/json"
	"io"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

func WriteJSON(w io.Writer, r *mytuner.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(r)
}
