# mytuner

mytuner is a command-line advisor for MySQL, MariaDB and Percona Server. You point it at a running server. It reads the variables, the status counters, the schema and the performance_schema, runs 32 checks and tells you what to change and why.

mytuner is a Go port of [MySQLTuner-perl](https://github.com/major/MySQLTuner-perl) 2.9.4 by Major Hayden, Jean-Marie Renouard and the MySQLTuner contributors. The checks, thresholds and recommendations come from MySQLTuner. The report format (levels, stable IDs, grade, JSON, diff) is the one of [pgtuner](https://github.com/koskenai/pgtuner). The name is different so it is not confused with the Perl script.

- **One binary.** No Perl, no mysql client, no shell commands. It talks to the server over the MySQL protocol and reads local files only when you ask for host checks.
- **Findings with a reason.** Each finding has a severity (`ok`, `info`, `todo`, `warn`, `bad`), names the variable and its value, and says what to change, with a link to the MySQL or MariaDB documentation.
- **A grade.** The MySQLTuner health score (performance 40 points, security 30, resilience 30) and a letter from A to F.
- **Made for pipelines.** Every finding has a stable ID. You can ignore findings, set the level that fails a build, and compare two reports. Output is terminal text, JSON, CSV or Markdown.
- **Safe on production.** The session is `READ ONLY`, each query has a time limit (`max_execution_time` on MySQL, `max_statement_time` on MariaDB) and `lock_wait_timeout` is 5 seconds. mytuner never changes a setting.

## Install

Build it. You need Go 1.25 or later:

```bash
go install github.com/koskenai/mytuner/cmd/mytuner@latest
```

The user needs `SELECT`, `PROCESS`, `SHOW DATABASES` and `REPLICATION CLIENT`, and `SELECT` on `mysql`, `performance_schema` and `sys`. Without a privilege the matching check reports `unknown` and the rest of the report still works.

## Quick start

On the database host, as root, over the local socket (unix_socket or auth_socket authentication, or `/root/.my.cnf`):

```bash
mytuner -os-inspect
```

A remote server:

```bash
MYSQL_PWD=secret mytuner -host db.example.com -user tuner -forcemem 32G
```

Or with a defaults file, so the password is not on the command line or in the environment:

```bash
mytuner -defaults-file /etc/mytuner/prod.cnf
```

```ini
[client]
host = db.example.com
user = tuner
password = secret
```

## Options

| Flag | Default | Meaning |
|------|---------|---------|
| `-dsn` | | Go MySQL driver DSN, such as `user:pass@tcp(db:3306)/` or `user@unix(/run/mysqld/mysqld.sock)/` |
| `-host`, `-port`, `-socket`, `-user` | local socket, `3306` | Build the connection from parts. With no host and no socket, mytuner tries the usual socket paths, then `127.0.0.1` |
| `-defaults-file` | `~/.my.cnf` | Read `user`, `password`, `host`, `port` and `socket` from the `[client]`, `[mysql]` and `[mytuner]` sections. `MYSQL_PWD` also gives the password |
| `-os-inspect` | off | Read host memory, swap, sysctl, file systems, the error log and certificate files. Linux only. Run it on the database host |
| `-forcemem`, `-forceswap` | | Host RAM and swap of a remote server, such as `16G` or `16384` (MB). Without them the memory advice says that the RAM is unknown |
| `-verbose` | off | Add the inventory lists of performance_schema and sys: top users, hosts, statements, files and waits |
| `-schema-limit` | `0` | Read at most this many tables in the schema checks. `0` means no limit |
| `-format` | `terminal` | `terminal` (alias `text`), `json`, `csv` or `markdown` (alias `md`) |
| `-sort` | `auto` | `auto` sorts by severity on a terminal and by section in the other formats |
| `-ids` | off | Print each finding's ID in terminal output |
| `-min-level` | `ok` | Show advice at this level or worse. The summary and grade still count everything |
| `-color`, `-no-color` | `auto` | Terminal colors |
| `-only`, `-skip` | | Run only these checks, or leave these out. Names from `-list-checks` |
| `-ignore` | | Drop findings by ID, `*` allowed, such as `ssl.*` |
| `-fail-on` | `bad` | Exit with code 1 when a finding is at this level or worse: `none`, `info`, `todo`, `warn` or `bad` |
| `-timeout` | `30s` | Time limit for each query. `0` turns it off |
| `-diff` | | Compare two JSON reports: `mytuner -diff old.json new.json` |
| `-list-checks`, `-list-rules`, `-version` | | Print and exit |

Exit codes: `0` analysis finished with no finding at the `-fail-on` level, `1` at least one such finding, `2` mytuner failed (bad flag, no connection).

## What it checks

| Check | From MySQLTuner |
|-------|-----------------|
| `version` | Supported release (LTS or short-term), 64-bit build |
| `engines` | Enabled engines, data per engine, fragmented tables, auto-increment use |
| `system` | Host: RAM, swap, swappiness, kernel limits (aio, nr_open, sunrpc), CPUs, disk space and inodes, memory of other processes (needs `-os-inspect`) |
| `logs` | Error log size, errors, warnings, out of memory, corruption, semaphore waits, restarts (from `performance_schema.error_log`, or the file with `-os-inspect`) |
| `databases`, `tables`, `table_structures`, `indexes`, `schema_objects` | Schema: engines and collations per database, tables without primary key, column types, unused or redundant indexes |
| `naming`, `foreign_keys`, `modeling` | Schema modeling: naming conventions, foreign keys without an index, data types, MySQL 8 modeling advice, migration risks |
| `security`, `ssl`, `plugins` | Accounts without password or host restriction, weak authentication plugins, weak passwords (hashes compared on the server), TLS settings, certificates, active plugins |
| `stats` | Memory use against RAM, slow queries, connections, aborted connections, name resolution, sorts, joins, temporary tables, thread and table caches, open files, table locks, binlog cache |
| `pfs`, `pfs_stages` | performance_schema and sys: unused and redundant indexes, full scans, statements with errors, stage and wait profiling (lists with `-verbose`) |
| `threadpool`, `myisam`, `innodb`, `innodb_ahi`, `table_definition_cache`, `deprecated` | Thread pool, MyISAM key buffer, InnoDB buffer pool, redo log, flushing and transactions, adaptive hash index, deprecated and removed variables |
| `query_cache`, `anti_patterns`, `aria`, `tokudb`, `xtradb` | MariaDB query cache, query anti-patterns, MariaDB engines |
| `galera`, `replication`, `workload` | Galera cluster, replication (GTID, semi-sync, parallel applier, lag, Group Replication), workload profile and wait bottlenecks |

Not ported from MySQLTuner: the HTML, CSV and YAML dumps, the version update and CVE download, sysbench and historical comparison files, auto-fix SQL snippets, the SSH and container transports, and Windows. Where the Perl had a bug, the Go code fixes it and has a `// perl:` comment that says what differs.

## Levels and grade

`ok` the setting is fine, `info` information or a low-priority suggestion, `todo` an improvement to schedule, `warn` a suboptimal setting, `bad` a risk to data, availability or security, `unknown` a check could not finish.

The grade comes from the MySQLTuner health score: buffer pool hit rate, temporary tables on disk, thread cache and connection use (40 points), the security findings (30 points, 5 less for each), replication health, redo log sizing and schema modeling (30 points). A is 90 or more, B 80, C 70, D 60, F below 60. The JSON report has the score and its parts in `score` and `health`.

## License

GPL-3.0-or-later, because mytuner is a derivative work of MySQLTuner-perl. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
