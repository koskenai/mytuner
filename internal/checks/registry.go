package checks

import (
	"fmt"
	"sort"
	"strings"
)

// registered holds every check by name. Each check file registers its checks in init.
var registered = map[string]Check{}

func register(cs ...Check) {
	for _, c := range cs {
		if _, dup := registered[c.Name()]; dup {
			panic("mytuner: check registered twice: " + c.Name())
		}
		registered[c.Name()] = c
	}
}

// order is the report order. It follows the sections of the Perl MySQLTuner.
var order = []string{
	"version", "engines", "system", "logs",
	"databases", "tables", "table_structures", "indexes", "schema_objects", "naming", "foreign_keys", "modeling",
	"security", "ssl", "plugins",
	"stats", "pfs", "pfs_stages", "threadpool", "myisam", "innodb", "innodb_ahi", "table_definition_cache", "deprecated",
	"query_cache", "anti_patterns", "aria", "tokudb", "xtradb",
	"galera", "replication", "workload",
}

// Default returns every registered check in report order. A registered check that
// order does not list comes last, sorted by name.
func Default() Registry {
	var out Registry
	seen := map[string]bool{}
	for _, n := range order {
		if c, ok := registered[n]; ok {
			out = append(out, c)
			seen[n] = true
		}
	}
	var rest []string
	for n := range registered {
		if !seen[n] {
			rest = append(rest, n)
		}
	}
	sort.Strings(rest)
	for _, n := range rest {
		out = append(out, registered[n])
	}
	return out
}

// Names returns the check names in report order.
func (r Registry) Names() []string {
	out := make([]string, 0, len(r))
	for _, c := range r {
		out = append(out, c.Name())
	}
	return out
}

// Select keeps the checks named in only (all of them when only is empty) and
// drops the ones named in skip. A name that no check has is an error, so a typo
// does not silently turn a check off.
func (r Registry) Select(only, skip []string) (Registry, error) {
	known := make(map[string]bool, len(r))
	for _, c := range r {
		known[c.Name()] = true
	}
	for _, n := range append(append([]string{}, only...), skip...) {
		if !known[n] {
			return nil, fmt.Errorf("unknown check %q (known: %s)", n, strings.Join(r.Names(), ", "))
		}
	}
	return r.Filter(only, skip), nil
}

// Filter is Select without the name check. Use it on a registry that holds only
// some of the checks, such as ClusterWide, after Select has checked the names
// against the full registry.
func (r Registry) Filter(only, skip []string) Registry {
	has := func(list []string, n string) bool {
		for _, x := range list {
			if x == n {
				return true
			}
		}
		return false
	}
	var out Registry
	for _, c := range r {
		if (len(only) == 0 || has(only, c.Name())) && !has(skip, c.Name()) {
			out = append(out, c)
		}
	}
	return out
}
