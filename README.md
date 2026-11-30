<p align="center">
  <a href="https://kosken.ai"><picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/assets/banner-dark.svg">
    <img alt="mytuner: tuning advice for MySQL, MariaDB and Percona Server. By Kosken, kosken.ai" src=".github/assets/banner-light.svg" width="100%">
  </picture></a>
</p>

<p align="center">
  <a href="https://github.com/koskenai/mytuner/releases"><img alt="Release" src="https://img.shields.io/github/v/release/koskenai/mytuner?sort=semver&color=b04a22"></a>
  <a href="https://github.com/koskenai/mytuner/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/koskenai/mytuner/actions/workflows/ci.yml/badge.svg"></a>
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/license-GPL--3.0--or--later-2a231c"></a>
  <a href="https://kosken.ai"><img alt="Made by Kosken" src="https://img.shields.io/badge/made%20by-Kosken-e7a07a"></a>
</p>

mytuner is a command-line advisor for MySQL, MariaDB and Percona Server. You point it at a running server. It reads the variables, the status counters, the schema and the performance_schema. Then it runs 32 checks and tells you what to change and why.

mytuner is a Go port of [MySQLTuner-perl](https://github.com/major/MySQLTuner-perl) 2.9.4 by Major Hayden, Jean-Marie Renouard and the MySQLTuner contributors. The checks, thresholds and recommendations come from MySQLTuner. The report format (levels, stable IDs, grade, JSON, diff) comes from [pgtuner](https://github.com/koskenai/pgtuner). The name is different, so that nobody confuses it with the Perl script.

- **One binary.** No Perl, no mysql client, no shell commands. It talks to the server over the MySQL protocol and reads local files only when you ask for host checks.
- **Findings with a reason.** Each finding has a severity: `ok`, `info`, `todo`, `warn` or `bad`. It names the variable and its value and says what to change. It links to the MySQL or MariaDB documentation.
- **A grade.** The MySQLTuner health score (performance 40 points, security 30, resilience 30) and a letter from A to F.
- **Made for pipelines.** Every finding has a stable ID. You can ignore findings, set the level that fails a build, and compare two reports. Output is terminal text, JSON, CSV or Markdown.
- **Read-only.** The session is `READ ONLY`. Each query has a time limit: `max_execution_time` on MySQL, `max_statement_time` on MariaDB. `lock_wait_timeout` is 5 seconds. mytuner never changes a setting.

## Install

Download a binary, a `.deb` or a `.rpm` from the [releases page](https://github.com/koskenai/mytuner/releases). Each release has a `SHA256SUMS` file.

You can also build it. You need Go 1.25 or later:

```bash
go install github.com/koskenai/mytuner/cmd/mytuner@latest
```

The user needs `SELECT`, `PROCESS`, `SHOW DATABASES` and `REPLICATION CLIENT`. It also needs `SELECT` on `mysql`, `performance_schema` and `sys`. When a privilege is missing, the matching check reports `unknown`. The other checks still run.

## Quick start

On the database host, as root, over the local socket (unix_socket or auth_socket authentication, or `/root/.my.cnf`):

```bash
mytuner -os-inspect
```

A remote server:

```bash
MYSQL_PWD=secret mytuner -host db.example.com -user tuner -forcemem 32G
```

A server in a Docker container, from the Docker host, as root. mytuner finds the socket of the server inside the container. The official MySQL and MariaDB images give root a password only, so `-container-auth` reads it from the container:

```bash
mytuner -container shop-db -container-auth -os-inspect
```

A defaults file keeps the password off the command line and out of the environment:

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
| `-container` | | Name or ID of a Docker container that runs the server. mytuner reads the container from the Docker API and connects to the socket of the server inside it. Run it as root on the Docker host |
| `-container-auth` | off | With `-container`: connect as root with the root password of the container (`MARIADB_ROOT_PASSWORD`, `MYSQL_ROOT_PASSWORD` or the `_FILE` form). The password stays in memory and is not in the report |
| `-docker-socket` | `/var/run/docker.sock` | Unix socket of the Docker API |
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

Exit codes:

- `0`: the analysis finished with no finding at the `-fail-on` level.
- `1`: at least one finding is at the `-fail-on` level or worse.
- `2`: mytuner failed, for example a bad flag or no connection.

## Memory budget

With `-os-inspect`, mytuner finds the server process: the peer of the Unix socket, or the process of the container. It then reads:

- The memory and CPU limits of the cgroup of the server and of its parent cgroups. A container limit is the limit of the server, not the RAM of the host.
- The resident memory of the processes outside the server, by cgroup. Other database instances on the host count here.

The host is dedicated when the other processes use at most 15% of the RAM. The memory advice then uses the cgroup limit, or the RAM when there is no limit. On a shared host it uses the RAM less the other processes, when that is lower. The JSON report gives these values in `host`: `mem_total`, `mem_limit`, `cpu_limit`, `other_rss`, `budget`, `dedicated` and the 5 largest `others`. With `-container` it also gives `container`, `image` and the published `ports`.

For a server in a container, the published ports set the exposure. When the container publishes no port, or only on 127.0.0.1, the TLS findings `ssl.server-ssl-disabled`, `ssl.require-secure-transport-off` and `ssl.remote-users-without-ssl` become Info: only the Docker networks of the container or the host reach the server. When it publishes the port on a network address, they keep their level and give the bindings.

## Sizes

The JSON report gives the size of the user databases in `sizes`, in bytes. `total` is the data and the indexes of all the user databases. `databases` gives `data`, `index`, `total`, `tables` and `rows` for each database, the largest first. `largest` gives the 10 largest tables. The values come from information_schema.TABLES, so they are the estimates of the storage engines.

## Changes and causes

In the JSON report, a finding can have two more fields. A program can use them to fix the server.

`change` is the fix of the finding as data. A change of kind `setting` gives the variable in `setting`, its `current` value, the `suggested` value and `restart`. The values are values that SET GLOBAL and SET PERSIST accept: a size is a number of bytes. `restart` is true when only a restart of the server applies the new value. A change of kind `task` gives a `recipe` and its `params`. `reason` says why mytuner suggests the value. `source` is the `VARIABLE_SOURCE` of the current value in `performance_schema.variables_info`, such as `COMPILED`, `GLOBAL`, `PERSISTED`, `DYNAMIC` or `COMMAND_LINE`. It is absent when mytuner cannot read that table, for example on MariaDB or MySQL 5.7. SET PERSIST does not override a value from the command line at the next restart.

```json
{
  "id": "innodb.buffer-pool-smaller-than-data",
  "level": "warn",
  "change": {"kind": "setting", "setting": "innodb_buffer_pool_size", "current": "134217728", "suggested": "2684354560",
    "source": "COMPILED",
    "reason": "1.25 × the InnoDB data and indexes (2.0G), rounded up to the chunk size."}
}
```

The JSON report also has `settings`: each server variable that the checks read, by name. `value` is the value as SHOW GLOBAL VARIABLES prints it, `source` is the `VARIABLE_SOURCE` of `performance_schema.variables_info` (absent when mytuner cannot read that table), and `restart` is true when the variable is not dynamic. On MariaDB, `restart` comes from `information_schema.SYSTEM_VARIABLES`. A program can read the current value of a variable there when no finding has a change for it.

```json
"settings": {
  "innodb_buffer_pool_size": {"value": "134217728", "source": "COMPILED", "restart": false},
  "skip_name_resolve": {"value": "ON", "source": "COMMAND_LINE", "restart": true}
}
```

`cause` is the ID of another finding of the same report whose change also fixes this finding. A finding with a `cause` has no `change`. For example, `innodb.read-efficiency-low` gets the cause `innodb.buffer-pool-smaller-than-data` when that finding is in the report.

The suggested `innodb_buffer_pool_size` is 1.25 × the InnoDB data and indexes, rounded up to innodb_buffer_pool_chunk_size × innodb_buffer_pool_instances. It is at most 75% of the memory budget, or 50% on a shared host. The minimum is 128 MiB. The buffer pool resizes online since MySQL 5.7.5 and MariaDB 10.2.2, so `restart` is false on these versions.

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

mytuner does not port these MySQLTuner parts:

- the HTML, CSV and YAML dumps
- the version update and the CVE download
- sysbench and the historical comparison files
- the auto-fix SQL snippets
- the SSH and container transports
- Windows

Where the Perl had a bug, the Go code fixes it. A `// perl:` comment next to the fix says what is different.

## Levels and grade

| Level | Meaning |
|-------|---------|
| `ok` | The setting is good. |
| `info` | Information, or a suggestion with low priority. |
| `todo` | An improvement to schedule. |
| `warn` | A setting that is not optimal. |
| `bad` | A risk to data, availability or security. |
| `unknown` | A check could not finish. |

The grade comes from the MySQLTuner health score. The score has three parts:

- Performance, 40 points: buffer pool hit rate, temporary tables on disk, thread cache and connection use.
- Security, 30 points: each security finding removes 5 points. A security check that could not run also removes 5 points.
- Resilience, 30 points: replication health, redo log size and schema modeling.

A is 90 or more, B is 80 or more, C is 70 or more, D is 60 or more, and F is below 60. The JSON report gives the score in `score` and its parts in `health`.

## Versions

mytuner follows [Semantic Versioning 2.0.0](https://semver.org). The first release is 1.0.0. The public surface is the command-line flags, the exit codes, the JSON and CSV fields, the finding IDs and the Go API in `pkg/`.

- A patch release (1.0.1) fixes bugs. It does not change the public surface.
- A minor release (1.1.0) adds checks, findings or flags. Existing ones keep their meaning.
- A major release (2.0.0) removes or changes a part of the public surface.

`mytuner -version` prints the version, the commit, the Go version and the platform:

```
mytuner 1.0.0 (commit 864cb3d, go1.27.4, linux/amd64)
by Kosken, https://kosken.ai
```

A build from a checkout, or from a commit without a tag, prints `dev`. `go install github.com/koskenai/mytuner/cmd/mytuner@v1.0.0` prints the module version.

### Releases

A release starts only by hand. A push or a merge does not start it. Start it from the main branch in Actions, Release, Run workflow, or with the GitHub CLI:

```bash
gh workflow run release.yml -R koskenai/mytuner -f version=1.0.0
```

The workflow does these steps:

1. It checks that the version is a semantic version, that the tag does not exist, and that the version is above the last release.
2. It runs gofmt, go vet and the tests.
3. It builds binaries for Linux, macOS and Windows, plus `.deb` and `.rpm` packages.
4. It writes a `SHA256SUMS` file and publishes the GitHub release with the tag `v<version>`.

A version with a hyphen, such as `1.2.0-rc.1`, becomes a prerelease.

## License

The license is GPL-3.0-or-later, because mytuner is a derivative work of MySQLTuner-perl. See [LICENSE](LICENSE) and [NOTICE](NOTICE).

## Kosken

mytuner is one of the open source tools of [Kosken](https://kosken.ai), autonomous on-call for Linux fleets.

- Questions and ideas: [Kosken Community](https://github.com/koskenai/community/discussions).
- Bugs in mytuner: the [issues](https://github.com/koskenai/mytuner/issues) of this repository.
- Security problems: see [SECURITY.md](https://github.com/koskenai/.github/blob/main/SECURITY.md). Do not open a public issue.
