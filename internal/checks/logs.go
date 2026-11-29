package checks

// Ported from log_file_recommendations and get_log_file_real_path of MySQLTuner-perl.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// LogsCheck reads the error log (performance_schema.error_log, or the file when the server
// runs on this host) and counts warnings, errors, starts, shutdowns and known fault patterns.
type LogsCheck struct{}

func init() { register(LogsCheck{}) }

func (LogsCheck) Name() string { return "logs" }

const (
	logsSection = "Error log"
	// logsMaxLines is $maxlines of the Perl MySQLTuner: the number of log lines read.
	logsMaxLines = 30000
	// logsMaxLineLen is the longest error log line that the checks read. A longer line is cut.
	logsMaxLineLen = 64 * 1024
	// logsSyslogTail bounds the part of a syslog file read to find the server lines.
	// perl: Perl greps the whole syslog file; here only its last 16 MB are read.
	logsSyslogTail = 16 << 20
)

func (LogsCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const s = logsSection
	var out []mytuner.Advice
	add := func(a mytuner.Advice) { a.Section = s; out = append(out, a) }

	hasPFS := false
	if !p.VHas("performance_schema") || p.V("performance_schema") == "ON" {
		if v, err := p.One(ctx, "SELECT 1 FROM information_schema.tables WHERE table_schema='performance_schema' AND table_name='error_log' LIMIT 1"); err == nil && v != "" {
			hasPFS = true
		}
	}
	if !p.Local && !hasPFS {
		add(mytuner.Advice{ID: "logs.not-read", Level: mytuner.Info, Title: "Error log not read",
			Message: "The server is not on this host and has no performance_schema.error_log table, so mytuner did not read the error log.",
			Detail:  "Run mytuner on the database host with -os-inspect to read the error log file."})
		return out
	}
	logPath := p.V("log_error")
	if h := p.Host; h != nil && h.Container != "" && !hasPFS && (logPath == "" || logPath == "stderr") {
		add(mytuner.Advice{ID: "logs.container-output", Level: mytuner.Info, Title: "Error log in the container output",
			Message: fmt.Sprintf("log_error is not a file, so the server writes the error log to the output of container %s.", h.Container),
			Detail:  "Read it with docker logs " + h.Container + ".", DocRef: p.docVar("log_error")})
		return out
	}
	if p.Local {
		logPath = logsRealPath(p, logPath)
	}

	// Verbosity.
	if !p.MariaDB() && p.GE(8, 0, 0) {
		if p.VHas("log_error_verbosity") {
			v := p.V("log_error_verbosity")
			if num(v) < 2 {
				add(mytuner.Advice{ID: "logs.error-verbosity-low", Level: mytuner.Warn, Title: "Warnings not logged",
					Message: fmt.Sprintf("log_error_verbosity is %s, below 2, so warnings do not reach the error log.", v),
					Detail:  "Set log_error_verbosity = 2 or 3 to capture warning events in the error log.", DocRef: p.docVar("log_error_verbosity")})
			} else {
				add(mytuner.Advice{ID: "logs.error-verbosity-ok", Level: mytuner.OK, Title: "Error log verbosity",
					Message: fmt.Sprintf("log_error_verbosity is %s.", v), DocRef: p.docVar("log_error_verbosity")})
			}
		}
	} else if p.VHas("log_warnings") {
		v := p.V("log_warnings")
		if num(v) < 2 {
			add(mytuner.Advice{ID: "logs.log-warnings-low", Level: mytuner.Warn, Title: "Warnings not logged",
				Message: fmt.Sprintf("log_warnings is %s, below 2, so some warnings do not reach the error log.", v),
				Detail:  "Set log_warnings = 2 or higher to capture warnings in the error log.", DocRef: p.docVar("log_warnings")})
		} else {
			add(mytuner.Advice{ID: "logs.log-warnings-ok", Level: mytuner.OK, Title: "Error log warnings",
				Message: fmt.Sprintf("log_warnings is %s.", v), DocRef: p.docVar("log_warnings")})
		}
	}

	var lines []string
	switch {
	case hasPFS:
		logPath = "performance_schema.error_log"
		cnt, _ := p.One(ctx, "SELECT COUNT(*) FROM performance_schema.error_log")
		r, err := p.Lines(ctx, "SELECT line FROM (SELECT LOGGED, CONCAT('[', PRIO, '] ', DATA) AS line FROM performance_schema.error_log ORDER BY LOGGED DESC LIMIT "+strconv.Itoa(logsMaxLines)+") pfs_err ORDER BY LOGGED ASC")
		if err != nil {
			return append(out, queryFailed("logs.pfs-error-log-query-failed", s, "performance_schema.error_log", err))
		}
		add(mytuner.Advice{ID: "logs.pfs-error-log", Level: mytuner.OK, Title: "Error log table",
			Message: fmt.Sprintf("performance_schema.error_log holds %s entries. mytuner read the last %d.", dash(cnt), min(len(r), logsMaxLines))})
		lines = r
	case logPath == "stderr":
		add(mytuner.Advice{ID: "logs.stderr", Level: mytuner.Warn, Title: "Error log on stderr",
			Message: "log_error is stderr, which mytuner cannot read.",
			Detail:  "Set log_error to a file, or read the log of the service manager or container.", DocRef: p.docVar("log_error")})
		return out
	case logsIsFile(p, logPath):
		var a []mytuner.Advice
		var ok bool
		lines, a, ok = logsReadFile(p, logPath)
		out = append(out, a...)
		if !ok {
			return out
		}
	default:
		add(mytuner.Advice{ID: "logs.file-missing", Level: mytuner.Warn, Title: "Error log not found",
			Message: fmt.Sprintf("The error log %s does not exist.", dash(logPath)), DocRef: p.docVar("log_error")})
		return out
	}
	return append(out, logsScan(p, logPath, lines)...)
}

func logsIsFile(p *Probe, path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(p.Path(path))
	return err == nil && fi.Mode().IsRegular()
}

// logsRealPath is get_log_file_real_path without the systemd journal (which needs
// journalctl) and without the container logs (which need docker or podman).
func logsRealPath(p *Probe, file string) string {
	host, datadir := p.V("hostname"), p.V("datadir")
	// perl: Perl tests a relative log_error such as ./host.err against its own working
	// directory; the server writes it in the data directory, so it is resolved there.
	if file != "" && file != "stderr" && !filepath.IsAbs(file) && datadir != "" {
		if f := filepath.Join(datadir, file); logsIsFile(p, f) {
			return f
		}
	}
	cands := []string{file, host + ".log", host + ".err"}
	if datadir != "" {
		cands = append(cands, filepath.Join(datadir, host+".err"), filepath.Join(datadir, host+".log"), filepath.Join(datadir, "mysql_error.log"))
	}
	cands = append(cands, "/var/log/mysql.log", "/var/log/mysqld.log",
		"/var/log/mysql/"+host+".err", "/var/log/mysql/"+host+".log", "/var/log/mysql/mysql_error.log")
	for _, c := range cands {
		if logsIsFile(p, c) {
			return c
		}
	}
	for _, c := range []string{"/var/log/syslog", "/var/log/messages"} {
		if f, err := os.Open(p.Path(c)); err == nil {
			f.Close()
			if logsIsFile(p, c) {
				return c
			}
		}
	}
	return file
}

var logsServerLine = regexp.MustCompile(`(?i)mysqld|mariadb`)

// logsReadFile opens the error log file and returns its last lines. ok is false when the
// Perl stops after the file checks.
func logsReadFile(p *Probe, path string) (lines []string, out []mytuner.Advice, ok bool) {
	const s = logsSection
	add := func(a mytuner.Advice) { a.Section = s; out = append(out, a) }
	fi, err := os.Stat(p.Path(path))
	if err != nil {
		add(mytuner.Advice{ID: "logs.file-missing", Level: mytuner.Warn, Title: "Error log not found",
			Message: fmt.Sprintf("The error log %s does not exist.", path), DocRef: p.docVar("log_error")})
		return nil, out, false
	}
	size := fi.Size()
	syslog := path == "/var/log/syslog" || path == "/var/log/messages"
	tail := int64(logsMaxLines * 80)
	sizeNote := ""
	if !syslog {
		if size == 0 {
			add(mytuner.Advice{ID: "logs.file-empty", Level: mytuner.Info, Title: "Error log empty",
				Message: fmt.Sprintf("The error log %s is empty. A log rotation probably emptied it.", path)})
			return nil, out, false
		}
		if size < 32*1024*1024 {
			sizeNote = ", is smaller than 32 MB"
		} else {
			add(mytuner.Advice{ID: "logs.file-over-32mb", Level: mytuner.Warn, Title: "Large error log",
				Message: fmt.Sprintf("The error log %s is %s, bigger than 32 MB.", path, hrBytesRnd(float64(size))),
				Detail:  "Find the cause of the growth, or rotate the log with a tool such as logrotate."})
		}
	} else {
		tail = logsSyslogTail
	}
	f, err := os.Open(p.Path(path))
	if err != nil {
		add(mytuner.Advice{ID: "logs.file-unreadable", Level: mytuner.Warn, Title: "Error log not readable",
			Message: fmt.Sprintf("The error log %s is not readable: %v.", path, err)})
		return nil, out, false
	}
	defer f.Close()
	seeked := false
	if size > tail {
		if _, err := f.Seek(-tail, io.SeekEnd); err == nil {
			seeked = true
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, tail))
	if err != nil {
		add(mytuner.Advice{ID: "logs.file-unreadable", Level: mytuner.Warn, Title: "Error log not readable",
			Message: fmt.Sprintf("The error log %s is not readable: %v.", path, err)})
		return nil, out, false
	}
	if seeked {
		// Drop the line fragment before the first newline.
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		} else {
			data = nil
		}
	}
	// The data is in memory, so splitting cannot fail. A line longer than logsMaxLineLen
	// is cut at that length.
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		raw = bytes.TrimSuffix(raw, []byte{'\r'})
		if len(raw) > logsMaxLineLen {
			raw = raw[:logsMaxLineLen]
		}
		l := string(raw)
		if syslog && !logsServerLine.MatchString(l) {
			continue
		}
		lines = append(lines, l)
	}
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	if syslog && len(lines) > logsMaxLines {
		lines = lines[len(lines)-logsMaxLines:]
	}
	kind := ""
	if syslog {
		kind = " (syslog)"
	}
	add(mytuner.Advice{ID: "logs.file-readable", Level: mytuner.OK, Title: "Error log readable",
		Message: fmt.Sprintf("The error log %s%s is %s%s and is readable.", path, kind, hrBytesRnd(float64(size)), sizeNote)})
	return lines, out, true
}

var (
	logsSkipLine   = regexp.MustCompile(`Using a password on the command line interface can be insecure|boolean value 'DISABLED' wasn't recognized`)
	logsError      = regexp.MustCompile(`(?i)\[error\]`)
	logsWarning    = regexp.MustCompile(`(?i)\[warning\]`)
	logsInnoDB     = regexp.MustCompile(`(?i)Innodb`)
	logsOOM        = regexp.MustCompile(`(?i)(out of memory|OOM-killer|killed process|mysqld killed)`)
	logsSemaphore  = regexp.MustCompile(`(?i)(semaphore wait|long semaphore wait)`)
	logsOpenFiles  = regexp.MustCompile(`(?i)(too many open files|Error in accept: Too many open files)`)
	logsCorruption = regexp.MustCompile(`(?i)(is marked as crashed|checksum mismatch|corrupted page|Page checksum)`)
	logsLoadAvg    = regexp.MustCompile(`^([\d.]+)\s+([\d.]+)\s+([\d.]+)`)
)

// logsLast returns the last 10 items, newest first, numbered.
func logsLast(items []string) string {
	n := min(len(items), 10)
	parts := make([]string, 0, n)
	for i := 0; i < n; i++ {
		parts = append(parts, fmt.Sprintf("%d) %s", i+1, strings.TrimSpace(items[len(items)-1-i])))
	}
	return strings.Join(parts, " ")
}

// logsScan is the loop of log_file_recommendations over the log lines and its findings.
func logsScan(p *Probe, src string, lines []string) []mytuner.Advice {
	const s = logsSection
	var out []mytuner.Advice
	add := func(a mytuner.Advice) { a.Section = s; out = append(out, a) }
	var nWarn, nErr, oom, sem, files, corrupt int
	var starts, shutdowns []string
	for _, l := range lines {
		l = strings.TrimRight(l, "\r\n")
		if logsSkipLine.MatchString(l) {
			continue
		}
		if logsError.MatchString(l) {
			nErr++
		}
		if logsWarning.MatchString(l) {
			nWarn++
		}
		if strings.Contains(l, "Shutdown complete") && !logsInnoDB.MatchString(l) {
			shutdowns = append(shutdowns, l)
		}
		if strings.Contains(l, "ready for connections") {
			starts = append(starts, l)
		}
		if logsOOM.MatchString(l) {
			oom++
		}
		if logsSemaphore.MatchString(l) {
			sem++
		}
		if logsOpenFiles.MatchString(l) {
			files++
		}
		if logsCorruption.MatchString(l) {
			corrupt++
		}
	}

	if nWarn > 0 {
		add(mytuner.Advice{ID: "logs.warnings", Level: mytuner.Warn, Title: "Warnings in the error log",
			Message: fmt.Sprintf("%s contains %d warning(s).", src, nWarn), Detail: fmt.Sprintf("Check the warning lines in %s.", src)})
	} else {
		add(mytuner.Advice{ID: "logs.no-warnings", Level: mytuner.OK, Title: "No warnings in the error log",
			Message: fmt.Sprintf("%s contains no warning.", src)})
	}
	if nErr > 0 {
		add(mytuner.Advice{ID: "logs.errors", Level: mytuner.Warn, Title: "Errors in the error log",
			Message: fmt.Sprintf("%s contains %d error(s).", src, nErr), Detail: fmt.Sprintf("Check the error lines in %s.", src)})
	} else {
		add(mytuner.Advice{ID: "logs.no-errors", Level: mytuner.OK, Title: "No errors in the error log",
			Message: fmt.Sprintf("%s contains no error.", src)})
	}
	if oom > 0 {
		add(mytuner.Advice{ID: "logs.out-of-memory", Level: mytuner.Bad, Title: "Out of memory in the error log",
			Message: fmt.Sprintf("The error log contains %d out-of-memory (OOM) line(s).", oom),
			Detail:  "Check the memory limit of the server. Consider a smaller innodb_buffer_pool_size to prevent OOM kills."})
	}
	if sem > 0 {
		add(mytuner.Advice{ID: "logs.semaphore-waits", Level: mytuner.Warn, Title: "Long semaphore waits",
			Message: fmt.Sprintf("The error log shows InnoDB long semaphore waits %d time(s).", sem),
			Detail:  "Check the storage I/O capacity and system-level contention."})
	}
	if files > 0 {
		add(mytuner.Advice{ID: "logs.too-many-open-files", Level: mytuner.Warn, Title: "Too many open files",
			Message: fmt.Sprintf("The error log shows 'Too many open files' %d time(s).", files),
			Detail:  "Increase open_files_limit or the OS limit for file descriptors (nofile).", DocRef: p.docVar("open_files_limit")})
	}
	if corrupt > 0 {
		add(mytuner.Advice{ID: "logs.corruption", Level: mytuner.Bad, Title: "Corruption in the error log",
			Message: fmt.Sprintf("The error log shows corruption patterns %d time(s).", corrupt),
			Detail:  "Run CHECK TABLE and REPAIR TABLE, or restore from a backup."})
	}

	// Correlation with load and lock waits. The load average is read only on this host.
	if sem > 0 || oom > 0 {
		var load []string
		if p.Local {
			if b, err := os.ReadFile("/proc/loadavg"); err == nil {
				if m := logsLoadAvg.FindStringSubmatch(string(b)); m != nil {
					load = m[1:]
				}
			}
		}
		highLoad := len(load) > 0 && num(load[0]) > float64(runtime.NumCPU())
		highLocks := p.SN("Innodb_row_lock_waits") > 10 || p.SN("Table_locks_waited") > 10
		if highLoad || highLocks {
			lo := "normal"
			if highLoad {
				lo = "high"
			}
			lk := "normal"
			if highLocks {
				lk = fmt.Sprintf("high (Innodb_row_lock_waits=%s)", dash(p.S("Innodb_row_lock_waits")))
			}
			add(mytuner.Advice{ID: "logs.pressure-correlation", Level: mytuner.Info, Title: "Log faults under pressure",
				Message: "The semaphore or OOM lines in the error log occur together with pressure on the system.",
				Detail:  fmt.Sprintf("System load: %s (%s). Lock contention: %s.", lo, dash(strings.Join(load, " ")), lk)})
		}
	}

	st := mytuner.Advice{ID: "logs.starts", Level: mytuner.Info, Title: "Server starts",
		Message: fmt.Sprintf("%[2]s shows %[1]d start(s).", len(starts), src)}
	if len(starts) > 0 {
		st.Detail = "Newest first: " + logsLast(starts)
	}
	add(st)
	sd := mytuner.Advice{ID: "logs.shutdowns", Level: mytuner.Info, Title: "Server shutdowns",
		Message: fmt.Sprintf("%[2]s shows %[1]d shutdown(s).", len(shutdowns), src)}
	if len(shutdowns) > 0 {
		sd.Detail = "Newest first: " + logsLast(shutdowns)
	}
	add(sd)
	return out
}
