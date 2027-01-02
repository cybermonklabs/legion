// Package threads records what puts a person into a thread of the Inbox, or a thread out of it:
// whom a text names, the people whom a write names, and the writer's own Reply thread.
package threads

import (
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/marks"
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
	Author     model.Actor
	Question   bool
	BodyPeople []string
}

// Record queues enrollment after the triggering write and before the event reads the
// thread's participants. A new row states -infinity for its times, and a trigger puts those of the
// stored item in their place, so the item has to be written first. A row that gives its person a
// part in the thread keeps its marks and version, which the participation trigger moves. A row
// without a read_through takes the read_through, replied_at and last_reply_id of a new row, and
// keeps the rest.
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
		write.Kind, write.IssueKey, write.ArtifactID, id, write.ItemKind, write.ID, actor, bodyPeople).QueryRow(func(row pgx.Row) error {
		var reached []string
		var unknown *string
		if err := row.Scan(&reached, &unknown); err != nil {
			return err
		}
		return result(reached, unknown)
	})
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

var enrolReachedSQL = marks.EnrolSQL("(select login, project_key from reached where not exists (select from unknown)) reached", marks.Enrolment{
	Thread: "$4::uuid", Kind: "$5::text", IssueKey: "$6::text",
	ArtifactID: "case when $6::text is null then $7::uuid end", At: "'-infinity'::timestamptz", Write: "$8::uuid",
})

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
	), enrolled as (` + enrolReachedSQL + `
	), named_people as (
		insert into item_person_mentions (comment_id, ask_id, login, writer)
		select case when $9::text = 'comment' then $10::uuid end,
		       case when $9::text = 'ask' then $10::uuid end,
		       login, $11::jsonb
		from candidates
		where email is not null and login <> $3::text
		  and (login = any($12::text[]) or login in (select login from reached))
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
