// Package threads records what puts a person into a thread of the Inbox, or a thread out of it:
// whom a text names, the people whom a write names, and the writer's own Reply thread.
package threads

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// Write is the write that names people, and the thread it joins, as the participation triggers see them.
// An ask's question has no last_reply_id; its answer uses the ask's ID.
type Write struct {
	ThreadID   string
	Kind       string
	ItemKind   string
	IssueKey   *string
	ArtifactID *string
	ID         string
	At         time.Time
	Author     model.Actor
	Question   bool
	BodyPeople []string
}

// Record queues enrollment after the triggering write and before the event reads the
// thread's participants. Conflict leaves existing marks and versions to the participation trigger.
// result receives the eligible people in request order and the first unknown explicit target, if any.
func Record(b *store.WriteBatch, write Write, people, explicit []string, result func([]string, *string) error) {
	if len(people) == 0 {
		return
	}
	var writer string
	if write.Author.Kind == "user" {
		writer = model.CanonicalLogin(write.Author.ID)
	}
	var id *string
	if !write.Question {
		id = &write.ID
	}
	actor := model.Actor{Kind: write.Author.Kind, ID: write.Author.ID}
	bodyPeople := write.BodyPeople
	if len(explicit) == 0 {
		bodyPeople = people
	}
	b.Queue("record person mentions", recordSQL, people, explicit, writer, write.ThreadID,
		write.Kind, write.IssueKey, write.ArtifactID, write.At, id, write.ItemKind, write.ID, actor, bodyPeople).QueryRow(func(row pgx.Row) error {
		var reached []string
		var unknown *string
		if err := row.Scan(&reached, &unknown); err != nil {
			return err
		}
		return result(reached, unknown)
	})
}

// UnknownExplicitMention is the first login of explicit that no person has, or nil: the one that
// Record reports for the same people. It writes nothing.
func UnknownExplicitMention(ctx context.Context, q store.Queryer, people, explicit []string) (*string, error) {
	if len(explicit) == 0 {
		return nil, nil
	}
	var unknown *string
	err := q.QueryRow(ctx, `with `+mentionCandidatesSQL+` select (select login from unknown)`, people, explicit).Scan(&unknown)
	return unknown, err
}

const mentionCandidatesSQL = `
	candidates as (
		select named.login, named.position, person.email, person.member_kind
		from unnest($1::text[]) with ordinality named(login, position)
		left join people person on person.email = named.login
	), unknown as (
		select login from candidates
		where email is null and login = any($2::text[])
		order by position limit 1
	)`

var recordSQL = `with ` + mentionCandidatesSQL + `, project as (
		select p.key, p.owner, p.visibility
		from public.projects p where p.key = case when $6::text is not null
			then (select project_key from issues where key = $6::text)
			else (select project_key from artifacts where id = $7::uuid) end
	), reached as (
		select c.login, c.position, p.key as project_key
		from candidates c cross join project p
		where c.email is not null and c.login <> $3::text
		  and ` + accessrule.PersonSeesProjectSQL("c.email", "c.member_kind", "p") + `
	), enrolled as (
		insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id,
		                          read_through, replied_at, last_reply_id)
		select login, $4::uuid, $5::text, project_key, $6::text,
		       case when $6::text is null then $7::uuid end,
		       $8::timestamptz - interval '1 microsecond', $8::timestamptz, $9::uuid
		from reached where not exists (select from unknown)
		on conflict (login, thread_id) do nothing
	), named_people as (
		insert into item_person_mentions (comment_id, ask_id, message_id, login, writer)
		select case when $10::text = 'comment' then $11::uuid end,
		       case when $10::text = 'ask' then $11::uuid end,
		       case when $10::text = 'message' then $11::uuid end,
		       login, $12::jsonb
		from candidates
		where email is not null and login <> $3::text
		  and (login = any($13::text[]) or login in (select login from reached))
		  and exists (select from project) and not exists (select from unknown)
		on conflict do nothing
	)
	select array(select login from reached order by position), (select login from unknown)`

// DirectLogin is the login of a person who writes with no agent in between, or "".
func DirectLogin(who model.Actor) string {
	if who.Kind != "user" || who.Act != nil {
		return ""
	}
	return model.CanonicalLogin(who.ID)
}

const dismissOwnReplySQL = `
	with dismissed as (
		update user_threads set dismissed_at = $3, read_through = greatest(read_through, now())
		where login = $1 and thread_id = $2 and replied_at is not null
		  and replied_at <= greatest(read_through, now())
		returning thread_id
	)
	select count(*) > 0, count(*) filter (where prior.dismissed_at is null)
	from dismissed d
	join user_threads prior on prior.login = $1 and prior.thread_id = d.thread_id`

// DismissOwnReply takes the thread out of the writer's Reply list. The result says whether
// the dismissal was written and how many threads left the list.
func DismissOwnReply(b *store.WriteBatch, login, thread string, at time.Time, result func(updated bool, dismissed int)) {
	b.Queue("dismiss the writer's Reply thread", dismissOwnReplySQL, login, thread, at).QueryRow(func(row pgx.Row) error {
		var updated bool
		var count int
		if err := row.Scan(&updated, &count); err != nil {
			return err
		}
		result(updated, count)
		return nil
	})
}

// LinkOwnReplyDismissal records the event that caused the dismissal at dismissedAt.
func LinkOwnReplyDismissal(b *store.WriteBatch, login, thread string, dismissedAt time.Time, eventID int64) {
	b.Queue("link the writer's Reply dismissal to its ask event", `
		update user_threads set dismissal_event_id = $4
		where login = $1 and thread_id = $2 and dismissed_at = $3
	`, login, thread, dismissedAt, eventID)
}
