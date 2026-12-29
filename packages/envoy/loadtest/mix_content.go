package main

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	mixUploadRoute  = "POST /api/v1/issues/{key}/artifacts"
	mixCommentRoute = "POST /api/v1/issues/{key}/comments"
	mixPatchRoute   = "PATCH /api/v1/issues/{key}"
	mixEditRoute    = "POST /api/v1/artifacts/{id}/edits"
)

type mixRecorded[T any] struct {
	rows    []T
	issues  []string
	of      map[string][]int
	leftOut int
}

func (d *mixRecorded[T]) add(issue string, row T) {
	if d.of == nil {
		d.of = map[string][]int{}
	}
	if len(d.of[issue]) == 0 {
		d.issues = append(d.issues, issue)
	}
	d.of[issue] = append(d.of[issue], len(d.rows))
	d.rows = append(d.rows, row)
}

func (d *mixRecorded[T]) draw(r *rand.Rand, issue string) (row T, own, held bool) {
	if len(d.rows) == 0 {
		return row, false, false
	}
	if of := d.of[issue]; len(of) > 0 {
		return d.rows[of[r.IntN(len(of))]], true, true
	}
	return d.rows[r.IntN(len(d.rows))], false, true
}

type mixRecordedUpload struct {
	artifact string
	name     string
	document bool
	again    bool
	size     int
}

type mixRecordedComment struct {
	body     string
	replicas []string
	replyTo  string
	mentions int
	delivery string
}

type mixRecordedChange struct {
	fields []string
	status string
}

type mixIssueState struct {
	status   string
	labels   []string
	priority *int
	parent   string
	blockers []string
}

type mixWriteContents struct {
	uploads   mixRecorded[mixRecordedUpload]
	comments  mixRecorded[mixRecordedComment]
	changes   mixRecorded[mixRecordedChange]
	issues    map[string]mixIssueState
	turns     *mixTurns
	filesOnly bool
}

func (c *mixWriteContents) issuesOf(mount string) []string {
	switch mount {
	case mixUploadRoute:
		return c.uploads.issues
	case mixCommentRoute:
		return c.comments.issues
	case mixPatchRoute:
		return c.changes.issues
	}
	return nil
}

func (c *mixWriteContents) uploadedAgain(multiple int) []string {
	seen := map[string]bool{}
	var ids []string
	for _, row := range c.uploads.rows {
		if !row.document || !row.again || seen[row.artifact] {
			continue
		}
		seen[row.artifact] = true
		for replica := range multiple {
			ids = append(ids, copyReplicaID(row.artifact, replica))
		}
	}
	return ids
}

type mixTurns struct {
	mu    sync.Mutex
	taken map[string]int
}

func (t *mixTurns) away(of string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.taken[of]++
	return t.taken[of]%2 == 1
}

type mixWriteContent struct {
	Of          string `json:"of,omitempty"`
	Rows        int    `json:"rows"`
	LeftOut     int    `json:"left_out,omitempty"`
	NotReplayed string `json:"not_replayed,omitempty"`
	Fallback    string `json:"fallback,omitempty"`
}

var mixContentNotReplayed = map[string]string{
	mixCommentRoute: "comments that name a person or answer one, anchored comments, suggestions and answers of an ask",
	mixPatchRoute: "closes, with the asks they withdraw, the checks they read and the events of the issues above and below; " +
		"changes of an assignee, a route, a repository, a rank, components, a due date or links",
}

var mixContentFallbacks = map[string]string{
	mixUploadRoute:  "the copy holds no document of an issue written again in the window, so each upload is a new file of random bytes",
	mixCommentRoute: "the copy holds no safe comment of the window, so each comment is words alone",
	mixPatchRoute:   "the copy holds no change of an open issue in the window, so each change is a title",
	mixEditRoute:    "the copy holds no document written again in the window, so each edit goes to any document of two versions",
}

func (s *mixSetup) writeContent() map[string]mixWriteContent {
	of, _, _ := s.uploadWindow()
	c := &s.pools.content
	out := map[string]mixWriteContent{}
	for _, e := range s.entries {
		mount := e.Method + " " + e.Route
		got, fellBack := mixWriteContent{Of: of, NotReplayed: mixContentNotReplayed[mount]}, false
		switch mount {
		case mixUploadRoute:
			got.Rows, got.LeftOut = len(c.uploads.rows), c.uploads.leftOut
			fellBack = got.Rows == 0 || c.filesOnly
		case mixCommentRoute:
			got.Rows, got.LeftOut = len(c.comments.rows), c.comments.leftOut
			fellBack = got.Rows == 0
		case mixPatchRoute:
			got.Rows, got.LeftOut = len(c.changes.rows), c.changes.leftOut
			fellBack = got.Rows == 0
		case mixEditRoute:
			if pool := s.pools.targets[mount]; pool != nil && pool.inWindow {
				got.Rows = len(pool.sources.list)
			}
			fellBack = got.Rows == 0
		default:
			continue
		}
		if fellBack {
			got.Fallback = mixContentFallbacks[mount]
		}
		out[mount] = got
	}
	return out
}

func mixWithin(column string, from, to time.Time) string {
	quote := func(at time.Time) string { return "'" + at.UTC().Format(time.RFC3339Nano) + "'::timestamptz" }
	return column + ` >= ` + quote(from) + ` and ` + column + ` < ` + quote(to)
}

func loadMixWriteContents(ctx context.Context, conn *pgx.Conn, s *mixSetup) (mixWriteContents, error) {
	c := mixWriteContents{turns: &mixTurns{taken: map[string]int{}}}
	form, err := versionForm(ctx, conn)
	if err != nil {
		return c, err
	}
	loaded := map[string]bool{}
	for _, e := range s.entries {
		mount := e.Method + " " + e.Route
		if loaded[mount] {
			continue
		}
		loaded[mount] = true
		switch mount {
		case mixUploadRoute:
			err = c.loadUploads(ctx, conn, s, form, e.source.Statuses["2xx"])
		case mixCommentRoute:
			err = c.loadComments(ctx, conn, s)
		case mixPatchRoute:
			err = c.loadChanges(ctx, conn, s)
		}
		if err != nil {
			return c, err
		}
	}
	return c, nil
}

// loadUploads reads the day's uploads from the versions they made. An edit makes a later version of
// a document as an upload does, and the copy tells them apart by count alone: of a day of
// production, the later versions kept are as many as its landed uploads less the files and the new
// documents.
func (c *mixWriteContents) loadUploads(ctx context.Context, conn *pgx.Conn, s *mixSetup, form versions.Form, landed float64) error {
	_, from, to := s.uploadWindow()
	uploaded := ` from public.artifact_versions v join public.artifacts a on a.id = v.artifact_id
		join public.issues i on i.key = a.issue_key
		where a.session_id is null and not (a.is_primary and v.number = 1) and ` + mixWithin("v.created_at", from, to) + `
			and ` + mixSourceIssue("a.issue_key", 1)
	document := `(a.kind = 'doc' and ` + form.IsDocument("v") + `)`
	var once, again float64
	if err := conn.QueryRow(ctx, `select count(*) filter (where not (`+document+` and v.number > 1)), count(*) filter (where `+document+` and v.number > 1)`+uploaded,
		s.spans).Scan(&once, &again); err != nil {
		return err
	}
	keep := 1.0
	if !s.seeded() && again > 0 {
		keep = min(1, max(0, landed-once)/again)
	}
	c.filesOnly = s.seeded() && again == 0
	rows, err := conn.Query(ctx, `select a.issue_key, a.id::text, a.name, `+document+`, v.number > 1, coalesce(v.size, 0)`+uploaded+`
			and i.closed_at is null and `+mixSharedTokenIssue+` and not `+refs.DocumentRetired("a.id")+`
			and not exists (select 1 from public.artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		order by md5(v.id::text) limit $2`, s.spans, mixPoolLimit)
	if err != nil {
		return err
	}
	var issue string
	var row mixRecordedUpload
	var versionsKept []mixRecordedUpload
	var versionsOf []string
	_, err = pgx.ForEachRow(rows, []any{&issue, &row.artifact, &row.name, &row.document, &row.again, &row.size}, func() error {
		switch {
		case row.document && c.filesOnly:
			c.uploads.leftOut++
		case row.document && row.again:
			versionsKept, versionsOf = append(versionsKept, row), append(versionsOf, issue)
		default:
			c.uploads.add(issue, row)
		}
		return nil
	})
	kept := int(math.Round(keep * float64(len(versionsKept))))
	for k, version := range versionsKept[:kept] {
		c.uploads.add(versionsOf[k], version)
	}
	c.uploads.leftOut += len(versionsKept) - kept
	return err
}

const mixCommentPoolLimit = 10000

func (c *mixWriteContents) loadComments(ctx context.Context, conn *pgx.Conn, s *mixSetup) error {
	_, from, to := s.uploadWindow()
	rows, err := conn.Query(ctx, `select c.issue_key, c.body, array(
			select coalesce(twin.body, '') from generate_series(0, $3::integer - 1) replica(n)
			left join public.comments twin on twin.id = case when replica.n = 0 then c.id else md5(c.id::text || ':' || replica.n)::uuid end
			order by replica.n), coalesce(c.reply_to::text, ''), m.named, m.delivery,
			c.anchor is null and c.suggestion is null and c.ask_id is null and not m.person
			and not exists (select 1 from public.item_person_mentions p where p.comment_id = c.id)
			and (c.reply_to is null or not exists (select 1 from public.comments t where (t.id = c.reply_to or t.reply_to = c.reply_to)
				and (t.author->>'kind' <> 'session' or (t.id = c.reply_to and t.deleted_at is not null))))
		from public.comments c join public.issues i on i.key = c.issue_key
		cross join lateral (select count(*) named, coalesce(min(delivery), '') delivery, coalesce(bool_or(target like 'person:%'), false) person
			from public.comment_mentions where comment_id = c.id) m
		where c.deleted_at is null and `+mixWithin("c.created_at", from, to)+` and `+mixSharedTokenIssue+` and `+mixSourceIssue("c.issue_key", 1)+`
		order by md5(c.id::text) limit $2`, s.spans, max(1, mixCommentPoolLimit/max(1, s.copy.Multiple)), max(1, s.copy.Multiple))
	if err != nil {
		return err
	}
	var issue string
	var row mixRecordedComment
	var plain bool
	_, err = pgx.ForEachRow(rows, []any{&issue, &row.body, &row.replicas, &row.replyTo, &row.mentions, &row.delivery, &plain}, func() error {
		if !plain || slices.ContainsFunc(namedParties(row.body), func(l dispatchtext.Located) bool { return l.Kind == "person" }) {
			c.comments.leftOut++
			return nil
		}
		c.comments.add(issue, row)
		return nil
	})
	return err
}

func namedParties(body string) []dispatchtext.Located {
	return slices.DeleteFunc(pmdoc.ReadBodyReferences(body, dispatchtext.Origins{}), func(l dispatchtext.Located) bool {
		return !l.IsParty() || l.InCode
	})
}

func (day mixRecordedComment) nameSessions(sessions []string, from int) (body string, mentions []map[string]string) {
	if len(sessions) == 0 {
		return day.body, nil
	}
	at := func(k int) string { return sessions[(from+k)%len(sessions)] }
	body = day.body
	named := namedParties(body)
	for _, party := range slices.Backward(named) {
		prefix := "dispatch://agent/"
		if party.Kind == "role" {
			prefix = "dispatch://role/"
		}
		address := prefix + party.ID
		if rest, ok := strings.CutPrefix(body[party.Offset:], address); ok {
			body = body[:party.Offset] + "dispatch://agent/" + at(0) + rest
		}
	}
	for k := range min(max(day.mentions, min(1, len(named))), len(sessions)) {
		mentions = append(mentions, map[string]string{"target": "session:" + at(k)})
	}
	return body, mentions
}

var (
	mixReplayedFields = []string{"title", "status", "priority", "labels", "parent", "blocked_by"}
	mixDerivedFields  = []string{"closed_at", "resolved_priority", "priority_from"}
)

func (c *mixWriteContents) loadChanges(ctx context.Context, conn *pgx.Conn, s *mixSetup) error {
	_, from, to := s.uploadWindow()
	during := mixWithin("e.created_at", from, to) + ` and e.actor->>'kind' = 'session' and ` + mixSourceIssue("e.issue_key", 1)
	if err := conn.QueryRow(ctx, `select count(*) from public.events e where e.type = 'issue.closed' and `+during, s.spans).Scan(&c.changes.leftOut); err != nil {
		return err
	}
	rows, err := conn.Query(ctx, `select e.issue_key, array(select jsonb_array_elements_text(e.payload->'changed')), coalesce(e.payload->>'status', '')
		from public.events e join public.issues i on i.key = e.issue_key and i.closed_at is null
		where e.type = 'issue.updated' and jsonb_typeof(e.payload->'changed') = 'array' and e.payload->'cause' is null and `+during+` and `+mixSharedTokenIssue+`
		order by md5(e.id::text) limit $2`, s.spans, mixPoolLimit)
	if err != nil {
		return err
	}
	var issue, status string
	var changed []string
	if _, err := pgx.ForEachRow(rows, []any{&issue, &changed, &status}, func() error {
		row := mixRecordedChange{status: status}
		whole := true
		for _, field := range changed {
			switch {
			case slices.Contains(mixReplayedFields, field):
				row.fields = append(row.fields, field)
			case !slices.Contains(mixDerivedFields, field):
				whole = false
			}
		}
		if !whole {
			c.changes.leftOut++
		}
		if len(row.fields) > 0 || !whole {
			c.changes.add(issue, row)
		}
		return nil
	}); err != nil {
		return err
	}
	return c.loadIssueStates(ctx, conn)
}

func (c *mixWriteContents) loadIssueStates(ctx context.Context, conn *pgx.Conn) error {
	rows, err := conn.Query(ctx, `select i.key, i.status, i.labels, i.priority, coalesce(i.parent_key, ''),
			array(select l.target_key from public.issue_links l where l.issue_key = i.key and l.kind = 'blocked_by' order by l.target_key)
		from public.issues i where i.key = any($1)`, c.changes.issues)
	if err != nil {
		return err
	}
	c.issues = map[string]mixIssueState{}
	for rows.Next() {
		var key string
		var state mixIssueState
		if err := rows.Scan(&key, &state.status, &state.labels, &state.priority, &state.parent, &state.blockers); err != nil {
			rows.Close()
			return err
		}
		c.issues[key] = state
	}
	return rows.Err()
}

func (s *mixSetup) sourceIssue(key string) (source string, replica int) {
	project, number, err := splitIssueKey(key)
	span := s.spans[project]
	if err != nil || span == 0 {
		return key, 0
	}
	replica = (number - 1) / span
	return project + "-" + strconv.Itoa(number-replica*span), replica
}

func (s *mixSetup) replicaIssue(source string, replica int) (key string, held bool) {
	project, number, err := splitIssueKey(source)
	span := s.spans[project]
	if err != nil || number > span {
		return "", false
	}
	return project + "-" + strconv.Itoa(number+replica*span), true
}

const mixReplayLabel = "load-replay"

func (s *mixSetup) changeIssue(body map[string]any, change mixRecordedChange, key string) {
	source, replica := s.sourceIssue(key)
	held, known := s.pools.content.issues[source]
	if !known {
		return
	}
	away := func(field string) bool { return s.pools.content.turns.away(key + " " + field) }
	for _, field := range change.fields {
		switch field {
		case "status":
			body["status"] = held.status
			if away(field) {
				body["status"] = otherStatus(held.status, change.status)
			}
		case "priority":
			switch {
			case held.priority != nil && *held.priority == 0:
			case away(field):
				body["priority"] = otherPriority(held.priority)
			default:
				body["priority"] = held.priority
			}
		case "labels":
			labels := slices.Clone(held.labels)
			if away(field) {
				labels = append(labels, mixReplayLabel)
			}
			body["labels"] = append([]string{}, labels...)
		case "parent":
			if parent, ok := s.replicaIssue(held.parent, replica); ok {
				body["parent"] = parent
				if away(field) {
					body["parent"] = nil
				}
			}
		case "blocked_by":
			if len(held.blockers) == 0 {
				continue
			}
			blockers := []string{}
			if !away(field) {
				for _, blocker := range held.blockers {
					if key, ok := s.replicaIssue(blocker, replica); ok {
						blockers = append(blockers, key)
					}
				}
			}
			body["blocked_by"] = blockers
		}
	}
}

func otherStatus(held, recorded string) string {
	for _, status := range []string{recorded, "in_progress", "needs_review"} {
		if status != "" && status != held && status != "done" {
			return status
		}
	}
	return held
}

func otherPriority(held *int) int {
	if held == nil {
		return 2
	}
	return *held%4 + 1
}
