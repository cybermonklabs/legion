package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type askReading struct {
	ask     string
	reading string
	kind    string
}

func askReadings(tree *pmdoc.Node) []askReading {
	return askReadingsSparse(pmdoc.WholeDocument(tree))
}

func askReadingsSparse(tree *pmdoc.SparseDocument) []askReading {
	var found []askReading
	tree.WalkRead(func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) {
			found = append(found, closingReadings(node)...)
		}
		return true
	})
	return found
}

func closingReadings(ask *pmdoc.Node) []askReading {
	_, admitted := pmdoc.TypedContent(ask)
	if len(admitted) == 0 {
		return nil
	}
	id := ask.ID()
	readings := make([]askReading, len(admitted))
	for index, reading := range admitted {
		readingID := reading.ID()
		readings[index] = askReading{ask: id, reading: readingID, kind: reading.Type}
	}
	return readings
}

type askAnswer struct {
	id       string
	address  string
	named    bool
	answered bool
}

func readingAnswers(ctx context.Context, tx pgx.Tx, blockIDs []string, rows map[string]model.Ask, sources map[string]copiedSource) (map[string]askAnswer, error) {
	shown := make(map[string]string, len(blockIDs))
	restored := map[string]bool{}
	ids := make([]string, 0, len(blockIDs))
	for _, blockID := range blockIDs {
		if ask, own := rows[blockID]; own {
			if settlementRetracted(ask) {
				prior, err := stateBeforeRetraction(ctx, tx, ask.ID)
				if err != nil {
					return nil, err
				}
				restored[blockID] = prior.State == asks.StateAnswered
			}
			shown[blockID] = ask.ID
		} else if source, copied := sources[blockID]; copied {
			shown[blockID] = source.ask.ID
		} else {
			continue
		}
		ids = append(ids, shown[blockID])
	}
	if len(ids) == 0 {
		return nil, nil
	}
	held, err := askAnswers(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	answers := make(map[string]askAnswer, len(shown))
	for blockID, id := range shown {
		answer, found := held[id]
		if !found {
			continue
		}
		if answered, retracted := restored[blockID]; retracted {
			answer.answered = answered
		}
		answers[blockID] = answer
	}
	return answers, nil
}

func askAnswers(ctx context.Context, tx pgx.Tx, ids []string) (map[string]askAnswer, error) {
	rows, err := tx.Query(ctx, `
		select k.id::text, `+asks.NodeStateOf("k")+`,
		       k.issue_key, a.project_key, coalesce(a.slug, ''),
		       k.node_kind is not null and k.node_address is not null
		from asks k join artifacts a on a.id = k.block_artifact_id
		where k.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the answers of the asks readings stand in: %w", err)
	}
	defer rows.Close()
	answers := make(map[string]askAnswer, len(ids))
	for rows.Next() {
		var id, state, slug string
		var issueKey, project *string
		var named bool
		if err := rows.Scan(&id, &state, &issueKey, &project, &slug, &named); err != nil {
			return nil, fmt.Errorf("scan the answer of an ask a reading stands in: %w", err)
		}
		var node asks.NodeAnswer
		if err := node.Read(graphstore.TupleAnswerState, state); err != nil {
			return nil, fmt.Errorf("read the answer state of ask %s: %w", id, err)
		}
		ref := text.Ref{ID: id, Document: slug}
		if issueKey != nil {
			ref.IssueKey = *issueKey
		} else if project != nil {
			ref.Project = *project
		}
		answers[id] = askAnswer{id: id, address: refs.AskRef(ref), named: named, answered: state == asks.StateAnswered}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the answers of the asks readings stand in: %w", err)
	}
	return answers, nil
}

func asksOfBlocks(ctx context.Context, tx pgx.Tx, artifactID string, blockIDs []string) (map[string]model.Ask, error) {
	rows, err := tx.Query(ctx, `
		select `+AskColumns+`
		from asks a where a.block_artifact_id = $1 and a.block_id = any($2::text[])
	`, artifactID, blockIDs)
	if err != nil {
		return nil, fmt.Errorf("read the asks of document %s: %w", artifactID, err)
	}
	defer rows.Close()
	found := make(map[string]model.Ask, len(blockIDs))
	for rows.Next() {
		ask, err := ScanAsk(rows)
		if err != nil {
			return nil, fmt.Errorf("scan an ask of document %s: %w", artifactID, err)
		}
		found[*ask.BlockID] = ask
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the asks of document %s: %w", artifactID, err)
	}
	return found, nil
}

func readingWithoutAnswer(reading askReading, answers map[string]askAnswer) error {
	answer, opened := answers[reading.ask]
	if answer.answered {
		return nil
	}
	ask := fmt.Sprintf("the ask of ask block %q, which no ask row holds yet", reading.ask)
	if opened && answer.address != "" {
		ask = "the ask " + answer.address
	}
	return fmt.Errorf("%s %q stands in %s, and that ask has no answer yet: a %s reads a decision, and an ask is one only once a person answers it, so write the %s after the answer", reading.kind, reading.reading, ask, reading.kind, reading.kind)
}

func refuseReadingsWithoutAnswers(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.Node) error {
	return refuseReadingsWithoutAnswersSparse(ctx, tx, artifactID, pmdoc.WholeDocument(tree), pmdoc.WholeDocument(prior))
}

func refuseReadingsWithoutAnswersSparse(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.SparseDocument) error {
	held := map[askReading]struct{}{}
	for _, reading := range askReadingsSparse(prior) {
		held[reading] = struct{}{}
	}
	var introduced []askReading
	var blockIDs []string
	var blocks []askBlock
	tree.WalkRead(func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		before := len(introduced)
		for _, reading := range closingReadings(node) {
			if _, kept := held[reading]; !kept {
				introduced = append(introduced, reading)
			}
		}
		if len(introduced) == before {
			return true
		}
		id := node.ID()
		blockIDs = append(blockIDs, id)
		if block, err := parseAskBlock(node); err == nil {
			blocks = append(blocks, block)
		}
		return true
	})
	if len(introduced) == 0 {
		return nil
	}
	answers, err := shownAskAnswers(ctx, tx, artifactID, blockIDs, blocks)
	if err != nil {
		return err
	}
	for _, reading := range introduced {
		if reason := readingWithoutAnswer(reading, answers); reason != nil {
			return &ErrInvalidAskBlock{Reason: reason}
		}
	}
	return nil
}

func shownAskAnswers(ctx context.Context, tx pgx.Tx, artifactID string, blockIDs []string, blocks []askBlock) (map[string]askAnswer, error) {
	rows, err := asksOfBlocks(ctx, tx, artifactID, blockIDs)
	if err != nil {
		return nil, err
	}
	var sources map[string]copiedSource
	if unindexed := unindexedAskBlockIDs(blocks, rows); len(unindexed) > 0 {
		owner, err := documentOwner(ctx, tx, artifactID)
		if err != nil {
			return nil, err
		}
		if sources, err = readCopiedAskSources(ctx, tx, artifactID, owner, blocks, unindexed); err != nil {
			return nil, err
		}
	}
	return readingAnswers(ctx, tx, blockIDs, rows, sources)
}

func readingShownAsks(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, ids []string) (map[string]refs.ShownAsk, error) {
	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		wanted[id] = struct{}{}
	}
	var blocks []askBlock
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		id := node.ID()
		if _, want := wanted[id]; want {
			if block, err := parseAskBlock(node); err == nil {
				blocks = append(blocks, block)
			}
		}
		return true
	})
	answers, err := shownAskAnswers(ctx, tx, artifactID, ids, blocks)
	if err != nil {
		return nil, err
	}
	shown := make(map[string]refs.ShownAsk, len(answers))
	for block, answer := range answers {
		shown[block] = refs.ShownAsk{ID: answer.id, Named: answer.named, Answered: answer.answered}
	}
	return shown, nil
}

func flagReadingsWithoutAnswers(ctx context.Context, tx pgx.Tx, blocks []askBlock, invalid []invalidAskBlock, rows map[string]model.Ask, sources map[string]copiedSource) ([]askBlock, []invalidAskBlock, error) {
	closing := map[string][]askReading{}
	var blockIDs []string
	for _, block := range blocks {
		readings := closingReadings(block.node)
		if len(readings) == 0 {
			continue
		}
		closing[block.id] = readings
		blockIDs = append(blockIDs, block.id)
	}
	if len(blockIDs) == 0 {
		return blocks, invalid, nil
	}
	answers, err := readingAnswers(ctx, tx, blockIDs, rows, sources)
	if err != nil {
		return nil, nil, err
	}
	readable := make([]askBlock, 0, len(blocks))
	for _, block := range blocks {
		var reason error
		for _, reading := range closing[block.id] {
			if reason = readingWithoutAnswer(reading, answers); reason != nil {
				break
			}
		}
		if reason != nil {
			invalid = append(invalid, invalidAskBlock{node: block.node, id: block.id, reason: reason})
			continue
		}
		readable = append(readable, block)
	}
	return readable, invalid, nil
}
