package checks

// Ported from mysql_foreign_key_checks of MySQLTuner-perl.

import (
	"context"
	"fmt"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// ForeignKeysCheck looks for _id columns without a foreign key, ON DELETE CASCADE
// constraints and foreign keys whose column type differs from the referenced column.
type ForeignKeysCheck struct{}

func init() { register(ForeignKeysCheck{}) }

func (ForeignKeysCheck) Name() string { return "foreign_keys" }

const schemaDocFK = "https://dev.mysql.com/doc/refman/8.4/en/create-table-foreign-keys.html"

func (ForeignKeysCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Foreign keys"
	var out []mytuner.Advice
	lim := schemaLimitSQL(p)
	failed := false

	// Columns that end in _id and have no foreign key. ESCAPE '!' keeps the _ literal
	// whatever the sql_mode says about backslashes.
	ids, err := schemaRows(ctx, p, "SELECT c.TABLE_SCHEMA, c.TABLE_NAME, c.COLUMN_NAME FROM information_schema.COLUMNS c "+
		"JOIN information_schema.TABLES t ON c.TABLE_SCHEMA = t.TABLE_SCHEMA AND c.TABLE_NAME = t.TABLE_NAME "+
		"LEFT JOIN information_schema.KEY_COLUMN_USAGE k ON c.TABLE_SCHEMA = k.TABLE_SCHEMA AND c.TABLE_NAME = k.TABLE_NAME "+
		"AND c.COLUMN_NAME = k.COLUMN_NAME AND k.REFERENCED_TABLE_NAME IS NOT NULL "+
		"WHERE t.TABLE_TYPE = 'BASE TABLE' AND c.COLUMN_NAME LIKE '%!_id' ESCAPE '!' AND k.COLUMN_NAME IS NULL "+
		"AND c.TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") ORDER BY c.TABLE_SCHEMA, c.TABLE_NAME, c.ORDINAL_POSITION"+lim, 3)
	if err != nil {
		failed = true
		out = append(out, queryFailed("foreign_keys.unconstrained-query-failed", section, "the _id columns", err))
	} else {
		var l []string
		for _, r := range ids {
			if r[2] == r[1]+"_id" {
				continue
			}
			l = append(l, r[0]+"."+r[1]+"."+r[2])
		}
		if len(l) > 0 {
			out = append(out, mytuner.Advice{ID: "foreign_keys.missing", Level: mytuner.Warn, Section: section,
				Title:   "_id columns without a foreign key",
				Message: fmt.Sprintf("%d columns end in _id but have no FOREIGN KEY constraint.", len(l)),
				Detail:  schemaDetail(fmt.Sprintf("Add a FOREIGN KEY constraint to the %d columns.", len(l)), l), DocRef: schemaDocFK})
		}
	}

	// ON DELETE CASCADE.
	// The join also matches TABLE_NAME, so a constraint row pairs only with the key columns of its own table.
	casc, err := schemaRows(ctx, p, "SELECT rc.CONSTRAINT_SCHEMA, rc.TABLE_NAME, k.COLUMN_NAME, rc.REFERENCED_TABLE_NAME, k.REFERENCED_COLUMN_NAME "+
		"FROM information_schema.REFERENTIAL_CONSTRAINTS rc JOIN information_schema.KEY_COLUMN_USAGE k "+
		"ON rc.CONSTRAINT_SCHEMA = k.CONSTRAINT_SCHEMA AND rc.CONSTRAINT_NAME = k.CONSTRAINT_NAME AND rc.TABLE_NAME = k.TABLE_NAME "+
		"WHERE rc.DELETE_RULE = 'CASCADE' AND rc.CONSTRAINT_SCHEMA NOT IN ("+schemaSystemDBs+") "+
		"ORDER BY rc.CONSTRAINT_SCHEMA, rc.TABLE_NAME"+lim, 5)
	if err != nil {
		failed = true
		out = append(out, queryFailed("foreign_keys.cascade-query-failed", section, "the foreign key actions", err))
	} else if len(casc) > 0 {
		var l []string
		for _, r := range casc {
			l = append(l, fmt.Sprintf("%s.%s.%s -> %s.%s", r[0], r[1], r[2], r[3], r[4]))
		}
		out = append(out, mytuner.Advice{ID: "foreign_keys.on-delete-cascade", Level: mytuner.Info, Section: section,
			Title:   "ON DELETE CASCADE",
			Message: fmt.Sprintf("%d foreign keys use ON DELETE CASCADE.", len(casc)),
			Detail:  schemaDetail("A DELETE on the parent row also removes the child rows. Make sure that this is the intended behavior.", l), DocRef: schemaDocFK})
	}

	// Type mismatch between the column and the referenced column.
	mm, err := schemaRows(ctx, p, "SELECT k.CONSTRAINT_SCHEMA, k.TABLE_NAME, k.COLUMN_NAME, c1.COLUMN_TYPE, k.REFERENCED_TABLE_NAME, k.REFERENCED_COLUMN_NAME, c2.COLUMN_TYPE "+
		"FROM information_schema.KEY_COLUMN_USAGE k "+
		"JOIN information_schema.COLUMNS c1 ON k.TABLE_SCHEMA = c1.TABLE_SCHEMA AND k.TABLE_NAME = c1.TABLE_NAME AND k.COLUMN_NAME = c1.COLUMN_NAME "+
		"JOIN information_schema.COLUMNS c2 ON k.REFERENCED_TABLE_SCHEMA = c2.TABLE_SCHEMA AND k.REFERENCED_TABLE_NAME = c2.TABLE_NAME AND k.REFERENCED_COLUMN_NAME = c2.COLUMN_NAME "+
		"WHERE k.REFERENCED_TABLE_NAME IS NOT NULL AND c1.COLUMN_TYPE != c2.COLUMN_TYPE "+
		"AND k.CONSTRAINT_SCHEMA NOT IN ("+schemaSystemDBs+") ORDER BY k.CONSTRAINT_SCHEMA, k.TABLE_NAME"+lim, 7)
	if err != nil {
		failed = true
		out = append(out, queryFailed("foreign_keys.mismatch-query-failed", section, "the foreign key column types", err))
	} else if len(mm) > 0 {
		var l []string
		for _, r := range mm {
			l = append(l, fmt.Sprintf("%s.%s.%s (%s) -> %s.%s (%s)", r[0], r[1], r[2], r[3], r[4], r[5], r[6]))
		}
		out = append(out, mytuner.Advice{ID: "foreign_keys.type-mismatch", Level: mytuner.Warn, Section: section,
			Title:   "Foreign key type mismatch",
			Message: fmt.Sprintf("%d foreign key columns have a type that differs from the referenced column.", len(mm)),
			Detail:  schemaDetail("Give each foreign key column the same type as the column it references.", l), DocRef: schemaDocFK})
	}

	if len(out) == 0 && !failed {
		out = append(out, mytuner.Advice{ID: "foreign_keys.no-issues", Level: mytuner.OK, Section: section,
			Title: "Foreign keys", Message: "mytuner found no foreign key issues."})
	}
	return out
}
