package refs

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// oracleKeys is every issue key's shape a text writes, the keys the oracle makes issues of so
// that the real resolver resolves each one.
var oracleKeys = regexp.MustCompile(`[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*`)

// oracleSample is up to most texts of the predicate corpus that write no `#`, taken at a fixed
// stride: a `#id` resolves only against a document's question blocks, which a comment of the
// oracle's has none of, so the oracle compares the keys and addresses alone.
func oracleSample(most int) []string {
	var keyed []string
	for _, body := range predicateCorpus() {
		if !strings.Contains(body, "#") && strings.ContainsFunc(body, func(r rune) bool { return r >= 'A' && r <= 'Z' }) {
			keyed = append(keyed, body)
		}
	}
	stride := max(1, len(keyed)/most)
	var sample []string
	for index := 0; index < len(keyed) && len(sample) < most; index += stride {
		sample = append(sample, keyed[index])
	}
	return sample
}

// The seed's parse (OneSourceCodeRuleMoves) owes a text exactly where the real indexer stores
// different edges under the code rule than the rule before read: over a sample of the predicate
// corpus, with an issue made for every key the sample writes, each text is stored as a comment and
// indexed by the forms drain (ReindexOwed, this build's rule, through the database's resolver and
// write path), and its stored edges are compared with what the rule before read of the same text
// through the same resolver (mentions.Mentions with no code rule, its text.Refs). The seed owes
// the text where, and only where, the two differ. This oracle shares no resolver with the seed's
// parse, which counts every candidate as resolved, and reads the indexer's own stored rows, so a
// difference between the seed and what the drain would write fails it.
//
// The control is a seed that owed every text holding a backtick: it disagrees with the stored
// edges on texts of the sample, so the comparison can fail.
func TestTheSeedsParseAgreesWithTheRealIndexersStoredEdges(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	ctx := context.Background()
	sample := oracleSample(2500)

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
	moved, backtickDisagrees := 0, 0
	for index, body := range sample {
		id := ids[index]
		var before []string
		for _, ref := range text.Refs(mustMentions(t, body, NewReader(ctx, tx, alice, "comment", id, testOrigins))) {
			before = append(before, ref.Kind+" "+ref.ID)
		}
		slices.Sort(before)
		before = slices.Compact(before)

		var at time.Time
		if err := tx.QueryRow(ctx, `
			insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)
			on conflict (kind, id) do update set enqueued_at = refs_forms_owed.enqueued_at
			returning enqueued_at`, id).Scan(&at); err != nil {
			t.Fatalf("owe comment %d: %v", index, err)
		}
		if indexed, err := ReindexOwed(ctx, tx, Owed{Queue: RefsFormsOwed, Kind: "comment", ID: id, EnqueuedAt: at}, testOrigins); err != nil || !indexed {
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
		}
		if strings.Contains(body, "`") != realMoves {
			backtickDisagrees++
		}
	}
	t.Logf("%d texts indexed: the code rule moved the stored edges of %d, and the seed's parse owes exactly those; a seed owing every text with a backtick disagrees on %d",
		len(sample), moved, backtickDisagrees)
	if moved < 300 {
		t.Fatalf("the code rule moved the stored edges of %d of %d texts, too few to hold the seed to the indexer", moved, len(sample))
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
