package storetest

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// Exercise the public command helper on every original corpus URL, not on net/url's parsed
// form: net/url rejects the multi-host IPv6 cases and rewrites some user-info escapes and raw
// @ delimiters. The string API keeps those cases testable and follows libpq instead.
func TestPostgresCommandKeepsTheSharedPgURLCorpusPasswordsOutOfArgv(t *testing.T) {
	body, err := os.ReadFile("../../../../scripts/fixtures/pg-url.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Accepted []struct {
			URL          string
			Bare         string
			Password     *string
			LibpqRefuses string `json:"libpq_refuses"`
		}
		Refused []struct {
			URL string
		}
	}
	if err := json.Unmarshal(body, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus.Accepted) == 0 || len(corpus.Refused) == 0 {
		t.Fatal("the shared pg-url corpus must hold accepted and refused URLs")
	}
	for i, accepted := range corpus.Accepted {
		t.Run(fmt.Sprintf("accepted_%02d", i+1), func(t *testing.T) {
			const inherited = "the-callers-own-password"
			t.Setenv("PGPASSWORD", inherited)
			command := PostgresCommand(t, accepted.URL, "psql", "--no-password", "--command=select 1")
			wantArgs := []string{"psql", "--dbname=" + accepted.Bare, "--no-password", "--command=select 1"}
			if !slices.Equal(command.Args, wantArgs) {
				t.Error("command arguments differ from the password-free URL and requested arguments")
			}
			wantPassword := inherited
			if accepted.Password != nil {
				wantPassword = *accepted.Password
			}
			var password string
			var given bool
			for _, entry := range command.Env {
				if value, ok := strings.CutPrefix(entry, "PGPASSWORD="); ok {
					password, given = value, true
				}
			}
			if !given || password != wantPassword {
				t.Error("the command's PGPASSWORD does not match the effective password")
			}
			if accepted.LibpqRefuses == "" && strings.Contains(command.String(), "not-a-secret") {
				t.Error("the command line exposes a corpus password")
			}
			if got := os.Getenv("PGPASSWORD"); got != inherited {
				t.Error("the caller's PGPASSWORD changed")
			}
		})
	}
	for i, refused := range corpus.Refused {
		t.Run(fmt.Sprintf("refused_%02d", i+1), func(t *testing.T) {
			returned := false
			message := fatalOf(t, func(tb testing.TB) {
				PostgresCommand(tb, refused.URL, "psql")
				returned = true
			})
			if returned {
				t.Error("a refused URL returned a command that a caller could run")
			}
			if strings.Contains(message, "not-a-secret") || strings.Contains(message, refused.URL) {
				t.Error("the refusal exposes the URL or its password")
			}
		})
	}
}

func TestPostgresCommandRefusesSSLPasswordsBeforeReturningACommand(t *testing.T) {
	const inherited = "not-a-secret-inherited-password"
	const sslPassword = "not-a-secret-ssl-passphrase"
	const encodedSSLPassword = "not-a-secret-ssl%2Dpassphrase"
	for _, key := range []string{"sslpassword", "sslpass%77ord"} {
		t.Run(key, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				url  string
			}{
				{"single_host", "postgres://tester@db.invalid/app?" + key + "=" + sslPassword},
				{"query_after_userinfo_password", "postgresql://tester:not-a-secret-userinfo@db.invalid/app?sslmode=verify-full&" + key + "=" + encodedSSLPassword},
				{"query_after_ordinary_password", "postgres://tester@db.invalid/app?password=not-a-secret-query&" + key + "=" + sslPassword},
				{"query_before_empty_ordinary_password", "postgresql://tester@db.invalid/app?" + key + "=" + sslPassword + "&password="},
				{"multiple_ipv6_hosts_without_database_path", "postgres://[::1]:5432,db.invalid?" + key + "=" + sslPassword + "&dbname=app"},
				{"socket_host", "postgresql:///app?host=%2Ftmp&" + key + "=" + sslPassword},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Setenv("PGPASSWORD", inherited)
					for _, tool := range []string{"pg_dump", "pg_restore"} {
						t.Run(tool, func(t *testing.T) {
							returned := false
							message := fatalOf(t, func(tb testing.TB) {
								PostgresCommand(tb, tc.url, tool, "--no-password")
								returned = true
							})
							if returned {
								t.Error("a URL with an SSL password returned a command that a caller could run")
							}
							if message == "" {
								t.Error("a URL with an SSL password did not produce a refusal")
							}
							for _, secret := range []string{tc.url, sslPassword, encodedSSLPassword, inherited, "not-a-secret-userinfo", "not-a-secret-query"} {
								if strings.Contains(message, secret) {
									t.Error("the refusal exposes the URL or a password")
									break
								}
							}
							if os.Getenv("PGPASSWORD") != inherited {
								t.Error("the caller's PGPASSWORD changed")
							}
						})
					}
				})
			}
		})
	}
}

func TestPostgresCommandKeepsEmptySSLPasswordsAndOrdinaryPasswordPrecedence(t *testing.T) {
	const inherited = "not-a-secret-inherited-password"
	for _, tc := range []struct {
		name     string
		url      string
		bare     string
		password string
	}{
		{
			name:     "inherits_password",
			url:      "postgres://tester@db.invalid/app?sslpassword=&sslmode=verify-full",
			bare:     "postgres://tester@db.invalid/app?sslpassword=&sslmode=verify-full",
			password: inherited,
		},
		{
			name:     "userinfo_overrides_inherited_password",
			url:      "postgresql://tester:not-a-secret-userinfo@db.invalid/app?sslpassword=&sslmode=verify-full",
			bare:     "postgresql://tester@db.invalid/app?sslpassword=&sslmode=verify-full",
			password: "not-a-secret-userinfo",
		},
		{
			name:     "query_overrides_userinfo_password",
			url:      "postgres://tester:not-a-secret-userinfo@db.invalid/app?sslpass%77ord=&pass%77ord=not-a-secret-query&sslmode=verify-full",
			bare:     "postgres://tester@db.invalid/app?sslpass%77ord=&sslmode=verify-full",
			password: "not-a-secret-query",
		},
		{
			name:     "empty_query_overrides_userinfo_password",
			url:      "postgresql://tester:not-a-secret-userinfo@db.invalid/app?password=&sslpassword=&sslmode=verify-full",
			bare:     "postgresql://tester@db.invalid/app?sslpassword=&sslmode=verify-full",
			password: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PGPASSWORD", inherited)
			command := PostgresCommand(t, tc.url, "psql", "--no-password", "--command=select 1")
			wantArgs := []string{"psql", "--dbname=" + tc.bare, "--no-password", "--command=select 1"}
			if !slices.Equal(command.Args, wantArgs) {
				t.Error("command arguments differ from the password-free URL and requested arguments")
			}
			var password string
			var given bool
			for _, entry := range command.Env {
				if value, ok := strings.CutPrefix(entry, "PGPASSWORD="); ok {
					password, given = value, true
				}
			}
			if !given || password != tc.password {
				t.Error("the command's PGPASSWORD does not match the effective password")
			}
			for _, secret := range []string{inherited, "not-a-secret-userinfo", "not-a-secret-query"} {
				if strings.Contains(command.String(), secret) {
					t.Error("the command line exposes a password")
					break
				}
			}
			if os.Getenv("PGPASSWORD") != inherited {
				t.Error("the caller's PGPASSWORD changed")
			}
		})
	}
}
