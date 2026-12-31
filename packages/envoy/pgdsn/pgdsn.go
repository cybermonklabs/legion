package pgdsn

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

func Refusal(setting, dsn string) error {
	switch refusalOf(dsn) {
	case atPast:
		return fmt.Errorf("%s cannot be read: it holds an \"@\" after its user name and password, where Postgres reads"+
			" part of its user name, password or database name as its host, port, database or query and prints it;"+
			" write each \"@\" in a password, a user name or a query value other than a database name as %%40, and a \"/\" in a"+
			" password as %%2F; a database name holds no \"@\"", setting)
	case queryPasswordHoldsAt:
		return fmt.Errorf("%s cannot be read: its first \"@\" follows a password in its query, so Postgres reads all before that"+
			" \"@\" as the user name and password and the rest of the password as the host, and"+
			" prints it; write each \"@\" in a password as %%40, and a \"?\" in a user name or password as %%3F", setting)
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
	queryPasswordHoldsAt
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
		if queryPasswordInUserinfo(dsn) {
			return queryPasswordHoldsAt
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

func queryPasswordInUserinfo(dsn string) bool {
	userinfo, _, _, _ := cutURL(dsn)
	_, query, _ := strings.Cut(userinfo, "?")
	for pair := range strings.SplitSeq(query, "&") {
		if key, _, valued := strings.Cut(pair, "="); valued && isPasswordKey(urlDecoded(key)) {
			return true
		}
	}
	return false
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

// WithoutPassword is dsn, a postgres:// or postgresql:// URL, without its password, and the
// password libpq would read from it, percent-decoded; given is false where it holds none. It
// refuses a URL whose password PGPASSWORD cannot carry with the connection unchanged: one that also
// names a service, whose profile's password wins over PGPASSWORD, one where the password holds
// the only "/" before a later raw "@", which libpq would then read as the end of the user name, and
// one libpq refuses for the password's own text or for an empty query parameter, which would connect
// once the password is out. An error prints nothing of the URL. scripts/lib/pg-url.sh, the repository's
// scripts/search-measure/pg.py and packages/dispatch/e2e/pg-url.ts hold the same rules but two: the
// shell takes a raw "?" in the user name, as psql does, and the TypeScript one refuses a password
// that is not UTF-8. scripts/fixtures/pg-url.json is the corpus all four are tested on.
func WithoutPassword(dsn string) (bare, password string, given bool, err error) {
	userinfo, hasUserinfo, location, isURL := cutURL(dsn)
	if !isURL {
		return urlRefused("it is not a postgres:// or postgresql:// URL")
	}
	scheme, afterScheme, _ := strings.Cut(dsn, "://")
	beforeQuery, _, _ := strings.Cut(afterScheme, "?")
	if _, path, slashed := strings.Cut(beforeQuery, "/"); slashed && strings.Contains(path, "@") {
		return urlRefused("an @ sits between the first / and the ?")
	}
	user := ""
	if hasUserinfo {
		name, encoded, _ := strings.Cut(userinfo, ":")
		if query := strings.IndexByte(userinfo, '?'); query >= 0 &&
			(strings.Contains(name, "?") || strings.ContainsAny(userinfo[query+1:], "=&")) {
			return urlRefused("a raw ? before @ makes the user information ambiguous; encode it as %3F")
		}
		user = userinfo + "@"
		if encoded != "" {
			if strings.Contains(strings.Trim(encoded, " "), " ") {
				return urlRefused("its password holds an interior raw space; encode it as %20")
			}
			decoded, ok := libpqDecoded(encoded)
			if !ok {
				return urlRefused("its password holds a % that starts no %XX escape, or %00")
			}
			password, given, user = decoded, true, name+"@"
		}
	}
	hosts := location
	if end := strings.IndexAny(location, "/?"); end >= 0 {
		hosts = location[:end]
	}
	if strings.Contains(hosts, "@") {
		return urlRefused("a host holds a raw @")
	}
	tail := location
	for {
		if after, bracketed := strings.CutPrefix(tail, "["); bracketed {
			_, past, closed := strings.Cut(after, "]")
			if !closed {
				return urlRefused("a host's [ has no ]")
			}
			tail = past
		} else if end := strings.IndexAny(tail, ":/?,"); end >= 0 {
			tail = tail[end:]
		} else {
			tail = ""
		}
		if port, ported := strings.CutPrefix(tail, ":"); ported {
			tail = ""
			if end := strings.IndexAny(port, "/?,"); end >= 0 {
				tail = port[end:]
			}
		}
		next, more := strings.CutPrefix(tail, ",")
		if !more {
			break
		}
		tail = next
	}
	if tail != "" && tail[0] != '/' && tail[0] != '?' {
		return urlRefused("a host's ] is followed by something other than :, /, ? or ,")
	}
	if strings.HasPrefix(tail, "/") {
		if at := strings.IndexByte(tail, '?'); at >= 0 {
			tail = tail[at:]
		} else {
			tail = ""
		}
	}
	head := location[:len(location)-len(tail)]
	service := false
	if query, asked := strings.CutPrefix(tail, "?"); asked {
		var kept []string
		removed := false
		for _, param := range strings.Split(query, "&") {
			key, value, valued := strings.Cut(param, "=")
			name, ok := libpqDecoded(key)
			service = service || valued && ok && name == "service"
			if valued && ok && name == "sslpassword" {
				return urlRefused("sslpassword cannot be passed separately from the URL")
			}
			if !valued || !ok || name != "password" {
				kept = append(kept, param)
				continue
			}
			if strings.Contains(value, "=") {
				return urlRefused("its query string's password holds a raw =; encode it as %3D")
			}
			if strings.Contains(strings.Trim(value, " "), " ") {
				return urlRefused("its query string's password holds an interior raw space; encode it as %20")
			}
			decoded, ok := libpqDecoded(value)
			if !ok {
				return urlRefused("its query string's password holds a % that starts no %XX escape, or %00")
			}
			password, given, removed = decoded, true, true
		}
		if removed {
			if strings.HasPrefix(query, "&") || strings.Contains(query, "&&") {
				return urlRefused("its query string holds an empty parameter")
			}
			tail = ""
			if len(kept) > 0 {
				tail = "?" + strings.Join(kept, "&")
			}
		}
	}
	if given && service {
		return urlRefused("a URL password and a service cannot be used together")
	}
	bare = scheme + "://" + user + head + tail
	_, bareHasUserinfo, bareLocation, _ := cutURL(bare)
	if bareHasUserinfo != hasUserinfo || bareLocation != head+tail {
		return urlRefused("removing its password changes its authority")
	}
	return bare, password, given, nil
}

func libpqDecoded(text string) (string, bool) {
	text = strings.Trim(text, " ")
	decoded, err := url.PathUnescape(text)
	if err != nil || strings.Contains(decoded, "\x00") {
		return "", false
	}
	return decoded, true
}

func urlRefused(fault string) (bare, password string, given bool, err error) {
	return "", "", false, errors.New("refused a Postgres URL: " + fault + " (the URL is not printed)")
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
	secrets := append(dsnSecrets(dsn), password)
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
