package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// respellCandidate is a block whose text moved and may still be what the index recorded for it: in the spelling of
// another renderer version, or with another state of a question.
type respellCandidate struct {
	block              pmdoc.BlockOffset
	body, sum, excerpt string
	storedAt           int
	// otherRenderer says that another renderer version stored the version storedAt, and alone that the text of the
	// block can be read without the text around it.
	otherRenderer, alone bool
}

// KeptVersions answers the version of each block of ids that the next indexing of markdown, a
// rendering this build made with these blocks, leaves at its version because only its spelling
// differs (BlockIndexing.KeepRespelled).
func KeptVersions(ctx context.Context, q store.Queryer, artifactID, markdown string, blocks []pmdoc.BlockOffset, ids []string) (map[string]int, error) {
	_, respellable, err := storedBlocks(ctx, q, artifactID)
	if err != nil || len(respellable) == 0 {
		return nil, err
	}
	nodes := versionNodes{blocks: blocks, repeated: repeatedBlockIDs(blocks)}
	var candidates []respellCandidate
	for position, block := range blocks {
		storedAt, other := respellable[block.ID]
		if !other || !slices.Contains(ids, block.ID) || !nodes.node(position) {
			continue
		}
		candidates = append(candidates, respellCandidate{block: block, body: markdown[block.From:block.To], storedAt: storedAt, otherRenderer: true})
	}
	kept, err := respelledBlocks(ctx, q, versions.HeadForm, artifactID, aloneCandidates(blocks, candidates))
	if err != nil {
		return nil, err
	}
	versionOf := make(map[string]int, len(kept))
	for _, candidate := range kept {
		versionOf[candidate.block.ID] = candidate.storedAt
	}
	return versionOf, nil
}

// aloneCandidates keeps the candidates whose text can be read alone: another spelling of a block inside an untyped
// block, such as a list, depends on that block. The state of a question does not.
func aloneCandidates(blocks []pmdoc.BlockOffset, candidates []respellCandidate) []respellCandidate {
	kept := candidates[:0]
	untypedEnd, next := -1, 0
	for _, candidate := range candidates {
		for ; next < len(blocks) && blocks[next].From < candidate.block.From; next++ {
			if blocks[next].To > untypedEnd && !pmdoc.IsTypedBlock(blocks[next].Type) {
				untypedEnd = blocks[next].To
			}
		}
		candidate.alone = candidate.block.From > untypedEnd
		if candidate.otherRenderer && candidate.alone || pmdoc.HoldsWaitingOpener(candidate.body) {
			kept = append(kept, candidate)
		}
	}
	return kept
}

func respelledBlocks(ctx context.Context, q store.Queryer, form versions.Form, artifactID string, candidates []respellCandidate) ([]respellCandidate, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	ids := make([]string, len(candidates))
	recordedAt := make([]int, len(candidates))
	for index, candidate := range candidates {
		ids[index], recordedAt[index] = candidate.block.ID, candidate.storedAt
	}
	rows, err := q.Query(ctx, `
		with c as materialized (
			select $1::uuid as artifact_id, named.*
			from unnest($2::text[], $3::integer[]) as named (id, version)
		)
		select t.block_id, t.text
		from c join document_block_history t on t.artifact_id = c.artifact_id and t.block_id = c.id and t.version = c.version
		where t.present
	`, artifactID, ids, recordedAt)
	if err != nil {
		return nil, fmt.Errorf("read the recorded texts of the blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	recorded := make(map[string]string, len(ids))
	for rows.Next() {
		var id, body string
		if err := rows.Scan(&id, &body); err != nil {
			return nil, fmt.Errorf("scan a recorded block text of %s: %w", artifactID, err)
		}
		recorded[id] = body
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the recorded texts of the blocks of %s: %w", artifactID, err)
	}
	rows.Close()
	var kept, readsAlone []respellCandidate
	var numbers []int
	markdowns := make(map[int]string)
	for _, candidate := range candidates {
		stored, held := recorded[candidate.block.ID]
		if !held {
			continue
		}
		bareStored, bare := pmdoc.WithoutAskState(stored), pmdoc.WithoutAskState(candidate.body)
		switch {
		case bareStored == bare:
			kept = append(kept, candidate)
		case candidate.otherRenderer && candidate.alone && pmdoc.FragmentReadsAs(bareStored, bare):
			readsAlone = append(readsAlone, candidate)
			if _, named := markdowns[candidate.storedAt]; !named {
				markdowns[candidate.storedAt] = ""
				numbers = append(numbers, candidate.storedAt)
			}
		}
	}
	if len(readsAlone) == 0 {
		return kept, nil
	}
	stored, err := form.Texts(ctx, q, artifactID, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the stored markdown of the versions of %s its blocks were recorded at: %w", artifactID, err)
	}
	for number, version := range stored {
		markdowns[number] = version.Text
	}
	for _, candidate := range readsAlone {
		if startsLinesOnly(markdowns[candidate.storedAt], recorded[candidate.block.ID]) {
			kept = append(kept, candidate)
		}
	}
	return kept, nil
}

func startsLinesOnly(markdown, body string) bool {
	if body == "" {
		return false
	}
	found := false
	for from := 0; ; {
		at := strings.Index(markdown[from:], body)
		if at < 0 {
			return found
		}
		at += from
		if at > 0 && markdown[at-1] != '\n' {
			return false
		}
		found, from = true, at+1
	}
}
