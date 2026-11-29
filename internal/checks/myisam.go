package checks

// Ported from mysql_myisam of MySQLTuner-perl.

import (
	"context"
	"fmt"

	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// MyISAMCheck lists MyISAM tables to migrate and sizes the MyISAM key buffer.
type MyISAMCheck struct{}

func init() { register(MyISAMCheck{}) }

func (MyISAMCheck) Name() string { return "myisam" }

func (MyISAMCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "MyISAM"
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}
	const where = "FROM information_schema.TABLES WHERE ENGINE='MyISAM' and TABLE_SCHEMA NOT IN ('mysql','information_schema','performance_schema')"
	s, err := p.One(ctx, "SELECT COUNT(*) "+where)
	if err != nil {
		return []mytuner.Advice{queryFailed("myisam.count-query-failed", section, "the number of MyISAM tables", err)}
	}
	n := num(s)

	kbs := p.VN("key_buffer_size")
	kbUsed := kbs - p.SN("Key_blocks_unused")*p.VN("key_cache_block_size")
	// perl: pct_wkeys_from_mem is Key_writes / Key_write_requests, the share of key writes
	// that went to disk, but it is printed and tested as a hit rate. The hit rate is 100 minus it.
	writeHit := 100 - p.C("pct_wkeys_from_mem")
	if p.SN("Key_write_requests") <= 0 {
		writeHit = 0
	}
	metrics := []string{
		fmt.Sprintf("Total MyISAM tables: %.0f", n),
	}
	if p.CHas("total_myisam_indexes") {
		metrics = append(metrics, "Total MyISAM indexes: "+hrBytes(p.C("total_myisam_indexes")))
	}
	metrics = append(metrics,
		"Key buffer size: "+hrBytes(kbs),
		"Key buffer used: "+hrBytes(kbUsed)+fmt.Sprintf(" (%.1f%%)", p.C("pct_key_buffer_used")),
		fmt.Sprintf("Read key buffer hit rate: %.1f%% (%s requests, %s reads)", p.C("pct_keys_from_mem"), hrNum(p.SN("Key_read_requests")), hrNum(p.SN("Key_reads"))),
		fmt.Sprintf("Write key buffer hit rate: %.1f%% (%s requests, %s writes)", writeHit, hrNum(p.SN("Key_write_requests")), hrNum(p.SN("Key_writes"))))

	if n == 0 {
		add(mytuner.Advice{ID: "myisam.no-tables", Level: mytuner.Info, Title: "No MyISAM tables",
			Message: "No user table uses MyISAM.", Detail: statsDetailList(metrics)})
		// perl: this recommendation sat in the branch where MyISAM tables exist, while its
		// text says none were found. It is given here, where none exist.
		if !p.MariaDB() && p.GE(8, 0, 0) && kbs > 0 {
			add(mytuner.Advice{ID: "myisam.key-buffer-unused", Level: mytuner.Todo, Title: "Unused key buffer",
				Message: fmt.Sprintf("key_buffer_size is %s, but no MyISAM table exists.", hrBytes(kbs)),
				Detail:  "Set key_buffer_size=0.", DocRef: p.docVar("key_buffer_size")})
		}
		return out
	}

	var lines []string
	if r, err := p.Query(ctx, "SELECT TABLE_SCHEMA, TABLE_NAME "+where); err != nil {
		add(queryFailed("myisam.tables-query-failed", section, "the MyISAM tables", err))
	} else {
		for _, row := range r.Rows {
			if len(row) >= 2 {
				lines = append(lines, "ALTER TABLE "+my.QuoteIdent(row[0])+"."+my.QuoteIdent(row[1])+" ENGINE=InnoDB;")
			}
		}
	}
	add(mytuner.Advice{ID: "myisam.tables-found", Level: mytuner.Warn, Title: "MyISAM tables",
		Message: fmt.Sprintf("%.0f user tables use MyISAM, which is deprecated.", n),
		Detail:  "Consider migrating them to InnoDB:\n" + statsDetailList(lines)})
	add(mytuner.Advice{ID: "myisam.metrics", Level: mytuner.Info, Title: "MyISAM metrics",
		Message: fmt.Sprintf("The key buffer is %s, %.1f%% used.", hrBytes(kbs), p.C("pct_key_buffer_used")), Detail: statsDetailList(metrics)})

	if !p.MariaDB() && p.GE(8, 0, 0) {
		add(mytuner.Advice{ID: "myisam.metrics-disabled-mysql8", Level: mytuner.Info, Title: "MyISAM metrics skipped",
			Message: "mytuner gives no MyISAM key buffer advice from MySQL 8.0."})
		return out
	}
	if !p.CHas("total_myisam_indexes") {
		add(mytuner.Advice{ID: "myisam.index-size-unknown", Level: mytuner.Warn, Title: "MyISAM index size unknown",
			Message: "mytuner cannot calculate the total MyISAM index size on a MySQL server before 5.0.0."})
		return out
	}
	used := fmt.Sprintf("The key buffer is %.1f%% used (%s of %s).", p.C("pct_key_buffer_used"), hrBytes(kbUsed), hrBytes(kbs))
	if p.C("pct_key_buffer_used") == 0 {
		add(mytuner.Advice{ID: "myisam.key-buffer-idle", Level: mytuner.Info, Title: "Key buffer idle",
			Message: used + " No SQL statement used a MyISAM index."})
		return out
	}
	if p.C("pct_key_buffer_used") < 90 {
		add(mytuner.Advice{ID: "myisam.key-buffer-underused", Level: mytuner.Warn, Title: "Key buffer underused", Message: used,
			Detail: fmt.Sprintf("Set key_buffer_size to about %s.", hrBytes(kbs*p.C("pct_key_buffer_used")/100)), DocRef: p.docVar("key_buffer_size")})
	} else {
		add(mytuner.Advice{ID: "myisam.key-buffer-used-ok", Level: mytuner.OK, Title: "Key buffer use", Message: used})
	}

	idx := fmt.Sprintf("key_buffer_size is %s for %s of MyISAM indexes.", hrBytes(kbs), hrBytes(p.C("total_myisam_indexes")))
	if kbs < p.C("total_myisam_indexes") && p.C("pct_keys_from_mem") < 95 && p.C("pct_key_buffer_used") >= 90 {
		add(mytuner.Advice{ID: "myisam.key-buffer-small", Level: mytuner.Warn, Title: "Key buffer smaller than indexes", Message: idx,
			Detail: fmt.Sprintf("Raise key_buffer_size above %s.", hrBytes(p.C("total_myisam_indexes"))), DocRef: p.docVar("key_buffer_size")})
	} else {
		add(mytuner.Advice{ID: "myisam.key-buffer-size-ok", Level: mytuner.OK, Title: "Key buffer size", Message: idx})
	}

	if p.SN("Key_read_requests") > 0 {
		rd := fmt.Sprintf("Read key buffer hit rate is %.1f%% (%s requests, %s reads from disk).", p.C("pct_keys_from_mem"), hrNum(p.SN("Key_read_requests")), hrNum(p.SN("Key_reads")))
		if p.C("pct_keys_from_mem") < 95 {
			add(mytuner.Advice{ID: "myisam.read-hit-rate-low", Level: mytuner.Warn, Title: "Low key read hit rate", Message: rd, DocRef: p.docVar("key_buffer_size")})
		} else {
			add(mytuner.Advice{ID: "myisam.read-hit-rate-ok", Level: mytuner.OK, Title: "Key read hit rate", Message: rd})
		}
	}
	if p.SN("Key_write_requests") > 0 {
		wr := fmt.Sprintf("Write key buffer hit rate is %.1f%% (%s requests, %s writes to disk).", writeHit, hrNum(p.SN("Key_write_requests")), hrNum(p.SN("Key_writes")))
		if writeHit < 95 {
			// A key block goes to disk at the end of each statement unless delay_key_write is ON,
			// so a low rate is normal for MyISAM writes. It is information, not a fault.
			add(mytuner.Advice{ID: "myisam.write-hit-rate-low", Level: mytuner.Info, Title: "Low key write hit rate", Message: wr,
				Detail: "MyISAM writes changed key blocks at the end of each statement unless delay_key_write is ON. A low rate is normal then. Move write-heavy tables to InnoDB.", DocRef: p.docVar("delay_key_write")})
		} else {
			add(mytuner.Advice{ID: "myisam.write-hit-rate-ok", Level: mytuner.OK, Title: "Key write hit rate", Message: wr})
		}
	}
	return out
}
