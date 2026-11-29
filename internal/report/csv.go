package report

import (
	"encoding/csv"
	"io"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// WriteCSV writes one row per advice item in r.Advice order, after a header row
// database,section,level,id,title,message,detail,doc_ref. The grade and summary are
// not included. Use the JSON or terminal output to get them.
func WriteCSV(w io.Writer, r *mytuner.Report) error {
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"database", "section", "level", "id", "title", "message", "detail", "doc_ref"}); err != nil {
		return err
	}
	for _, a := range r.Advice {
		row := []string{a.Database, a.Section, a.Level.String(), a.ID, a.Title, a.Message, a.Detail, a.DocRef}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}
