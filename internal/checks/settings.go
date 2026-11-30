package checks

import (
	"context"
	"sort"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// mysqlStatic holds the MySQL variables that the checks can read and that are not dynamic: only a
// restart applies a new value. MariaDB gives this in information_schema.SYSTEM_VARIABLES, MySQL
// has no such table.
// src: https://dev.mysql.com/doc/refman/8.4/en/server-system-variables.html ("Dynamic: No")
// src: https://dev.mysql.com/doc/refman/8.4/en/innodb-parameters.html ("Dynamic: No")
var mysqlStatic = map[string]bool{
	"back_log": true, "basedir": true, "bind_address": true, "character_set_system": true, "datadir": true,
	"default_authentication_plugin": true, "disabled_storage_engines": true, "ft_max_word_len": true, "ft_min_word_len": true,
	"hostname": true, "innodb_adaptive_hash_index_parts": true, "innodb_buffer_pool_chunk_size": true,
	"innodb_buffer_pool_instances": true, "innodb_data_file_path": true, "innodb_data_home_dir": true,
	"innodb_dedicated_server": true, "innodb_flush_method": true, "innodb_log_file_size": true,
	"innodb_log_files_in_group": true, "innodb_log_group_home_dir": true, "innodb_numa_interleave": true,
	"innodb_page_cleaners": true, "innodb_page_size": true, "innodb_purge_threads": true, "innodb_read_io_threads": true,
	"innodb_rollback_on_timeout": true, "innodb_sort_buffer_size": true, "innodb_temp_data_file_path": true,
	"innodb_undo_directory": true, "innodb_use_native_aio": true, "innodb_version": true, "innodb_write_io_threads": true,
	"large_pages": true, "log_bin": true, "log_bin_basename": true, "log_error": true, "log_replica_updates": true,
	"log_slave_updates": true, "lower_case_file_system": true, "lower_case_table_names": true, "max_digest_length": true,
	"myisam_recover_options": true, "open_files_limit": true, "pid_file": true, "port": true, "relay_log": true,
	"report_host": true, "secure_file_priv": true, "server_uuid": true, "skip_external_locking": true,
	"skip_name_resolve": true, "skip_networking": true, "skip_show_database": true, "socket": true,
	"table_open_cache_instances": true, "thread_handling": true, "thread_stack": true,
}

// mysqlRestart reports whether only a restart applies a new value of a MySQL variable.
func mysqlRestart(name string, p *Probe) bool {
	switch name {
	case "innodb_buffer_pool_size":
		return !p.GE(5, 7, 5)
	case "innodb_doublewrite":
		return !p.GE(8, 0, 30)
	case "innodb_open_files":
		return !p.GE(8, 0, 28)
	case "innodb_log_buffer_size":
		return !p.GE(8, 0, 0)
	}
	return mysqlStatic[name] || strings.HasPrefix(name, "have_") || strings.HasPrefix(name, "version") ||
		strings.HasPrefix(name, "performance_schema")
}

// Settings returns each server variable that the checks read, by name: its value as SHOW GLOBAL
// VARIABLES prints it, its source, and whether only a restart applies a new value. The source
// comes from performance_schema.variables_info (MySQL 8.0+) and is empty when that table is not
// readable. Variables that mytuner derives, such as have_galera, are not in the result.
// src: https://dev.mysql.com/doc/refman/8.0/en/performance-schema-variables-info-table.html
// src: https://mariadb.com/kb/en/information-schema-system_variables-table/
func Settings(ctx context.Context, db Querier, p *Probe) map[string]mytuner.Setting {
	var names []string
	for n := range p.seen {
		if _, ok := p.RealVar[n]; ok {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	out := make(map[string]mytuner.Setting, len(names))
	if len(names) == 0 {
		return out
	}
	var sources, readOnly map[string]string
	if p.MariaDB() {
		readOnly = lowerKeys(kvOrNil(ctx, db, "SELECT VARIABLE_NAME, READ_ONLY FROM information_schema.SYSTEM_VARIABLES"))
	} else if p.GE(8, 0, 0) {
		sources = lowerKeys(kvOrNil(ctx, db, "SELECT VARIABLE_NAME, VARIABLE_SOURCE FROM performance_schema.variables_info"))
	}
	for _, n := range names {
		s := mytuner.Setting{Value: p.RealVar[n], Source: sources[n]}
		if readOnly != nil {
			s.Restart = readOnly[n] == "YES"
		} else {
			s.Restart = mysqlRestart(n, p)
		}
		out[n] = s
	}
	return out
}

func kvOrNil(ctx context.Context, db Querier, q string) map[string]string {
	m, err := db.KV(ctx, q)
	if err != nil {
		return nil
	}
	return m
}

func lowerKeys(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[strings.ToLower(k)] = v
	}
	return out
}
