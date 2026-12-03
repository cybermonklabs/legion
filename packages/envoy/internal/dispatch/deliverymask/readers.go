package deliverymask

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Who may learn of which session from a copy of an event that Dispatch sends, by the copy's
// destination (Reader), for the outbox's copies and the frames the api sends itself alike:
//   - a subject many sessions may read - an owner's topic family under notifications.dispatch.,
//     and a role's kept lane, which whoever holds the role next reads - carries one copy for all of
//     them, so it carries a session truly only where every reader that may read it sees that
//     session: a viewer who sees no private project other than the owner's own project, and each
//     limited member that project lists (Readers.sharedReaders). A session that does see the hidden
//     one reads the missing form there, and the true state on every read route and on its own
//     subject.
//   - a session's own subject (notifications.agent.<id>, a role forward to its holder among them,
//     and a frame the api sends to that session) carries what that session sees: a session truly
//     only where every person tied to the reader (session_owners) sees it by access.SessionClause,
//     and, for a reader tied to nobody, only where it acted in no private project that the reader's
//     recorded token list does not name (Readers.ownSight). A session always sees itself.
//
// With no private project and no limited member every reader sees every session, and Readers reads
// one statement for it and nothing more (MayHide).

// Reader is who reads one copy: every reader of an owner's subjects that many sessions may read,
// for an event of Project, where Shared is true, and else the one session Session.
type Reader struct {
	Shared  bool
	Project string
	Session string
}

// SharedReader is the reader of a copy to a subject many sessions may read, for an event of
// project.
func SharedReader(project string) Reader { return Reader{Shared: true, Project: project} }

// SessionReader is the reader of a copy to session's own subject.
func SessionReader(session string) Reader { return Reader{Session: session} }

// Readers reads which sessions a Reader may not learn of (Hidden), through q, as the server's own
// work. One Readers serves one pass of its caller's: whether some reader may be hidden anything is
// read once (MayHide), and each person a reader's sight is read for is resolved once (people).
type Readers struct {
	q access.Querier
	// hides is whether a reader may not see some session (MayHide), read once; nil until read.
	// private is whether a project is private, read with it, which the open reader of a shared
	// subject is resolved with (sharedReaders).
	hides   *bool
	private bool
	// people is each person a reader's sight was read for, as the visibility argument the access
	// clauses read (personReaders).
	people map[string][]byte
}

// NewReaders is a Readers that reads through q.
func NewReaders(q access.Querier) *Readers {
	return &Readers{q: q, people: map[string][]byte{}}
}

// mayHideQuery is whether a project is private, and whether a reader may not see some session:
// access.SightMayWithholdSQL over every project, which a private project or a limited member makes
// true. It reads one row however many projects there are; a deployment with none reads one row of
// nulls, which a limited member alone makes true.
var mayHideQuery = `
	select coalesce(bool_or(p.visibility = 'private'), false), bool_or(` + access.SightMayWithholdSQL("p") + `)
	from (values (1)) as deployment (one)
	left join projects p on true`

// MayHide reads once whether a reader may not see some session (mayHideQuery), and with it whether
// a project is private (Readers.private). With neither a private project nor a limited member,
// every reader sees every session and no copy is masked.
func (r *Readers) MayHide(ctx context.Context) (bool, error) {
	if r.hides != nil {
		return *r.hides, nil
	}
	var private, hides bool
	if err := r.q.QueryRow(ctx, mayHideQuery).Scan(&private, &hides); err != nil {
		return false, fmt.Errorf("read whether a project is private or a person is a limited member: %w", err)
	}
	r.private, r.hides = private, &hides
	return hides, nil
}

// Hidden is which of sessions reader may not learn of (the file's comment): none where no reader
// may be hidden anything (MayHide). A session reader is never hidden itself.
func (r *Readers) Hidden(ctx context.Context, reader Reader, sessions []string) (map[string]bool, error) {
	sessions = slices.DeleteFunc(slices.Clone(sessions), func(session string) bool {
		return session == "" || session == reader.Session
	})
	if len(sessions) == 0 {
		return map[string]bool{}, nil
	}
	hides, err := r.MayHide(ctx)
	if err != nil || !hides {
		return map[string]bool{}, err
	}
	sessions = slices.Compact(slices.Sorted(slices.Values(sessions)))
	if reader.Shared {
		viewers, err := r.sharedReaders(ctx, reader.Project)
		if err != nil {
			return nil, err
		}
		return unseenByAny(ctx, r.q, sessions, viewers)
	}
	return r.ownSight(ctx, reader.Session, sessions)
}

// personReaders is each person of logins as the visibility argument the access clauses read
// (access.VisibilityArgument) of that person as a viewer (access.Resolve), each resolved once for
// the pass (Readers.people). why says who the person is to the reader, in the error of a resolve
// that fails.
func (r *Readers) personReaders(ctx context.Context, logins []string, why string) ([][]byte, error) {
	readers := make([][]byte, 0, len(logins))
	for _, login := range logins {
		argument, resolved := r.people[login]
		if !resolved {
			viewer, err := access.Resolve(ctx, r.q, model.BrowserActor(login))
			if err != nil {
				return nil, fmt.Errorf("resolve %s, %s: %w", login, why, err)
			}
			argument = access.VisibilityArgument(viewer)
			r.people[login] = argument
		}
		readers = append(readers, argument)
	}
	return readers, nil
}

// sharedReadersQuery is, for project $1, the projects a viewer sees who sees no private project
// but $1, and the logins of the limited members $1 lists (store.PersonSeesProjectSQL, for a person
// whose member kind is restricted).
var sharedReadersQuery = `
	select coalesce((select array_agg(seen.key order by seen.key) from projects seen
	                 where seen.visibility = 'public' or seen.key = $1), '{}'),
	       coalesce((select array_agg(limited.email order by limited.email) from people limited, projects subject
	                 where subject.key = $1 and limited.member_kind = 'restricted'
	                   and ` + store.PersonSeesProjectSQL("limited.email", "limited.member_kind", "subject") + `), '{}')`

// sharedReaders is every reader of a subject of project's that many sessions may read, as the
// visibility argument the access clauses read: a viewer who sees no private project other than
// project, and each limited member project lists, resolved as that person (personReaders).
func (r *Readers) sharedReaders(ctx context.Context, project string) ([][]byte, error) {
	var sees, limited []string
	if err := r.q.QueryRow(ctx, sharedReadersQuery, project).Scan(&sees, &limited); err != nil {
		return nil, fmt.Errorf("read the readers of project %s's subjects: %w", project, err)
	}
	members, err := r.personReaders(ctx, limited, "a limited member project "+project+" lists")
	if err != nil {
		return nil, err
	}
	// The open reader is resolved as access.Resolve resolves an open viewer: AnyPrivate is whether
	// any project is private (MayHide), so with none it sees every session, as such a viewer does.
	open := access.VisibilityArgument(model.Viewer{Open: true, Sees: sees, AnyPrivate: r.private})
	return append([][]byte{open}, members...), nil
}

// unseenByAnyQuery keeps, of $1 the sessions, each that a viewer of $2, a JSON array of visibility
// arguments (access.VisibilityArgument), does not see (access.SessionClause).
var unseenByAnyQuery = `
	select listed.id
	from unnest($1::text[]) as listed (id)
	where exists (
		select 1 from jsonb_array_elements($2::jsonb) as reader (viewer)
		where not ` + access.SessionClause("listed.id", "reader.viewer") + `)`

// unseenByAny is which of sessions some viewer of viewers, each a visibility argument, does not
// see, in one statement.
func unseenByAny(ctx context.Context, q access.Querier, sessions []string, viewers [][]byte) (map[string]bool, error) {
	encoded := append(append([]byte{'['}, bytes.Join(viewers, []byte{','})...), ']')
	rows, err := q.Query(ctx, unseenByAnyQuery, sessions, encoded)
	if err != nil {
		return nil, fmt.Errorf("read which sessions a copy's readers do not see: %w", err)
	}
	defer rows.Close()
	unseen := map[string]bool{}
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			return nil, fmt.Errorf("scan a session a copy's readers do not see: %w", err)
		}
		unseen[session] = true
	}
	return unseen, rows.Err()
}

// ownSight is which of sessions the session reader may not learn of on its own subject: those some
// person tied to it does not see (access.SessionClause), and, for a reader tied to nobody, those
// that acted in a private project its recorded token list (session_token_projects) does not name.
func (r *Readers) ownSight(ctx context.Context, reader string, sessions []string) (map[string]bool, error) {
	rows, err := r.q.Query(ctx, `select login from session_owners where session_id = $1 order by login`, reader)
	if err != nil {
		return nil, fmt.Errorf("read the persons session %s is tied to: %w", reader, err)
	}
	logins, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the persons session %s is tied to: %w", reader, err)
	}
	if len(logins) == 0 {
		return r.untiedSight(ctx, reader, sessions)
	}
	viewers, err := r.personReaders(ctx, slices.Compact(logins), "a person session "+reader+" is tied to")
	if err != nil {
		return nil, err
	}
	return unseenByAny(ctx, r.q, sessions, viewers)
}

// untiedSightQuery keeps, of $1 the sessions, each that acted in a private project that $2's
// recorded token list does not name, or in any private project where $2 recorded none. The list is
// read as an array expression (coalesce), since any() over a bare subquery compares each row, a
// text[], with the key.
const untiedSightQuery = `
	select distinct acted.session_id
	from session_projects acted
	join projects hidden on hidden.key = acted.project_key and hidden.visibility = 'private'
	where acted.session_id = any($1::text[])
	  and not hidden.key = any(coalesce((select recorded.projects from session_token_projects recorded where recorded.session_id = $2), '{}'::text[]))`

// untiedSight is ownSight for a reader tied to nobody.
func (r *Readers) untiedSight(ctx context.Context, reader string, sessions []string) (map[string]bool, error) {
	rows, err := r.q.Query(ctx, untiedSightQuery, sessions, reader)
	if err != nil {
		return nil, fmt.Errorf("read which sessions session %s's token does not cover: %w", reader, err)
	}
	unseen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which sessions session %s's token does not cover: %w", reader, err)
	}
	hidden := make(map[string]bool, len(unseen))
	for _, session := range unseen {
		hidden[session] = true
	}
	return hidden, nil
}
