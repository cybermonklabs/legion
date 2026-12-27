package pgdsn

import (
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"
)

func Refusal(setting, dsn string) error {
	switch refusalOf(dsn) {
	case atPast:
		return fmt.Errorf("%s cannot be read: it holds an \"@\" after its user name and password, where Postgres reads"+
			" part of its user name, password or database name as its host, port, database or query and prints it;"+
			" write each \"@\" in a password, a user name or a query value other than a database name as %%40, and a \"/\" in a"+
			" password as %%2F; a database name holds no \"@\"", setting)
	case schemeMistyped:
		return fmt.Errorf("%s cannot be read: it names the postgres scheme but does not begin with postgres:// or postgresql://"+
			" in lower case, with nothing before it, so Postgres would read it as one keyword setting and can print it whole;"+
			" write the scheme as postgres:// or postgresql://", setting)
	case keyMalformed:
		return fmt.Errorf("%s cannot be read: it is no postgres:// or postgresql:// URL, and a key of it holds a character"+
			" no keyword or parameter name has (only ASCII letters, digits, \"_\", \".\" and, after the first, \"$\"), so Postgres"+
			" would send that key to the server as a parameter's name and can print it whole; write the DSN as a postgres:// URL"+
			" or as keyword=value pairs", setting)
	case queryKeyMalformed:
		return fmt.Errorf("%s cannot be read: a key of its query holds a character no keyword or parameter name has (only"+
			" ASCII letters, digits, \"_\", \".\" and, after the first, \"$\"), which Postgres sends the server as a parameter's"+
			" name and the server can print whole; name each setting of the query by its keyword", setting)
	case valueHoldsURLCredential:
		return fmt.Errorf("%s cannot be read: a value of it other than a password holds a URL with a user name or a password"+
			" (\"://\" and then an \"@\" anywhere after it, since a password can hold a \"/\", \"?\", \"#\" or space), which"+
			" Postgres can print whole, as the server prints a setting's value it refuses; give the setting no credential", setting)
	case valueHoldsURL:
		return fmt.Errorf("%s cannot be read: a value of it other than a password, its user, database, host or hostaddr,"+
			" holds \"://\", a URL, which Postgres does not read as one and prints whole, a password in it included; write the"+
			" DSN as a postgres:// URL, or give the database, the user and the host by name", setting)
	case userHoldsColon:
		return fmt.Errorf("%s cannot be read: its user holds a \":\", where a password written after the user name stands,"+
			" and Postgres prints the user; write the password as password= and the user alone", setting)
	case hostHoldsCredential:
		return fmt.Errorf("%s cannot be read: its host or hostaddr holds an \"@\", an \"=\", or a \":\" in an entry that is"+
			" no IP address or socket directory, where a user name and password written before the host, or a password="+
			" with no space before it, stand, and Postgres prints the host; write user= and password= apart from the host", setting)
	case databaseHoldsAt:
		return fmt.Errorf("%s cannot be read: its database name holds an \"@\", where a user name and password written"+
			" before a host stand, and Postgres prints the database name; give the database by its name alone, and the"+
			" user, the password and the host apart", setting)
	}
	return nil
}

type refusal int

const (
	kept refusal = iota
	atPast
	schemeMistyped
	keyMalformed
	queryKeyMalformed
	valueHoldsURLCredential
	valueHoldsURL
	userHoldsColon
	hostHoldsCredential
	databaseHoldsAt
)

func refusalOf(dsn string) refusal {
	if _, _, _, isURL := cutURL(dsn); isURL {
		if atPastUserinfo(dsn) {
			return atPast
		}
		settings := urlSettings(dsn)
		for _, setting := range settings {
			if !keywordShape.MatchString(setting.key) {
				return queryKeyMalformed
			}
		}
		return printedRefusal(settings)
	}
	if trimmed := strings.ToLower(strings.TrimLeftFunc(dsn, unicode.IsSpace)); strings.HasPrefix(trimmed, "postgres:") || strings.HasPrefix(trimmed, "postgresql:") {
		return schemeMistyped
	}
	settings := keywordSettings(dsn)
	for _, setting := range settings {
		if !keywordShape.MatchString(setting.key) {
			return keyMalformed
		}
	}
	return printedRefusal(settings)
}

func printedRefusal(settings []keywordSetting) refusal {
	for _, setting := range settings {
		key, value := setting.key, setting.value
		switch {
		case isPasswordKey(key):
			continue
		case key == "user" || key == "dbname" || key == "database" || key == "host" || key == "hostaddr":
		default:
			if urlCredential.MatchString(value) {
				return valueHoldsURLCredential
			}
			continue
		}
		switch {
		case strings.Contains(value, "://"):
			return valueHoldsURL
		case key == "user" && strings.Contains(value, ":"):
			return userHoldsColon
		case (key == "host" || key == "hostaddr") && !hostList(value):
			return hostHoldsCredential
		case (key == "dbname" || key == "database") && strings.Contains(value, "@"):
			return databaseHoldsAt
		}
	}
	return kept
}

var urlCredential = regexp.MustCompile(`(?s)://.*@`)

func hostList(value string) bool {
	if strings.ContainsAny(value, "@=") {
		return false
	}
	for _, entry := range strings.Split(value, ",") {
		if !strings.Contains(entry, ":") || strings.HasPrefix(entry, "/") {
			continue
		}
		if _, err := netip.ParseAddr(entry); err != nil {
			return false
		}
	}
	return true
}

var keywordShape = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.$]*$`)

type keywordSetting struct{ key, value string }

func keywordSettings(dsn string) []keywordSetting {
	const space = " \t\n\r\v\f"
	var settings []keywordSetting
	s := strings.TrimLeft(dsn, space)
	for s != "" {
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			return append(settings, keywordSetting{key: strings.Trim(s, space)})
		}
		key := strings.Trim(s[:eq], space)
		s = strings.TrimLeft(s[eq+1:], space)
		var value strings.Builder
		if strings.HasPrefix(s, "'") {
			s = s[1:]
			end := 0
			for ; end < len(s) && s[end] != '\''; end++ {
				if s[end] == '\\' && end+1 < len(s) {
					end++
				}
				value.WriteByte(s[end])
			}
			if end == len(s) {
				return append(settings, keywordSetting{key: key, value: value.String()})
			}
			s = s[end+1:]
		} else {
			end := 0
			for ; end < len(s) && !strings.ContainsRune(space, rune(s[end])); end++ {
				if s[end] == '\\' {
					end++
					if end == len(s) {
						break
					}
				}
				value.WriteByte(s[end])
			}
			s = s[end:]
		}
		settings = append(settings, keywordSetting{key: key, value: value.String()})
		s = strings.TrimLeft(s, space)
	}
	return settings
}

func urlSettings(dsn string) []keywordSetting {
	userinfo, hasUserinfo, rest, _ := cutURL(dsn)
	var settings []keywordSetting
	if hasUserinfo {
		user, password, _ := strings.Cut(userinfo, ":")
		settings = append(settings, keywordSetting{"user", urlDecoded(user)}, keywordSetting{"password", urlDecoded(password)})
	}
	var hosts []string
	for {
		if after, bracketed := strings.CutPrefix(rest, "["); bracketed {
			host, tail, _ := strings.Cut(after, "]")
			hosts, rest = append(hosts, host), tail
		} else {
			end := strings.IndexAny(rest, ":/?,")
			if end < 0 {
				end = len(rest)
			}
			hosts, rest = append(hosts, rest[:end]), rest[end:]
		}
		if strings.HasPrefix(rest, ":") {
			end := strings.IndexAny(rest, "/?,")
			if end < 0 {
				end = len(rest)
			}
			rest = rest[end:]
		}
		next, more := strings.CutPrefix(rest, ",")
		if !more {
			break
		}
		rest = next
	}
	settings = append(settings, keywordSetting{"host", urlDecoded(strings.Join(hosts, ","))})
	if path, ok := strings.CutPrefix(rest, "/"); ok {
		database, query, hasQuery := strings.Cut(path, "?")
		settings = append(settings, keywordSetting{"database", urlDecoded(database)})
		rest = ""
		if hasQuery {
			rest = "?" + query
		}
	}
	if query, ok := strings.CutPrefix(rest, "?"); ok && query != "" {
		for _, pair := range strings.Split(strings.TrimSuffix(query, "&"), "&") {
			key, value, _ := strings.Cut(pair, "=")
			settings = append(settings, keywordSetting{urlDecoded(key), urlDecoded(value)})
		}
	}
	return settings
}

func urlDecoded(part string) string {
	part = strings.Trim(part, " ")
	if decoded, err := url.PathUnescape(part); err == nil {
		return decoded
	}
	return part
}

func atPastUserinfo(dsn string) bool {
	_, _, rest, isURL := cutURL(dsn)
	return isURL && strings.Contains(rest, "@")
}

func cutURL(dsn string) (userinfo string, hasUserinfo bool, rest string, isURL bool) {
	rest, isURL = strings.CutPrefix(dsn, "postgresql://")
	if !isURL {
		if rest, isURL = strings.CutPrefix(dsn, "postgres://"); !isURL {
			return "", false, "", false
		}
	}
	if i := strings.IndexAny(rest, "@/"); i >= 0 && rest[i] == '@' {
		return rest[:i], true, rest[i+1:], true
	}
	return "", false, rest, true
}

func Setting(dsn, key string) string {
	var settings []keywordSetting
	if _, _, _, isURL := cutURL(dsn); isURL {
		settings = urlSettings(dsn)
	} else {
		settings = keywordSettings(dsn)
	}
	value := ""
	for _, setting := range settings {
		if setting.key == key {
			value = setting.value
		}
	}
	return value
}

func URLHasPassword(dsn string) bool {
	_, _, rest, isURL := cutURL(dsn)
	if !isURL {
		return false
	}
	if hosts, _, _ := strings.Cut(rest, "/"); strings.Contains(hosts, "@") {
		return true
	}
	settings := urlSettings(dsn)
	if _, query, asked := strings.Cut(dsn, "?"); asked {
		for _, pair := range strings.Split(query, "&") {
			key, value, _ := strings.Cut(pair, "=")
			settings = append(settings, keywordSetting{urlDecoded(key), urlDecoded(value)})
		}
	}
	for _, setting := range settings {
		if isPasswordKey(setting.key) && setting.value != "" {
			return true
		}
	}
	return false
}

// SetRuntimeParam sets a server setting in a connection's startup parameters, after it deletes every
// key that names the same setting in another letter case: PostgreSQL reads setting names without
// regard to case, so a key a DSN spelled differently would otherwise reach the server beside this
// one, and the value the server keeps would depend on map order.
func SetRuntimeParam(params map[string]string, name, value string) {
	maps.DeleteFunc(params, func(key, _ string) bool { return strings.EqualFold(key, name) })
	params[name] = value
}

func ConnectError(setting, dsn string, err error) error {
	var unparsed *pgconn.ParseConfigError
	switch {
	case refusalOf(dsn) != kept:
		return &connectError{text: "connect to " + spilledAddress + ": the driver's error is not printed: it names the host, the database or a parameter's name, and part of the DSN's credential stands there", err: err}
	case errors.As(err, &unparsed):
		return &connectError{text: "connect to Postgres: " + setting + " cannot be parsed as a Postgres DSN; the driver's error is not printed, since it quotes the DSN", err: err}
	}
	address, password := target(dsn)
	return &connectError{text: fmt.Sprintf("connect to Postgres at %s: %s", address, redactPassword(err.Error(), append(dsnSecrets(dsn), password))), err: err}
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

func dsnSecrets(dsn string) []string {
	settings := keywordSettings(dsn)
	if _, _, _, isURL := cutURL(dsn); isURL {
		settings = urlSettings(dsn)
	}
	var secrets []string
	for _, setting := range settings {
		switch at := embeddedPassword.FindStringIndex(setting.value); {
		case isPasswordKey(setting.key):
			secrets = append(secrets, setting.value)
		case at != nil:
			secrets = append(secrets, setting.value[at[1]:])
		}
	}
	return secrets
}

func isPasswordKey(key string) bool {
	return key == "password" || key == "sslpassword"
}

var embeddedPassword = regexp.MustCompile(`(?i)password\s*=\s*`)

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

const rdsHostSuffix = ".rds.amazonaws.com"

// RDSIAM reports whether dsn signs in by RDS IAM token: a postgres:// URL with a user, no password and an RDS or Aurora
// host. Such a token is a password to the database for 15 minutes, so it refuses one that does not verify that host:
// one host alone, with sslmode=verify-full and an sslrootcert file. setting names dsn in the refusal.
func RDSIAM(setting, dsn string) (bool, error) {
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return false, nil
	}
	query := parsed.Query()
	if parsed.User.Username() == "" && query.Get("user") == "" {
		return false, nil
	}
	if _, hasPassword := parsed.User.Password(); hasPassword || query.Has("password") {
		return false, nil
	}
	var host string
	for _, named := range append(strings.Split(parsed.Host, ","), strings.Split(query.Get("host"), ",")...) {
		hostname := named
		if h, _, err := net.SplitHostPort(named); err == nil {
			hostname = h
		}
		if strings.HasSuffix(strings.ToLower(hostname), rdsHostSuffix) {
			host = hostname
			break
		}
	}
	if host == "" {
		return false, nil
	}
	refuse := func(why string) (bool, error) {
		return false, fmt.Errorf("%s signs in to %s by RDS IAM token, a password to the database for 15 minutes, so it must verify that host: name it alone, with sslmode=verify-full and an sslrootcert file (the Envoy image ships the RDS CA bundle at /etc/ssl/rds/global-bundle.pem); %s", setting, host, why)
	}
	conn, err := pgconn.ParseConfig(dsn)
	if err != nil {
		var parseErr *pgconn.ParseConfigError
		if errors.As(err, &parseErr) && errors.Unwrap(parseErr) != nil {
			err = errors.Unwrap(parseErr)
		} else {
			err = errors.New("its connection settings do not parse")
		}
		return refuse("pgx cannot read it: " + err.Error())
	}
	if conn.Password != "" {
		return false, nil
	}
	attempts := []*pgconn.FallbackConfig{{Host: conn.Host, Port: conn.Port, TLSConfig: conn.TLSConfig}}
	attempts = append(attempts, conn.Fallbacks...)
	for _, attempt := range attempts {
		if !strings.EqualFold(attempt.Host, host) {
			return refuse("it names another host too")
		}
	}
	for _, attempt := range attempts {
		if attempt.TLSConfig == nil || attempt.TLSConfig.InsecureSkipVerify || attempt.TLSConfig.ServerName != attempt.Host {
			return refuse("its sslmode is not verify-full")
		}
		if attempt.TLSConfig.RootCAs == nil {
			return refuse("it names no sslrootcert")
		}
	}
	if system, err := x509.SystemCertPool(); err == nil && conn.TLSConfig.RootCAs.Equal(system) {
		return refuse("its sslrootcert is the system trust store (sslrootcert=system), which holds no RDS CA, so every sign-in would fail")
	}
	return true, nil
}
