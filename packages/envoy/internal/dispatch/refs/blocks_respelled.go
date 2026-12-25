package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type respellCandidate struct {
	block              model.ArtifactBlock
	body, sum, excerpt string
	storedAt           int
}

func aloneCandidates(blocks []model.ArtifactBlock, candidates []respellCandidate) []respellCandidate {
	kept := candidates[:0]
	untypedEnd, next := -1, 0
	for _, candidate := range candidates {
		for ; next < len(blocks) && blocks[next].From < candidate.block.From; next++ {
			if blocks[next].To > untypedEnd && !pmdoc.IsTypedBlock(blocks[next].Type) {
				untypedEnd = blocks[next].To
			}
		}
		if candidate.block.From > untypedEnd {
			kept = append(kept, candidate)
		}
	}
	return kept
}

// recordedBlock names one text the block index recorded: a block of a document and the version
// that recorded it.
type recordedBlock struct {
	ID      string
	Version int
}

// recordedBlockTexts reads the text recorded of block ids[i] of document artifactID at exactly
// recordedAt[i], for each i, through document_block_history: the text that version stored for the
// block, whatever a later version stored. A pair whose version recorded the block deleted, or
// recorded nothing of it, has no entry. It is one statement for every pair.
func recordedBlockTexts(ctx context.Context, q store.Queryer, artifactID string, ids []string, recordedAt []int) (map[recordedBlock]string, error) {
	rows, err := q.Query(ctx, `
		select t.block_id, t.version, t.text
		from unnest($2::text[], $3::integer[]) as c (id, version)
		join document_block_history t on t.artifact_id = $1 and t.block_id = c.id and t.version = c.version
		where t.present
	`, artifactID, ids, recordedAt)
	if err != nil {
		return nil, fmt.Errorf("read the recorded texts of the blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	recorded := make(map[recordedBlock]string, len(ids))
	for rows.Next() {
		var block recordedBlock
		var body string
		if err := rows.Scan(&block.ID, &block.Version, &body); err != nil {
			return nil, fmt.Errorf("scan a recorded block text of %s: %w", artifactID, err)
		}
		recorded[block] = body
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the recorded texts of the blocks of %s: %w", artifactID, err)
	}
	return recorded, nil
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
	recorded, err := recordedBlockTexts(ctx, q, artifactID, ids, recordedAt)
	if err != nil {
		return nil, err
	}
	readsAlone := candidates[:0]
	var numbers []int
	markdowns := make(map[int]string)
	for _, candidate := range candidates {
		if body, held := recorded[recordedBlock{ID: candidate.block.ID, Version: candidate.storedAt}]; held && pmdoc.FragmentReadsAs(body, candidate.body) {
			readsAlone = append(readsAlone, candidate)
			if _, named := markdowns[candidate.storedAt]; !named {
				markdowns[candidate.storedAt] = ""
				numbers = append(numbers, candidate.storedAt)
			}
		}
	}
	if len(readsAlone) == 0 {
		return nil, nil
	}
	stored, err := form.Texts(ctx, q, artifactID, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the stored markdown of the versions of %s its blocks were recorded at: %w", artifactID, err)
	}
	for number, version := range stored {
		markdowns[number] = version.Text
	}
	kept := readsAlone[:0]
	for _, candidate := range readsAlone {
		if startsLinesOnly(markdowns[candidate.storedAt], recorded[recordedBlock{ID: candidate.block.ID, Version: candidate.storedAt}]) {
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
