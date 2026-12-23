package legionfacts

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type pages struct {
	events       feed
	observations feed
	changes      feed
	at           time.Time
	lost         bool
	more         bool
	unfed        bool
}

func readPages(ctx context.Context, q store.Queryer, cursors feedCursors, committed bool, safe int64, now func() time.Time, limit int, unfed bool) (pages, error) {
	checked := now()
	if !committed {
		read, err := readFeedHeads(ctx, q, safe, checked)
		if err != nil {
			return pages{}, err
		}
		read.at = now()
		return read, nil
	}
	read := pages{}
	var err error
	if read.events, err = readEventPage(ctx, q, cursors.events, safe, limit); err != nil {
		return pages{}, err
	}
	read.at = now()
	if read.observations, err = readObservationPage(ctx, q, cursors.observations, read.at, limit); err != nil {
		return pages{}, err
	}
	if read.changes, read.lost, err = readChangePage(ctx, q, cursors.changes, checked, limit); err != nil {
		return pages{}, err
	}
	read.more = read.events.full || read.observations.full
	if !read.lost {
		read.more = read.more || read.changes.full
		return read, nil
	}
	if !unfed {
		held := cursors.changes
		read.changes.position, read.changes.at, read.changes.readAt, read.lost = held.Seq, held.At, held.ReadAt, false
		read.more, read.unfed = true, true
		return read, nil
	}
	head, err := delivery.ChangesHead(ctx, q)
	if err != nil {
		return pages{}, fmt.Errorf("read the head of the delivery changes: %w", err)
	}
	read.changes.position, read.changes.at, read.changes.readAt = head.Seq, head.At, checked
	return read, nil
}

func readFeedHeads(ctx context.Context, q store.Queryer, safe int64, checked time.Time) (pages, error) {
	var observations int64
	if err := q.QueryRow(ctx, `select coalesce(max(id), 0) from legion_observations`).Scan(&observations); err != nil {
		return pages{}, fmt.Errorf("read the head of the Legion observations: %w", err)
	}
	changes, err := delivery.ChangesHead(ctx, q)
	if err != nil {
		return pages{}, fmt.Errorf("read the head of the delivery changes: %w", err)
	}
	return pages{
		events:       feed{position: safe},
		observations: feed{position: observations, ahead: observations},
		changes:      feed{position: changes.Seq, at: changes.At, readAt: checked},
	}, nil
}

type feed struct {
	position int64
	ahead    int64
	at       *time.Time
	readAt   time.Time
	touches  []touch
	filings  []filing
	full     bool
	held     bool
	count    int
	oldest   time.Time
}

type filing struct {
	issue  string
	filer  legion.SessionTitle
	legion bool
	stored string
}

type touch struct {
	project   string
	issue     string
	moved     bool
	repo      bool
	admission bool
}

func readEventPage(ctx context.Context, q store.Queryer, after, safe int64, limit int) (feed, error) {
	rows, err := q.Query(ctx, `
		select event.id, event.created_at, coalesce(issue.project_key, ''), coalesce(event.issue_key, ''),
		       coalesce(event.payload -> 'changed' @> '["parent"]', false),
		       coalesce(event.payload -> 'changed' @> '["repo"]', false),
		       case when event.actor ->> 'kind' = 'session' then coalesce(event.actor ->> 'id', '') else '' end,
		       case when event.actor ->> 'kind' = 'session'
		            then coalesce(event.actor -> 'origin' ->> 'session_title', '') else '' end
		from events event
		left join issues issue on issue.key = event.issue_key
		where event.id > $1 and event.id <= $2
		order by event.id
		limit $3
	`, after, safe, limit)
	if err != nil {
		return feed{}, fmt.Errorf("read the events after %d: %w", after, err)
	}
	defer rows.Close()
	page := feed{position: after}
	carried := map[string]map[string]bool{}
	titles := map[string]bool{}
	for rows.Next() {
		var touched touch
		var created time.Time
		var session, title string
		if err := rows.Scan(&page.position, &created, &touched.project, &touched.issue, &touched.moved, &touched.repo, &session, &title); err != nil {
			return feed{}, fmt.Errorf("read the events after %d: %w", after, err)
		}
		if page.count == 0 || created.Before(page.oldest) {
			page.oldest = created
		}
		page.count++
		if session != "" {
			if carried[session] == nil {
				carried[session] = map[string]bool{}
			}
			if title != "" {
				carried[session][title] = true
			}
		}
		if title != "" {
			titles[title] = true
		}
		if touched.project != "" {
			page.touches = append(page.touches, touched)
		}
	}
	if err := rows.Err(); err != nil {
		return feed{}, fmt.Errorf("read the events after %d: %w", after, err)
	}
	page.full = page.count == limit
	retitled, err := retitledSessions(ctx, q, after, carried)
	if err != nil {
		return feed{}, err
	}
	worked, filed, err := sessionIssues(ctx, q, slices.Sorted(maps.Keys(carried)), retitled, slices.Sorted(maps.Keys(titles)))
	if err != nil {
		return feed{}, err
	}
	page.touches = append(page.touches, worked...)
	if page.filings, err = sessionFilings(ctx, q, filed); err != nil {
		return feed{}, err
	}
	return page, nil
}

func retitledSessions(ctx context.Context, q store.Queryer, after int64, carried map[string]map[string]bool) ([]string, error) {
	titled := make([]string, 0, len(carried))
	for session, titles := range carried {
		if len(titles) > 0 {
			titled = append(titled, session)
		}
	}
	if len(titled) == 0 {
		return nil, nil
	}
	slices.Sort(titled)
	rows, err := q.Query(ctx, titleBeforeQuery, titled, after)
	if err != nil {
		return nil, fmt.Errorf("read the titles of %d sessions before event %d: %w", len(titled), after, err)
	}
	retitled := []string{}
	var session string
	var before *string
	if _, err := pgx.ForEachRow(rows, []any{&session, &before}, func() error {
		titles := carried[session]
		if before == nil || len(titles) != 1 || !titles[*before] {
			retitled = append(retitled, session)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the titles of %d sessions before event %d: %w", len(titled), after, err)
	}
	slices.Sort(retitled)
	return retitled, nil
}

const titleBeforeQuery = `
	select session.id, (
		select event.actor -> 'origin' ->> 'session_title'
		from events event
		where event.actor ->> 'kind' = 'session' and event.actor ->> 'id' = session.id
		  and event.id <= $2 and coalesce(event.actor -> 'origin' ->> 'session_title', '') <> ''
		order by event.created_at desc, event.id
		limit 1)
	from unnest($1::text[]) as session(id)`

type sessionFiling struct {
	issue, session, project, role, filer string
}

func sessionFilings(ctx context.Context, q store.Queryer, filed []sessionFiling) ([]filing, error) {
	if len(filed) == 0 {
		return nil, nil
	}
	filers := map[string]bool{}
	for _, one := range filed {
		filers[one.session] = true
	}
	titles, err := delivery.ResolveSessionTitles(ctx, q, slices.Sorted(maps.Keys(filers)))
	if err != nil {
		return nil, fmt.Errorf("resolve the titles of %d filing sessions: %w", len(filers), err)
	}
	filings := []filing{}
	for _, one := range filed {
		filer, legionSession := legion.ParseSessionTitle(titles[one.session])
		stands := legionSession && one.project != "" && filer.OfProject(one.project) &&
			filer.Role == one.role && filer.Issue == one.filer
		if stands || (!legionSession && one.project == "") {
			continue
		}
		filings = append(filings, filing{issue: one.issue, filer: filer, legion: legionSession, stored: one.project})
	}
	return filings, nil
}

func sessionIssues(ctx context.Context, q store.Queryer, sessions, retitled, titles []string) ([]touch, []sessionFiling, error) {
	named := make([]string, 0, len(titles))
	for _, title := range titles {
		if worked, worker := legion.WorkerTitle(title); worker {
			named = append(named, worked.Issue)
		}
	}
	if len(sessions) == 0 && len(named) == 0 {
		return nil, nil, nil
	}
	rows, err := q.Query(ctx, `
		select false as filed, issue.project_key, issue.key, '' as session, '' as role, '' as filer, 0::bigint as id
		from issue_sessions pair
		cross join lateral (
			select issue.project_key, issue.key from issues issue where issue.key = pair.issue_key limit 1
		) issue
		cross join lateral (
			select from issue_facts fact where fact.project_key = issue.project_key and fact.issue_key = issue.key limit 1
		) fact
		where pair.session_id = any($3::text[])
		union
		select false, issue.project_key, issue.key, '', '', '', 0
		from issues issue
		where issue.key = any($2::text[])
		union all
		select true, coalesce(filing.project_key, ''), event.issue_key, event.actor ->> 'id',
		       coalesce(filing.filer_role, ''), coalesce(filing.filer_issue, ''), event.id
		from events event
		left join lateral (
			select filing.project_key, filing.filer_role, filing.filer_issue
			from issue_filings filing where filing.issue_key = event.issue_key limit 1
		) filing on true
		where event.actor ->> 'id' = any($1::text[])
		  and event.type = 'issue.created'
		  and event.actor ->> 'kind' = 'session'
		  and event.issue_key is not null
		order by filed, key, id
	`, sessions, named, retitled)
	if err != nil {
		return nil, nil, fmt.Errorf("read the issues %d sessions can have moved: %w", len(sessions), err)
	}
	worked := []touch{}
	var filed []sessionFiling
	var isFiling bool
	var touched touch
	var one sessionFiling
	if _, err := pgx.ForEachRow(rows, []any{&isFiling, &touched.project, &touched.issue, &one.session, &one.role, &one.filer, new(int64)}, func() error {
		if !isFiling {
			worked = append(worked, touched)
			return nil
		}
		one.project, one.issue = touched.project, touched.issue
		filed = append(filed, one)
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read the issues %d sessions can have moved: %w", len(sessions), err)
	}
	return worked, filed, nil
}

func readObservationPage(ctx context.Context, q store.Queryer, cursor observationCursor, now time.Time, limit int) (feed, error) {
	ahead := max(cursor.ahead, cursor.through)
	rows, err := q.Query(ctx, `
		select observation.id, observation.observed_at, observation.project, observation.issue_key, observation.field = $4,
		       observation.issue_key = $5 and observation.field = $6,
		       case when observation.issue_key = $5 and observation.field = $6
		            then nullif(observation.value, 'null'::jsonb) end,
		       case when observation.issue_key = $5 and observation.field = $6 then (
		           select nullif(earlier.value, 'null'::jsonb)
		           from legion_observations earlier
		           where earlier.project = observation.project and earlier.issue_key = observation.issue_key
		             and earlier.field = observation.field and earlier.observed_at < observation.observed_at
		           order by earlier.observed_at desc
		           limit 1) end
		from (
		    (select id from legion_observations where id > $1 and id <= $2 and observed_at > $3)
		    union all
		    (select id from legion_observations where id > $2 order by id limit $7)
		) as unread
		join legion_observations observation on observation.id = unread.id
		order by observation.id
	`, cursor.through, ahead, cursor.aheadAt, legion.FieldTree, legion.AdmissionKey, legion.FieldAdmission, limit)
	if err != nil {
		return feed{}, fmt.Errorf("read the Legion observations after %d: %w", cursor.through, err)
	}
	defer rows.Close()
	page := feed{ahead: ahead}
	var firstHeld int64
	read := 0
	for rows.Next() {
		var id int64
		var observed time.Time
		var touched touch
		var block, before []byte
		if err := rows.Scan(&id, &observed, &touched.project, &touched.issue, &touched.moved, &touched.admission, &block, &before); err != nil {
			return feed{}, fmt.Errorf("read the Legion observations after %d: %w", cursor.through, err)
		}
		if id > ahead {
			page.ahead = id
			read++
		}
		if observed.After(now) {
			if !page.held {
				page.held, firstHeld = true, id
			}
			continue
		}
		if touched.admission {
			touched.admission = blockMoved(before, block)
		}
		page.touches = append(page.touches, touched)
	}
	if err := rows.Err(); err != nil {
		return feed{}, fmt.Errorf("read the Legion observations after %d: %w", cursor.through, err)
	}
	page.position = page.ahead
	if page.held {
		page.position = firstHeld - 1
	}
	page.full = read == limit
	return page, nil
}

func blockMoved(before, after []byte) bool {
	return !legion.SameLine(legion.AdmissionOf(before), legion.AdmissionOf(after))
}

func readChangePage(ctx context.Context, q store.Queryer, after delivery.ChangeCursor, checked time.Time, limit int) (feed, bool, error) {
	changes, err := delivery.ChangesSince(ctx, q, after.Seq, limit)
	if err != nil {
		return feed{}, false, fmt.Errorf("read the delivery changes after %d: %w", after.Seq, err)
	}
	moved := after.Through(changes, limit, checked)
	page := feed{position: moved.Seq, at: moved.At, readAt: moved.ReadAt, full: len(changes) == limit}
	repos, numbers := make([]string, 0, len(changes)), make([]int32, 0, len(changes))
	merges := []time.Time{}
	for _, change := range changes {
		if change.Kind != delivery.ChangeKindPullRequest {
			continue
		}
		number, err := strconv.ParseInt(change.Ref, 10, 32)
		if err != nil {
			continue
		}
		repos = append(repos, change.Repo)
		numbers = append(numbers, int32(number))
		if change.TOld != nil {
			merges = append(merges, *change.TOld)
		}
	}
	lost, err := delivery.CursorLost(ctx, q, after, checked)
	if err != nil {
		return feed{}, false, fmt.Errorf("read the delivery change at %d: %w", after.Seq, err)
	}
	if len(repos) == 0 {
		return page, lost, nil
	}
	rows, err := q.Query(ctx, changedPullRequestsQuery, repos, numbers)
	if err != nil {
		return feed{}, false, fmt.Errorf("read the issues of %d changed pull requests: %w", len(repos), err)
	}
	defer rows.Close()
	for rows.Next() {
		var touched touch
		if err := rows.Scan(&touched.project, &touched.issue); err != nil {
			return feed{}, false, fmt.Errorf("read the issues of %d changed pull requests: %w", len(repos), err)
		}
		page.touches = append(page.touches, touched)
	}
	if err := rows.Err(); err != nil {
		return feed{}, false, fmt.Errorf("read the issues of %d changed pull requests: %w", len(repos), err)
	}
	left, err := lostMerges(ctx, q, merges)
	if err != nil {
		return feed{}, false, err
	}
	page.touches = append(page.touches, left...)
	return page, lost, nil
}

const changedPullRequestsQuery = `
	select distinct issue.project_key, request.issue_key
	from unnest($1::text[], $2::integer[]) as given(repo, number)
	join delivery_pull_requests request on request.repo = given.repo and request.number = given.number
	join issues issue on issue.key = request.issue_key`

func lostMerges(ctx context.Context, q store.Queryer, merges []time.Time) ([]touch, error) {
	if len(merges) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, lostMergesQuery, merges)
	if err != nil {
		return nil, fmt.Errorf("read the stored merges %d changed pull requests held: %w", len(merges), err)
	}
	defer rows.Close()
	left := []touch{}
	for rows.Next() {
		var touched touch
		if err := rows.Scan(&touched.project, &touched.issue); err != nil {
			return nil, fmt.Errorf("read the stored merges %d changed pull requests held: %w", len(merges), err)
		}
		left = append(left, touched)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the stored merges %d changed pull requests held: %w", len(merges), err)
	}
	return left, nil
}

const lostMergesQuery = `
	select fact.project_key, fact.issue_key
	from issue_facts fact
	where fact.merged_at = any($1::timestamptz[]) and fact.merged_at is not null
	  and not exists (
		select 1 from delivery_pull_requests request
		where request.issue_key = fact.issue_key and request.merged_at = fact.merged_at
		  and request.unfetchable_at is null)`

type feedCursors struct {
	events       int64
	observations observationCursor
	changes      delivery.ChangeCursor
	rollAt       time.Time
}

type observationCursor struct {
	through, ahead   int64
	aheadAt, stamped time.Time
}

func readCursors(ctx context.Context, q store.Queryer) (feedCursors, bool, error) {
	rows, err := q.Query(ctx, `select name, position, at, updated_at from issue_facts_cursor where name = any($1::text[])`, cursorRows)
	if err != nil {
		return feedCursors{}, false, fmt.Errorf("read the Legion facts' cursors: %w", err)
	}
	defer rows.Close()
	var cursors feedCursors
	committed := false
	for rows.Next() {
		var name string
		var position int64
		var at *time.Time
		var stamped time.Time
		if err := rows.Scan(&name, &position, &at, &stamped); err != nil {
			return feedCursors{}, false, fmt.Errorf("read the Legion facts' cursors: %w", err)
		}
		committed = true
		switch name {
		case eventsCursor:
			cursors.events = position
		case observationsCursor:
			cursors.observations.through, cursors.observations.stamped = position, stamped
		case observationsAheadCursor:
			cursors.observations.ahead = position
			if at != nil {
				cursors.observations.aheadAt = *at
			}
		case changesCursor:
			cursors.changes = delivery.ChangeCursor{Seq: position, At: at, ReadAt: stamped}
		case rollCursor:
			if at != nil {
				cursors.rollAt = *at
			}
		}
	}
	if err := rows.Err(); err != nil {
		return feedCursors{}, false, fmt.Errorf("read the Legion facts' cursors: %w", err)
	}
	return cursors, committed, nil
}

func advanceCursors(ctx context.Context, tx pgx.Tx, cursors feedCursors, ran time.Time) error {
	var rollAt *time.Time
	if !cursors.rollAt.IsZero() {
		rollAt = &cursors.rollAt
	}
	_, err := tx.Exec(ctx, `
		insert into issue_facts_cursor (name, position, at, updated_at)
		select name, position, at, read_at
		from unnest($1::text[], $2::bigint[], $3::timestamptz[], $4::timestamptz[]) as given(name, position, at, read_at)
		on conflict (name) do update
		set position = excluded.position, at = excluded.at, updated_at = excluded.updated_at
	`, cursorRows,
		[]int64{cursors.events, cursors.observations.through, cursors.observations.ahead, cursors.changes.Seq, 0},
		[]*time.Time{nil, nil, &cursors.observations.aheadAt, cursors.changes.At, rollAt},
		[]time.Time{ran, cursors.observations.stamped, cursors.observations.aheadAt, cursors.changes.ReadAt, ran})
	if err != nil {
		return fmt.Errorf("move the Legion facts' cursors: %w", err)
	}
	return nil
}

func lockCursors(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `lock table issue_facts_cursor in share row exclusive mode`); err != nil {
		return fmt.Errorf("lock the Legion facts' cursors: %w", err)
	}
	return nil
}

func resetSinceRead(ctx context.Context, tx pgx.Tx, page pageRead) (bool, error) {
	now, committed, err := readCursors(ctx, tx)
	if err != nil {
		return false, err
	}
	if committed != page.committed || !sameCursors(now, page.from) {
		return true, nil
	}
	if page.committed {
		return false, nil
	}
	var events, observations int64
	if err := tx.QueryRow(ctx, `
		select coalesce((select max(id) from events), 0), coalesce((select max(id) from legion_observations), 0)
	`).Scan(&events, &observations); err != nil {
		return false, fmt.Errorf("read the newest ids of the logs the Legion facts' feeds page: %w", err)
	}
	return page.to.events > events || page.to.observations.through > observations || page.to.observations.ahead > observations, nil
}

func sameCursors(a, b feedCursors) bool {
	return a.events == b.events &&
		a.observations.through == b.observations.through && a.observations.ahead == b.observations.ahead &&
		a.observations.aheadAt.Equal(b.observations.aheadAt) && a.observations.stamped.Equal(b.observations.stamped) &&
		a.changes.Seq == b.changes.Seq && a.changes.ReadAt.Equal(b.changes.ReadAt) &&
		sameMoment(a.changes.At, b.changes.At) && a.rollAt.Equal(b.rollAt)
}

func sameMoment(a, b *time.Time) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Equal(*b))
}

type settingsMark struct {
	projects []string
	newest   *time.Time
}

func (m settingsMark) equal(other settingsMark) bool {
	return slices.Equal(m.projects, other.projects) && sameMoment(m.newest, other.newest)
}

func readSettingsMark(ctx context.Context, q store.Queryer) (settingsMark, error) {
	var mark settingsMark
	if err := q.QueryRow(ctx, `select coalesce(array_agg(project order by project), '{}'), max(updated_at) from legion_settings`).
		Scan(&mark.projects, &mark.newest); err != nil {
		return settingsMark{}, fmt.Errorf("read the Legion settings' mark: %w", err)
	}
	return mark, nil
}

func readChangesPending(ctx context.Context, q store.Queryer) (bool, error) {
	var pending bool
	if err := q.QueryRow(ctx, `select exists (select from delivery_changes_pending)`).Scan(&pending); err != nil {
		return false, fmt.Errorf("read whether the delivery outbox holds a change: %w", err)
	}
	return pending, nil
}

// CursorAge answers how long ago the consumer last read its feeds, as the oldest of the cursors'
// updated_at measured against now, and false when no cursor row exists at all, which is a
// database no pass has committed on. It is what the board's header reads to say how fresh the
// stored facts are.
//
// Every pass that reads a page stamps the events cursor and the roll row with the moment it ran
// at, and the cursor of the observations read ahead with the moment its last page read the
// observations at, whether or not that feed held anything new; the observations cursor with that
// page's moment where the pass ended holding no observation; and the change cursor with the moment
// one of its pages last read the change log to its end (advanceCursors). So the age is the time
// since the last pass ran, since the last pass that held no observation, or since a pass last read
// the change log to its end, whichever is oldest. A pass that ends holding an observation newer
// than the moment of the page that read it, one a daemon whose clock leads Dispatch's stamped ahead
// or one that committed after the page read its moment and before it read the observations
// (readObservationPage), leaves the observations cursor's stamp at the last pass that held none,
// so the age grows with the hold while that observation's row waits, until a pass reads it and
// holds none. A pass catching up a backlog of changes reads as old as its last read of the whole
// log. It is not how long ago the last change arrived. A pass runs on a wake alone (Run), and an
// idle pass, which finds every feed at its head (idlePass), reads no page and stamps nothing, so in
// a deployment where nothing is written the age grows with the clock while the stored facts lose
// nothing: an open issue's facts are closed at the reader's clock (Row.At), and nothing a pass
// reads has moved. Once half the change log's retention has passed since a page last read the log
// to its end, no pass is idle (idlePass), so the next pass a wake earns reads a page and stamps the
// cursors again. A caller whose clock stands behind the writing process's reads a negative age, as
// it would of any moment another process stamped.
func CursorAge(ctx context.Context, q store.Queryer, now time.Time) (time.Duration, bool, error) {
	var oldest *time.Time
	if err := q.QueryRow(ctx, `select min(updated_at) from issue_facts_cursor`).Scan(&oldest); err != nil {
		return 0, false, fmt.Errorf("read the age of the Legion facts' cursors: %w", err)
	}
	if oldest == nil {
		return 0, false, nil
	}
	return now.Sub(*oldest), true, nil
}
