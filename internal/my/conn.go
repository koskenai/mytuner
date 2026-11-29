// Package my connects to MySQL, MariaDB or Percona Server and runs read-only queries.
package my

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Options says how to connect.
type Options struct {
	DSN          string // Go MySQL driver DSN. When set, the fields below are not used
	Host         string
	Port         int
	Socket       string
	User         string
	DefaultsFile string // my.cnf style file. Empty reads ~/.my.cnf when it exists
	// StatementTimeout limits each query. Zero means 30 seconds. A negative value turns the limit off.
	StatementTimeout time.Duration
}

// Conn is one pinned session. Every query runs on the same session, so the
// read-only and timeout settings that Connect sends apply to all of them.
type Conn struct {
	db      *sql.DB
	c       *sql.Conn
	Version Version
	// Target is a printable name of the server: host:port or the socket path. It has no password.
	Target string
	// Local is true when the connection goes through a Unix socket or to localhost.
	Local bool
}

// defaultSockets are tried in order when no host, socket or DSN is given.
var defaultSockets = []string{"/run/mysqld/mysqld.sock", "/var/run/mysqld/mysqld.sock", "/var/lib/mysql/mysql.sock", "/tmp/mysql.sock"}

// Config builds the driver configuration from the options, the defaults file and MYSQL_PWD.
func Config(o Options) (*mysql.Config, error) {
	if o.DSN != "" {
		cfg, err := mysql.ParseDSN(o.DSN)
		if err != nil {
			return nil, fmt.Errorf("parse DSN: %w", err)
		}
		return cfg, nil
	}
	cfg := mysql.NewConfig()
	file := o.DefaultsFile
	if file == "" {
		if home, err := os.UserHomeDir(); err == nil {
			if _, err := os.Stat(filepath.Join(home, ".my.cnf")); err == nil {
				file = filepath.Join(home, ".my.cnf")
			}
		}
	}
	d := map[string]string{}
	if file != "" {
		var err error
		if d, err = ReadDefaults(file); err != nil {
			return nil, err
		}
	}
	pick := func(flag, key string) string {
		if flag != "" {
			return flag
		}
		return d[key]
	}
	cfg.User = pick(o.User, "user")
	if cfg.User == "" {
		cfg.User = os.Getenv("USER")
	}
	cfg.Passwd = d["password"]
	if p, ok := os.LookupEnv("MYSQL_PWD"); ok && cfg.Passwd == "" {
		cfg.Passwd = p
	}
	host, socket := pick(o.Host, "host"), pick(o.Socket, "socket")
	port := o.Port
	if port == 0 {
		port, _ = strconv.Atoi(d["port"])
	}
	if port == 0 {
		port = 3306
	}
	switch {
	case socket != "":
		cfg.Net, cfg.Addr = "unix", socket
	case host != "" && host != "localhost":
		cfg.Net, cfg.Addr = "tcp", fmt.Sprintf("%s:%d", host, port)
	default:
		for _, s := range defaultSockets {
			if fi, err := os.Stat(s); err == nil && fi.Mode()&os.ModeSocket != 0 {
				cfg.Net, cfg.Addr = "unix", s
				break
			}
		}
		if cfg.Net == "" {
			cfg.Net, cfg.Addr = "tcp", fmt.Sprintf("127.0.0.1:%d", port)
		}
	}
	return cfg, nil
}

// ReadDefaults reads the [client], [mysql] and [mytuner] sections of a my.cnf style file.
// Later sections win. Quotes around a value are removed.
func ReadDefaults(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("defaults file: %w", err)
	}
	defer f.Close()
	out := map[string]string{}
	use := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" || l[0] == '#' || l[0] == ';' {
			continue
		}
		if l[0] == '[' {
			sec := strings.ToLower(strings.Trim(l, "[] "))
			use = sec == "client" || sec == "mysql" || sec == "mytuner"
			continue
		}
		if !use {
			continue
		}
		k, v, _ := strings.Cut(l, "=")
		k = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "-", "_")
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[k] = v
	}
	return out, sc.Err()
}

// Connect opens one session and makes it read-only with time limits. A server that
// refuses one of the SET commands still works; that session just runs without the limit.
func Connect(ctx context.Context, o Options) (*Conn, error) {
	cfg, err := Config(o)
	if err != nil {
		return nil, err
	}
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	cfg.ConnectionAttributes = "program_name:mytuner"
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	cfg.AllowNativePasswords = true
	cfg.InterpolateParams = true
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	c, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := c.PingContext(ctx); err != nil {
		c.Close()
		db.Close()
		return nil, err
	}
	cn := &Conn{db: db, c: c, Target: cfg.Addr}
	cn.Local = cfg.Net == "unix" || strings.HasPrefix(cfg.Addr, "127.0.0.1:") || strings.HasPrefix(cfg.Addr, "localhost:") || strings.HasPrefix(cfg.Addr, "[::1]:")
	var raw, comment string
	if err := c.QueryRowContext(ctx, "SELECT VERSION(), @@version_comment").Scan(&raw, &comment); err != nil {
		cn.Close()
		return nil, fmt.Errorf("read version: %w", err)
	}
	cn.Version = ParseVersion(raw, comment)
	// Best effort: a hosted service or an old server may refuse one of these.
	_, _ = c.ExecContext(ctx, "SET SESSION TRANSACTION READ ONLY")
	_, _ = c.ExecContext(ctx, "SET SESSION lock_wait_timeout = 5")
	t := o.StatementTimeout
	if t == 0 {
		t = 30 * time.Second
	}
	if t > 0 {
		if cn.Version.MariaDB {
			_, _ = c.ExecContext(ctx, fmt.Sprintf("SET SESSION max_statement_time = %g", t.Seconds()))
		} else {
			_, _ = c.ExecContext(ctx, fmt.Sprintf("SET SESSION max_execution_time = %d", t.Milliseconds()))
		}
	}
	return cn, nil
}

// Close ends the session.
func (c *Conn) Close() error {
	if c == nil {
		return nil
	}
	c.c.Close()
	return c.db.Close()
}

// Result is the answer to one query. A NULL value is the text NULL, as the mysql client prints it.
type Result struct {
	Cols []string
	Rows [][]string
}

// Col returns the index of a column, case-insensitive, or -1.
func (r *Result) Col(name string) int {
	for i, c := range r.Cols {
		if strings.EqualFold(c, name) {
			return i
		}
	}
	return -1
}

// Get returns the value of a column in row i, or "" when the column does not exist.
func (r *Result) Get(i int, col string) string {
	j := r.Col(col)
	if j < 0 || i >= len(r.Rows) {
		return ""
	}
	return r.Rows[i][j]
}

// Maps returns each row as a map from column name to value.
func (r *Result) Maps() []map[string]string {
	out := make([]map[string]string, 0, len(r.Rows))
	for _, row := range r.Rows {
		m := make(map[string]string, len(row))
		for i, v := range row {
			m[r.Cols[i]] = v
		}
		out = append(out, m)
	}
	return out
}

// Query runs one statement and reads every row as text.
func (c *Conn) Query(ctx context.Context, q string) (*Result, error) {
	rows, err := c.c.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	res := &Result{Cols: cols}
	vals := make([]sql.RawBytes, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make([]string, len(cols))
		for i, v := range vals {
			if v == nil {
				row[i] = "NULL"
			} else {
				row[i] = string(v)
			}
		}
		res.Rows = append(res.Rows, row)
	}
	return res, rows.Err()
}

// Lines runs a query and returns each row with its values joined by a tab, like
// "mysql -Bse". The Perl MySQLTuner reads every query this way (select_array).
func (c *Conn) Lines(ctx context.Context, q string) ([]string, error) {
	r, err := c.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(r.Rows))
	for _, row := range r.Rows {
		out = append(out, strings.Join(row, "\t"))
	}
	return out, nil
}

// One returns the first row with its values joined by a tab, or "" when there is no row
// (select_one of the Perl MySQLTuner).
func (c *Conn) One(ctx context.Context, q string) (string, error) {
	r, err := c.Query(ctx, q)
	if err != nil {
		return "", err
	}
	if len(r.Rows) == 0 {
		return "", nil
	}
	return strings.Join(r.Rows[0], "\t"), nil
}

// KV reads a two-column result, such as SHOW GLOBAL VARIABLES, into a map.
func (c *Conn) KV(ctx context.Context, q string) (map[string]string, error) {
	r, err := c.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(r.Cols) < 2 {
		return nil, errors.New("the query does not return two columns")
	}
	out := make(map[string]string, len(r.Rows))
	for _, row := range r.Rows {
		out[row[0]] = row[1]
	}
	return out, nil
}

// QuoteLiteral quotes a value for a SQL string literal.
func QuoteLiteral(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `'`, `''`, "\x00", `\0`, "\n", `\n`, "\r", `\r`, "\x1a", `\Z`)
	return "'" + r.Replace(s) + "'"
}

// QuoteIdent quotes an identifier with backticks.
func QuoteIdent(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }
