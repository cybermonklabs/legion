package storetest

import (
	"errors"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/pgdsn"
)

// PostgresCommand gives tool, a PostgreSQL client such as pg_dump, pg_restore or psql, the
// database URL at as --dbname, without its passwords, then args. The effective password goes in
// PGPASSWORD, as packages/envoy/scripts/lib/pg-url.sh hands a URL to a client. A URL with no
// password leaves the inherited PGPASSWORD alone; an empty query password overrides it.
// The URL is a string because net/url cannot represent every libpq URL without changing it.
// A URL with a remaining password fails the test without printing it or returning a command.
func PostgresCommand(t testing.TB, at string, tool string, args ...string) *exec.Cmd {
	t.Helper()
	bare, password, given, err := splitPostgresURL(at)
	if err != nil {
		t.Fatal(err)
	}
	if pgdsn.URLHasPassword(bare) {
		t.Fatal(postgresURLRefused("a password remains in the URL"))
	}
	command := exec.Command(tool, append([]string{"--dbname=" + bare}, args...)...)
	command.Env = os.Environ()
	if given {
		command.Env = append(command.Env, "PGPASSWORD="+password)
	}
	return command
}

func splitPostgresURL(at string) (bare, password string, given bool, err error) {
	scheme, rest, ok := strings.Cut(at, "://")
	if !ok || (scheme != "postgres" && scheme != "postgresql") {
		return "", "", false, postgresURLRefused("it is not a postgres:// or postgresql:// URL")
	}
	beforeQuery, _, _ := strings.Cut(rest, "?")
	if _, pastSlash, slash := strings.Cut(beforeQuery, "/"); slash && strings.Contains(pastSlash, "@") {
		return "", "", false, postgresURLRefused("an @ sits between the first / and the ?")
	}
	user, location := "", rest
	beforeSlash, _, _ := strings.Cut(rest, "/")
	if strings.Contains(beforeSlash, "@") {
		credentials, hosts, _ := strings.Cut(rest, "@")
		location = hosts
		user = credentials + "@"
		if name, encoded, colon := strings.Cut(credentials, ":"); colon && encoded != "" {
			password, ok = postgresURLDecode(encoded)
			if !ok {
				return "", "", false, postgresURLRefused("its password holds a % that starts no %XX escape, or %00")
			}
			user, given = name+"@", true
		}
	}
	hostEnd := strings.IndexAny(location, "/?")
	if hostEnd < 0 {
		hostEnd = len(location)
	}
	if strings.Contains(location[:hostEnd], "@") {
		return "", "", false, postgresURLRefused("a host holds a raw @")
	}

	tail := location
	for {
		if strings.HasPrefix(tail, "[") {
			close := strings.IndexByte(tail, ']')
			if close < 0 {
				return "", "", false, postgresURLRefused("a host's [ has no ]")
			}
			tail = tail[close+1:]
		} else {
			tail = postgresURLTail(tail, ":/?,")
		}
		if strings.HasPrefix(tail, ":") {
			tail = postgresURLTail(tail[1:], "/?,")
		}
		if !strings.HasPrefix(tail, ",") {
			break
		}
		tail = tail[1:]
	}
	if tail != "" && tail[0] != '/' && tail[0] != '?' {
		return "", "", false, postgresURLRefused("a host's ] is followed by something other than :, /, ? or ,")
	}
	if strings.HasPrefix(tail, "/") {
		tail = postgresURLTail(tail, "?")
	}
	head := location[:len(location)-len(tail)]

	query := strings.TrimPrefix(tail, "?")
	var kept strings.Builder
	removed, keptCount, offset := false, 0, 0
	for param := range strings.SplitSeq(query, "&") {
		key, value, equals := strings.Cut(param, "=")
		if decoded, valid := postgresURLDecode(key); equals && valid && decoded == "password" {
			password, ok = postgresURLDecode(value)
			if !ok {
				return "", "", false, postgresURLRefused("its query string's password holds a % that starts no %XX escape, or %00")
			}
			if !removed && offset > 0 {
				kept.WriteString(query[:offset-1])
			}
			given, removed = true, true
		} else {
			if removed {
				if keptCount > 0 {
					kept.WriteByte('&')
				}
				kept.WriteString(param)
			}
			keptCount++
		}
		offset += len(param) + 1
	}
	if removed {
		tail = ""
		if keptCount > 0 {
			tail = "?" + kept.String()
		}
	}
	return scheme + "://" + user + head + tail, password, given, nil
}

func postgresURLTail(text, delimiters string) string {
	if index := strings.IndexAny(text, delimiters); index >= 0 {
		return text[index:]
	}
	return ""
}

func postgresURLDecode(text string) (string, bool) {
	if strings.Contains(text, "%00") {
		return "", false
	}
	decoded, err := url.PathUnescape(text)
	return decoded, err == nil
}

func postgresURLRefused(fault string) error {
	return errors.New("refused a Postgres URL: " + fault + " (the URL is not printed)")
}
