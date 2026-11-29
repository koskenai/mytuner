package checks

// Ported from ssl_tls_recommendations, audit_tls_ciphers_protocols, check_local_certificates
// and check_remote_user_ssl of MySQLTuner-perl.

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// SSLCheck looks at the encryption of this session, the TLS support of the server, the
// TLS versions and ciphers it accepts, its certificates and the remote accounts that do
// not require TLS.
type SSLCheck struct{}

func init() { register(SSLCheck{}) }

func (SSLCheck) Name() string { return "ssl" }

const sslSection = "SSL/TLS"

func (SSLCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const s = sslSection
	if p.LocalOnly {
		return []mytuner.Advice{{ID: "ssl.local-only", Level: mytuner.Info, Section: s, Title: "TLS checks skipped",
			Message: "The server listens on localhost only, so the TLS checks do not apply.",
			DocRef:  "https://dev.mysql.com/doc/refman/8.4/en/server-options.html#option_mysqld_skip-networking"}}
	}
	var out []mytuner.Advice
	add := func(a mytuner.Advice) { a.Section = s; out = append(out, a) }

	// Encryption of this session.
	if r, err := p.Query(ctx, "SHOW SESSION STATUS LIKE 'Ssl_cipher'"); err != nil {
		out = append(out, queryFailed("ssl.session-cipher-query-failed", s, "the session status Ssl_cipher", err))
	} else if len(r.Rows) > 0 && len(r.Rows[0]) > 1 {
		c := strings.TrimSpace(r.Rows[0][1])
		if c == "" || c == "NULL" || c == "0" {
			// perl: badprint and an item of @secrec. The session of mytuner is not the TLS
			// state of the server, which the next advice rates, so this is Info and does not
			// count in the health score.
			add(mytuner.Advice{ID: "ssl.session-unencrypted", Level: mytuner.Info, Title: "Connection not encrypted",
				Message: "The connection of mytuner to the server is not encrypted.",
				Detail:  "Use TLS for all connections to the server."})
		} else {
			add(mytuner.Advice{ID: "ssl.session-encrypted", Level: mytuner.OK, Title: "Connection encrypted",
				Message: fmt.Sprintf("The connection of mytuner to the server uses the cipher %s.", c)})
		}
	}

	// TLS support of the server (have_ssl is gone in MySQL 8.4, so other signals follow).
	st := securityTLSStatus(ctx, p)
	switch st {
	case 0:
		p.secrec("ssl.server-ssl-disabled", 2) // perl: check_security_2_0 pushes it too
		add(mytuner.Advice{ID: "ssl.server-ssl-disabled", Level: mytuner.Bad, Title: "TLS disabled on the server",
			Message: "The server does not support TLS. Every connection is in clear text.",
			Detail:  "Enable TLS on the server (see have_ssl).", DocRef: p.docVar("have_ssl")})
	case 1:
		add(mytuner.Advice{ID: "ssl.server-ssl-enabled", Level: mytuner.OK, Title: "TLS enabled on the server",
			Message: "The server supports TLS."})
	}

	if p.VHas("require_secure_transport") {
		if p.V("require_secure_transport") == "OFF" {
			p.secrec("ssl.require-secure-transport-off", 1)
			add(mytuner.Advice{ID: "ssl.require-secure-transport-off", Level: mytuner.Warn, Title: "Unencrypted connections allowed",
				Message: "require_secure_transport is OFF, so clients may connect without TLS.",
				Detail:  "Set require_secure_transport = ON to force TLS on every connection.", DocRef: p.docVar("require_secure_transport")})
		} else {
			add(mytuner.Advice{ID: "ssl.require-secure-transport-on", Level: mytuner.OK, Title: "TLS required",
				Message: fmt.Sprintf("require_secure_transport is %s.", p.V("require_secure_transport")), DocRef: p.docVar("require_secure_transport")})
		}
	}

	if p.VHas("tls_version") {
		tv := p.V("tls_version")
		// perl: Perl looks for "TLSv1.0" or "TLSv1.1" in the text, but the servers name
		// TLS 1.0 "TLSv1", so tls_version = 'TLSv1,TLSv1.2' passed as secure. Each entry is
		// matched as audit_tls_ciphers_protocols does.
		old := false
		for _, v := range regexp.MustCompile(`\s*,\s*`).Split(strings.TrimSpace(tv), -1) {
			if sslOldTLS.MatchString(v) {
				old = true
			}
		}
		modern := regexp.MustCompile(`TLSv1\.[23]`).MatchString(tv)
		if old {
			p.secrec("ssl.tls-insecure-versions", 1)
			add(mytuner.Advice{ID: "ssl.tls-insecure-versions", Level: mytuner.Warn, Title: "Insecure TLS versions",
				Message: fmt.Sprintf("tls_version is %s, which includes TLSv1.0 or TLSv1.1.", tv),
				Detail:  "Disable TLSv1.0 and TLSv1.1. Set tls_version = 'TLSv1.2,TLSv1.3'.", DocRef: p.docVar("tls_version")})
		}
		if !modern {
			p.secrec("ssl.tls-no-modern-version", 1)
			add(mytuner.Advice{ID: "ssl.tls-no-modern-version", Level: mytuner.Warn, Title: "No modern TLS version",
				Message: fmt.Sprintf("tls_version is %s, which has neither TLSv1.2 nor TLSv1.3.", dash(tv)),
				Detail:  "Enable TLSv1.2 or TLSv1.3.", DocRef: p.docVar("tls_version")})
		}
		if modern && !old {
			add(mytuner.Advice{ID: "ssl.tls-secure-versions", Level: mytuner.OK, Title: "Secure TLS versions",
				Message: fmt.Sprintf("Only secure TLS versions are enabled: %s.", tv), DocRef: p.docVar("tls_version")})
		}
	}

	// audit_tls_ciphers_protocols. Its protocol finding is reported in Perl only when
	// tls_version is not defined, but the audit then gets an empty tls_version and finds
	// nothing, so only the cipher finding can show.
	haveSSL := p.V("have_ssl")
	if !p.VHas("have_ssl") {
		haveSSL = "DISABLED"
		if st == 1 {
			haveSSL = "YES"
		}
	}
	if weak := sslWeakCiphers(haveSSL, p.V("ssl_cipher")); len(weak) > 0 {
		p.secrec("ssl.weak-ciphers", 1)
		add(mytuner.Advice{ID: "ssl.weak-ciphers", Level: mytuner.Warn, Title: "Weak TLS ciphers",
			Message: fmt.Sprintf("ssl_cipher allows weak or vulnerable ciphers: %s.", strings.Join(weak, ", ")),
			Detail:  "Set ssl_cipher to strong AEAD/GCM ciphers, for example ECDHE-ECDSA-AES128-GCM-SHA256:ECDHE-RSA-AES128-GCM-SHA256.",
			DocRef:  p.docVar("ssl_cipher")})
	}

	// Certificates.
	if p.V("ssl_cert") == "" && p.V("ssl_key") == "" {
		hs := p.V("have_ssl")
		if p.GE(11, 4, 0) && p.MariaDB() && (hs == "YES" || hs == "ON") {
			add(mytuner.Advice{ID: "ssl.mariadb-zero-config-tls", Level: mytuner.OK, Title: "Zero-configuration TLS",
				Message: "TLS is active without ssl_cert or ssl_key. MariaDB uses zero-configuration TLS."})
		} else {
			p.secrec("ssl.no-certificates", 1)
			add(mytuner.Advice{ID: "ssl.no-certificates", Level: mytuner.Warn, Title: "No TLS certificate",
				Message: "ssl_cert and ssl_key are empty, so no TLS certificate is configured.",
				Detail:  "Configure ssl_cert, ssl_key and ssl_ca to enable encrypted connections.", DocRef: p.docVar("ssl_cert")})
		}
	} else {
		out = append(out, sslLocalCertificates(p)...)
	}

	out = append(out, sslRemoteUsers(ctx, p)...)
	return out
}

var (
	sslOldTLS     = regexp.MustCompile(`(?i)^TLSv1(?:\.[01])?$`)
	sslWeakPrefix = regexp.MustCompile(`(?i)^(?:RC4|DES|3DES|MD5|EXPORT|NULL|ADH)`)
	sslWeakInner  = regexp.MustCompile(`(?i)(?:-RC4|-MD5|-DES)`)
)

// sslWeakCiphers is the cipher part of audit_tls_ciphers_protocols.
func sslWeakCiphers(haveSSL, cipher string) []string {
	switch strings.ToUpper(strings.TrimSpace(haveSSL)) {
	case "1", "ON", "YES", "TRUE", "ENABLE", "ENABLED":
	default:
		return nil
	}
	var weak []string
	for _, c := range regexp.MustCompile(`[:,]`).Split(cipher, -1) {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if sslWeakPrefix.MatchString(c) || sslWeakInner.MatchString(c) {
			weak = append(weak, c)
		}
	}
	return weak
}

// sslResolve makes a path of a server variable absolute. The server reads relative
// paths from its data directory.
func sslResolve(p *Probe, path string) string {
	if filepath.IsAbs(path) || p.V("datadir") == "" {
		return filepath.Clean(path)
	}
	return filepath.Join(p.V("datadir"), path)
}

// sslLocalCertificates is check_local_certificates. It reads the files only when the
// server runs on this host.
func sslLocalCertificates(p *Probe) []mytuner.Advice {
	const s = sslSection
	if !p.Local {
		return []mytuner.Advice{{ID: "ssl.certificates-not-read", Level: mytuner.Info, Section: s, Title: "Certificate files not read",
			Message: "The server is not on this host, so mytuner did not read its certificate files.",
			Detail:  "Run mytuner on the database host with -os-inspect to check the expiry dates."}}
	}
	var out []mytuner.Advice
	add := func(a mytuner.Advice) { a.Section = s; out = append(out, a) }
	certs := []struct{ v, desc string }{{"ssl_cert", "Public certificate"}, {"ssl_ca", "CA certificate"}}
	for _, c := range certs {
		raw := p.V(c.v)
		if raw == "" {
			continue
		}
		// perl: Perl tests a relative path against its own working directory; the server
		// reads it from the data directory, so it is resolved there.
		path := sslResolve(p, raw)
		inDatadir := false
		if dd := p.V("datadir"); dd != "" {
			absDD, err := filepath.EvalSymlinks(dd)
			if err != nil {
				absDD = dd
			}
			absP, err := filepath.EvalSymlinks(path)
			if err != nil {
				absP = path
			}
			inDatadir = strings.HasPrefix(absP, absDD) || strings.HasPrefix(path, filepath.Clean(dd))
		}
		data, err := sslReadCertFile(p.Path(path))
		if err != nil {
			missing := os.IsNotExist(err)
			what := "is not readable"
			if missing {
				what = "does not exist"
			}
			switch {
			case inDatadir && missing:
				add(mytuner.Advice{ID: "ssl.certificate-missing-datadir", Level: mytuner.Info, Title: c.desc + " not found",
					Message: fmt.Sprintf("%s file %s (%s) is not in the data directory or is not accessible. mytuner did not check it.", c.desc, path, c.v)})
			case inDatadir:
				add(mytuner.Advice{ID: "ssl.certificate-unreadable-datadir", Level: mytuner.Info, Title: c.desc + " not readable",
					Message: fmt.Sprintf("%s file %s (%s) in the data directory is not readable. mytuner did not check it.", c.desc, path, c.v)})
			case missing:
				add(mytuner.Advice{ID: "ssl.certificate-missing", Level: mytuner.Warn, Title: c.desc + " not found",
					Message: fmt.Sprintf("%s file %s (%s) %s.", c.desc, path, c.v, what), DocRef: p.docVar(c.v)})
			default:
				add(mytuner.Advice{ID: "ssl.certificate-unreadable", Level: mytuner.Warn, Title: c.desc + " not readable",
					Message: fmt.Sprintf("%s file %s (%s) %s: %v.", c.desc, path, c.v, what, err), DocRef: p.docVar(c.v)})
			}
			continue
		}
		var cert *x509.Certificate
		for rest := data; ; {
			var b *pem.Block
			b, rest = pem.Decode(rest)
			if b == nil {
				break
			}
			if b.Type == "CERTIFICATE" {
				cert, _ = x509.ParseCertificate(b.Bytes)
				break
			}
		}
		if cert == nil {
			// perl: openssl failing to read the file prints nothing in Perl.
			add(mytuner.Advice{ID: "ssl.certificate-unparsable", Level: mytuner.Info, Title: c.desc + " not parsed",
				Message: fmt.Sprintf("%s file %s holds no readable PEM certificate, so its expiry date is unknown.", c.desc, path)})
			continue
		}
		end := cert.NotAfter.UTC()
		left := end.Sub(p.now()).Hours() / 24
		days := int(left)
		when := end.Format("Jan _2 15:04:05 2006 MST")
		switch {
		// perl: days_left is int((expire - now) / 86400), so a certificate that expired less
		// than a day ago counted as valid with 0 days left. It is expired here.
		case left < 0:
			p.secrec("ssl.certificate-expired", 1)
			add(mytuner.Advice{ID: "ssl.certificate-expired", Level: mytuner.Bad, Title: c.desc + " expired",
				Message: fmt.Sprintf("%s %s expired on %s (%d days ago).", c.desc, path, when, int(math.Ceil(-left))),
				Detail:  fmt.Sprintf("Renew the expired %s: %s.", strings.ToLower(c.desc), path), DocRef: p.docVar(c.v)})
		case days < 30:
			p.secrec("ssl.certificate-expires-soon", 1)
			add(mytuner.Advice{ID: "ssl.certificate-expires-soon", Level: mytuner.Warn, Title: c.desc + " expires soon",
				Message: fmt.Sprintf("%s %s expires on %s (%d days left).", c.desc, path, when, days),
				Detail:  fmt.Sprintf("Renew the %s soon: %s.", strings.ToLower(c.desc), path), DocRef: p.docVar(c.v)})
		default:
			add(mytuner.Advice{ID: "ssl.certificate-valid", Level: mytuner.OK, Title: c.desc + " valid",
				Message: fmt.Sprintf("%s %s is valid until %s (%d days left).", c.desc, path, when, days)})
		}
	}
	return out
}

// sslMaxCertFile is the largest certificate file that sslReadCertFile reads.
const sslMaxCertFile = 1 << 20

// sslReadCertFile reads a certificate file. The path comes from the server, so the file
// must be a regular file of at most 1 MiB.
func sslReadCertFile(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, sslMaxCertFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > sslMaxCertFile {
		return nil, fmt.Errorf("%s is larger than 1 MiB", path)
	}
	return data, nil
}

// sslRemoteUsers is check_remote_user_ssl.
func sslRemoteUsers(ctx context.Context, p *Probe) []mytuner.Advice {
	const s = sslSection
	// perl: warns about the remote accounts also when require_secure_transport is ON, which
	// forces TLS on every TCP connection.
	if on(p.V("require_secure_transport")) {
		return []mytuner.Advice{{ID: "ssl.remote-users-ssl-required", Level: mytuner.OK, Section: s, Title: "Remote accounts require TLS",
			Message: "require_secure_transport is ON, so every remote account must use TLS."}}
	}
	var q string
	if p.MariaDB() && p.GE(10, 4, 0) {
		// perl: Perl tests JSON_VALUE(Priv, '$.ssl_type') = '', but MariaDB stores ssl_type as
		// a number (0 = none) and leaves it out for accounts without REQUIRE, so the test never
		// matched and every remote account looked safe. A missing value or 0 means no TLS
		// requirement, as in the mysql.user view of MariaDB.
		q = "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.global_priv WHERE host NOT IN ('localhost', '127.0.0.1', '::1') AND IFNULL(JSON_VALUE(Priv, '$.ssl_type'), '0') IN ('0', '') AND COALESCE(JSON_VALUE(Priv, '$.is_role'), '') NOT IN ('true', '1')"
	} else {
		extra := ""
		hasRole, err := securityHasRoleColumn(ctx, p)
		if err != nil {
			return []mytuner.Advice{queryFailed("ssl.role-column-query-failed", s, "the IS_ROLE column of mysql.user", err)}
		}
		if hasRole {
			extra = " AND IS_ROLE = 'N'"
		}
		// perl: MySQL 8.0 stores a role as a locked account, often with host '%'. A locked
		// account cannot log in, so it is left out.
		if !p.MariaDB() && p.GE(8, 0, 0) {
			extra += " AND account_locked = 'N'"
		}
		q = "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.user WHERE host NOT IN ('localhost', '127.0.0.1', '::1') AND (ssl_type = 'NONE' OR ssl_type = '')" + extra
	}
	users, err := p.Lines(ctx, q)
	if err != nil {
		return []mytuner.Advice{queryFailed("ssl.remote-users-query-failed", s, "the remote accounts without a TLS requirement", err)}
	}
	if len(users) > 0 {
		users = securitySorted(users)
		p.secrec("ssl.remote-users-without-ssl", 1)
		return []mytuner.Advice{{ID: "ssl.remote-users-without-ssl", Level: mytuner.Warn, Section: s, Title: "Remote accounts without TLS",
			Message: fmt.Sprintf("%d account(s) can connect remotely without TLS: %s.", len(users), securityList(users)),
			Detail:  "Require TLS for the remote accounts with ALTER USER ... REQUIRE SSL."}}
	}
	return []mytuner.Advice{{ID: "ssl.remote-users-ssl-required", Level: mytuner.OK, Section: s, Title: "Remote accounts require TLS",
		Message: "Every remote account requires TLS, or there are no remote accounts."}}
}
