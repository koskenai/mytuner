package mytuner

import "time"

// Options configures an Analyze run.
type Options struct {
	// DSN is a Go MySQL driver DSN, such as user:pass@tcp(db:3306)/ or user@unix(/run/mysqld/mysqld.sock)/.
	// When empty, the connection comes from Host, Port, Socket, User and the defaults file.
	DSN    string
	Host   string
	Port   int
	Socket string
	User   string
	// DefaultsFile is a my.cnf style file. Its [client] (and [mytuner]) sections give
	// user, password, host, port and socket. Empty reads ~/.my.cnf when it exists.
	DefaultsFile string
	// OSInspect collects OS facts (Linux only). Use it only on the database host.
	OSInspect bool
	// Container names a Docker container that runs the server. mytuner reads the container from
	// the Docker API on DockerSocket (default /var/run/docker.sock) and connects to the Unix
	// socket of the server inside the container.
	Container    string
	DockerSocket string
	// ContainerAuth connects as root with the root password of the container: the variable
	// MARIADB_ROOT_PASSWORD or MYSQL_ROOT_PASSWORD, or the file of its _FILE form. The password
	// stays in memory. It is not in the report.
	ContainerAuth bool
	// ForceMem and ForceSwap give the host RAM and swap in bytes when the server is remote.
	ForceMem  uint64
	ForceSwap uint64
	Now       time.Time // clock for the version check. Zero means time.Now()
	// Skip lists check names to leave out. Only, when set, lists the only checks to run.
	Skip []string
	Only []string
	// Ignore drops findings whose ID matches. A pattern may end in * (security.*).
	// Ignored findings count in Report.Ignored, not in the summary or the grade.
	Ignore []string
	// StatementTimeout limits each query. Zero means 30 seconds. A negative value turns the limit off.
	StatementTimeout time.Duration
	// SchemaLimit caps the tables, columns and indexes read by the schema checks on large servers.
	// Zero means no cap.
	SchemaLimit int
	// Verbose adds the inventory lists of performance_schema and sys (the top-N blocks).
	Verbose bool
}

// Report is the result of analyzing a server.
type Report struct {
	ServerVersion string         `json:"server_version"`
	Advice        []Advice       `json:"advice"`
	Summary       map[string]int `json:"summary"` // level name -> count
	GradeLetter   string         `json:"grade"`
	// Score is the MySQLTuner health score, 0 to 100, and Health its parts
	// (perf_bp, perf_temp, perf_thread, perf_conn, sec_total, res_lag, res_logs, res_meta).
	// The grade comes from the score when it is set.
	Score  int            `json:"score,omitempty"`
	Health map[string]int `json:"health,omitempty"` // letter grade A to F (see computeGrade). Read it with Grade()
	// Topology and Flavor describe the analyzed server. Both are best-effort and may be nil.
	Topology *Topology `json:"topology,omitempty"`
	Flavor   *Flavor   `json:"flavor,omitempty"`
	// Host is the server process on this host and its memory budget. It is set when OS
	// inspection is on and mytuner finds the server process.
	Host *Host `json:"host,omitempty"`
	// Sizes is the size of each user database and the largest tables.
	Sizes *Sizes `json:"sizes,omitempty"`
	// Ignored counts the findings dropped by Options.Ignore.
	Ignored int `json:"ignored,omitempty"`
	// Settings holds each server variable that the checks read, by name. A program can read the
	// current value of a variable here when no finding has a change for it.
	Settings map[string]Setting `json:"settings,omitempty"`
}

// Setting is the current state of one server variable.
type Setting struct {
	// Value is the value as SHOW GLOBAL VARIABLES prints it, for example "134217728".
	Value string `json:"value"`
	// Source is performance_schema.variables_info.VARIABLE_SOURCE, for example COMPILED,
	// PERSISTED or COMMAND_LINE. It is empty when that table is not readable.
	Source string `json:"source,omitempty"`
	// Restart is true when only a restart of the server applies a new value (not dynamic).
	Restart bool `json:"restart"`
}

// ExitCode returns 1 if any advice is Bad-level, else 0.
func (r *Report) ExitCode() int {
	for _, a := range r.Advice {
		if a.Level == Bad {
			return 1
		}
	}
	return 0
}

// NewReport builds a Report and computes its summary and grade.
func NewReport(version string, advice []Advice) *Report {
	sum := make(map[string]int)
	for _, a := range advice {
		sum[a.Level.String()]++
	}
	r := &Report{ServerVersion: version, Advice: LinkCauses(advice), Summary: sum}
	r.GradeLetter = r.computeGrade()
	return r
}

// Grade returns the letter grade. It depends only on Summary (see computeGrade).
func (r *Report) Grade() string {
	if r.GradeLetter != "" {
		return r.GradeLetter
	}
	return r.computeGrade()
}

// Penalty weights for the grade formula, subtracted from a score of 100.
// Unknown has a small penalty because it is a coverage gap, not a confirmed problem.
// OK and Todo have no penalty.
const (
	gradePenaltyBad     = 25
	gradePenaltyWarn    = 8
	gradePenaltyInfo    = 2
	gradePenaltyUnknown = 3
)

// Caps on the total Info and Unknown penalties keep Bad and Warn dominant.
const (
	gradeInfoPenaltyCap    = 10
	gradeUnknownPenaltyCap = 9
)

// computeGrade implements the grade formula:
//
//	infoPenalty    = min(2*Info, 10)
//	unknownPenalty = min(3*Unknown, 9)
//	score = 100 - 25*Bad - 8*Warn - infoPenalty - unknownPenalty   (clamped to [0,100])
//
// The score maps to a letter:
//
//	A: score >= 90
//	B: score >= 80
//	C: score >= 70
//	D: score >= 60
//	F: score <  60
//
// One Bad scores 75 (C), so any Bad gives a grade of C or lower. Two Bads score 50 (F).
// With no Bad and few Warn, Info and Unknown findings alone cannot give an F.
func (r *Report) computeGrade() string {
	c := func(l Level) int { return r.Summary[l.String()] }
	infoPenalty := gradePenaltyInfo * c(Info)
	if infoPenalty > gradeInfoPenaltyCap {
		infoPenalty = gradeInfoPenaltyCap
	}
	unknownPenalty := gradePenaltyUnknown * c(Unknown)
	if unknownPenalty > gradeUnknownPenaltyCap {
		unknownPenalty = gradeUnknownPenaltyCap
	}
	score := 100 -
		gradePenaltyBad*c(Bad) -
		gradePenaltyWarn*c(Warn) -
		infoPenalty -
		unknownPenalty
	if score < 0 {
		score = 0
	}
	switch {
	case score >= 90:
		return "A"
	case score >= 80:
		return "B"
	case score >= 70:
		return "C"
	case score >= 60:
		return "D"
	default:
		return "F"
	}
}
