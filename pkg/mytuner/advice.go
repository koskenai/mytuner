// Package mytuner exposes the public tuning-advisor API.
package mytuner

import (
	"encoding/json"
	"fmt"
	"sort"
)

// Level is the severity of an Advice finding.
type Level int

const (
	OK      Level = iota // The setting is within recommended values.
	Info                 // A low-priority suggestion.
	Todo                 // An improvement to schedule.
	Warn                 // A suboptimal configuration.
	Bad                  // A dangerous or high-risk setting.
	Unknown              // A check could not determine a result.
)

func (l Level) String() string {
	switch l {
	case OK:
		return "ok"
	case Info:
		return "info"
	case Todo:
		return "todo"
	case Warn:
		return "warn"
	case Bad:
		return "bad"
	default:
		return "unknown"
	}
}

func (l Level) MarshalJSON() ([]byte, error) {
	return json.Marshal(l.String())
}

func (l *Level) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	switch s {
	case "ok":
		*l = OK
	case "info":
		*l = Info
	case "todo":
		*l = Todo
	case "warn":
		*l = Warn
	case "bad":
		*l = Bad
	case "unknown":
		*l = Unknown
	default:
		return fmt.Errorf("unknown level %q", s)
	}
	return nil
}

// Advice is one finding from one check.
type Advice struct {
	// ID names the condition that produced the finding, as <check>.<condition>.
	// It does not change when the wording or the numbers change, so scripts
	// can match on it. Examples: connection.ssl-disabled, wal.fsync-off.
	ID      string `json:"id"`
	Level   Level  `json:"level"`
	Section string `json:"section"`
	Title   string `json:"title"`
	Message string `json:"message"`
	Detail  string `json:"detail,omitempty"`
	DocRef  string `json:"doc_ref,omitempty"` // PG docs URL for the threshold
	// Database is set only for per-database checks under -all-databases.
	Database string `json:"database,omitempty"`
	// Change is the fix of the finding as data that a program can apply: a variable with its
	// current and suggested value, or a maintenance task. It is nil when the finding has no
	// fix of this kind, and always nil when Cause is set.
	Change *Fix `json:"change,omitempty"`
	// Cause is the ID of another finding of the same report whose change also fixes this one.
	Cause string `json:"cause,omitempty"`
}

// Kinds of Fix.
const (
	FixSetting = "setting"
	FixTask    = "task"
)

// Fix is the change that fixes one finding. It shows as "change" in the JSON report.
//
// A setting change names a server variable. Current and Suggested are values that SET GLOBAL
// and SET PERSIST accept: a size is a number of bytes, for example "3221225472". Restart is
// true when only a restart of the server applies the new value.
//
// A task change names a maintenance task in Recipe and its parameters in Params.
type Fix struct {
	Kind      string            `json:"kind"`
	Setting   string            `json:"setting,omitempty"`
	Current   string            `json:"current,omitempty"`
	Suggested string            `json:"suggested,omitempty"`
	Restart   bool              `json:"restart,omitempty"`
	Recipe    string            `json:"recipe,omitempty"`
	Params    map[string]string `json:"params,omitempty"`
	Reason    string            `json:"reason,omitempty"`
	// Source is performance_schema.variables_info.VARIABLE_SOURCE of the current value, such as
	// COMPILED, GLOBAL, PERSISTED, DYNAMIC or COMMAND_LINE. It is empty when that table is not
	// readable, for example on MariaDB or MySQL 5.7. SET PERSIST does not override a value
	// from the command line at the next restart.
	Source string `json:"source,omitempty"`
}

// causeLinks maps a finding to the finding whose change fixes it too.
var causeLinks = map[string]string{
	"innodb.read-efficiency-low": "innodb.buffer-pool-smaller-than-data",
}

// LinkCauses sets Cause on each finding whose cause finding is in the same list, and removes
// the Change of that finding. Only findings at level todo, warn or bad get a cause. The
// order of the list does not change.
func LinkCauses(advice []Advice) []Advice {
	present := map[string]bool{}
	for _, a := range advice {
		if a.Level == Warn || a.Level == Bad || a.Level == Todo {
			present[a.ID] = true
		}
	}
	for i := range advice {
		a := &advice[i]
		if a.Level != Warn && a.Level != Bad && a.Level != Todo {
			continue
		}
		if c, ok := causeLinks[a.ID]; ok && present[c] {
			a.Cause = c
			a.Change = nil
		}
	}
	return advice
}

// rank maps a Level to its severity for filtering. Unknown ranks above Bad (see WorstLevel).
func rank(l Level) int {
	switch l {
	case OK:
		return 0
	case Info:
		return 1
	case Todo:
		return 2
	case Warn:
		return 3
	case Bad:
		return 4
	case Unknown:
		return 5
	default:
		return 5
	}
}

// WorstLevel returns the highest-severity level present. Unknown ranks above
// Bad so a check that could not finish is not hidden. Report.ExitCode looks only at Bad.
func WorstLevel(a []Advice) Level {
	worst := OK
	for _, x := range a {
		if rank(x.Level) > rank(worst) {
			worst = x.Level
		}
	}
	return worst
}

// ParseLevel converts a lowercase level name to a Level.
func ParseLevel(s string) (Level, error) {
	switch s {
	case "ok":
		return OK, nil
	case "info":
		return Info, nil
	case "todo":
		return Todo, nil
	case "warn":
		return Warn, nil
	case "bad":
		return Bad, nil
	case "unknown":
		return Unknown, nil
	default:
		return OK, fmt.Errorf("invalid level %q (use one of ok/info/todo/warn/bad/unknown)", s)
	}
}

// FilterByMinLevel keeps advice whose rank is at least the rank of min, in input order.
// The ranking is Unknown > Bad > Warn > Todo > Info > OK. With min == OK, nothing is dropped.
func FilterByMinLevel(advice []Advice, min Level) []Advice {
	minRank := rank(min)
	if minRank == 0 {
		return advice
	}
	var out []Advice
	for _, a := range advice {
		if rank(a.Level) >= minRank {
			out = append(out, a)
		}
	}
	return out
}

// SortBySeverity returns a stable copy of advice ordered Bad, Warn, Todo, Info, OK, Unknown.
// Unknown sorts last so undetermined checks do not fill the top of the report.
// This differs from rank(), where Unknown is highest.
func SortBySeverity(advice []Advice) []Advice {
	weight := func(l Level) int {
		switch l {
		case Bad:
			return 0
		case Warn:
			return 1
		case Todo:
			return 2
		case Info:
			return 3
		case OK:
			return 4
		case Unknown:
			return 5
		default:
			return 5
		}
	}
	out := make([]Advice, len(advice))
	copy(out, advice)
	sort.SliceStable(out, func(i, j int) bool {
		return weight(out[i].Level) < weight(out[j].Level)
	})
	return out
}
