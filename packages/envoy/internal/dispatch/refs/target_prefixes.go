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
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type ShortID struct {
	Kind   string
	Scope  Scope
	Prefix string
}

func ResolvePrefixes(ctx context.Context, q store.Queryer, who *model.Actor, reads model.Viewer, ids []ShortID) (whole map[ShortID]string, ambiguous map[ShortID]bool, err error) {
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
	for _, read := range []func() error{
		func() error { return itemShortIDCandidates(ctx, q, who, reads, "ask", asks, found) },
		func() error { return itemShortIDCandidates(ctx, q, who, reads, "comment", comments, found) },
		func() error { return messageShortIDCandidates(ctx, q, who, reads, messages, found) },
		func() error { return artifactShortIDCandidates(ctx, q, who, reads, documents, found) },
		func() error { return blockShortIDCandidates(ctx, q, who, reads, latest, false, found) },
		func() error { return blockShortIDCandidates(ctx, q, who, reads, pinned, true, found) },
	} {
		if err := read(); err != nil {
			return nil, nil, err
		}
	}
	whole = make(map[ShortID]string, len(order))
	var many *ErrPrefixAmbiguous
	for _, id := range order {
		candidate, err := choosePrefixCandidate(id.Kind, id.Prefix, found[id])
		switch {
		case err == nil:
			whole[id] = candidate.ID
		case errors.As(err, &many):
			if ambiguous == nil {
				ambiguous = make(map[ShortID]bool)
			}
			ambiguous[id] = true
		}
	}
	return whole, ambiguous, nil
}

func itemShortIDCandidates(ctx context.Context, q store.Queryer, who *model.Actor, reads model.Viewer, kind string, ids []ShortID, found map[ShortID][]Candidate) error {
	if len(ids) == 0 {
		return nil
	}
	table := "asks"
	if kind == "comment" {
		table = "comments"
	}
	lows, highs, issues := shortIDRanges(ids)
	documents := make([]string, len(ids))
	for index, id := range ids {
		documents[index] = id.Scope.Document
	}
	args := queryArgs{values: []any{lows, highs, issues, documents}}
	return readShortIDs(ctx, q, kind+"s", ids, found, `select p.n, item.id::text
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) with ordinality as p (low, high, issue_key, document, n)
		cross join lateral (
			select item.id
			from `+table+` item
			where item.id >= p.low::uuid and item.id <= p.high::uuid
			  and (p.issue_key = '' or item.issue_key = p.issue_key)
			  and (item.issue_key is null or exists (select 1 from issues issue where issue.key = item.issue_key))
			  and (p.document = '' or item.artifact_id = (select id from artifacts where ref_key = p.document))`+
		args.andVisible(who, kind, `item.id::text`)+args.andReads(reads, func(bound string) string {
		return access.ItemOwnerClause(`item.issue_key`, `item.artifact_id`, bound)
	})+`
			order by item.id limit `+prefixLimit+`
		) item
		order by p.n, item.id`, args.values)
}

func messageShortIDCandidates(ctx context.Context, q store.Queryer, who *model.Actor, reads model.Viewer, ids []ShortID, found map[ShortID][]Candidate) error {
	if len(ids) == 0 {
		return nil
	}
	lows, highs, issues := shortIDRanges(ids)
	args := queryArgs{values: []any{lows, highs, issues}}
	return readShortIDs(ctx, q, "messages", ids, found, `select p.n, m.id::text
		from unnest($1::text[], $2::text[], $3::text[]) with ordinality as p (low, high, issue_key, n)
		cross join lateral (
			select m.id
			from messages m
			where m.id >= p.low::uuid and m.id <= p.high::uuid and m.issue_key = p.issue_key
			  and exists (select 1 from issues i where i.key = m.issue_key)`+
		args.andVisible(who, "message", `m.id::text`)+args.andReads(reads, func(bound string) string { return access.MessageClause("m", bound) })+`
			order by m.id limit `+prefixLimit+`
		) m
		order by p.n, m.id`, args.values)
}

func artifactShortIDCandidates(ctx context.Context, q store.Queryer, who *model.Actor, reads model.Viewer, ids []ShortID, found map[ShortID][]Candidate) error {
	if len(ids) == 0 {
		return nil
	}
	lows, highs, issues := shortIDRanges(ids)
	args := queryArgs{values: []any{lows, highs, issues}}
	return readShortIDs(ctx, q, "documents", ids, found, `select p.n, a.id::text
		from unnest($1::text[], $2::text[], $3::text[]) with ordinality as p (low, high, issue_key, n)
		cross join lateral (
			select a.id
			from artifacts a
			where a.id >= p.low::uuid and a.id <= p.high::uuid and (p.issue_key = '' or a.issue_key = p.issue_key)`+
		args.andVisible(who, "artifact", `a.ref_key`)+args.andReads(reads, func(bound string) string { return access.DocumentClause("a", bound) })+`
			order by a.id limit `+prefixLimit+`
		) a
		order by p.n, a.id`, args.values)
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
		query = `select p.n, d.block_id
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
		query = `select p.n, t.block_id
			from unnest($1::text[], $2::text[], $3::bigint[]) with ordinality as p (document, prefix, pin, n)
			join artifacts a on a.ref_key = p.document
			` + blocksAtVersionLateral("p.pin", "p.prefix", visible) + `
			where exists (select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = p.pin)
			order by p.n, t.block_id`
	}
	return readShortIDs(ctx, q, "blocks", ids, found, query, args.values)
}

func readShortIDs(ctx context.Context, q store.Queryer, named string, ids []ShortID, found map[ShortID][]Candidate, query string, args []any) error {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read the %s that %d short ids name: %w", named, len(ids), err)
	}
	defer rows.Close()
	for rows.Next() {
		var ordinal int64
		var id string
		if err := rows.Scan(&ordinal, &id); err != nil {
			return fmt.Errorf("scan the %s that %d short ids name: %w", named, len(ids), err)
		}
		short := ids[ordinal-1]
		found[short] = append(found[short], Candidate{ID: id})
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
