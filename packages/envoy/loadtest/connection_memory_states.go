package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const (
	connectionMemoryStatesFile      = "connection-memory-states.json"
	connectionMemorySplitStatesFile = "connection-memory-states-memory.json"
	connectionMemoryApplication     = "loadgen-connection-memory"
)

const (
	memoryStateDrain       = "drain"
	memoryStateStepEnd     = "step_end"
	memoryStateSharedEnded = "shared_ended"
	memoryStateStopped     = "stopped"
)

const (
	memoryStateMinutes  = 3
	memorySessionsPoll  = 2 * time.Second
	memorySessionsGone  = time.Minute
	memorySessionsReads = 30 * time.Second
	memoryHugePagesRead = 10 * time.Second
)

// The shared pool's sessions name no pool. A server from before every other pool had a name leaves its
// lease, outbox, listen, horizon and text tree sessions without one too, so there the group is unnamed.
const (
	sessionPoolShared  = "shared"
	sessionPoolUnnamed = "unnamed"
	sessionPoolLeases  = "dispatch-leases"
	sessionPoolPrefix  = "dispatch-"
)

const dispatchSessionsSQL = `
select pid, backend_start, coalesce(application_name, '') from pg_stat_activity
where datname = current_database() and usename = current_user and backend_type = 'client backend' and pid <> pg_backend_pid()
  and coalesce(application_name, '') not like 'loadgen-%' and coalesce(application_name, '') <> 'psql'
order by pid`

const endSessionsSQL = `
select count(*) filter (where pg_terminate_backend(a.pid))
from pg_stat_activity a join unnest($1::int[], $2::timestamptz[]) as s(pid, started) on a.pid = s.pid and a.backend_start = s.started`

type connectionMemoryStates struct {
	HugePages *hugePages              `json:"huge_pages,omitempty"`
	States    []connectionMemoryState `json:"states"`
}

type hugePages struct {
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

type connectionMemoryState struct {
	Name   string         `json:"name"`
	From   time.Time      `json:"from,omitzero"`
	To     time.Time      `json:"to,omitzero"`
	Counts []sessionCount `json:"counts"`
}

type sessionCount struct {
	At    time.Time                    `json:"at"`
	Pools map[string][]dispatchSession `json:"pools"`
}

type dispatchSession struct {
	PID     uint32    `json:"pid"`
	Started time.Time `json:"backend_start"`
}

func (c sessionCount) group() string {
	if _, ok := c.Pools[sessionPoolUnnamed]; ok {
		return sessionPoolUnnamed
	}
	return sessionPoolShared
}

func (c sessionCount) shared() []dispatchSession { return c.Pools[c.group()] }

func (c sessionCount) total() int {
	n := 0
	for _, sessions := range c.Pools {
		n += len(sessions)
	}
	return n
}

func sessionsWithout(sessions, others []dispatchSession) []dispatchSession {
	return slices.DeleteFunc(slices.Clone(sessions), func(s dispatchSession) bool { return slices.Contains(others, s) })
}

func countDispatchSessions(ctx context.Context, conn *pgx.Conn, at time.Time) (sessionCount, error) {
	c := sessionCount{At: at.UTC(), Pools: map[string][]dispatchSession{}}
	rows, err := conn.Query(ctx, dispatchSessionsSQL)
	if err != nil {
		return c, fmt.Errorf("count Dispatch's sessions: %w", err)
	}
	var session dispatchSession
	var application string
	if _, err := pgx.ForEachRow(rows, []any{&session.PID, &session.Started, &application}, func() error {
		pool, _, _ := strings.Cut(application, " ")
		if !strings.HasPrefix(pool, sessionPoolPrefix) {
			pool = sessionPoolUnnamed
		}
		c.Pools[pool] = append(c.Pools[pool], dispatchSession{PID: session.PID, Started: session.Started.UTC()})
		return nil
	}); err != nil {
		return c, fmt.Errorf("count Dispatch's sessions: %w", err)
	}
	if unnamed, ok := c.Pools[sessionPoolUnnamed]; ok && len(c.Pools[sessionPoolLeases]) > 0 {
		delete(c.Pools, sessionPoolUnnamed)
		c.Pools[sessionPoolShared] = unnamed
	}
	return c, nil
}

type sessionReader struct {
	dsn   string
	clock clock.Clock
}

// with gives each read a connection of its own, so that no session of the harness stands while a state holds.
func (r sessionReader) with(ctx context.Context, do func(context.Context, *pgx.Conn) error) error {
	ctx, cancel := context.WithTimeout(ctx, memorySessionsReads)
	defer cancel()
	conn, err := connectAs(ctx, r.dsn, connectionMemoryApplication)
	if err != nil {
		return fmt.Errorf("connect to the run's database: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return do(ctx, conn)
}

func (r sessionReader) count(ctx context.Context) (c sessionCount, err error) {
	err = r.with(ctx, func(ctx context.Context, conn *pgx.Conn) (err error) {
		c, err = countDispatchSessions(ctx, conn, r.clock.Now())
		return err
	})
	return c, err
}

func (r sessionReader) hugePages(ctx context.Context) *hugePages {
	ctx, cancel := context.WithTimeout(ctx, memoryHugePagesRead)
	defer cancel()
	var h hugePages
	if err := r.with(ctx, func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, "show huge_pages_status").Scan(&h.Status)
	}); err != nil {
		h.Error = strings.Join(strings.Fields(err.Error()), " ")
	}
	return &h
}

func (r sessionReader) end(ctx context.Context, sessions []dispatchSession) error {
	pids, started := make([]int32, 0, len(sessions)), make([]time.Time, 0, len(sessions))
	for _, s := range sessions {
		pids, started = append(pids, int32(s.PID)), append(started, s.Started)
	}
	return r.with(ctx, func(ctx context.Context, conn *pgx.Conn) error {
		var ended int
		if err := conn.QueryRow(ctx, endSessionsSQL, pids, started).Scan(&ended); err != nil {
			return fmt.Errorf("end the shared pool's sessions: %w", err)
		}
		return nil
	})
}

// until counts again and again until left finds no session that should have gone.
func (r sessionReader) until(ctx context.Context, left func(sessionCount) int) (sessionCount, error) {
	for deadline := r.clock.Now().Add(memorySessionsGone); ; {
		c, err := r.count(ctx)
		if err != nil {
			return c, err
		}
		n := left(c)
		if n == 0 {
			return c, nil
		}
		if !r.clock.Now().Before(deadline) {
			return c, fmt.Errorf("%d sessions of Dispatch still stand after %s", n, memorySessionsGone)
		}
		if !sleepUntilOn(ctx, r.clock, r.clock.Now().Add(memorySessionsPoll)) {
			return c, ctx.Err()
		}
	}
}

func (r sessionReader) hold(ctx context.Context, name string) (connectionMemoryState, error) {
	s := connectionMemoryState{Name: name}
	left := func(sessionCount) int { return 0 }
	switch name {
	case memoryStateSharedEnded:
		before, err := r.count(ctx)
		if err != nil {
			return s, err
		}
		if err := r.end(ctx, before.shared()); err != nil {
			return s, err
		}
		left = func(c sessionCount) int {
			return len(before.shared()) - len(sessionsWithout(before.shared(), c.shared()))
		}
	case memoryStateStopped:
		left = sessionCount.total
	}
	start, err := r.until(ctx, left)
	if err != nil {
		return s, err
	}
	s.From = r.clock.Now().UTC()
	s.To = wholeMinuteFrom(s.From).Add(memoryStateMinutes * time.Minute)
	if !sleepUntilOn(ctx, r.clock, s.To) {
		return s, ctx.Err()
	}
	end, err := r.count(ctx)
	if err != nil {
		return s, err
	}
	s.Counts = []sessionCount{start, end}
	return s, nil
}

func wholeMinuteFrom(t time.Time) time.Time {
	if m := t.Truncate(time.Minute); !m.Equal(t) {
		return m.Add(time.Minute)
	}
	return t
}

func runConnectionMemoryStates(args []string) error {
	return connectionMemoryStatesCommand(context.Background(), args, clock.Real(), os.Stdout)
}

func connectionMemoryStatesCommand(ctx context.Context, args []string, c clock.Clock, out io.Writer) error {
	fs := newCommandFlagSet("connection-memory-states", "-pg-file <file> -state drain | -pg-file <file> -state step_end|shared_ended|stopped -states <file>",
		fmt.Sprintf(`Records Dispatch's database sessions, each by its pool, its pid and its backend_start, for connection-memory to
divide the instance's memory by. A session's pool is its application_name; the shared pool's sessions have
none ("shared", or "unnamed" on a server that leaves other pools without one too). The harness's own sessions,
loadgen-* and psql, are left out, and each read closes its own.

-state drain counts once, reads the instance's huge_pages_status (or says why it could not, which loses no count)
and prints both with the state, whose times cluster.sh adds. The others add a state to -states,
with a count at its start and one at its end, and hold it until %d whole clock minutes have passed: step_end as
Dispatch stands; shared_ended once it has ended every session of the shared pool (pg_terminate_backend);
stopped once no session of Dispatch is left.`, memoryStateMinutes))
	pgFile := fs.String("pg-file", "", "file holding the run instance's login as a Postgres URL (required)")
	state := fs.String("state", "", "the state to record: drain, step_end, shared_ended or stopped (required)")
	states := fs.String("states", "", "the JSON file the state is added to (required but with -state drain)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *pgFile == "":
		return errors.New("-pg-file is required: the file that holds the instance's login")
	case !slices.Contains([]string{memoryStateDrain, memoryStateStepEnd, memoryStateSharedEnded, memoryStateStopped}, *state):
		return fmt.Errorf("-state %q is not drain, step_end, shared_ended or stopped", *state)
	case *state != memoryStateDrain && *states == "":
		return fmt.Errorf("-states is required with -state %s: the file the state is added to", *state)
	}
	var dsn string
	if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &dsn}); err != nil {
		return err
	}
	r := sessionReader{dsn: dsn, clock: c}
	if *state == memoryStateDrain {
		count, err := r.count(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(connectionMemoryStates{HugePages: r.hugePages(ctx), States: []connectionMemoryState{{Name: memoryStateDrain, Counts: []sessionCount{count}}}})
	}
	file, _, err := readStepFile[connectionMemoryStates](*states, "states", "the states of the sessions' memory", true)
	if err != nil {
		return err
	}
	held, err := r.hold(ctx, *state)
	if err != nil {
		return fmt.Errorf("the state %s: %w", *state, err)
	}
	file.States = append(file.States, held)
	if err := writeIndentedJSON(*states, file); err != nil {
		return err
	}
	newLogger("connection-memory-states").Printf("%s held from %s to %s: %d sessions of Dispatch at its start, %d at its end", held.Name,
		held.From.Format(time.RFC3339), held.To.Format(time.RFC3339), held.Counts[0].total(), held.Counts[1].total())
	return nil
}
