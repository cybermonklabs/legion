package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const rosterSessionsTimeout = 10 * time.Minute

type rosterSessions struct {
	rosterAuthorPlan
	Registered         int                   `json:"registered"`
	Added              int                   `json:"added"`
	FromCopy           int                   `json:"from_copy"`
	MadeUp             int                   `json:"made_up"`
	AddedWithoutEvents int                   `json:"added_without_events"`
	AddedRegistryLive  *bool                 `json:"added_registry_live,omitempty"`
	Traffic            *sessionTrafficRecord `json:"traffic,omitempty"`
	IDs                []string              `json:"ids,omitempty"`
}

func (r rosterSessions) says() string {
	says := fmt.Sprintf("Dispatch sees %d sessions, %d of them registered: the other %d (%d with events in the copy, %d made up) are in the answers it gets and nowhere else, so the run shows neither the bus nor the listener with that many",
		r.Registered+r.Added, r.Registered, r.Added, r.FromCopy, r.MadeUp)
	if r.RequiredAuthorSessions > 0 {
		says += fmt.Sprintf("; %d of the %d sessions whose items the replay's writes change are registered, and those writes, %.3g of all writes, change the items of these alone",
			r.RegisteredAuthorSessions, r.RequiredAuthorSessions, r.AuthorWriteShare)
	}
	if r.AddedRegistryLive != nil {
		says += fmt.Sprintf("; an added session read live through a Dispatch pod's GET /v1/registry/<id>: %t", *r.AddedRegistryLive)
	}
	return says
}

func (r rosterSessions) refusal() string {
	if r.Registered < 0 || r.FromCopy < 0 || r.MadeUp < 0 || r.FromCopy+r.MadeUp != r.Added {
		return fmt.Sprintf("counts %d registered and %d added sessions, %d of them with events in the copy and %d made up, which do not add up", r.Registered, r.Added, r.FromCopy, r.MadeUp)
	}
	return ""
}

func newRosterSessions(registered []string, added int, actors []string) rosterSessions {
	rec := rosterSessions{Registered: len(registered), Added: added, rosterAuthorPlan: rosterAuthorPlan{RegisteredIDs: registered}}
	taken := make(map[string]bool, len(registered)+added)
	for _, id := range registered {
		taken[id] = true
	}
	for _, id := range actors {
		if len(rec.IDs) == added {
			break
		}
		if id == "" || taken[id] {
			continue
		}
		rec.IDs = append(rec.IDs, id)
		taken[id] = true
	}
	rec.FromCopy = len(rec.IDs)
	rec.MadeUp, rec.AddedWithoutEvents = added-rec.FromCopy, added-rec.FromCopy
	for i := len(registered); len(rec.IDs) < added; i++ {
		if id := sessionID(i); !taken[id] {
			rec.IDs = append(rec.IDs, id)
			taken[id] = true
		}
	}
	return rec
}

func readRosterSessions(path string) (rosterSessions, error) {
	var rec rosterSessions
	b, err := os.ReadFile(path)
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return rec, fmt.Errorf("%s is no list of loadgen roster-sessions: %w", path, err)
	}
	if why := rec.refusal(); why != "" {
		return rec, fmt.Errorf("%s %s: write it again with loadgen roster-sessions", path, why)
	}
	if len(rec.IDs) != rec.Added {
		return rec, fmt.Errorf("%s counts %d added sessions and names %d: write it again with loadgen roster-sessions", path, rec.Added, len(rec.IDs))
	}
	if len(rec.RegisteredIDs) != rec.Registered {
		return rec, fmt.Errorf("%s counts %d registered sessions and names %d: write it again with loadgen roster-sessions", path, rec.Registered, len(rec.RegisteredIDs))
	}
	taken := make(map[string]bool, rec.Registered+rec.Added)
	for _, id := range rec.RegisteredIDs {
		if !rosterRegistrable.MatchString(id) || taken[id] {
			return rec, fmt.Errorf("%s registers the invalid or repeated session %q: write it again with loadgen roster-sessions", path, id)
		}
		taken[id] = true
	}
	for _, id := range rec.IDs {
		if id == "" || taken[id] {
			return rec, fmt.Errorf("%s adds the session %q, which is empty, registered or added twice: write it again with loadgen roster-sessions", path, id)
		}
		taken[id] = true
	}
	return rec, nil
}

// The index events_session_actor_created_at_idx holds the actors in the order of their ids, so each step reads one entry of it.
const rosterSessionsSQL = `with recursive actors as (
	(select actor->>'id' as id, created_at from events
		where actor->>'kind' = 'session' order by actor->>'id', created_at desc limit 1)
	union all
	select next.id, next.created_at from actors cross join lateral (
		select actor->>'id' as id, created_at from events
			where actor->>'kind' = 'session' and actor->>'id' > actors.id order by actor->>'id', created_at desc limit 1) next
)
select id from actors where id ~ '^[-_=.a-zA-Z0-9]+$' and not id = any($1::text[]) order by created_at desc, id limit $2`

func copySessionActors(ctx context.Context, conn *pgx.Conn, registered []string, added int) ([]string, error) {
	rows, err := conn.Query(ctx, rosterSessionsSQL, registered, added)
	if err != nil {
		return nil, fmt.Errorf("read the sessions with events in the copy: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the sessions with events in the copy: %w", err)
	}
	return ids, nil
}

func runRosterSessions(args []string) error {
	return rosterSessionsCommand(context.Background(), args, os.Stdout)
}

func rosterSessionsCommand(ctx context.Context, args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("roster-sessions", "-pg-file <file> -mix <file> -copy <file> [-mix-hour <hour>] -session-multiple <s> [-registered-session-multiple <g>] [-schedule <file>] -out <file>",
		"Writes one shared population for run -roster-sessions and roster-front -sessions.\n"+
			"Registers the copied-item authors with the most planned writes first. The added sessions are distinct event actors,\n"+
			"most recent first, excluding registered ids. Only a seed can fill a shortfall with generated ids.\n"+
			"Prints the population counts and author-pool sizes without session ids.")
	pgFile := fs.String("pg-file", "", "file holding the copy's Postgres URL (required)")
	mix := fs.String("mix", "", "the saved mix the replay sends (required)")
	copyPath := fs.String("copy", "", "copy.json whose source allows made-up ids only for a seed (required)")
	hour := fs.String("mix-hour", mixHourPeak, "the replay's -mix-hour")
	sessions := fs.Float64("session-multiple", 1, "the replay's -session-multiple")
	registered := fs.Float64("registered-session-multiple", 0, "the replay's -registered-session-multiple; 0 registers all, so no session is added")
	schedulePath := fs.String("schedule", "", "the replay's -schedule, which a load by agents that a schedule shapes requires")
	out := fs.String("out", "", "the file to write (required)")
	changes := &mixChangeFlags{}
	fs.Var(changes, "mix-change", "the replay's change of the saved mix, repeatable")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *pgFile == "" || *mix == "" || *out == "" || *copyPath == "":
		return errors.New("-pg-file, -mix, -copy and -out are required")
	case !finite(*sessions) || *sessions <= 0:
		return fmt.Errorf("-session-multiple must be more than 0, not %g", *sessions)
	case !finite(*registered) || *registered < 0 || *registered > *sessions:
		return fmt.Errorf("-registered-session-multiple must be from 0 to -session-multiple's %g, not %g", *sessions, *registered)
	}
	doc, mixSHA, err := readMixFile(*mix)
	if err != nil {
		return err
	}
	copyRecord, copySHA, err := readCopyRecordPath(*copyPath)
	if err != nil {
		return err
	}
	o := mixReplayOptions{sessions: *sessions, registered: *registered, hour: *hour, rate: 1, rngSeed: 1, changes: []string(*changes)}
	if doc.Agents != nil {
		o.rate = doc.Agents.Multiple
	}
	if *schedulePath != "" {
		if o.schedule, err = readMixSchedule(*schedulePath); err != nil {
			return err
		}
	}
	s, err := planMixSetup(o, doc, mixSHA, copyRecord, copySHA, dryMixPools(4096))
	if err != nil {
		return err
	}
	dsn, err := os.ReadFile(*pgFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, rosterSessionsTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, strings.TrimSpace(string(dsn)))
	if err != nil {
		return fmt.Errorf("connect to the copy: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	authors, err := loadRosterAuthors(ctx, conn, s)
	if err != nil {
		return err
	}
	actors, err := copySessionActors(ctx, conn, authors.RegisteredIDs, s.sessions-s.registered)
	if err != nil {
		return err
	}
	rec := newRosterSessions(authors.RegisteredIDs, s.sessions-s.registered, actors)
	rec.rosterAuthorPlan = authors
	if err := writeIndentedJSON(*out, rec); err != nil {
		return err
	}
	if rec.MadeUp > 0 && copyRecord.Source.Kind != copySourceSeed {
		return fmt.Errorf("the production copy has only %d session actors for %d added sessions: %d would have no event; use a copy with enough distinct session actors (shortfall recorded in %s)", rec.FromCopy, rec.Added, rec.MadeUp, *out)
	}
	rec.IDs = nil
	rec.RegisteredIDs = nil
	return json.NewEncoder(stdout).Encode(rec)
}
