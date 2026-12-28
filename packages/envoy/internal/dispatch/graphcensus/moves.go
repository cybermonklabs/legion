package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const (
	RestoreReturns = "returns"
	RestoreMoves   = "moves"
)

type RestoreWork struct {
	Shape         string
	Issue, Ask    string
	Address       string
	BlockID, Spec string
	Collides      bool
}

// kept for one release: decisions-documents-fn
const decisionsDocuments = `decisions_documents()`

func owesBlockIndex(artifact string) string {
	return `exists (select 1 from document_block_versions owed where owed.artifact_id = ` + artifact + ` and owed.version is null)`
}

var answeredAsk = asks.NodeValueOf("k", graphstore.TupleAnswerState) + ` = '` + asks.StateAnswered + `'`

var RemovedByAPerson = `exists (
		select 1 from (
			select t.asserted from graph_tuples t
			where t.from_kind = '` + graphstore.KindAsk + `' and t.from_id = k.id::text
			  and t.kind = '` + graphstore.TupleRemovedBy + `' and t.to_kind <> '` + graphstore.KindValue + `'
			order by t.seq desc limit 1
		) newest
		where newest.asserted)`

var restoreWorkRead = `
	select work.shape, work.issue_key, work.ask_id, work.address, work.block_id, spec.ref_key,
	       exists (select 1 from document_blocks held where held.artifact_id = spec.id and held.block_id = work.block_id)
	from (
		select '` + RestoreReturns + `' as shape, k.issue_key, k.id::text as ask_id,
		       spec.ref_key || '#' || k.block_id as address, k.block_id, spec.id as spec_id
		from asks k
		join artifacts spec on spec.id = k.block_artifact_id and spec.is_primary and not ` + refs.DocumentRetired("spec.id") + `
		                   and spec.issue_key = k.issue_key
		where k.kind = 'question' and k.block_id is not null and ` + answeredAsk + ` and not ` + RemovedByAPerson + `
		  and not exists (
			select 1 from document_blocks d
			where d.artifact_id = spec.id and d.block_id = k.block_id and d.type = any($1::text[]))
		  and not ` + owesBlockIndex("spec.id") + `
		union all
		select '` + RestoreMoves + `', decisions.issue_key, k.id::text, d.node_id, d.block_id, spec.id
		from ` + decisionsDocuments + ` decisions -- kept for one release: decisions-documents-fn
		join document_blocks d on d.artifact_id = decisions.id and d.type = any($1::text[])
		join asks k on k.block_artifact_id = decisions.id and block_id_key(k.block_id) = block_id_key(d.block_id)
		join artifacts spec on spec.issue_key = decisions.issue_key and spec.is_primary and not ` + refs.DocumentRetired("spec.id") + `
		where not ` + owesBlockIndex("decisions.id") + `
		  and not ` + owesBlockIndex("spec.id") + `
	) work
	join artifacts spec on spec.id = work.spec_id
	order by work.issue_key, work.shape, work.address, work.ask_id`

func ReadRestoreWork(ctx context.Context, q store.Queryer) ([]RestoreWork, error) {
	rows, err := q.Query(ctx, restoreWorkRead, censusWaitingTypes())
	if err != nil {
		return nil, fmt.Errorf("read the restore's work: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (RestoreWork, error) {
		var work RestoreWork
		err := row.Scan(&work.Shape, &work.Issue, &work.Ask, &work.Address, &work.BlockID, &work.Spec, &work.Collides)
		return work, err
	})
}

func censusWaitingTypes() []string {
	if waiting := pmdoc.WaitingTypes(); len(waiting) > 0 {
		return waiting
	}
	return pmdoc.EmbeddedWaitingTypes()
}

type Collision struct{ Issue, BlockID string }

func CollisionsOf(work []RestoreWork) []Collision {
	var collisions []Collision
	seen := make(map[Collision]struct{})
	for _, ask := range work {
		if !ask.Collides {
			continue
		}
		collision := Collision{Issue: ask.Issue, BlockID: ask.BlockID}
		if _, listed := seen[collision]; listed {
			continue
		}
		seen[collision] = struct{}{}
		collisions = append(collisions, collision)
	}
	return collisions
}

const (
	DanglingMoved     = "moved"
	DanglingReturning = "returning"
)

type ReturnDeclined func(ctx context.Context, q store.Queryer, work RestoreWork) (bool, error)

var ErrNoReturnDeclined = errors.New("the restore owes a return and the dangling-citation counter was given no test of which returns it declines (docs.ReturnDeclined)")

type DanglingCitation struct {
	Set, SourceKind, SourceID, Target string
}

type DanglingReport struct {
	Citations []DanglingCitation
}

func (r DanglingReport) Count(set string) int64 {
	var count int64
	for _, citation := range r.Citations {
		if citation.Set == set {
			count++
		}
	}
	return count
}

var danglingRead = `
	with recursive ` + statedOutOfNodes("moved", []string{refs.BlockNodeKind}, []string{graphstore.TupleMovedTo}) + `,
	targets (address, counted) as (
		select moved.from_id, '` + DanglingMoved + `' from moved
		union
		select unnest($2::text[]), '` + DanglingMoved + `'
		union
		select unnest($1::text[]), '` + DanglingReturning + `'
	),
	dangling as (
		select t.address, t.counted from targets t
		where (select reach.kind from moved_to_reach(t.address) reach) is null
		  and not exists (
			select 1 from artifacts a join document_block_versions owed on owed.artifact_id = a.id
			where a.ref_key = split_part(t.address, '#', 1) and owed.version is null
			  and not ` + refs.DocumentRetired(`owed.artifact_id`) + `)
	)
	select distinct d.counted, cited.kind, cited.id, d.address
	from dangling d
	cross join lateral (
		select r.from_kind as kind, r.from_id as id from refs r
		where r.to_kind = '` + refs.BlockNodeKind + `' and r.to_id = d.address
		union all
		select '` + graphstore.KindArtifact + `', b.artifact_id::text from block_refs b
		where b.to_kind = '` + refs.BlockNodeKind + `' and b.to_id = d.address
		union all
		select '` + graphstore.KindAsk + `', b.ask_id::text from ask_block_refs b
		where b.to_kind = '` + refs.BlockNodeKind + `' and b.to_id = d.address
		union all
		select '` + graphstore.KindComment + `', b.comment_id::text from comment_block_refs b
		where b.to_kind = '` + refs.BlockNodeKind + `' and b.to_id = d.address
		union all
		select '` + graphstore.KindMessage + `', b.message_id::text from message_block_refs b
		where b.to_kind = '` + refs.BlockNodeKind + `' and b.to_id = d.address
	) cited
	order by d.counted, d.address, cited.kind, cited.id`

func danglingCitations(ctx context.Context, q store.Queryer, work []RestoreWork, declined ReturnDeclined) (DanglingReport, error) {
	returning, moving := []string{}, []string{}
	for _, ask := range work {
		switch ask.Shape {
		case RestoreMoves:
			moving = append(moving, ask.Address)
		case RestoreReturns:
			if declined == nil {
				return DanglingReport{}, fmt.Errorf("count the dangling citations: ask %s of %s: %w", ask.Ask, ask.Issue, ErrNoReturnDeclined)
			}
			refused, err := declined(ctx, q, ask)
			if err != nil {
				return DanglingReport{}, fmt.Errorf("count the dangling citations: judge the return of ask %s of %s: %w", ask.Ask, ask.Issue, err)
			}
			if !refused {
				returning = append(returning, ask.Address)
			}
		}
	}
	rows, err := q.Query(ctx, danglingRead, returning, moving)
	if err != nil {
		return DanglingReport{}, fmt.Errorf("count the dangling citations: %w", err)
	}
	citations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (DanglingCitation, error) {
		var citation DanglingCitation
		err := row.Scan(&citation.Set, &citation.SourceKind, &citation.SourceID, &citation.Target)
		return citation, err
	})
	if err != nil {
		return DanglingReport{}, fmt.Errorf("count the dangling citations: %w", err)
	}
	return DanglingReport{Citations: citations}, nil
}

func writeMoves(w io.Writer, dangling DanglingReport, collisions []Collision, verbose bool) {
	fmt.Fprintf(w, "census: dangling_citations moved=%s returning=%s\n",
		pgmigrate.Thousands(dangling.Count(DanglingMoved)), pgmigrate.Thousands(dangling.Count(DanglingReturning)))
	if verbose {
		for _, citation := range dangling.Citations {
			fmt.Fprintf(w, "census: dangling_citation set=%s from=%s:%s to=%s\n",
				citation.Set, citation.SourceKind, citation.SourceID, citation.Target)
		}
	}
	for _, collision := range collisions {
		fmt.Fprintf(w, "census: collisions issue=%s block=%s\n", collision.Issue, collision.BlockID)
	}
}

// kept for one release: decisions-documents-fn
type DecisionsCensus struct {
	Documents, UnconvertedSections int64
	SpecsWithMovedAnswers          []SpecWithMovedAnswers
}

// kept for one release: decisions-documents-fn
type SpecWithMovedAnswers struct {
	Issue string
	Asks  []string
}

// kept for one release: decisions-documents-fn
func SpecsWithMovedAnswersOf(work []RestoreWork) []SpecWithMovedAnswers {
	var specs []SpecWithMovedAnswers
	for _, ask := range work {
		if len(specs) == 0 || specs[len(specs)-1].Issue != ask.Issue {
			specs = append(specs, SpecWithMovedAnswers{Issue: ask.Issue})
		}
		specs[len(specs)-1].Asks = append(specs[len(specs)-1].Asks, ask.Ask)
	}
	return specs
}

// kept for one release: decisions-documents-fn
func writeDecisions(w io.Writer, decisions DecisionsCensus) {
	fmt.Fprintf(w, "census: decisions documents=%s unconverted_sections=%s specs_with_moved_answers=%s\n",
		pgmigrate.Thousands(decisions.Documents), pgmigrate.Thousands(decisions.UnconvertedSections),
		pgmigrate.Thousands(int64(len(decisions.SpecsWithMovedAnswers))))
	for _, spec := range decisions.SpecsWithMovedAnswers {
		fmt.Fprintf(w, "census: spec_with_moved_answers issue=%s asks=%s\n", spec.Issue, strings.Join(spec.Asks, ","))
	}
}
