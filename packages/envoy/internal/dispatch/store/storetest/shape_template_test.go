package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

	use, err := ServerTemplate(testwait.Context(t), os.Getenv(DatabaseURLEnv))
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
	if _, err := ServerTemplate(testwait.Context(t), other); err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") || !strings.Contains(err.Error(), wantServer) {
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
			_, err := ServerTemplate(testwait.Context(t), other.String())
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
	if got, err := ServerTemplate(testwait.Context(t), equivalent.String()); err != nil || got.Name != want || !got.Found {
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
	_, err := ServerTemplate(testwait.Context(t), "postgres://alice:secret@host/db?port=invalid&password=secret")
	if err == nil {
		t.Fatal("ServerTemplate accepted an invalid port")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Error("ServerTemplate printed a credential")
	}
}

const serverTemplateProcessEnv = "STORETEST_SERVER_TEMPLATE_PROCESS"
const serverTemplateGateEnv = "STORETEST_SERVER_TEMPLATE_GATE"

func TestServerTemplateWorksFromANonTestProcessWithItsOwnFlags(t *testing.T) {
	t.Parallel()
	s := rowScheme(t)
	admin := rowAdmin(t, s)
	digest := rowDigest(t)
	child, input := startServerTemplateProcess(t, rowSet(s, digest, ""), "reuse", "")
	input.Close()
	child.WaitExit(t, "the application process creating and reusing its migrated template")
	if child.Cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("application process failed:\n%s", child.Output.String())
	}
	name := s.templateName(digest, currentLogin(t, admin))
	for _, line := range []string{"server-template-child: made " + name, "server-template-child: reused " + name} {
		if !strings.Contains(child.Output.String(), line) {
			t.Errorf("application output lacks %q:\n%s", line, child.Output.String())
		}
	}
	if !databaseExists(t, admin, name) {
		t.Fatalf("the application process left no template %s", name)
	}
}

func TestServerTemplateCancellationEndsItsWaitAndReleasesItsConnection(t *testing.T) {
	t.Parallel()
	s := rowScheme(t)
	admin := rowAdmin(t, s)
	digest := rowDigest(t)
	gate, err := strconv.ParseInt(randomHex(t, 7), 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(testwait.Context(t), "select pg_advisory_lock($1)", gate); err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() {
		if _, err := admin.Exec(context.Background(), "select pg_advisory_unlock($1)", gate); err != nil {
			t.Errorf("release the session-ending barrier: %v", err)
		}
	})
	child, input := startServerTemplateProcess(t, rowSet(s, digest, ""), "cancel", strconv.FormatInt(gate, 10))
	child.WaitForOutput(t, "server-template-child: session wait armed")
	pid := testwait.Until(t, "the session-ending query to wait behind the row's barrier", func() (int, bool) {
		select {
		case <-child.Exited:
			t.Fatalf("the application exited before its session-ending query reached the barrier:\n%s", child.Output.String())
		default:
		}
		var pid int
		if err := admin.QueryRow(testwait.Context(t), `select coalesce((select pid from pg_stat_activity
			where application_name = $1 and $2::int = any(pg_blocking_pids(pid))), 0)`,
			templateApplicationName(child.Cmd.Process.Pid), int(admin.PgConn().PID())).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	if _, err := input.Write([]byte("c")); err != nil {
		t.Fatal(err)
	}
	child.WaitForOutput(t, "server-template-child: cancelled and connection closed")
	// The barrier stays held: a detached query could finish only after it is released.
	var stillWaiting bool
	if err := admin.QueryRow(testwait.Context(t), `select exists (select from pg_locks
		where pid = $1 and locktype = 'advisory' and not granted)`, pid).Scan(&stillWaiting); err != nil {
		t.Fatal(err)
	}
	if stillWaiting {
		t.Fatal("ServerTemplate returned while its session-ending query still waited on the barrier")
	}
	awaitBackendEnd(t, admin, pid, "the cancelled application's template connection")
	if name := s.templateName(digest, currentLogin(t, admin)); databaseExists(t, admin, name) {
		t.Fatalf("the cancelled build was renamed to the completed template %s", name)
	}
	input.Close()
	child.WaitExit(t, "the cancelled application process ending after its database work")
	if child.Cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("cancelled application process failed:\n%s", child.Output.String())
	}
}

func startServerTemplateProcess(t *testing.T, set rowOpenSet, mode, gate string) (*cmdtest.Process, io.WriteCloser) {
	t.Helper()
	if os.Getenv(serverTemplateProcessEnv) != "" {
		t.Fatal("a server-template application child cannot start another copy")
	}
	raw, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), os.Args[0], "--application-flag=kept")
	cmd.Env = append(os.Environ(), openSetEnv+"="+string(raw), serverTemplateProcessEnv+"="+mode, serverTemplateGateEnv+"="+gate)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = input.Close() })
	return cmdtest.Start(t, "the non-test server-template application", cmd), input
}

func serverTemplateProcess() int {
	if err := runServerTemplateProcess(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func runServerTemplateProcess() error {
	flags := flag.NewFlagSet("server-template-application", flag.ContinueOnError)
	application := flags.String("application-flag", "", "an application flag unrelated to testing")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return err
	}
	if *application != "kept" || flag.Parsed() {
		return fmt.Errorf("the application's own flags were not kept apart from global testing flags")
	}
	ctx, stop := context.WithTimeout(context.Background(), rowChildTimeout)
	defer stop()
	server := os.Getenv(DatabaseURLEnv)
	if os.Getenv(serverTemplateProcessEnv) == "reuse" {
		first, err := ServerTemplate(ctx, server)
		if err != nil {
			return err
		}
		if first.Found || flag.Parsed() {
			return fmt.Errorf("the application did not create its template with global flags unparsed")
		}
		fmt.Println("server-template-child: made " + first.Name)
		second, err := ServerTemplate(ctx, server)
		if err != nil {
			return err
		}
		if !second.Found || second.Name != first.Name || flag.Parsed() {
			return fmt.Errorf("the application did not reuse its template with global flags unparsed")
		}
		fmt.Println("server-template-child: reused " + second.Name)
		return nil
	}
	gate, err := strconv.ParseInt(os.Getenv(serverTemplateGateEnv), 10, 64)
	if err != nil {
		return err
	}
	var left *pgx.Conn
	openSet.migrate = func(ctx context.Context, databaseURL string) error {
		if err := migrateRowSet(ctx, databaseURL, ""); err != nil {
			return err
		}
		var err error
		left, err = pgx.Connect(ctx, databaseURL)
		if err != nil {
			return err
		}
		// A temporary view shadows the catalogue only on the template connection. Its advisory
		// barrier holds the real endSessionsOn query, without replacing any production helper.
		_, err = openConn.conn.conn.Exec(ctx, fmt.Sprintf(`create temp view pg_stat_activity as
			select activity.* from pg_catalog.pg_stat_activity activity,
			(select pg_advisory_xact_lock(%d::bigint)) barrier`, gate))
		if err == nil {
			fmt.Println("server-template-child: session wait armed")
		}
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	read := make(chan struct{})
	go func() {
		var signal [1]byte
		_, _ = os.Stdin.Read(signal[:])
		cancel()
		close(read)
	}()
	defer func() {
		_ = os.Stdin.Close()
		<-read
	}()
	_, err = ServerTemplate(ctx, server)
	if left != nil {
		_ = left.Close(context.Background())
	}
	if !errors.Is(err, context.Canceled) {
		return fmt.Errorf("the cancelled application returned %v, want context.Canceled", err)
	}
	<-read
	if flag.Parsed() || openConn.conn == nil || !openConn.conn.conn.IsClosed() {
		return fmt.Errorf("the cancelled application parsed global flags or kept its connection open")
	}
	fmt.Println("server-template-child: cancelled and connection closed")
	_, err = io.Copy(io.Discard, os.Stdin)
	return err
}
