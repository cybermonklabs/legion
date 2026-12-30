package refs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type ShortID struct {
	Kind   string
	Scope  Scope
	Prefix string
}

func ResolvePrefixes(ctx context.Context, q store.Queryer, who *model.Actor, viewer Viewer, ids []ShortID) (whole map[ShortID]Candidate, ambiguous map[ShortID]bool, err error) {
	var asks, comments, messages, documents, latest, pinned, order []ShortID
	seen := make(map[ShortID]bool, len(ids))
	for _, id := range ids {
		if seen[id] || !mentions.IsIDPrefix(id.Prefix) {
			continue
		}
		seen[id] = true
		scope := id.Scope
		item := CanStartUUID(id.Prefix) && scope.Version == 0
		switch {
		case id.Kind == "ask" && item && (scope.IssueKey == "" || scope.Document == ""):
			asks = append(asks, id)
		case id.Kind == "comment" && item && (scope.IssueKey == "" || scope.Document == ""):
			comments = append(comments, id)
		case id.Kind == "message" && item && scope.IssueKey != "" && scope.Document == "":
			messages = append(messages, id)
		case id.Kind == "artifact" && item && scope.Document == "":
			documents = append(documents, id)
		case id.Kind == "block" && scope.Document != "" && scope.IssueKey == "" && scope.Version == 0:
			latest = append(latest, id)
		case id.Kind == "block" && scope.Document != "" && scope.IssueKey == "" && scope.Version > 0 && scope.Version <= math.MaxInt32:
			pinned = append(pinned, id)
		default:
			continue
		}
		order = append(order, id)
	}
	found := make(map[ShortID][]Candidate, len(order))
	viewer.Documents = false
	reads, origins := viewer.Projects, viewer.Origins
	for _, read := range []func() error{
		func() error { return itemShortIDCandidates(ctx, q, who, reads, "ask", asks, origins, found) },
		func() error { return itemShortIDCandidates(ctx, q, who, reads, "comment", comments, origins, found) },
		func() error { return artifactShortIDCandidates(ctx, q, who, reads, documents, origins, found) },
		func() error { return blockShortIDCandidates(ctx, q, who, reads, latest, false, found) },
		func() error { return blockShortIDCandidates(ctx, q, who, reads, pinned, true, found) },
	} {
		if err := read(); err != nil {
			return nil, nil, err
		}
	}
	messageRead, err := PrepareMessagePrefixes(ctx, q, who, viewer, messages)
	if err != nil {
		return nil, nil, err
	}
	messageMatches, err := messageRead.Resolve(ctx, viewer.Conversations)
	if err != nil {
		return nil, nil, err
	}
	for id, candidates := range messageMatches {
		found[id] = candidates
	}
	whole = make(map[ShortID]Candidate, len(order))
	var many *ErrPrefixAmbiguous
	for _, id := range order {
		candidate, err := choosePrefixCandidate(id.Kind, id.Prefix, found[id])
		switch {
		case err == nil:
			whole[id] = candidate
		case errors.As(err, &many):
			if ambiguous == nil {
				ambiguous = make(map[ShortID]bool)
			}
			ambiguous[id] = true
		}
	}
	return whole, ambiguous, nil
}

func itemShortIDCandidates(ctx context.Context, q store.Queryer, who *model.Actor, reads model.Viewer, kind string, ids []ShortID, origins text.Origins, found map[ShortID][]Candidate) error {
	if len(ids) == 0 {
		return nil
	}
	table, column := "asks", "question"
	if kind == "comment" {
		table, column = "comments", "body"
	}
	lows, highs, issues := shortIDRanges(ids)
	documents := make([]string, len(ids))
	for index, id := range ids {
		documents[index] = id.Scope.Document
	}
	args := queryArgs{values: []any{lows, highs, issues, documents}}
	rows, err := q.Query(ctx, `select p.n, item.id::text, item.issue_key, coalesce(issue.project_key, doc.project_key, ''), coalesce(doc.slug, ''), item.`+column+`,
		       item.edited_at, item.deleted_at, item.deleted_by
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) with ordinality as p (low, high, issue_key, document, n)
		cross join lateral (
			select item.id, item.issue_key, item.artifact_id, item.`+column+`, `+ItemKind(kind).postMarkColumns("item")+`
			from `+table+` item
			where item.id >= p.low::uuid and item.id <= p.high::uuid
			  and (p.issue_key = '' or item.issue_key = p.issue_key)
			  and (p.document = '' or item.artifact_id = (select id from artifacts where ref_key = p.document))`+
		args.andVisible(who, kind, `item.id::text`)+args.andReads(reads, func(bound string) string {
		return access.ItemOwnerClause(`item.issue_key`, `item.artifact_id`, bound)
	})+`
			order by item.id limit `+prefixLimit+`
		) item (id, issue_key, artifact_id, `+column+`, edited_at, deleted_at, deleted_by)
		left join issues issue on issue.key = item.issue_key
		left join artifacts doc on doc.id = item.artifact_id
		order by p.n, item.id`, args.values...)
	if err != nil {
		return fmt.Errorf("read the %ss that %d short ids name: %w", kind, len(ids), err)
	}
	defer rows.Close()
	for rows.Next() {
		var ordinal int64
		var id, project, slug, body string
		var issueKey *string
		var marks postMarks
		if err := rows.Scan(append([]any{&ordinal, &id, &issueKey, &project, &slug, &body}, marks.targets()...)...); err != nil {
			return fmt.Errorf("scan the %ss that %d short ids name: %w", kind, len(ids), err)
		}
		candidate, err := itemCandidate(kind, id, issueKey, project, slug, body, origins, marks)
		if err != nil {
			return err
		}
		short := ids[ordinal-1]
		found[short] = append(found[short], candidate)
	}
	return rows.Err()
}

// ErrMessagePrefixTooBroad means a message prefix could not be resolved within the read budget.
var ErrMessagePrefixTooBroad = errors.New("the prefix matches too many messages you cannot read in this lookup. Write more of the message ID")

const messagePrefixProbeLimit = 100

type messagePrefixMatch struct {
	candidate Candidate
	recipient conversationRecipient
}

// PreparedMessagePrefixes holds candidate and ownership evidence from one SQL statement.
type PreparedMessagePrefixes struct {
	matches       map[ShortID][]messagePrefixMatch
	overBudget    map[ShortID]bool
	recipients    recipientSet
	SessionDenied bool
}

// Candidate selects one message with the usual single-prefix ambiguity and absence errors.
func (p PreparedMessagePrefixes) Candidate(ctx context.Context, conversations Conversations, id ShortID) (Candidate, error) {
	found, err := p.Resolve(ctx, conversations)
	if err != nil {
		return Candidate{}, err
	}
	return choosePrefixCandidate(id.Kind, id.Prefix, found[id])
}

// PossibleIDs returns the messages that can still be the unique answer to id.
func (p PreparedMessagePrefixes) PossibleIDs(id ShortID) []string {
	if p.overBudget[id] {
		return nil
	}
	var definite string
	pending := make(map[string]int)
	for _, match := range p.matches[id] {
		if match.recipient.target != "" {
			pending[match.recipient.target]++
		} else if definite != "" {
			return nil
		} else {
			definite = match.candidate.ID
		}
	}
	if definite != "" {
		return []string{definite}
	}
	var possible []string
	for _, match := range p.matches[id] {
		if pending[match.recipient.target] == 1 {
			possible = append(possible, match.candidate.ID)
		}
	}
	return possible
}

// ReplacementTarget returns the root recipient that a selected message required the reader to replace.
func (p PreparedMessagePrefixes) ReplacementTarget(id ShortID, messageID string) string {
	for _, match := range p.matches[id] {
		if match.candidate.ID == messageID {
			return match.recipient.target
		}
	}
	return ""
}

// Resolve finishes candidate selection from captured rows and any successor replies.
func (p PreparedMessagePrefixes) Resolve(ctx context.Context, conversations Conversations) (map[ShortID][]Candidate, error) {
	if len(p.matches) == 0 && len(p.overBudget) == 0 {
		return nil, nil
	}
	read := prepared(p.recipients, func(allowed map[conversationRecipient]bool) map[ShortID][]Candidate {
		found := make(map[ShortID][]Candidate, len(p.matches))
		for id, matches := range p.matches {
			for _, match := range matches {
				if len(found[id]) == prefixCandidateLimit {
					break
				}
				if match.recipient.allowed(allowed) {
					found[id] = append(found[id], match.candidate)
				}
			}
		}
		return found
	})
	found := read.ResolveWithOwnership(ctx, conversations, !p.SessionDenied)
	for id := range p.overBudget {
		if len(found[id]) < prefixCandidateLimit {
			return nil, ErrMessagePrefixTooBroad
		}
	}
	return found, nil
}

// PrepareMessagePrefixes reads all requested message prefixes without resolving successors.
func PrepareMessagePrefixes(ctx context.Context, q store.Queryer, who *model.Actor, viewer Viewer, ids []ShortID) (PreparedMessagePrefixes, error) {
	seen := make(map[ShortID]bool, len(ids))
	var ordered []ShortID
	var lows, highs, issues []string
	for _, id := range ids {
		if low, high, ok := uuidRange(id.Prefix); ok && id.Kind == "message" && !seen[id] && id.Scope.Version == 0 && id.Scope.Document == "" {
			seen[id] = true
			ordered = append(ordered, id)
			lows, highs, issues = append(lows, low), append(highs, high), append(issues, id.Scope.IssueKey)
		}
	}
	if len(ordered) == 0 {
		return PreparedMessagePrefixes{}, nil
	}
	args := queryArgs{values: []any{lows, highs, issues}}
	documents := ""
	if viewer.Documents {
		documents = `, ` + ScopeColumn("message", "c.id", args.reader(who))
	}
	scoped := ""
	if issues[0] != "" {
		scoped = ` and m.issue_key = p.issue_key`
	}
	visible := args.andVisible(who, "message", `m.id::text`) + args.andReads(viewer.Projects, func(bound string) string {
		return access.MessageClause("m", bound)
	})
	conversations := viewer.Conversations
	restricted := !conversations.Every
	checkSuccessors := restricted && conversations.Session != "" && conversations.Replaced != nil
	fromPrefix := `unpack as (
			select p.* from unnest($1::text[], $2::text[], $3::text[]) with ordinality as p (low, high, issue_key, n)
		)`
	messageRange := func(relation, low, operator, limit string) string {
		return `select p.n, m.*
			from ` + relation + ` p
			cross join lateral (
				select m.id, m.issue_key, m.body, m.target, m.in_reply_to, m.author, ` + ItemMessage.postMarkColumns("m") + `
				from messages m
				where m.id ` + operator + ` ` + low + ` and m.id <= p.high::uuid` + scoped + visible + `
				order by m.id` + limit + `
			) m (id, issue_key, body, target, in_reply_to, author, edited_at, deleted_at, deleted_by)`
	}
	candidates := messageRange("unpack", `p.low::uuid`, `>=`, ` limit `+prefixLimit)
	candidateBudget, budgetJoin := "false", ""
	if restricted {
		fromPrefix += `, first_candidates as materialized (` + candidates + `),
			more_candidates as (
				select p.n, p.high, p.issue_key, boundary.last
				from unpack p
				join (
					select n, (array_agg(id order by id desc))[1] as last
					from first_candidates
					group by n having count(*) = ` + prefixLimit + `
						and not bool_and(issue_key is not null and in_reply_to is null)
				) boundary on boundary.n = p.n
			)`
		rest := messageRange("more_candidates", `p.last`, `>`, ` limit `+strconv.Itoa(messagePrefixProbeLimit+1-prefixCandidateLimit))
		candidates = `select * from first_candidates union all ` + rest
	}

	threads, columns, selected := "", `, null::text, null::text, false`, "candidates"
	ownerDenied := "false"
	if restricted {
		budgetJoin = ` left join over_budget b on b.n = p.n`
		candidateBudget = `b.n is not null`
		session := ""
		if conversations.Session != "" {
			session = args.param(conversations.Session)
			if conversations.SessionOwner != "" {
				owner := args.param(conversations.SessionOwner)
				threads = `, prefix_session_owner as materialized (
					select ` + access.SessionOfAnotherPersonSQL(session, owner) + ` as denied
				)`
				ownerDenied = `(select denied from prefix_session_owner)`
			}
		}
		walk, evidence := conversationSQL(
			`select distinct id, issue_key, target, in_reply_to, author from candidates`, "c.id", session, ownerDenied)
		threads += `, ` + walk + `, over_budget as (
				select n from candidates group by n having count(*) > ` + strconv.Itoa(messagePrefixProbeLimit) + `
			), with_roots (
				n, id, issue_key, body, target, in_reply_to, author, edited_at, deleted_at, deleted_by, root_issue, root_target, did_reply
			) as (select c.*` + evidence + ` from candidates c)`
		columns = `, c.root_issue, c.root_target, coalesce(c.did_reply, false)`
		filter := `root_issue is not null`
		if session != "" {
			direct := `did_reply or root_target = ('session:' || ` + session + `)`
			if checkSuccessors {
				direct += ` or root_target <> ''`
			}
			filter += ` or (not (` + ownerDenied + `) and (` + direct + `))`
		}
		if checkSuccessors {
			threads += `, admitted as (select * from with_roots where ` + filter + `)`
		} else {
			threads += `, ranked as (
					select *, row_number() over (partition by n order by id) as rank
					from with_roots where ` + filter + `
				), admitted as (select * from ranked where rank <= ` + prefixLimit + `)`
		}
		selected = "admitted"
	}
	rows, err := q.Query(ctx, `with recursive `+fromPrefix+`, candidates as (`+candidates+`)`+threads+`
		select p.n, coalesce(c.id::text, ''), c.issue_key, coalesce(i.project_key, ''), coalesce(c.body, ''),
		       c.edited_at, c.deleted_at, c.deleted_by`+columns+`, `+ownerDenied+`, `+candidateBudget+documents+`
		from unpack p left join `+selected+` c on c.n = p.n`+budgetJoin+`
		left join issues i on i.key = c.issue_key
		order by p.n, c.id`, args.values...)
	if err != nil {
		return PreparedMessagePrefixes{}, fmt.Errorf("read the messages that %d short ids name: %w", len(ordered), err)
	}
	defer rows.Close()
	result := PreparedMessagePrefixes{
		matches:    make(map[ShortID][]messagePrefixMatch, len(ordered)),
		overBudget: make(map[ShortID]bool),
	}
	conversations.CheckSession = nil
	for rows.Next() {
		var ordinal int64
		var id, project, body string
		var issueKey, named, rootIssue, rootTarget *string
		var replied, budgetExceeded bool
		var marks postMarks
		fields := append(append([]any{&ordinal, &id, &issueKey, &project, &body}, marks.targets()...),
			&rootIssue, &rootTarget, &replied, &result.SessionDenied, &budgetExceeded)
		if viewer.Documents {
			fields = append(fields, &named)
		}
		if err := rows.Scan(fields...); err != nil {
			return PreparedMessagePrefixes{}, fmt.Errorf("scan the messages that %d short ids name: %w", len(ordered), err)
		}
		short := ordered[ordinal-1]
		if budgetExceeded {
			result.overBudget[short] = true
		}
		if id == "" {
			continue
		}
		recipient, reads := conversations.rootAdmission(rootIssue, rootTarget, replied)
		if !reads {
			continue
		}
		candidate, err := itemCandidate("message", id, issueKey, project, "", body, viewer.Origins, marks)
		if err != nil {
			return PreparedMessagePrefixes{}, err
		}
		result.recipients.add(recipient)
		if viewer.Documents {
			candidate.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(named))
		}
		result.matches[short] = append(result.matches[short], messagePrefixMatch{candidate, recipient})
	}
	if err := rows.Err(); err != nil {
		return PreparedMessagePrefixes{}, err
	}
	return result, nil
}

func artifactShortIDCandidates(ctx context.Context, q store.Queryer, who *model.Actor, reads model.Viewer, ids []ShortID, origins text.Origins, found map[ShortID][]Candidate) error {
	if len(ids) == 0 {
		return nil
	}
	lows, highs, issues := shortIDRanges(ids)
	args := queryArgs{values: []any{lows, highs, issues}}
	rows, err := q.Query(ctx, `select p.n, `+documentColumns("a")+`, a.name
		from unnest($1::text[], $2::text[], $3::text[]) with ordinality as p (low, high, issue_key, n)
		cross join lateral (
			select a.id
			from artifacts a
			where a.id >= p.low::uuid and a.id <= p.high::uuid and (p.issue_key = '' or a.issue_key = p.issue_key)`+
		args.andVisible(who, "artifact", `a.ref_key`)+args.andReads(reads, func(bound string) string { return access.DocumentClause("a", bound) })+`
			order by a.id limit `+prefixLimit+`
		) hit
		join artifacts a on a.id = hit.id
		order by p.n, a.id`, args.values...)
	if err != nil {
		return fmt.Errorf("read the documents that %d short ids name: %w", len(ids), err)
	}
	defer rows.Close()
	for rows.Next() {
		var ordinal int64
		var document documentParent
		var name string
		if err := rows.Scan(append(append([]any{&ordinal}, document.targets()...), &name)...); err != nil {
			return fmt.Errorf("scan the documents that %d short ids name: %w", len(ids), err)
		}
		short := ids[ordinal-1]
		found[short] = append(found[short], artifactCandidate(document, name, origins))
	}
	return rows.Err()
}

func blockShortIDCandidates(ctx context.Context, q store.Queryer, who *model.Actor, reads model.Viewer, ids []ShortID, pinned bool, found map[ShortID][]Candidate) error {
	if len(ids) == 0 {
		return nil
	}
	documents, prefixes := make([]string, len(ids)), make([]string, len(ids))
	for index, id := range ids {
		documents[index], prefixes[index] = id.Scope.Document, strings.ToLower(id.Prefix)
	}
	args := queryArgs{values: []any{documents, prefixes}}
	var query string
	if !pinned {
		query = `select p.n, d.block_id, ` + documentColumns("a") + `
		from unnest($1::text[], $2::text[]) with ordinality as p (document, prefix, n)
		join artifacts a on a.ref_key = p.document
		cross join lateral (
			select d.block_id
			from document_blocks d
			where d.artifact_id = a.id and starts_with(lower(d.block_id), p.prefix)` +
			args.andVisible(who, "block", `d.node_id`) + args.andReads(reads, func(bound string) string { return access.DocumentClause("a", bound) }) + `
			order by d.block_id limit ` + prefixLimit + `
		) d
		order by p.n, d.block_id`
	} else {
		pins := make([]int64, len(ids))
		for index, id := range ids {
			pins[index] = int64(id.Scope.Version)
		}
		args.values = append(args.values, pins)
		visible := args.andVisible(who, "block", `a.ref_key || '#' || newest.block_id`) + args.andReads(reads, func(bound string) string { return access.DocumentClause("a", bound) })
		query = `select p.n, t.block_id, ` + documentColumns("a") + `
			from unnest($1::text[], $2::text[], $3::bigint[]) with ordinality as p (document, prefix, pin, n)
			join artifacts a on a.ref_key = p.document
			` + blocksAtVersionLateral("p.pin", "p.prefix", visible) + `
			where exists (select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = p.pin)
			order by p.n, t.block_id`
	}
	rows, err := q.Query(ctx, query, args.values...)
	if err != nil {
		return fmt.Errorf("read the blocks that %d short ids name: %w", len(ids), err)
	}
	defer rows.Close()
	for rows.Next() {
		var ordinal int64
		var blockID string
		var document documentParent
		if err := rows.Scan(append([]any{&ordinal, &blockID}, document.targets()...)...); err != nil {
			return fmt.Errorf("scan the blocks that %d short ids name: %w", len(ids), err)
		}
		short := ids[ordinal-1]
		found[short] = append(found[short], blockNamed(blockID, document))
	}
	return rows.Err()
}

func shortIDRanges(ids []ShortID) (lows, highs, issues []string) {
	lows, highs, issues = make([]string, len(ids)), make([]string, len(ids)), make([]string, len(ids))
	for index, id := range ids {
		lows[index], highs[index], _ = uuidRange(id.Prefix)
		issues[index] = id.Scope.IssueKey
	}
	return lows, highs, issues
}
