package checks

// Ported from check_storage_engines and get_type_max of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// EnginesCheck lists the storage engines, the data each one holds, the engines that
// are on but unused, fragmented tables and auto-increment columns near their limit.
type EnginesCheck struct{}

func init() { register(EnginesCheck{}) }

func (EnginesCheck) Name() string { return "engines" }

func (EnginesCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Storage engines"
	var out []mytuner.Advice

	// perl: servers older than 5.1.5 have no information_schema.ENGINES and need SHOW TABLE
	// STATUS per database for sizes and auto-increment values. That path is not ported.
	if !p.GE(5, 1, 5) {
		var on, off []string
		for _, e := range []struct{ v, name string }{{"have_archive", "Archive"}, {"have_bdb", "BDB"}, {"have_federated_engine", "Federated"},
			{"have_innodb", "InnoDB"}, {"have_isam", "ISAM"}, {"have_ndbcluster", "NDBCluster"}} {
			if p.V(e.v) == "YES" {
				on = append(on, e.name)
			} else {
				off = append(off, e.name)
			}
		}
		out = append(out, enginesStatus(section, on, off))
		return out
	}

	q := "SELECT ENGINE, SUPPORT FROM information_schema.ENGINES ORDER BY ENGINE ASC"
	if !p.GE(5, 5, 0) {
		q = "SELECT ENGINE, SUPPORT FROM information_schema.ENGINES WHERE ENGINE NOT IN ('MyISAM', 'MERGE', 'MEMORY') ORDER BY ENGINE"
	}
	if r, err := p.Query(ctx, q); err != nil {
		out = append(out, queryFailed("engines.list-query-failed", section, "the storage engine list", err))
	} else {
		var on, off []string
		for _, row := range r.Rows {
			if len(row) < 2 || row[0] == "" {
				continue
			}
			if row[1] == "YES" || row[1] == "DEFAULT" {
				on = append(on, row[0])
			} else {
				off = append(off, row[0])
			}
		}
		out = append(out, enginesStatus(section, on, off))
	}

	// Data per engine.
	type engStat struct{ size, count, data, index float64 }
	stats := map[string]engStat{}
	r, err := p.Query(ctx, "SELECT ENGINE, SUM(DATA_LENGTH+INDEX_LENGTH), COUNT(ENGINE), SUM(DATA_LENGTH), SUM(INDEX_LENGTH) FROM information_schema.TABLES WHERE TABLE_SCHEMA NOT IN ('information_schema', 'performance_schema', 'mysql') AND ENGINE IS NOT NULL GROUP BY ENGINE ORDER BY ENGINE ASC")
	if err != nil {
		out = append(out, queryFailed("engines.sizes-query-failed", section, "the data size per engine", err))
	} else {
		for _, row := range r.Rows {
			if len(row) < 5 || row[0] == "" || row[0] == "NULL" {
				continue
			}
			stats[row[0]] = engStat{num(row[1]), num(row[2]), num(row[3]), num(row[4])}
		}
		if len(stats) > 0 {
			names := make([]string, 0, len(stats))
			for n := range stats {
				names = append(names, n)
			}
			sort.Strings(names)
			var lines []string
			for _, n := range names {
				s := stats[n]
				lines = append(lines, fmt.Sprintf("%s: %s in %s (data %s, indexes %s)", n, hrBytes(s.size), statsPlural(s.count, "table"), hrBytes(s.data), hrBytes(s.index)))
			}
			out = append(out, mytuner.Advice{ID: "engines.data-by-engine", Level: mytuner.Info, Section: section,
				Title:   "Data per engine",
				Message: fmt.Sprintf("User tables use %s.", statsPlural(float64(len(names)), "storage engine")),
				Detail:  statsDetailList(lines)})
		}

		// An engine that is on but holds no table.
		if _, used := stats["InnoDB"]; !used && p.V("have_innodb") == "YES" {
			a := mytuner.Advice{ID: "engines.innodb-unused", Level: mytuner.Info, Section: section,
				Title:   "InnoDB on but unused",
				Message: "InnoDB is enabled, but no user table uses it."}
			// perl: advises skip-innodb on every version. MySQL 5.7 and later cannot disable InnoDB.
			if p.MariaDB() || !p.GE(5, 7, 0) {
				a.Detail = "Add skip-innodb to the MySQL configuration to disable InnoDB."
			}
			out = append(out, a)
		}
		if _, used := stats["BerkeleyDB"]; !used && p.V("have_bdb") == "YES" {
			out = append(out, mytuner.Advice{ID: "engines.bdb-unused", Level: mytuner.Warn, Section: section,
				Title:   "BDB on but unused",
				Message: "BDB is enabled, but no user table uses it.",
				Detail:  "Add skip-bdb to the MySQL configuration to disable BDB."})
		}
		// perl: the message says MyISAM, but the test is on have_isam and the ISAM engine.
		if _, used := stats["ISAM"]; !used && p.V("have_isam") == "YES" {
			out = append(out, mytuner.Advice{ID: "engines.isam-unused", Level: mytuner.Warn, Section: section,
				Title:   "ISAM on but unused",
				Message: "ISAM is enabled, but no user table uses it.",
				Detail:  "Add skip-isam to the MySQL configuration to disable ISAM (MySQL > 4.1.0)."})
		}
	}

	// Fragmented tables. InnoDB tables count only with innodb_file_per_table.
	notInnoDB := ""
	if !p.VHas("innodb_file_per_table") || p.V("innodb_file_per_table") == "OFF" {
		notInnoDB = " AND NOT ENGINE='InnoDB'"
	}
	fr, err := p.Query(ctx, "SELECT TABLE_SCHEMA, TABLE_NAME, ENGINE, CAST(DATA_FREE AS SIGNED) FROM information_schema.TABLES WHERE TABLE_SCHEMA NOT IN ('information_schema', 'performance_schema', 'mysql') AND DATA_LENGTH/1024/1024>100 AND cast(DATA_FREE as signed)*100/(DATA_LENGTH+INDEX_LENGTH+cast(DATA_FREE as signed)) > 10 AND NOT ENGINE='MEMORY'"+notInnoDB)
	if err != nil {
		out = append(out, queryFailed("engines.fragmentation-query-failed", section, "the fragmented tables", err))
	} else if len(fr.Rows) > 0 {
		total := 0.0
		var lines []string
		for _, row := range fr.Rows {
			if len(row) < 4 {
				continue
			}
			free := num(row[3]) / 1024 / 1024
			total += free
			name := my.QuoteIdent(row[0]) + "." + my.QuoteIdent(row[1])
			sql := "OPTIMIZE TABLE " + name + ";"
			if row[2] == "InnoDB" {
				sql = "ALTER TABLE " + name + " FORCE;"
			}
			lines = append(lines, fmt.Sprintf("%s -- can free %.1f MiB", sql, free))
		}
		out = append(out, mytuner.Advice{ID: "engines.fragmented-tables", Level: mytuner.Warn, Section: section,
			Title:   "Fragmented tables",
			Message: fmt.Sprintf("%s fragmented. Defragmenting them can free %.1f MiB.", statsPlural(float64(len(fr.Rows)), "table")+" are", total),
			Detail:  "Run ALTER TABLE ... FORCE or OPTIMIZE TABLE to defragment tables for better performance:\n" + statsDetailList(lines)})
	} else {
		out = append(out, mytuner.Advice{ID: "engines.no-fragmented-tables", Level: mytuner.OK, Section: section,
			Title: "No fragmented tables", Message: "No table has more than 10% free space."})
	}

	// Auto-increment columns near the maximum of their type.
	if p.GE(5, 0, 0) {
		ar, err := p.Query(ctx, "SELECT t.TABLE_SCHEMA, t.TABLE_NAME, t.TABLE_ROWS, t.AUTO_INCREMENT, c.DATA_TYPE, c.COLUMN_TYPE "+
			"FROM information_schema.TABLES t "+
			"JOIN information_schema.COLUMNS c ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME "+
			"WHERE t.TABLE_SCHEMA NOT IN ('information_schema', 'performance_schema', 'mysql', 'sys') "+
			"AND t.AUTO_INCREMENT IS NOT NULL "+
			"AND c.EXTRA LIKE '%auto_increment%'")
		if err != nil {
			out = append(out, queryFailed("engines.autoincrement-query-failed", section, "the auto-increment values", err))
		} else {
			var lines []string
			for _, row := range ar.Rows {
				if len(row) < 6 || !enginesIsUint(row[3]) {
					continue
				}
				ai := num(row[3])
				if ai <= 1 && num(row[2]) == 0 {
					continue
				}
				limit := enginesTypeMax(row[4], row[5])
				if f := round2(pct(ai, num(limit))); f >= 75 {
					lines = append(lines, fmt.Sprintf("%s.%s: %.2f%% (%s of %s)", row[0], row[1], f, row[3], limit))
				}
			}
			if len(lines) > 0 {
				out = append(out, mytuner.Advice{ID: "engines.autoincrement-near-max", Level: mytuner.Warn, Section: section,
					Title:   "Auto-increment near its limit",
					Message: fmt.Sprintf("%s an auto-increment value at 75%% or more of the column type maximum.", statsPlural(float64(len(lines)), "table")+" have"),
					Detail:  statsDetailList(lines) + "\nMove these columns to a larger integer type (for example BIGINT UNSIGNED) before inserts fail."})
			}
		}
	}
	return out
}

func enginesStatus(section string, on, off []string) mytuner.Advice {
	a := mytuner.Advice{ID: "engines.status", Level: mytuner.Info, Section: section, Title: "Storage engines",
		Message: "Enabled engines: " + dash(strings.Join(on, ", ")) + "."}
	if len(off) > 0 {
		a.Detail = "Disabled engines: " + strings.Join(off, ", ") + "."
	}
	return a
}

func enginesIsUint(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// enginesTypeMax is get_type_max: the largest value of an integer column type.
func enginesTypeMax(dataType, colType string) string {
	unsigned := strings.Contains(strings.ToLower(colType), "unsigned")
	pick := func(u, s string) string {
		if unsigned {
			return u
		}
		return s
	}
	switch strings.ToLower(dataType) {
	case "tinyint":
		return pick("255", "127")
	case "smallint":
		return pick("65535", "32767")
	case "mediumint":
		return pick("16777215", "8388607")
	case "int", "integer":
		return pick("4294967295", "2147483647")
	case "bigint":
		return pick("18446744073709551615", "9223372036854775807")
	}
	return "18446744073709551615"
}
