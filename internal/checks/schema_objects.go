package checks

// Ported from check_metadata_perf, mysql_views, mysql_triggers and mysql_routines of MySQLTuner-perl.

import (
	"context"
	"fmt"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// SchemaObjectsCheck says whether reading information_schema updates InnoDB statistics.
// The Perl subs for views, triggers and routines print only a header and a version gate.
type SchemaObjectsCheck struct{}

func init() { register(SchemaObjectsCheck{}) }

func (SchemaObjectsCheck) Name() string { return "schema_objects" }

func (SchemaObjectsCheck) Run(_ context.Context, p *Probe) []mytuner.Advice {
	const section = "Schema objects"
	var out []mytuner.Advice
	if p.VHas("innodb_stats_on_metadata") && p.V("innodb_stats_on_metadata") == "ON" {
		out = append(out, mytuner.Advice{ID: "schema_objects.stats-on-metadata", Level: mytuner.Warn, Section: section,
			Title:   "Statistics updated on metadata queries",
			Message: "innodb_stats_on_metadata is ON, so every query on information_schema updates the InnoDB statistics.",
			Detail:  "Set innodb_stats_on_metadata = OFF.", DocRef: p.docVar("innodb_stats_on_metadata")})
	} else {
		msg := "Queries on information_schema do not update the InnoDB statistics."
		if p.VHas("innodb_stats_on_metadata") {
			msg = fmt.Sprintf("innodb_stats_on_metadata is %s. %s", p.V("innodb_stats_on_metadata"), msg)
		}
		out = append(out, mytuner.Advice{ID: "schema_objects.stats-on-metadata-off", Level: mytuner.OK, Section: section,
			Title: "Statistics on metadata queries", Message: msg, DocRef: p.docVar("innodb_stats_on_metadata")})
	}
	if !p.GE(5, 5, 0) {
		out = append(out, mytuner.Advice{ID: "schema_objects.version-too-old", Level: mytuner.Info, Section: section,
			Title:   "View, trigger and routine metrics not available",
			Message: "This server version has no view, trigger and routine metrics in information_schema."})
	}
	return out
}
