package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// ScopeVersionBound is the most versions after the settled one that ReadScopeChange compares. Past it
// the scope is indexed whole, so that a document with a long backlog costs one pass and not one read
// for each of its versions.
const ScopeVersionBound = 64

// ScopeChange says which sources of a document's scope can point elsewhere than when the scope was
// last settled. Its zero value names none.
type ScopeChange struct {
	// WholeBecause says why every source that names any question is read. It is empty where Names
	// says what changed.
	WholeBecause string
	Names        []string

	document string
	known    bool
	settled  scopeQuestions
	latest   scopeQuestions
}

type scopeQuestions struct {
	version int
	asks    map[string]string
}

// ReadScopeChange compares the questions of document doc with those that its scope was last settled
// against. A name changed where it leads to another ask than then, and where a version since has it and
// another has not: a source written between two such versions was indexed against the one it met. Read it
// before ScopeSources, so that a version which arrives between the two is left for the next comparison.
func ReadScopeChange(ctx context.Context, q store.Queryer, doc string) (ScopeChange, error) {
	change := ScopeChange{document: doc}
	var asks []byte
	switch err := q.QueryRow(ctx, `select version, questions from document_scope_questions where artifact_id = $1::uuid`, doc).
		Scan(&change.settled.version, &asks); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return ScopeChange{}, fmt.Errorf("read the questions that the scope of document %s was settled against: %w", doc, err)
	default:
		change.known = true
		if err := json.Unmarshal(asks, &change.settled.asks); err != nil {
			return ScopeChange{}, fmt.Errorf("decode the questions that the scope of document %s was settled against: %w", doc, err)
		}
	}
	meta, err := questionMap(ctx, q, nil, doc, defaultQuestionBlocksCache)
	if err != nil {
		return ScopeChange{}, err
	}
	change.latest = scopeQuestions{version: meta.version, asks: make(map[string]string, len(meta.Questions))}
	for name, ask := range meta.Questions {
		change.latest.asks[name] = ask.ID
	}

	since := change.latest.version - change.settled.version
	switch {
	case !change.known:
		change.WholeBecause = "its questions were never settled"
		return change, nil
	case since < 0:
		change.WholeBecause = "the settled version is above the latest"
		return change, nil
	case since > ScopeVersionBound:
		change.WholeBecause = fmt.Sprintf("more than %d versions since the settled one", ScopeVersionBound)
		return change, nil
	}
	changed := map[string]struct{}{}
	noteDifferences(changed, change.settled.asks, change.latest.asks)
	if since > 1 {
		var before map[string]string
		for number := change.settled.version + 1; number <= change.latest.version; number++ {
			stored, err := versions.Text(ctx, q, doc, number)
			switch {
			case errors.Is(err, versions.ErrCorruptVersion), errors.Is(err, pgx.ErrNoRows):
				change.WholeBecause = fmt.Sprintf("the text of version %d can't be read", number)
				return change, nil
			case err != nil:
				return ScopeChange{}, fmt.Errorf("read version %d of document %s: %w", number, doc, err)
			case stored.File:
				// The question map looks past a file to the text before it, so no source met one.
				continue
			}
			declared := map[string]string{}
			for _, block := range pmdoc.QuestionBlocks(stored.Text) {
				declared[block.ID] = block.CopiedFrom
			}
			if before != nil {
				noteDifferences(changed, before, declared)
			}
			before = declared
		}
	}
	change.Names = slices.Sorted(maps.Keys(changed))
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

// Empty says that no source of the scope can point elsewhere.
func (c ScopeChange) Empty() bool {
	return c.WholeBecause == "" && len(c.Names) == 0
}

// Reaches says whether a source whose text is body can point elsewhere.
func (c ScopeChange) Reaches(body string, origins text.Origins) bool {
	if c.WholeBecause != "" {
		return holdsQuestionCandidate(body, origins)
	}
	return CitesQuestions(body, origins, c.Names)
}

// Keep stores the questions that c read as the ones that the scope is settled against. Call it once
// every source that c reaches is indexed.
func (c ScopeChange) Keep(ctx context.Context, exec Execer) error {
	if c.known && c.Empty() && c.latest.version == c.settled.version {
		return nil
	}
	asks, err := json.Marshal(c.latest.asks)
	if err != nil {
		return fmt.Errorf("encode the questions of document %s: %w", c.document, err)
	}
	if _, err := exec.Exec(ctx, `
		insert into document_scope_questions (artifact_id, version, questions)
		select id, $2, $3::jsonb from artifacts where id = $1::uuid
		on conflict (artifact_id) do update set version = excluded.version, questions = excluded.questions
	`, c.document, c.latest.version, string(asks)); err != nil {
		return fmt.Errorf("store the questions that the scope of document %s is settled against: %w", c.document, err)
	}
	return nil
}
