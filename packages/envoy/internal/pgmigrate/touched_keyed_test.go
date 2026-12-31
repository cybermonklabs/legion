package pgmigrate

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func touchedPatterns() []keyedPattern {
	patterns := slices.Clone(touchedIndexPatterns)
	for _, form := range touchedTablePatterns {
		patterns = append(patterns, form.pattern)
	}
	return patterns
}

const triggerAcrossIncompleteHead = "create trigger first after insert on ,; create trigger ; on public.t; create trigger next after delete on other;"

var keyedEdgeTexts = []driverText{
	{name: "word before keyword", text: "recreate index i on t (c); _lock table t; xupdate t set a = 1; create_index"},
	{name: "dot before keyword", text: "x.lock table t; x.create index i on t (c);"},
	{name: "upper case", text: "CREATE UNIQUE INDEX I ON ONLY T (C); DROP TABLE IF EXISTS A, B; TRUNCATE TABLE ONLY T, U;"},
	{name: "mixed case", text: "CrEaTe InDeX CoNcUrReNtLy If NoT ExIsTs i oN t (c); InSeRt InTo t vAlUeS (1);"},
	{name: "adjacent", text: "lock table tlock table u; lock table a, b, only c in access exclusive mode;"},
	{name: "overlapping candidates", text: "create index create index i on t (c); lock lock table t;"},
	{name: "keyword at the end", text: "select 1; lock"},
	{name: "keyword at the start", text: "lock table t in share mode"},
	{name: "triggers", text: "create trigger tr after insert on t for each row execute function f(); create or replace constraint trigger tr2 after update on only u; drop trigger if exists tr on t;"},
	{name: "trigger heads without an ON target", text: strings.Repeat("create trigger missing after insert on ,;\n", 512)},
	{name: "trigger match across an incomplete head", text: triggerAcrossIncompleteHead},
	{name: "updates", text: "update t set a = 1; update only u as x set b = 2; update v w set c = 3; update t"},
	{name: "deletes and inserts", text: "delete from only t where true; insert into s.t (a) values (1); delete from"},
	{name: "references", text: "create table t (a int references parent(id), b int references only other (id));"},
	{name: "policies", text: "create policy p on t using (true); alter policy p on t rename to q; drop policy if exists p on only t;"},
	{name: "indexes", text: "drop index concurrently if exists i; alter index if exists j rename to k; drop index"},
	{name: "quoted names", text: `lock table "Odd ""Name""", public."x" in exclusive mode; create index on "T" ("c");`},
	{name: "spaces", text: "lock\ttable\n\tt\r\nin access share mode;\fcreate\vindex i on t (c);"},
}

func TestKeyedMatchingFindsWhatEachPatternFindsOnEveryMigration(t *testing.T) {
	t.Parallel()
	dispatchTexts := migrationTexts(t, driverMigrations, "")
	cipherTexts := migrationTexts(t, driverCipherMigrations, "cipher/")
	if len(dispatchTexts) <= 600 || len(cipherTexts) < 77 {
		t.Fatalf("read %d Dispatch migration files and %d secrets-broker migration files, want more than 600 and at least 77 respectively", len(dispatchTexts), len(cipherTexts))
	}
	t.Logf("compared %d Dispatch and %d secrets-broker migration files", len(dispatchTexts), len(cipherTexts))
	texts := append(dispatchTexts, cipherTexts...)
	texts = append(texts, keyedEdgeTexts...)
	patterns := touchedPatterns()
	compared, keyed, matches, failures := 0, 0, 0, 0
	for _, text := range texts {
		var scrubbed strings.Builder
		readMigration(text.text, &scrubbed, nil, false)
		code := scrubbed.String()
		keyedText := keyedMatchText(code)
		if keyedText.ascii {
			keyed++
		}
		for _, pattern := range patterns {
			want := pattern.whole.FindAllStringSubmatch(code, -1)
			got := keyedText.findAllSubmatch(pattern)
			compared++
			matches += len(want)
			if !reflect.DeepEqual(got, want) {
				failures++
				if failures <= 20 {
					t.Errorf("%s, pattern %s: keyed matching found %q, the pattern over the whole text %q", text.name, pattern.whole, got, want)
				}
			}
		}
	}
	t.Logf("%d texts, %d of them read on the keyed path, %d comparisons, %d matches", len(texts), keyed, compared, matches)
	if keyed == 0 || matches == 0 {
		t.Fatalf("%d texts took the keyed path and the patterns matched %d times, so the comparison shows nothing", keyed, matches)
	}
}

func TestKeyedMatchingLeavesTextAboveASCIIToTheWholePattern(t *testing.T) {
	t.Parallel()
	patterns := touchedPatterns()
	for _, code := range []string{
		"in\u017fert into t values (1);",
		"LOC\u212a TABLE t;",
		"create index i on t (c); -- \u00e9t\u00e9",
		"update t set a = '\u00ff';",
	} {
		keyedText := keyedMatchText(code)
		if keyedText.ascii {
			t.Errorf("%q holds a byte above ASCII, and it took the keyed path", code)
		}
		for _, pattern := range patterns {
			if got, want := keyedText.findAllSubmatch(pattern), pattern.whole.FindAllStringSubmatch(code, -1); !reflect.DeepEqual(got, want) {
				t.Errorf("%q, pattern %s: found %q, the pattern over the whole text %q", code, pattern.whole, got, want)
			}
		}
	}
	code := "in\u017fert into t values (1);"
	insert := touchedTablePatterns[7].pattern
	forced := matchText{code: code, folded: strings.ToLower(code), ascii: true}
	if got, want := forced.findAllSubmatch(insert), insert.whole.FindAllStringSubmatch(code, -1); len(want) == 0 || reflect.DeepEqual(got, want) {
		t.Errorf("control: the keyed path on %q found %q and the pattern %q; the pattern's case folding above ASCII should find a match the keyed path cannot", code, got, want)
	}
}

func TestKeyedPatternsDeclareStartingKeywords(t *testing.T) {
	t.Parallel()
	for _, pattern := range touchedPatterns() {
		if len(pattern.keywords) == 0 {
			t.Errorf("pattern %s has no starting keywords", pattern.whole)
		}
		for _, keyword := range pattern.keywords {
			if keyword == "" || strings.ContainsFunc(keyword, func(r rune) bool { return r < 'a' || r > 'z' }) {
				t.Errorf("pattern %s has invalid starting keyword %q", pattern.whole, keyword)
			}
		}
	}
}

func TestKeyedMatchingFindsTriggerAcrossAnIncompleteHead(t *testing.T) {
	t.Parallel()
	want := [][]string{
		{"create trigger first after insert on ,; create trigger ; on public.t", "public.t"},
		{"create trigger next after delete on other", "other"},
	}
	if got := keyedMatchText(triggerAcrossIncompleteHead).findAllSubmatch(createTriggerPattern); !reflect.DeepEqual(got, want) {
		t.Errorf("trigger matches = %q, want %q", got, want)
	}
}
