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

const prefixCandidateLimit = 10

var prefixLimit = strconv.Itoa(prefixCandidateLimit)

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

// Viewer is who a short id is resolved for: the projects it reads (Projects), the direct
// conversations it reads (Conversations, whose zero value reads none, so a short id never names a
// message on no issue for it), the server's origins its excerpts are cut around (Origins), and
// whether a candidate names the document that owns it (Documents).
type Viewer struct {
	Conversations Conversations
	Origins       text.Origins
	Projects      model.Viewer
	Documents     bool
}

type Scope struct {
	IssueKey string
	Document string
	Version  int
}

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

func itemPrefixCandidates(ctx context.Context, q store.Queryer, who *model.Actor, kind string, scope Scope, prefix string, viewer Viewer) ([]Candidate, error) {
	lower, upper, ok := uuidRange(prefix)
	if !ok || scope.Version != 0 || scope.IssueKey != "" && scope.Document != "" {
		return nil, nil
	}
	kind = registeredKind(kind)
	table, column := "asks", "question"
	if kind == "comment" {
		table, column = "comments", "body"
	}
	var args queryArgs
	documents, body := "", `item.`+column
	if viewer.Documents {
		args.reader(who)
		documents = `, ` + candidateScopeColumns()[kind]
	}
	if kind == "comment" && !access.SeesEveryRow(viewer.Projects) {
		body = StatusCommentBodySQL(body, "item.author", args.viewer(viewer.Projects))
	}
	low, high := args.param(lower), args.param(upper)
	scoped := ""
	switch {
	case scope.IssueKey != "":
		scoped = ` and item.issue_key = ` + args.param(scope.IssueKey)
	case scope.Document != "":
		scoped = ` and item.artifact_id = (select id from artifacts where ref_key = ` + args.param(scope.Document) + `)`
	}
	visible := ItemKind(kind).andOwned("item") + args.andVisible(who, kind, `item.id::text`) + args.andReads(viewer.Projects, func(bound string) string {
		return access.OwnedRowClause(`coalesce(issue.project_key, doc.project_key)`, `doc.session_id`, bound)
	})
	rows, err := q.Query(ctx, `select item.id::text, item.issue_key, coalesce(issue.project_key, doc.project_key, ''), coalesce(doc.slug, ''), `+body+`,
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

func messagePrefixCandidates(ctx context.Context, q store.Queryer, who *model.Actor, scope Scope, prefix string, viewer Viewer) ([]Candidate, error) {
	lower, upper, ok := uuidRange(prefix)
	if !ok || scope.Version != 0 || scope.Document != "" {
		return nil, nil
	}
	var args queryArgs
	documents := ""
	if viewer.Documents {
		args.reader(who)
		documents = `, ` + candidateScopeColumns()["message"]
	}
	candidates := `select m.id, m.issue_key, m.body, ` + ItemMessage.postMarkColumns("m") + `
			from messages m
			where m.id >= ` + args.param(lower) + `::uuid and m.id <= ` + args.param(upper) + `::uuid`
	if scope.IssueKey != "" {
		candidates += ` and m.issue_key = ` + args.param(scope.IssueKey)
	}
	candidates += args.andVisible(who, "message", `m.id::text`) + args.andReads(viewer.Projects, func(bound string) string {
		return access.MessageClause("m", bound)
	}) + ` order by m.id limit ` + prefixLimit
	threads, conversation := "", `, null::text, null::text, false`
	if !viewer.Conversations.Every {
		session := ""
		if viewer.Conversations.Session != "" {
			session = args.param(viewer.Conversations.Session)
		}
		threads, conversation = conversationSQL(`select c.id, c.issue_key, m.target, m.in_reply_to from candidates c join messages m on m.id = c.id`, "c.id", session)
		threads = `, ` + threads
	}
	rows, err := q.Query(ctx, `with recursive candidates as (`+candidates+`)`+threads+`
		select c.id::text, c.issue_key, coalesce(i.project_key, ''), c.body, c.edited_at, c.deleted_at, c.deleted_by`+conversation+documents+`
		from candidates c
		left join issues i on i.key = c.issue_key
		order by c.id`, args.values...)
	if err != nil {
		return nil, fmt.Errorf("read the messages an id prefix names: %w", err)
	}
	defer rows.Close()
	var found []Candidate
	var checks []conversationRecipient
	var recipients recipientSet
	for rows.Next() {
		var id, project, body string
		var issueKey, named, rootIssue, rootTarget *string
		var marks postMarks
		var replied bool
		targets := append(append([]any{&id, &issueKey, &project, &body}, marks.targets()...), &rootIssue, &rootTarget, &replied)
		if viewer.Documents {
			targets = append(targets, &named)
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, fmt.Errorf("scan the messages an id prefix names: %w", err)
		}
		check, reads := viewer.Conversations.rootAdmission(rootIssue, rootTarget, replied)
		if !reads {
			continue
		}
		recipients.add(check)
		candidate, err := itemCandidate("message", id, issueKey, project, "", body, viewer.Origins, marks)
		if err != nil {
			return nil, err
		}
		if viewer.Documents {
			candidate.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(named))
		}
		found = append(found, candidate)
		checks = append(checks, check)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(recipients) == 0 {
		return found, nil
	}
	read := prepared(recipients, func(allowed map[conversationRecipient]bool) []Candidate {
		result := make([]Candidate, 0, len(found))
		for index, candidate := range found {
			if checks[index].allowed(allowed) {
				result = append(result, candidate)
			}
		}
		return result
	})
	return read.Resolve(ctx, viewer.Conversations), nil
}

var candidateScopeColumns = sync.OnceValue(func() map[string]string {
	return map[string]string{
		"ask":     ScopeColumn("ask", "item.id", "$1"),
		"comment": ScopeColumn("comment", "item.id", "$1"),
		"message": ScopeColumn("message", "c.id", "$1"),
	}
})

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

func artifactPrefixCandidates(ctx context.Context, q store.Queryer, who *model.Actor, scope Scope, prefix string, viewer Viewer) ([]Candidate, error) {
	lower, upper, ok := uuidRange(prefix)
	if !ok || scope.Version != 0 || scope.Document != "" {
		return nil, nil
	}
	var args queryArgs
	low, high := args.param(lower), args.param(upper)
	scoped := ""
	if scope.IssueKey != "" {
		scoped = ` and a.issue_key = ` + args.param(scope.IssueKey)
	}
	visible := args.andVisible(who, "artifact", `a.ref_key`) + args.andReads(viewer.Projects, func(bound string) string {
		return access.DocumentClause("a", bound)
	})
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

func blockPrefixCandidates(ctx context.Context, q store.Queryer, who *model.Actor, scope Scope, prefix string, viewer Viewer) ([]Candidate, error) {
	if scope.Document == "" || scope.IssueKey != "" || scope.Version < 0 || scope.Version > math.MaxInt32 {
		return nil, nil
	}
	var args queryArgs
	document, written := args.param(scope.Document), args.param(strings.ToLower(prefix))
	var rows pgx.Rows
	var err error
	if scope.Version > 0 {
		visible := args.andVisible(who, "block", `a.ref_key || '#' || newest.block_id`) + args.andReads(viewer.Projects, func(bound string) string {
			return access.DocumentClause("a", bound)
		})
		version := args.param(scope.Version)
		rows, err = q.Query(ctx, `select t.block_id, held.text, `+documentColumns("a")+`
			from artifacts a
			`+blocksAtVersionLateral(version, written, visible)+`
			join document_block_history held on held.artifact_id = a.id and held.block_id = t.block_id and held.version = t.version
			where a.ref_key = `+document+`
			  and exists (select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = `+version+`)
			order by t.block_id`, args.values...)
	} else {
		visible := args.andVisible(who, "block", `d.node_id`) + args.andReads(viewer.Projects, func(bound string) string {
			return access.DocumentClause("a", bound)
		})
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
			candidate.NamedDocument = documentParentNamed(*document.id)
		}
		found = append(found, candidate)
	}
	return found, rows.Err()
}

func blocksAtVersionLateral(version, prefix, visible string) string {
	return `cross join lateral (
				select newest.block_id, newest.version
				from (
					select distinct on (b.block_id) b.block_id, b.version, b.present
					from document_block_history b
					where b.artifact_id = a.id and b.version <= ` + version + ` and starts_with(lower(b.block_id), ` + prefix + `)
					order by b.block_id, b.version desc
				) newest
				where newest.present` + visible + `
				order by newest.block_id limit ` + prefixLimit + `
			) t`
}

func blockCandidate(blockID, body string, document documentParent, origins text.Origins) Candidate {
	candidate := blockNamed(blockID, document)
	candidate.FirstLine, candidate.FirstLinePiece = firstLineOfPiece(body, origins), true
	return candidate
}

func blockNamed(blockID string, document documentParent) Candidate {
	candidate := Candidate{Kind: "block", ID: blockID}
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

type queryArgs struct {
	values []any
	seen   string
	reads  string
}

func (a *queryArgs) param(value any) string {
	a.values = append(a.values, value)
	return "$" + strconv.Itoa(len(a.values))
}

func (a *queryArgs) visible(who *model.Actor, kind, address string) string {
	if who == nil {
		return "true"
	}
	return VisibleKind(kind, address, a.reader(who))
}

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

func (a *queryArgs) andReads(reads model.Viewer, clause func(viewerParam string) string) string {
	if reads.All {
		return ""
	}
	return ` and ` + clause(a.viewer(reads))
}

func (a *queryArgs) viewer(reads model.Viewer) string {
	if a.reads == "" {
		a.reads = a.param(access.VisibilityArgument(reads))
	}
	return a.reads
}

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

func CanStartUUID(prefix string) bool {
	_, _, ok := uuidRange(prefix)
	return ok
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f'
}
