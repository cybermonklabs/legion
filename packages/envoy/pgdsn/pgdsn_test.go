package pgdsn

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

func urlDSN(password string) string {
	return "postgres://legion:" + password + "@" + "db.invalid:5432/legion"
}

var madeUp = []string{"madeuphead", "zqtail", "48213", "db.invalid"}

var spilled = map[string]string{
	"@":              urlDSN("madeuphead0123@zqtail0123"),
	"/ after digits": urlDSN("48213579/zqtail0123"),
	"/ and ?":        "postgresql://legion:48213579/x?zqtail0123" + "@db.invalid/legion",
	"@…/":            urlDSN("madeuphead0123@zqtailone/zqtailtwo"),
	"@…?":            urlDSN("madeuphead0123@zqtailone?zqtailtwo"),
	"@…?k=":          urlDSN("madeuphead0123@zqtailone?k="),
	"@…?k=…":         urlDSN("madeuphead0123@zqtailone?k=zqtailtwo"),
	"@…,…/":          urlDSN("madeuphead0123@zqtailone,zqtailtwo/zqtailthree"),
	"@[…/…]":         urlDSN("madeuphead0123@[zqtailone/zqtailtwo]"),
	"48213/…?k=v":    urlDSN("48213/zqtailone?k=v"),
}

func TestRefusalNamesTheSettingOfEachSpilledShape(t *testing.T) {
	for shape, dsn := range spilled {
		t.Run(shape, func(t *testing.T) {
			err := Refusal("postgres_dsn", dsn)
			if err == nil {
				t.Fatalf("Refusal = nil, want the %s shape refused", shape)
			}
			if !strings.HasPrefix(err.Error(), `postgres_dsn cannot be read: it holds an "@" after its user name and password`) ||
				!strings.Contains(err.Error(), "part of its user name, password or database name") || !strings.Contains(err.Error(), "%40") {
				t.Errorf("Refusal = %v, want it named by postgres_dsn with the %%40 remedy", err)
			}
			for _, part := range madeUp {
				if strings.Contains(err.Error(), part) {
					t.Errorf("Refusal = %v, which holds %q", err, part)
				}
			}
		})
	}
}

func TestRefusalKeepsADSNWithNoAtPastItsUserPart(t *testing.T) {
	at := "@"
	for _, dsn := range []string{
		urlDSN("legion"),
		urlDSN("pa?ss"),
		urlDSN("pa#ss"),
		urlDSN("p%40ss%2Fword"),
		"postgres://legion" + at + "[fe80::1%25eth0]:5432/legion",
		"postgres://[::1]:5432,db.invalid/legion?sslmode=disable",
		"postgres:///legion?host=/var/run/postgresql",
		"postgres:///legion?host=/cloudsql/p:r:i&user=sa%40project.iam",
		"postgres://broker:Abc123def456" + at + "127.0.0.1:5432/cipher?sslmode=disable&pool_max_conns=4",
		"postgres://sessions_w:Abc%40123" + at + "10.1.2.3:5432/sessions?sslmode=require&application_name=omp-sessions%20w",
		"postgresql://legion:Abc123def456" + at + "db.example:5432/legion",
		"host=db.invalid user=legion password=p@ss/word dbname=legion",
		"host=db.invalid user=postgres dbname=postgres sslmode=disable",
		"dbname=postgres_main host=/var/run/postgresql",
		"host=/var/run/postgresql dbname=legion",
		"host=db.invalid user=x password=postgresABC dbname=x",
		"host=/cloudsql/p:r:i user=sa" + at + "project.iam dbname=legion",
		"host=/cloudsql/acme-postgres:us-central1:db dbname=legion user=sa" + at + "acme-postgres.iam",
		"host=db.invalid user=legion password=Postgres:Admin1 dbname=legion",
		"host=db.invalid user=legion password='" + "Postgres:Admin1' dbname=legion",
		"host=db.invalid user=legion password=pgpostgresql:x dbname=legion",
		"host=db.invalid user=legion password=pg://x dbname=legion",
		"host=db.invalid dbname=legion myext.set$ting=1",
		"host=db.invalid dbname=legion options='-c search_path=app'",
		"host = db.invalid  port = 5432 dbname = legion password = 'with space'",
		"host=db.invalid user=legion password=https://x dbname=legion",
		"host=db.invalid user=legion sslpassword=Postgres:Admin1 sslkey=/k dbname=legion",
		"host=db.invalid user=legion sslpassword='" + "Postgres:Admin1' sslkey=/k dbname=legion",
		"host=db.invalid user=legion sslpassword=pg://x sslkey=/k dbname=legion",
		"host=db.invalid dbname=legion application_name=https://ci.example/run/1",
		"host=db.invalid dbname=app:prod",
		"host=::1 dbname=legion",
		"host=fe80::1%eth0 dbname=legion",
		"hostaddr=::1 dbname=legion",
		"host=/tmp,db.invalid,::1 port=5432,5433,5434 dbname=legion",
		"postgres:///legion?host=/cloudsql/acme-postgres:us-central1:db&user=sa%40acme-postgres.iam",
		"postgres://legion" + at + "[::1]:5432/legion?sslpassword=Postgres%3AAdmin1&sslkey=/k",
		"postgres://db.invalid/legion?application_name=https://ci.example/run/1",
		"postgres://db.invalid/legion?hostaddr=::1&dbname=app:prod",
		"host=db.invalid dbname=legion options='-c app.url=https://ci.example/run/1'",
		"postgres://db.invalid/legion?host= ::1",
		"postgres://db.invalid/legion?sslmode=disable&",
		"postgres://db.invalid/legion?options=-c%20app.url%3Dhttps://ci.example/run/1",
		"host=db.invalid user=legion sslpassword=https://u:Postgres" + at + "h sslkey=/k dbname=legion",
		"",
	} {
		if err := Refusal("postgres_dsn", dsn); err != nil {
			t.Errorf("Refusal(%q) = %v, want nil", dsn, err)
		}
	}
}

func TestEveryHostFormPgxTakesIsKept(t *testing.T) {
	forms := []string{
		"host=db.invalid port=5432 dbname=legion",
		"host=127.0.0.1 port=5432 dbname=legion",
		"host=::1 port=5432 dbname=legion",
		"host=fe80::1%eth0 port=5432 dbname=legion",
		"host=db1.invalid,db2.invalid port=5432 dbname=legion",
		"host=db1.invalid,db2.invalid port=5432,5433 dbname=legion",
		"host=/cloudsql/acme-postgres:us-central1:db dbname=legion",
		"host=/tmp,db.invalid,::1 port=5432,5433,5434 dbname=legion",
		"hostaddr=::1 port=5432 dbname=legion",
		"hostaddr=127.0.0.1 port=5432 dbname=legion",
		"host=db.invalid hostaddr=2001:db8::1 port=5432 dbname=legion",
		"postgres://db.invalid:5432/legion",
		"postgres://127.0.0.1:5432/legion",
		"postgres://[::1]:5432/legion",
		"postgres://[fe80::1%25eth0]:5432/legion",
		"postgres://db1.invalid:5432,db2.invalid:5433/legion",
		"postgres://[2001:db8::1]:5432,db.invalid/legion",
		"postgres:///legion?host=db.invalid&port=5432",
		"postgres:///legion?host=::1&port=5432",
		"postgres:///legion?host=db1.invalid,db2.invalid&port=5432,5433",
		"postgres:///legion?host=/cloudsql/acme-postgres:us-central1:db",
		"postgres:///legion?host=/tmp,db.invalid,::1&port=5432,5433,5434",
		"postgres:///legion?hostaddr=::1&port=5432",
		"postgres://db.invalid/legion?hostaddr=2001:db8::1",
		"postgres:///legion?host= ::1&port=5432",
	}
	for _, dsn := range forms {
		if err := Refusal("postgres_dsn", dsn); err != nil {
			t.Errorf("Refusal(%q) = %v, want nil", dsn, err)
		}
		if _, err := pgconn.ParseConfig(dsn); err != nil {
			t.Errorf("ParseConfig(%q) = %v, want pgx to take it", dsn, err)
		}
	}
}

var printedShapes = map[string]struct{ dsn, want string }{
	"an upper-case scheme":                             {"POSTGRES://legion:madeuphead0123" + "@" + "db.invalid:5432/legion?sslmode=require", "it names the postgres scheme"},
	"a mixed-case scheme":                              {"Postgresql://legion:madeuphead0123" + "@" + "db.invalid/legion?sslmode=require", "it names the postgres scheme"},
	"a space before it":                                {" postgres://legion:madeuphead0123" + "@" + "db.invalid/legion?sslmode=require", "it names the postgres scheme"},
	"a tab before it":                                  {"\tpostgresql://legion:madeuphead0123" + "@" + "db.invalid/legion?sslmode=require", "it names the postgres scheme"},
	"no // after it":                                   {"postgres:legion:madeuphead0123" + "@" + "db.invalid/legion?sslmode=require", "it names the postgres scheme"},
	"postgresql+psycopg2://":                           {"postgresql+psycopg2://app:madeuphead0123" + "@" + "db.invalid/app?sslmode=disable", keyMalformedWords},
	"postgresql+asyncpg://":                            {"postgresql+asyncpg://app:madeuphead0123" + "@" + "db.invalid/app?sslmode=disable", keyMalformedWords},
	"postgress://":                                     {"postgress://app:madeuphead0123" + "@" + "db.invalid/app?sslmode=disable", keyMalformedWords},
	"postgre://":                                       {"postgre://app:madeuphead0123" + "@" + "db.invalid/app?sslmode=disable", keyMalformedWords},
	"pgsql://":                                         {"pgsql://app:madeuphead0123" + "@" + "db.invalid/app?sslmode=disable", keyMalformedWords},
	"pg://":                                            {"pg://app:madeuphead0123" + "@" + "db.invalid/app?sslmode=disable", keyMalformedWords},
	"postgres//":                                       {"postgres//app:madeuphead0123" + "@" + "db.invalid/app?sslmode=disable", keyMalformedWords},
	"postgres;//":                                      {"postgres;//app:madeuphead0123" + "@" + "db.invalid/app?sslmode=disable", keyMalformedWords},
	"jdbc:postgresql://":                               {"jdbc:postgresql://db.invalid/app?user=app&password=madeuphead0123&sslmode=disable", keyMalformedWords},
	"a BOM before postgres:":                           {"\ufeffpostgres:legion:madeuphead0123" + "@" + "db.invalid/legion?sslmode=disable", keyMalformedWords},
	"a BOM before postgres://":                         {"\ufeffpostgres://legion:madeuphead0123" + "@" + "db.invalid/legion?sslmode=disable", keyMalformedWords},
	"a misspelt second key":                            {"host=127.0.0.1 port=1 postgress://app:madeuphead0123" + "@" + "db.invalid/app?sslmode=disable", keyMalformedWords},
	"a password of two words":                          {"host=127.0.0.1 port=1 user=legion password=madeuphead0123 zqtailtwo dbname=legion", keyMalformedWords},
	"a URL as dbname":                                  {"host=127.0.0.1 port=1 dbname=postgres://u:madeuphead0123" + "@" + "db.invalid/x", urlWords},
	"a URL as user":                                    {"host=127.0.0.1 port=1 user=Postgresql://u:madeuphead0123" + "@" + "db.invalid/x dbname=x", urlWords},
	"postgres:/ as dbname":                             {"host=127.0.0.1 port=1 dbname=postgres:/app:madeuphead0123" + "@" + "db/app", databaseWords},
	"postgres: as dbname":                              {"host=127.0.0.1 port=1 dbname=postgres:u:madeuphead0123" + "@" + "db.invalid", databaseWords},
	"postgress:// as dbname":                           {"host=127.0.0.1 port=1 dbname=postgress://u:madeuphead0123" + "@" + "db.invalid/x", urlWords},
	"pg:// as dbname":                                  {"host=127.0.0.1 port=1 dbname=pg://u:madeuphead0123" + "@" + "db.invalid/x", urlWords},
	"postgresql+asyncpg:// as dbname":                  {"host=127.0.0.1 port=1 dbname=postgresql+asyncpg://u:madeuphead0123" + "@" + "db.invalid/x", urlWords},
	"a JDBC URL as dbname":                             {"host=127.0.0.1 port=1 dbname=jdbc:postgresql://app:madeuphead0123" + "@" + "db.invalid/app", urlWords},
	"a quoted space before a URL":                      {"host=127.0.0.1 port=1 dbname=' pg://u:madeuphead0123" + "@" + "h'", urlWords},
	"an escaped space before a URL":                    {`host=127.0.0.1 port=1 dbname=\ postgres://u:madeuphead0123` + "@" + "h/x", urlWords},
	"a URL in parentheses":                             {"host=127.0.0.1 port=1 dbname=(postgres://u:madeuphead0123" + "@" + "h/x)", urlWords},
	"a URL in angle brackets":                          {"host=127.0.0.1 port=1 dbname=<postgres://u:madeuphead0123" + "@" + "h/x>", urlWords},
	"a URL with a token in its path":                   {"host=127.0.0.1 port=1 dbname=https://hooks.example/madeuphead0123", urlWords},
	"a quoted pgsql:// user":                           {"host=127.0.0.1 port=1 user='pgsql://u:madeuphead0123" + "@" + "h' dbname=x", urlWords},
	"a postgres: user":                                 {"host=127.0.0.1 port=1 user=postgres:madeuphead0123 dbname=x", userHoldsColonWords},
	"a user holding :":                                 {"host=127.0.0.1 port=1 user=app:madeuphead0123 dbname=app", userHoldsColonWords},
	"a user holding : and @":                           {"host=127.0.0.1 port=1 user=app:madeuphead0123" + "@" + "db.invalid dbname=app", userHoldsColonWords},
	"a database holding user info":                     {"host=127.0.0.1 port=1 dbname=app:madeuphead0123" + "@" + "db.invalid/app", databaseWords},
	"a database of a password and @":                   {"host=127.0.0.1 port=1 dbname=madeuphead0123" + "@" + "db.invalid", databaseWords},
	"a database key holding @":                         {"host=127.0.0.1 port=1 database=app:madeuphead0123" + "@" + "db.invalid", databaseWords},
	"a user and password host":                         {"host=app:madeuphead0123" + "@" + "127.0.0.1 port=1 dbname=app", hostWords},
	"a hostaddr holding @":                             {"hostaddr=app:madeuphead0123" + "@" + "127.0.0.1 port=1 dbname=app", hostWords},
	"a host missing a space":                           {"host=127.0.0.1password=madeuphead0123 port=1 dbname=x", hostWords},
	"a named host missing a space":                     {"host=db.invalidpassword=madeuphead0123 dbname=x", hostWords},
	"a hostaddr missing a space":                       {"hostaddr=127.0.0.1password=madeuphead0123 port=1 dbname=x", hostWords},
	"a host holding :":                                 {"host=app:madeuphead0123 port=1 dbname=app", hostWords},
	"a host list entry holding :":                      {"host=/tmp,app:madeuphead0123 port=1 dbname=app", hostWords},
	"a hostaddr holding :":                             {"hostaddr=app:madeuphead0123 port=1 dbname=app", hostWords},
	"a URL's ?user holding :":                          {"postgres://127.0.0.1:1/legion?user=app:madeuphead0123", userHoldsColonWords},
	"a URL's user info holding :":                      {"postgres://app%3Amadeuphead0123" + "@" + "127.0.0.1:1/legion", userHoldsColonWords},
	"a URL's ?dbname holding a URL":                    {"postgres://127.0.0.1:1/legion?dbname=pg://u:madeuphead0123%40h", urlWords},
	"a URL's ?dbname with a token path":                {"postgres://127.0.0.1:1/legion?dbname=https://hooks.example/madeuphead0123", urlWords},
	"a URL's path holding a URL":                       {"postgres://127.0.0.1:1/pg://u:madeuphead0123%40h", urlWords},
	"a URL's ?user holding a URL":                      {"postgres://127.0.0.1:1/legion?user=jdbc:postgresql://u:madeuphead0123%40h", urlWords},
	"a URL's ?dbname holding @":                        {"postgres://127.0.0.1:1/legion?dbname=app:madeuphead0123%40db.invalid", databaseWords},
	"a URL's ?database holding @":                      {"postgres://127.0.0.1:1/legion?database=madeuphead0123%40db.invalid", databaseWords},
	"a URL's path holding @":                           {"postgres://127.0.0.1:1/app:madeuphead0123%40db.invalid", databaseWords},
	"a URL's ?host holding :":                          {"postgres://127.0.0.1:1/legion?host=app:madeuphead0123", hostWords},
	"a URL's ?host holding @":                          {"postgres://127.0.0.1:1/legion?host=app:madeuphead0123%40127.0.0.1", hostWords},
	"a URL's ?hostaddr holding @":                      {"postgres://127.0.0.1:1/legion?hostaddr=app:madeuphead0123%40127.0.0.1", hostWords},
	"a URL's bracketed host with :":                    {"postgres://[app:madeuphead0123]:1/legion", hostWords},
	"a URL credential as a setting":                    {"host=127.0.0.1 port=1 user=legion dbname=legion datestyle=https://u:madeuphead0123" + "@" + "h", urlCredentialWords},
	"a URL credential in options":                      {"host=127.0.0.1 port=1 user=legion dbname=legion options='-c datestyle=https://u:madeuphead0123" + "@" + "h'", urlCredentialWords},
	"a URL credential glued in options":                {"host=127.0.0.1 port=1 user=legion dbname=legion options='-cdatestyle=https://u:madeuphead0123" + "@" + "h/x'", urlCredentialWords},
	"a URL's setting with a credential":                {"postgres://127.0.0.1:1/legion?user=legion&datestyle=https://u:madeuphead0123%40h", urlCredentialWords},
	"a URL's options with a credential":                {"postgres://127.0.0.1:1/legion?user=legion&options=-c%20datestyle%3Dhttps://u:madeuphead0123%40h", urlCredentialWords},
	"a URL's user after a space":                       {"postgres://127.0.0.1:1/legion?sslmode=disable& user=app:madeuphead0123", userHoldsColonWords},
	"a URL's user key with a space":                    {"postgres://127.0.0.1:1/legion?user =app:madeuphead0123", userHoldsColonWords},
	"a URL's dbname after a space":                     {"postgres://127.0.0.1:1/legion?sslmode=disable& dbname=app:madeuphead0123%40h", databaseWords},
	"a URL's host after a space":                       {"postgres://127.0.0.1:1/legion?sslmode=disable& host=app:madeuphead0123", hostWords},
	"a URL's query key holding a URL":                  {"postgres://127.0.0.1:1/legion?user=legion&https://u:madeuphead0123%40h=1", queryKeyWords},
	"a URL's setting with a %20 in its password":       {"postgres://127.0.0.1:1/legion?user=legion&datestyle=https://u:madeup%20madeuphead0123%40h", urlCredentialWords},
	"a URL's setting with a tab in its password":       {"postgres://127.0.0.1:1/legion?user=legion&datestyle=https://u:madeup%09madeuphead0123%40h", urlCredentialWords},
	"a quoted setting with a space in its password":    {"host=127.0.0.1 port=1 user=legion dbname=legion datestyle='https://u:madeup madeuphead0123" + "@" + "h'", urlCredentialWords},
	"a statement_timeout with a space in its password": {"host=127.0.0.1 port=1 user=legion dbname=legion statement_timeout='https://u:madeup madeuphead0123" + "@" + "h'", urlCredentialWords},
	"options with an escaped space in a password":      {`host=127.0.0.1 port=1 user=legion dbname=legion options='-c datestyle=https://u:madeup\\ madeuphead0123` + "@" + `h'`, urlCredentialWords},
	"a setting with a / in its password":               {"host=127.0.0.1 port=1 user=legion dbname=legion datestyle=https://u:madeup/madeuphead0123" + "@" + "h", urlCredentialWords},
	"a URL's setting with a %2F in its password":       {"postgres://127.0.0.1:1/legion?user=legion&datestyle=https://u:madeup%2Fmadeuphead0123%40h", urlCredentialWords},
	"a quoted setting with a ? in its password":        {"host=127.0.0.1 port=1 user=legion dbname=legion datestyle='https://u:madeup?madeuphead0123" + "@" + "h'", urlCredentialWords},
	"a quoted setting with a # in its password":        {"host=127.0.0.1 port=1 user=legion dbname=legion datestyle='https://u:madeup#madeuphead0123" + "@" + "h'", urlCredentialWords},
	"a statement_timeout with a / in its password":     {"host=127.0.0.1 port=1 user=legion dbname=legion statement_timeout=https://u:madeup/madeuphead0123" + "@" + "h", urlCredentialWords},
	"options with a / in a password":                   {"host=127.0.0.1 port=1 user=legion dbname=legion options='-c datestyle=https://u:madeup/madeuphead0123" + "@" + "h'", urlCredentialWords},
}

func TestANonASCIIParameterNameIsRefusedAsLibpqRefusesIt(t *testing.T) {
	for dsn, want := range map[string]string{
		"host=db.invalid dbname=legion app.naïve=1":     keyMalformedWords,
		"postgres://db.invalid/legion?app.na%C3%AFve=1": queryKeyWords,
	} {
		if err := Refusal("postgres_dsn", dsn); err == nil || !strings.HasPrefix(err.Error(), "postgres_dsn cannot be read: "+want) {
			t.Errorf("Refusal(%q) = %v, want it refused: %s", dsn, err, want)
		}
	}
}

const (
	keyMalformedWords   = "it is no postgres:// or postgresql:// URL, and a key of it holds a character"
	urlWords            = "a value of it other than a password, its user, database, host or hostaddr, holds \"://\""
	urlCredentialWords  = "a value of it other than a password holds a URL with a user name or a password"
	queryKeyWords       = "a key of its query holds a character no keyword or parameter name has"
	userHoldsColonWords = "its user holds a \":\""
	hostWords           = "its host or hostaddr holds an \"@\", an \"=\", or a \":\" in an entry that is no IP address or socket directory"
	databaseWords       = "its database name holds an \"@\""
)

var maskedShapes = map[string]string{
	"a missing space before password=":    "host=127.0.0.1 port=1 user=apppassword=madeuphead0123 dbname=app",
	"a quoted password after a user":      "host=127.0.0.1 port=1 user=apppassword='" + "madeuphead0123' dbname=app",
	"a quote inside a password":           "host=127.0.0.1 port=1 user=apppassword=zq'madeuphead0123 dbname=app",
	"two single quotes inside a password": "host=127.0.0.1 port=1 user=apppassword=zq'" + "'madeuphead0123 dbname=app",
	"two double quotes inside a password": `host=127.0.0.1 port=1 user=apppassword=zq""madeuphead0123 dbname=app`,
	"a backtick inside a password":        "host=127.0.0.1 port=1 user=apppassword=zq`madeuphead0123 dbname=app",
	"an escaped space inside a password":  `host=127.0.0.1 port=1 user=apppassword=zq\ madeuphead0123 dbname=app`,
	"a database missing a space":          "host=127.0.0.1 port=1 dbname=xpassword=madeuphead0123",
	"a quoted password with an escape":    `host=127.0.0.1 port=1 user=apppassword='made\'uphead0123' dbname=app`,
}

func TestRefusalRefusesEachShapePostgresWouldPrint(t *testing.T) {
	for name, row := range printedShapes {
		t.Run(name, func(t *testing.T) {
			err := Refusal("postgres_dsn", row.dsn)
			if err == nil || !strings.HasPrefix(err.Error(), "postgres_dsn cannot be read: "+row.want) {
				t.Fatalf("Refusal = %v, want it refused by postgres_dsn: %s", err, row.want)
			}
			driver := errors.New("server error: FATAL: invalid configuration parameter name \"" + row.dsn + "\" (SQLSTATE 42602)")
			shown := ConnectError("postgres_dsn", row.dsn, driver)
			if !strings.HasPrefix(shown.Error(), "connect to the configured Postgres: ") || !errors.Is(shown, driver) {
				t.Errorf("ConnectError = %v, want the configured Postgres named, unwrapping to the driver's error", shown)
			}
			for _, printed := range []string{err.Error(), shown.Error()} {
				if strings.Contains(printed, "madeuphead") || strings.Contains(printed, "zqtail") {
					t.Errorf("%q holds part of the password", printed)
				}
			}
		})
	}
}

const echoUser = "legion"

var serverParameterName = regexp.MustCompile(`^[a-z_][a-z0-9_.$]*$`)

func echoServer(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serveEcho(conn)
		}
	}()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	return port
}

func serveEcho(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	backend := pgproto3.NewBackend(conn, conn)
	for {
		message, err := backend.ReceiveStartupMessage()
		if err != nil {
			return
		}
		startup, ok := message.(*pgproto3.StartupMessage)
		if !ok {
			if _, err := conn.Write([]byte("N")); err != nil {
				return
			}
			continue
		}
		backend.Send(echoOf(startup.Parameters))
		_ = backend.Flush()
		return
	}
}

func echoOf(parameters map[string]string) *pgproto3.ErrorResponse {
	fatal := func(code, message string) *pgproto3.ErrorResponse {
		return &pgproto3.ErrorResponse{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: code, Message: message}
	}
	for name := range parameters {
		if !serverParameterName.MatchString(name) {
			return fatal("42602", "invalid configuration parameter name \""+name+"\"")
		}
	}
	if user := parameters["user"]; user != echoUser {
		return fatal("28000", "role \""+user+"\" does not exist")
	}
	if style, ok := startupSetting(parameters, "datestyle"); ok && !dateStyle.MatchString(style) {
		return fatal("22023", "invalid value for parameter \"DateStyle\": \""+style+"\"")
	}
	if timeout, ok := startupSetting(parameters, "statement_timeout"); ok && !timeoutValue.MatchString(timeout) {
		return fatal("22023", "invalid value for parameter \"statement_timeout\": \""+timeout+"\"")
	}
	return fatal("3D000", "database \""+parameters["database"]+"\" does not exist")
}

var dateStyle = regexp.MustCompile(`^[A-Za-z, ]+$`)

var timeoutValue = regexp.MustCompile(`^[0-9]+ *[a-z]*$`)

func startupSetting(parameters map[string]string, name string) (string, bool) {
	if value, ok := parameters[name]; ok {
		return value, true
	}
	words := optionWords(parameters["options"])
	for i, word := range words {
		setting, ok := strings.CutPrefix(word, "-c")
		if ok && setting == "" && i+1 < len(words) {
			setting = words[i+1]
		}
		if value, ok := strings.CutPrefix(setting, name+"="); ok {
			return value, true
		}
	}
	return "", false
}

func optionWords(options string) []string {
	var words []string
	var word strings.Builder
	escaped := false
	for _, r := range options {
		switch {
		case escaped:
			word.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == ' ' || r == '\t':
			if word.Len() > 0 {
				words = append(words, word.String())
				word.Reset()
			}
		default:
			word.WriteRune(r)
		}
	}
	if word.Len() > 0 {
		words = append(words, word.String())
	}
	return words
}

func leaked(text string) bool {
	return strings.Contains(text, "uphead0123") || strings.Contains(text, "zqtailtwo")
}

func noServerWord(name, want string) bool {
	return want == hostWords || name == "a password of two words" || name == "jdbc:postgresql://"
}

func atPort(dsn, port string) string {
	dsn = strings.Replace(dsn, "port=1 ", "port="+port+" ", 1)
	return strings.Replace(dsn, "127.0.0.1:1/", "127.0.0.1:"+port+"/", 1)
}

func TestConnectErrorOfAShapeAServerEchoesPrintsNoneOfIt(t *testing.T) {
	port := echoServer(t)
	t.Setenv("PGHOST", "127.0.0.1")
	t.Setenv("PGPORT", port)
	t.Setenv("PGUSER", echoUser)
	t.Setenv("PGSSLMODE", "disable")
	t.Setenv("PGCONNECT_TIMEOUT", "5")
	shapes := map[string]string{}
	for name, row := range printedShapes {
		if !noServerWord(name, row.want) {
			shapes[name] = row.dsn
		}
	}
	for name, dsn := range maskedShapes {
		shapes[name] = dsn
	}
	for name, dsn := range shapes {
		t.Run(name, func(t *testing.T) {
			dsn := atPort(dsn, port)
			_, err := pgconn.Connect(t.Context(), dsn)
			if err == nil {
				t.Fatal("pgconn.Connect to the echo server connected")
			}
			if !leaked(err.Error()) {
				t.Fatalf("pgx's own error %q holds none of the password, so this row tests nothing for it", err)
			}
			if shown := ConnectError("postgres_dsn", dsn, err); leaked(shown.Error()) {
				t.Errorf("ConnectError = %q, which holds part of the password", shown)
			}
		})
	}
}

func TestConnectErrorRedactsDriverErrorsWithoutAServer(t *testing.T) {
	dialErr := errors.New("fixture dial refused")
	shapes := map[string]string{}
	for _, name := range []string{"a URL as dbname", "a URL as user", "postgres:/ as dbname", "postgres: as dbname",
		"postgress:// as dbname", "pg:// as dbname", "postgresql+asyncpg:// as dbname", "a JDBC URL as dbname",
		"a quoted space before a URL", "an escaped space before a URL", "a URL in parentheses", "a URL in angle brackets",
		"a quoted pgsql:// user", "a postgres: user", "a user holding :", "a user holding : and @",
		"a database holding user info", "a database of a password and @", "a database key holding @",
		"a user and password host", "a host missing a space", "a named host missing a space", "a host holding :",
		"a host list entry holding :", "a password of two words", "a URL's ?user holding :", "a URL's user info holding :",
		"a URL's ?dbname holding a URL", "a URL's path holding a URL", "a URL's ?user holding a URL",
		"a URL's ?dbname holding @", "a URL's ?database holding @", "a URL's path holding @", "a URL's ?host holding :",
		"a URL's ?host holding @", "a URL's bracketed host with :", "a URL with a token in its path",
		"a URL's ?dbname with a token path", "a URL's user after a space", "a URL's user key with a space",
		"a URL's dbname after a space", "a URL's host after a space"} {
		row, ok := printedShapes[name]
		if !ok {
			t.Fatalf("printedShapes holds no %q", name)
		}
		shapes[name] = row.dsn
	}
	for name, dsn := range maskedShapes {
		shapes[name] = dsn
	}
	for name, dsn := range shapes {
		t.Run(name, func(t *testing.T) {
			config, err := pgconn.ParseConfig(dsn)
			if err == nil {
				config.LookupFunc = func(context.Context, string) ([]string, error) {
					return []string{"127.0.0.1"}, nil
				}
				config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
					return nil, dialErr
				}
				_, err = pgconn.ConnectConfig(t.Context(), config)
				if !errors.Is(err, dialErr) {
					t.Fatalf("ConnectConfig = %v, want the injected dial refusal", err)
				}
			}
			if !leaked(err.Error()) {
				t.Fatalf("pgx's own error %q holds none of the password, so this row tests nothing for it", err)
			}
			if shown := ConnectError("postgres_dsn", dsn, err); leaked(shown.Error()) {
				t.Errorf("ConnectError = %q, which holds part of the password", shown)
			}
		})
	}
	for name, dsn := range maskedShapes {
		if err := Refusal("postgres_dsn", dsn); err != nil {
			t.Errorf("Refusal of %s = %v, want it kept: its keys and values are a keyword DSN's", name, err)
		}
	}
}

func TestAcceptedDSNsDialTheConfiguredAddress(t *testing.T) {
	at := "@"
	dialErr := errors.New("fixture dial refused")
	for name, row := range map[string]struct{ dsn, network, address string }{
		"keyword IPv6": {"host=::1 port=5432 user=legion dbname=legion", "tcp", "[::1]:5432"},
		"URL IPv6":     {"postgres://legion" + at + "[::1]:5432/legion", "tcp", "[::1]:5432"},
		"keyword socket": {
			"host=/cloudsql/acme-postgres:us-central1:db port=5432 dbname=legion user=sa" + at + "acme-postgres.iam",
			"unix", "/cloudsql/acme-postgres:us-central1:db/.s.PGSQL.5432",
		},
		"URL socket": {
			"postgres:///legion?host=/cloudsql/acme-postgres:us-central1:db&port=5432&user=sa%40acme-postgres.iam",
			"unix", "/cloudsql/acme-postgres:us-central1:db/.s.PGSQL.5432",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Refusal("postgres_dsn", row.dsn); err != nil {
				t.Fatalf("Refusal = %v, want admission", err)
			}
			config, err := pgconn.ParseConfig(row.dsn)
			if err != nil {
				t.Fatal(err)
			}
			var dialed bool
			config.DialFunc = func(_ context.Context, network, address string) (net.Conn, error) {
				dialed = true
				if network != row.network || address != row.address {
					t.Errorf("dial = %s %s, want %s %s", network, address, row.network, row.address)
				}
				return nil, dialErr
			}
			if _, err := pgconn.ConnectConfig(t.Context(), config); !dialed || !errors.Is(err, dialErr) {
				t.Fatalf("dialed = %t, ConnectConfig = %v; want the injected dial refusal", dialed, err)
			}
		})
	}
}

func TestAcceptedDSNsReachTheServer(t *testing.T) {
	port := echoServer(t)
	t.Setenv("PGSSLMODE", "disable")
	t.Setenv("PGCONNECT_TIMEOUT", "5")
	at := "@"
	for name, dsn := range map[string]string{
		"a password beginning with Postgres:":          "host=127.0.0.1 port=" + port + " user=legion password=Postgres:Admin1 dbname=legion",
		"a custom setting holding $":                   "host=127.0.0.1 port=" + port + " user=legion dbname=legion myext.set$ting=1",
		"an sslpassword beginning with Postgres:":      "host=127.0.0.1 port=" + port + " user=legion sslpassword=Postgres:Admin1 dbname=legion",
		"an application_name that is a URL":            "host=127.0.0.1 port=" + port + " user=legion dbname=legion application_name=https://ci.example/run/1",
		"a URL's password beginning with Postgres:":    "postgres://legion:Postgres%3AAdmin1" + at + "127.0.0.1:" + port + "/legion",
		"a URL's sslpassword beginning with Postgres:": "postgres://legion" + at + "127.0.0.1:" + port + "/legion?sslpassword=Postgres%3AAdmin1",
		"a URL's application_name that is a URL":       "postgres://legion" + at + "127.0.0.1:" + port + "/legion?application_name=https://ci.example/run/1",
	} {
		if err := Refusal("postgres_dsn", dsn); err != nil {
			t.Errorf("Refusal of %s = %v, want it kept", name, err)
			continue
		}
		_, err := pgconn.Connect(t.Context(), dsn)
		var serverErr *pgconn.PgError
		if !errors.As(err, &serverErr) || serverErr.Code != "3D000" {
			t.Errorf("pgconn.Connect with %s = %v, want the server's invalid database SQLSTATE", name, err)
		}
	}
}

func TestRefusalRefusesAnAtInAQueryValueAndPercent40LoadsIt(t *testing.T) {
	for refused, decoded := range map[string]struct{ dsn, user, database string }{
		"postgres://db.invalid:5432?sslrootcert=/etc/ssl/ca.pem&user=sa@project.iam": {"postgres://db.invalid:5432?user=sa%40project.iam", "sa@project.iam", ""},
		"postgres://?host=/tmp&user=sa@project.iam":                                  {"postgres://?host=/tmp&user=sa%40project.iam", "sa@project.iam", ""},
		"postgres:///legion?host=/cloudsql/p:r:i&user=sa@project.iam":                {"postgres:///legion?host=/cloudsql/p:r:i&user=sa%40project.iam", "sa@project.iam", "legion"},
		"postgres://legion@db.invalid:5432/legion?user=sa@project.iam":               {"postgres://legion@db.invalid:5432/legion?user=sa%40project.iam", "sa@project.iam", "legion"},
		"postgres://db.invalid:5432?password=ab@cd":                                  {"postgres://db.invalid:5432?password=ab%40cd", "", ""},
		"postgres://legion:pa?password=x@db.invalid/legion":                          {"postgres://legion:pa%3Fpassword=x@db.invalid/legion", "legion", "legion"},
	} {
		if err := Refusal("postgres_dsn", refused); err == nil {
			t.Errorf("Refusal(%q) = nil, want it refused", refused)
		}
		if err := Refusal("postgres_dsn", decoded.dsn); err != nil {
			t.Errorf("Refusal(%q) = %v, want the repaired form kept", decoded.dsn, err)
		}
		config, err := pgconn.ParseConfig(decoded.dsn)
		if err != nil {
			t.Fatalf("ParseConfig(%q) = %v", decoded.dsn, err)
		}
		if decoded.user != "" && config.User != decoded.user {
			t.Errorf("ParseConfig(%q).User = %q, want %q", decoded.dsn, config.User, decoded.user)
		}
		if decoded.database != "" && config.Database != decoded.database {
			t.Errorf("ParseConfig(%q).Database = %q, want %q", decoded.dsn, config.Database, decoded.database)
		}
	}
}

func TestADatabaseNameHoldingAnAtIsRefusedWrittenEitherWay(t *testing.T) {
	at := "@"
	for dsn, want := range map[string]string{
		"postgres://h/my" + at + "db":      `it holds an "@" after its user name and password`,
		"postgres://h/my%40db":             databaseWords,
		"postgres://h/x?dbname=my%40db":    databaseWords,
		"postgres://h/x?database=my%40db":  databaseWords,
		"host=h dbname=my" + at + "db":     databaseWords,
		"host=h database='my" + at + "db'": databaseWords,
	} {
		if err := Refusal("postgres_dsn", dsn); err == nil || !strings.HasPrefix(err.Error(), "postgres_dsn cannot be read: "+want) {
			t.Errorf("Refusal(%q) = %v, want it refused: %s", dsn, err, want)
		}
	}
	config, err := pgconn.ParseConfig("postgres://h/my%40db")
	if err != nil || config.Database != "my"+at+"db" {
		t.Fatalf("ParseConfig of the %%40 path = %+v, %v; want the database my@db, which pgx decodes", config, err)
	}
}

type pgURLCorpus struct {
	Accepted []struct {
		URL              string  `json:"url"`
		Password         *string `json:"password"`
		Bare             string  `json:"bare"`
		LibpqRefuses     string  `json:"libpq_refuses"`
		ValidatorRefuses string  `json:"validator_refuses"`
	} `json:"accepted"`
	Refused []struct {
		URL   string `json:"url"`
		Fault string `json:"fault"`
	} `json:"refused"`
}

func sharedPgURLCorpus(t *testing.T) pgURLCorpus {
	t.Helper()
	body, err := os.ReadFile("../scripts/fixtures/pg-url.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus pgURLCorpus
	if err := json.Unmarshal(body, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus.Accepted) == 0 || len(corpus.Refused) == 0 {
		t.Fatalf("the corpus accepts %d URLs and refuses %d; want some of each", len(corpus.Accepted), len(corpus.Refused))
	}
	return corpus
}

var spillFaults = map[string]bool{
	"a host holds a raw @":                    true,
	"an @ sits between the first / and the ?": true,
}

func TestRefusalHoldsToTheSharedPgURLCorpus(t *testing.T) {
	corpus := sharedPgURLCorpus(t)
	spills := 0
	for _, refused := range corpus.Refused {
		if !spillFaults[refused.Fault] {
			continue
		}
		spills++
		if Refusal("postgres_dsn", refused.URL) == nil {
			t.Errorf("Refusal(%q) = nil, want the corpus's spill fault %q refused", refused.URL, refused.Fault)
		}
	}
	if spills != len(spillFaults) {
		t.Fatalf("the corpus holds %d spill faults, want %d: it no longer names them as this row reads", spills, len(spillFaults))
	}

	for _, accepted := range corpus.Accepted {
		err := Refusal("postgres_dsn", accepted.URL)
		queryKey := err != nil && strings.HasPrefix(err.Error(), "postgres_dsn cannot be read: "+queryKeyWords)
		switch {
		case accepted.ValidatorRefuses != "":
			if err == nil || !strings.Contains(err.Error(), accepted.ValidatorRefuses) {
				t.Errorf("Refusal(%q) = %v, want a refusal naming %q", accepted.URL, err, accepted.ValidatorRefuses)
			}
		case accepted.LibpqRefuses != "" && queryKey:
		case err != nil:
			t.Errorf("Refusal(%q) = %v, want the corpus's accepted URL kept", accepted.URL, err)
		}
	}
}

func TestWithoutPasswordSplitsAsLibpq(t *testing.T) {
	t.Parallel()
	corpus := sharedPgURLCorpus(t)
	for _, accepted := range corpus.Accepted {
		wantPassword, wantGiven := "", accepted.Password != nil
		if wantGiven {
			wantPassword = *accepted.Password
		}
		bare, password, given, err := WithoutPassword(accepted.URL)
		if err != nil || bare != accepted.Bare || password != wantPassword || given != wantGiven {
			t.Errorf("WithoutPassword(%q) = %q, %q, %t, %v; want %q, %q, %t, nil",
				accepted.URL, bare, password, given, err, accepted.Bare, wantPassword, wantGiven)
			continue
		}
		if URLHasPassword(bare) {
			t.Errorf("WithoutPassword(%q) left a password in its URL", accepted.URL)
		}
	}
	for _, refused := range corpus.Refused {
		bare, password, given, err := WithoutPassword(refused.URL)
		switch {
		case err == nil:
			t.Errorf("WithoutPassword(%q) split it; want it refused: %s", refused.URL, refused.Fault)
		case strings.Contains(err.Error(), "not-a-secret"):
			t.Errorf("WithoutPassword(%q)'s refusal %q quotes the password", refused.URL, err)
		}
		if bare != "" || password != "" || given {
			t.Errorf("WithoutPassword of a refused URL returned credentials: bare empty %t, password empty %t, given %t",
				bare == "", password == "", given)
		}
	}
}

func TestConnectErrorOfASpilledDSNPrintsNoPartOfThePassword(t *testing.T) {
	for shape, dsn := range spilled {
		t.Run(shape, func(t *testing.T) {
			driver := errors.New("failed to connect to `user=legion database=zqtailtwo@db.invalid`: zqtailone:5432 (48213579): lookup madeuphead0123: dial error")
			err := ConnectError("postgres_dsn", dsn, driver)
			if !strings.HasPrefix(err.Error(), "connect to the configured Postgres: ") {
				t.Errorf("ConnectError = %v, want the configured Postgres named", err)
			}
			for _, part := range madeUp {
				if strings.Contains(err.Error(), part) {
					t.Errorf("ConnectError = %v, which holds %q of the password", err, part)
				}
			}
			if !errors.Is(err, driver) {
				t.Errorf("ConnectError = %v, which does not unwrap to the driver's error", err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestConnectErrorOfAKeywordDSNPgxCannotParsePrintsNothingOfIt(t *testing.T) {
	for name, dsn := range map[string]string{
		"spaces around the =": "host=db.invalid user=legion password = zqtailsecret0123 dbname=legion sslmode=requir",
		"a space after the =": "host=db.invalid user=legion password= zqtailsecret0123 dbname=legion sslmode=requir",
	} {
		t.Run(name, func(t *testing.T) {
			_, parseErr := pgconn.ParseConfig(dsn)
			if parseErr == nil {
				t.Fatalf("ParseConfig(%q) = nil, want pgx's refusal", dsn)
			}
			const secret = "zqtailsecret0123"
			if !strings.Contains(parseErr.Error(), secret) {
				t.Fatal("pgx's original error did not expose the planted password")
			}
			err := ConnectError("BROKER_DATABASE_URL", dsn, parseErr)
			if !strings.Contains(err.Error(), "BROKER_DATABASE_URL") || strings.Contains(err.Error(), secret) {
				t.Errorf("ConnectError = %q, want the setting name and no password", err)
			}
			var unparsed *pgconn.ParseConfigError
			if !errors.As(err, &unparsed) {
				t.Errorf("ConnectError = %v, which does not unwrap to the *pgconn.ParseConfigError", err)
			}
		})
	}
}

func TestConnectErrorRedactsThePasswordOutOfWhatItWraps(t *testing.T) {
	dsn := "postgres://legion:" + "hunter2" + "@db.internal:5432/legion"
	for _, detail := range []string{
		"failed to connect to `host=db.internal password=hunter2`",
		"cannot parse postgres://legion:hunter2" + "@db.internal:5432/legion",
	} {
		err := ConnectError("postgres_dsn", dsn, errors.New(detail))
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("error leaks the password its driver printed: %v", err)
		}
		if !strings.Contains(err.Error(), "db.internal:5432") {
			t.Errorf("error does not name the host:port it failed to reach: %v", err)
		}
	}
}

func TestNoKindOfPasswordIsPrintedHoweverTheDSNWritesIt(t *testing.T) {
	const server = "127.0.0.1:1"
	keywords := "host=127.0.0.1 port=1 user=legion dbname=legion sslmode=disable password="
	escaped := func(password string) string { return strings.ReplaceAll(url.QueryEscape(password), "+", "%20") }
	forms := map[string]func(password string) string{
		"a URL as typed": func(password string) string {
			return "postgres://legion:" + password + "@" + server + "/legion?sslmode=disable"
		},
		"an escaped URL": func(password string) string {
			return "postgres://legion:" + escaped(password) + "@" + server + "/legion?sslmode=disable"
		},
		"an escaped ?password": func(password string) string {
			return "postgres://legion@" + server + "/legion?sslmode=disable&password=" + escaped(password)
		},
		"a ?password with no user":     func(password string) string { return "postgres://" + server + "?password=" + password },
		"a second parameter, no user":  func(password string) string { return "postgres://" + server + "?sslmode=disable&password=" + password },
		"an ?sslpassword with no user": func(password string) string { return "postgres://" + server + "?sslpassword=" + password },
		"keywords as typed":            func(password string) string { return keywords + password },
		"a space after the =":          func(password string) string { return keywords + " " + password },
		"a quoted keyword": func(password string) string {
			return keywords + "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(password) + "'"
		},
	}
	holdsPart := func(text string) bool {
		return strings.Contains(text, "madeuphead") || strings.Contains(text, "zqtail")
	}
	for kind, between := range map[string]string{
		"a bare %": "%", "a % and one hex digit": "%f", "%ff": "%ff", "a byte of no UTF-8": "\xff",
		"a space": " ", "a quote": "'", "a double quote": `"`, "an @": "@", "a :": ":", "a /": "/", `a \`: `\`,
	} {
		for form, dsn := range forms {
			t.Run(kind+"/"+form, func(t *testing.T) {
				dsn := dsn("madeuphead" + between + "zqtail")
				err := Refusal("DATABASE_URL", dsn)
				if err == nil {
					config, driver := pgconn.ParseConfig(dsn)
					if driver == nil {
						password := cmp.Or(Setting(dsn, "password"), Setting(dsn, "sslpassword"))
						driver = errors.New("cannot dial `host=" + config.Host + " user=" + config.User + " password=" + password + "`")
						if !holdsPart(driver.Error()) {
							t.Fatalf("the planted error %q holds none of the password, so this row tests nothing for it", driver)
						}
					}
					if err = ConnectError("DATABASE_URL", dsn, driver); !errors.Is(err, driver) {
						t.Errorf("ConnectError = %v, which does not unwrap to the driver's error", err)
					}
				}
				if holdsPart(err.Error()) {
					t.Errorf("the error %q holds a part of the password", err)
				}
			})
		}
	}
}

func TestConnectErrorKeepsTheFieldsThatMerelyMatchThePassword(t *testing.T) {
	err := ConnectError("postgres_dsn", urlDSN("legion"), errors.New("failed to connect to `user=legion database=legion`: connection refused"))
	if !strings.Contains(err.Error(), "user=legion database=legion") {
		t.Errorf("error hides the user and database the daemon was connecting as: %v", err)
	}
}

func TestRedactPasswordReadsAValueByLibpqsRules(t *testing.T) {
	for detail, want := range map[string]string{
		`role "apppassword=zq` + `\ madeuphead0123" does not exist`:              `role "apppassword=xxxxx" does not exist`,
		`role "apppassword=zq'` + `'madeuphead0123" does not exist`:              `role "apppassword=xxxxx`,
		"`user=apppassword='zq'" + "'madeuphead0123' database=app`":              "`user=apppassword=xxxxx database=app`",
		"`user=apppassword='zq\\'" + "madeuphead0123' database=app`":             "`user=apppassword=xxxxx database=app`",
		"`user=apppassword='zq'" + "madeuphead0123 database=app`: server closed": "`user=apppassword=xxxxx",
		`role "apppassword=madeuphead0123" does not exist`:                       `role "apppassword=xxxxx" does not exist`,
	} {
		got := redactPassword(detail, nil)
		if leaked(got) || !strings.HasPrefix(got, want) {
			t.Errorf("redactPassword(%q) = %q, want it to begin %q, with none of the password", detail, got, want)
		}
	}
}

func TestSettingIsTheValueLibpqReadsOfARepeatedKey(t *testing.T) {
	for _, tc := range []struct{ name, dsn, key, want string }{
		{"a URL's query value", "postgres://db.invalid:5432/legion?sslmode=verify-full&sslkey=/keys/client.key", "sslkey", "/keys/client.key"},
		{"a URL's query value percent-decoded", "postgres://db.invalid:5432/legion?passfile=%2Fkeys%2Fdsn%20pgpass", "passfile", "/keys/dsn pgpass"},
		{"the last of a URL's repeated query keys", "postgres://db.invalid:5432/legion?passfile=/keys/first&passfile=/keys/last", "passfile", "/keys/last"},
		{"a keyword DSN's value", "host=db.invalid user=legion passfile=/keys/dsn-pgpass", "passfile", "/keys/dsn-pgpass"},
		{"a keyword DSN's quoted value", `host=db.invalid passfile='/keys/dsn pgpass' sslmode=require`, "passfile", "/keys/dsn pgpass"},
		{"the last of a keyword DSN's repeated keys", "host=db.invalid passfile=/keys/first passfile=/keys/last", "passfile", "/keys/last"},
		{"a key the DSN names not at all", "postgres://db.invalid:5432/legion?sslmode=disable", "passfile", ""},
		{"a URL's database, which its path names", "postgres://db.invalid:5432/legion?sslmode=disable", "database", "legion"},
		{"a mistyped scheme, which pgx reads as one keyword", "POSTGRES://db.invalid:5432/legion?passfile=/keys/dsn-pgpass", "passfile", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Setting(tc.dsn, tc.key); got != tc.want {
				t.Errorf("Setting(%q, %q) = %q, want %q", tc.dsn, tc.key, got, tc.want)
			}
		})
	}
}

func TestURLHasPasswordReadsEveryPlaceAReaderTakesOne(t *testing.T) {
	at, password := "@", "zqtail0123"
	for _, tc := range []struct {
		name, dsn string
		want      bool
	}{
		{"a user info's password", "postgres://legion:" + password + at + "db.invalid/legion", true},
		{"a password holding a #", "postgres://legion:zq#" + password + at + "db.invalid/legion", true},
		{"a password holding a ?", "postgresql://legion:zq?" + password + at + "db.invalid/legion", true},
		{"a space before the password", "postgres://legion: " + password + at + "db.invalid/legion", true},
		{"a user name holding a #", "postgres://leg#ion:" + password + at + "db.invalid/legion", true},
		{"a user name holding an @", "postgres://legion" + at + "server:" + password + at + "db.invalid/legion", true},
		{"a password holding an @", "postgres://legion:zq" + at + password + at + "db.invalid/legion", true},
		{"a query password", "postgres://db.invalid/legion?password=" + password, true},
		{"a query sslpassword", "postgres://db.invalid/legion?sslmode=verify-full&sslpassword=" + password, true},
		{"a query password after a URL value", "postgres://db.invalid/legion?application_name=https://ci.example&password=" + password, true},
		{"a percent-encoded query key", "postgres://db.invalid/legion?%70assword=" + password, true},
		{"a space before a query key's =", "postgres://db.invalid/legion?password =" + password, true},
		{"a query after a ? in the user name", "postgres://legion?password=" + password + at + "db.invalid/legion", true},
		{"a user info's password an empty query password overrides", "postgres://legion:" + password + at + "db.invalid/legion?password=", true},
		{"no password", "postgres://legion" + at + "db.invalid:5432/legion?sslmode=require&application_name=https://ci.example", false},
		{"an encoded @ in the user name", "postgres://legion%40server" + at + "db.invalid/legion", false},
		{"an @ in the database name", "postgres://db.invalid:5432/team" + at + "legion", false},
		{"an empty query password", "postgres://db.invalid/legion?password=&sslmode=require", false},
		{"another parameter's upper-case key", "postgres://db.invalid/legion?PASSWORD=" + password, false},
		{"a keyword DSN, which is no URL", "host=db.invalid password=" + password, false},
		{"a URL of another scheme", "https://legion:" + password + at + "db.invalid/legion", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := URLHasPassword(tc.dsn); got != tc.want {
				t.Errorf("URLHasPassword(%q) = %v, want %v", tc.dsn, got, tc.want)
			}
		})
	}
}

func TestSetRuntimeParamLeavesOneKeyForTheSetting(t *testing.T) {
	params := map[string]string{
		"DEFAULT_TRANSACTION_ISOLATION": "repeatable read",
		"Default_Transaction_Isolation": "serializable",
		"application_name":              "dispatch",
	}
	SetRuntimeParam(params, "default_transaction_isolation", "read committed")
	want := map[string]string{"default_transaction_isolation": "read committed", "application_name": "dispatch"}
	if len(params) != len(want) {
		t.Fatalf("params = %v, want %v", params, want)
	}
	for key, value := range want {
		if params[key] != value {
			t.Errorf("params = %v, want %v", params, want)
		}
	}
}
