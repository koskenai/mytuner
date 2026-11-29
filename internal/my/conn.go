// Package my connects to MySQL, MariaDB or Percona Server and runs read-only queries.
package my

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/koskenai/mytuner/internal/target"
)

// Options says how to connect.
type Options struct {
	DSN          string // Go MySQL driver DSN. When set, the fields below are not used
	Host         string
	Port         int
	Socket       string
	User         string
	DefaultsFile string // my.cnf style file. Empty reads ~/.my.cnf when it exists
	// Password, when set, wins over the defaults file and MYSQL_PWD. The CLI never sets it: only
	// -container-auth fills it from the container.
	Password string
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
	// Local is true when the connection goes through a Unix socket or to localhost and the
	// server host name or data directory is on this host.
	Local bool
	// PID is the server process at the other end of a Unix socket, 0 when it is not known.
	PID int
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
	// A service, such as a systemd unit, often has no $USER. The mysql client then uses the
	// name of the system user, which unix_socket and auth_socket authentication need.
	if cfg.User == "" {
		if u, err := user.Current(); err == nil {
			cfg.User = u.Username
		}
	}
	cfg.Passwd = d["password"]
	if o.Password != "" {
		cfg.Passwd = o.Password
	}
	if p, ok := os.LookupEnv("MYSQL_PWD"); ok && cfg.Passwd == "" {
		cfg.Passwd = p
	}
	host := pick(o.Host, "host")
	// The socket of the defaults file applies only to a local server, as in the mysql client.
	// An explicit -port without -host or -socket asks for TCP, so the file socket does not apply.
	socket := o.Socket
	if socket == "" && (host == "" || host == "localhost") && !(o.Port != 0 && o.Host == "") {
		socket = d["socket"]
	}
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
	case o.Port != 0:
		cfg.Net, cfg.Addr = "tcp", fmt.Sprintf("127.0.0.1:%d", port)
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
	if err := configTLS(cfg, d, host); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ReadDefaults reads the [client], [mysql] and [mytuner] sections of a my.cnf style file.
// Later sections win. optionValue reads each value as the mysql client does.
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
		out[k] = optionValue(v)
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
	// A Unix socket gives the process at the other end: the server.
	peer := 0
	if cfg.Net == "unix" {
		mysql.RegisterDialContext("unix", func(ctx context.Context, addr string) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, "unix", addr)
			if err == nil {
				peer = target.PeerPID(c)
			}
			return c, err
		})
	}
	// NewConnector keeps cfg.TLS, which a DSN text cannot carry.
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector)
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
	cn := &Conn{db: db, c: c, Target: cfg.Addr, PID: peer}
	loopback := cfg.Net == "unix" || strings.HasPrefix(cfg.Addr, "127.0.0.1:") || strings.HasPrefix(cfg.Addr, "localhost:") || strings.HasPrefix(cfg.Addr, "[::1]:")
	var raw, comment string
	if err := c.QueryRowContext(ctx, "SELECT VERSION(), @@version_comment").Scan(&raw, &comment); err != nil {
		cn.Close()
		return nil, fmt.Errorf("read version: %w", err)
	}
	cn.Version = ParseVersion(raw, comment)
	// A loopback address can also be an SSH tunnel or a container port. The server is on
	// this host only when its host name or its data directory is here too.
	if loopback {
		var hostname, datadir sql.NullString
		if err := c.QueryRowContext(ctx, "SELECT @@hostname, @@datadir").Scan(&hostname, &datadir); err == nil {
			cn.Local = sameHost(hostname.String, datadir.String)
		}
	}
	// The peer of a Unix socket is a process of this host, also in a container.
	if peer > 0 {
		cn.Local = true
	}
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

// optionValue reads one option value of a my.cnf style file as the mysql client does.
// A quoted value ends at the closing quote. An unquoted value ends at the first '#',
// which starts a comment. The escape sequences \b \t \n \r \\ and \s are decoded. A
// backslash before any other character stays in the value.
func optionValue(v string) string {
	v = strings.TrimSpace(v)
	quoted := len(v) > 0 && (v[0] == '"' || v[0] == '\'')
	var b strings.Builder
	start := 0
	if quoted {
		start = 1
	}
	for i := start; i < len(v); i++ {
		c := v[i]
		switch {
		case quoted && c == v[0]:
			return b.String()
		case !quoted && c == '#':
			return strings.TrimSpace(b.String())
		case c == '\\' && i+1 < len(v):
			i++
			switch v[i] {
			case 'b':
				b.WriteByte('\b')
			case 't':
				b.WriteByte('\t')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 's':
				b.WriteByte(' ')
			case '\\':
				b.WriteByte('\\')
			default:
				b.WriteByte('\\')
				b.WriteByte(v[i])
			}
		default:
			b.WriteByte(c)
		}
	}
	if quoted {
		// No closing quote: keep the text as written, as before.
		return v
	}
	return strings.TrimSpace(b.String())
}

// configTLS sets the TLS mode of a connection built from the flags and the defaults file.
// The default is the driver mode "preferred": TLS when the server offers it, else plain
// text. ssl-mode and ssl-ca of the defaults file change it as in the mysql client. A Unix
// socket gets TLS only when ssl-mode asks for it.
func configTLS(cfg *mysql.Config, d map[string]string, host string) error {
	mode := strings.ToUpper(strings.TrimSpace(d["ssl_mode"]))
	ca := d["ssl_ca"]
	if _, skip := d["skip_ssl"]; skip && mode == "" {
		mode = "DISABLED"
	}
	if mode == "" && ca != "" {
		mode = "VERIFY_CA"
	}
	var pool *x509.CertPool
	if ca != "" && (mode == "VERIFY_CA" || mode == "VERIFY_IDENTITY") {
		pem, err := os.ReadFile(ca)
		if err != nil {
			return fmt.Errorf("ssl-ca: %w", err)
		}
		pool = x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return fmt.Errorf("ssl-ca: %s holds no PEM certificate", ca)
		}
	}
	switch mode {
	case "", "PREFERRED":
		if cfg.Net == "tcp" {
			cfg.TLSConfig = "preferred"
		}
	case "DISABLED":
		cfg.TLSConfig = "false"
	case "REQUIRED":
		cfg.TLS = &tls.Config{InsecureSkipVerify: true}
	case "VERIFY_CA":
		if pool == nil {
			return errors.New("ssl-mode VERIFY_CA needs ssl-ca")
		}
		// Check the chain against the CA, but not the host name.
		cfg.TLS = &tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("the server sent no certificate")
			}
			certs := make([]*x509.Certificate, 0, len(raw))
			for _, r := range raw {
				c, err := x509.ParseCertificate(r)
				if err != nil {
					return err
				}
				certs = append(certs, c)
			}
			inter := x509.NewCertPool()
			for _, c := range certs[1:] {
				inter.AddCert(c)
			}
			_, err := certs[0].Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter})
			return err
		}}
	case "VERIFY_IDENTITY":
		name := host
		if name == "" {
			name = "localhost"
		}
		cfg.TLS = &tls.Config{RootCAs: pool, ServerName: name}
	default:
		return fmt.Errorf("ssl-mode: invalid value %q (use DISABLED, PREFERRED, REQUIRED, VERIFY_CA or VERIFY_IDENTITY)", d["ssl_mode"])
	}
	return nil
}

// sameHost reports whether the server runs on this host: its @@hostname is the host
// name of this machine, or its @@datadir is a directory here.
func sameHost(serverHost, datadir string) bool {
	if h, err := os.Hostname(); err == nil && serverHost != "" && strings.EqualFold(h, serverHost) {
		return true
	}
	if datadir == "" {
		return false
	}
	fi, err := os.Stat(datadir)
	return err == nil && fi.IsDir()
}
