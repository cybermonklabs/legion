package refs

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/mentions"
)

// oracleKeys is every issue key's shape a text writes, the keys the oracle makes issues of so
// that the real resolver resolves each one.
var oracleKeys = regexp.MustCompile(`[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*`)

// oracleSample is up to most texts of the predicate corpus that write an issue key's shape and no
// `#`, and up to most of those that write a `#`, each taken at a fixed stride.
func oracleSample(most int) (keyed, hashed []string) {
	var keys, hashes []string
	for _, body := range predicateCorpus() {
		switch {
		case strings.Contains(body, "#"):
			hashes = append(hashes, body)
		case strings.ContainsFunc(body, func(r rune) bool { return r >= 'A' && r <= 'Z' }):
			keys = append(keys, body)
		}
	}
	stride := func(from []string) []string {
		step := max(1, len(from)/most)
		var taken []string
		for index := 0; index < len(from) && len(taken) < most; index += step {
			taken = append(taken, from[index])
		}
		return taken
	}
	return stride(keys), stride(hashes)
}

// oracleQuestions writes the primary spec of CORE-1 with a question block, and its ask, for every
// run a `#` names in the hashed texts and for that run with its trailing `_` and `-` cut, the two
// forms a `#id` may be read as (codeRuleMoves), and answers the question map the spec's scope
// reads, the one a comment on CORE-1 resolves its `#id`s against (scopeOf, questionMap).
func oracleQuestions(t *testing.T, tx pgx.Tx, hashed []string) map[string]text.Ref {
	t.Helper()
	ctx := context.Background()
	ids := map[string]bool{}
	for _, body := range hashed {
		for _, match := range hashIDs.FindAllStringSubmatch(body, -1) {
			for _, id := range []string{match[1], strings.TrimRight(match[1], "_-")} {
				if id != "" {
					ids[id] = true
				}
			}
		}
	}
	sorted := slices.Sorted(maps.Keys(ids))
	var markdown strings.Builder
	for _, id := range sorted {
		fmt.Fprintf(&markdown, ":::ask{#%s}\nWhich way for %s?\n:::\n\n", id, id)
	}
	// The blocks go in the document a comment on CORE-1 resolves its `#id`s against (scopeOf), the
	// spec the fixture holds or one this writes, at a version after its latest.
	var probe string
	if err := tx.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'probe')
		returning id::text`).Scan(&probe); err != nil {
		t.Fatalf("write the probe comment: %v", err)
	}
	scope, err := scopeOf(ctx, tx, nil, "comment", probe)
	if err != nil {
		t.Fatalf("read the scope of a comment on CORE-1: %v", err)
	}
	execAll(t, tx, []any{probe}, `delete from comments where id = $1::uuid`)
	spec := scope.Document
	if spec == "" {
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('CORE-1', 'CORE', 'oracle-spec', 'oracle-spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
			returning id::text`).Scan(&spec); err != nil {
			t.Fatalf("write the spec of CORE-1: %v", err)
		}
	}
	execAll(t, tx, []any{spec, markdown.String()}, `
		insert into artifact_versions (artifact_id, number, markdown)
		select $1::uuid, coalesce(max(number), 0) + 1, $2 from artifact_versions where artifact_id = $1::uuid`)
	for _, id := range sorted {
		execAll(t, tx, []any{id, spec}, `
			insert into asks (issue_key, author, question, block_id, block_artifact_id)
			values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which way?', $1, $2::uuid)`)
	}
	questions, err := questionMap(ctx, tx, nil, spec, defaultQuestionBlocksCache)
	if err != nil {
		t.Fatalf("read the spec's question map: %v", err)
	}
	return questions.Questions
}

// allResolve reports whether every run a `#` names in body, and that run cut of its trailing `_`
// and `-`, is a question of questions.
func allResolve(body string, questions map[string]text.Ref) bool {
	for _, match := range hashIDs.FindAllStringSubmatch(body, -1) {
		for _, id := range []string{match[1], strings.TrimRight(match[1], "_-")} {
			if _, found := questions[id]; id != "" && !found {
				return false
			}
		}
	}
	return true
}

// The seed's parse (OneSourceCodeRuleMoves) owes a text exactly where the real indexer stores
// different edges under the code rule than the rule before read: over a sample of the predicate
// corpus, with an issue made for every key the sample writes and a question block of CORE-1's
// spec for every `#id` it writes, each text is stored as a comment on CORE-1 and indexed by the
// forms drain (ReindexOwed, this build's rule, through the database's resolver and write path),
// and its stored edges are compared with what the rule before read of the same text through the
// same resolver (mentions.Mentions with no code rule, its text.Refs). The seed owes the text
// where, and only where, the two differ. This oracle shares no resolver with the seed's parse,
// which counts every candidate as resolved, and reads the indexer's own stored rows, so a
// difference between the seed and what the drain would write fails it. A text whose `#id` the
// spec's question map does not answer is left out, since the seed owes it on purpose (every
// candidate counts as resolved) and the stored edges cannot move.
//
// The controls: a seed that owed every text holding a backtick disagrees with the stored edges
// on texts of the sample, and the hashed texts' `#id`s resolve to asks in the stored edges, so
// a seed that read no `#id` would disagree too.
func TestTheSeedsParseAgreesWithTheRealIndexersStoredEdges(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	ctx := context.Background()
	keyed, hashed := oracleSample(1500)
	questions := oracleQuestions(t, tx, hashed)
	sample := slices.Clone(keyed)
	unresolved := 0
	for _, body := range hashed {
		if allResolve(body, questions) {
			sample = append(sample, body)
		} else {
			unresolved++
		}
	}

	projects := map[string]bool{"CORE": true}
	issues := map[string]bool{"CORE-1": true, "CORE-2": true}
	for _, body := range sample {
		for _, key := range oracleKeys.FindAllString(body, -1) {
			if issues[key] {
				continue
			}
			project, number, _ := strings.Cut(key, "-")
			if !projects[project] {
				createReferenceProject(t, tx, project)
				projects[project] = true
			}
			numbered, err := strconv.Atoi(number)
			if err != nil {
				t.Fatalf("number of key %q: %v", key, err)
			}
			execAll(t, tx, []any{key, project, numbered}, `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ($1, $2, $3, 'Oracle issue', '{"kind":"user","id":"alice"}', 'U')`)
			issues[key] = true
		}
	}

	rows, err := tx.Query(ctx, `
		insert into comments (issue_key, author, body)
		select 'CORE-1', '{"kind":"user","id":"alice"}', body from unnest($1::text[]) with ordinality as sample (body, n)
		order by n
		returning id::text`, sample)
	if err != nil {
		t.Fatalf("store the sample as comments: %v", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan a comment's id: %v", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(ids) != len(sample) {
		t.Fatalf("stored %d of %d comments: %v", len(ids), len(sample), err)
	}

	alice := model.Actor{Kind: "user", ID: "alice"}
	moved, backtickDisagrees, hashMoved, repeated, compared := 0, 0, 0, 0, 0
	for index, body := range sample {
		id := ids[index]
		var before []string
		for _, ref := range text.Refs(mustMentions(t, body, NewReader(ctx, tx, alice, "comment", id, testOrigins))) {
			before = append(before, ref.Kind+" "+ref.ID)
		}
		slices.Sort(before)
		// A text that writes one target twice, once in code and once out of it, keeps that
		// target's refs row whichever rule reads it while its block edges move, and the oracle
		// compares refs rows, so it is left out: the seed owes it rightly, for its blocks.
		if len(slices.Compact(slices.Clone(before))) != len(before) {
			repeated++
			continue
		}
		compared++

		var at time.Time
		if err := tx.QueryRow(ctx, `
			insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)
			on conflict (kind, id) do update set enqueued_at = refs_forms_owed.enqueued_at
			returning enqueued_at`, id).Scan(&at); err != nil {
			t.Fatalf("owe comment %d: %v", index, err)
		}
		if indexed, err := ReindexOwed(ctx, tx.Begin, Owed{Queue: RefsFormsOwed, Kind: "comment", ID: id, EnqueuedAt: at}, testOrigins); err != nil || !indexed {
			t.Fatalf("index comment %d %q = %v (%v), want it indexed", index, body, indexed, err)
		}
		stored := edgesFrom(t, tx, "comment", id)

		realMoves := !slices.Equal(before, stored)
		parsed, err := OneSourceCodeRuleMoves(body, testOrigins)
		if err != nil {
			t.Fatalf("parse %q: %v", body, err)
		}
		if parsed != realMoves {
			t.Fatalf("the seed owes %q = %t, but the indexer stores %v where the rule before read %v", body, parsed, stored, before)
		}
		if realMoves {
			moved++
			if strings.Contains(body, "#") && slices.ContainsFunc(before, func(ref string) bool { return strings.HasPrefix(ref, "ask ") }) {
				hashMoved++
			}
		}
		if strings.Contains(body, "`") != realMoves {
			backtickDisagrees++
		}
	}
	t.Logf("%d texts stored (%d keyed, %d with a `#id` the spec answers; %d left out whose `#id` it does not), %d compared and %d left out that write one target twice: the code rule moved the stored edges of %d, %d of them texts whose `#id` resolved to an ask, and the seed's parse owes exactly those; a seed owing every text with a backtick disagrees on %d",
		len(sample), len(keyed), len(sample)-len(keyed), unresolved, compared, repeated, moved, hashMoved, backtickDisagrees)
	if moved < 300 || hashMoved < 100 {
		t.Fatalf("the code rule moved the stored edges of %d of %d compared texts, %d of them with a resolved `#id`, too few to hold the seed to the indexer", moved, compared, hashMoved)
	}
	if backtickDisagrees == 0 {
		t.Fatal("a seed owing every text with a backtick agrees with the stored edges on every text: the comparison cannot fail")
	}
}

// mustMentions is mentions.Mentions of body through r, the rule before's reading: the whole scan,
// with no code rule (text.Indexed) over it.
func mustMentions(t *testing.T, body string, r mentions.Resolver) []text.Located {
	t.Helper()
	located, err := mentions.Mentions(body, testOrigins, r)
	if err != nil {
		t.Fatalf("scan %q: %v", body, err)
	}
	return located
}
