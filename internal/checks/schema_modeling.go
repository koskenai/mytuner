package checks

// Ported from mysql_80_modeling_checks, mysql_datatype_optimization, mysql_schema_sanitization
// and the risk list of check_migration_advisor of MySQLTuner-perl. audit_deprecated_variables,
// which check_migration_advisor also calls, belongs to the deprecated check.

import (
	"context"
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// ModelingCheck looks at JSON columns, invisible indexes, nullable columns, empty or
// view-only schemas and variables that block an upgrade to the next LTS release.
type ModelingCheck struct{}

func init() { register(ModelingCheck{}) }

func (ModelingCheck) Name() string { return "modeling" }

func (ModelingCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Modeling"
	var out []mytuner.Advice
	out = append(out, schemaModeling80(ctx, p, section)...)

	// Data type optimization: nullable columns.
	if n, err := p.One(ctx, "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE IS_NULLABLE = 'YES' AND TABLE_SCHEMA NOT IN ("+schemaSystemDBs+")"); err != nil {
		out = append(out, queryFailed("modeling.nullable-query-failed", section, "the nullable columns", err))
	} else if num(n) > 20 {
		out = append(out, mytuner.Advice{ID: "modeling.many-nullable-columns", Level: mytuner.Info, Section: section,
			Title:   "Many nullable columns",
			Message: fmt.Sprintf("%.0f columns allow NULL.", num(n)),
			Detail:  "Use NOT NULL where possible for better performance.",
			DocRef:  "https://dev.mysql.com/doc/refman/8.4/en/data-size.html"})
	} else {
		out = append(out, mytuner.Advice{ID: "modeling.datatype-ok", Level: mytuner.OK, Section: section,
			Title: "Data types", Message: "No data type optimization recommendations."})
	}

	// Schema sanitization: empty or view-only schemas.
	// perl: the Perl groups information_schema.TABLES by schema, where a schema with no table
	// and no view has no row, so its "empty schema" branch never ran. SCHEMATA is the base here.
	rows, err := schemaRows(ctx, p, "SELECT s.SCHEMA_NAME, "+
		"COALESCE(SUM(CASE WHEN t.TABLE_TYPE = 'BASE TABLE' THEN 1 ELSE 0 END), 0), "+
		"COALESCE(SUM(CASE WHEN t.TABLE_TYPE = 'VIEW' THEN 1 ELSE 0 END), 0) "+
		"FROM information_schema.SCHEMATA s LEFT JOIN information_schema.TABLES t ON t.TABLE_SCHEMA = s.SCHEMA_NAME "+
		"WHERE s.SCHEMA_NAME NOT IN ("+schemaSystemDBs+") GROUP BY s.SCHEMA_NAME "+
		"HAVING COALESCE(SUM(CASE WHEN t.TABLE_TYPE = 'BASE TABLE' THEN 1 ELSE 0 END), 0) = 0 ORDER BY s.SCHEMA_NAME", 3)
	if err != nil {
		out = append(out, queryFailed("modeling.schemas-query-failed", section, "the empty schemas", err))
	} else if len(rows) == 0 {
		out = append(out, mytuner.Advice{ID: "modeling.no-empty-schemas", Level: mytuner.OK, Section: section,
			Title: "Schemas", Message: "No empty or view-only schemas."})
	} else {
		var empty, viewOnly []string
		for _, r := range rows {
			if num(r[2]) > 0 {
				viewOnly = append(viewOnly, fmt.Sprintf("%s (%.0f views)", r[0], num(r[2])))
			} else {
				empty = append(empty, r[0])
			}
		}
		if len(empty) > 0 {
			out = append(out, mytuner.Advice{ID: "modeling.empty-schema", Level: mytuner.Info, Section: section,
				Title:   "Empty schemas",
				Message: fmt.Sprintf("%d schemas have no table and no view: %s.", len(empty), strings.Join(schemaFirstN(empty), ", ")),
				Detail:  "Drop a schema when nothing uses it."})
		}
		if len(viewOnly) > 0 {
			out = append(out, mytuner.Advice{ID: "modeling.view-only-schema", Level: mytuner.Info, Section: section,
				Title:   "Schemas with only views",
				Message: fmt.Sprintf("%d schemas contain only views: %s.", len(viewOnly), strings.Join(schemaFirstN(viewOnly), ", "))})
		}
	}

	// The Perl runs the migration advisor from the InnoDB section, once InnoDB is enabled.
	if p.V("have_innodb") == "YES" {
		out = append(out, schemaMigrationRisks(p, section)...)
	}
	return out
}

// schemaModeling80 is mysql_80_modeling_checks.
func schemaModeling80(ctx context.Context, p *Probe, section string) []mytuner.Advice {
	if !p.GE(8, 0, 0) {
		return nil
	}
	var out []mytuner.Advice
	found := 0
	lim := schemaLimitSQL(p)

	// JSON columns in tables without a virtual generated column.
	jsonCols, err := schemaRows(ctx, p, "SELECT c.TABLE_SCHEMA, c.TABLE_NAME, c.COLUMN_NAME FROM information_schema.COLUMNS c "+
		"WHERE c.DATA_TYPE = 'json' AND c.TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") "+
		"AND NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS v WHERE v.TABLE_SCHEMA = c.TABLE_SCHEMA AND v.TABLE_NAME = c.TABLE_NAME AND v.EXTRA LIKE '%VIRTUAL%') "+
		"ORDER BY c.TABLE_SCHEMA, c.TABLE_NAME, c.ORDINAL_POSITION"+lim, 3)
	if err != nil {
		out = append(out, queryFailed("modeling.json-query-failed", section, "the JSON columns", err))
	} else if len(jsonCols) > 0 {
		var l []string
		for _, r := range jsonCols {
			l = append(l, r[0]+"."+r[1]+"."+r[2])
		}
		found += len(l)
		out = append(out, mytuner.Advice{ID: "modeling.json-without-generated-column", Level: mytuner.Info, Section: section,
			Title:   "JSON columns without generated columns",
			Message: fmt.Sprintf("%d JSON columns are in tables with no virtual generated column to index them.", len(l)),
			Detail:  schemaDetail(fmt.Sprintf("Consider generated columns to index the attributes searched most in the %d JSON columns.", len(l)), l),
			DocRef:  "https://dev.mysql.com/doc/refman/8.4/en/create-table-secondary-indexes.html"})
	}

	// Invisible (MySQL) or ignored (MariaDB 10.6 and later) indexes.
	// perl: the Perl has no DISTINCT, so an index with several columns was listed once per column.
	q := "SELECT DISTINCT TABLE_SCHEMA, TABLE_NAME, INDEX_NAME FROM information_schema.STATISTICS WHERE IS_VISIBLE = 'NO'"
	doc := "https://dev.mysql.com/doc/refman/8.4/en/invisible-indexes.html"
	run := true
	if p.MariaDB() {
		q = "SELECT DISTINCT TABLE_SCHEMA, TABLE_NAME, INDEX_NAME FROM information_schema.STATISTICS WHERE IGNORED = 'YES'"
		doc = "https://mariadb.com/kb/en/ignored-indexes/"
		// perl: the IGNORED column exists from MariaDB 10.6; on older releases the query only failed.
		run = p.GE(10, 6, 0)
	}
	if run {
		inv, err := schemaRows(ctx, p, q+" AND TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") ORDER BY TABLE_SCHEMA, TABLE_NAME, INDEX_NAME"+lim, 3)
		if err != nil {
			out = append(out, queryFailed("modeling.invisible-query-failed", section, "the invisible indexes", err))
		} else if len(inv) > 0 {
			var l []string
			for _, r := range inv {
				l = append(l, r[0]+"."+r[1]+"."+r[2])
			}
			found += len(l)
			out = append(out, mytuner.Advice{ID: "modeling.invisible-index", Level: mytuner.Info, Section: section,
				Title:   "Invisible indexes",
				Message: fmt.Sprintf("%d indexes are invisible to the optimizer but still cost writes.", len(l)),
				Detail:  schemaDetail("Drop each one if it is no longer needed, or make it visible again.", l), DocRef: doc})
		}
	}
	if found == 0 && len(out) == 0 {
		out = append(out, mytuner.Advice{ID: "modeling.version-features-ok", Level: mytuner.OK, Section: section,
			Title: "JSON and invisible indexes", Message: "No JSON or invisible index issues found."})
	}
	return out
}

// schemaMigrationRisks is the risk list of check_migration_advisor.
func schemaMigrationRisks(p *Probe, section string) []mytuner.Advice {
	var risks []string
	add := func(v, note string) { risks = append(risks, v+": "+note) }
	if !p.MariaDB() {
		if p.VHas("default_authentication_plugin") {
			add("default_authentication_plugin", "MySQL 9.0 removed it. Use caching_sha2_password, or mysql_native_password if it is enabled.")
		}
		if p.VHas("binlog_transaction_dependency_tracking") {
			add("binlog_transaction_dependency_tracking", "MySQL 8.4 removed it.")
		}
		if p.VHas("avoid_temporal_upgrade") {
			add("avoid_temporal_upgrade", "MySQL 8.4 removed it. An upgrade from a very old version (5.5) may need a manual temporal upgrade.")
		}
		if p.VHas("expire_logs_days") {
			add("expire_logs_days", "MySQL 8.4 removed it. Use binlog_expire_logs_seconds instead.")
		}
		if p.V("character_set_server") == "utf8" {
			add("character_set_server", "utf8 (an alias for utf8mb3) is deprecated. A future release will remove it. Use utf8mb4 instead.")
		}
	} else {
		if p.VHas("innodb_defragment") {
			add("innodb_defragment", "MariaDB 11.x removed it. MariaDB no longer supports defragmentation this way.")
		}
		if p.VHas("innodb_change_buffering") {
			add("innodb_change_buffering", "MariaDB 11.x removed it. MariaDB no longer uses the change buffer.")
		}
		if p.VHas("max_tmp_tables") {
			add("max_tmp_tables", "MariaDB 11.3 and later removed it.")
		}
	}
	if strings.Contains(p.V("sql_mode"), "NO_AUTO_CREATE_USER") {
		add("sql_mode", "Modern versions removed NO_AUTO_CREATE_USER. Make sure that no script uses it.")
	}
	if len(risks) == 0 {
		return []mytuner.Advice{{ID: "modeling.no-migration-risks", Level: mytuner.OK, Section: section,
			Title: "Upgrade to the next LTS", Message: "mytuner found no major migration risk for the current LTS releases."}}
	}
	return []mytuner.Advice{{ID: "modeling.migration-risks", Level: mytuner.Warn, Section: section,
		Title:   "Migration risks",
		Message: fmt.Sprintf("%d settings may break an upgrade to the next LTS release.", len(risks)),
		Detail:  schemaList(risks)}}
}
