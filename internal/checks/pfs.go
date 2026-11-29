package checks

// Ported from mysql_pfs (and get_pf_memory, through p.Calc["pf_memory"]) of MySQLTuner-perl.
// The stage and wait audit that mysql_pfs runs is in pfs_stages.go.
//
// The Perl sends some of these queries as "use sys;select ...;" through the mysql client.
// Every view name here is already qualified with sys., so the queries run as one statement.

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

const (
	pfsSection    = "Performance schema"
	pfsDocMySQL   = "https://dev.mysql.com/doc/refman/8.4/en/performance-schema-system-variables.html#sysvar_performance_schema"
	pfsDocMariaDB = "https://mariadb.com/kb/en/performance-schema-system-variables/#performance_schema"
	pfsDocSys     = "https://dev.mysql.com/doc/refman/8.4/en/sys-schema.html"
	pfsDocSysMDB  = "https://mariadb.com/kb/en/sys-schema/"
	pfsDetailMax  = 10
)

// System databases left out of the schema-aware sys queries, as in the Perl.
const (
	pfsFilterDB = "(db IS NULL OR db NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys'))"
	pfsFilterTS = "(table_schema IS NULL OR table_schema NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys'))"
	pfsFilterOS = "(object_schema IS NULL OR object_schema NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys'))"
)

// pfsFail holds the ID of the advice a block returns when its query fails.
type pfsFail struct{ ID string }

// pfsBlock is one "Performance schema: ..." list of the Perl. Cols says how to print each
// column: '-' as is, 'p' picoseconds, 'b' bytes. Suffix follows the last column.
type pfsBlock struct {
	ID     string
	Fail   pfsFail
	Title  string
	From   string
	Q      string
	Cols   string
	Suffix string
}

var pfsBlocks = []pfsBlock{
	{ID: "pfs.top-users-by-connections", Fail: pfsFail{ID: "pfs.top-users-by-connections-query-failed"}, Title: "Top 5 users by connections", From: "sys.user_summary",
		Q: "select user, total_connections from sys.user_summary order by total_connections desc LIMIT 5", Cols: "--", Suffix: " conn(s)"},
	{ID: "pfs.top-users-by-statements", Fail: pfsFail{ID: "pfs.top-users-by-statements-query-failed"}, Title: "Top 5 users by statements", From: "sys.user_summary",
		Q: "select user, statements from sys.user_summary order by statements desc LIMIT 5", Cols: "--", Suffix: " stmt(s)"},
	{ID: "pfs.top-users-by-statement-latency", Fail: pfsFail{ID: "pfs.top-users-by-statement-latency-query-failed"}, Title: "Top 5 users by average statement latency", From: "sys.x$user_summary",
		Q: "select user, statement_avg_latency from sys.x$user_summary order by statement_avg_latency desc LIMIT 5", Cols: "-p"},
	{ID: "pfs.top-users-by-lock-latency", Fail: pfsFail{ID: "pfs.top-users-by-lock-latency-query-failed"}, Title: "Top 5 users by lock latency", From: "sys.x$user_summary_by_statement_latency",
		Q: "select user, lock_latency from sys.x$user_summary_by_statement_latency order by lock_latency desc LIMIT 5", Cols: "-p"},
	{ID: "pfs.top-users-by-full-scans", Fail: pfsFail{ID: "pfs.top-users-by-full-scans-query-failed"}, Title: "Top 5 users by full scans", From: "sys.x$user_summary_by_statement_latency",
		Q: "select user, full_scans from sys.x$user_summary_by_statement_latency order by full_scans desc LIMIT 5", Cols: "--"},
	{ID: "pfs.top-users-by-rows-sent", Fail: pfsFail{ID: "pfs.top-users-by-rows-sent-query-failed"}, Title: "Top 5 users by rows sent", From: "sys.x$user_summary_by_statement_latency",
		Q: "select user, rows_sent from sys.x$user_summary_by_statement_latency order by rows_sent desc LIMIT 5", Cols: "--"},
	{ID: "pfs.top-users-by-rows-modified", Fail: pfsFail{ID: "pfs.top-users-by-rows-modified-query-failed"}, Title: "Top 5 users by rows modified", From: "sys.x$user_summary_by_statement_latency",
		Q: "select user, rows_affected from sys.x$user_summary_by_statement_latency order by rows_affected desc LIMIT 5", Cols: "--"},
	{ID: "pfs.top-users-by-io", Fail: pfsFail{ID: "pfs.top-users-by-io-query-failed"}, Title: "Top 5 users by file IO", From: "sys.x$user_summary",
		Q: "select user, file_ios from sys.x$user_summary order by file_ios desc LIMIT 5", Cols: "--"},
	{ID: "pfs.top-users-by-io-latency", Fail: pfsFail{ID: "pfs.top-users-by-io-latency-query-failed"}, Title: "Top 5 users by file IO latency", From: "sys.x$user_summary",
		Q: "select user, file_io_latency from sys.x$user_summary order by file_io_latency desc LIMIT 5", Cols: "-p"},

	{ID: "pfs.top-hosts-by-connections", Fail: pfsFail{ID: "pfs.top-hosts-by-connections-query-failed"}, Title: "Top 5 hosts by connections", From: "sys.x$host_summary",
		Q: "select host, total_connections from sys.x$host_summary order by total_connections desc LIMIT 5", Cols: "--", Suffix: " conn(s)"},
	{ID: "pfs.top-hosts-by-statements", Fail: pfsFail{ID: "pfs.top-hosts-by-statements-query-failed"}, Title: "Top 5 hosts by statements", From: "sys.x$host_summary",
		Q: "select host, statements from sys.x$host_summary order by statements desc LIMIT 5", Cols: "--", Suffix: " stmt(s)"},
	{ID: "pfs.top-hosts-by-statement-latency", Fail: pfsFail{ID: "pfs.top-hosts-by-statement-latency-query-failed"}, Title: "Top 5 hosts by average statement latency", From: "sys.x$host_summary",
		Q: "select host, statement_avg_latency from sys.x$host_summary order by statement_avg_latency desc LIMIT 5", Cols: "-p"},
	{ID: "pfs.top-hosts-by-lock-latency", Fail: pfsFail{ID: "pfs.top-hosts-by-lock-latency-query-failed"}, Title: "Top 5 hosts by lock latency", From: "sys.x$host_summary_by_statement_latency",
		Q: "select host, lock_latency from sys.x$host_summary_by_statement_latency order by lock_latency desc LIMIT 5", Cols: "-p"},
	{ID: "pfs.top-hosts-by-full-scans", Fail: pfsFail{ID: "pfs.top-hosts-by-full-scans-query-failed"}, Title: "Top 5 hosts by full scans", From: "sys.x$host_summary_by_statement_latency",
		Q: "select host, full_scans from sys.x$host_summary_by_statement_latency order by full_scans desc LIMIT 5", Cols: "--"},
	{ID: "pfs.top-hosts-by-rows-sent", Fail: pfsFail{ID: "pfs.top-hosts-by-rows-sent-query-failed"}, Title: "Top 5 hosts by rows sent", From: "sys.x$host_summary_by_statement_latency",
		Q: "select host, rows_sent from sys.x$host_summary_by_statement_latency order by rows_sent desc LIMIT 5", Cols: "--"},
	{ID: "pfs.top-hosts-by-rows-modified", Fail: pfsFail{ID: "pfs.top-hosts-by-rows-modified-query-failed"}, Title: "Top 5 hosts by rows modified", From: "sys.x$host_summary_by_statement_latency",
		Q: "select host, rows_affected from sys.x$host_summary_by_statement_latency order by rows_affected desc LIMIT 5", Cols: "--"},
	{ID: "pfs.top-hosts-by-io", Fail: pfsFail{ID: "pfs.top-hosts-by-io-query-failed"}, Title: "Top 5 hosts by file IO", From: "sys.x$host_summary",
		Q: "select host, file_ios from sys.x$host_summary order by file_ios desc LIMIT 5", Cols: "--"},
	{ID: "pfs.top-hosts-by-io-latency", Fail: pfsFail{ID: "pfs.top-hosts-by-io-latency-query-failed"}, Title: "Top 5 hosts by file IO latency", From: "sys.x$host_summary",
		Q: "select host, file_io_latency from sys.x$host_summary order by file_io_latency desc LIMIT 5", Cols: "-p"},

	{ID: "pfs.top-io-types-by-count", Fail: pfsFail{ID: "pfs.top-io-types-by-count-query-failed"}, Title: "File IO types by number of operations", From: "sys.x$host_summary_by_file_io_type",
		Q: "select substring(event_name,14), SUM(total)AS total from sys.x$host_summary_by_file_io_type GROUP BY substring(event_name,14) ORDER BY total DESC", Cols: "--", Suffix: " i/o"},
	{ID: "pfs.top-io-types-by-total-latency", Fail: pfsFail{ID: "pfs.top-io-types-by-total-latency-query-failed"}, Title: "File IO types by total latency", From: "sys.x$host_summary_by_file_io_type",
		Q: "select substring(event_name,14), ROUND(SUM(total_latency),1) AS total_latency from sys.x$host_summary_by_file_io_type GROUP BY substring(event_name,14) ORDER BY total_latency DESC", Cols: "-p"},
	{ID: "pfs.top-io-types-by-max-latency", Fail: pfsFail{ID: "pfs.top-io-types-by-max-latency-query-failed"}, Title: "File IO types by max latency", From: "sys.x$host_summary_by_file_io_type",
		Q: "select substring(event_name,14), MAX(max_latency) as max_latency from sys.x$host_summary_by_file_io_type GROUP BY substring(event_name,14) ORDER BY max_latency DESC", Cols: "-p"},

	{ID: "pfs.top-stages-by-count", Fail: pfsFail{ID: "pfs.top-stages-by-count-query-failed"}, Title: "Stages by number of events", From: "sys.x$host_summary_by_stages",
		Q: "select substring(event_name,7), SUM(total)AS total from sys.x$host_summary_by_stages GROUP BY substring(event_name,7) ORDER BY total DESC", Cols: "--"},
	{ID: "pfs.top-stages-by-total-latency", Fail: pfsFail{ID: "pfs.top-stages-by-total-latency-query-failed"}, Title: "Stages by total latency", From: "sys.x$host_summary_by_stages",
		Q: "select substring(event_name,7), ROUND(SUM(total_latency),1) AS total_latency from sys.x$host_summary_by_stages GROUP BY substring(event_name,7) ORDER BY total_latency DESC", Cols: "-p"},
	{ID: "pfs.top-stages-by-avg-latency", Fail: pfsFail{ID: "pfs.top-stages-by-avg-latency-query-failed"}, Title: "Stages by average latency", From: "sys.x$host_summary_by_stages",
		Q: "select substring(event_name,7), MAX(avg_latency) as avg_latency from sys.x$host_summary_by_stages GROUP BY substring(event_name,7) ORDER BY avg_latency DESC", Cols: "-p"},
	{ID: "pfs.top-hosts-by-table-scans", Fail: pfsFail{ID: "pfs.top-hosts-by-table-scans-query-failed"}, Title: "Top 5 hosts by table scans", From: "sys.x$host_summary",
		Q: "select host, table_scans from sys.x$host_summary order by table_scans desc LIMIT 5", Cols: "--"},

	{ID: "pfs.innodb-buffer-by-schema", Fail: pfsFail{ID: "pfs.innodb-buffer-by-schema-query-failed"}, Title: "InnoDB buffer pool by schema", From: "sys.x$innodb_buffer_stats_by_schema",
		Q: "select object_schema, allocated, data, pages from sys.x$innodb_buffer_stats_by_schema WHERE " + pfsFilterOS + " ORDER BY pages DESC", Cols: "-bb-", Suffix: " page(s)"},
	{ID: "pfs.innodb-buffer-by-table", Fail: pfsFail{ID: "pfs.innodb-buffer-by-table-query-failed"}, Title: "Top 40 tables in the InnoDB buffer pool", From: "sys.x$innodb_buffer_stats_by_table",
		Q: "select object_schema, object_name, allocated,data, pages from sys.x$innodb_buffer_stats_by_table WHERE " + pfsFilterOS + " ORDER BY pages DESC LIMIT 40", Cols: "--bb-", Suffix: " page(s)"},
	{ID: "pfs.processes-by-time", Fail: pfsFail{ID: "pfs.processes-by-time-query-failed"}, Title: "Processes by time", From: "sys.x$processlist",
		Q: "select user, Command AS PROC, time from sys.x$processlist ORDER BY time DESC", Cols: "---", Suffix: " s"},
	{ID: "pfs.innodb-lock-waits", Fail: pfsFail{ID: "pfs.innodb-lock-waits-query-failed"}, Title: "InnoDB lock waits", From: "sys.x$innodb_lock_waits",
		Q: "select wait_age_secs, locked_table, locked_type, waiting_query from sys.x$innodb_lock_waits order by wait_age_secs DESC", Cols: "----"},
	{ID: "pfs.thread-io-latency", Fail: pfsFail{ID: "pfs.thread-io-latency-query-failed"}, Title: "Thread IO latency", From: "sys.x$io_by_thread_by_latency",
		Q: "select user, total_latency, max_latency from sys.x$io_by_thread_by_latency order by total_latency DESC", Cols: "-pp"},

	{ID: "pfs.top-statements-by-avg-latency", Fail: pfsFail{ID: "pfs.top-statements-by-avg-latency-query-failed"}, Title: "Top 15 statements by average latency", From: "sys.x$statement_analysis",
		Q: "select LEFT(query, 120), avg_latency from sys.x$statement_analysis WHERE " + pfsFilterDB + " order by avg_latency desc LIMIT 15", Cols: "-p"},
	{ID: "pfs.top-slow-statements", Fail: pfsFail{ID: "pfs.top-slow-statements-query-failed"}, Title: "Top 15 slowest statements (95th percentile) by executions", From: "sys.x$statements_with_runtimes_in_95th_percentile",
		Q: "select LEFT(query, 120), exec_count from sys.x$statements_with_runtimes_in_95th_percentile WHERE " + pfsFilterDB + " order by exec_count desc LIMIT 15", Cols: "--", Suffix: " exec(s)"},
	{ID: "pfs.top-statement-types-by-count", Fail: pfsFail{ID: "pfs.top-statement-types-by-count-query-failed"}, Title: "Top 15 statement types by count", From: "sys.x$host_summary_by_statement_type",
		Q: "select statement, sum(total) as total from sys.x$host_summary_by_statement_type group by statement order by total desc LIMIT 15", Cols: "--"},
	{ID: "pfs.top-statement-types-by-total-latency", Fail: pfsFail{ID: "pfs.top-statement-types-by-total-latency-query-failed"}, Title: "Top 15 statement types by total latency", From: "sys.x$host_summary_by_statement_type",
		Q: "select statement, sum(total_latency) as total from sys.x$host_summary_by_statement_type group by statement order by total desc LIMIT 15", Cols: "-p"},
	{ID: "pfs.top-statement-types-by-lock-latency", Fail: pfsFail{ID: "pfs.top-statement-types-by-lock-latency-query-failed"}, Title: "Top 15 statement types by lock latency", From: "sys.x$host_summary_by_statement_type",
		Q: "select statement, sum(lock_latency) as total from sys.x$host_summary_by_statement_type group by statement order by total desc LIMIT 15", Cols: "-p"},
	{ID: "pfs.top-statement-types-by-full-scans", Fail: pfsFail{ID: "pfs.top-statement-types-by-full-scans-query-failed"}, Title: "Top 15 statement types by full scans", From: "sys.x$host_summary_by_statement_type",
		Q: "select statement, sum(full_scans) as total from sys.x$host_summary_by_statement_type group by statement order by total desc LIMIT 15", Cols: "--"},
	{ID: "pfs.top-statement-types-by-rows-sent", Fail: pfsFail{ID: "pfs.top-statement-types-by-rows-sent-query-failed"}, Title: "Top 15 statement types by rows sent", From: "sys.x$host_summary_by_statement_type",
		Q: "select statement, sum(rows_sent) as total from sys.x$host_summary_by_statement_type group by statement order by total desc LIMIT 15", Cols: "--"},
	{ID: "pfs.top-statement-types-by-rows-modified", Fail: pfsFail{ID: "pfs.top-statement-types-by-rows-modified-query-failed"}, Title: "Top 15 statement types by rows modified", From: "sys.x$host_summary_by_statement_type",
		Q: "select statement, sum(rows_affected) as total from sys.x$host_summary_by_statement_type group by statement order by total desc LIMIT 15", Cols: "--"},
	{ID: "pfs.temp-table-query-samples", Fail: pfsFail{ID: "pfs.temp-table-query-samples-query-failed"}, Title: "15 sample queries that use a temporary table", From: "sys.x$statements_with_temp_tables",
		Q: "select left(query, 120) from sys.x$statements_with_temp_tables LIMIT 15", Cols: "-"},
}

// After the unused indexes and the tables with full scans.
var pfsBlocksIO = []pfsBlock{
	// perl: the Perl orders by latency ascending, which lists the fastest IO; this lists the slowest.
	{ID: "pfs.latest-file-io", Fail: pfsFail{ID: "pfs.latest-file-io-query-failed"}, Title: "Latest file IO by latency", From: "sys.x$latest_file_io",
		Q: "select thread, file, latency, operation from sys.x$latest_file_io ORDER BY latency DESC LIMIT 10", Cols: "--p-"},
	{ID: "pfs.files-by-read-bytes", Fail: pfsFail{ID: "pfs.files-by-read-bytes-query-failed"}, Title: "Files by bytes read", From: "sys.x$io_global_by_file_by_bytes",
		Q: "select file, total_read from sys.x$io_global_by_file_by_bytes order by total_read DESC LIMIT 15", Cols: "-b"},
	{ID: "pfs.files-by-written-bytes", Fail: pfsFail{ID: "pfs.files-by-written-bytes-query-failed"}, Title: "Files by bytes written", From: "sys.x$io_global_by_file_by_bytes",
		Q: "select file, total_written from sys.x$io_global_by_file_by_bytes order by total_written DESC LIMIT 15", Cols: "-b"},
	{ID: "pfs.files-by-io-latency", Fail: pfsFail{ID: "pfs.files-by-io-latency-query-failed"}, Title: "Files by total IO latency", From: "sys.x$io_global_by_file_by_latency",
		Q: "select file, total_latency from sys.x$io_global_by_file_by_latency ORDER BY total_latency DESC LIMIT 20", Cols: "-p"},
	{ID: "pfs.files-by-read-latency", Fail: pfsFail{ID: "pfs.files-by-read-latency-query-failed"}, Title: "Files by read latency", From: "sys.x$io_global_by_file_by_latency",
		Q: "select file, read_latency from sys.x$io_global_by_file_by_latency ORDER BY read_latency DESC LIMIT 20", Cols: "-p"},
	{ID: "pfs.files-by-write-latency", Fail: pfsFail{ID: "pfs.files-by-write-latency-query-failed"}, Title: "Files by write latency", From: "sys.x$io_global_by_file_by_latency",
		Q: "select file, write_latency from sys.x$io_global_by_file_by_latency ORDER BY write_latency DESC LIMIT 20", Cols: "-p"},
	{ID: "pfs.wait-io-by-read-bytes", Fail: pfsFail{ID: "pfs.wait-io-by-read-bytes-query-failed"}, Title: "IO wait events by bytes read", From: "sys.x$io_global_by_wait_by_bytes",
		Q: "select event_name, total_read from sys.x$io_global_by_wait_by_bytes order by total_read DESC LIMIT 15", Cols: "-b"},
	{ID: "pfs.wait-io-by-written-bytes", Fail: pfsFail{ID: "pfs.wait-io-by-written-bytes-query-failed"}, Title: "IO wait events by bytes written", From: "sys.x$io_global_by_wait_by_bytes",
		Q: "select event_name, total_written from sys.x$io_global_by_wait_by_bytes order by total_written DESC LIMIT 15", Cols: "-b"},
	{ID: "pfs.wait-io-by-total-latency", Fail: pfsFail{ID: "pfs.wait-io-by-total-latency-query-failed"}, Title: "IO wait events by total latency", From: "sys.x$io_global_by_wait_by_latency",
		Q: "select event_name, total_latency from sys.x$io_global_by_wait_by_latency ORDER BY total_latency DESC LIMIT 20", Cols: "-p"},
	{ID: "pfs.wait-io-by-read-latency", Fail: pfsFail{ID: "pfs.wait-io-by-read-latency-query-failed"}, Title: "IO wait events by read latency", From: "sys.x$io_global_by_wait_by_latency",
		Q: "select event_name, read_latency from sys.x$io_global_by_wait_by_latency ORDER BY read_latency DESC LIMIT 20", Cols: "-p"},
	{ID: "pfs.wait-io-by-write-latency", Fail: pfsFail{ID: "pfs.wait-io-by-write-latency-query-failed"}, Title: "IO wait events by write latency", From: "sys.x$io_global_by_wait_by_latency",
		Q: "select event_name, write_latency from sys.x$io_global_by_wait_by_latency ORDER BY write_latency DESC LIMIT 20", Cols: "-p"},

	{ID: "pfs.top-indexes-by-rows-read", Fail: pfsFail{ID: "pfs.top-indexes-by-rows-read-query-failed"}, Title: "Top 15 most read indexes", From: "sys.x$schema_index_statistics",
		Q: "select table_schema, table_name,index_name, rows_selected from sys.x$schema_index_statistics WHERE " + pfsFilterTS + " ORDER BY ROWs_selected DESC LIMIT 15", Cols: "----"},
	{ID: "pfs.top-indexes-by-changes", Fail: pfsFail{ID: "pfs.top-indexes-by-changes-query-failed"}, Title: "Top 15 most modified indexes", From: "sys.x$schema_index_statistics",
		Q: "select table_schema, table_name,index_name, rows_inserted+rows_updated+rows_deleted AS changes from sys.x$schema_index_statistics WHERE " + pfsFilterTS + " ORDER BY rows_inserted+rows_updated+rows_deleted DESC LIMIT 15", Cols: "----"},
	{ID: "pfs.top-indexes-by-select-latency", Fail: pfsFail{ID: "pfs.top-indexes-by-select-latency-query-failed"}, Title: "Top 15 indexes by read latency", From: "sys.x$schema_index_statistics",
		Q: "select table_schema, table_name,index_name, select_latency from sys.x$schema_index_statistics WHERE " + pfsFilterTS + " ORDER BY select_latency DESC LIMIT 15", Cols: "---p"},
	// perl: the Perl titles this block "Top 15 most modified indexes" like the one before it.
	{ID: "pfs.top-indexes-by-insert-latency", Fail: pfsFail{ID: "pfs.top-indexes-by-insert-latency-query-failed"}, Title: "Top 15 indexes by insert latency", From: "sys.x$schema_index_statistics",
		Q: "select table_schema, table_name,index_name, insert_latency from sys.x$schema_index_statistics WHERE " + pfsFilterTS + " ORDER BY insert_latency DESC LIMIT 15", Cols: "---p"},
	{ID: "pfs.top-indexes-by-update-latency", Fail: pfsFail{ID: "pfs.top-indexes-by-update-latency-query-failed"}, Title: "Top 15 indexes by update latency", From: "sys.x$schema_index_statistics",
		Q: "select table_schema, table_name,index_name, update_latency from sys.x$schema_index_statistics WHERE " + pfsFilterTS + " ORDER BY update_latency DESC LIMIT 15", Cols: "---p"},
	{ID: "pfs.top-indexes-by-delete-latency", Fail: pfsFail{ID: "pfs.top-indexes-by-delete-latency-query-failed"}, Title: "Top 15 indexes by delete latency", From: "sys.x$schema_index_statistics",
		Q: "select table_schema, table_name,index_name, delete_latency from sys.x$schema_index_statistics WHERE " + pfsFilterTS + " ORDER BY delete_latency DESC LIMIT 15", Cols: "---p"},

	{ID: "pfs.top-tables-by-rows-read", Fail: pfsFail{ID: "pfs.top-tables-by-rows-read-query-failed"}, Title: "Top 15 most read tables", From: "sys.x$schema_table_statistics",
		Q: "select table_schema, table_name, rows_fetched from sys.x$schema_table_statistics WHERE " + pfsFilterTS + " ORDER BY ROWs_fetched DESC LIMIT 15", Cols: "---"},
	{ID: "pfs.top-tables-by-changes", Fail: pfsFail{ID: "pfs.top-tables-by-changes-query-failed"}, Title: "Top 15 most modified tables", From: "sys.x$schema_table_statistics",
		Q: "select table_schema, table_name, rows_inserted+rows_updated+rows_deleted AS changes from sys.x$schema_table_statistics WHERE " + pfsFilterTS + " ORDER BY rows_inserted+rows_updated+rows_deleted DESC LIMIT 15", Cols: "---"},
	{ID: "pfs.top-tables-by-fetch-latency", Fail: pfsFail{ID: "pfs.top-tables-by-fetch-latency-query-failed"}, Title: "Top 15 tables by read latency", From: "sys.x$schema_table_statistics",
		Q: "select table_schema, table_name, fetch_latency from sys.x$schema_table_statistics WHERE " + pfsFilterTS + " ORDER BY fetch_latency DESC LIMIT 15", Cols: "--p"},
	{ID: "pfs.top-tables-by-insert-latency", Fail: pfsFail{ID: "pfs.top-tables-by-insert-latency-query-failed"}, Title: "Top 15 tables by insert latency", From: "sys.x$schema_table_statistics",
		Q: "select table_schema, table_name, insert_latency from sys.x$schema_table_statistics WHERE " + pfsFilterTS + " ORDER BY insert_latency DESC LIMIT 15", Cols: "--p"},
	{ID: "pfs.top-tables-by-update-latency", Fail: pfsFail{ID: "pfs.top-tables-by-update-latency-query-failed"}, Title: "Top 15 tables by update latency", From: "sys.x$schema_table_statistics",
		Q: "select table_schema, table_name, update_latency from sys.x$schema_table_statistics WHERE " + pfsFilterTS + " ORDER BY update_latency DESC LIMIT 15", Cols: "--p"},
	{ID: "pfs.top-tables-by-delete-latency", Fail: pfsFail{ID: "pfs.top-tables-by-delete-latency-query-failed"}, Title: "Top 15 tables by delete latency", From: "sys.x$schema_table_statistics",
		Q: "select table_schema, table_name, delete_latency from sys.x$schema_table_statistics WHERE " + pfsFilterTS + " ORDER BY delete_latency DESC LIMIT 15", Cols: "--p"},
}

// After the redundant indexes.
var pfsBlocksBuffer = []pfsBlock{
	{ID: "pfs.tables-not-in-buffer-pool", Fail: pfsFail{ID: "pfs.tables-not-in-buffer-pool-query-failed"}, Title: "Tables with no pages in the InnoDB buffer pool", From: "sys.x$schema_table_statistics_with_buffer",
		Q: "Select table_schema, table_name from sys.x$schema_table_statistics_with_buffer where innodb_buffer_allocated IS NULL AND " + pfsFilterTS, Cols: "--"},
	{ID: "pfs.top-tables-by-buffer-allocated", Fail: pfsFail{ID: "pfs.top-tables-by-buffer-allocated-query-failed"}, Title: "Top 15 tables by InnoDB buffer pool use", From: "sys.x$schema_table_statistics_with_buffer",
		Q: "select table_schema,table_name,innodb_buffer_allocated from sys.x$schema_table_statistics_with_buffer where innodb_buffer_allocated IS NOT NULL AND " + pfsFilterTS + " ORDER BY innodb_buffer_allocated DESC LIMIT 15", Cols: "--b"},
	{ID: "pfs.top-tables-by-buffer-free", Fail: pfsFail{ID: "pfs.top-tables-by-buffer-free-query-failed"}, Title: "Top 15 tables by free InnoDB buffer pool space", From: "sys.x$schema_table_statistics_with_buffer",
		Q: "select table_schema,table_name,innodb_buffer_free from sys.x$schema_table_statistics_with_buffer where innodb_buffer_allocated IS NOT NULL AND " + pfsFilterTS + " ORDER BY innodb_buffer_free DESC LIMIT 15", Cols: "--b"},
	{ID: "pfs.top-statements-by-exec-count", Fail: pfsFail{ID: "pfs.top-statements-by-exec-count-query-failed"}, Title: "Top 15 most executed queries", From: "sys.x$statement_analysis",
		Q: "select db, LEFT(query, 120), exec_count from sys.x$statement_analysis WHERE " + pfsFilterDB + " order by exec_count DESC LIMIT 15", Cols: "---"},
}

// After the statements with errors and the top queries with full table scans.
var pfsBlocksStatements = []pfsBlock{
	{ID: "pfs.recent-full-scan-statements", Fail: pfsFail{ID: "pfs.recent-full-scan-statements-query-failed"}, Title: "Last 50 queries with full table scans", From: "sys.x$statements_with_full_table_scans",
		Q: "select db, LEFT(query, 120), last_seen from sys.x$statements_with_full_table_scans WHERE " + pfsFilterDB + " order BY last_seen DESC LIMIT 50", Cols: "---"},
	{ID: "pfs.top-p95-statements-by-rows-sent", Fail: pfsFail{ID: "pfs.top-p95-statements-by-rows-sent-query-failed"}, Title: "Top 15 reader queries (95th percentile)", From: "sys.x$statements_with_runtimes_in_95th_percentile",
		Q: "select db, LEFT(query, 120), rows_sent from sys.x$statements_with_runtimes_in_95th_percentile WHERE " + pfsFilterDB + " ORDER BY ROWs_sent DESC LIMIT 15", Cols: "---"},
	{ID: "pfs.top-p95-statements-by-rows-examined", Fail: pfsFail{ID: "pfs.top-p95-statements-by-rows-examined-query-failed"}, Title: "Top 15 queries by rows examined (95th percentile)", From: "sys.x$statements_with_runtimes_in_95th_percentile",
		Q: "select db, LEFT(query, 120), rows_examined AS search from sys.x$statements_with_runtimes_in_95th_percentile WHERE " + pfsFilterDB + " ORDER BY rows_examined DESC LIMIT 15", Cols: "---"},
	{ID: "pfs.top-p95-statements-by-total-latency", Fail: pfsFail{ID: "pfs.top-p95-statements-by-total-latency-query-failed"}, Title: "Top 15 queries by total latency (95th percentile)", From: "sys.x$statements_with_runtimes_in_95th_percentile",
		Q: "select db, LEFT(query, 120), total_latency AS search from sys.x$statements_with_runtimes_in_95th_percentile WHERE " + pfsFilterDB + " ORDER BY total_latency DESC LIMIT 15", Cols: "--p"},
	{ID: "pfs.top-p95-statements-by-max-latency", Fail: pfsFail{ID: "pfs.top-p95-statements-by-max-latency-query-failed"}, Title: "Top 15 queries by max latency (95th percentile)", From: "sys.x$statements_with_runtimes_in_95th_percentile",
		Q: "select db, LEFT(query, 120), max_latency AS search from sys.x$statements_with_runtimes_in_95th_percentile WHERE " + pfsFilterDB + " ORDER BY max_latency DESC LIMIT 15", Cols: "--p"},
	{ID: "pfs.top-p95-statements-by-avg-latency", Fail: pfsFail{ID: "pfs.top-p95-statements-by-avg-latency-query-failed"}, Title: "Top 15 queries by average latency (95th percentile)", From: "sys.x$statements_with_runtimes_in_95th_percentile",
		Q: "select db, LEFT(query, 120), avg_latency AS search from sys.x$statements_with_runtimes_in_95th_percentile WHERE " + pfsFilterDB + " ORDER BY avg_latency DESC LIMIT 15", Cols: "--p"},

	{ID: "pfs.top-sort-statements-by-exec-count", Fail: pfsFail{ID: "pfs.top-sort-statements-by-exec-count-query-failed"}, Title: "Top 20 queries with sort", From: "sys.x$statements_with_sorting",
		Q: "select db, LEFT(query, 120), exec_count from sys.x$statements_with_sorting WHERE " + pfsFilterDB + " order BY exec_count DESC LIMIT 20", Cols: "---"},
	{ID: "pfs.recent-sort-statements", Fail: pfsFail{ID: "pfs.recent-sort-statements-query-failed"}, Title: "Last 50 queries with sort", From: "sys.x$statements_with_sorting",
		Q: "select db, LEFT(query, 120), last_seen from sys.x$statements_with_sorting WHERE " + pfsFilterDB + " order BY last_seen DESC LIMIT 50", Cols: "---"},
	{ID: "pfs.top-sort-statements-by-rows-sorted", Fail: pfsFail{ID: "pfs.top-sort-statements-by-rows-sorted-query-failed"}, Title: "Top 15 queries by rows sorted", From: "sys.x$statements_with_sorting",
		Q: "select db, LEFT(query, 120), rows_sorted from sys.x$statements_with_sorting WHERE " + pfsFilterDB + " ORDER BY ROWs_sorted DESC LIMIT 15", Cols: "---"},
	{ID: "pfs.top-sort-statements-by-total-latency", Fail: pfsFail{ID: "pfs.top-sort-statements-by-total-latency-query-failed"}, Title: "Top 15 queries with sort by total latency", From: "sys.x$statements_with_sorting",
		Q: "select db, LEFT(query, 120), total_latency AS search from sys.x$statements_with_sorting WHERE " + pfsFilterDB + " ORDER BY total_latency DESC LIMIT 15", Cols: "--p"},
	{ID: "pfs.top-sort-statements-by-merge-passes", Fail: pfsFail{ID: "pfs.top-sort-statements-by-merge-passes-query-failed"}, Title: "Top 15 queries by sort merge passes", From: "sys.x$statements_with_sorting",
		Q: "select db, LEFT(query, 120), sort_merge_passes AS search from sys.x$statements_with_sorting WHERE " + pfsFilterDB + " ORDER BY sort_merge_passes DESC LIMIT 15", Cols: "---"},
	{ID: "pfs.top-sort-statements-by-avg-merges", Fail: pfsFail{ID: "pfs.top-sort-statements-by-avg-merges-query-failed"}, Title: "Top 15 queries by average sort merges", From: "sys.x$statements_with_sorting",
		Q: "select db, LEFT(query, 120), avg_sort_merges AS search from sys.x$statements_with_sorting WHERE " + pfsFilterDB + " ORDER BY avg_sort_merges DESC LIMIT 15", Cols: "---"},
	{ID: "pfs.top-sort-statements-by-scans", Fail: pfsFail{ID: "pfs.top-sort-statements-by-scans-query-failed"}, Title: "Top 15 queries by sorts using scans", From: "sys.x$statements_with_sorting",
		Q: "select db, LEFT(query, 120), sorts_using_scans AS search from sys.x$statements_with_sorting WHERE " + pfsFilterDB + " ORDER BY sorts_using_scans DESC LIMIT 15", Cols: "---"},
	{ID: "pfs.top-sort-statements-by-range", Fail: pfsFail{ID: "pfs.top-sort-statements-by-range-query-failed"}, Title: "Top 15 queries by sorts using a range", From: "sys.x$statements_with_sorting",
		Q: "select db, LEFT(query, 120), sort_using_range AS search from sys.x$statements_with_sorting WHERE " + pfsFilterDB + " ORDER BY sort_using_range DESC LIMIT 15", Cols: "---"},

	{ID: "pfs.top-temp-table-statements-by-exec-count", Fail: pfsFail{ID: "pfs.top-temp-table-statements-by-exec-count-query-failed"}, Title: "Top 20 queries with a temporary table", From: "sys.x$statements_with_temp_tables",
		Q: "select db, LEFT(query, 120), exec_count from sys.x$statements_with_temp_tables WHERE " + pfsFilterDB + " order BY exec_count DESC LIMIT 20", Cols: "---"},
	{ID: "pfs.recent-temp-table-statements", Fail: pfsFail{ID: "pfs.recent-temp-table-statements-query-failed"}, Title: "Last 50 queries with a temporary table", From: "sys.x$statements_with_temp_tables",
		Q: "select db, LEFT(query, 120), last_seen from sys.x$statements_with_temp_tables WHERE " + pfsFilterDB + " order BY last_seen DESC LIMIT 50", Cols: "---"},
	{ID: "pfs.top-temp-table-statements-by-total-latency", Fail: pfsFail{ID: "pfs.top-temp-table-statements-by-total-latency-query-failed"}, Title: "Top 15 queries with a temporary table by total latency", From: "sys.x$statements_with_temp_tables",
		Q: "select db, LEFT(query, 120), total_latency AS search from sys.x$statements_with_temp_tables WHERE " + pfsFilterDB + " ORDER BY total_latency DESC LIMIT 15", Cols: "--p"},
	{ID: "pfs.top-temp-table-statements-to-disk", Fail: pfsFail{ID: "pfs.top-temp-table-statements-to-disk-query-failed"}, Title: "Top 15 queries with a temporary table on disk", From: "sys.x$statements_with_temp_tables",
		Q: "select db, LEFT(query, 120), disk_tmp_tables from sys.x$statements_with_temp_tables WHERE " + pfsFilterDB + " ORDER BY disk_tmp_tables DESC LIMIT 15", Cols: "---"},

	{ID: "pfs.top-wait-classes-by-count", Fail: pfsFail{ID: "pfs.top-wait-classes-by-count-query-failed"}, Title: "Top 15 wait classes by number of events", From: "sys.x$wait_classes_global_by_latency",
		Q: "select event_class, total from sys.x$wait_classes_global_by_latency ORDER BY total DESC LIMIT 15", Cols: "--"},
	{ID: "pfs.top-wait-events-by-count", Fail: pfsFail{ID: "pfs.top-wait-events-by-count-query-failed"}, Title: "Top 30 wait events by number", From: "sys.x$waits_global_by_latency",
		Q: "select events, total from sys.x$waits_global_by_latency ORDER BY total DESC LIMIT 30", Cols: "--"},
	{ID: "pfs.top-wait-classes-by-total-latency", Fail: pfsFail{ID: "pfs.top-wait-classes-by-total-latency-query-failed"}, Title: "Top 15 wait classes by total latency", From: "sys.x$wait_classes_global_by_latency",
		Q: "select event_class, total_latency from sys.x$wait_classes_global_by_latency ORDER BY total_latency DESC LIMIT 15", Cols: "-p"},
	{ID: "pfs.top-wait-events-by-total-latency", Fail: pfsFail{ID: "pfs.top-wait-events-by-total-latency-query-failed"}, Title: "Top 30 wait events by total latency", From: "sys.x$waits_global_by_latency",
		Q: "select events, total_latency from sys.x$waits_global_by_latency ORDER BY total_latency DESC LIMIT 30", Cols: "-p"},
	{ID: "pfs.top-wait-classes-by-max-latency", Fail: pfsFail{ID: "pfs.top-wait-classes-by-max-latency-query-failed"}, Title: "Top 15 wait classes by max latency", From: "sys.x$wait_classes_global_by_latency",
		Q: "select event_class, max_latency from sys.x$wait_classes_global_by_latency ORDER BY max_latency DESC LIMIT 15", Cols: "-p"},
	{ID: "pfs.top-wait-events-by-max-latency", Fail: pfsFail{ID: "pfs.top-wait-events-by-max-latency-query-failed"}, Title: "Top 30 wait events by max latency", From: "sys.x$waits_global_by_latency",
		Q: "select events, max_latency from sys.x$waits_global_by_latency ORDER BY max_latency DESC LIMIT 30", Cols: "-p"},
}

// PFSCheck reports whether performance_schema and the sys schema are on, and lists what
// the sys views say about users, hosts, statements, IO, waits, tables and indexes.
type PFSCheck struct{}

func init() { register(PFSCheck{}) }

func (PFSCheck) Name() string { return "pfs" }

func (PFSCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	var out []mytuner.Advice
	pfsVar := p.V("performance_schema")
	if !p.VHas("performance_schema") {
		pfsVar = "OFF"
	}
	doc, sysDoc := pfsDocMySQL, pfsDocSys
	if p.MariaDB() {
		doc, sysDoc = pfsDocMariaDB, pfsDocSysMDB
	}
	switch pfsVar {
	case "OFF":
		out = append(out, mytuner.Advice{ID: "pfs.performance-schema-off", Level: mytuner.Warn, Section: pfsSection,
			Title:   "Performance schema off",
			Message: "performance_schema is OFF, so the server keeps no statement, wait or IO statistics.",
			Detail:  "Set performance_schema=ON in the server configuration and restart the server. The performance schema gives the diagnostics and observability that the sys schema reports need.",
			DocRef:  doc})
	case "ON":
		out = append(out, mytuner.Advice{ID: "pfs.performance-schema-on", Level: mytuner.Info, Section: pfsSection,
			Title:   "Performance schema on",
			Message: fmt.Sprintf("performance_schema is ON and uses %s of memory.", hrBytes(p.C("pf_memory"))),
			DocRef:  doc})
	}

	dbs, err := p.Lines(ctx, "SHOW DATABASES")
	if err != nil {
		return append(out, queryFailed("pfs.databases-query-failed", pfsSection, "the database list", err))
	}
	hasSys := false
	for _, d := range dbs {
		if d == "sys" {
			hasSys = true
			break
		}
	}
	if !hasSys {
		a := mytuner.Advice{ID: "pfs.sys-schema-missing", Level: mytuner.Info, Section: pfsSection,
			Title: "Sys schema not installed", Message: "The sys schema is not installed.", DocRef: sysDoc}
		if !p.LE(5, 6, 0) {
			a.Level = mytuner.Todo
			if p.MariaDB() {
				a.Detail = "Install the sys schema from https://github.com/FromDual/mariadb-sys to read the performance schema through its views."
			} else {
				a.Detail = "Install the sys schema from https://github.com/mysql/mysql-sys to read the performance schema through its views."
			}
		}
		return append(out, a)
	}
	if pfsVar != "ON" {
		return append(out, mytuner.Advice{ID: "pfs.sys-schema-installed", Level: mytuner.Info, Section: pfsSection,
			Title: "Sys schema installed", Message: "The sys schema is installed.", DocRef: sysDoc})
	}
	sysMsg := "The sys schema is installed."
	if v, err := p.One(ctx, "select sys_version from sys.version"); err != nil {
		out = append(out, queryFailed("pfs.sys-version-query-failed", pfsSection, "the sys schema version", err))
	} else {
		sysMsg = fmt.Sprintf("The sys schema %s is installed.", dash(v))
	}
	out = append(out, mytuner.Advice{ID: "pfs.sys-schema-installed", Level: mytuner.Info, Section: pfsSection,
		Title: "Sys schema installed", Message: sysMsg, DocRef: sysDoc})

	for _, b := range pfsBlocks {
		out = append(out, pfsList(ctx, p, b)...)
	}
	out = append(out, pfsUnusedIndexes(ctx, p)...)
	out = append(out, pfsFullScanTables(ctx, p)...)
	for _, b := range pfsBlocksIO {
		out = append(out, pfsList(ctx, p, b)...)
	}
	out = append(out, pfsRedundantIndexes(ctx, p)...)
	for _, b := range pfsBlocksBuffer {
		out = append(out, pfsList(ctx, p, b)...)
	}
	out = append(out, pfsErrorStatements(ctx, p)...)
	out = append(out, pfsFullScanStatements(ctx, p)...)
	for _, b := range pfsBlocksStatements {
		out = append(out, pfsList(ctx, p, b)...)
	}
	return out
}

// pfsRows runs a block query and formats each row. It returns nil rows and an advice
// when the query fails.
func pfsRows(ctx context.Context, p *Probe, b pfsBlock) ([]string, *mytuner.Advice) {
	r, err := p.Query(ctx, b.Q)
	if err != nil {
		a := queryFailed(b.Fail.ID, pfsSection, b.From, err)
		return nil, &a
	}
	rows := make([]string, 0, len(r.Rows))
	for _, row := range r.Rows {
		f := make([]string, len(row))
		for i, v := range row {
			k := byte('-')
			if i < len(b.Cols) {
				k = b.Cols[i]
			}
			f[i] = pfsValue(v, k)
		}
		rows = append(rows, strings.Join(f, " | ")+b.Suffix)
	}
	return rows, nil
}

// pfsList is one list block: at most one Info advice with the rows in Detail.
func pfsList(ctx context.Context, p *Probe, b pfsBlock) []mytuner.Advice {
	// The top-N lists are inventory, as with --pfstat in the Perl: only with -verbose.
	if !p.Verbose {
		return nil
	}
	rows, fail := pfsRows(ctx, p, b)
	if fail != nil {
		return []mytuner.Advice{*fail}
	}
	if len(rows) == 0 {
		return nil
	}
	return []mytuner.Advice{{ID: b.ID, Level: mytuner.Info, Section: pfsSection, Title: b.Title,
		Message: fmt.Sprintf("%s returns %d row(s). The first is: %s.", b.From, len(rows), rows[0]),
		Detail:  pfsDetail("", rows)}}
}

// pfsDetail puts a lead sentence before a numbered list of at most pfsDetailMax rows.
func pfsDetail(lead string, rows []string) string {
	var sb strings.Builder
	if lead != "" {
		sb.WriteString(lead)
		sb.WriteString("\n")
	}
	for i, r := range rows {
		if i == pfsDetailMax {
			fmt.Fprintf(&sb, "... and %d more.\n", len(rows)-pfsDetailMax)
			break
		}
		fmt.Fprintf(&sb, "%d. %s\n", i+1, r)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// pfsValue prints one column: 'p' picoseconds as sys.format_pico_time does, 'b' bytes.
func pfsValue(v string, kind byte) string {
	if kind == '-' || v == "NULL" {
		return v
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return v
	}
	switch kind {
	case 'b':
		return hrBytes(f)
	case 'p':
		return pfsPico(f)
	}
	return v
}

// pfsPico formats picoseconds like sys.format_pico_time.
func pfsPico(ps float64) string {
	units := []struct {
		div  float64
		name string
	}{{86400e12, "d"}, {3600e12, "h"}, {60e12, "min"}, {1e12, "s"}, {1e9, "ms"}, {1e6, "us"}, {1e3, "ns"}}
	for _, u := range units {
		if ps >= u.div {
			return fmt.Sprintf("%.2f %s", ps/u.div, u.name)
		}
	}
	return fmt.Sprintf("%.0f ps", ps)
}

func (p *Probe) pfsUptime() string { return prettyUptime(p.SN("Uptime")) }

// pfsUnusedIndexes is the "Unused indexes" block: a badprint when sys lists any.
func pfsUnusedIndexes(ctx context.Context, p *Probe) []mytuner.Advice {
	r, err := p.Query(ctx, "select object_schema, object_name, index_name from sys.schema_unused_indexes where object_schema not in ('performance_schema', 'mysql', 'information_schema', 'sys')")
	if err != nil {
		return []mytuner.Advice{queryFailed("pfs.unused-indexes-query-failed", pfsSection, "sys.schema_unused_indexes", err)}
	}
	if len(r.Rows) == 0 {
		return nil
	}
	rows := make([]string, 0, len(r.Rows))
	for _, row := range r.Rows {
		rows = append(rows, fmt.Sprintf("%s.%s (%s): ALTER TABLE %s.%s DROP INDEX %s;", row[0], row[1], row[2],
			my.QuoteIdent(row[0]), my.QuoteIdent(row[1]), my.QuoteIdent(row[2])))
	}
	lead := fmt.Sprintf("Review these indexes and drop the ones no query needs. The counters start at the last restart (uptime %s), so make sure that time covers a full workload cycle, including monthly or batch jobs, before you drop one.", p.pfsUptime())
	return []mytuner.Advice{{ID: "pfs.unused-indexes", Level: mytuner.Warn, Section: pfsSection,
		Title:   "Unused indexes",
		Message: fmt.Sprintf("sys.schema_unused_indexes lists %d index(es) that no query used since the server started.", len(rows)),
		Detail:  pfsDetail(lead, rows), DocRef: "https://dev.mysql.com/doc/refman/8.4/en/sys-schema-unused-indexes.html"}}
}

// pfsRedundantIndexes is the "Redundant indexes" block.
func pfsRedundantIndexes(ctx context.Context, p *Probe) []mytuner.Advice {
	r, err := p.Query(ctx, "select table_schema, table_name, redundant_index_name, dominant_index_name, sql_drop_index from sys.schema_redundant_indexes")
	if err != nil {
		return []mytuner.Advice{queryFailed("pfs.redundant-indexes-query-failed", pfsSection, "sys.schema_redundant_indexes", err)}
	}
	if len(r.Rows) == 0 {
		return nil
	}
	rows := make([]string, 0, len(r.Rows))
	for _, row := range r.Rows {
		rows = append(rows, fmt.Sprintf("%s.%s (%s) is redundant of %s: %s;", row[0], row[1], row[2], row[3], row[4]))
	}
	return []mytuner.Advice{{ID: "pfs.redundant-indexes", Level: mytuner.Warn, Section: pfsSection,
		Title:   "Redundant indexes",
		Message: fmt.Sprintf("sys.schema_redundant_indexes lists %d index(es) that another index of the same table already covers.", len(rows)),
		Detail:  pfsDetail("Each redundant index slows down writes and uses memory and disk. Check the list and drop the redundant index with the statement shown.", rows),
		DocRef:  "https://dev.mysql.com/doc/refman/8.4/en/sys-schema-redundant-indexes.html"}}
}

// pfsFullScanTables is the "Tables with full table scans" block.
func pfsFullScanTables(ctx context.Context, p *Probe) []mytuner.Advice {
	b := pfsBlock{Fail: pfsFail{ID: "pfs.full-scan-tables-query-failed"}, From: "sys.x$schema_tables_with_full_table_scans",
		Q: "select * from sys.x$schema_tables_with_full_table_scans WHERE " + pfsFilterOS + " order by rows_full_scanned DESC", Cols: "---p"}
	rows, fail := pfsRows(ctx, p, b)
	if fail != nil {
		return []mytuner.Advice{*fail}
	}
	if len(rows) == 0 {
		return nil
	}
	return []mytuner.Advice{{ID: "pfs.full-scan-tables", Level: mytuner.Todo, Section: pfsSection,
		Title:   "Tables read with full table scans",
		Message: fmt.Sprintf("sys.x$schema_tables_with_full_table_scans lists %d table(s) that queries read in full.", len(rows)),
		Detail:  pfsDetail("Find the queries that scan these tables (see the queries with full table scans) and add indexes on the columns they filter or join on. Columns: schema | table | rows scanned | scan latency.", rows),
		DocRef:  "https://dev.mysql.com/doc/refman/8.4/en/sys-schema-tables-with-full-table-scans.html"}}
}

// pfsErrorStatements is the "Latest SQL queries in errors or warnings" block.
func pfsErrorStatements(ctx context.Context, p *Probe) []mytuner.Advice {
	// perl: the Perl orders by last_seen ascending, which lists the oldest; this lists the latest.
	b := pfsBlock{Fail: pfsFail{ID: "pfs.error-statements-query-failed"}, From: "sys.x$statements_with_errors_or_warnings",
		Q: "select LEFT(query, 120), last_seen from sys.x$statements_with_errors_or_warnings WHERE " + pfsFilterDB + " ORDER BY last_seen DESC LIMIT 40", Cols: "--"}
	rows, fail := pfsRows(ctx, p, b)
	if fail != nil {
		return []mytuner.Advice{*fail}
	}
	if len(rows) == 0 {
		return nil
	}
	return []mytuner.Advice{{ID: "pfs.error-statements", Level: mytuner.Todo, Section: pfsSection,
		Title:   "Statements with errors or warnings",
		Message: fmt.Sprintf("sys.x$statements_with_errors_or_warnings lists %d statement digest(s) that raised errors or warnings.", len(rows)),
		Detail:  pfsDetail("Check these statements in the application: a statement that fails or warns on every run wastes work and may hide a bug. Columns: query | last seen.", rows),
		DocRef:  "https://dev.mysql.com/doc/refman/8.4/en/sys-statements-with-errors-or-warnings.html"}}
}

// pfsFullScanStatements is the "Top 20 queries with full table scans" block.
func pfsFullScanStatements(ctx context.Context, p *Probe) []mytuner.Advice {
	b := pfsBlock{Fail: pfsFail{ID: "pfs.full-scan-statements-query-failed"}, From: "sys.x$statements_with_full_table_scans",
		Q: "select db, LEFT(query, 120), exec_count from sys.x$statements_with_full_table_scans WHERE " + pfsFilterDB + " order BY exec_count DESC LIMIT 20", Cols: "---", Suffix: " exec(s)"}
	rows, fail := pfsRows(ctx, p, b)
	if fail != nil {
		return []mytuner.Advice{*fail}
	}
	if len(rows) == 0 {
		return nil
	}
	return []mytuner.Advice{{ID: "pfs.full-scan-statements", Level: mytuner.Todo, Section: pfsSection,
		Title:   "Queries with full table scans",
		Message: fmt.Sprintf("sys.x$statements_with_full_table_scans lists %d statement digest(s) that use no index; the top 20 by executions are kept.", len(rows)),
		Detail:  pfsDetail("Run EXPLAIN on the most frequent of these queries and add an index on the columns of their WHERE and JOIN clauses. Columns: schema | query | executions.", rows),
		DocRef:  "https://dev.mysql.com/doc/refman/8.4/en/sys-statements-with-full-table-scans.html"}}
}
