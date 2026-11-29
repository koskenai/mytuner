// Command mytuner analyzes a MySQL, MariaDB or Percona Server and reports tuning advice.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/koskenai/mytuner/internal/checks"
	"github.com/koskenai/mytuner/internal/report"
	"github.com/koskenai/mytuner/pkg/mytuner"
	"github.com/koskenai/mytuner/pkg/tuner"
)

// version defaults to "dev". The release build sets it with -ldflags "-X main.version=<semver>".
// Read it through resolveVersion, which also covers "go install pkg@v1.2.3".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the testable entry point. args excludes the program name.
func run(args []string, stdout, stderr io.Writer) int {
	info := readBuildInfo()
	ver := resolveVersion(version, info)
	fs := flag.NewFlagSet("mytuner", flag.ContinueOnError)
	fs.SetOutput(stderr)

	dsn := fs.String("dsn", "", "Go MySQL driver DSN, such as user:pass@tcp(db:3306)/ or user@unix(/run/mysqld/mysqld.sock)/")
	host := fs.String("host", "", "server host. Empty uses the local socket")
	port := fs.Int("port", 0, "server port (default 3306)")
	socket := fs.String("socket", "", "Unix socket path")
	user := fs.String("user", "", "user (default: the defaults file, then $USER)")
	defaultsFile := fs.String("defaults-file", "", "my.cnf style file with user, password, host, port or socket in [client]. Default ~/.my.cnf. The password can also come from MYSQL_PWD")
	container := fs.String("container", "", "name or ID of a Docker container that runs the server. mytuner reads it from the Docker API and connects to the socket of the server inside it. Run as root on the Docker host")
	containerAuth := fs.Bool("container-auth", false, "with -container: connect as root with the root password of the container (MARIADB_ROOT_PASSWORD, MYSQL_ROOT_PASSWORD or the _FILE form). The password stays in memory")
	dockerSocket := fs.String("docker-socket", "/var/run/docker.sock", "Unix socket of the Docker API, for -container")
	forceMem := fs.String("forcemem", "", "host RAM when the server is remote, such as 16G or 16384 (MB)")
	forceSwap := fs.String("forceswap", "", "host swap when the server is remote, such as 2G or 2048 (MB)")
	verbose := fs.Bool("verbose", false, "add the inventory lists of performance_schema and sys (top users, hosts, statements, files, waits)")
	schemaLimit := fs.Int("schema-limit", 0, "read at most this many tables in the schema checks. 0 = no limit")
	format := fs.String("format", "terminal", "output format: terminal (alias text), json, csv, or markdown (alias md)")
	osInspect := fs.Bool("os-inspect", false, "collect OS-level facts (Linux only). Run it on the database host")
	colorMode := fs.String("color", "auto", "ANSI color in terminal output: auto (only on a terminal), always, or never")
	noColor := fs.Bool("no-color", false, "same as -color never")
	showVersion := fs.Bool("version", false, "print the tool version and exit")
	minLevel := fs.String("min-level", "ok", "show only advice at or above this severity (ok/info/todo/warn/bad/unknown). The summary always counts all advice")
	sortBy := fs.String("sort", "auto", "advice order: auto (severity on a terminal, section elsewhere), section, or severity")
	only := fs.String("only", "", "run only these checks (comma-separated names, see -list-checks)")
	skip := fs.String("skip", "", "do not run these checks (comma-separated names, see -list-checks)")
	ignore := fs.String("ignore", "", "drop findings by ID (comma-separated, * allowed, see -list-rules). Ignored findings do not count in the summary or the grade")
	failOn := fs.String("fail-on", "bad", "exit with code 1 when a finding is at this level or worse: none, info, todo, warn, or bad")
	timeout := fs.Duration("timeout", 30*time.Second, "time limit for each query. 0 turns the limit off")
	showIDs := fs.Bool("ids", false, "show each finding's ID in terminal output, for -ignore")
	diff := fs.Bool("diff", false, "compare two JSON reports: mytuner -diff old.json new.json")
	listChecks := fs.Bool("list-checks", false, "print the check names and exit")
	listRules := fs.Bool("list-rules", false, "print the finding IDs that -ignore accepts and exit")

	fs.Usage = func() {
		fmt.Fprintf(stderr, "mytuner %s: tuning advice for MySQL, MariaDB and Percona Server.\nby Kosken, https://kosken.ai\n\nUsage: mytuner [flags]\n       mytuner -diff old.json new.json\n\nFlags:\n", ver)
		fs.PrintDefaults()
	}
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}

	if *showVersion {
		fmt.Fprintln(stdout, describeVersion(ver, info))
		return 0
	}
	if *listChecks {
		fmt.Fprintln(stdout, strings.Join(checks.Default().Names(), "\n"))
		return 0
	}
	if *listRules {
		fmt.Fprintln(stdout, strings.Join(checks.RuleIDs(), "\n"))
		return 0
	}

	// Validate flags before connecting so a typo fails fast.
	min, err := mytuner.ParseLevel(*minLevel)
	if err != nil {
		fmt.Fprintf(stderr, "mytuner: -min-level: %v\n", err)
		return 2
	}
	failMin, failEnabled, err := mytuner.ParseFailOn(*failOn)
	if err != nil {
		fmt.Fprintf(stderr, "mytuner: -fail-on: %v\n", err)
		return 2
	}
	switch *sortBy {
	case "auto", "section", "severity":
	default:
		fmt.Fprintf(stderr, "mytuner: -sort: invalid value %q (use auto, section or severity)\n", *sortBy)
		return 2
	}
	if *noColor {
		*colorMode = "never"
	}
	switch *colorMode {
	case "auto", "always", "never":
	default:
		fmt.Fprintf(stderr, "mytuner: -color: invalid value %q (use auto, always or never)\n", *colorMode)
		return 2
	}
	if *timeout < 0 {
		fmt.Fprintln(stderr, "mytuner: -timeout: must not be negative")
		return 2
	}

	outFormat := strings.ToLower(*format)
	switch outFormat {
	case "text":
		outFormat = "terminal"
	case "md":
		outFormat = "markdown"
	case "terminal", "json", "csv", "markdown":
	default:
		fmt.Fprintf(stderr, "mytuner: -format: invalid value %q (use terminal, json, csv, or markdown)\n", *format)
		return 2
	}

	color := false
	switch *colorMode {
	case "always":
		color = true
	case "auto":
		// ColorEnabled needs an *os.File, so other writers (tests) get no color.
		if f, ok := stdout.(*os.File); ok {
			color = report.ColorEnabled(f)
		}
	}

	if *diff {
		return runDiff(positional, outFormat, color, failMin, failEnabled, stdout, stderr)
	}
	if len(positional) > 0 {
		fmt.Fprintf(stderr, "mytuner: unexpected argument %q\n", positional[0])
		return 2
	}

	mem, err := parseMem(*forceMem)
	if err != nil {
		fmt.Fprintf(stderr, "mytuner: -forcemem: %v\n", err)
		return 2
	}
	swap, err := parseMem(*forceSwap)
	if err != nil {
		fmt.Fprintf(stderr, "mytuner: -forceswap: %v\n", err)
		return 2
	}

	statementTimeout := *timeout
	if statementTimeout == 0 {
		statementTimeout = -1
	}
	ctx := context.Background()
	rep, err := tuner.Analyze(ctx, mytuner.Options{
		DSN:              *dsn,
		Host:             *host,
		Port:             *port,
		Socket:           *socket,
		User:             *user,
		DefaultsFile:     *defaultsFile,
		OSInspect:        *osInspect,
		Container:        *container,
		DockerSocket:     *dockerSocket,
		ContainerAuth:    *containerAuth,
		ForceMem:         mem,
		ForceSwap:        swap,
		SchemaLimit:      *schemaLimit,
		Verbose:          *verbose,
		Only:             splitList(*only),
		Skip:             splitList(*skip),
		Ignore:           splitList(*ignore),
		StatementTimeout: statementTimeout,
	})
	if err != nil {
		fmt.Fprintf(stderr, "mytuner: %v\n", err)
		return 2
	}

	// The exit code comes from the full advice set, before display filtering.
	exit := 0
	if failEnabled {
		exit = rep.ExitCodeAt(failMin)
	}

	severity := *sortBy == "severity" || (*sortBy == "auto" && outFormat == "terminal")
	if severity {
		rep.Advice = mytuner.SortBySeverity(rep.Advice)
	}
	rep.Advice = mytuner.FilterByMinLevel(rep.Advice, min)

	switch outFormat {
	case "json":
		if err := report.WriteJSON(stdout, rep); err != nil {
			fmt.Fprintf(stderr, "mytuner: write JSON: %v\n", err)
			return 2
		}
	case "csv":
		if err := report.WriteCSV(stdout, rep); err != nil {
			fmt.Fprintf(stderr, "mytuner: write CSV: %v\n", err)
			return 2
		}
	case "markdown":
		if err := report.WriteMarkdownVersion(stdout, rep, ver); err != nil {
			fmt.Fprintf(stderr, "mytuner: write Markdown: %v\n", err)
			return 2
		}
	default: // terminal
		if err := report.WriteTerminalOptions(stdout, rep, report.TerminalOptions{Color: color, SeveritySort: severity, Version: ver, ShowIDs: *showIDs}); err != nil {
			fmt.Fprintf(stderr, "mytuner: write terminal: %v\n", err)
			return 2
		}
	}

	return exit
}

// parseInterspersed parses flags that may come after positional arguments, as in
// "mytuner -diff old.json new.json -no-color". The flag package stops at the
// first positional argument, so it parses again after taking each one.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

// splitList splits a comma-separated flag value, trimming spaces and dropping empty items.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// runDiff compares two JSON reports. It exits 1 when the new report has a finding
// that is new or worse at failMin or above.
func runDiff(paths []string, format string, color bool, failMin mytuner.Level, failEnabled bool, stdout, stderr io.Writer) int {
	if len(paths) != 2 {
		fmt.Fprintln(stderr, "mytuner: -diff needs two files: mytuner -diff old.json new.json")
		return 2
	}
	if format != "terminal" && format != "json" {
		fmt.Fprintf(stderr, "mytuner: -diff supports -format terminal and json, not %s\n", format)
		return 2
	}
	var reports [2]mytuner.Report
	for i, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			fmt.Fprintf(stderr, "mytuner: %v\n", err)
			return 2
		}
		if err := json.Unmarshal(b, &reports[i]); err != nil {
			fmt.Fprintf(stderr, "mytuner: %s is not a mytuner JSON report: %v\n", p, err)
			return 2
		}
	}
	d := mytuner.Compare(&reports[0], &reports[1])
	var err error
	if format == "json" {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(d)
	} else {
		err = report.WriteDiff(stdout, d, color)
	}
	if err != nil {
		fmt.Fprintf(stderr, "mytuner: write diff: %v\n", err)
		return 2
	}
	if failEnabled && d.Regressed(failMin) {
		return 1
	}
	return 0
}

// parseMem reads 16G, 512M, 1T or a plain number of megabytes, as --forcemem of MySQLTuner.
func parseMem(s string) (uint64, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	if s == "" {
		return 0, nil
	}
	mult := uint64(1 << 20)
	switch {
	case strings.HasSuffix(s, "T"):
		mult, s = 1<<40, strings.TrimSuffix(s, "T")
	case strings.HasSuffix(s, "G"):
		mult, s = 1<<30, strings.TrimSuffix(s, "G")
	case strings.HasSuffix(s, "M"):
		s = strings.TrimSuffix(s, "M")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return 0, fmt.Errorf("invalid size %q (use 16G, 512M or megabytes)", s)
	}
	return uint64(f * float64(mult)), nil
}
