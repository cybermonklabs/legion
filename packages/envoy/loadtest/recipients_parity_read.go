package main

// The reads of loadgen recipients-parity (recipients_parity.go): each run's database, the changes
// and credits of the base's, and each step's dispatch.log.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

// parityEventsSQL reads the events above $1. An event's issue is its own or its document's, the
// document it names is its own, its comment's anchor, its thread root's, or the payload's
// artifact_id, and the ask it is on is the payload's ask_id, or an ask event's own id.
const parityEventsSQL = `
select e.id, coalesce(e.issue_key, ''), coalesce(e.artifact_id::text, ''), coalesce(e.project_key, ''),
	coalesce(e.issue_key, a.issue_key, ''),
	coalesce(e.artifact_id::text, e.payload->'anchor'->>'artifact_id', root.anchor->>'artifact_id', root.artifact_id::text,
		e.payload->>'artifact_id', ''),
	coalesce(e.payload->>'ask_id', case when e.type like 'ask.%' then e.payload->>'id' end, ''),
	e.seq, e.type, coalesce(e.payload->>'id', ''), e.notify, coalesce(e.actor->>'kind', ''), coalesce(e.actor->>'id', ''),
	e.payload, e.created_at, e.published_at, e.published_destinations,
	coalesce(array(select jsonb_object_keys(e.refused_destinations) order by 1), '{}')
from public.events e
left join public.artifacts a on a.id = e.artifact_id
left join public.comments root on root.id::text = e.payload->>'reply_to'
where e.id > $1
order by e.id`

// parityTakenSQL reads, for the events above $1, each taken attempt of their own mention intents
// and the session it counts under ("" for none).
var parityTakenSQL = `
select di.event_id, coalesce(` + model.MentionSessionSQL("cd") + `, '')
from public.delivery_intents di
join public.comment_deliveries cd on cd.comment_id = di.post_id and cd.target = di.target and cd.attempt = di.attempt
where di.event_id > $1 and di.post_kind = 'comment' and di.reason = 'mention' and cd.state in ` + model.DeliveryTakenStatesSQL

// parityChangeTypes are the event types that make a change the move to commit time can follow.
var parityChangeTypes = []string{
	"issue.claimed", "issue.released", "issue.updated", "issue.closed",
	"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed",
	"artifact.created", "artifact.version", "artifact.human_edited", "comment.created",
}

// parityChangesSQL reads the events of parityChangeTypes above $1: each one's issue, the document
// it is on (its own, the payload's artifact_id, or a created document's id), its actor and payload,
// and, for an issue update, the issue's route before it, which the latest earlier issue event that
// carries a route holds (null where none does, and empty where that route is none).
const parityChangesSQL = `
select e.created_at, e.type, coalesce(e.issue_key, a.issue_key, ''),
	coalesce(e.artifact_id::text, e.payload->>'artifact_id', e.payload->'artifact'->>'id', ''),
	coalesce(e.actor->>'kind', ''), coalesce(e.actor->>'id', ''), e.payload,
	case when before.found then coalesce(before.route, '') end
from public.events e
left join public.artifacts a on a.id = e.artifact_id
left join lateral (
	select true as found, p.payload->>'route' as route
	from public.events p
	where e.type in ('issue.updated', 'issue.closed') and p.issue_key = e.issue_key and p.seq < e.seq
		and p.type in ('issue.created', 'issue.updated', 'issue.closed') and p.payload ? 'route'
	order by p.seq desc
	limit 1
) before on true
where e.id > $1 and e.type = any($2)`

// parityFailedMentionsSQL reads each mention intent of a comment above $1 that ended failed or
// refused, when it settled, and the session or target it was for.
var parityFailedMentionsSQL = `
select di.settled_at, di.post_id::text, coalesce(` + model.MentionSessionSQL("cd") + `, ''), di.target
from public.delivery_intents di
left join public.comment_deliveries cd on cd.comment_id = di.post_id and cd.target = di.target and cd.attempt = di.attempt
where di.event_id > $1 and di.post_kind = 'comment' and di.reason = 'mention' and di.state in ('failed', 'refused')
	and di.settled_at is not null`

// parityCreditsSQL reads the sessions each document of the issues $1 and each document $2 credits:
// its creator and each version's authors.
const parityCreditsSQL = `
select distinct coalesce(a.issue_key, ''), a.id::text, a.is_primary, c.actor->>'id'
from public.artifacts a
cross join lateral (
	select a.created_by
	union all
	select x.value from public.artifact_versions v
	cross join lateral jsonb_array_elements(case when jsonb_typeof(v.authors) = 'array' then v.authors else '[]'::jsonb end) x
	where v.artifact_id = a.id
) c(actor)
where a.kind = 'doc' and c.actor->>'kind' = 'session' and coalesce(c.actor->>'id', '') <> ''
	and (a.issue_key = any($1) or a.id::text = any($2))`

// readParityRun reads one run's database: the seed's map, its events above the step's seed id with
// their taken mention attempts, and, of a head, each event's rows and mark.
func readParityRun(ctx context.Context, conn *pgx.Conn, step parityStep, head bool) (parityRun, error) {
	run := parityRun{Step: step}
	var err error
	if run.Seed, err = readReplayIDs(ctx, conn); err != nil {
		return run, err
	}
	rows, err := conn.Query(ctx, parityEventsSQL, step.SeedMaxEventID)
	if err != nil {
		return run, fmt.Errorf("events: %w", err)
	}
	var ev parityEvent
	var payload []byte
	var published *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&ev.ID, &ev.IssueKey, &ev.ArtifactID, &ev.ProjectKey, &ev.Issue, &ev.Document, &ev.Ask, &ev.Seq, &ev.Type,
		&ev.PayloadID, &ev.Notify, &ev.ActorKind, &ev.ActorID, &payload, &ev.CreatedAt, &published, &ev.Published, &ev.Refused}, func() error {
		decoded, err := recipients.DecodePayload(payload)
		if err != nil {
			return fmt.Errorf("event %d: %w", ev.ID, err)
		}
		ev.Payload = decoded
		ev.PublishedAt = time.Time{}
		if published != nil {
			ev.PublishedAt = *published
		}
		run.Events = append(run.Events, ev)
		ev = parityEvent{}
		return nil
	}); err != nil {
		return run, fmt.Errorf("events: %w", err)
	}
	at := make(map[int64]int, len(run.Events))
	for i, e := range run.Events {
		at[e.ID] = i
	}
	var id int64
	var session string
	if err := forEach(ctx, conn, "taken mention attempts", parityTakenSQL, []any{step.SeedMaxEventID}, []any{&id, &session}, func() {
		if i, ok := at[id]; ok {
			run.Events[i].Taken = append(run.Events[i].Taken, session)
		}
	}); err != nil {
		return run, err
	}
	if !head {
		return run, nil
	}
	var row parityRow
	if err := forEach(ctx, conn, "event_recipients", `select event_id, addressee_kind, addressee, reason, at_commit from public.event_recipients where event_id > $1`,
		[]any{step.SeedMaxEventID}, []any{&id, &row.Kind, &row.Addressee, &row.Reason, &row.AtCommit}, func() {
			if i, ok := at[id]; ok {
				run.Events[i].Rows = append(run.Events[i].Rows, row)
			}
		}); err != nil {
		return run, err
	}
	if err := forEach(ctx, conn, "event_recipients_written", `select event_id from public.event_recipients_written where event_id > $1`,
		[]any{step.SeedMaxEventID}, []any{&id}, func() {
			if i, ok := at[id]; ok {
				run.Events[i].Marked = true
			}
		}); err != nil {
		return run, err
	}
	return run, nil
}

// forEach runs query and calls fn after each row is scanned into dest.
func forEach(ctx context.Context, conn *pgx.Conn, what, query string, args, dest []any, fn func()) error {
	rows, err := conn.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if _, err := pgx.ForEachRow(rows, dest, func() error { fn(); return nil }); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// readParityChanges reads the changes the base committed above its seed's highest event id.
func readParityChanges(ctx context.Context, conn *pgx.Conn, seedMax int64) ([]parityChange, error) {
	var changes []parityChange
	var row parityChangeRow
	if err := forEach(ctx, conn, "changes", parityChangesSQL, []any{seedMax, parityChangeTypes},
		[]any{&row.At, &row.Type, &row.Issue, &row.Document, &row.ActorKind, &row.ActorID, &row.Payload, &row.RouteBefore}, func() {
			if c, ok := parityChangeOf(row); ok {
				changes = append(changes, c)
			}
		}); err != nil {
		return nil, err
	}
	var settled time.Time
	var comment, session, target string
	if err := forEach(ctx, conn, "failed mention intents", parityFailedMentionsSQL, []any{seedMax}, []any{&settled, &comment, &session, &target}, func() {
		c := parityChange{At: settled, Kind: parityChangeMention, Comment: comment}
		if session != "" {
			c.Names = []parityAddressee{paritySessionOf(session)}
		} else if role, ok := strings.CutPrefix(target, "role:"); ok {
			c.Names = []parityAddressee{parityRoleOf(role)}
		}
		changes = append(changes, c)
	}); err != nil {
		return nil, err
	}
	return changes, nil
}

// parityChangeRow is one row of parityChangesSQL. RouteBefore is nil where no earlier issue event
// holds the issue's route, and "" where the route it holds is none.
type parityChangeRow struct {
	At                                        time.Time
	Type, Issue, Document, ActorKind, ActorID string
	RouteBefore                               *string
	Payload                                   []byte
}

// parityChangeOf reads one event of parityChangeTypes as a change, ok false where it changes no
// addressee's standing: a claim with no session on either side, an issue update that left its
// route alone, a follow or a leave of no ask and no thread, a version or a comment by no session.
// A claim names the session on each side; a route change names the route it left and the route it
// set. A route change whose earlier route no event holds cannot tell a gain from a move, so it
// gained or lost the route only where it set none. A session's comment in an ask's thread names
// the ask, which the comment makes the session follow, and any other comment its thread's root.
func parityChangeOf(r parityChangeRow) (parityChange, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(r.Payload, &fields) != nil {
		return parityChange{}, false
	}
	c := parityChange{At: r.At, Issue: r.Issue}
	bySession := r.ActorKind == parityKindSession && r.ActorID != ""
	switch r.Type {
	case "issue.claimed", "issue.released":
		c.Kind = parityChangeClaim
		var held [2]bool
		for i, side := range []string{"claim", "previous_claim"} {
			var claim struct {
				Actor struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				} `json:"actor"`
			}
			if json.Unmarshal(fields[side], &claim) == nil && claim.Actor.Kind == parityKindSession && claim.Actor.ID != "" {
				c.Names = append(c.Names, paritySessionOf(claim.Actor.ID))
				held[i] = true
			}
		}
		c.GainedOrLost = held[0] != held[1]
		return c, len(c.Names) > 0
	case "issue.updated", "issue.closed":
		var changed []string
		if json.Unmarshal(fields["changed"], &changed) != nil || !slices.Contains(changed, "route") {
			return c, false
		}
		c.Kind = parityChangeRoute
		set := rawText(fields["route"])
		left := ""
		if r.RouteBefore != nil {
			left = *r.RouteBefore
		}
		for _, route := range []string{left, set} {
			if a, ok := routeAddressee(route); ok {
				c.Names = append(c.Names, a)
			}
		}
		c.GainedOrLost = set == "" || (r.RouteBefore != nil && left == "")
		return c, true
	case "ask.follower_added", "thread.follower_added", "ask.follower_removed", "thread.follower_removed":
		c.Kind = parityChangeLeave
		if strings.HasSuffix(r.Type, "_added") {
			c.Kind = parityChangeFollow
		}
		if strings.HasPrefix(r.Type, "ask.") {
			c.Ask = rawText(fields["ask_id"])
		} else {
			c.Thread = rawText(fields["comment_id"])
		}
		session := rawText(fields["session_id"])
		c.Names = []parityAddressee{paritySessionOf(session)}
		return c, session != "" && c.Ask+c.Thread != ""
	case "artifact.created", "artifact.version", "artifact.human_edited":
		c.Kind = parityChangeCredit
		c.Document = r.Document
		c.Names = []parityAddressee{paritySessionOf(r.ActorID)}
		return c, bySession && c.Document != ""
	case "comment.created":
		c.Kind = parityChangeComment
		c.Names = []parityAddressee{paritySessionOf(r.ActorID)}
		if c.Ask = rawText(fields["ask_id"]); c.Ask == "" {
			c.Thread = cmp.Or(rawText(fields["reply_to"]), rawText(fields["id"]))
		}
		return c, bySession && c.Ask+c.Thread != ""
	}
	return c, false
}

// routeAddressee reads an issue's route as the addressee it names, as model.ParseRoute reads it: a
// route it refuses names nobody, as the route's arm writes no row for it.
func routeAddressee(route string) (parityAddressee, bool) {
	parsed, err := model.ParseRoute(route)
	if err != nil {
		return parityAddressee{}, false
	}
	if parsed.Kind == parityKindRole {
		return parityRoleOf(parsed.ID), true
	}
	return paritySessionOf(parsed.ID), true
}

// rawText is a JSON string's text, or a number's digits; "" for anything else.
func rawText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// readParityCredits reads, of the issues and documents the base's events are on, each issue's
// primary document and the sessions each document credits; a document that credits no session is
// in neither.
func readParityCredits(ctx context.Context, conn *pgx.Conn, events []parityEvent) (primary map[string]string, document map[string][]string, err error) {
	var issues, documents []string
	for _, ev := range events {
		if ev.Issue != "" && !slices.Contains(issues, ev.Issue) {
			issues = append(issues, ev.Issue)
		}
		if ev.Document != "" && !slices.Contains(documents, ev.Document) {
			documents = append(documents, ev.Document)
		}
	}
	primary, document = map[string]string{}, map[string][]string{}
	var issue, doc, session string
	var isPrimary bool
	err = forEach(ctx, conn, "credits", parityCreditsSQL, []any{issues, documents}, []any{&issue, &doc, &isPrimary, &session}, func() {
		if isPrimary && issue != "" {
			primary[issue] = doc
		}
		document[doc] = append(document[doc], session)
	})
	return primary, document, err
}

// readParityLatency reduces a step's dispatch.log from its window's start to the log's end.
func readParityLatency(step parityStep) (latencyLog, error) {
	f, err := os.Open(filepath.Join(step.Dir, "dispatch.log"))
	if err != nil {
		return latencyLog{}, fmt.Errorf("step %s: %w", step.Dir, err)
	}
	defer f.Close()
	l, err := readLatencyLog(f, step.WindowStart, time.Time{})
	if err != nil {
		return l, fmt.Errorf("step %s: dispatch.log: %w", step.Dir, err)
	}
	return l, nil
}
