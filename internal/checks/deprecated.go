package checks

// Ported from audit_deprecated_variables, check_removed_innodb_variables and
// check_migration_advisor of MySQLTuner-perl, with get_mariadb_variable_origin and
// is_user_configured_origin.

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// DeprecatedCheck reports removed InnoDB variables, deprecated variables and settings
// that block an upgrade to the next long-term release.
type DeprecatedCheck struct{}

func init() { register(DeprecatedCheck{}) }

func (DeprecatedCheck) Name() string { return "deprecated" }

const deprecatedSection = "Deprecated variables"

type deprecatedRemoved struct {
	ID      string
	Var     string
	Removed [3]int
	Note    string
}

var deprecatedRemovedMariaDB = []deprecatedRemoved{
	{ID: "deprecated.removed-have-innodb", Var: "have_innodb", Removed: [3]int{10, 0, 0}, Note: "Use INFORMATION_SCHEMA.PLUGINS or SHOW ENGINES instead."},
	{ID: "deprecated.removed-innodb-adaptive-flushing-method", Var: "innodb_adaptive_flushing_method", Removed: [3]int{10, 0, 0}, Note: "The InnoDB flushing method of MySQL 5.6 replaces it."},
	{ID: "deprecated.removed-innodb-checksums", Var: "innodb_checksums", Removed: [3]int{10, 0, 0}, Note: "Use innodb_checksum_algorithm instead."},
	{ID: "deprecated.removed-innodb-stats-sample-pages", Var: "innodb_stats_sample_pages", Removed: [3]int{10, 5, 0}, Note: "Use innodb_stats_transient_sample_pages instead."},
	{ID: "deprecated.removed-innodb-ibuf-active-contract", Var: "innodb_ibuf_active_contract", Removed: [3]int{10, 0, 0}, Note: "XtraDB 5.6 does not have this Percona XtraDB variable."},
	{ID: "deprecated.removed-innodb-ibuf-max-size", Var: "innodb_ibuf_max_size", Removed: [3]int{10, 0, 0}, Note: "XtraDB 5.6 does not have this Percona XtraDB variable."},
	{ID: "deprecated.removed-innodb-file-format", Var: "innodb_file_format", Removed: [3]int{10, 6, 0}, Note: "MariaDB removed the Antelope file format."},
	{ID: "deprecated.removed-innodb-file-format-check", Var: "innodb_file_format_check", Removed: [3]int{10, 6, 0}, Note: "MariaDB removed the file format check."},
	{ID: "deprecated.removed-innodb-file-format-max", Var: "innodb_file_format_max", Removed: [3]int{10, 6, 0}, Note: "MariaDB removed the maximum file format."},
	{ID: "deprecated.removed-innodb-large-prefix", Var: "innodb_large_prefix", Removed: [3]int{10, 6, 0}, Note: "Always enabled."},
	{ID: "deprecated.removed-innodb-locks-unsafe-for-binlog", Var: "innodb_locks_unsafe_for_binlog", Removed: [3]int{10, 6, 0}, Note: "MariaDB no longer supports it."},
}

var deprecatedRemovedMySQL = []deprecatedRemoved{
	{ID: "deprecated.removed-innodb-locks-unsafe-for-binlog", Var: "innodb_locks_unsafe_for_binlog", Removed: [3]int{8, 0, 0}, Note: "Use the READ COMMITTED isolation level instead."},
	{ID: "deprecated.removed-innodb-support-xa", Var: "innodb_support_xa", Removed: [3]int{8, 0, 0}, Note: "XA support is now always enabled."},
	{ID: "deprecated.removed-innodb-file-format", Var: "innodb_file_format", Removed: [3]int{8, 0, 0}, Note: "Barracuda is the only supported format."},
	{ID: "deprecated.removed-innodb-file-format-check", Var: "innodb_file_format_check", Removed: [3]int{8, 0, 0}, Note: "Barracuda is the only supported format."},
	{ID: "deprecated.removed-innodb-file-format-max", Var: "innodb_file_format_max", Removed: [3]int{8, 0, 0}, Note: "Barracuda is the only supported format."},
	{ID: "deprecated.removed-innodb-large-prefix", Var: "innodb_large_prefix", Removed: [3]int{8, 0, 0}, Note: "It is always enabled for Barracuda."},
	{ID: "deprecated.removed-tx-isolation", Var: "tx_isolation", Removed: [3]int{8, 0, 0}, Note: "Use transaction_isolation instead."},
	{ID: "deprecated.removed-tx-read-only", Var: "tx_read_only", Removed: [3]int{8, 0, 0}, Note: "Use transaction_read_only instead."},
	{ID: "deprecated.removed-innodb-undo-logs", Var: "innodb_undo_logs", Removed: [3]int{8, 0, 0}, Note: "Use innodb_rollback_segments instead."},
	{ID: "deprecated.removed-innodb-undo-tablespaces", Var: "innodb_undo_tablespaces", Removed: [3]int{9, 0, 0}, Note: "MySQL manages it automatically now."},
	{ID: "deprecated.removed-innodb-log-file-size", Var: "innodb_log_file_size", Removed: [3]int{9, 0, 0}, Note: "Use innodb_redo_log_capacity instead."},
	{ID: "deprecated.removed-innodb-log-files-in-group", Var: "innodb_log_files_in_group", Removed: [3]int{9, 0, 0}, Note: "Use innodb_redo_log_capacity instead."},
}

// deprecatedFinding is one entry of @deprecations in audit_deprecated_variables.
type deprecatedFinding struct {
	ID, Var, Replacement, Reason string
}

func (DeprecatedCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = deprecatedSection
	var out []mytuner.Advice
	product := "MySQL"
	if p.MariaDB() {
		product = "MariaDB"
	}
	innodb := p.V("have_innodb") == "YES"

	// check_removed_innodb_variables: the Perl runs it from mysql_innodb, so only with InnoDB on.
	if innodb {
		list := deprecatedRemovedMySQL
		if p.MariaDB() {
			list = deprecatedRemovedMariaDB
		}
		for _, e := range list {
			v, ok := p.RealVar[e.Var]
			if !ok || v == "OFF" || !p.GE(e.Removed[0], e.Removed[1], e.Removed[2]) {
				continue
			}
			ver := fmt.Sprintf("%d.%d.%d", e.Removed[0], e.Removed[1], e.Removed[2])
			// perl: badprint "removed". The server still has the variable, so in this version
			// it is only deprecated (MySQL 9.x keeps innodb_log_file_size, for example), and
			// it can be the default value. It is Info here.
			out = append(out, mytuner.Advice{ID: e.ID, Level: mytuner.Info, Section: section, Title: "Deprecated InnoDB variable",
				Message: fmt.Sprintf("The InnoDB variable %s (value %s) is deprecated from %s %s, but the server still has it.", e.Var, dash(v), product, ver),
				Detail:  fmt.Sprintf("Remove %s from your configuration if the configuration sets it. %s", e.Var, e.Note), DocRef: p.docVar(e.Var)})
		}
	}

	// audit_deprecated_variables
	var found []deprecatedFinding
	set := func(k string) bool { return p.VHas(k) && p.V(k) != "" }
	if set("log_slow_queries") {
		found = append(found, deprecatedFinding{ID: "deprecated.log-slow-queries", Var: "log_slow_queries", Replacement: "slow_query_log",
			Reason: "log_slow_queries is an obsolete synonym. Configure slow_query_log instead"})
	}
	if set("table_cache") {
		found = append(found, deprecatedFinding{ID: "deprecated.table-cache", Var: "table_cache", Replacement: "table_open_cache",
			Reason: "table_cache is an obsolete synonym that MySQL 5.5 removed. Configure table_open_cache instead"})
	}
	if set("tx_isolation") {
		if !p.MariaDB() && p.GE(8, 0, 0) {
			found = append(found, deprecatedFinding{ID: "deprecated.tx-isolation", Var: "tx_isolation", Replacement: "transaction_isolation",
				Reason: "Modern versions removed tx_isolation. Use transaction_isolation"})
		} else if p.MariaDB() && p.GE(11, 1, 0) {
			origin, err := deprecatedOrigin(ctx, p, "tx_isolation")
			if err != nil {
				out = append(out, queryFailed("deprecated.origin-query-failed", section, "the origin of tx_isolation", err))
			} else if deprecatedUserSet(origin) {
				found = append(found, deprecatedFinding{ID: "deprecated.tx-isolation", Var: "tx_isolation", Replacement: "transaction_isolation",
					Reason: "tx_isolation is deprecated from MariaDB 11.1. Use transaction_isolation"})
			}
		}
	}
	if p.MariaDB() && p.GE(10, 10, 0) && p.VHas("innodb_prefix_index_cluster_optimization") {
		origin, err := deprecatedOrigin(ctx, p, "innodb_prefix_index_cluster_optimization")
		if err != nil {
			out = append(out, queryFailed("deprecated.origin-query-failed", section, "the origin of innodb_prefix_index_cluster_optimization", err))
		} else if deprecatedUserSet(origin) {
			found = append(found, deprecatedFinding{ID: "deprecated.innodb-prefix-index-cluster-optimization", Var: "innodb_prefix_index_cluster_optimization", Replacement: "None (always enabled)",
				Reason: "innodb_prefix_index_cluster_optimization is deprecated from MariaDB 10.10. The server ignores it because the optimization is always enabled. Remove it from the configuration"})
		}
	}
	if set("tx_read_only") && !p.MariaDB() && p.GE(8, 0, 0) {
		found = append(found, deprecatedFinding{ID: "deprecated.tx-read-only", Var: "tx_read_only", Replacement: "transaction_read_only",
			Reason: "MySQL 8.0 removed tx_read_only. Use transaction_read_only"})
	}
	if !p.MariaDB() && p.GE(8, 0, 0) {
		if (p.VHas("query_cache_size") && p.VN("query_cache_size") > 0) || (p.VHas("query_cache_type") && !innodbMySQLFalse(p.V("query_cache_type"))) {
			found = append(found, deprecatedFinding{ID: "deprecated.query-cache", Var: "query_cache_size", Replacement: "None (Removed)",
				Reason: "MySQL 8.0 removed the query cache completely. Remove the query_cache_* settings from my.cnf"})
		}
	}
	if !p.MariaDB() && p.GE(8, 4, 0) && set("default_authentication_plugin") {
		found = append(found, deprecatedFinding{ID: "deprecated.default-authentication-plugin", Var: "default_authentication_plugin", Replacement: "authentication_policy",
			Reason: "MySQL 8.4 removed default_authentication_plugin. Use authentication_policy"})
	}
	for _, f := range found {
		out = append(out, mytuner.Advice{ID: f.ID, Level: mytuner.Warn, Section: section, Title: "Deprecated variable",
			Message: fmt.Sprintf("The server has the deprecated or obsolete variable %s. %s.", f.Var, f.Reason),
			Detail:  fmt.Sprintf("Replace %s with %s in the configuration.", f.Var, f.Replacement), DocRef: p.docVar(f.Var)})
	}

	// check_migration_advisor: the Perl runs it from mysql_innodb, so only with InnoDB on.
	if innodb {
		out = append(out, deprecatedMigration(p)...)
	}
	return out
}

// deprecatedOrigin is get_mariadb_variable_origin: GLOBAL_VALUE_ORIGIN of a MariaDB variable.
func deprecatedOrigin(ctx context.Context, p *Probe, name string) (string, error) {
	if !p.MariaDB() || !p.GE(10, 1, 0) {
		return "", nil
	}
	s, err := p.One(ctx, "SELECT GLOBAL_VALUE_ORIGIN FROM information_schema.SYSTEM_VARIABLES WHERE VARIABLE_NAME = "+my.QuoteLiteral(strings.ToUpper(name)))
	return strings.TrimSpace(s), err
}

// deprecatedUserSet is is_user_configured_origin: the value comes from an option file,
// the command line or SET GLOBAL.
func deprecatedUserSet(origin string) bool {
	switch strings.ToUpper(origin) {
	case "CONFIG", "COMMAND-LINE", "SQL":
		return true
	}
	return false
}

var deprecatedNoAutoCreateUser = regexp.MustCompile(`NO_AUTO_CREATE_USER`)

// deprecatedMigration is check_migration_advisor without its call to audit_deprecated_variables.
func deprecatedMigration(p *Probe) []mytuner.Advice {
	var risks []string
	risk := func(v, note string) { risks = append(risks, v+": "+note) }
	if !p.MariaDB() {
		if p.VHas("default_authentication_plugin") {
			risk("default_authentication_plugin", "MySQL 9.0 removed it. Use caching_sha2_password, or mysql_native_password if it is enabled.")
		}
		if p.VHas("binlog_transaction_dependency_tracking") {
			risk("binlog_transaction_dependency_tracking", "MySQL 8.4 removed it.")
		}
		if p.VHas("avoid_temporal_upgrade") {
			risk("avoid_temporal_upgrade", "MySQL 8.4 removed it. An upgrade from a very old version (5.5) may need a manual temporal upgrade.")
		}
		if p.VHas("expire_logs_days") {
			risk("expire_logs_days", "MySQL 8.4 removed it. Use binlog_expire_logs_seconds instead.")
		}
		if p.V("character_set_server") == "utf8" {
			risk("character_set_server", "utf8 (an alias for utf8mb3) is deprecated. A future release will remove it. Use utf8mb4 instead.")
		}
	} else {
		if p.VHas("innodb_defragment") {
			risk("innodb_defragment", "MariaDB 11.x removed it. MariaDB no longer supports defragmentation this way.")
		}
		if p.VHas("innodb_change_buffering") {
			risk("innodb_change_buffering", "MariaDB 11.x removed it. MariaDB no longer uses change buffering.")
		}
		if p.VHas("max_tmp_tables") {
			risk("max_tmp_tables", "MariaDB 11.3 and later removed it.")
		}
	}
	// perl: the Perl flags NO_AUTO_CREATE_USER on MariaDB too, where it is still supported and
	// part of the default sql_mode, so every MariaDB server got this risk. mytuner checks MySQL only.
	if !p.MariaDB() && p.VHas("sql_mode") && deprecatedNoAutoCreateUser.MatchString(p.V("sql_mode")) {
		risk("sql_mode", "Modern versions removed NO_AUTO_CREATE_USER. Make sure that no script uses it.")
	}
	if len(risks) > 0 {
		return []mytuner.Advice{{ID: "deprecated.migration-risks", Level: mytuner.Warn, Section: deprecatedSection, Title: "Migration risks",
			Message: fmt.Sprintf("%d settings are removed or deprecated in the next long-term releases.", len(risks)),
			Detail:  strings.Join(risks, "\n")}}
	}
	return []mytuner.Advice{{ID: "deprecated.no-migration-risks", Level: mytuner.OK, Section: deprecatedSection, Title: "No migration risks",
		Message: "mytuner found no major migration risk for the modern long-term releases."}}
}
