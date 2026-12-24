package inbox

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// MentionWrite is the write, and the thread it joins, as the participation triggers see them.
// An ask's question has no last_reply_id; its answer uses the ask's ID.
type MentionWrite struct {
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

// RecordMentions queues enrollment after the triggering write and before the event reads the
// thread's participants. Conflict leaves existing marks and versions to the participation trigger.
// Result receives the eligible people in request order and the first unknown explicit target, if any.
func RecordMentions(b *store.WriteBatch, write MentionWrite, people, explicit []string, result func([]string, *string) error) {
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
	b.Queue("record person mentions", recordMentionsSQL, people, explicit, writer, write.ThreadID,
		write.Kind, write.IssueKey, write.ArtifactID, write.At, id, write.ItemKind, write.ID, actor, bodyPeople).QueryRow(func(row pgx.Row) error {
		var reached []string
		var unknown *string
		if err := row.Scan(&reached, &unknown); err != nil {
			return err
		}
		return result(reached, unknown)
	})
}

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
<<<<<<< 2d7c93ed8d2e4d01ef411170c42fc480bc54944a
	)`

var recordMentionsSQL = `with ` + mentionCandidatesSQL + `, reached as (
		select c.login, c.position, p.key as project_key
		from candidates c
		join public.projects p on p.key = case when $6::text is not null
=======
	), project as (
		select p.key, p.owner, p.visibility
		from public.projects p where p.key = case when $6::text is not null
>>>>>>> e36c277a255e2c2fb0c60a9d8b67c30dd76f796e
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
