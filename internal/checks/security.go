package checks

// Ported from security_recommendations, get_password_column_name, get_basic_passwords,
// check_auth_plugins, check_security_2_0, get_server_tls_status and compute_server_tls_status
// of MySQLTuner-perl.

import (
	"context"
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// securityBasicPasswords is basic_passwords.txt of MySQLTuner-perl 2.9.4
// (https://github.com/major/MySQLTuner-perl, GPL-3.0-or-later), one password per line.
//
//go:embed security_basic_passwords.txt
var securityBasicPasswords string

// SecurityCheck looks for anonymous accounts, accounts without a password or with a
// password from the basic dictionary, accounts open to any host, weak authentication
// plugins, and whether the server offers TLS.
type SecurityCheck struct{}

func init() { register(SecurityCheck{}) }

func (SecurityCheck) Name() string { return "security" }

const securitySection = "Security"

func (SecurityCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	var out []mytuner.Advice
	out = append(out, securityAccounts(ctx, p)...)
	// perl: check_auth_plugins runs at the end of security_recommendations, so every early
	// return there (no password column, validate_password active, no dictionary file) also
	// skipped the plugin audit. It runs here in every case.
	out = append(out, securityAuthPlugins(ctx, p)...)
	out = append(out, securityHardening(ctx, p)...)
	return out
}

// securityList joins at most 10 items and says how many more there are.
func securityList(items []string) string {
	if len(items) <= 10 {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:10], ", ") + fmt.Sprintf(" and %d more", len(items)-10)
}

// securityPasswordColumn is get_password_column_name: the SQL expression of the password
// hash in mysql.user, or "" when the table has none of the known columns.
func securityPasswordColumn(ctx context.Context, p *Probe) (string, error) {
	cols, err := p.Lines(ctx, "SELECT COLUMN_NAME FROM information_schema.columns WHERE TABLE_SCHEMA='mysql' AND TABLE_NAME='user'")
	if err != nil {
		return "", err
	}
	auth, pass := "", ""
	for _, c := range cols {
		if c == "authentication_string" {
			auth = c
		}
		if pass == "" && strings.ToLower(c) == "password" {
			pass = c
		}
	}
	switch {
	case auth != "" && pass != "":
		// perl: IF(plugin='mysql_native_password', authentication_string, Password). MySQL 5.6
		// and MariaDB before 10.4 keep the hash of a native account in Password with an
		// empty authentication_string, so every such account looked like it had no password.
		return "COALESCE(NULLIF(" + my.QuoteIdent(auth) + ", ''), " + my.QuoteIdent(pass) + ")", nil
	case auth != "":
		return my.QuoteIdent(auth), nil
	case pass != "":
		return my.QuoteIdent(pass), nil
	}
	return "", nil
}

// securityHasRoleColumn reports whether mysql.user has the IS_ROLE column (MariaDB).
func securityHasRoleColumn(ctx context.Context, p *Probe) (bool, error) {
	s, err := p.One(ctx, "select count(*) from information_schema.columns where TABLE_NAME='user' AND TABLE_SCHEMA='mysql' and COLUMN_NAME='IS_ROLE'")
	if err != nil {
		return false, err
	}
	return num(s) > 0, nil
}

func securitySorted(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, strings.TrimRight(l, "\r\n"))
	}
	sort.Strings(out)
	return out
}

// securityAccounts is security_recommendations without the call to check_auth_plugins.
func securityAccounts(ctx context.Context, p *Probe) []mytuner.Advice {
	const s = securitySection
	var out []mytuner.Advice
	add := func(a mytuner.Advice) { a.Section = s; out = append(out, a) }

	add(mytuner.Advice{ID: "security.server-version", Level: mytuner.Info, Title: "Server build",
		Message: fmt.Sprintf("%s - %s.", dash(p.V("version_comment")), dash(p.V("version")))})

	passCol, err := securityPasswordColumn(ctx, p)
	if err != nil {
		return append(out, queryFailed("security.password-column-query-failed", s, "the columns of mysql.user", err))
	}
	if passCol == "" {
		add(mytuner.Advice{ID: "security.no-password-column", Level: mytuner.Info, Title: "Account checks skipped",
			Message: "mysql.user has none of the known password columns, so the account checks did not run."})
		return out
	}

	hasRole, err := securityHasRoleColumn(ctx, p)
	if err != nil {
		out = append(out, queryFailed("security.role-column-query-failed", s, "the IS_ROLE column of mysql.user", err))
	}
	extra := ""
	if hasRole {
		extra = "IS_ROLE = 'N' AND"
		roles, err := p.Lines(ctx, "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.user WHERE IS_ROLE='Y'")
		if err != nil {
			out = append(out, queryFailed("security.roles-query-failed", s, "the roles in mysql.user", err))
		} else if len(roles) > 0 {
			roles = securitySorted(roles)
			add(mytuner.Advice{ID: "security.roles", Level: mytuner.Info, Title: "Roles",
				Message: fmt.Sprintf("mysql.user holds %d role(s).", len(roles)), Detail: securityList(roles)})
		}
	} else if err == nil {
		if !p.MariaDB() && p.GE(8, 0, 0) {
			// perl: goodprint "No Role user detected". MySQL 8.0 stores a role as a locked
			// account in mysql.user, so the missing column does not tell.
			add(mytuner.Advice{ID: "security.no-role-column", Level: mytuner.Info, Title: "Roles are accounts",
				Message: "mysql.user has no IS_ROLE column. MySQL 8.0 and later store a role as a locked account."})
		} else {
			add(mytuner.Advice{ID: "security.no-role-column", Level: mytuner.OK, Title: "No role accounts",
				Message: "mysql.user has no IS_ROLE column, so no account is a role."})
		}
	}

	// Anonymous accounts.
	anon, err := p.Lines(ctx, "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.user WHERE "+extra+" (TRIM(USER) = '' OR USER IS NULL)")
	switch {
	case err != nil:
		out = append(out, queryFailed("security.anonymous-query-failed", s, "the anonymous accounts", err))
	case len(anon) > 0:
		anon = securitySorted(anon)
		drops := make([]string, 0, len(anon))
		for _, a := range anon {
			drops = append(drops, "DROP USER "+a)
		}
		p.secrec("security.anonymous-accounts", 1)
		add(mytuner.Advice{ID: "security.anonymous-accounts", Level: mytuner.Bad, Title: "Anonymous accounts",
			Message: fmt.Sprintf("There are %d anonymous accounts: %s. Anyone can connect with them.", len(anon), securityList(anon)),
			Detail:  "Remove the anonymous accounts: " + securityList(drops)})
	default:
		add(mytuner.Advice{ID: "security.no-anonymous-accounts", Level: mytuner.OK, Title: "No anonymous accounts",
			Message: "There are no anonymous accounts."})
	}

	// perl: mysql_version_le(5, 1) is true only up to 5.1.0, so 5.1.x servers went on with
	// the password checks. Every 5.1 release stops here.
	if p.Ver.Major < 5 || (p.Ver.Major == 5 && p.Ver.Minor <= 1) {
		add(mytuner.Advice{ID: "security.password-checks-old-version", Level: mytuner.Bad, Title: "Password checks skipped",
			Message: "The password checks do not run on MySQL 5.1 or older. MySQL 5.1 and older are out of support.",
			Detail:  "Upgrade to a supported release."})
		return out
	}

	// Accounts without a password.
	var emptyQ string
	if p.MariaDB() && p.GE(10, 4, 0) {
		emptyQ = `SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.global_priv WHERE
    ( user != ''
    AND JSON_CONTAINS(Priv, '"mysql_native_password"', '$.plugin') AND JSON_CONTAINS(Priv, '""', '$.authentication_string')
    AND NOT JSON_CONTAINS(Priv, 'true', '$.account_locked')
    )`
	} else {
		emptyQ = "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.user WHERE (" + passCol + " = '' OR " + passCol + ` IS NULL)
    AND user != ''
    /*!50501 AND plugin NOT IN ('auth_socket', 'unix_socket', 'win_socket', 'auth_pam_compat') */
    /*!80000 AND account_locked = 'N' AND password_expired = 'N' */`
	}
	empty, err := p.Lines(ctx, emptyQ)
	switch {
	case err != nil:
		out = append(out, queryFailed("security.empty-password-query-failed", s, "the accounts without a password", err))
	case len(empty) > 0:
		empty = securitySorted(empty)
		p.secrec("security.empty-password", len(empty)) // one item per account
		add(mytuner.Advice{ID: "security.empty-password", Level: mytuner.Bad, Title: "Accounts without a password",
			Message: fmt.Sprintf("%d account(s) have no password: %s.", len(empty), securityList(empty)),
			Detail:  fmt.Sprintf("Set a secure password for each account, for example ALTER USER %s IDENTIFIED BY 'secure_password'.", empty[0])})
	default:
		add(mytuner.Advice{ID: "security.all-accounts-have-password", Level: mytuner.OK, Title: "Every account has a password",
			Message: "All database accounts have a password."})
	}

	if p.GE(5, 7, 0) {
		v, err := p.One(ctx, "select count(*) from information_schema.plugins where PLUGIN_NAME='validate_password' AND PLUGIN_STATUS='ACTIVE'")
		if err == nil && num(v) >= 1 {
			add(mytuner.Advice{ID: "security.validate-password-active", Level: mytuner.Info, Title: "Password tests skipped",
				Message: "The validate_password plugin is active, so the weak password tests do not run (MySQL bug #80860).",
				DocRef:  "https://bugs.mysql.com/bug.php?id=80860"})
			return out
		}
	}

	// Password equal to the user name (MySQL before 8.0 and MariaDB, where PASSWORD() exists).
	// perl: the gate is !mysql_version_ge(8), so MariaDB 10.x and 11.x never ran the test.
	if p.MariaDB() || !p.GE(8, 0, 0) {
		q := "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.user WHERE user != '' AND (CAST(" + passCol + " as Binary) = PASSWORD(user) OR CAST(" + passCol + " as Binary) = PASSWORD(UPPER(user)) OR CAST(" + passCol + " as Binary) = PASSWORD(CONCAT(UPPER(LEFT(User, 1)), SUBSTRING(User, 2, LENGTH(User)))))"
		same, err := p.Lines(ctx, q)
		if err != nil {
			out = append(out, queryFailed("security.password-equals-user-query-failed", s, "the accounts whose password is the user name", err))
		} else if len(same) > 0 {
			same = securitySorted(same)
			add(mytuner.Advice{ID: "security.password-equals-user", Level: mytuner.Bad, Title: "Password is the user name",
				Message: fmt.Sprintf("%d account(s) use the user name as password: %s.", len(same), securityList(same)),
				Detail:  fmt.Sprintf("Set a secure password for each account, for example SET PASSWORD FOR %s = PASSWORD('secure_password').", same[0])})
		}
	}

	// Accounts that any host can use.
	if !p.LocalOnly {
		// perl: MySQL 8.0 stores a role as a locked account with host '%', so the locked
		// accounts are left out there.
		wq := "SELECT CONCAT(QUOTE(user), '@', host) FROM mysql.user WHERE HOST='%'"
		if !p.MariaDB() && p.GE(8, 0, 0) {
			wq += " AND account_locked = 'N'"
		} else if hasRole {
			wq += " AND IS_ROLE = 'N'"
		}
		wild, err := p.Lines(ctx, wq)
		if err != nil {
			out = append(out, queryFailed("security.wildcard-host-query-failed", s, "the accounts with host '%'", err))
		} else if len(wild) > 0 {
			wild = securitySorted(wild)
			luser := "user_name"
			if len(wild) == 1 {
				luser = strings.SplitN(wild[0], "@", 2)[0]
			}
			add(mytuner.Advice{ID: "security.wildcard-host", Level: mytuner.Warn, Title: "Accounts open to any host",
				Message: fmt.Sprintf("%d account(s) have no host restriction: %s.", len(wild), securityList(wild)),
				Detail: fmt.Sprintf("Restrict the host of %s@'%%' to a limited IP range or localhost. Example: RENAME USER %s@'%%' TO %s@LimitedIPRangeOrLocalhost.",
					luser, luser, luser)})
		}
	}

	out = append(out, securityDictionary(ctx, p, passCol)...)
	return out
}

// securityNativeHash is the mysql_native_password hash: '*' and the upper-case hex of
// SHA1(SHA1(password)), as PASSWORD() returns it.
func securityNativeHash(pw string) string {
	a := sha1.Sum([]byte(pw))
	b := sha1.Sum(a[:])
	return "*" + strings.ToUpper(hex.EncodeToString(b[:]))
}

// securityUcfirst is Perl ucfirst.
func securityUcfirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

var securitySpace = regexp.MustCompile(`\s`)

// securityDictionary is the basic password test of security_recommendations.
//
// perl: the Perl version reads the password hashes of mysql_native_password accounts and
// compares them in the client, and for other accounts tries to log in with every password
// of the list through the mysql command line client (FLUSH HOSTS every 100 tries). The login
// attempts are not ported: they send passwords over new connections and fill the host cache.
// Here the hashes of the dictionary go to the server in one read-only query that compares
// them with the stored hashes, so no stored hash leaves the server and no password is sent
// anywhere. Accounts with caching_sha2_password, ed25519 or other salted plugins cannot be
// tested this way and are not tested.
func securityDictionary(ctx context.Context, p *Probe, passCol string) []mytuner.Advice {
	const s = securitySection
	seen := map[string]bool{}
	var hashes []string
	n := 0
	for _, line := range strings.Split(securityBasicPasswords, "\n") {
		pw := securitySpace.ReplaceAllString(line, "")
		if pw == "" {
			continue
		}
		n++
		for _, v := range []string{pw, strings.ToUpper(pw), securityUcfirst(pw)} {
			h := securityNativeHash(v)
			if !seen[h] {
				seen[h] = true
				hashes = append(hashes, my.QuoteLiteral(h))
			}
		}
	}
	list := strings.Join(hashes, ",")
	var q string
	if p.MariaDB() && p.GE(10, 4, 0) {
		q = "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.global_priv WHERE user != '' AND UPPER(JSON_VALUE(Priv, '$.authentication_string')) IN (" + list + ")"
	} else {
		q = "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.user WHERE user != '' AND UPPER(" + passCol + ") IN (" + list + ")"
	}
	weak, err := p.Lines(ctx, q)
	if err != nil {
		return []mytuner.Advice{queryFailed("security.weak-password-query-failed", s, "the password hashes compared with the basic password list", err)}
	}
	// Only a mysql_native_password hash ('*' and 40 hex digits) can be compared.
	var cq string
	if p.MariaDB() && p.GE(10, 4, 0) {
		cq = "SELECT COUNT(*) FROM mysql.global_priv WHERE user != '' AND UPPER(JSON_VALUE(Priv, '$.authentication_string')) REGEXP '^[*][0-9A-F]{40}$'"
	} else {
		cq = "SELECT COUNT(*) FROM mysql.user WHERE user != '' AND UPPER(" + passCol + ") REGEXP '^[*][0-9A-F]{40}$'"
	}
	testable, err := p.One(ctx, cq)
	if err != nil {
		return []mytuner.Advice{queryFailed("security.weak-password-query-failed", s, "the accounts with a mysql_native_password hash", err)}
	}
	if len(weak) == 0 && num(testable) == 0 {
		return []mytuner.Advice{{ID: "security.weak-password-not-tested", Level: mytuner.Info, Section: s, Title: "Basic password list not tested",
			Message: "No account has a mysql_native_password hash, so mytuner compared no password with the basic password list.",
			Detail:  "mytuner cannot test an account with a salted plugin, such as caching_sha2_password or ed25519, without a login. It does not test these accounts."}}
	}
	if len(weak) > 0 {
		weak = securitySorted(weak)
		return []mytuner.Advice{{ID: "security.weak-password", Level: mytuner.Bad, Section: s, Title: "Passwords from the basic list",
			Message: fmt.Sprintf("%d account(s) use a password from the basic password list (as is, upper case or capitalized): %s.", len(weak), securityList(weak)),
			Detail:  "Set a secure password for each of these accounts."}}
	}
	return []mytuner.Advice{{ID: "security.no-weak-password", Level: mytuner.OK, Section: s, Title: "No password from the basic list",
		Message: fmt.Sprintf("No mysql_native_password account (%.0f tested) uses one of the %d passwords of the basic list.", num(testable), n),
		Detail:  "mytuner cannot test an account with a salted plugin, such as caching_sha2_password or ed25519, without a login. It does not test these accounts."}}
}

// securityAuthPlugins is check_auth_plugins.
func securityAuthPlugins(ctx context.Context, p *Probe) []mytuner.Advice {
	const s = securitySection
	var q string
	// perl: also reads the roles. A MariaDB role has no plugin, which made it a weak account.
	// perl: also reads the locked accounts, such as mariadb.sys and mysql.sys. Nobody can log in with them.
	if p.MariaDB() && p.GE(10, 4, 0) {
		q = "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)), JSON_VALUE(Priv, '$.plugin') FROM mysql.global_priv WHERE user != '' AND COALESCE(JSON_VALUE(Priv, '$.is_role'), '') NOT IN ('true', '1') AND NOT JSON_CONTAINS(Priv, 'true', '$.account_locked')"
	} else {
		q = "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)), plugin FROM mysql.user WHERE user != ''"
		if !p.MariaDB() && p.GE(5, 7, 6) {
			q += " AND account_locked = 'N'"
		}
		hasRole, err := securityHasRoleColumn(ctx, p)
		if err != nil {
			return []mytuner.Advice{queryFailed("security.auth-plugins-query-failed", s, "the IS_ROLE column of mysql.user", err)}
		}
		if hasRole {
			q += " AND IS_ROLE = 'N'"
		}
	}
	rows, err := p.Lines(ctx, q)
	if err != nil {
		return []mytuner.Advice{queryFailed("security.auth-plugins-query-failed", s, "the authentication plugin of each account", err)}
	}
	maria := p.MariaDB()
	my80 := p.GE(8, 0, 0) && !maria
	my84 := p.GE(8, 4, 0) && !maria
	my90 := p.GE(9, 0, 0) && !maria

	var old, native, sha256Removed, sha256Deprecated []string
	for _, line := range rows {
		f := strings.SplitN(line, "\t", 2)
		userHost, plugin := f[0], ""
		if len(f) > 1 {
			plugin = f[1]
		}
		// perl: $plugin //= 'mysql_native_password' covers a missing value. An empty plugin
		// of an old server means the native plugin. A NULL plugin says nothing, so the
		// account is not rated.
		if plugin == "NULL" {
			continue
		}
		if plugin == "" {
			plugin = "mysql_native_password"
		}
		switch plugin {
		case "mysql_old_password":
			old = append(old, userHost)
		case "mysql_native_password":
			native = append(native, userHost)
		case "sha256_password":
			if my84 {
				sha256Removed = append(sha256Removed, userHost)
			} else if my80 {
				sha256Deprecated = append(sha256Deprecated, userHost)
			}
		}
	}

	var out []mytuner.Advice
	add := func(a mytuner.Advice) { a.Section = s; out = append(out, a) }
	modern := "caching_sha2_password"
	doc := "https://dev.mysql.com/doc/refman/8.4/en/caching-sha2-pluggable-authentication.html"
	if maria {
		modern = "ed25519, parsec or unix_socket"
		doc = "https://mariadb.com/kb/en/authentication-plugin-ed25519/"
	}
	// @secrec gets one item per account with mysql_old_password, mysql_native_password or
	// (on MySQL 8.0 to 8.3) sha256_password, and one summary item per group. The summary of
	// the insecure accounts covers mysql_native_password and the removed sha256_password.
	if len(old) > 0 {
		p.secrec("security.auth-plugin-old-password", len(old)+1)
		add(mytuner.Advice{ID: "security.auth-plugin-old-password", Level: mytuner.Bad, Title: "Obsolete authentication plugin",
			Message: fmt.Sprintf("%d account(s) use the obsolete, very weak plugin mysql_old_password: %s.", len(old), securityList(old)),
			Detail:  "Migrate these accounts to caching_sha2_password, or to ed25519 or parsec on MariaDB.", DocRef: doc})
	}
	if len(native) > 0 {
		p.secrec("security.auth-plugin-native-password", len(native)+1)
		state := "the SHA-1 based plugin mysql_native_password, which is weak"
		switch {
		case my90:
			state = "mysql_native_password, which MySQL 9.0 removed"
		case my84:
			state = "mysql_native_password, which MySQL 8.4 disables by default and which is weak"
		case my80:
			state = "mysql_native_password, which is deprecated and weak"
		}
		add(mytuner.Advice{ID: "security.auth-plugin-native-password", Level: mytuner.Warn, Title: "Weak authentication plugin",
			Message: fmt.Sprintf("%d account(s) use %s: %s.", len(native), state, securityList(native)),
			Detail:  fmt.Sprintf("Migrate these %d account(s) to %s.", len(native), modern), DocRef: doc})
	}
	if len(sha256Removed) > 0 {
		if len(native) == 0 {
			p.secrec("security.auth-plugin-sha256-removed", 1)
		}
		add(mytuner.Advice{ID: "security.auth-plugin-sha256-removed", Level: mytuner.Warn, Title: "Removed authentication plugin",
			Message: fmt.Sprintf("%d account(s) use sha256_password, which MySQL 8.4 removed and which is insecure: %s.", len(sha256Removed), securityList(sha256Removed)),
			Detail:  fmt.Sprintf("Migrate these %d account(s) to caching_sha2_password.", len(sha256Removed)), DocRef: doc})
	}
	if len(sha256Deprecated) > 0 {
		p.secrec("security.auth-plugin-sha256-deprecated", len(sha256Deprecated)+1)
		add(mytuner.Advice{ID: "security.auth-plugin-sha256-deprecated", Level: mytuner.Warn, Title: "Deprecated authentication plugin",
			Message: fmt.Sprintf("%d account(s) use the deprecated plugin sha256_password: %s.", len(sha256Deprecated), securityList(sha256Deprecated)),
			Detail:  fmt.Sprintf("Migrate these %d account(s) to caching_sha2_password.", len(sha256Deprecated)), DocRef: doc})
	}
	if len(old)+len(native)+len(sha256Removed)+len(sha256Deprecated) == 0 {
		add(mytuner.Advice{ID: "security.auth-plugins-secure", Level: mytuner.OK, Title: "Authentication plugins",
			Message: "No account uses an insecure or deprecated authentication plugin."})
	}
	return out
}

// securityTLSStatus is get_server_tls_status: 1 when the server offers TLS, 0 when it does
// not, -1 when no signal tells. It reads have_ssl, then the session Ssl_cipher, then
// performance_schema.tls_channel_status.
func securityTLSStatus(ctx context.Context, p *Probe) int {
	bool3 := func(v string, yes ...string) int {
		v = strings.ToUpper(strings.TrimSpace(v))
		for _, y := range yes {
			if v == y {
				return 1
			}
		}
		return 0
	}
	if v := p.V("have_ssl"); v != "" {
		return bool3(v, "YES", "ON")
	}
	cipher := securitySessionCipher(ctx, p)
	if cipher != "" && cipher != "NULL" && cipher != "0" {
		return 1
	}
	maria := p.MariaDB() || strings.Contains(strings.ToLower(p.V("version_comment")), "mariadb")
	if !maria && p.V("performance_schema") == "ON" && p.GE(8, 0, 21) {
		ch, err := p.One(ctx, "SELECT VALUE FROM performance_schema.tls_channel_status WHERE CHANNEL = 'mysql_main' AND PROPERTY = 'Enabled'")
		if err == nil && ch != "" {
			return bool3(ch, "YES", "ON", "1", "TRUE")
		}
	}
	return -1
}

// securitySessionCipher returns the Ssl_cipher of this session, "" when the connection is
// not encrypted or the status is missing.
func securitySessionCipher(ctx context.Context, p *Probe) string {
	r, err := p.Query(ctx, "SHOW SESSION STATUS LIKE 'Ssl_cipher'")
	if err != nil || len(r.Rows) == 0 || len(r.Rows[0]) < 2 {
		return ""
	}
	return strings.TrimSpace(r.Rows[0][1])
}

// securityHardening is check_security_2_0.
func securityHardening(ctx context.Context, p *Probe) []mytuner.Advice {
	const s = securitySection
	var out []mytuner.Advice
	// perl: check_security_2_0 repeats the TLS status that ssl_tls_recommendations already gives;
	// the ssl check reports it once.
	if p.V("innodb_redo_log_encrypt") == "ON" {
		out = append(out, mytuner.Advice{ID: "security.redo-log-encrypted", Level: mytuner.OK, Section: s, Title: "Redo log encryption",
			Message: "Encryption at rest is active for the redo log (innodb_redo_log_encrypt is ON).", DocRef: p.docVar("innodb_redo_log_encrypt")})
	}
	return out
}
