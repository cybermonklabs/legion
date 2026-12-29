package main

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

var parityTakenSQL = `
select di.event_id, coalesce(` + model.MentionSessionSQL("cd") + `, '')
from public.delivery_intents di
join public.comment_deliveries cd on cd.comment_id = di.post_id and cd.target = di.target and cd.attempt = di.attempt
where di.event_id > $1 and di.post_kind = 'comment' and di.reason = 'mention' and cd.state in ` + model.DeliveryTakenStatesSQL

var parityChangeTypes = []string{
	"issue.claimed", "issue.released", "issue.updated", "issue.closed",
	"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed",
	"artifact.created", "artifact.version", "artifact.human_edited", "comment.created",
}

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

var parityFailedMentionsSQL = `
select di.settled_at, di.post_id::text, coalesce(` + model.MentionSessionSQL("cd") + `, ''), di.target
from public.delivery_intents di
left join public.comment_deliveries cd on cd.comment_id = di.post_id and cd.target = di.target and cd.attempt = di.attempt
where di.event_id > $1 and di.post_kind = 'comment' and di.reason = 'mention' and di.state in ('failed', 'refused')
	and di.settled_at is not null`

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

// RouteBefore is nil when no earlier event holds the route, and "" when that route is none.
type parityChangeRow struct {
	At                                        time.Time
	Type, Issue, Document, ActorKind, ActorID string
	RouteBefore                               *string
	Payload                                   []byte
}

// With no earlier route, only a route set to none counts as gained or lost: setting one cannot tell
// a gain from a move. A session's comment in an ask thread names the ask because the comment makes
// the session follow it.
func parityChangeOf(r parityChangeRow) (parityChange, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(r.Payload, &fields) != nil {
		return parityChange{}, false
	}
	c := parityChange{At: r.At, Issue: r.Issue}
	bySession := r.ActorKind == "session" && r.ActorID != ""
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
			if json.Unmarshal(fields[side], &claim) == nil && claim.Actor.Kind == "session" && claim.Actor.ID != "" {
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

// Invalid routes produce no routing row and therefore name no addressee.
func routeAddressee(route string) (parityAddressee, bool) {
	parsed, err := model.ParseRoute(route)
	if err != nil {
		return parityAddressee{}, false
	}
	if parsed.Kind == model.RecipientKindRole {
		return parityRoleOf(parsed.ID), true
	}
	return paritySessionOf(parsed.ID), true
}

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

func readParityLatency(step parityStep) (latencyLog, error) {
	var sum struct {
		SetAside *setAsideSummary `json:"set_aside"`
	}
	if err := readParityLatencyJSON(filepath.Join(step.Dir, "summary.json"), &sum, false); err != nil {
		return latencyLog{}, fmt.Errorf("step %s: %w", step.Dir, err)
	}
	if sum.SetAside != nil {
		return latencyLog{}, fmt.Errorf("step %s: no verdict: the step is set aside: %s", step.Dir, sum.SetAside.Why)
	}
	f, err := os.Open(filepath.Join(step.Dir, "dispatch.log"))
	if err != nil {
		return latencyLog{}, fmt.Errorf("step %s: %w", step.Dir, err)
	}
	defer f.Close()
	refused, err := readRefusedWrites(step.Dir)
	if err != nil {
		return latencyLog{}, err
	}
	l, err := readLatencyLogWithout(f, step.WindowStart, time.Time{}, isRefusedLine)
	if err != nil {
		return l, fmt.Errorf("step %s: dispatch.log: %w", step.Dir, err)
	}
	if l.leftOut != len(refused) {
		return latencyLog{}, fmt.Errorf("step %s: no verdict: dispatch.log holds %d lines of PATCH %s answered 403, and summary.json lists %d refused writes",
			step.Dir, l.leftOut, refusedStatusRoute, len(refused))
	}
	return l, nil
}
