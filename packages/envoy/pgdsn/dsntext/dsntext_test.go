package dsntext

import "testing"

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
