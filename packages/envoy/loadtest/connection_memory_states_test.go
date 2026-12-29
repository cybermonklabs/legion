package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
)

// sessionsTestDatabase makes a database that no other test's sessions are in.
func sessionsTestDatabase(t *testing.T) string {
	t.Helper()
	admin := shapeTestAdmin(t)
	name := fmt.Sprintf("loadtest_sessions_%d", time.Now().UnixNano())
	exec := func(sql string) {
		conn, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		if _, err := conn.Exec(context.Background(), sql); err != nil {
			t.Error(err)
		}
	}
	exec("create database " + name)
	t.Cleanup(func() { exec("drop database if exists " + name + " with (force)") })
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func holdSession(t *testing.T, dsn, application string) *pgx.Conn {
	t.Helper()
	conn, err := connectAs(context.Background(), dsn, application)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func sessionAnswers(c *pgx.Conn) bool { return c.Ping(context.Background()) == nil }

func countSessions(t *testing.T, dsn string) connectionMemoryState {
	t.Helper()
	var out bytes.Buffer
	if err := connectionMemoryStatesCommand(context.Background(), []string{"-pg-file", credentialTestFile(t, dsn), "-state", "drain"}, clocktest.New(cgWinStart), &out); err != nil {
		t.Fatal(err)
	}
	var f connectionMemoryStates
	if err := json.Unmarshal(out.Bytes(), &f); err != nil || len(f.States) != 1 || f.States[0].Name != "drain" || len(f.States[0].Counts) != 1 {
		t.Fatalf("the count at the drain printed %s (%v), want the one state drain with one count", &out, err)
	}
	return f.States[0]
}

func poolSizes(c sessionCount) map[string]int {
	out := map[string]int{}
	for pool, sessions := range c.Pools {
		out[pool] = len(sessions)
	}
	return out
}

func credentialTestFile(t *testing.T, dsn string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "pg-url")
	if err := os.WriteFile(file, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestTheCountNamesDispatchsPoolsAndLeavesNoSession(t *testing.T) {
	dsn := sessionsTestDatabase(t)
	first := holdSession(t, dsn, "")
	for _, name := range []string{"", "", "dispatch-rooms", "dispatch-listener 0a1b", "dispatch-listener 2c3d", "loadgen-pg-statements", "psql"} {
		holdSession(t, dsn, name)
	}
	got := countSessions(t, dsn).Counts[0]
	if want := map[string]int{"unnamed": 3, "dispatch-rooms": 1, "dispatch-listener": 2}; !maps.Equal(poolSizes(got), want) {
		t.Errorf("on a server that names no lease pool the sessions are %v, want %v: the harness's own left out", poolSizes(got), want)
	}
	if i := slices.IndexFunc(got.Pools["unnamed"], func(s dispatchSession) bool { return s.PID == first.PgConn().PID() }); i < 0 || time.Since(got.Pools["unnamed"][i].Started) > time.Hour {
		t.Errorf("the count holds %+v, want the first session's pid %d and its start", got.Pools["unnamed"], first.PgConn().PID())
	}
	holdSession(t, dsn, "dispatch-leases")
	if got, want := poolSizes(countSessions(t, dsn).Counts[0]), (map[string]int{"shared": 3, "dispatch-rooms": 1, "dispatch-listener": 2, "dispatch-leases": 1}); !maps.Equal(got, want) {
		t.Errorf("on a server that names its lease pool the sessions are %v, want %v", got, want)
	}
	watch := holdSession(t, dsn, "loadgen-test-watch")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var left int
		if err := watch.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname = current_database() and application_name = $1`, connectionMemoryApplication).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d sessions of the count still stand", left)
		}
	}
}

func TestTheDrainsCountHoldsTheInstancesHugePages(t *testing.T) {
	dsn := sessionsTestDatabase(t)
	watch := holdSession(t, dsn, "loadgen-test-watch")
	var want string
	if err := watch.QueryRow(context.Background(), "show huge_pages_status").Scan(&want); err != nil {
		t.Fatal(err)
	}
	read := func(dsn string) (status, why string) {
		var out bytes.Buffer
		if err := connectionMemoryStatesCommand(context.Background(), []string{"-pg-file", credentialTestFile(t, dsn), "-state", "drain"}, clocktest.New(cgWinStart), &out); err != nil {
			t.Fatal(err)
		}
		var f struct {
			HugePages struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			} `json:"huge_pages"`
			States []connectionMemoryState `json:"states"`
		}
		if err := json.Unmarshal(out.Bytes(), &f); err != nil || len(f.States) != 1 || len(f.States[0].Counts) != 1 {
			t.Fatalf("the count at the drain printed %s (%v), want its one count", &out, err)
		}
		return f.HugePages.Status, f.HugePages.Error
	}
	if status, why := read(dsn); status != want || why != "" {
		t.Errorf("the drain's count gives huge_pages_status %q (%q), want the server's %q", status, why, want)
	}
	if status, why := read(behindLink(t, dsn, 0, 0, 1)); status != "" || !strings.Contains(why, "connect") {
		t.Errorf("a server that takes no connection after the count gives huge_pages_status %q (%q), want none and why", status, why)
	}
}

func TestTheSplitEndsTheSharedPoolsSessionsAlone(t *testing.T) {
	dsn := sessionsTestDatabase(t)
	shared := []*pgx.Conn{holdSession(t, dsn, ""), holdSession(t, dsn, "")}
	others := []*pgx.Conn{holdSession(t, dsn, "dispatch-leases"), holdSession(t, dsn, "dispatch-room-appends")}
	harness := holdSession(t, dsn, "loadgen-pg-statements")
	file, pg := filepath.Join(t.TempDir(), "states.json"), credentialTestFile(t, dsn)
	c := clocktest.New(cgWinStart.Add(40 * time.Second))
	c.MoveAtEachArm(t)
	run := func(state string) error {
		return connectionMemoryStatesCommand(context.Background(), []string{"-pg-file", pg, "-state", state, "-states", file}, c, &bytes.Buffer{})
	}
	for _, state := range []string{"step_end", "shared_ended"} {
		if err := run(state); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
	}
	for i, conn := range shared {
		if sessionAnswers(conn) {
			t.Errorf("the shared pool's session %d still answers", i)
		}
	}
	for i, conn := range append(others, harness) {
		if !sessionAnswers(conn) {
			t.Errorf("session %d, of another pool or the harness, was ended", i)
		}
	}
	if err := run("stopped"); err == nil || !strings.Contains(err.Error(), "2 sessions of Dispatch still stand") {
		t.Errorf("the state stopped with two sessions left ended with %v, want them named", err)
	}
	for _, conn := range others {
		if err := conn.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if err := run("stopped"); err != nil {
		t.Fatalf("stopped: %v", err)
	}
	f, _, err := readStepFile[connectionMemoryStates](file, "states", "the states of the sessions' memory", false)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		name  string
		pools map[string]int
	}{
		{"step_end", map[string]int{"shared": 2, "dispatch-leases": 1, "dispatch-room-appends": 1}},
		{"shared_ended", map[string]int{"dispatch-leases": 1, "dispatch-room-appends": 1}},
		{"stopped", map[string]int{}},
	}
	if len(f.States) != len(want) {
		t.Fatalf("the file holds %d states, want %d: %+v", len(f.States), len(want), f.States)
	}
	for i, w := range want {
		s := f.States[i]
		if s.Name != w.name || len(s.Counts) != 2 || !maps.Equal(poolSizes(s.Counts[0]), w.pools) || !maps.Equal(poolSizes(s.Counts[1]), w.pools) {
			t.Errorf("state %d is %s with %+v, want %s with %v at both ends", i, s.Name, s.Counts, w.name, w.pools)
		}
		if first := s.From.Add(time.Minute - time.Nanosecond).Truncate(time.Minute); s.To.Sub(first) != 3*time.Minute || !s.To.Equal(s.To.Truncate(time.Minute)) {
			t.Errorf("%s runs from %s to %s, want three whole clock minutes after its start", s.Name, s.From, s.To)
		}
	}
}

func TestTheStatesCommandRefusesWhatItCannotRun(t *testing.T) {
	file := credentialTestFile(t, "postgres://example.invalid/dispatch")
	for want, args := range map[string][]string{
		"-pg-file is required":    {"-state", "drain"},
		"-state \"idle\" is not":  {"-pg-file", file, "-state", "idle"},
		"-states is required":     {"-pg-file", file, "-state", "shared_ended"},
		"unexpected argument \"x": {"-pg-file", file, "-state", "drain", "x"},
	} {
		if err := connectionMemoryStatesCommand(context.Background(), args, clocktest.New(cgWinStart), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v ended with %v, want %q", args, err, want)
		}
	}
}
