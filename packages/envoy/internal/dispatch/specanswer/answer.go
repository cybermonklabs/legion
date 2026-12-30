// Package specanswer is the answer of an issue's requirements read, GET
// /api/v2/issues/{key}/requirements: the issue's requirement nodes in the spec query's order,
// each with its parent's address, kind, author and words, the decisions whose shaped names it and
// its checks, with the issue's spec revision and the digest of its settled nodes (ReadAnswer); and
// the snapshots of that answer that an approval request or a review records, each stored once and
// never changed (TakeSnapshot, ReadSnapshot).
package specanswer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AnswerVersion is the version of Answer's shape that a snapshot stores beside the answer.
const AnswerVersion = 1

// Answer is an issue's requirements read. Revision is the issue's spec revision, 0 where no
// requirement or check was written on it; Digest is the digest of the canonical record of its
// settled nodes (specquery.Record) under Definition. Checks holds the checks that serve none of
// Requirements, which the store's rules leave empty.
type Answer struct {
	Issue        string        `json:"issue"`
	Revision     int64         `json:"revision"`
	Digest       string        `json:"digest"`
	Definition   string        `json:"definition"`
	Requirements []Requirement `json:"requirements" nullable:"false"`
	Checks       []Check       `json:"checks" nullable:"false"`
}

// Requirement is one requirement node of the answer, settled or proposed. Decisions are the
// addresses of the nodes whose shaped names it now, in address order.
type Requirement struct {
	Address   string            `json:"address"`
	State     string            `json:"state" enum:"proposed,settled"`
	Text      string            `json:"text"`
	Rank      string            `json:"rank"`
	Values    []specquery.Value `json:"values" nullable:"false"`
	Parent    Parent            `json:"parent"`
	Decisions []string          `json:"decisions" nullable:"false"`
	Checks    []Check           `json:"checks" nullable:"false"`
}

// Parent is the node a requirement stands under: its address and kind, its author as the store
// records it, and its words: a comment's or a message's body, an ask's question, a constraint's
// standing text, or a requirement's text.
type Parent struct {
	Address string       `json:"address"`
	Kind    string       `json:"kind"`
	Author  *model.Actor `json:"author"`
	Words   string       `json:"words"`
}

// Check is one check node of the answer, under the first requirement it serves. Serves holds the
// addresses of the requirements it serves. Result is its newest result, null while no result is
// recorded against a check node: a result names a block of a document today.
type Check struct {
	Address string            `json:"address"`
	State   string            `json:"state" enum:"proposed,settled"`
	Text    string            `json:"text"`
	Values  []specquery.Value `json:"values" nullable:"false"`
	Serves  []string          `json:"serves" nullable:"false"`
	Result  json.RawMessage   `json:"result"`
}

func address(kind, id string) string { return refs.StoreRef(kind, id) }

var parentsSQL = `
	select p.kind, p.id,
		coalesce(case p.kind
			when 'comment' then (select c.body from comments c where c.id = ` + store.CastableUUID(`p.id`) + `)
			when 'message' then (select m.body from messages m where m.id = ` + store.CastableUUID(`p.id`) + `)
			when 'ask' then (select a.question from asks a where a.id = ` + store.CastableUUID(`p.id`) + `)
			when 'constraint' then (select ` + refs.StandingTextSQL("n", "'{}'") + ` from graph_nodes n where n.kind = p.kind and n.id = p.id)
			else (select case when v.asserted then v.to_id end from graph_tuples v
				where v.from_kind = p.kind and v.from_id = p.id and v.kind = 'text' and v.to_kind = 'value'
				order by v.seq desc limit 1)
		end, ''),
		case p.kind
			when 'comment' then (select c.author from comments c where c.id = ` + store.CastableUUID(`p.id`) + `)
			when 'message' then (select m.author from messages m where m.id = ` + store.CastableUUID(`p.id`) + `)
			when 'ask' then (select a.author from asks a where a.id = ` + store.CastableUUID(`p.id`) + `)
			else (select n.made_by from graph_nodes n where n.kind = p.kind and n.id = p.id)
		end
	from unnest($1::text[], $2::text[]) as p(kind, id)`

const decisionsSQL = `
	select s.to_id, s.from_kind, s.from_id
	from unnest($1::text[]) as r(id)
	cross join lateral (
		select distinct on (t.from_kind, t.from_id) t.to_id, t.from_kind, t.from_id, t.asserted
		from graph_tuples t
		where t.to_kind = 'requirement' and t.to_id = r.id and t.kind = '` + refs.TupleShaped + `'
		order by t.from_kind, t.from_id, t.seq desc
	) s
	where s.asserted`

type key struct{ kind, id string }

// ReadAnswer reads the issue's requirements read through q. Every statement it makes must read
// one moment of the store: a transaction at REPEATABLE READ, or one that holds the issue's head
// for share (TakeSnapshot).
func ReadAnswer(ctx context.Context, q store.Queryer, issue string) (Answer, specquery.Query, error) {
	head, _, err := specquery.ReadHead(ctx, q, issue)
	if err != nil {
		return Answer{}, specquery.Query{}, err
	}
	query, err := specquery.Read(ctx, q, issue)
	if err != nil {
		return Answer{}, specquery.Query{}, err
	}
	answer := Answer{
		Issue: issue, Revision: head.Revision, Digest: specquery.Digest(specquery.Record(query)), Definition: specquery.Definition,
		Requirements: make([]Requirement, 0, len(query.Requirements)), Checks: []Check{},
	}
	parents, err := readParents(ctx, q, query.Requirements)
	if err != nil {
		return Answer{}, specquery.Query{}, err
	}
	decisions, err := readDecisions(ctx, q, query.Requirements)
	if err != nil {
		return Answer{}, specquery.Query{}, err
	}
	placed := map[string]int{}
	for _, node := range query.Requirements {
		placed[node.ID] = len(answer.Requirements)
		parent := parents[key{node.ParentKind, node.ParentID}]
		parent.Address, parent.Kind = address(node.ParentKind, node.ParentID), node.ParentKind
		answer.Requirements = append(answer.Requirements, Requirement{
			Address: address(node.Kind, node.ID), State: node.State, Text: node.Text, Rank: node.Rank,
			Values: values(node), Parent: parent, Decisions: orEmpty(decisions[node.ID]), Checks: []Check{},
		})
	}
	for _, node := range query.Checks {
		check := Check{Address: address(node.Kind, node.ID), State: node.State, Text: node.Text, Values: values(node), Serves: []string{}}
		first := -1
		for _, served := range node.Serves() {
			check.Serves = append(check.Serves, address("requirement", served))
			if at, found := placed[served]; found && first < 0 {
				first = at
			}
		}
		if first < 0 {
			answer.Checks = append(answer.Checks, check)
			continue
		}
		answer.Requirements[first].Checks = append(answer.Requirements[first].Checks, check)
	}
	return answer, query, nil
}

func values(node specquery.Node) []specquery.Value {
	if node.Values == nil {
		return []specquery.Value{}
	}
	return node.Values
}

func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func readParents(ctx context.Context, q store.Queryer, requirements []specquery.Node) (map[key]Parent, error) {
	kinds, ids := make([]string, 0, len(requirements)), make([]string, 0, len(requirements))
	for _, node := range requirements {
		kinds, ids = append(kinds, node.ParentKind), append(ids, node.ParentID)
	}
	parents := map[key]Parent{}
	rows, err := q.Query(ctx, parentsSQL, kinds, ids)
	if err != nil {
		return nil, fmt.Errorf("read the parents of the requirements: %w", err)
	}
	var kind, id, words string
	var author []byte
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id, &words, &author}, func() error {
		parent := Parent{Words: words}
		if len(author) > 0 {
			var actor model.Actor
			if err := json.Unmarshal(author, &actor); err != nil {
				return fmt.Errorf("read the author of %s/%s: %w", kind, id, err)
			}
			parent.Author = &actor
		}
		parents[key{kind, id}] = parent
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the parents of the requirements: %w", err)
	}
	return parents, nil
}

func readDecisions(ctx context.Context, q store.Queryer, requirements []specquery.Node) (map[string][]string, error) {
	ids := make([]string, 0, len(requirements))
	for _, node := range requirements {
		ids = append(ids, node.ID)
	}
	rows, err := q.Query(ctx, decisionsSQL, ids)
	if err != nil {
		return nil, fmt.Errorf("read the decisions that shaped the requirements: %w", err)
	}
	decisions := map[string][]string{}
	var requirement, kind, id string
	if _, err := pgx.ForEachRow(rows, []any{&requirement, &kind, &id}, func() error {
		decisions[requirement] = append(decisions[requirement], address(kind, id))
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the decisions that shaped the requirements: %w", err)
	}
	return decisions, nil
}

// Snapshot is a stored snapshot of an issue's requirements read: its revision, the digest of the
// canonical record of its settled nodes, that record's definition and bytes, and the answer as it
// stood, in AnswerVersion's shape, as stored and never changed.
type Snapshot struct {
	Issue         string
	Revision      int64
	Digest        string
	Definition    string
	Record        []byte
	Answer        json.RawMessage
	AnswerVersion int
	TakenAt       time.Time
}

// TakeSnapshot stores, in tx, the snapshot of the issue's requirements read at its head's
// revision where none of that revision is stored, and answers the stored one, and false where the
// issue has no head. It holds the head for share to the end of tx before it reads, so no write
// of the issue's query commits between its read of the revision and its read of the answer.
func TakeSnapshot(ctx context.Context, tx pgx.Tx, issue string) (Snapshot, bool, error) {
	tag, err := store.ExecLockWaitTag(ctx, tx, `select from spec_query_heads where issue_key = $1 for share`, issue)
	if err != nil {
		return Snapshot{}, false, fmt.Errorf("hold the spec query head of %s: %w", issue, err)
	}
	if tag.RowsAffected() == 0 {
		return Snapshot{}, false, nil
	}
	answer, query, err := ReadAnswer(ctx, tx, issue)
	if err != nil {
		return Snapshot{}, false, err
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		return Snapshot{}, false, fmt.Errorf("encode the requirements read of %s: %w", issue, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into spec_query_snapshots (issue_key, revision, digest, definition, record, answer, answer_version, taken_at)
		values ($1, $2, $3, $4, $5, $6, $7, now())
		on conflict (issue_key, revision) do nothing`,
		issue, answer.Revision, answer.Digest, answer.Definition, specquery.Record(query), encoded, AnswerVersion); err != nil {
		return Snapshot{}, false, fmt.Errorf("store the snapshot of %s at revision %d: %w", issue, answer.Revision, err)
	}
	stored, found, err := ReadSnapshot(ctx, tx, issue, answer.Revision)
	if err == nil && !found {
		err = fmt.Errorf("the snapshot of %s at revision %d is not stored after its write", issue, answer.Revision)
	}
	return stored, found, err
}

// ReadSnapshot reads the issue's stored snapshot of revision through q, and false where none is
// stored.
func ReadSnapshot(ctx context.Context, q store.Queryer, issue string, revision int64) (Snapshot, bool, error) {
	snapshot := Snapshot{Issue: issue, Revision: revision}
	err := q.QueryRow(ctx, `
		select digest, definition, record, answer, answer_version, taken_at
		from spec_query_snapshots where issue_key = $1 and revision = $2`, issue, revision).
		Scan(&snapshot.Digest, &snapshot.Definition, &snapshot.Record, &snapshot.Answer, &snapshot.AnswerVersion, &snapshot.TakenAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Snapshot{}, false, nil
	case err != nil:
		return Snapshot{}, false, fmt.Errorf("read the snapshot of %s at revision %d: %w", issue, revision, err)
	}
	snapshot.TakenAt = snapshot.TakenAt.UTC()
	return snapshot, true, nil
}
