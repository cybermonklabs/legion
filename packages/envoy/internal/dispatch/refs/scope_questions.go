package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// ScopeVersionBound holds what one look at a document with a long backlog reads. Past it the look reads
// no version between and indexes the scope whole.
const ScopeVersionBound = 64

// ScopeChange says which sources of a document's scope can point elsewhere than when the scope was
// last settled. Its zero value names none. WholeBecause says why every source that names any question is
// read, and is empty where only the changed names count.
type ScopeChange struct {
	WholeBecause string
	changed      mentions.Questions

	document string
	version  int
	asks     map[string]string
}

// ReadScopeChange compares the questions of document doc with those that its scope was last settled
// against. A name changed where it leads to another ask than then, and where a version since has it and
// another has not: a source written between two such versions was indexed against the one it met. A
// question without an ask counts too, since its ask can come and the question leave before the next look.
// A version that is a file counts as none, because the question map looks past it to the text before.
// Read the change before ScopeSources, so that a version which arrives between the two is left for the
// next look.
func ReadScopeChange(ctx context.Context, q store.Queryer, texts *doctext.Texts, doc string) (ScopeChange, error) {
	var version int
	var stored []byte
	err := q.QueryRow(ctx, `select version, questions from document_scope_questions where artifact_id = $1::uuid`, doc).Scan(&version, &stored)
	settled := !errors.Is(err, pgx.ErrNoRows)
	if settled && err != nil {
		return ScopeChange{}, fmt.Errorf("read the questions that the scope of document %s was settled against: %w", doc, err)
	}
	meta, err := questionMap(ctx, q, doc, defaultQuestionBlocksCache.ReadingWith(texts))
	if err != nil {
		return ScopeChange{}, err
	}
	change := ScopeChange{document: doc, version: meta.version, asks: make(map[string]string, len(meta.declared))}
	for _, block := range meta.declared {
		change.asks[block.ID] = meta.Questions[block.ID].ID
	}
	switch since := change.version - version; {
	case !settled:
		change.WholeBecause = "its questions were never settled"
		return change, nil
	case since < 0:
		change.WholeBecause = "the settled version is above the latest"
		return change, nil
	case since > ScopeVersionBound:
		change.WholeBecause = fmt.Sprintf("more than %d versions since the settled one", ScopeVersionBound)
		return change, nil
	}

	var asks map[string]string
	if err := json.Unmarshal(stored, &asks); err != nil {
		return ScopeChange{}, fmt.Errorf("decode the questions that the scope of document %s was settled against: %w", doc, err)
	}
	changed := map[string]struct{}{}
	noteDifferences(changed, asks, change.asks)
	if change.version > version+1 {
		if change.WholeBecause, err = noteDifferencesBetween(ctx, q, texts, changed, doc, version+1, change.version); err != nil {
			return ScopeChange{}, err
		}
	}
	change.changed = mentions.QuestionsNamed(maps.Keys(changed))
	return change, nil
}

func noteDifferences(changed map[string]struct{}, before, after map[string]string) {
	for name, value := range before {
		if now, held := after[name]; !held || now != value {
			changed[name] = struct{}{}
		}
	}
	for name := range after {
		if _, held := before[name]; !held {
			changed[name] = struct{}{}
		}
	}
}

func noteDifferencesBetween(ctx context.Context, q store.Queryer, texts *doctext.Texts, changed map[string]struct{}, doc string, first, last int) (unread string, err error) {
	numbers := make([]int, 0, last-first+1)
	for number := first; number <= last; number++ {
		numbers = append(numbers, number)
	}
	stored, err := versions.Texts(ctx, q, doc, numbers)
	switch {
	case errors.Is(err, versions.ErrCorruptVersion):
		return "a version since the settled one can't be read", nil
	case err != nil:
		return "", fmt.Errorf("read versions %d to %d of document %s: %w", first, last, doc, err)
	case len(stored) < len(numbers):
		return "a version since the settled one is missing", nil
	}
	var documents []string
	for _, number := range numbers {
		if !stored[number].File {
			documents = append(documents, stored[number].Text)
		}
	}
	questions, err := texts.Questions(ctx, documents...)
	if err != nil {
		return "", fmt.Errorf("read the questions of versions %d to %d of document %s: %w", first, last, doc, err)
	}
	var before map[string]string
	for _, blocks := range questions {
		declared := map[string]string{}
		for _, block := range blocks {
			declared[block.ID] = block.CopiedFrom
		}
		if before != nil {
			noteDifferences(changed, before, declared)
		}
		before = declared
	}
	return "", nil
}

func (c ScopeChange) Empty() bool {
	return c.WholeBecause == "" && c.changed.Len() == 0
}

// Reaches says whether a source that is stored now can point elsewhere.
func (c ScopeChange) Reaches(ctx context.Context, q store.Queryer, texts *doctext.Texts, kind, id string, origins text.Origins) (bool, error) {
	if kind == string(ItemAsk) {
		linked, err := askLinkTexts(ctx, q, id)
		if err != nil {
			return false, err
		}
		return c.reachesAny(ctx, texts, linked, origins)
	}
	body, _, _, err := sourceText(ctx, q, kind, id)
	if err != nil {
		return false, err
	}
	return c.reachesAny(ctx, texts, []string{body}, origins)
}

func (c ScopeChange) reachesAny(ctx context.Context, texts *doctext.Texts, bodies []string, origins text.Origins) (bool, error) {
	if c.WholeBecause != "" {
		return slices.ContainsFunc(bodies, func(body string) bool { return holdsQuestionCandidate(body, origins) }), nil
	}
	for _, body := range bodies {
		if cites, err := mentions.CitesQuestionByCode(body, origins, c.changed, texts.Code(ctx, body)); err != nil || cites {
			return cites, err
		}
	}
	return false, nil
}

// Keep stores the questions that c read as the ones that the scope is settled against. Call it once
// every source that c reaches is indexed.
func (c ScopeChange) Keep(ctx context.Context, exec Execer) error {
	asks, err := json.Marshal(c.asks)
	if err != nil {
		return fmt.Errorf("encode the questions of document %s: %w", c.document, err)
	}
	if _, err := exec.Exec(ctx, `
		insert into document_scope_questions (artifact_id, version, questions)
		select id, $2, $3::jsonb from artifacts where id = $1::uuid
		on conflict (artifact_id) do update set version = excluded.version, questions = excluded.questions
	`, c.document, c.version, string(asks)); err != nil {
		return fmt.Errorf("store the questions that the scope of document %s is settled against: %w", c.document, err)
	}
	return nil
}
