package tuner

import (
	"context"
	"strconv"

	"github.com/koskenai/mytuner/internal/checks"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// largestTables is the number of tables in Sizes.Largest.
const largestTables = 10

// readSizes reads the size of each user database and the largest tables. It returns nil when
// the server does not answer the first query.
func readSizes(ctx context.Context, p *checks.Probe) *mytuner.Sizes {
	const skip = "('mysql', 'performance_schema', 'information_schema', 'sys')"
	r, err := p.Query(ctx, "SELECT s.SCHEMA_NAME, COALESCE(SUM(t.DATA_LENGTH), 0), COALESCE(SUM(t.INDEX_LENGTH), 0), COUNT(t.TABLE_NAME), COALESCE(SUM(t.TABLE_ROWS), 0) "+
		"FROM information_schema.SCHEMATA s LEFT JOIN information_schema.TABLES t ON t.TABLE_SCHEMA = s.SCHEMA_NAME AND t.TABLE_TYPE = 'BASE TABLE' "+
		"WHERE s.SCHEMA_NAME NOT IN "+skip+" GROUP BY s.SCHEMA_NAME")
	if err != nil {
		return nil
	}
	sz := &mytuner.Sizes{Databases: []mytuner.DBSize{}}
	for _, row := range r.Rows {
		if len(row) < 5 {
			continue
		}
		d := mytuner.DBSize{Name: row[0], Data: u64(row[1]), Index: u64(row[2]), Tables: int(u64(row[3])), Rows: u64(row[4])}
		d.Total = d.Data + d.Index
		sz.Total += d.Total
		sz.Databases = append(sz.Databases, d)
	}
	sortDBs(sz.Databases)
	t, err := p.Query(ctx, "SELECT TABLE_SCHEMA, TABLE_NAME, COALESCE(DATA_LENGTH, 0), COALESCE(INDEX_LENGTH, 0), COALESCE(TABLE_ROWS, 0) FROM information_schema.TABLES "+
		"WHERE TABLE_SCHEMA NOT IN "+skip+" AND TABLE_TYPE = 'BASE TABLE' ORDER BY COALESCE(DATA_LENGTH, 0) + COALESCE(INDEX_LENGTH, 0) DESC LIMIT "+strconv.Itoa(largestTables))
	if err == nil {
		for _, row := range t.Rows {
			if len(row) < 5 {
				continue
			}
			x := mytuner.TableSize{Database: row[0], Name: row[1], Data: u64(row[2]), Index: u64(row[3]), Rows: u64(row[4])}
			x.Total = x.Data + x.Index
			sz.Largest = append(sz.Largest, x)
		}
	}
	return sz
}

// sortDBs puts the largest database first. Databases of the same size keep the order of their names.
func sortDBs(l []mytuner.DBSize) {
	for i := 1; i < len(l); i++ {
		for j := i; j > 0 && (l[j].Total > l[j-1].Total || l[j].Total == l[j-1].Total && l[j].Name < l[j-1].Name); j-- {
			l[j], l[j-1] = l[j-1], l[j]
		}
	}
}

func u64(s string) uint64 {
	if n, err := strconv.ParseUint(s, 10, 64); err == nil {
		return n
	}
	f, _ := strconv.ParseFloat(s, 64)
	if f < 0 {
		return 0
	}
	return uint64(f)
}
