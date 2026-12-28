package refs

import (
	"context"
	"errors"
	"fmt"
	"math"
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
		case id.Kind == "ask" && item && scope.owners() <= 1 && scope.Role == "":
			asks = append(asks, id)
		case id.Kind == "comment" && item && scope.owners() <= 1 && scope.Role == "":
			comments = append(comments, id)
		case id.Kind == "message" && item && scope.owners() == 1 && scope.Document == "":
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
	reads, origins := viewer.Projects, viewer.Origins
	for _, read := range []func() error{
		func() error { return itemShortIDCandidates(ctx, q, who, reads, "ask", asks, origins, found) },
		func() error { return itemShortIDCandidates(ctx, q, who, reads, "comment", comments, origins, found) },
		func() error { return messageShortIDCandidates(ctx, q, who, reads, messages, origins, found) },
		func() error { return artifactShortIDCandidates(ctx, q, who, reads, documents, origins, found) },
		func() error { return blockShortIDCandidates(ctx, q, who, reads, latest, false, origins, found) },
		func() error { return blockShortIDCandidates(ctx, q, who, reads, pinned, true, origins, found) },
	} {
		if err := read(); err != nil {
			return nil, nil, err
		}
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
	documents, sessions := make([]string, len(ids)), make([]string, len(ids))
	for index, id := range ids {
		documents[index], sessions[index] = id.Scope.Document, id.Scope.Session
	}
	args := queryArgs{values: []any{lows, highs, issues, documents, sessions}}
	rows, err := q.Query(ctx, `select p.n, item.id::text, item.issue_key, coalesce(issue.project_key, doc.project_key, ''), coalesce(doc.slug, ''), coalesce(doc.session_id, ''), item.`+column+`,
		       item.edited_at, item.deleted_at, item.deleted_by
		from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[]) with ordinality as p (low, high, issue_key, document, session, n)
		cross join lateral (
			select item.id, item.issue_key, item.artifact_id, item.`+column+`, `+ItemKind(kind).postMarkColumns("item")+`
			from `+table+` item
			where item.id >= p.low::uuid and item.id <= p.high::uuid
			  and (p.issue_key = '' or item.issue_key = p.issue_key)
			  and (p.document = '' or item.artifact_id = (select id from artifacts where ref_key = p.document))
			  and (p.session = '' or item.artifact_id in (select id from artifacts where session_id = p.session))`+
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
		var id, project, slug, session, body string
		var issueKey *string
		var marks postMarks
		if err := rows.Scan(append([]any{&ordinal, &id, &issueKey, &project, &slug, &session, &body}, marks.targets()...)...); err != nil {
			return fmt.Errorf("scan the %ss that %d short ids name: %w", kind, len(ids), err)
		}
		candidate, err := itemCandidate(kind, id, issueKey, project, slug, session, "", body, origins, marks)
		if err != nil {
			return err
		}
		short := ids[ordinal-1]
		found[short] = append(found[short], candidate)
	}
	return rows.Err()
}

func messageShortIDCandidates(ctx context.Context, q store.Queryer, who *model.Actor, reads model.Viewer, ids []ShortID, origins text.Origins, found map[ShortID][]Candidate) error {
	if len(ids) == 0 {
		return nil
	}
	lows, highs, issues := shortIDRanges(ids)
	targets := make([]string, len(ids))
	for index, id := range ids {
		switch {
		case id.Scope.Session != "":
			targets[index] = "session:" + id.Scope.Session
		case id.Scope.Role != "":
			targets[index] = "role:" + id.Scope.Role
		}
	}
	args := queryArgs{values: []any{lows, highs, issues, targets}}
	rows, err := q.Query(ctx, `select p.n, m.id::text, m.issue_key, m.target, coalesce(i.project_key, ''), m.body,
		       m.edited_at, m.deleted_at, m.deleted_by
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) with ordinality as p (low, high, issue_key, target, n)
		cross join lateral (
			select m.id, m.issue_key, m.target, m.body, `+ItemMessage.postMarkColumns("m")+`
			from messages m
			where m.id >= p.low::uuid and m.id <= p.high::uuid
			  and (m.issue_key = p.issue_key or p.issue_key = '' and m.issue_key is null and m.target = p.target)`+
		args.andVisible(who, "message", `m.id::text`)+args.andReads(reads, func(bound string) string { return access.MessageClause("m", bound) })+`
			order by m.id limit `+prefixLimit+`
		) m (id, issue_key, target, body, edited_at, deleted_at, deleted_by)
		left join issues i on i.key = m.issue_key
		order by p.n, m.id`, args.values...)
	if err != nil {
		return fmt.Errorf("read the messages that %d short ids name: %w", len(ids), err)
	}
	defer rows.Close()
	for rows.Next() {
		var ordinal int64
		var id, project, body string
		var issueKey, target *string
		var marks postMarks
		if err := rows.Scan(append([]any{&ordinal, &id, &issueKey, &target, &project, &body}, marks.targets()...)...); err != nil {
			return fmt.Errorf("scan the messages that %d short ids name: %w", len(ids), err)
		}
		session, role := DirectOwner(issueKey, target)
		candidate, err := itemCandidate("message", id, issueKey, project, "", session, role, body, origins, marks)
		if err != nil {
			return err
		}
		short := ids[ordinal-1]
		found[short] = append(found[short], candidate)
	}
	return rows.Err()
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

func blockShortIDCandidates(ctx context.Context, q store.Queryer, who *model.Actor, reads model.Viewer, ids []ShortID, pinned bool, origins text.Origins, found map[ShortID][]Candidate) error {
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
		query = `select p.n, d.block_id, d.excerpt, ` + documentColumns("a") + `
		from unnest($1::text[], $2::text[]) with ordinality as p (document, prefix, n)
		join artifacts a on a.ref_key = p.document
		cross join lateral (
			select d.block_id, d.excerpt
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
		query = `select p.n, t.block_id, t.text, ` + documentColumns("a") + `
			from unnest($1::text[], $2::text[], $3::bigint[]) with ordinality as p (document, prefix, pin, n)
			join artifacts a on a.ref_key = p.document
			cross join lateral (
				select t.block_id, t.text
				from (
					select distinct on (b.block_id) b.block_id, b.text
					from document_block_texts b
					where b.artifact_id = a.id and b.version <= p.pin and starts_with(lower(b.block_id), p.prefix)
					order by b.block_id, b.version desc
				) t
				where t.text is not null` +
			args.andVisible(who, "block", `a.ref_key || '#' || t.block_id`) + args.andReads(reads, func(bound string) string { return access.DocumentClause("a", bound) }) + `
				order by t.block_id limit ` + prefixLimit + `
			) t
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
		var blockID, body string
		var document documentParent
		if err := rows.Scan(append([]any{&ordinal, &blockID, &body}, document.targets()...)...); err != nil {
			return fmt.Errorf("scan the blocks that %d short ids name: %w", len(ids), err)
		}
		short := ids[ordinal-1]
		found[short] = append(found[short], blockCandidate(blockID, body, document, origins))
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
