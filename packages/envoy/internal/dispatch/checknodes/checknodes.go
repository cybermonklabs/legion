// Package checknodes reads the check nodes of issues' conversation trees as a result is recorded
// against one, as the results reads list them and as the coverage read counts them: each node in
// its accepted version (Read, OfIssue, ServingCounts), the blocks of documents whose moved_to chain
// reaches it (Node.MovedFrom), and which SQL names the results that count for it (ResultsSQL). It
// is the one reader of these, so the result write, the checks read, the tree read and the coverage
// read agree on what a check node's accepted version and results are.
package checknodes

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const addressPrefix = "dispatch://" + graphstore.KindCheck + "/"

var address = regexp.MustCompile(`(?i)^dispatch://check/([0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12})$`)

// Address is a check node's address, the name a result gives it and the checks read lists it by.
func Address(id string) string { return addressPrefix + id }

// ParseAddress reads the id of the check node value names, dispatch://check/<uuid> in any case, in
// its stored lower case; false where value is no such address.
func ParseAddress(value string) (string, bool) {
	match := address.FindStringSubmatch(strings.TrimSpace(value))
	if match == nil {
		return "", false
	}
	return strings.ToLower(match[1]), true
}

// NamesNode reports whether value is written as a check node's address, well formed or not: a
// value a block id never is.
func NamesNode(value string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), addressPrefix)
}

// MovedBlock is a block of a document whose moved_to chain reaches a node, and which no document
// holds now: its graph address (<ref_key>#<block id>), its document and block, and the issue and
// slug its canonical reference names.
type MovedBlock struct {
	Address, ArtifactID, BlockID, IssueKey, Slug string
}

// Node is a check node in its accepted version (Accepted): its state, issue and project, whether a
// person settled that version (it is settled, or a change of it waits after a settle), the revision
// of that version (the seq of the last tuple from the node it holds), its text, its fields, the ids
// of the requirements it serves, when it was made, and the blocks moved to it.
type Node struct {
	ID, Issue, Project, State string
	Settled                   bool
	Revision                  int64
	Text                      string
	Fields                    map[string]string
	Serves                    []string
	MadeAt                    time.Time
	MovedFrom                 []MovedBlock
}

// Address is the node's address.
func (n Node) Address() string { return Address(n.ID) }

// wordsLeftOut are the values of a check node that are not its words: the store's own values and
// its place among its siblings, and branches, which a block's words leave out too
// (checkkit.EqualCheckWords).
var wordsLeftOut = []string{
	graphstore.AttributeText, graphstore.AttributePlace, graphstore.AttributeState,
	graphstore.AttributeVisibility, graphstore.AttributeProject, graphstore.AttributeParties, "branches",
}

// nodeLeftOut are the values that are no field of the check.
var nodeLeftOut = wordsLeftOut[:len(wordsLeftOut)-1]

// Digest is the digest of the node's words in its accepted version: its text and its fields but
// branches, so a result recorded against other words reads as recorded against other words, as a
// block's does.
func (n Node) Digest() string { return digest(n.Text, n.Fields) }

func digest(text string, fields map[string]string) string {
	words := map[string]string{"when": whenBeforeMerge}
	for name, value := range fields {
		if !slices.Contains(wordsLeftOut, name) && value != "" {
			words[name] = value
		}
	}
	encoded, _ := json.Marshal(struct {
		Text   string            `json:"text"`
		Fields map[string]string `json:"fields"`
	}{strings.TrimSpace(text), words})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// whenBeforeMerge is the when of a check that names none: a block that leaves its when out runs
// before merge, and a node stores the when it was made with.
const whenBeforeMerge = "before_merge"

// Block is the node as the checks read lists a check: its address as its block id and reference,
// its issue, words, fields, the requirements it serves by address, and the digest of its words,
// at version 0 (a node has no document version; Revision is its version), with no results yet.
func (n Node) Block() displaymodel.CheckBlock {
	field := func(name string) string { return n.Fields[name] }
	block := displaymodel.CheckBlock{
		BlockID: n.Address(), Ref: n.Address(), IssueKey: n.Issue, Text: strings.TrimSpace(n.Text),
		When: cmp.Or(field("when"), whenBeforeMerge), Surface: field("surface"), Run: field("run"),
		NegativeControl: field("negative_control"), Branches: strings.Fields(field("branches")),
		CICheck: field("ci_check"), CIRepo: field("ci_repo"), Subject: field("subject"), Program: field("program"),
		SHA256: n.Digest(), State: n.State, Revision: n.Revision, Results: []displaymodel.CheckResult{},
	}
	for _, id := range n.Serves {
		block.Serves = append(block.Serves, "dispatch://"+graphstore.KindRequirement+"/"+id)
	}
	return block
}

// BlockWordsDigest is the digest a check node with the words of the recorded check block text
// (`:::check{...}` to `:::`) has: its body and its attributes but id, serves and branches. A block
// moved to a node keeps its results, and they stand for the node where its words are the node's.
// False where text is no check block.
func BlockWordsDigest(block string) (string, bool) {
	open, rest, held := strings.Cut(block, "\n")
	if !held {
		return "", false
	}
	kind, attributes, ok := pmdoc.ParseTypedDirectiveOpen(strings.TrimSuffix(open, "\r"))
	if !ok || kind != graphstore.KindCheck {
		return "", false
	}
	fields := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(attributes)) {
		if name == text.BlockIDAttr || name == "serves" {
			continue
		}
		fields[name] = fmt.Sprint(attributes[name])
	}
	body := strings.TrimSuffix(strings.TrimRight(rest, "\r\n"), ":::")
	return digest(body, fields), true
}

// boundSQL is, for the check node n of a select (as accept finds it), the seq of the last tuple of its accepted version
// where that version is not its current one: for a proposed node that was settled before (an
// agent's change waits), the newest tuple of the write of its newest state = settled tuple (the
// tuples of one write share its time and writer); null otherwise.
var boundSQL = `case when n.state = '` + graphstore.StateProposed + `' then (
		           select coalesce((select max(w.seq) from graph_tuples w
		                            where w.from_kind = n.kind and w.from_id = n.id and w.at = s.at and w.who = s.who), s.seq)
		           from graph_tuples s
		           where s.from_kind = n.kind and s.from_id = n.id and s.kind = '` + graphstore.AttributeState + `'
		             and s.to_kind = '` + graphstore.KindValue + `' and s.to_id = '` + graphstore.StateSettled + `' and s.asserted
		           order by s.seq desc limit 1)
		       end`

// servingSQL counts, for each requirement of $1, the proposed and settled check nodes whose
// accepted version a person settled (it is settled, or it has a bound) and serves it. It reads the
// serves tuples to the requirements once and sorts them once, not for each node. It states the rule
// of accept in SQL for the serves alone: the coverage read took about three times as long as main's
// when ServingCounts read and folded every node that serves one of the requirements.
var servingSQL = `
	with serve as (
		select t.from_id, t.to_id, t.asserted, t.seq
		from graph_tuples t
		where t.to_kind = '` + graphstore.KindRequirement + `' and t.to_id = any($1::text[])
		  and t.kind = '` + graphstore.TupleServes + `' and t.from_kind = '` + graphstore.KindCheck + `'
	),
	node as (
		select n.id, n.state, ` + boundSQL + ` as bound
		from graph_nodes n
		where n.kind = '` + graphstore.KindCheck + `'
		  and n.state in ('` + graphstore.StateProposed + `', '` + graphstore.StateSettled + `')
		  and n.id in (select serve.from_id from serve)
	)
	select served.to_id, count(*)
	from (
		select distinct on (serve.from_id, serve.to_id) serve.to_id, serve.asserted
		from serve
		join node on node.id = serve.from_id
		where (node.state = '` + graphstore.StateSettled + `' or node.bound is not null)
		  and (node.bound is null or serve.seq <= node.bound)
		order by serve.from_id, serve.to_id, serve.seq desc) served
	where served.asserted
	group by served.to_id`

// acceptedSQL is a statement that reads the check nodes whose ids picked selects and that where
// (a condition on the node n, or "") takes: each node's row, every graph tuple from it in no order,
// and the blocks of documents moved to it, read only for a node some block was moved to. One
// statement reads them all, so they come from one snapshot, and accept folds each node's tuples into
// its accepted version. A tuple's writer is its jsonb who in its canonical text, so two writers are
// the same when their texts are. Each read has a statement of its own, with no argument another read
// leaves null, so PostgreSQL plans it once for any argument after its first runs, and not again at
// each run, which took about 2 ms.
func acceptedSQL(picked, where string) string {
	return `
	select n.id, n.state, coalesce(n.project_key, ''), n.made_at,
	       own.seqs, own.kinds, own.to_kinds, own.to_ids, own.asserted, own.ats, own.whos,
	       coalesce(block.addresses, '{}'::text[]), coalesce(block.artifacts, '{}'::text[]),
	       coalesce(block.ids, '{}'::text[]), coalesce(block.issues, '{}'::text[]), coalesce(block.slugs, '{}'::text[])
	from graph_nodes n
	cross join lateral (
		select array_agg(t.seq) as seqs, array_agg(t.kind) as kinds, array_agg(t.to_kind) as to_kinds,
		       array_agg(t.to_id) as to_ids, array_agg(t.asserted) as asserted, array_agg(t.at) as ats,
		       array_agg(t.who::text) as whos
		from graph_tuples t
		where t.from_kind = '` + graphstore.KindCheck + `' and t.from_id = n.id
	) own
	left join lateral (
		select array_agg(moved.address order by moved.address) as addresses,
		       array_agg(moved.artifact order by moved.address) as artifacts,
		       array_agg(moved.block order by moved.address) as ids,
		       array_agg(moved.issue order by moved.address) as issues,
		       array_agg(moved.slug order by moved.address) as slugs
		from (` + MovedFromSQL(`'`+graphstore.KindCheck+`'::text`, `n.id`) + `) moved
		where exists (select from graph_tuples m
		              where m.to_kind = '` + graphstore.KindCheck + `' and m.to_id = n.id and m.kind = '` + graphstore.TupleMovedTo + `')
	) block on true
	where n.kind = '` + graphstore.KindCheck + `' and n.id in (` + picked + `)` + where + `
	order by n.made_at, n.id`
}

var (
	// idsSQL reads the check nodes of the ids $1, in any state.
	idsSQL = acceptedSQL(`select unnest($1::text[])`, "")
	// ofIssueSQL reads the proposed and settled check nodes that were ever of the issue $1.
	ofIssueSQL = acceptedSQL(`select o.from_id from graph_tuples o
		where o.to_kind = '`+graphstore.KindIssue+`' and o.to_id = $1
		  and o.kind = '`+graphstore.TupleOfIssue+`' and o.from_kind = '`+graphstore.KindCheck+`'`,
		` and n.state in ('`+graphstore.StateProposed+`', '`+graphstore.StateSettled+`')`)
)

// MovedFromSQL is a query of the blocks of documents the conversion moved to the node kind and id
// (SQL expressions of the outer query, a requirement or a check): each block whose moved_to chain,
// of at most graphstore.MovedToHops hops, reaches the node, each hop where its block's moved_to
// points now, and which no document holds now. A block a document still holds stands for itself,
// and the chain is not walked on through it. Its rows are (address, artifact, block, issue, slug):
// the block's graph address (<ref_key>#<block id>), its document, block id, the document's issue
// ("" for none) and slug. It is the one reader of the blocks moved to a node, for a node's results
// and the tree read's moved_from alike.
func MovedFromSQL(kind, id string) string {
	return `with recursive moved (address, hops, path) as (
		select m.from_id, 1, array[m.from_id]
		from graph_tuples m
		where m.to_kind = ` + kind + ` and m.to_id = ` + id + ` and m.kind = '` + graphstore.TupleMovedTo + `'
		  and m.from_kind = '` + refs.BlockNodeKind + `'
		  and ` + movedTargetSQL(`m.from_id`) + ` = ` + kind + ` || ' ' || ` + id + `
		union
		select m.from_id, moved.hops + 1, moved.path || m.from_id
		from moved
		join graph_tuples m on m.to_kind = '` + refs.BlockNodeKind + `' and m.to_id = moved.address
		  and m.kind = '` + graphstore.TupleMovedTo + `' and m.from_kind = '` + refs.BlockNodeKind + `'
		where moved.hops < ` + fmt.Sprint(graphstore.MovedToHops) + ` and m.from_id <> all(moved.path)
		  and not exists (select 1 from document_blocks d where d.node_id = moved.address)
		  and ` + movedTargetSQL(`m.from_id`) + ` = '` + refs.BlockNodeKind + ` ' || moved.address
	)
	select distinct on (moved.address) moved.address, a.id::text as artifact,
	       substr(moved.address, length(a.ref_key) + 2) as block, coalesce(a.issue_key, '') as issue, a.slug
	from moved
	join artifacts a on a.ref_key = split_part(moved.address, '#', 1)
	where not exists (select 1 from document_blocks d where d.node_id = moved.address)
	order by moved.address`
}

// Ref is the block's reference, as the results read names a check block
// (dispatch://<issue>/artifact/<slug>#b-<block id>).
func (b MovedBlock) Ref() string {
	ref, _ := text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: b.IssueKey, ID: b.Slug, Block: b.BlockID})
	return ref
}

// movedTargetSQL is where the moved_to of the block address from points now, as "<kind> <id>":
// the newest of its moved_to tuples whose far end it still asserts, the reading moved_to_reach
// makes of one step.
func movedTargetSQL(from string) string {
	return `(select c.to_kind || ' ' || c.to_id from (
			select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.asserted, t.at, t.seq
			from graph_tuples t
			where t.from_kind = '` + refs.BlockNodeKind + `' and t.from_id = ` + from + ` and t.kind = '` + graphstore.TupleMovedTo + `'
			order by t.to_kind, t.to_id, t.at desc, t.seq desc) c
		where c.asserted
		order by c.at desc, c.seq desc
		limit 1)`
}

func read(ctx context.Context, q store.Queryer, statement string, arg any) ([]Node, error) {
	rows, err := q.Query(ctx, statement, arg)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Node, error) {
		var node Node
		var own tuples
		var addresses, artifacts, blocks, issues, slugs []string
		if err := row.Scan(&node.ID, &node.State, &node.Project, &node.MadeAt,
			&own.seqs, &own.kinds, &own.toKinds, &own.toIDs, &own.asserted, &own.ats, &own.whos,
			&addresses, &artifacts, &blocks, &issues, &slugs); err != nil {
			return Node{}, err
		}
		node.accept(own)
		for index := range addresses {
			node.MovedFrom = append(node.MovedFrom, MovedBlock{
				Address: addresses[index], ArtifactID: artifacts[index], BlockID: blocks[index],
				IssueKey: issues[index], Slug: slugs[index],
			})
		}
		return node, nil
	})
}

// tuples are the graph tuples from one check node, as an acceptedSQL statement reads them: the same index of each
// slice is one tuple, in no order.
type tuples struct {
	seqs     []int64
	kinds    []string
	toKinds  []string
	toIDs    []string
	asserted []bool
	ats      []time.Time
	whos     []string
}

// newest is the index of the tuple of greatest seq that keep takes, and -1 where it takes none.
func (t tuples) newest(keep func(int) bool) int {
	found := -1
	for index, seq := range t.seqs {
		if keep(index) && (found < 0 || seq > t.seqs[found]) {
			found = index
		}
	}
	return found
}

// accept sets the node's Issue, Settled, and its Revision, Text, Fields and Serves in its accepted
// version from own, the tuples from it. The issue is the far end of its newest asserted of_issue
// tuple. A settled node's accepted version is what it holds now; a proposed node a person settled
// before holds, while a change waits for a person, the version the write of its newest settle left
// (every tuple from it up to the last that write appended: the tuples of one write share its time
// and writer); a node never settled is what it holds now, as a check block only in a draft of its
// document takes results against its live words. In a version, the Revision is its newest tuple's
// seq, each value is the newest tuple of its kind where that tuple is asserted, and a requirement is
// served where the newest serves tuple to it is asserted. It is the one place the accepted version
// of a check node is read, beside servingSQL, which counts the serves by the same rule in SQL: a
// change of that rule changes the two.
func (node *Node) accept(own tuples) {
	if index := own.newest(func(index int) bool {
		return own.kinds[index] == graphstore.TupleOfIssue && own.toKinds[index] == graphstore.KindIssue && own.asserted[index]
	}); index >= 0 {
		node.Issue = own.toIDs[index]
	}
	bound, bounded := int64(0), false
	if node.State == graphstore.StateProposed {
		if settle := own.newest(func(index int) bool {
			return own.kinds[index] == graphstore.AttributeState && own.toKinds[index] == graphstore.KindValue &&
				own.toIDs[index] == graphstore.StateSettled && own.asserted[index]
		}); settle >= 0 {
			bound, bounded = own.seqs[settle], true
			for index, seq := range own.seqs {
				if own.ats[index].Equal(own.ats[settle]) && own.whos[index] == own.whos[settle] {
					bound = max(bound, seq)
				}
			}
		}
	}
	node.Settled = node.State == graphstore.StateSettled || bounded
	values, served := map[string]int{}, map[string]int{}
	for index, seq := range own.seqs {
		if bounded && seq > bound {
			continue
		}
		node.Revision = max(node.Revision, seq)
		if own.toKinds[index] == graphstore.KindValue {
			if newest, held := values[own.kinds[index]]; !held || seq > own.seqs[newest] {
				values[own.kinds[index]] = index
			}
		}
		if own.kinds[index] == graphstore.TupleServes && own.toKinds[index] == graphstore.KindRequirement {
			if newest, held := served[own.toIDs[index]]; !held || seq > own.seqs[newest] {
				served[own.toIDs[index]] = index
			}
		}
	}
	node.Fields = map[string]string{}
	for name, index := range values {
		if !own.asserted[index] {
			continue
		}
		if name == graphstore.AttributeText {
			node.Text = own.toIDs[index]
		}
		if !slices.Contains(nodeLeftOut, name) {
			node.Fields[name] = own.toIDs[index]
		}
	}
	node.Serves = []string{}
	for requirement, index := range served {
		if own.asserted[index] {
			node.Serves = append(node.Serves, requirement)
		}
	}
	slices.Sort(node.Serves)
}

// Read reads the check nodes ids name in their accepted version, in any state, by id; an id the
// store holds no check of is left out.
func Read(ctx context.Context, q store.Queryer, ids []string) (map[string]Node, error) {
	nodes, err := read(ctx, q, idsSQL, ids)
	if err != nil {
		return nil, fmt.Errorf("read the check nodes %v: %w", ids, err)
	}
	read := make(map[string]Node, len(nodes))
	for _, node := range nodes {
		read[node.ID] = node
	}
	return read, nil
}

// OfIssue reads the proposed and settled check nodes of issue in their accepted version, in the
// order they were made.
func OfIssue(ctx context.Context, q store.Queryer, issue string) ([]Node, error) {
	nodes, err := read(ctx, q, ofIssueSQL, issue)
	if err != nil {
		return nil, fmt.Errorf("read the check nodes of %s: %w", issue, err)
	}
	return slices.DeleteFunc(nodes, func(node Node) bool { return node.Issue != issue }), nil
}

// ServingCounts counts, for each of the requirement nodes requirements, the check nodes whose
// accepted version a person settled and serves it: a check whose change waits for a person still
// serves as it was settled, and a check never settled serves nothing yet. A requirement no such
// check serves is left out.
func ServingCounts(ctx context.Context, q store.Queryer, requirements []string) (map[string]int, error) {
	counts := map[string]int{}
	if len(requirements) == 0 {
		return counts, nil
	}
	rows, err := q.Query(ctx, servingSQL, requirements)
	if err != nil {
		return nil, fmt.Errorf("count the check nodes serving the requirements %v: %w", requirements, err)
	}
	for rows.Next() {
		var requirement string
		var count int
		if err := rows.Scan(&requirement, &count); err != nil {
			rows.Close()
			return nil, fmt.Errorf("count the check nodes serving the requirements %v: %w", requirements, err)
		}
		counts[requirement] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count the check nodes serving the requirements %v: %w", requirements, err)
	}
	return counts, nil
}

// Filter names the results that count for some check nodes: each node's own results, by address,
// and those of each block moved to one of them (Node.MovedFrom), by document and block id.
type Filter struct {
	addresses []string
	artifacts []string
	blocks    []string
	owner     map[[2]string]string
}

// FilterOf is the filter of nodes' results.
func FilterOf(nodes []Node) Filter {
	filter := Filter{addresses: []string{}, artifacts: []string{}, blocks: []string{}, owner: map[[2]string]string{}}
	for _, node := range nodes {
		filter.addresses = append(filter.addresses, node.Address())
		for _, block := range node.MovedFrom {
			filter.artifacts = append(filter.artifacts, block.ArtifactID)
			filter.blocks = append(filter.blocks, block.BlockID)
			filter.owner[[2]string{block.ArtifactID, block.BlockID}] = node.Address()
		}
	}
	return filter
}

// ResultsSQL is the condition, on the check_results row table, that a result counts for one of the
// filter's nodes, and the arguments it takes from $n on: each node's own results by its address, and
// those of the blocks moved to the nodes, where any were. Each arm names the columns of the index
// check_results_check, so a read finds these results by it, however many the table holds.
func (f Filter) ResultsSQL(table string, n int) (string, []any) {
	own := fmt.Sprintf(`%[1]s.check_artifact_id is null and %[1]s.check_block_id = any($%[2]d::text[])`, table, n)
	if len(f.blocks) == 0 {
		return "(" + own + ")", []any{f.addresses}
	}
	moved := fmt.Sprintf(`%[1]s.check_artifact_id = any($%[2]d::uuid[]) and %[1]s.check_block_id = any($%[3]d::text[])
		and (%[1]s.check_artifact_id, %[1]s.check_block_id) in (select * from unnest($%[2]d::uuid[], $%[3]d::text[]))`,
		table, n+1, n+2)
	return "(" + own + " or " + moved + ")", []any{f.addresses, f.artifacts, f.blocks}
}

// Empty reports whether the filter names no node, so no result counts for one.
func (f Filter) Empty() bool { return len(f.addresses) == 0 }

// DocumentIs is the condition that the check_results column column names the document the text
// param names, or no document where param is the empty string: the results of a check node name none.
func DocumentIs(column, param string) string {
	return fmt.Sprintf(`(%[1]s = nullif(%[2]s, '')::uuid or %[2]s = '' and %[1]s is null)`, column, param)
}

// Owner is the address of the node a result of the document artifactID's block blockID counts for,
// and false where it counts for none of the filter's nodes.
func (f Filter) Owner(artifactID, blockID string) (string, bool) {
	if artifactID == "" {
		return blockID, slices.Contains(f.addresses, blockID)
	}
	owner, held := f.owner[[2]string{artifactID, blockID}]
	return owner, held
}
