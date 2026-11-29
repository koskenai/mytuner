# Porting notes

mytuner is a Go port of MySQLTuner-perl 2.9.4 (commit a6c3a22, GPL-3.0-or-later). The report framework comes from [pgtuner](https://github.com/koskenai/pgtuner). This file is for people who change the checks.

## The model

- `internal/checks/check.go`: `Probe` holds the Perl hashes.
  - `p.Var` is `%myvar`, `p.Stat` is `%mystat`, `p.Repl` is `%myrepl` and `p.Calc` is `%mycalc`.
  - The accessors follow the Perl: `p.V(k)`, `p.VHas(k)`, `p.VN(k)` (numeric, with the Perl rules) and `p.VOn(k)`. The same accessors with `S` read the status counters. `p.C(k)` and `p.CHas(k)` read the calculated values.
  - `p.MariaDB()`, `p.GE(maj, min, patch)` and `p.LE(...)` are `is_mariadb`, `mysql_version_ge` and `mysql_version_le`. `p.Ver` has Major, Minor, Patch and Percona.
  - MariaDB 10.x and 11.x are numerically above MySQL 8.x. A gate for MySQL 8 must also test `!p.MariaDB()`.
- Queries: `p.Lines(ctx, q)` is `select_array` (the columns of a row joined by tabs). `p.One(ctx, q)` is `select_one`. `p.Query(ctx, q)` gives the columns and the rows. A NULL value comes back as the text `NULL`.
- Quoting: `my.QuoteLiteral` and `my.QuoteIdent` quote values. Do not build SQL from server data without them.
- `internal/checks/load.go` ports `get_all_vars` (with the have_* engine variables, replication, the InnoDB transaction counts and is_local_only), the memory part of `os_setup` and `mysql_cloud_discovery`.
- `calc.go` ports `calculations` and its helpers. Every `%mycalc` key that it sets is in `p.Calc`.
- `format.go` has `pct`, `pctS` (percentage), `hrBytes`, `hrBytesRnd`, `hrNum`, `prettyUptime`, `queryFailed` and `p.docVar(name)` for the DocRef links.
- Memory: `p.PhysicalMemory` and `p.SwapMemory` are bytes (float64). `p.MemoryKnown` is false when the server is remote and `-forcemem` is not set. Then skip the advice that compares memory with the RAM, or give one Info that says to use `-forcemem`.
- Local host: `p.Local` is true only when the server runs on this host and `-os-inspect` is on. Read local files (the error log, /proc, /sys) only then. Use `p.OS` (osinspect.Inspector) for memory, sysctl, cgroup, THP and storage. Do not run a shell command or an external program.

## A check

Each check has one file, `internal/checks/<name>.go`. A group of small checks can share a file. Use the shape of `version.go`:

    type InnoDBCheck struct{}
    func init() { register(InnoDBCheck{}) }
    func (InnoDBCheck) Name() string { return "innodb" }
    func (InnoDBCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice { ... }

The `order` list in `registry.go` sets the names and the report order. The first comment line of the file names the Perl subs that it ports.

## From Perl output to Advice

- `goodprint` becomes Level OK. `infoprint` becomes Info.
- `badprint` becomes Warn. It becomes Bad when the condition puts data, availability or security at risk, or when the memory use can go above the host RAM.
- A `push @adjvars`, `push @generalrec` or `push_recommendation` right after a badprint goes in the Detail of that advice, for example "Set innodb_buffer_pool_size to at least 2.0G.".
- A recommendation without a badprint becomes its own advice at Level Todo.
- An `infoprint` that only prints inventory (sizes, counts, the top N of a list) becomes one Info advice for each Perl block at most. The Message is one line. The Detail has the list, with 10 items at most. Do not give one advice for each printed line.
- Inventory lists of performance_schema and sys show only with `-verbose`.
- A query that fails gives `queryFailed("<check>.<x>-query-failed", section, "<what>", err)`. The check continues with its other parts.

## IDs and text

- ID: `<check name>.<condition in kebab-case>`. It is stable and unique in the repository. It is a string literal in the `ID:` field, because `go generate` collects the IDs into `rules_gen.go`.
- Section: a short title. All advice of a check uses the same section.
- Title: a few words.
- Message and Detail: Simplified Technical English (ASD-STE100 style).
  - Use short sentences: 20 words at most in an instruction, 25 words at most in a description.
  - Use the active voice and the simple tenses. Do not use semicolons or phrasal verbs.
  - Name the variable and its value. Do not use "!", "we" or emoji.
  - Use one word for one thing. For example, a "replica" is always a "replica", and a "finding" is always a "finding".
- DocRef: the MySQL or MariaDB page when the Perl names one. For one variable, use `p.docVar(name)`.

## Differences from the Perl

Keep every Perl threshold, condition and version gate. When the Perl has a bug that crashes or gives a wrong result, fix it. Add a `// perl:` comment that says what is different.

These parts are not ported:

- the output writers (dump_*, HTML, CSV, YAML, agent-json)
- the version update and the CVE download
- sysbench and the historical comparison files
- the auto-fix snippets
- the SSH and container transports
- Windows and the BSDs.

The Perl options behave as `--verbose` for the schema statistics (dbstat, tbstat, idxstat, sysstat, structstat, myisamstat and plugininfo are on). `pfstat` follows `-verbose`. All other options keep their default values (`nondedicated=0`, `noprocess=0`, `skippassword=0`, `experimental=0`). The schema checks obey `p.SchemaLimit` (0 means no limit).

## Checks before a commit

```bash
gofmt -l .        # prints nothing
go vet ./...
go test ./...
go generate ./internal/checks
```

Run mytuner against MySQL 8.4 and MariaDB 11.8. No advice can be Unknown because of a bug in the code:

```bash
go run ./cmd/mytuner -dsn 'root:pw@tcp(127.0.0.1:3306)/' -no-color -ids
```
