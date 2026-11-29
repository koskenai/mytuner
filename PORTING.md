# Porting MySQLTuner-perl to mytuner

mytuner is a Go port of MySQLTuner-perl 2.9.4 (commit a6c3a22, GPL-3.0-or-later). The Perl
source is at $PERL (see the brief). The framework comes from pgtuner.

## The model

- `internal/checks/check.go`: `Probe` holds the Perl hashes. `p.Var` is `%myvar`, `p.Stat` is
  `%mystat`, `p.Repl` is `%myrepl`, `p.Calc` is `%mycalc`. Accessors mirror Perl:
  `p.V(k)` / `p.VHas(k)` / `p.VN(k)` (numeric, Perl rules) / `p.VOn(k)`, the same with `S` for status,
  `p.C(k)` / `p.CHas(k)` for calc. `p.MariaDB()`, `p.GE(maj,min,patch)`, `p.LE(...)` are
  `is_mariadb`, `mysql_version_ge`, `mysql_version_le`. `p.Ver` has Major/Minor/Patch/Percona.
- Queries: `p.Lines(ctx, q)` is `select_array` (rows joined by tabs), `p.One(ctx, q)` is
  `select_one`, `p.Query(ctx, q)` gives columns and rows. NULL comes back as the text `NULL`.
  `my.QuoteLiteral` and `my.QuoteIdent` quote values. Never build SQL from unquoted server data.
- `internal/checks/load.go` already ports `get_all_vars` (with the have_* engine variables,
  replication, InnoDB trx counts, is_local_only), `os_setup` memory, `mysql_cloud_discovery`.
  `calc.go` ports `calculations` and its helpers: every `%mycalc` key it sets exists in `p.Calc`.
- `format.go`: `pct`, `pctS` (percentage), `hrBytes`, `hrBytesRnd`, `hrNum`, `prettyUptime`,
  `queryFailed`, `p.docVar(name)` for DocRef links.
- Memory: `p.PhysicalMemory`, `p.SwapMemory` (bytes, float64). `p.MemoryKnown` is false when
  the server is remote and -forcemem was not given: then skip memory-ratio advice, or emit one
  Info that says to pass -forcemem.
- Local host: `p.Local` is true only when the server runs on this host and -os-inspect is on.
  Read local files (error log, /proc, /sys) only then. Use `p.OS` (osinspect.Inspector) for
  memory, sysctl, cgroup, THP, storage. Never run a shell command or an external program.

## A check

One file per check (or per group of small checks), `internal/checks/<name>.go`. Copy the shape
of `version.go`:

    type InnoDBCheck struct{}
    func init() { register(InnoDBCheck{}) }
    func (InnoDBCheck) Name() string { return "innodb" }
    func (InnoDBCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice { ... }

The names are fixed by the `order` list in `registry.go`. Use only the names in your brief.
The first comment line of the file says which Perl subs it ports.

## Mapping Perl output to Advice

- `goodprint` -> Level OK. `infoprint` -> Info. `badprint` -> Warn, or Bad when the condition
  risks data loss, an outage, a security exposure, or memory use above the host RAM.
- A `push @adjvars` or `push @generalrec` / `push_recommendation` right after a badprint goes in
  the Detail of that advice ("Set innodb_buffer_pool_size to at least 2.0G."). A recommendation
  with no badprint becomes its own advice at Level Todo.
- An `infoprint` that only prints inventory (sizes, counts, the top N of a list) becomes at most
  one Info advice per Perl block: a one-line Message and the list in Detail (at most 10 items).
  Do not emit one advice per printed line.
- A query that fails -> `queryFailed("<check>.<x>-query-failed", section, "<what>", err)`.
  The check goes on with the other parts.
- ID: `<check name>.<condition in kebab-case>`, stable, unique in the repo, a string literal in
  the `ID:` field (go generate collects them). Section: a short title, the same for the whole check.
- Message: plain English, short sentences, names the variable and its value. No "!", no "we",
  no emoji. Title: a few words. DocRef: the MySQL or MariaDB page when the Perl names one, else
  `p.docVar(name)` for a single variable.
- Keep every Perl threshold, condition and version gate exactly. When the Perl has a bug that
  crashes or is plainly wrong, fix it and add a `// perl:` comment that says what differs.

## What is not ported

Output writers (dump_*, HTML, CSV, YAML, agent-json), version update and CVE downloads, sysbench
and historical comparison files, auto-fix snippets, SSH and container transports, Windows and
the BSDs. Options: behave as `--verbose` (dbstat, tbstat, idxstat, sysstat, pfstat, structstat,
myisamstat, plugininfo are on), every other option at its default (`nondedicated=0`,
`noprocess=0`, `skippassword=0`, `experimental=0`). Schema checks honor `p.SchemaLimit` (0 = no cap).

## Done means

`go build ./... && go vet ./internal/checks/` pass, `gofmt -l .` prints nothing, and the check
runs against both test servers with no Unknown advice caused by a bug in your code:

    go run ./cmd/mytuner -dsn 'root:tunerpw@tcp(127.0.0.1:33084)/' -no-color -ids   # MySQL 8.4
    go run ./cmd/mytuner -dsn 'root:tunerpw@tcp(127.0.0.1:33118)/' -no-color -ids   # MariaDB 11.8

Do not edit check.go, load.go, calc.go, format.go, registry.go, rules_gen.go or another
group's files. If you need a shared helper, put it in your own file with a name prefixed by your
group (for example `pfsTopN`), so two groups never define the same name. Commit on your branch.
