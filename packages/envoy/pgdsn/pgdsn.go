package pgdsn

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/pgdsn/dsntext"
)

func ConnectError(setting, dsn string, err error) error {
	var unparsed *pgconn.ParseConfigError
	switch {
	case dsntext.Refusal(setting, dsn) != nil:
		return &connectError{text: "connect to " + spilledAddress + ": the driver's error is not printed: it names the host, the database or a parameter's name, and part of the DSN's credential stands there", err: err}
	case errors.As(err, &unparsed):
		return &connectError{text: "connect to Postgres: " + setting + " cannot be parsed as a Postgres DSN; the driver's error is not printed, since it quotes the DSN", err: err}
	}
	address, password := target(dsn)
	secrets := append(dsntext.Passwords(dsn), password)
	if slices.ContainsFunc(secrets, func(secret string) bool { return !utf8.ValidString(secret) }) {
		return &connectError{text: "connect to Postgres at " + address + ": the driver's error is not printed: the password of this connection is not valid UTF-8, so it cannot be masked there; if " + setting + " is a URL that holds it, write its \"%\" as %25", err: err}
	}
	return &connectError{text: fmt.Sprintf("connect to Postgres at %s: %s", address, redactPassword(err.Error(), secrets)), err: err}
}

const spilledAddress = "the configured Postgres"

type connectError struct {
	text string
	err  error
}

func (e *connectError) Error() string { return e.text }
func (e *connectError) Unwrap() error { return e.err }

func redactPassword(detail string, secrets []string) string {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		after := regexp.MustCompile(`(?i)(password\s*=\s*)` + regexp.QuoteMeta(secret))
		detail = after.ReplaceAllString(detail, "${1}xxxxx")
		detail = strings.ReplaceAll(detail, ":"+secret+"@", ":xxxxx@")
	}
	return passwordSetting.ReplaceAllString(detail, "${1}xxxxx")
}

var passwordSetting = regexp.MustCompile(`(?i)(password\s*=\s*)(?:'(?:''|\\[\s\S]|[^'\\])*'?|"(?:""|\\[\s\S]|[^"\\])*"?|(?:\\[\s\S]|[^\s'"` + "`" + `\\])*)(?:['"` + "`" + `]*[^\s'"` + "`" + `][\s\S]*)?`)

func target(dsn string) (string, string) {
	if config, err := pgconn.ParseConfig(dsn); err == nil && config.Host != "" {
		return net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port))), config.Password
	}
	if parsed, err := url.Parse(dsn); err == nil && parsed.Host != "" {
		password, _ := parsed.User.Password()
		return parsed.Host, password
	}
	return spilledAddress, ""
}
