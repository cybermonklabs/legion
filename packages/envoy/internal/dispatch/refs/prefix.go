package refs

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// prefixCandidateLimit bounds what one ResolvePrefix read loads, and what ResolvePrefixes loads
// for each of its ids: it has to tell one match from more than one and list the matches for a
// person to choose from, and ten is as long a list as anyone reads before writing more of the
// id. A prefix more items carry is listed to this bound.
const prefixCandidateLimit = 10

var prefixLimit = strconv.Itoa(prefixCandidateLimit)

// Candidate is one item an id prefix names, as ResolvePrefix answers with and
// ErrPrefixAmbiguous lists; the API serialises it.
//
// ID is the whole id the prefix shortens: the item's uuid for an ask, a comment, a message and a
// document, and the block id for a block, which is unique within its document alone - Ref
// addresses it. Ref is the whole `dispatch://` reference, written the way text writes one
// (itemRef, ArtifactRef, BlockRef); it is empty for an item that has no address, a direct
// message or a document of an agent's conversation.
//
// IssueKey and Document are the candidate's owner, at most one of them: the issue that owns it,
// or the reference of the project document it is written on where no issue owns it. A block
// takes its document's owner, and a document candidate of a project sets neither, its own Ref
// being that document. An item with no owner of either kind - a direct message - sets neither.
//
// FirstLine is the head of what a person reads to tell two candidates apart: an ask's question,
// a comment's or a message's body and a document's name, each as the function FirstLine cuts it,
// and a block's text, as firstLineOfPiece cuts it. A direct message's is left out for a caller
// that may not read the conversation (Viewer).
//
// FirstLineTree is the display tree of FirstLine, which this package never fills: the API fills
// it for a caller that sends `Dispatch-Trees: 1`, beside the first line of every candidate but a
// document's, whose first line is its file's name (api.writeAmbiguousID). It is absent wherever
// FirstLine is.
//
// FirstLinePiece is whether FirstLine is read as a piece of the text it was cut from, a U+FEFF it
// starts with being its first character, rather than as the whole text it starts, whose leading
// U+FEFF is a byte order mark: the piece the function FirstLine answers for an item's text, and
// always for a block's, whose text is a piece of its document (firstLineOfPiece). It is the rule
// FirstLine was cut by, carried to the read of FirstLineTree, which reads a piece through
// pmdoc.PieceMarkdown; no answer carries it.
//
// EditedAt, DeletedAt and DeletedBy are a comment's or a message's marks, as the reads of the post
// itself carry them (model.Comment, model.Message): the time its author last edited it, and the
// mark of a delete, whose cleared body leaves FirstLine empty, so a list of candidates says the
// post is deleted rather than showing an empty line. Each is nil on a post that stands unedited
// and on a candidate of any other kind; a block candidate is a block of a document
// (blockPrefixCandidates), which no correction marks.
//
// NamedDocument names, for the reader the candidates were read for, the document a `#id` in
// FirstLine resolves against, as ScopeOf answers it for the text's holder: an ask's, a comment's
// or a message's scope, read beside its row (ScopeColumn), and a document's own id for a document
// and for a block of it, whose text is the document's. It is filled where the read answers the
// candidates to its caller (Viewer.Documents) and absent on every other read of them, which shows
// nobody their text.
type Candidate struct {
	Kind           string                   `json:"kind"`
	ID             string                   `json:"id"`
	Ref            string                   `json:"ref"`
	IssueKey       string                   `json:"issue_key,omitempty"`
	Document       string                   `json:"document,omitempty"`
	FirstLine      string                   `json:"first_line,omitempty"`
	FirstLinePiece bool                     `json:"-"`
	FirstLineTree  displaymodel.DisplayTree `json:"first_line_tree,omitempty"`
	EditedAt       *time.Time               `json:"edited_at,omitempty"`
	DeletedAt      *time.Time               `json:"deleted_at,omitempty"`
	DeletedBy      *model.Actor             `json:"deleted_by,omitempty"`
	model.NamedDocument
}

type ErrPrefixAmbiguous struct {
	Prefix     string
	Candidates []Candidate
}

func (e *ErrPrefixAmbiguous) Error() string {
	return fmt.Sprintf("the id prefix %q names %d items; write more of the id", e.Prefix, len(e.Candidates))
}

// Viewer is who asks, which decides whether a direct message's first line is answered with it. A
// direct conversation belongs to a human and one session: a human reads any of them, a session
// only one it is in, and an index-time resolver, which is neither, none - it writes the reference
// graph, which every authenticated caller reads.
//
// Human is a person, who gets every first line. Session is the session the caller claims, as
// `?session=` on the message routes carries it; it gets a direct message's first line only when
// that session is in the conversation, by the rule messageRead.hasSession applies: the thread
// root targets it, or it authored a reply in the thread. It is the caller's own claim, like
// `actor`, not an authorization boundary: nothing in Dispatch keeps a direct conversation's text
// from an authenticated caller, and this keeps one session from reading another's by mistake.
//
// Origins are the server's origins the caller reads with, whose dashboard URLs a candidate's first
// line is cut around as references (FirstLine); an index-time resolver, which keeps no first line,
// has none.
//
// Projects is what the caller reads of the projects, as access.Resolve answers it for the
// request's credential, and this is the one statement of the rule every reader of a short id holds
// a candidate to by it: an item of a project Projects does not see - an ask, a comment or a message
// of such a project's issue or written on its document, a document of it, or a block of such a
// document - is no candidate, left out of the read before the matches are counted
// (queryArgs.andReads), so a prefix such items alone carry matches nothing and one they share
// with an item the caller reads names that item, and neither their ids nor their first lines are
<<<<<<< e0f43d3fbcdb7f0f83ce4add177d26c56487e1e4
// answered. An item of no project - a direct message, a file of an agent's conversation - is
// read whatever Projects holds. The zero value sees no project, so a Viewer that sets none reads
// no item of one, and a read of every project names that explicitly: model.ServerViewer (All),
// which the index-time resolver reads with (Reader.resolveItem), since it resolves a stored text's
// short ids for its writer.
//
// Documents is whether each candidate names the document its first line resolves against for the
// reader (Candidate.NamedDocument), read in the statement that reads the candidates. An API route,
// whose refusal lists the candidates (api.writeAmbiguousID), sets it; the index-time resolver,
// which shows nobody a first line, leaves it false, and its statements select no scope column.
=======
// answered. An ask is held to the rule its read by its whole id holds it to (access.ItemOwnerClause,
// queryArgs.andItemReads), so an ask on a file of an agent's conversation is a candidate only to a
// viewer that may read that conversation. Any other item of no project - a direct message, a
// comment on such a file - is read whatever Projects holds. The zero value sees no project, so a
// Viewer that sets none reads no item of one, and a read of every project names that explicitly:
// model.ServerViewer (All), which the index-time resolver reads with (Reader.resolveItem), since it
// resolves a stored text's short ids for its writer.
>>>>>>> 7eae7cd2e9dd0fd11b4323b541d81dc3ed2a1006
type Viewer struct {
	Human     bool
	Session   string
	Origins   text.Origins
	Projects  model.Viewer
	Documents bool
}

// Scope is where ResolvePrefix looks.
//
// IssueKey and Document name the one owner to look within: the items of that issue, or the items
// written on that document. Both empty looks among every item of the kind, which is what an
// owner-free API route asks for; the resolver that rewrites a short id in a body fills the one
// the reference names. Document is the document's ref_key - `<issue key or project>/<slug>`, or
// `agent/<session id>/<slug>` - the address refs stores an artifact target under, not its
// `dispatch://` reference.
//
// For a block, Document is the document whose blocks the prefix is matched among and is
// required, and Version is the version the reference pins (text.Ref.Pin), 0 for the document's
// latest indexed version.
//
// Naming an owner a kind cannot have - both fields at once, a document or a block owned by a
// document, a message owned by anything but an issue, a version on anything but a block - is a
// programming error at the call site, answered as no match rather than queried for.
type Scope struct {
	IssueKey string
	Document string
	Version  int
}

// ResolvePrefix is the one item kind names whose id starts with prefix: an ask, a comment, a
// message, a document (`artifact`) or a document block, looked for where scope says, as viewer.
// It is its two halves composed: the read of the candidates (readPrefixCandidates) and the choice
// among them (choosePrefixCandidate). Both callers that resolve one short id at a time read the
// same candidates and choose by the same rule (pickPrefixCandidate): the resolver that rewrites a
// body's short ids as it is indexed (mentions.Resolver.Items), for the source's writer, with a
// Viewer that reads every project and the owner the reference names, which reads the two halves
// itself (Reader.resolveItem), and the API route that resolves one id for a person or a session
// through this function, with the viewer it authenticated and, where its route names no owner,
// the whole kind. ResolvePrefixes is the batched second copy of these queries, which GET
// /api/v1/reference-targets uses to resolve the short ids of a whole set at once. It shares the
// selection rule of this function (choosePrefixCandidate) and binds the same predicate of each
// kind for its reader, so a short id names the same item through either function for the same
// reader.
//
// It answers for who: an item who may not see is no candidate, so a prefix it alone carries
// matches nothing and one it shares with a visible item names that item, and neither its id nor
// its first line is answered (VisibleKind, each kind's own predicate bound into the read). The
// resolver answers for the writer of the text it indexes (Reader.Items), so what a short id
// resolves to, and whether it stays ambiguous, tells that writer nothing of an item they may not
// see. Nor is an item viewer's projects leave out (Viewer.Projects).
//
// It answers the one match, ErrPrefixAmbiguous with the matches listed (at most
// prefixCandidateLimit of them, in id order) where two or more carry the prefix, and
// pgx.ErrNoRows where none does, which is the one no-match signal: a kind it does not know, a
// scope its kind cannot have and a prefix that can start no id are all no match too, not errors
// of their own.
//
// A failure reaching the database is answered wrapped, for errors.Is and errors.As, with a text
// built of constant words alone: it names what was read - the asks, the comments, the messages,
// the documents or the blocks, a word chosen by comparing kind with the kinds it reads and never
// kind itself - and holds nothing of the reference, neither the prefix nor its length nor the
// owner, and no id a row holds either. The resolver logs that error (Reader.failed), and every
// part of the reference is text a stored body wrote. ErrPrefixAmbiguous quotes the prefix, being
// the answer to the caller who wrote it; the resolver never builds one, since it chooses among the
// candidates by value (pickPrefixCandidate).
//
// prefix is an id written short as mentions.IsIDPrefix reads one: at least eight of the hex digits
// and hyphens an id's lowercase text form is written with, compared without case, and never a
// whole id, since an exact id needs no resolving and always wins. A value IsIDPrefix refuses is a
// programming error at the call site - every caller reads the id out of a reference the same
// grammar parsed - and is answered as no match without a query. Among the matches the id written
// exactly as the prefix wins, which is what a whole block id that is another block's prefix
// needs; where the id is a uuid, one that differs from the prefix in case alone wins after it,
// since a uuid's text form is lowercase hex and the prefix is read without case. A block id is
// text its author wrote, so `Deadbeef` and `deadbeef` are two blocks and the prefix names the one
// it is written as. That rule has one copy, pickPrefixCandidate.
//
// An item's prefix is read as a range on its table's uuid primary key, the prefix with its
// hyphens where a uuid has them and the rest filled with `0` and with `f`, which that key's btree
// index serves; a prefix whose hyphens are not where a uuid's are can start no id and matches
// nothing without a query. A block's is matched among the block ids of the one document version
// named. Either way it is one query, which fills every candidate's first line too.
func ResolvePrefix(ctx context.Context, q store.Queryer, who model.Actor, kind string, scope Scope, prefix string, viewer Viewer) (Candidate, error) {
	found, err := readPrefixCandidates(ctx, q, who, kind, scope, prefix, viewer)
	if err != nil {
		return Candidate{}, err
	}
	return choosePrefixCandidate(kind, prefix, found)
}

func readPrefixCandidates(ctx context.Context, q store.Queryer, who model.Actor, kind string, scope Scope, prefix string, viewer Viewer) ([]Candidate, error) {
	if !mentions.IsIDPrefix(prefix) {
		return nil, nil
	}
	switch kind {
	case "ask", "comment":
		return itemPrefixCandidates(ctx, q, &who, kind, scope, prefix, viewer)
	case "message":
		return messagePrefixCandidates(ctx, q, &who, scope, prefix, viewer)
	case "artifact":
		return artifactPrefixCandidates(ctx, q, &who, scope, prefix, viewer)
	case "block":
		return blockPrefixCandidates(ctx, q, &who, scope, prefix, viewer)
	}
	return nil, nil
}

func choosePrefixCandidate(kind, prefix string, found []Candidate) (Candidate, error) {
	if candidate, ok := pickPrefixCandidate(kind, prefix, found); ok {
		return candidate, nil
	}
	if len(found) == 0 {
		return Candidate{}, pgx.ErrNoRows
	}
	return Candidate{}, &ErrPrefixAmbiguous{Prefix: prefix, Candidates: found}
}

// pickPrefixCandidate is the one item prefix names among found, every candidate of kind the read
// of that prefix found, in id order, and false where it names none or two items or more, which
// len(found) tells apart. It is the one copy of the rule every reading of a short id answers by:
// ResolvePrefix and ResolvePrefixes through choosePrefixCandidate, and the resolver by value
// (Reader.resolveItem), which so builds no refusal that quotes the prefix a body wrote. The id
// written exactly as the prefix wins; where kind is no block, an id that differs from the prefix
// in case alone wins after it; then the one candidate, where found holds one.
func pickPrefixCandidate(kind, prefix string, found []Candidate) (Candidate, bool) {
	for _, candidate := range found {
		if candidate.ID == prefix {
			return candidate, true
		}
	}
	if kind != "block" {
		for _, candidate := range found {
			if strings.EqualFold(candidate.ID, prefix) {
				return candidate, true
			}
		}
	}
	if len(found) == 1 {
		return found[0], true
	}
	return Candidate{}, false
}

// itemPrefixCandidates is the asks or comments prefix names, oldest id first. An ask and a
// comment are owned by an issue or by a document (asks_one_owner, comments_one_owner), so either
// scope narrows the uuid range by the column that owns the row. An item who may not see is none
<<<<<<< e0f43d3fbcdb7f0f83ce4add177d26c56487e1e4
// of them, nor is one viewer's projects leave out (Viewer.Projects, itemProject). Its errors name
// the table it reads, which kind chooses and does not spell (ResolvePrefix). Where
// viewer.Documents is set, each row reads its scope for who beside it (ScopeColumn).
func itemPrefixCandidates(ctx context.Context, q store.Queryer, who *model.Actor, kind string, scope Scope, prefix string, viewer Viewer) ([]Candidate, error) {
=======
// of them, nor is one reads leaves out: an ask by the rule its read by its whole id holds it to
// (askSeen), and a comment by its project (Viewer.Projects, itemProject). Its errors name the
// table it reads, which kind chooses and does not spell (ResolvePrefix).
func itemPrefixCandidates(ctx context.Context, q store.Queryer, who *model.Actor, kind string, scope Scope, prefix string, reads model.Viewer, origins text.Origins) ([]Candidate, error) {
>>>>>>> 7eae7cd2e9dd0fd11b4323b541d81dc3ed2a1006
	lower, upper, ok := uuidRange(prefix)
	if !ok || scope.Version != 0 || scope.IssueKey != "" && scope.Document != "" {
		return nil, nil
	}
	table, column := "asks", "question"
	if kind == "comment" {
		table, column = "comments", "body"
	}
	// The placeholders and the predicate are rendered before the call that sends the statement, in
	// the order the statement reads them: each appends its argument to args, and Go does not order
	// the read of args.values among the arguments of one call against a call inside another of
	// them. The statement is written at the call, so the static guards read it there.
	var args queryArgs
	documents := ""
	if viewer.Documents {
		// The reader is the statement's first argument, so the column is the one built for $1.
		args.reader(who)
		documents = `, ` + candidateScopeColumns()[kind]
	}
	low, high := args.param(lower), args.param(upper)
	scoped := ""
	switch {
	case scope.IssueKey != "":
		scoped = ` and item.issue_key = ` + args.param(scope.IssueKey)
	case scope.Document != "":
		scoped = ` and item.artifact_id = (select id from artifacts where ref_key = ` + args.param(scope.Document) + `)`
	}
<<<<<<< e0f43d3fbcdb7f0f83ce4add177d26c56487e1e4
	visible := args.andVisible(who, kind, `item.id::text`) + args.andReads(viewer.Projects, itemProject)
=======
	visible := args.andVisible(who, kind, `item.id::text`) + args.andItemReads(reads, kind)
>>>>>>> 7eae7cd2e9dd0fd11b4323b541d81dc3ed2a1006
	rows, err := q.Query(ctx, `select item.id::text, item.issue_key, coalesce(issue.project_key, doc.project_key, ''), coalesce(doc.slug, ''), item.`+column+`,
		       `+ItemKind(kind).postMarkColumns("item")+documents+`
		from `+table+` item
		left join issues issue on issue.key = item.issue_key
		left join artifacts doc on doc.id = item.artifact_id
		where item.id >= `+low+`::uuid and item.id <= `+high+`::uuid`+scoped+visible+` order by item.id limit `+prefixLimit,
		args.values...)
	if err != nil {
		return nil, fmt.Errorf("read the %s an id prefix names: %w", table, err)
	}
	defer rows.Close()
	var found []Candidate
	for rows.Next() {
		var id, project, slug, body string
		var issueKey, named *string
		var marks postMarks
		targets := append([]any{&id, &issueKey, &project, &slug, &body}, marks.targets()...)
		if viewer.Documents {
			targets = append(targets, &named)
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, fmt.Errorf("scan the %s an id prefix names: %w", table, err)
		}
		candidate, err := itemCandidate(kind, id, issueKey, project, slug, body, viewer.Origins, marks)
		if err != nil {
			return nil, err
		}
		if viewer.Documents {
			candidate.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(named))
		}
		found = append(found, candidate)
	}
	return found, rows.Err()
}

// messagePrefixCandidates is the messages prefix names, oldest id first. A message is owned by an
// issue alone, so a document scope names nothing. A message who may not see is none of them, nor
// is one viewer's projects leave out (Viewer.Projects, messageProject).
//
// A direct message's first line is the one a caller may not read, so for a session viewer the
// same query reports, for each direct message among the candidates, whether that session is in
// its conversation: the thread root, found up in_reply_to as messageThreadCTE walks it, targets
// the session, or the session authored one of the messages of the thread, found back down
// in_reply_to. A human needs neither arm, and nor does an index-time resolver, which reads no
// direct message's first line at all.
func messagePrefixCandidates(ctx context.Context, q store.Queryer, who *model.Actor, scope Scope, prefix string, viewer Viewer) ([]Candidate, error) {
	lower, upper, ok := uuidRange(prefix)
	if !ok || scope.Version != 0 || scope.Document != "" {
		return nil, nil
	}
	var args queryArgs
	documents := ""
	if viewer.Documents {
		// The reader is the statement's first argument, which the predicate below binds too, so
		// the column is the one built for $1.
		args.reader(who)
		documents = `, ` + candidateScopeColumns()["message"]
	}
	candidates := `select m.id, m.issue_key, m.body, ` + ItemMessage.postMarkColumns("m") + `
			from messages m
			where m.id >= ` + args.param(lower) + `::uuid and m.id <= ` + args.param(upper) + `::uuid`
	if scope.IssueKey != "" {
		candidates += ` and m.issue_key = ` + args.param(scope.IssueKey)
	}
	candidates += args.andVisible(who, "message", `m.id::text`) + args.andReads(viewer.Projects, messageProject) +
		` order by m.id limit ` + prefixLimit
	threads, inConversation := "", "false"
	if !viewer.Human && viewer.Session != "" {
		threads = `,
		up as (
			select c.id as candidate, m.id as node, m.target, m.in_reply_to
			from candidates c join messages m on m.id = c.id
			where c.issue_key is null
			union all
			select u.candidate, m.id, m.target, m.in_reply_to
			from up u join messages m on m.id = u.in_reply_to
		),
		root as (select candidate, node, target from up where in_reply_to is null),
		thread as (
			select candidate, node from root
			union all
			select t.candidate, m.id from thread t join messages m on m.in_reply_to = t.node
		)`
		inConversation = `coalesce((select r.target from root r where r.candidate = c.id) = ` + args.param("session:"+viewer.Session) + `, false)
		       or exists (
		         select 1 from thread t join messages m on m.id = t.node
		         where t.candidate = c.id and m.author->>'kind' = 'session' and m.author->>'id' = ` + args.param(viewer.Session) + `
		       )`
	}
	rows, err := q.Query(ctx, `with recursive candidates as (`+candidates+`)`+threads+`
		select c.id::text, c.issue_key, coalesce(i.project_key, ''), c.body, c.edited_at, c.deleted_at, c.deleted_by, `+inConversation+documents+`
		from candidates c
		left join issues i on i.key = c.issue_key
		order by c.id`, args.values...)
	if err != nil {
		return nil, fmt.Errorf("read the messages an id prefix names: %w", err)
	}
	defer rows.Close()
	var found []Candidate
	for rows.Next() {
		var id, project, body string
		var issueKey, named *string
		var marks postMarks
		var inThread bool
		targets := append(append([]any{&id, &issueKey, &project, &body}, marks.targets()...), &inThread)
		if viewer.Documents {
			targets = append(targets, &named)
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, fmt.Errorf("scan the messages an id prefix names: %w", err)
		}
		candidate, err := itemCandidate("message", id, issueKey, project, "", body, viewer.Origins, marks)
		if err != nil {
			return nil, err
		}
		if issueKey == nil && !viewer.Human && !inThread {
			candidate.FirstLine, candidate.FirstLineTree = "", nil
		}
		if viewer.Documents {
			candidate.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(named))
		}
		found = append(found, candidate)
	}
	return found, rows.Err()
}

// candidateScopeColumns is the scope column of a candidate of each item kind, for the reader its
// read binds first, at $1 (ScopeColumn), built once: an ask's or a comment's aliased item, as
// itemPrefixCandidates reads them, and a message's aliased c, as messagePrefixCandidates does.
// It is rendered at its first use, as linksOutQuery is: the predicates a scope column binds read
// the registry, which init fills after every variable of the package (nodeRegistry).
var candidateScopeColumns = sync.OnceValue(func() map[string]string {
	return map[string]string{
		"ask":     ScopeColumn("ask", "item.id", "$1"),
		"comment": ScopeColumn("comment", "item.id", "$1"),
		"message": ScopeColumn("message", "c.id", "$1"),
	}
})

// messageProject is the project of the message m, its issue's, and null for a direct message,
// which no issue owns; itemProject is the project of the ask or comment item, its issue's or the
// project document's it is written on. Each is the project both ResolvePrefix and ResolvePrefixes
// read a candidate of that kind by (queryArgs.andReads).
const (
	messageProject = `(select message_issue.project_key from issues message_issue where message_issue.key = m.issue_key)`
	itemProject    = `coalesce((select item_issue.project_key from issues item_issue where item_issue.key = item.issue_key), ` +
		`(select item_document.project_key from artifacts item_document where item_document.id = item.artifact_id))`
)

// itemCandidate is one ask, comment or message row as a candidate, addressed as the graph
// addresses it (itemRef), owned by its issue, or by the project document it is written on, and
// carrying the marks its row's postMarkColumns read. origins are the server's, whose dashboard
// URLs in body are references (FirstLine). Its error, a delete mark that does not decode, names
// neither kind nor id: the resolver logs it, kind is the word a reference wrote, and the id starts
// with the prefix it wrote (ResolvePrefix).
func itemCandidate(kind, id string, issueKey *string, project, slug, body string, origins text.Origins, marks postMarks) (Candidate, error) {
	candidate := Candidate{
		Kind:     kind,
		ID:       id,
		Ref:      itemRef(kind, issueKey, project, slug, id),
		EditedAt: marks.editedAt,
	}
	candidate.FirstLine, candidate.FirstLinePiece = FirstLine(body, origins)
	var err error
	if candidate.DeletedAt, candidate.DeletedBy, err = marks.deleted(); err != nil {
		return Candidate{}, fmt.Errorf("decode the delete mark of a candidate: %w", err)
	}
	switch {
	case issueKey != nil:
		candidate.IssueKey = *issueKey
	case project != "" && slug != "":
		candidate.Document = ArtifactRef(nil, project, nil, slug, "", false)
	}
	return candidate, nil
}

// artifactPrefixCandidates is the documents and files prefix names, oldest id first. A document
// is owned by an issue or by a project, never by a document, so a document scope names nothing.
// A document who may not see is none of them, nor is one reads leaves out, by the project_key
// every artifact carries, its issue's for an issue's document (Viewer.Projects).
func artifactPrefixCandidates(ctx context.Context, q store.Queryer, who *model.Actor, scope Scope, prefix string, viewer Viewer) ([]Candidate, error) {
	lower, upper, ok := uuidRange(prefix)
	if !ok || scope.Version != 0 || scope.Document != "" {
		return nil, nil
	}
	// The placeholders and the predicate are rendered before the call, as itemPrefixCandidates'.
	var args queryArgs
	low, high := args.param(lower), args.param(upper)
	scoped := ""
	if scope.IssueKey != "" {
		scoped = ` and a.issue_key = ` + args.param(scope.IssueKey)
	}
	visible := args.andVisible(who, "artifact", `a.ref_key`) + args.andReads(viewer.Projects, `a.project_key`)
	rows, err := q.Query(ctx, `select `+documentColumns("a")+`, a.name
		from artifacts a
		where a.id >= `+low+`::uuid and a.id <= `+high+`::uuid`+scoped+visible+` order by a.id limit `+prefixLimit,
		args.values...)
	if err != nil {
		return nil, fmt.Errorf("read the documents an id prefix names: %w", err)
	}
	defer rows.Close()
	var found []Candidate
	for rows.Next() {
		var document documentParent
		var name string
		if err := rows.Scan(append(document.targets(), &name)...); err != nil {
			return nil, fmt.Errorf("scan the documents an id prefix names: %w", err)
		}
		candidate := artifactCandidate(document, name, viewer.Origins)
		if viewer.Documents {
			candidate.NamedDocument = documentParentNamed(candidate.ID)
		}
		found = append(found, candidate)
	}
	return found, rows.Err()
}

func artifactCandidate(document documentParent, name string, origins text.Origins) Candidate {
	candidate := Candidate{Kind: "artifact", ID: *document.id}
	candidate.FirstLine, _ = FirstLine(name, origins)
	if parent := document.parent(); parent != nil {
		candidate.Ref = parent.Ref
	}
	if document.issueKey != nil {
		candidate.IssueKey = *document.issueKey
	}
	return candidate
}

// blockPrefixCandidates is the blocks of one version of the document scope names whose id starts
// with prefix, in block id order. The version is the document's latest indexed one (Version 0),
// whose blocks document_blocks holds with the excerpt a mention of each shows, or the one the
// reference pins, whose blocks are the ids document_block_history records a text of at or before
// it, the latest of those texts each, and none at all unless a block-aware build indexed that
// version (BlockTextAt reads one block the same way). A block id is text, not a uuid, so the
// prefix is matched on it, which is a read of the one document's blocks and not a scan. A block
// who may not see is none of them, at its node's id, the document's ref_key, '#' and the block
// id, whichever version names it, and nor is a block of a document reads leaves out
// (Viewer.Projects).
func blockPrefixCandidates(ctx context.Context, q store.Queryer, who *model.Actor, scope Scope, prefix string, viewer Viewer) ([]Candidate, error) {
	if scope.Document == "" || scope.IssueKey != "" || scope.Version < 0 || scope.Version > math.MaxInt32 {
		return nil, nil
	}
	// The placeholders and the predicates are rendered before the call, as itemPrefixCandidates':
	// the acting credential, at $3, and the caller's projects are bound before a pinned version's
	// placeholder.
	var args queryArgs
	document, written := args.param(scope.Document), args.param(strings.ToLower(prefix))
	var rows pgx.Rows
	var err error
	if scope.Version > 0 {
		visible := args.andVisible(who, "block", `a.ref_key || '#' || t.block_id`) + args.andReads(viewer.Projects, `a.project_key`)
		version := args.param(scope.Version)
		rows, err = q.Query(ctx, `select t.block_id, t.text, `+documentColumns("a")+`
			from artifacts a
			cross join lateral (
				select distinct on (b.block_id) b.block_id, b.text
				from document_block_history b
				where b.artifact_id = a.id and b.version <= `+version+` and starts_with(lower(b.block_id), `+written+`)
				order by b.block_id, b.version desc
			) t
			where a.ref_key = `+document+` and t.text is not null
			  and exists (select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = `+version+`)`+
			visible+`
			order by t.block_id limit `+prefixLimit, args.values...)
	} else {
		visible := args.andVisible(who, "block", `d.node_id`) + args.andReads(viewer.Projects, `a.project_key`)
		rows, err = q.Query(ctx, `select d.block_id, d.excerpt, `+documentColumns("a")+`
		from document_blocks d
		join artifacts a on a.id = d.artifact_id
		where a.ref_key = `+document+` and starts_with(lower(d.block_id), `+written+`)`+
			visible+`
		order by d.block_id limit `+prefixLimit, args.values...)
	}
	if err != nil {
		return nil, fmt.Errorf("read the blocks an id prefix names in one document version: %w", err)
	}
	defer rows.Close()
	var found []Candidate
	for rows.Next() {
		var blockID, body string
		var document documentParent
		if err := rows.Scan(append([]any{&blockID, &body}, document.targets()...)...); err != nil {
			return nil, fmt.Errorf("scan the blocks an id prefix names in one document version: %w", err)
		}
		candidate := blockCandidate(blockID, body, document, viewer.Origins)
		if viewer.Documents {
			// A block's text is its document's, so its first line resolves against that document.
			candidate.NamedDocument = documentParentNamed(*document.id)
		}
		found = append(found, candidate)
	}
	return found, rows.Err()
}

// blockCandidate is one block of document as a candidate, body being its text: addressed under
// its document's reference and owned by its document's owner, the issue, or else the project
// document itself. Its first line is cut from body as a piece of the document wherever it stands
// (firstLineOfPiece), as the block's excerpt is (BlockExcerpt), and is read as one
// (Candidate.FirstLinePiece). origins are the server's, whose dashboard URLs in body are
// references.
func blockCandidate(blockID, body string, document documentParent, origins text.Origins) Candidate {
	candidate := Candidate{Kind: "block", ID: blockID, FirstLine: firstLineOfPiece(body, origins), FirstLinePiece: true}
	if parent := document.parent(); parent != nil {
		candidate.Ref = BlockRef(parent.Ref, blockID)
		if document.issueKey != nil {
			candidate.IssueKey = *document.issueKey
		} else if document.project != "" {
			candidate.Document = parent.Ref
		}
	}
	return candidate
}

// queryArgs are the arguments of a query this file or target_prefixes.go builds by
// concatenation: param appends one and answers the placeholder that reads it, so the text and
// the arguments of a query whose shape depends on its scope cannot drift apart. A query that
// binds its fixed arguments as literal placeholders starts with them in values, so the
// placeholders param and visible answer follow them.
type queryArgs struct {
	values []any
	// seen is the placeholder the acting credential is bound at, once the query binds a
	// predicate (andVisible) or a scope column (reader), and "" until then.
	seen string
	// reads is the placeholder the caller's projects are bound at, once the query binds their
	// predicate (andReads), and "" until then.
	reads string
}

func (a *queryArgs) param(value any) string {
	a.values = append(a.values, value)
	return "$" + strconv.Itoa(len(a.values))
}

// visible is the predicate of node kind over address for who, the acting credential bound once
// among the query's arguments (VisibilityArg), or `true` where who is nil: a read for no person,
// as the index-time resolver's reads of the document a source's text belongs to and of that
// document's question blocks are (scopeOf, questionMap). The short ids that resolver resolves
// are no such read: it resolves them for the source's writer (Reader.Items,
// readPrefixCandidates). A query whose version binds no predicate binds no credential either,
// since Postgres refuses a statement with a parameter it never reads.
func (a *queryArgs) visible(who *model.Actor, kind, address string) string {
	if who == nil {
		return "true"
	}
	return VisibleKind(kind, address, a.reader(who))
}

// reader is the placeholder the acting credential of who is bound at, appended once among the
// query's arguments (VisibilityArg) the first time a predicate or a scope column (ScopeColumn)
// reads it, so both read the one value. who is not nil.
func (a *queryArgs) reader(who *model.Actor) string {
	if a.seen == "" {
		a.seen = a.param(VisibilityArg(*who))
	}
	return a.seen
}

func (a *queryArgs) andVisible(who *model.Actor, kind, address string) string {
	if who == nil {
		return ""
	}
	return ` and ` + a.visible(who, kind, address)
}

// andReads is ` and ` the predicate that passes a candidate of the project project names - SQL of
// the read's own query - where reads reads that project (access.ProjectClause, the one rule of who
// reads a project, over access.VisibilityArgument bound once among the query's arguments), and a
// candidate of no project, a null or empty project, whatever reads holds (Viewer.Projects). It is
// "" for a viewer that reads every project (All, model.ServerViewer's), which binds no argument,
// and the predicate for every other, the zero model.Viewer included, which passes no project.
func (a *queryArgs) andReads(reads model.Viewer, project string) string {
	if reads.All {
		return ""
	}
	return ` and (coalesce(` + project + `, '') = '' or ` + access.ProjectClause(project, a.readsParam(reads)) + `)`
}

// andItemReads is ` and ` the predicate that passes a candidate ask or comment, the row item, that
// reads sees: a comment by its project (andReads, itemProject), and an ask by askSeen, the rule
// the request's read of the ask by its whole id holds it to (the api package's hidden-target
// check), so a short id finds no ask its whole id answers as one that does not exist. It is "" for
// a viewer that reads every row (All, model.ServerViewer's), as andReads is, and binds no argument
// for it.
func (a *queryArgs) andItemReads(reads model.Viewer, kind string) string {
	if kind != "ask" {
		return a.andReads(reads, itemProject)
	}
	if reads.All {
		return ""
	}
	return ` and ` + askSeen(a.readsParam(reads))
}

// askSeen is whether the viewer bound at viewerParam sees the ask row item, by its issue's or its
// document's project, or on a file of an agent's conversation, which no project owns, by that
// conversation's party (access.ItemOwnerClause). For an open viewer of a deployment that holds no
// private project every arm of the clause passes, as andReads passed such a viewer every ask.
func askSeen(viewerParam string) string {
	return access.ItemOwnerClause("item.issue_key", "item.artifact_id", viewerParam)
}

// readsParam is the placeholder reads is bound at, bound once among the query's arguments
// (access.VisibilityArgument) the first time a predicate asks for it.
func (a *queryArgs) readsParam(reads model.Viewer) string {
	if a.reads == "" {
		a.reads = a.param(access.VisibilityArgument(reads))
	}
	return a.reads
}

// uuidRange is the range of uuids prefix names: the prefix, lowercased, with its remaining hex
// digits filled with `0` and with `f` and its remaining hyphens where a uuid writes them, so a
// comparison against it is one range on a uuid primary key. ok is false when prefix can start no
// uuid's text form - it is longer than one, or writes a hyphen where a uuid has a hex digit, or a
// hex digit where a uuid has a hyphen, as a prefix of an id whose hyphens it drops does - and
// nothing is then queried, since nothing can match.
func uuidRange(prefix string) (lower, upper string, ok bool) {
	const canonical = "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"
	if len(prefix) > len(canonical) {
		return "", "", false
	}
	low, high := []byte(canonical), []byte(canonical)
	for at := range len(canonical) {
		hyphen := canonical[at] == '-'
		if at >= len(prefix) {
			if hyphen {
				low[at], high[at] = '-', '-'
			} else {
				low[at], high[at] = '0', 'f'
			}
			continue
		}
		digit := prefix[at]
		if digit >= 'A' && digit <= 'F' {
			digit += 'a' - 'A'
		}
		if hyphen != (digit == '-') || !hyphen && !isHexDigit(digit) {
			return "", "", false
		}
		low[at], high[at] = digit, digit
	}
	return string(low), string(high), true
}

// CanStartUUID reports whether prefix can start a uuid's text form, which is uuidRange's own ok:
// a caller that has to tell a prefix no item carries from one no item can carry - the 404 an id
// route answers for a value that is no prefix of any id (api.itemNotFound) - asks the rule the
// range itself is built by rather than keeping a second copy of it.
func CanStartUUID(prefix string) bool {
	_, _, ok := uuidRange(prefix)
	return ok
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f'
}
