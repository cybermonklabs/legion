package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

var mixReadable = `(select readable.key from public.projects readable where ` + access.ProjectClause("readable.key", mixSharedTokenViewer) + `)`

type mixListText func(list string) string

func (text mixListText) of(list string) string {
	if text == nil {
		return list
	}
	return text(list)
}

func readMixListText(ctx context.Context, conn *pgx.Conn) (mixListText, error) {
	var named string
	if err := conn.QueryRow(ctx, `select coalesce('(' || string_agg(quote_literal(named.key), ', ' order by named.key) || ')', '(null::text)')
		from `+mixReadable+` named(key)`).Scan(&named); err != nil {
		return nil, fmt.Errorf("the projects that the shared token reads: %w", err)
	}
	return func(list string) string { return strings.ReplaceAll(list, mixReadable, named) }, nil
}

func mixIssueReadable(key string) string {
	return `(select owning.project_key from public.issues owning where owning.key = ` + key + `) in ` + mixReadable
}

func mixSharedTokenItem(alias string) string {
	file := `(select file.session_id from public.artifacts file where file.id = ` + alias + `.artifact_id)`
	return `(select case when owning.project_key is null then ` + access.OwnedRowClause("null::text", file, mixSharedTokenViewer) + `
			else owning.project_key in ` + mixReadable + ` end
		from (select coalesce((select issue.project_key from public.issues issue where issue.key = ` + alias + `.issue_key),
			(select document.project_key from public.artifacts document where document.id = ` + alias + `.artifact_id)) as project_key offset 0) owning)
		and ` + outsideProbeItems(alias)
}

// mixListed keeps calls of a step's listed apart, which need not be safe for several goroutines.
var mixListed sync.Mutex

func (s *mixSetup) listing(name string) func(rows int) {
	began := time.Now()
	return func(rows int) {
		if s.listed != nil {
			mixListed.Lock()
			defer mixListed.Unlock()
			s.listed(name, rows, time.Since(began))
		}
	}
}

// mixListConnections is how many connections read a step's lists. At ten times the data the longest list
// takes more than an eighth of the time of all lists together, so a ninth connection would end nothing sooner.
const mixListConnections = 8

// mixLongLists are the lists that take longest on a large copy, the longest first. A long list that begins
// after the others keeps the step waiting while the other connections have nothing left to read.
var mixLongLists = []string{
	"the targets of PATCH /api/v1/comments/{id}",
	mixEditableDocuments,
	"the targets of POST /api/v1/results/{id}/retract",
	"the kinds of a day's POST /api/v1/issues/{key}/comments",
	"the targets of POST /api/v1/artifacts/{id}/plan-reviews",
	"the targets of POST /api/v1/artifacts/{id}/approval-requests",
	"the targets of PUT /api/v1/me/documents/{id}/read",
	"the document blocks",
	"the queries of GET /api/v1/reference-reads",
	"the targets of POST /api/v1/issues/{key}/results",
	"the targets of GET /api/v1/artifacts/{id}/versions/{number}",
	"the targets of GET /api/v2/artifacts/{id}/versions/{number}",
	"the kinds of a day's POST /api/v1/issues/{key}/artifacts",
	mixShortLists,
	"the targets of POST /api/v1/issues/{key}/results/dry-run",
	"the people with a comment",
	"the targets of POST /api/v1/artifacts/{id}/edits",
}

// mixListRead reads lists over one connection while other reads do the same. It writes to no part of the
// pools that another read writes to or reads: such a part is for put, which runs once every list is read, in
// the order of the reads.
type mixListRead struct {
	name string
	read func(ctx context.Context, conn *pgx.Conn) (put func(), err error)
}

func readMixLists(ctx context.Context, pgURL string, reads []mixListRead) error {
	order := make([]int, len(reads))
	for i := range order {
		order[i] = i
	}
	place := func(i int) int {
		if at := slices.Index(mixLongLists, reads[i].name); at >= 0 {
			return at
		}
		return len(mixLongLists)
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(place(a), place(b)) })
	next := make(chan int, len(order))
	for _, i := range order {
		next <- i
	}
	close(next)
	puts := make([]func(), len(reads))
	group, reading := errgroup.WithContext(ctx)
	for range min(mixListConnections, len(reads)) {
		group.Go(func() error {
			conn, err := openMixListSession(reading, pgURL)
			if err != nil {
				return err
			}
			defer closeMixListSession(conn)
			for i := range next {
				if puts[i], err = reads[i].read(reading, conn); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	for _, put := range puts {
		if put != nil {
			put()
		}
	}
	return nil
}

func openMixListSession(ctx context.Context, pgURL string) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, `set work_mem = '2GB'; set max_parallel_workers_per_gather = 8`); err != nil {
		closeMixListSession(conn)
		return nil, fmt.Errorf("the list session's memory: %w", err)
	}
	return conn, nil
}

// closeMixListSession also waits for the request that ends a list on the server: pgx sends it in the
// background once the context ends, and a process that is gone before leaves the list running.
func closeMixListSession(conn *pgx.Conn) {
	_ = conn.Close(context.Background())
	<-conn.PgConn().CleanupDone()
}

// entriesByMount gives the entries that takes names by their route, and the routes, in the order of the
// entries. A route's list is its first entry's that finds rows.
func (s *mixSetup) entriesByMount(takes func(e *mixEntry) bool) (mounts []string, of map[string][]*mixEntry) {
	of = map[string][]*mixEntry{}
	for _, e := range s.entries {
		if !takes(e) {
			continue
		}
		mount := e.Method + " " + e.Route
		if of[mount] == nil {
			mounts = append(mounts, mount)
		}
		of[mount] = append(of[mount], e)
	}
	return mounts, of
}
