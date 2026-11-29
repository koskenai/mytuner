package report

import (
	"fmt"
	"io"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// mdEscape keeps s in one table cell. It replaces newlines with spaces, makes control
// characters visible (cleanText) and escapes the characters that can break the table or
// the page: a backslash (it can cancel the escape of a pipe), the pipe, and < and > (an
// HTML comment or tag can hide the rest of the report).
func mdEscape(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = cleanText(s)
	return mdReplacer.Replace(s)
}

var mdReplacer = strings.NewReplacer(`\`, `\\`, "|", `\|`, "<", "&lt;", ">", "&gt;")

// WriteMarkdown writes the report as Markdown for a PR or issue. It prints a title,
// grade, and summary, then one table per Section in first-seen order. Detail and
// DocRef follow the table. Per-database titles carry a "[db]" prefix, as in the terminal report.
func WriteMarkdown(w io.Writer, r *mytuner.Report) error {
	return WriteMarkdownVersion(w, r, "")
}

// WriteMarkdownVersion is WriteMarkdown with the tool version in the footer.
func WriteMarkdownVersion(w io.Writer, r *mytuner.Report, version string) (err error) {
	defer func() {
		if err == nil {
			v := ""
			if version != "" {
				v = " " + version
			}
			_, err = fmt.Fprintf(w, "\n---\n\nMade with [mytuner](https://github.com/koskenai/mytuner)%s by [Kosken](%s).\n", v, BrandURL)
		}
	}()
	if _, err := fmt.Fprintf(w, "# MySQL Tuning Report, server %s\n\n", r.ServerVersion); err != nil {
		return err
	}
	score := ""
	if r.Score > 0 {
		score = fmt.Sprintf(" (health score %d/100)", r.Score)
	}
	if _, err := fmt.Fprintf(w, "**Grade: %s**%s\n\n", r.Grade(), score); err != nil {
		return err
	}

	levels := []mytuner.Level{mytuner.OK, mytuner.Info, mytuner.Todo, mytuner.Warn, mytuner.Bad, mytuner.Unknown}
	parts := make([]string, 0, len(levels))
	for _, l := range levels {
		parts = append(parts, fmt.Sprintf("%d %s", r.Summary[l.String()], l.String()))
	}
	if _, err := fmt.Fprintf(w, "Summary: %s\n\n", strings.Join(parts, " · ")); err != nil {
		return err
	}

	sectionOrder := make([]string, 0)
	grouped := make(map[string][]mytuner.Advice)
	for _, a := range r.Advice {
		if _, seen := grouped[a.Section]; !seen {
			sectionOrder = append(sectionOrder, a.Section)
		}
		grouped[a.Section] = append(grouped[a.Section], a)
	}

	for _, sec := range sectionOrder {
		if _, err := fmt.Fprintf(w, "### %s\n\n", sec); err != nil {
			return err
		}
		if _, err := fmt.Fprint(w, "| Level | Title | Message |\n|-------|-------|---------|\n"); err != nil {
			return err
		}
		// Sub-lines print after the table so the table stays well-formed.
		type subline struct {
			title string
			lines []string
		}
		var subs []subline
		for _, a := range grouped[sec] {
			title := a.Title
			if a.Database != "" {
				title = fmt.Sprintf("[%s] %s", a.Database, a.Title)
			}
			if _, err := fmt.Fprintf(w, "| %s | %s | %s |\n",
				mdEscape(a.Level.String()), mdEscape(title), mdEscape(a.Message)); err != nil {
				return err
			}
			var lines []string
			if a.Detail != "" {
				lines = append(lines, fmt.Sprintf("- _Detail:_ %s", mdEscape(a.Detail)))
			}
			if a.DocRef != "" {
				lines = append(lines, fmt.Sprintf("- _Ref:_ %s", mdEscape(a.DocRef)))
			}
			if len(lines) > 0 {
				subs = append(subs, subline{title: title, lines: lines})
			}
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		for _, s := range subs {
			if _, err := fmt.Fprintf(w, "**%s**\n", mdEscape(s.title)); err != nil {
				return err
			}
			for _, l := range s.lines {
				if _, err := fmt.Fprintln(w, l); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
	}

	return nil
}
