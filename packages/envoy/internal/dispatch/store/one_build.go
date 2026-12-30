package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

const serverRecordsSessions = `exists (select from public.server_process_session_recording r where r.instance = p.instance and r.session_recording = 1)`

// ErrNoServer is a refusal because server_processes is empty, so nobody can say which build writes.
var ErrNoServer = errors.New("server_processes names no server, so nobody can say which build writes")

// WritingServer is a server that can write. Every row of server_processes is one, because a server that hung can write again
// after its heartbeat has lapsed.
type WritingServer struct {
	Instance string
	Commit   string
	// Records says whether the server records the use of agent sessions.
	Records bool
}

func buildName(commit string) string { return cmp.Or(commit, "unstamped") }

// ServersInTheWay refuses because of the servers that it names. A roll-out replaces them, so the refusal can pass by itself.
type ServersInTheWay struct {
	// Build is the commit that every server had to run, where one was asked for.
	Build string
	// Silent are the servers that record no use of agent sessions, whatever commit they run.
	Silent []WritingServer
	// Others are the further servers that run another commit than Build.
	Others []WritingServer
}

func (refusal *ServersInTheWay) Error() string {
	named := func(servers []WritingServer, form string) []string {
		names := make([]string, len(servers))
		for index, server := range servers {
			names[index] = fmt.Sprintf(form, server.Instance, buildName(server.Commit))
		}
		return names
	}
	var reasons []string
	if len(refusal.Silent) != 0 {
		reasons = append(reasons, "a server that records no use of agent sessions can write beside the fill: "+
			strings.Join(named(refusal.Silent, "instance %s, commit %s"), "; "))
	}
	if len(refusal.Others) != 0 {
		reasons = append(reasons, fmt.Sprintf("%s, and this program is commit %s: use the program of the build that every server runs",
			strings.Join(named(refusal.Others, "the server %s runs commit %s"), ", "), buildName(refusal.Build)))
	}
	return strings.Join(reasons, "; ")
}

// RequireOneBuild refuses with ServersInTheWay unless every server that can write runs build and records the use of agent
// sessions: the lists and rules of another build can differ from the ones that the caller judges by.
func RequireOneBuild(ctx context.Context, q Queryer, build string) error {
	if build == "" {
		return errors.New("this program does not know its own commit, so it cannot say whether every server runs the same build")
	}
	return requireServers(ctx, q, build, func(server WritingServer) bool { return server.Commit == build })
}

// RequireSessionRecords refuses with ServersInTheWay unless every server that can write records the use of agent sessions.
func RequireSessionRecords(ctx context.Context, q Queryer) error {
	return requireServers(ctx, q, "", func(WritingServer) bool { return true })
}

func requireServers(ctx context.Context, q Queryer, build string, runsBuild func(WritingServer) bool) error {
	rows, err := q.Query(ctx, `select p.instance::text, p.commit, `+serverRecordsSessions+`
		from public.server_processes p order by p.started_at, p.instance`)
	if err != nil {
		return fmt.Errorf("read the servers beside the key fill: %w", err)
	}
	servers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[WritingServer])
	if err != nil {
		return fmt.Errorf("read the servers beside the key fill: %w", err)
	}
	if len(servers) == 0 {
		return ErrNoServer
	}
	refusal := &ServersInTheWay{Build: build}
	for _, server := range servers {
		switch {
		case !server.Records:
			refusal.Silent = append(refusal.Silent, server)
		case !runsBuild(server):
			refusal.Others = append(refusal.Others, server)
		}
	}
	if len(refusal.Silent)+len(refusal.Others) != 0 {
		return refusal
	}
	return nil
}
