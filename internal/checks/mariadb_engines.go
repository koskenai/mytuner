package checks

// Ported from mariadb_aria, mariadb_tokudb and mariadb_xtradb of MySQLTuner-perl.

import (
	"context"
	"fmt"

	"github.com/soylic/mytuner/pkg/mytuner"
)

// AriaCheck sizes the Aria page cache against the Aria indexes.
type AriaCheck struct{}

// TokuDBCheck says whether TokuDB is on.
type TokuDBCheck struct{}

// XtraDBCheck says whether XtraDB is on.
type XtraDBCheck struct{}

func init() { register(AriaCheck{}, TokuDBCheck{}, XtraDBCheck{}) }

func (AriaCheck) Name() string   { return "aria" }
func (TokuDBCheck) Name() string { return "tokudb" }
func (XtraDBCheck) Name() string { return "xtradb" }

func (AriaCheck) Run(_ context.Context, p *Probe) []mytuner.Advice {
	const section = "Aria"
	if !p.VHas("have_aria") {
		return []mytuner.Advice{{ID: "aria.not-available", Level: mytuner.Info, Section: section, Title: "No Aria",
			Message: "The Aria storage engine is not available."}}
	}
	if p.V("have_aria") != "YES" {
		return []mytuner.Advice{{ID: "aria.disabled", Level: mytuner.Info, Section: section, Title: "Aria off",
			Message: "The Aria storage engine is disabled."}}
	}
	if !p.CHas("total_aria_indexes") {
		return []mytuner.Advice{{ID: "aria.index-size-unknown", Level: mytuner.Todo, Section: section, Title: "Aria index size unknown",
			Message: "The total Aria index size could not be calculated on this server."}}
	}
	var out []mytuner.Advice
	pc, idx, hit := p.VN("aria_pagecache_buffer_size"), p.C("total_aria_indexes"), p.C("pct_aria_keys_from_mem")
	size := fmt.Sprintf("aria_pagecache_buffer_size is %s for %s of Aria indexes.", hrBytes(pc), hrBytes(idx))
	if pc < idx && hit < 95 {
		out = append(out, mytuner.Advice{ID: "aria.pagecache-small", Level: mytuner.Warn, Section: section, Title: "Aria page cache smaller than indexes",
			Message: size, Detail: fmt.Sprintf("Raise aria_pagecache_buffer_size above %s.", hrBytes(idx)), DocRef: p.docVar("aria_pagecache_buffer_size")})
	} else {
		out = append(out, mytuner.Advice{ID: "aria.pagecache-ok", Level: mytuner.OK, Section: section, Title: "Aria page cache size", Message: size})
	}
	if p.SN("Aria_pagecache_read_requests") > 0 {
		m := fmt.Sprintf("Aria page cache hit rate is %.1f%% (%s requests, %s reads from disk).", hit, hrNum(p.SN("Aria_pagecache_read_requests")), hrNum(p.SN("Aria_pagecache_reads")))
		if hit < 95 {
			out = append(out, mytuner.Advice{ID: "aria.hit-rate-low", Level: mytuner.Warn, Section: section, Title: "Low Aria page cache hit rate",
				Message: m, DocRef: p.docVar("aria_pagecache_buffer_size")})
		} else {
			out = append(out, mytuner.Advice{ID: "aria.hit-rate-ok", Level: mytuner.OK, Section: section, Title: "Aria page cache hit rate", Message: m})
		}
	}
	return out
}

func (TokuDBCheck) Run(_ context.Context, p *Probe) []mytuner.Advice {
	if p.V("have_tokudb") != "YES" {
		return []mytuner.Advice{{ID: "tokudb.disabled", Level: mytuner.Info, Section: "TokuDB", Title: "TokuDB off", Message: "TokuDB is disabled."}}
	}
	return []mytuner.Advice{{ID: "tokudb.enabled", Level: mytuner.Info, Section: "TokuDB", Title: "TokuDB on", Message: "TokuDB is enabled."}}
}

func (XtraDBCheck) Run(_ context.Context, p *Probe) []mytuner.Advice {
	if p.V("have_xtradb") != "YES" {
		return []mytuner.Advice{{ID: "xtradb.disabled", Level: mytuner.Info, Section: "XtraDB", Title: "XtraDB off", Message: "XtraDB is disabled."}}
	}
	return []mytuner.Advice{{ID: "xtradb.enabled", Level: mytuner.Info, Section: "XtraDB", Title: "XtraDB on",
		Message: "XtraDB is enabled. Note that MariaDB 10.2 and later use InnoDB, not XtraDB."}}
}
