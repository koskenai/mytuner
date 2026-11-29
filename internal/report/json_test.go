package report

import (
	"bytes"
	"testing"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

func TestWriteJSON(t *testing.T) {
	advice := []mytuner.Advice{
		{
			ID:      "memory.shared-buffers-low",
			Level:   mytuner.Warn,
			Section: "memory",
			Title:   "shared_buffers low",
			Message: "shared_buffers is below 25% of RAM.",
			Detail:  "Current value is 128MB; recommended minimum is 512MB.",
			DocRef:  "https://www.postgresql.org/docs/current/runtime-config-resource.html",
		},
		{
			ID:      "security.ssl-ok",
			Level:   mytuner.OK,
			Section: "security",
			Title:   "ssl enabled",
			Message: "SSL is enabled.",
		},
	}
	rep := mytuner.NewReport("MySQL 8.4.3", advice)

	var buf bytes.Buffer
	if err := WriteJSON(&buf, rep); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}

	const want = `{
  "server_version": "MySQL 8.4.3",
  "advice": [
    {
      "id": "memory.shared-buffers-low",
      "level": "warn",
      "section": "memory",
      "title": "shared_buffers low",
      "message": "shared_buffers is below 25% of RAM.",
      "detail": "Current value is 128MB; recommended minimum is 512MB.",
      "doc_ref": "https://www.postgresql.org/docs/current/runtime-config-resource.html"
    },
    {
      "id": "security.ssl-ok",
      "level": "ok",
      "section": "security",
      "title": "ssl enabled",
      "message": "SSL is enabled."
    }
  ],
  "summary": {
    "ok": 1,
    "warn": 1
  },
  "grade": "A"
}
`
	got := buf.String()
	if got != want {
		t.Errorf("JSON mismatch.\ngot:\n%s\nwant:\n%s", got, want)
	}
}
