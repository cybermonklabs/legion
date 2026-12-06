package storetest

import (
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestServerTemplateFindsTheTemplateOpenUses: the seed's entry to the server's migrated template
// (ServerTemplate) runs Open's own find-or-make path, so once Open has resolved the template in
// this binary, ServerTemplate on the same server answers it found, under the same name, and names
// the server by its host and port or socket directory and port alone. A server other than the one
// the process's template connection is open on is refused before any look, naming both, since
// that connection would answer for its own server.
func TestServerTemplateFindsTheTemplateOpenUses(t *testing.T) {
	t.Parallel()
	Open(t)
	templates.Lock()
	want := templates.byKey[openKey].name
	templates.Unlock()

	use, err := ServerTemplate(t.Context(), os.Getenv(DatabaseURLEnv))
	if err != nil {
		t.Fatalf("ServerTemplate on the server Open uses: %v", err)
	}
	if !use.Found || use.Name != want {
		t.Fatalf("ServerTemplate answered %+v; want the template Open uses, %s, found", use, want)
	}
	config, err := pgx.ParseConfig(databaseURL(shared.server, "postgres"))
	if err != nil {
		t.Fatal("the test server's connection settings are invalid")
	}
	wantServer := serverTemplateAddress(shared.server, config)
	if use.Server != wantServer || strings.Contains(use.Server, "@") {
		t.Errorf("ServerTemplate named the server %q; want its address alone, %s", use.Server, wantServer)
	}
	if use.Took <= 0 {
		t.Errorf("ServerTemplate took %s; want the time of its look", use.Took)
	}

	other := "postgres://" + "nobody" + "@" + "127.0.0.1:1/postgres"
	if _, err := ServerTemplate(t.Context(), other); err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") || !strings.Contains(err.Error(), wantServer) {
		t.Errorf("ServerTemplate on another server answered %v; want a refusal naming 127.0.0.1:1 and %s", err, wantServer)
	}

	for _, test := range []struct{ name, key, value string }{
		{"socket directory", "host", "/different/socket"},
		{"socket directory with plus", "host", "/different+socket"},
		{"port", "port", strconv.Itoa(int(config.Port%65535 + 1))},
		{"login", "user", config.User + "_different"},
	} {
		t.Run("refuses a query override of the "+test.name, func(t *testing.T) {
			other := shared.server
			query := other.Query()
			query.Set(test.key, test.value)
			query.Set("password", "planted-secret")
			other.RawQuery = query.Encode()
			_, err := ServerTemplate(t.Context(), other.String())
			if err == nil || !strings.Contains(err.Error(), "that connection answers for its own server and login alone") {
				t.Fatalf("ServerTemplate did not refuse another effective %s: %v", test.name, err)
			}
			if strings.Contains(err.Error(), "planted-secret") {
				t.Error("ServerTemplate printed a credential")
			}
		})
	}

	equivalent := shared.server
	equivalent.Host = "ignored.invalid:1"
	equivalent.User = url.UserPassword("ignored", "planted-secret")
	query := equivalent.Query()
	query.Set("host", config.Host)
	query.Set("port", strconv.Itoa(int(config.Port)))
	query.Set("user", config.User)
	equivalent.RawQuery = query.Encode()
	if got, err := ServerTemplate(t.Context(), equivalent.String()); err != nil || got.Name != want || !got.Found {
		t.Errorf("ServerTemplate refused query overrides naming the open server and login: %v", err)
	}
}

func TestServerTemplateNamesTheServerWithoutCredentials(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, raw, want string
	}{
		{"host", "postgres://alice:secret@db.example/seed", "db.example"},
		{"host and port", "postgres://alice:secret@db.example:5544/seed", "db.example:5544"},
		{"IPv6 and port", "postgres://alice:secret@[::1]:5544/seed", "[::1]:5544"},
		{"socket", "postgres://alice:secret@/seed?host=%2Fvar%2Frun%2Fpostgresql", "/var/run/postgresql"},
		{"socket and port", "postgres://alice:secret@/seed?host=%2Fvar%2Frun%2Fpostgresql&port=5544", "/var/run/postgresql:5544"},
		{"decoded socket", "postgres://alice:secret@/seed?host=%2Fa%20socket%2Fpg%2Blocal&port=5544", "/a socket/pg+local:5544"},
		{"authority overridden", "postgres://alice:secret@ignored:1/seed?host=%2Fsocket&port=5544", "/socket:5544"},
		{"last query override wins", "postgres://alice:secret@ignored:1/seed?host=%2Ffirst&host=%2Fsecond&port=5543&port=5544", "/second:5544"},
		{"literal plus socket", "postgres://alice:secret@/seed?host=%2Fa+socket&port=5544", "/a+socket:5544"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, err := url.Parse(test.raw)
			if err != nil {
				t.Fatal(err)
			}
			config, err := pgx.ParseConfig(databaseURL(*server, "postgres"))
			if err != nil {
				t.Fatal("the fixture's connection settings are invalid")
			}
			if got := serverTemplateAddress(*server, config); got != test.want {
				t.Errorf("serverTemplateAddress = %q, want %q", got, test.want)
			}
		})
	}
}

func TestServerTemplateConnectionIdentityIncludesSocketEndpointsAndLogin(t *testing.T) {
	t.Parallel()
	const first = "postgres://alice:secret@/db?host=%2Ffirst&port=5544&sslmode=disable"
	firstConfig, err := pgx.ParseConfig(first)
	if err != nil {
		t.Fatal("the first fixture's connection settings are invalid")
	}
	for _, test := range []struct {
		name, other string
		same        bool
	}{
		{"same socket", first, true},
		{"another socket directory", "postgres://alice:secret@/db?host=%2Fsecond&port=5544&sslmode=disable", false},
		{"another socket port", "postgres://alice:secret@/db?host=%2Ffirst&port=5545&sslmode=disable", false},
		{"another effective login", first + "&user=bob", false},
		{"query overrides authority", "postgres://ignored:secret@ignored:1/db?host=%2Ffirst&port=5544&user=alice&sslmode=disable", true},
		{"last query overrides win", first + "&host=%2Fsecond&port=5545", false},
		{"different alternate socket", first + "&host=%2Ffirst,%2Fsecond", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			b, err := pgx.ParseConfig(test.other)
			if err != nil {
				t.Fatal("the other fixture's connection settings are invalid")
			}
			if got := sameServerTemplateConnection(firstConfig, b); got != test.same {
				t.Errorf("sameServerTemplateConnection = %t, want %t", got, test.same)
			}
		})
	}
}

func TestServerTemplateConnectionIdentityIgnoresTLSFallbacksButKeepsOtherEndpoints(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, first, second string
		same                bool
	}{
		{"TLS fallback", "postgres://alice@first:5544/db?sslmode=prefer", "postgres://alice@first:5544/db?sslmode=require", true},
		{"same alternate socket", "postgres://alice@/db?host=%2Ffirst,%2Fsecond&port=5544", "postgres://alice@/db?host=%2Ffirst,%2Fsecond&port=5544,5544", true},
		{"different alternate socket", "postgres://alice@/db?host=%2Ffirst,%2Fsecond&port=5544", "postgres://alice@/db?host=%2Ffirst,%2Fthird&port=5544", false},
		{"different alternate port", "postgres://alice@/db?host=%2Ffirst,%2Fsecond&port=5544,5544", "postgres://alice@/db?host=%2Ffirst,%2Fsecond&port=5544,5545", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			first, err := pgx.ParseConfig(test.first)
			if err != nil {
				t.Fatal("the first fixture's connection settings are invalid")
			}
			second, err := pgx.ParseConfig(test.second)
			if err != nil {
				t.Fatal("the second fixture's connection settings are invalid")
			}
			if got := sameServerTemplateConnection(first, second); got != test.same {
				t.Errorf("sameServerTemplateConnection = %t, want %t", got, test.same)
			}
		})
	}
}

func TestServerTemplateRejectsInvalidConnectionSettingsWithoutCredentials(t *testing.T) {
	t.Parallel()
	_, err := ServerTemplate(t.Context(), "postgres://alice:secret@host/db?port=invalid&password=secret")
	if err == nil {
		t.Fatal("ServerTemplate accepted an invalid port")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Error("ServerTemplate printed a credential")
	}
}
