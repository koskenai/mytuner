package checks

import (
	"context"
	"github.com/koskenai/mytuner/internal/target"
	"strconv"
	"strings"
	"time"

	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/internal/osinspect"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// Querier runs read-only SQL. *my.Conn implements it; tests use a fake.
type Querier interface {
	Query(ctx context.Context, q string) (*my.Result, error)
	Lines(ctx context.Context, q string) ([]string, error)
	One(ctx context.Context, q string) (string, error)
	KV(ctx context.Context, q string) (map[string]string, error)
}

// Probe is the input of every check. It holds the same data as the hashes of the
// Perl MySQLTuner: Var is %myvar, Stat is %mystat, Repl is %myrepl, Calc is %mycalc.
// Load fills them and applies the same defaults that get_all_vars and calculations apply.
type Probe struct {
	DB  Querier
	Ver my.Version

	Var     map[string]string // SHOW GLOBAL VARIABLES plus the have_* values Load derives
	RealVar map[string]string // SHOW GLOBAL VARIABLES as the server returned them
	seen    map[string]bool   // the variables that the checks read
	Stat    map[string]string // SHOW GLOBAL STATUS
	Repl    map[string]string // the first row of SHOW REPLICA STATUS, with Replica_* names filled from Slave_* names
	// ReplChannels has every replication channel (MySQL) or connection (MariaDB), filled as Repl.
	ReplChannels []map[string]string
	Replicas     map[string]string // SHOW REPLICAS: server id -> the whole row joined by tabs
	Calc         map[string]float64

	OS osinspect.Inspector // never nil: NoopInspector when no OS facts exist
	// Host is the server process and its memory budget, nil when mytuner did not find it.
	Host *mytuner.Host
	// Root is the root of the file system of the server. Path adds it to a path that the
	// server gives, such as the error log.
	Root string
	// PhysicalMemory and SwapMemory are bytes. MemoryKnown is false when the server is
	// remote and -forcemem was not given; checks that size memory then say so.
	PhysicalMemory float64
	SwapMemory     float64
	MemoryKnown    bool
	// Local is true when the server runs on this host (Unix socket or localhost) and
	// OS inspection is on, so checks may read local files such as the error log.
	Local bool
	// LocalOnly is true when skip_networking is ON or bind_address lists loopback addresses only.
	LocalOnly bool

	Flavor   mytuner.Flavor
	Topology mytuner.Topology

	// Verbose adds the inventory lists (the top-N blocks of performance_schema and sys).
	Verbose bool

	// SecRec counts the items that MySQLTuner-perl pushes to @secrec for an advice ID. The
	// health score reads it. The security and ssl checks fill it with secrec.
	SecRec map[string]int

	Now         time.Time // when zero, checks use time.Now()
	SchemaLimit int       // 0 = no cap on the rows the schema checks read
}

// secrec records that the advice id stands for n items of @secrec.
func (p *Probe) secrec(id string, n int) {
	if n <= 0 {
		return
	}
	if p.SecRec == nil {
		p.SecRec = map[string]int{}
	}
	p.SecRec[id] += n
}

func (p *Probe) now() time.Time {
	if p.Now.IsZero() {
		return time.Now()
	}
	return p.Now
}

// Check is a single tuning check. Run must not panic. On failure it returns an
// Unknown-level Advice instead of an error.
type Check interface {
	Name() string
	Run(ctx context.Context, p *Probe) []mytuner.Advice
}

// Registry is an ordered list of checks.
type Registry []Check

// RunAll runs the checks in order. A check that panics yields one Unknown advice.
func (r Registry) RunAll(ctx context.Context, p *Probe) []mytuner.Advice {
	var out []mytuner.Advice
	for _, c := range r {
		out = append(out, runSafe(ctx, c, p)...)
	}
	return out
}

func runSafe(ctx context.Context, c Check, p *Probe) (out []mytuner.Advice) {
	defer func() {
		if e := recover(); e != nil {
			out = append(out, mytuner.Advice{ID: "analysis.check-panicked", Level: mytuner.Unknown, Section: c.Name(),
				Title: "Check stopped", Message: "The " + c.Name() + " check stopped with an internal error. The other checks still ran."})
		}
	}()
	return c.Run(ctx, p)
}

// num reads a value the way Perl does in a numeric context: the leading number
// of the text, or 0. "16777216" is 16777216, "1.5x" is 1.5, "ON" is 0.
func num(s string) float64 {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) {
		ch := s[end]
		if (ch >= '0' && ch <= '9') || ch == '.' || ((ch == '-' || ch == '+') && end == 0) || ((ch == 'e' || ch == 'E') && end > 0) {
			end++
			continue
		}
		break
	}
	for end > 0 {
		if f, err := strconv.ParseFloat(s[:end], 64); err == nil {
			return f
		}
		end--
	}
	return 0
}

// isInt reports whether s is a whole number (is_int of the Perl MySQLTuner).
func isInt(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil
}

// on reports whether a value means enabled: ON, YES, TRUE or 1, case-insensitive.
func on(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "ON", "YES", "TRUE", "1", "FORCE", "FORCE_PLUS_PERMANENT":
		return true
	}
	return false
}

// V returns a variable, or "" when the server does not have it.
func (p *Probe) V(k string) string { p.mark(k); return p.Var[k] }

// VHas reports whether the server has the variable (Perl: defined $myvar{k}).
func (p *Probe) VHas(k string) bool { _, ok := p.VLookup(k); return ok }

// VN returns a variable as a number, 0 when absent or not numeric.
func (p *Probe) VN(k string) float64 { p.mark(k); return num(p.Var[k]) }

// VOn reports whether a variable is ON, YES, TRUE or 1.
func (p *Probe) VOn(k string) bool { p.mark(k); return on(p.Var[k]) }

// VLookup returns a variable and whether the server has it.
func (p *Probe) VLookup(k string) (string, bool) {
	p.mark(k)
	v, ok := p.Var[k]
	return v, ok
}

// VFirst returns the first variable of keys that the server has, with its name.
func (p *Probe) VFirst(keys ...string) (string, string, bool) {
	v, name, ok := replFirst(p.Var, keys...)
	if ok {
		p.mark(name)
	}
	return v, name, ok
}

// mark records that a check read the variable, for the settings of the report.
func (p *Probe) mark(k string) {
	if p.seen == nil {
		p.seen = map[string]bool{}
	}
	p.seen[k] = true
}

// S returns a status counter, or "" when absent.
func (p *Probe) S(k string) string { return p.Stat[k] }

// SHas reports whether the status counter exists.
func (p *Probe) SHas(k string) bool { _, ok := p.Stat[k]; return ok }

// SN returns a status counter as a number.
func (p *Probe) SN(k string) float64 { return num(p.Stat[k]) }

// C returns a calculated value, 0 when absent.
func (p *Probe) C(k string) float64 { return p.Calc[k] }

// CHas reports whether a calculated value exists.
func (p *Probe) CHas(k string) bool { _, ok := p.Calc[k]; return ok }

// MariaDB reports whether the server is MariaDB (is_mariadb).
func (p *Probe) MariaDB() bool { return p.Ver.MariaDB }

// GE is mysql_version_ge.
func (p *Probe) GE(maj, min, patch int) bool { return p.Ver.GE(maj, min, patch) }

// LE is mysql_version_le.
func (p *Probe) LE(maj, min, patch int) bool { return p.Ver.LE(maj, min, patch) }

// Lines runs a query like select_array: rows joined by tabs. On error it returns nil and the error.
func (p *Probe) Lines(ctx context.Context, q string) ([]string, error) { return p.DB.Lines(ctx, q) }

// One runs a query like select_one.
func (p *Probe) One(ctx context.Context, q string) (string, error) { return p.DB.One(ctx, q) }

// Query runs a query and returns the columns and rows.
func (p *Probe) Query(ctx context.Context, q string) (*my.Result, error) { return p.DB.Query(ctx, q) }

// Path returns a path of the server as mytuner sees it: below Root for a server in a container.
func (p *Probe) Path(path string) string {
	return target.Resolve(p.Root, path)
}

// ramName names the memory that PhysicalMemory holds: "RAM", or "the memory budget" when mytuner
// knows the server process and sizes it by its budget.
func (p *Probe) ramName() string {
	if p.Host != nil && p.Host.MemTotal > 0 {
		return "the memory budget"
	}
	return "RAM"
}
