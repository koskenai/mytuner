package my

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Version is the parsed server version.
type Version struct {
	Raw     string // VERSION(), such as 10.11.6-MariaDB-0+deb12u1-log
	Comment string // version_comment
	Major   int
	Minor   int
	Patch   int
	MariaDB bool
	Percona bool
}

var otherProduct = regexp.MustCompile(`mysql|percona|oracle|aurora`)

var versionNum = regexp.MustCompile(`^(\d+)(?:\.(\d+))?(?:\.(\d+))?`)

// ParseVersion reads VERSION() and version_comment. MariaDB before 11 behind a
// MySQL 5.5 replication prefix ("5.5.5-10.6.12-MariaDB") reports its real version.
func ParseVersion(raw, comment string) Version {
	v := Version{Raw: raw, Comment: comment}
	s := strings.TrimPrefix(raw, "5.5.5-")
	if m := versionNum.FindStringSubmatch(s); m != nil {
		v.Major, _ = strconv.Atoi(m[1])
		v.Minor, _ = strconv.Atoi(m[2])
		v.Patch, _ = strconv.Atoi(m[3])
	}
	low := strings.ToLower(raw + " " + comment)
	v.MariaDB = strings.Contains(low, "mariadb")
	v.Percona = strings.Contains(low, "percona")
	// The last test of is_mariadb: a build without a product name in VERSION() or
	// version_comment is MariaDB when its major version is 10 to 25.
	if !v.MariaDB && !otherProduct.MatchString(low) {
		v.MariaDB = v.Major >= 10 && v.Major < 26
	}
	return v
}

// GE reports whether the version is at least maj.min.patch (mysql_version_ge).
func (v Version) GE(maj, min, patch int) bool {
	if v.Major != maj {
		return v.Major > maj
	}
	if v.Minor != min {
		return v.Minor > min
	}
	return v.Patch >= patch
}

// LE reports whether the version is at most maj.min.patch (mysql_version_le).
func (v Version) LE(maj, min, patch int) bool {
	if v.Major != maj {
		return v.Major < maj
	}
	if v.Minor != min {
		return v.Minor < min
	}
	return v.Patch <= patch
}

// EQ reports whether major and minor match, and patch too when patch >= 0 (mysql_version_eq).
func (v Version) EQ(maj, min, patch int) bool {
	return v.Major == maj && v.Minor == min && (patch < 0 || v.Patch == patch)
}

// Product is MariaDB, Percona Server or MySQL.
func (v Version) Product() string {
	switch {
	case v.MariaDB:
		return "MariaDB"
	case v.Percona:
		return "Percona Server"
	default:
		return "MySQL"
	}
}

func (v Version) String() string {
	return fmt.Sprintf("%s %d.%d.%d", v.Product(), v.Major, v.Minor, v.Patch)
}
