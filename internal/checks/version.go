package checks

// Ported from validate_mysql_version and check_architecture of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// Supported release cycles, from the generated list in MySQLTuner-perl 2.9.4
// (build/ci_matrix.json, which follows endoflife.date).
var (
	supportedLTS       = [][2]int{{8, 0}, {8, 4}, {9, 7}, {10, 11}, {11, 4}, {11, 8}, {12, 3}}
	supportedShortTerm = [][2]int{{13, 0}, {26, 10}}
)

const docEOLMySQL = "https://endoflife.date/mysql"
const docEOLMariaDB = "https://endoflife.date/mariadb"

// VersionCheck says whether the release still gets fixes, and whether the server
// binary is 64-bit.
type VersionCheck struct{}

func init() { register(VersionCheck{}) }

func (VersionCheck) Name() string { return "version" }

func (VersionCheck) Run(_ context.Context, p *Probe) []mytuner.Advice {
	const section = "Version"
	var out []mytuner.Advice
	in := func(list [][2]int) bool {
		for _, c := range list {
			if p.Ver.Major == c[0] && p.Ver.Minor == c[1] {
				return true
			}
		}
		return false
	}
	doc := docEOLMySQL
	if p.MariaDB() {
		doc = docEOLMariaDB
	}
	ver := fmt.Sprintf("%d.%d.%d", p.Ver.Major, p.Ver.Minor, p.Ver.Patch)
	switch {
	case in(supportedLTS):
		out = append(out, mytuner.Advice{ID: "version.supported-lts", Level: mytuner.OK, Section: section,
			Title:   "Supported release",
			Message: fmt.Sprintf("%s %s is a supported long-term release.", p.Ver.Product(), ver), DocRef: doc})
	case in(supportedShortTerm):
		out = append(out, mytuner.Advice{ID: "version.supported-short-term", Level: mytuner.OK, Section: section,
			Title:   "Supported release",
			Message: fmt.Sprintf("%s %s is a supported short-term release.", p.Ver.Product(), ver), DocRef: doc})
	default:
		out = append(out, mytuner.Advice{ID: "version.end-of-life", Level: mytuner.Bad, Section: section,
			Title:   "Release out of support",
			Message: fmt.Sprintf("%s %s no longer receives security fixes.", p.Ver.Product(), ver),
			Detail:  "Upgrade to a supported release as soon as possible.", DocRef: doc})
	}

	// The server reports the machine it was built for, so this works on a remote server too.
	if m := strings.ToLower(p.V("version_compile_machine")); m != "" {
		if strings.Contains(m, "64") || m == "s390x" || m == "amd64" {
			out = append(out, mytuner.Advice{ID: "version.arch-64bit", Level: mytuner.OK, Section: section,
				Title: "64-bit server", Message: fmt.Sprintf("The server binary is built for %s.", m)})
		} else if p.MemoryKnown && p.PhysicalMemory > 2147483648 {
			out = append(out, mytuner.Advice{ID: "version.arch-32bit-large-ram", Level: mytuner.Warn, Section: section,
				Title:   "32-bit server on a host with more than 2 GB of RAM",
				Message: fmt.Sprintf("The server binary is built for %s and cannot use all of the %s of RAM.", m, hrBytes(p.PhysicalMemory)),
				Detail:  "Move to a 64-bit build of the server."})
		} else {
			out = append(out, mytuner.Advice{ID: "version.arch-32bit", Level: mytuner.Info, Section: section,
				Title: "32-bit server", Message: fmt.Sprintf("The server binary is built for %s.", m)})
		}
	}
	return out
}
