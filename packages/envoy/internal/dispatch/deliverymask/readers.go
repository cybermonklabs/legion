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
//     and where the reader may be shown each private project it acted in by
//     access.SessionSeesProjectClause, which holds the reader's credential to the listener's list
//     while that answer has not expired, and else to its recorded token list, whether a person is
//     tied to the reader or not: the one list that also decides which private keys the copy
//     carries (Readers.ownSight). A session always sees itself.
//
// With no private project and no limited member every reader sees every session. A caller that
// already read Limits passes them to NewReadersWithLimits; otherwise MayHide reads one statement.

// Reader is who reads one copy: every reader of an owner's subjects that many sessions may read,
// for an event of Project, where Shared is true, and else the one session Session.
type Reader struct {
	Shared  bool
	Project string
	Session string
	// Topic selects the issue-topic reader for issue references: public projects and Project.
	// Session references still use every shared reader, including listed limited members.
	Topic bool
}

// SharedReader is the reader of a copy to a subject many sessions may read, for an event of
// project.
func SharedReader(project string) Reader { return Reader{Shared: true, Project: project} }

// TopicReader is the reader of an issue's or project's bus topic.
func TopicReader(project string) Reader { return Reader{Shared: true, Project: project, Topic: true} }

// SessionReader is the reader of a copy to session's own subject.
func SessionReader(session string) Reader { return Reader{Session: session} }

// Limits is the deployment-wide pair read at one send's claim or one outbox pass.
// Private is needed by sharedReaders even when Hides is already known.
// Failure records an unread pair, never permission to send an unjudged copy.
type Limits struct {
	Private bool
	Hides   bool
	Failure string
}

// Readers reads which sessions and references a copy's reader cannot see.
// One Readers serves one pass. It reads deployment limits and each project's shared-reader row once.
// It also resolves each person and reads each session's tied people once.
type Readers struct {
	q          access.Querier
	limits     Limits
	limitsRead bool
	// people is each person's visibility argument (personReaders).
	people map[string][]byte
	// shared caches sharedReadersQuery by project.
	// owners caches sessionOwners by session. Both maps are allocated only on their first use.
	shared map[string]sharedRow
	owners map[string][]string
}

// sharedRow is one project's sharedReadersQuery row: the projects its open shared reader sees,
// and the logins of the limited members the project lists.
type sharedRow struct {
	sees, limited []string
}

// NewReaders is a Readers that reads through q.
func NewReaders(q access.Querier) *Readers {
	return &Readers{q: q, people: map[string][]byte{}}
}

// NewReadersWithLimits uses the complete pair the caller read for this send or pass.
// Neither the pair nor this Readers may be reused for a later try.
func NewReadersWithLimits(q access.Querier, limits Limits) *Readers {
	r := NewReaders(q)
	r.limits, r.limitsRead = limits, true
	return r
}

// mayHideQuery reads whether any project is private and whether any reader can hide a session.
// It returns one row even when no project exists.
var mayHideQuery = `select exists (select 1 from projects where visibility = 'private'), ` + access.AnySightMayWithholdSQL()

// MayHide uses the caller's pair, or reads it once (mayHideQuery).
// With neither a private project nor a limited member, every reader sees every session.
func (r *Readers) MayHide(ctx context.Context) (bool, error) {
	if !r.limitsRead {
		if err := r.q.QueryRow(ctx, mayHideQuery).Scan(&r.limits.Private, &r.limits.Hides); err != nil {
			return false, fmt.Errorf("read whether a project is private or a person is a limited member: %w", err)
		}
		r.limitsRead = true
	}
	if r.limits.Failure != "" {
		return false, fmt.Errorf("read whether a project is private or a person is a limited member: %s", r.limits.Failure)
	}
	return r.limits.Hides, nil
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
		viewers, err := r.sharedReaders(ctx, reader.Project, true)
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

// sharedReaders returns an open viewer of public projects and project.
// includeLimited adds each limited member listed on project.
// The project row is read once per pass. personReaders resolves the listed members.
func (r *Readers) sharedReaders(ctx context.Context, project string, includeLimited bool) ([][]byte, error) {
	row, read := r.shared[project]
	if !read {
		if err := r.q.QueryRow(ctx, sharedReadersQuery, project).Scan(&row.sees, &row.limited); err != nil {
			return nil, fmt.Errorf("read the readers of project %s's subjects: %w", project, err)
		}
		if r.shared == nil {
			r.shared = map[string]sharedRow{}
		}
		r.shared[project] = row
	}
	var members [][]byte
	if includeLimited {
		var err error
		members, err = r.personReaders(ctx, row.limited, "a limited member project "+project+" lists")
		if err != nil {
			return nil, err
		}
	}
	// The open reader is resolved as access.Resolve resolves an open viewer: AnyPrivate is whether
	// any project is private (MayHide), so with none it sees every session, as such a viewer does.
	open := access.VisibilityArgument(model.Viewer{Open: true, Sees: row.sees, AnyPrivate: r.limits.Private})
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
	rows, err := q.Query(ctx, unseenByAnyQuery, sessions, viewersArray(viewers))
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

// viewersArray encodes visibility arguments as the JSON array that unseenByAnyQuery reads.
func viewersArray(viewers [][]byte) []byte {
	return append(append([]byte{'['}, bytes.Join(viewers, []byte{','})...), ']')
}

// ownSight is which of sessions the session reader may not learn of on its own subject: those some
// person tied to it does not see (access.SessionClause), and those that acted in a private project
// the reader may not be shown (credentialSight), tied to a person or not.
func (r *Readers) ownSight(ctx context.Context, reader string, sessions []string) (map[string]bool, error) {
	hidden, err := r.credentialSight(ctx, reader, sessions)
	if err != nil {
		return nil, err
	}
	viewers, err := r.tiedReaders(ctx, reader)
	if err != nil || len(viewers) == 0 {
		return hidden, err
	}
	unseen, err := unseenByAny(ctx, r.q, sessions, viewers)
	if err != nil {
		return nil, err
	}
	for session, isHidden := range unseen {
		if isHidden {
			hidden[session] = true
		}
	}
	return hidden, nil
}

// tiedReaders resolves each person tied to session, or returns none for an untied session.
func (r *Readers) tiedReaders(ctx context.Context, session string) ([][]byte, error) {
	logins, err := r.sessionOwners(ctx, session)
	if err != nil || len(logins) == 0 {
		return nil, err
	}
	return r.personReaders(ctx, logins, "a person session "+session+" is tied to")
}

// credentialSightQuery keeps, of $1 the sessions, each that acted in a private project that the
// session $2 may not be shown by access.SessionSeesProjectClause: its person limit, and its
// credential limit, the listener's list of $2's projects while that answer has not expired and
// else $2's recorded token list (session_token_projects), the list that also decides which
// private keys a copy to $2 carries, so one copy is masked by one credential list.
var credentialSightQuery = `
	select distinct acted.session_id
	from session_projects acted
	join projects hidden on hidden.key = acted.project_key and hidden.visibility = 'private'
	where acted.session_id = any($1::text[])
	  and not ` + access.SessionSeesProjectClause("$2::text", "hidden")

// credentialSight is the part of ownSight the reader's credential decides.
func (r *Readers) credentialSight(ctx context.Context, reader string, sessions []string) (map[string]bool, error) {
	rows, err := r.q.Query(ctx, credentialSightQuery, sessions, reader)
	if err != nil {
		return nil, fmt.Errorf("read which sessions session %s's credential does not cover: %w", reader, err)
	}
	unseen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which sessions session %s's credential does not cover: %w", reader, err)
	}
	hidden := make(map[string]bool, len(unseen))
	for _, session := range unseen {
		hidden[session] = true
	}
	return hidden, nil
}

// sessionOwners reads and caches the distinct logins tied to session, in login order.
// session_owners has no unique key. The query puts duplicate logins together for slices.Compact.
func (r *Readers) sessionOwners(ctx context.Context, session string) ([]string, error) {
	if logins, read := r.owners[session]; read {
		return logins, nil
	}
	rows, err := r.q.Query(ctx, `select login from session_owners where session_id = $1 order by login`, session)
	if err != nil {
		return nil, fmt.Errorf("read the persons session %s is tied to: %w", session, err)
	}
	logins, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the persons session %s is tied to: %w", session, err)
	}
	logins = slices.Compact(logins)
	if r.owners == nil {
		r.owners = map[string][]string{}
	}
	r.owners[session] = logins
	return logins, nil
}

// ReferenceViewers returns the JSON array of viewers that bound a copy's issue references.
// A topic uses only the open shared reader. A kept lane adds each listed limited member.
// A session uses its tied people, or an open viewer when untied.
// The caller narrows session viewers to the projects its session-sight read allowed.
func (r *Readers) ReferenceViewers(ctx context.Context, reader Reader) ([]byte, error) {
	if _, err := r.MayHide(ctx); err != nil {
		return nil, err
	}
	if reader.Shared {
		viewers, err := r.sharedReaders(ctx, reader.Project, !reader.Topic)
		if err != nil {
			return nil, err
		}
		return viewersArray(viewers), nil
	}
	viewers, err := r.tiedReaders(ctx, reader.Session)
	if err != nil {
		return nil, err
	}
	if len(viewers) == 0 {
		viewers = [][]byte{access.VisibilityArgument(model.Viewer{Open: true, AnyPrivate: r.limits.Private})}
	}
	return viewersArray(viewers), nil
}
