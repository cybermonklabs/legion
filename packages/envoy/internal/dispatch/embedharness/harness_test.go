package embedharness

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The variables that configure a run of the harness, which packages/envoy/scripts/embed-harness.sh
// sets from its arguments. A measurement reads its settings here, in a test file: no server
// process reads any of them.
const (
	// harnessEnv turns TestEmbeddingHarness on, beside benchtime.DatabaseURLEnv, the copy.
	harnessEnv = "DISPATCH_EMBED_HARNESS"
	// fusionControlEnv and sampleControlEnv turn on the two controls that read a copy.
	fusionControlEnv = "DISPATCH_EMBED_HARNESS_FUSION_CONTROL"
	sampleControlEnv = "DISPATCH_EMBED_HARNESS_SAMPLE_CONTROL"

	setEnv         = "DISPATCH_EMBED_HARNESS_SET"
	outEnv         = "DISPATCH_EMBED_HARNESS_OUT"
	candidatesEnv  = "DISPATCH_EMBED_HARNESS_CANDIDATES"
	specRunesEnv   = "DISPATCH_EMBED_HARNESS_SPEC_RUNES"
	sampleEnv      = "DISPATCH_EMBED_HARNESS_SAMPLE"
	seedEnv        = "DISPATCH_EMBED_HARNESS_SEED"
	limitEnv       = "DISPATCH_EMBED_HARNESS_LIMIT"
	keywordsEnv    = "DISPATCH_EMBED_HARNESS_KEYWORDS"
	serverURLEnv   = "DISPATCH_EMBED_HARNESS_SERVER_URL"
	commitEnv      = "DISPATCH_EMBED_HARNESS_COMMIT"
	concurrencyEnv = "DISPATCH_EMBED_HARNESS_CONCURRENCY"
	fullEnv        = "DISPATCH_EMBED_HARNESS_FULL"
	runEnv         = "DISPATCH_EMBED_HARNESS_RUN"
	floorEnv       = "DISPATCH_EMBED_HARNESS_FLOOR"
	setIDEnv       = "DISPATCH_EMBED_HARNESS_SET_ID"
)

const (
	// defaultSampleSize is S, the size of the random sample of the corpus, in items: 50,000, the
	// first size the plan of dispatch://INFRA-5538 names. The sample control doubles it when the
	// harness's top 10 holds less than 0.8 of the head's (TestHarnessSampleControl).
	defaultSampleSize = 50000
	// nearestPerQuery is how many of each query's nearest items by the copy's current vectors the
	// sample holds: the near misses, without which a candidate is scored among easy negatives.
	nearestPerQuery = 50
	// defaultLimit is how many results a saved run keeps for a query: the limit the runner of
	// score_set.py asks a search for.
	defaultLimit       = 50
	defaultSeed        = "1"
	defaultConcurrency = 4
)

// harnessConfig is one run of the harness.
type harnessConfig struct {
	set        Set
	out        string
	candidates []Candidate
	// specRunes is the candidate lengths L of RC2: how many runes of its spec an issue's text
	// holds at text version 2.
	specRunes  []int
	sampleSize int
	seed       string
	limit      int
	// keywords is main's keyword-only saved run, nil for a run that fuses nothing, and viewer what
	// the caller who asked its searches may see (copyRunViewer), as whom the harness reads its
	// keyword lists.
	keywords    *SavedRun
	viewer      model.Viewer
	commit      string
	concurrency int
	signIn      SignIn
}

// envInt is the whole number above zero the variable name holds, and fallback where it is unset.
func envInt(t *testing.T, name string, fallback int) int {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	number, err := strconv.Atoi(value)
	if err != nil || number < 1 {
		t.Fatalf("%s=%q: expected a whole number above zero", name, value)
	}
	return number
}

// harnessConfigFromEnv reads a run's configuration from the variables embed-harness.sh sets. The
// candidate lengths default to the one length the head's own text of version 2 is cut at
// (embedding_issue_spec_runes), read from the database rig names.
func harnessConfigFromEnv(t *testing.T, rig harnessRig) harnessConfig {
	t.Helper()
	cfg := harnessConfig{
		out:         os.Getenv(outEnv),
		sampleSize:  envInt(t, sampleEnv, defaultSampleSize),
		seed:        cmp.Or(os.Getenv(seedEnv), defaultSeed),
		limit:       envInt(t, limitEnv, defaultLimit),
		commit:      os.Getenv(commitEnv),
		concurrency: envInt(t, concurrencyEnv, defaultConcurrency),
	}
	var err error
	if cfg.set, err = ReadSet(os.Getenv(setEnv)); err != nil {
		t.Fatalf("%s: %v", setEnv, err)
	}
	if info, err := os.Stat(cfg.out); err != nil || !info.IsDir() {
		t.Fatalf("%s=%q: expected the directory the saved runs go to", outEnv, cfg.out)
	}
	if cfg.candidates, err = ParseCandidates(os.Getenv(candidatesEnv)); err != nil {
		t.Fatalf("%s: %v", candidatesEnv, err)
	}
	for _, runes := range strings.Split(os.Getenv(specRunesEnv), ",") {
		if runes == "" {
			continue
		}
		length, err := strconv.Atoi(runes)
		if err != nil || length < 1 || slices.Contains(cfg.specRunes, length) {
			t.Fatalf("%s=%q: expected a comma-separated list of lengths, each a whole number above zero, once", specRunesEnv, os.Getenv(specRunesEnv))
		}
		cfg.specRunes = append(cfg.specRunes, length)
	}
	if len(cfg.specRunes) == 0 {
		var length int
		if err := rig.database.Pool.QueryRow(context.Background(), `select embedding_issue_spec_runes()`).Scan(&length); err != nil {
			t.Fatalf("read the length the head cuts an issue's spec at: %v", err)
		}
		cfg.specRunes = []int{length}
	}
	if path := os.Getenv(keywordsEnv); path != "" {
		keywords, err := ReadSavedRun(path)
		if err != nil {
			t.Fatalf("%s: %v", keywordsEnv, err)
		}
		if keywords.Header.Mode != ModeKeywordsOnly || keywords.Header.SetVersion != cfg.set.Version {
			t.Fatalf("%s: a %s run of set version %d, want a %s run of set version %d", keywordsEnv, keywords.Header.Mode, keywords.Header.SetVersion, ModeKeywordsOnly, cfg.set.Version)
		}
		cfg.keywords = &keywords
		if cfg.viewer, err = copyRunViewer(context.Background(), rig.database); err != nil {
			t.Fatal(err)
		}
	}
	cfg.signIn = signInFromEnv(t)
	return cfg
}

// signInFromEnv is the keyless Azure sign-in embed-harness.sh sets from its --azure arguments
// (SignInFromEnvironment).
func signInFromEnv(t *testing.T) SignIn {
	t.Helper()
	signIn, err := SignInFromEnvironment(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	return signIn
}

// compareItems orders items by kind, in Kinds' order, then by id.
func compareItems(a, b Item) int {
	return cmp.Or(cmp.Compare(slices.Index(Kinds[:], a.Kind), slices.Index(Kinds[:], b.Kind)), cmp.Compare(a.ID, b.ID))
}

// harnessSample is the sample of one run: its items with what a meaning list says of each, in
// kind and id order, the time search orders each by (itemFacts), and the passages of each
// windowed item at each text version.
type harnessSample struct {
	items    []RankedItem
	times    map[Item]time.Time
	one, two windowTexts
}

// issueKeys is the keys of the sample's issues, in order.
func (s harnessSample) issueKeys() []string {
	var keys []string
	for _, item := range s.items {
		if item.Kind == KindIssue {
			keys = append(keys, item.ID)
		}
	}
	return keys
}

// windowed is the sample's documents, comments, asks and messages with their passages of texts,
// one text version's; an item with no window at that version is left out.
func (s harnessSample) windowed(texts windowTexts) []SampleItem {
	var items []SampleItem
	for _, item := range s.items {
		if passages := texts[item.Item]; len(passages) > 0 {
			items = append(items, SampleItem{RankedItem: item, Passages: passages})
		}
	}
	return items
}

// issues is the sample's issues with their texts of passages (issuePassages); an issue with no
// text is left out.
func (s harnessSample) issues(passages map[string][]Passage) []SampleItem {
	var items []SampleItem
	for _, item := range s.items {
		if item.Kind != KindIssue {
			continue
		}
		if text := passages[item.ID]; len(text) > 0 {
			items = append(items, SampleItem{RankedItem: item, Passages: text})
		}
	}
	return items
}

// The parts of a run's sample, in the order buildSample takes them: an item that two parts hold is
// counted in the first.
const (
	partPooled = iota
	partNearest
	partRandom
	sampleParts
)

// kindCounts is counts, how many items of each kind in Kinds' order, as a log line gives it.
func kindCounts(counts [len(Kinds)]int) string {
	total, each := 0, make([]string, len(Kinds))
	for index, kind := range Kinds {
		total += counts[index]
		each[index] = fmt.Sprintf("%d %ss", counts[index], kind)
	}
	return fmt.Sprintf("%d items (%s)", total, strings.Join(each, ", "))
}

// buildSample builds the sample of a run, as RC3 of dispatch://INFRA-5538 says, of items of every
// kind: the pooled items of the tuning half's queries; each such query's nearestPerQuery nearest
// items by the copy's current vectors (nearestItems over copyCurrentSet), the query embedded by
// current, the candidate whose client is production's model; and a random sample of
// cfg.sampleSize items of the corpus (randomItems). It then reads each windowed item's passages
// at both text versions (windowPassages), and logs the counts the pull request states: each
// part's items by kind, and the passages at each text version.
//
// The sample is whole whatever kinds the head's meaning list ranks: each setup embeds all of it,
// and runHarness cuts each list of a setup to the kinds it ranks.
//
// A database that holds no current vectors has none to be near, and its sample is the pool and
// the random sample alone.
func buildSample(t *testing.T, ctx context.Context, rig harnessRig, cfg harnessConfig, queries []Query, current Candidate, client Client) harnessSample {
	t.Helper()
	chosen := map[Item]int{}
	choose := func(part int, item Item) {
		if _, held := chosen[item]; !held {
			chosen[item] = part
		}
	}
	for _, query := range queries {
		for key := range query.Pool {
			item, err := PoolItem(key)
			if err != nil {
				t.Fatalf("query %s: %v", query.ID, err)
			}
			choose(partPooled, item)
		}
	}
	read, held, err := copyCurrentSet(ctx, rig.database)
	if err != nil {
		t.Fatal(err)
	}
	if held {
		if read.Dimension != current.Size {
			t.Fatalf("the copy's current %s, and candidate %s, marked current, embeds at %d dimensions: it is not the model of the copy's vectors", read, current.Name, current.Size)
		}
		vectors, err := EmbedTexts(ctx, client, current.Size, queryTexts(queries), embed.InputQuery, NewPace(client.Limits()), cfg.concurrency)
		if err != nil {
			t.Fatalf("embed the queries for the copy's current vectors: %v", err)
		}
		ranked := make([]RankedQuery, len(queries))
		for index, query := range queries {
			ranked[index] = RankedQuery{Vector: vectors[index], Project: query.Project}
		}
		began := time.Now()
		nearest, rows, err := nearestItems(ctx, rig.database, read, ranked, nearestPerQuery)
		if err != nil {
			t.Fatalf("each query's nearest items by the copy's current vectors: %v", err)
		}
		for _, items := range nearest {
			for _, item := range items {
				choose(partNearest, item)
			}
		}
		t.Logf("each query's %d nearest items: read %d rows of the copy's current %s once, in %s", nearestPerQuery, rows, read, time.Since(began).Round(time.Second))
	}
	drawn, err := randomItems(ctx, rig.database, cfg.seed, cfg.sampleSize)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range drawn {
		choose(partRandom, item)
	}
	items := slices.SortedFunc(maps.Keys(chosen), compareItems)
	facts, times, err := itemFacts(ctx, rig.database.Pool, items)
	if err != nil {
		t.Fatal(err)
	}
	sample := harnessSample{times: times}
	var byPart [sampleParts][len(Kinds)]int
	for _, item := range items {
		if fact, held := facts[item]; held {
			sample.items = append(sample.items, fact)
			kind, _ := kindIndex(item.Kind)
			byPart[chosen[item]][kind]++
		}
	}
	windowed := make([]Item, 0, len(sample.items))
	for _, item := range sample.items {
		windowed = append(windowed, item.Item)
	}
	var unwindowed int
	sample.one, sample.two, unwindowed = windowPassages(t, ctx, rig, windowed)
	passages := func(texts windowTexts) (count int) {
		for _, list := range texts {
			count += len(list)
		}
		return count
	}
	t.Logf("the sample: %d items of the %d chosen, those the copy holds; pooled, %s; among each query's %d nearest by the copy's current vectors, %s more; of the random %d with seed %q, %s more; "+
		"%d passages at text version 1 and %d at text version 2; %d items the window arm wrote no window for",
		len(sample.items), len(items), kindCounts(byPart[partPooled]), nearestPerQuery, kindCounts(byPart[partNearest]), cfg.sampleSize, cfg.seed, kindCounts(byPart[partRandom]),
		passages(sample.one), passages(sample.two), unwindowed)
	return sample
}

// queryTexts is the text of each of queries, in order: what a client embeds as a query. It is
// never logged.
func queryTexts(queries []Query) []string {
	texts := make([]string, len(queries))
	for index, query := range queries {
		texts[index] = query.Text
	}
	return texts
}

// harnessSetup is one setup of a candidate: its label, the two rankings its meaning list is made
// of (the windowed kinds' and the issues'), how many windows each windowed item has at the text
// its windows were ranked at, which the head's own-window budget counts of a document or a
// comment, and what its saved runs' headers record.
type harnessSetup struct {
	label           string
	windows, issues *Ranking
	windowCounts    map[Item]int
	settings        map[string]any
}

// rows is the setup's meaning list of the query at index query over the items of kinds, across
// kinds, each row at the time search orders it by, as times holds it: the one place a list of a
// setup is cut to the kinds it ranks.
func (s harnessSetup) rows(query int, kinds []string, times map[Item]time.Time) []Row {
	rows := slices.DeleteFunc(MergeRows(s.windows.Rows(query), s.issues.Rows(query)), func(row Row) bool {
		return !slices.Contains(kinds, row.Kind)
	})
	for index := range rows {
		rows[index].UpdatedAt = times[rows[index].Item]
	}
	SortRows(rows)
	return rows
}

// ownWindows is what the head's own-window legs read of the documents and comments of the query
// at index query, as the setup ranks them: each one's nearest passage and how many windows it has.
func (s harnessSetup) ownWindows(query int) OwnWindows {
	own := OwnWindows{Nearest: map[Item]Row{}, Windows: s.windowCounts}
	for _, row := range s.rows(query, documentCommentKinds, nil) {
		own.Nearest[row.Item] = row
	}
	return own
}

// windowCounts is how many passages each windowed item of texts has: its windows at that text.
func windowCounts(texts windowTexts) map[Item]int {
	counts := make(map[Item]int, len(texts))
	for item, passages := range texts {
		counts[item] = len(passages)
	}
	return counts
}

// documentCommentKinds is the kinds of a setup's list of documents and comments
// (DocumentsCommentsLabel): the measure of their own those two kinds have, over the same sample,
// whatever kinds the setup's own list ranks.
var documentCommentKinds = []string{KindDocument, KindComment}

// runHarness is one run of the harness on the database rig names: it builds the sample
// (buildSample), embeds the tuning half's queries and the sample's passages through each
// candidate's client (NewClient, RankItems), at each text step the candidate is measured at, and
// writes two saved runs of score_set.py for each setup into cfg.out: its meaning list of the
// kinds the head's meaning list of the present ranks (meaningListKinds), and its list of the
// sample's documents and comments alone (DocumentsCommentsLabel). With main's keyword-only run it
// also writes each setup's meaning list fused with those answers (Fuse) at each fitted floor and
// at the control floor, the documents and comments of each query's body list taking their nearest
// passages and their counts of windows as the head's own-window legs take their windows
// (harnessSetup's ownWindows), and holds the control: at 1.01 the fused answer of every query is
// its keyword-only answer. Before any floor it reads, once for each query and as the caller of the
// keyword-only run (cfg.viewer), the query's keyword lists and conditions through the head's own
// bm25 read and the time and owner of each of its candidates (keywordAnswerOf). Before each
// setup's floors it tests the conditions of each query that writes an operator on the meaning rows
// of the setup's list that a fusion at the sweep's lowest floor can place (testConditions). It
// logs what those reads cost, and how many rows the conditions were tested on. It answers the path
// of each saved run by its label.
//
// The lists a setup fuses are of the sample. A keyword candidate that the sample does not hold has
// no meaning row and, a document or a comment the own-window walk reaches, spends none of its
// kind's window budget, and a document or a comment that is not among its kind's KindDepth nearest
// in the sample has no nearest window. A passage is ranked and counted whatever blocks it covers,
// where the head ranks and counts only the windows the reader may see every covered block of.
//
// A candidate's two window texts are each embedded once, and its issues once at text version 1
// and once at each candidate length, since an issue's text is all that differs between the
// setups of one window text.
func runHarness(t *testing.T, ctx context.Context, rig harnessRig, cfg harnessConfig) map[string]string {
	t.Helper()
	queries, listed := cfg.set.Tuning(), meaningListKinds(t)
	if len(queries) == 0 {
		t.Fatal("the set holds no query of the tuning half")
	}
	clients := make([]Client, len(cfg.candidates))
	current := -1
	for index, candidate := range cfg.candidates {
		client, err := NewClient(candidate, cfg.signIn)
		if err != nil {
			t.Fatal(err)
		}
		clients[index] = client
		if candidate.Current {
			current = index
		}
	}
	if current < 0 {
		t.Fatal("no candidate is marked current")
	}
	sample := buildSample(t, ctx, rig, cfg, queries, cfg.candidates[current], clients[current])
	var answers []KeywordAnswer
	if cfg.keywords != nil {
		// Each query's keyword lists, its candidates' times and owners and its conditions are read
		// once, here, before any floor: the keyword half of the fused answer is then one at every
		// floor.
		answers = make([]KeywordAnswer, len(queries))
		var reads int
		var took time.Duration
		statements := map[int]int{}
		for index, query := range queries {
			line, _ := cfg.keywords.Line(query.ID)
			answer, read, err := keywordAnswerOf(ctx, rig.database, cfg.viewer, query, line)
			if err != nil {
				t.Fatal(err)
			}
			answers[index] = answer
			if read.statements > 0 {
				reads++
				took += read.took
				statements[read.statements]++
			}
		}
		if reads > 0 {
			t.Logf("the reads of the keyword lists and their candidates: %d of %d queries read once each, in %s, %s a query; statements a query, by how many queries sent that many: %v",
				reads, len(queries), took.Round(time.Millisecond), (took / time.Duration(reads)).Round(time.Microsecond), statements)
		}
	}
	issueTexts := map[int]map[string][]Passage{}
	issuesAt := func(specRunes int) []SampleItem {
		if _, read := issueTexts[specRunes]; !read {
			passages, err := issuePassages(ctx, rig.database, sample.issueKeys(), specRunes)
			if err != nil {
				t.Fatal(err)
			}
			issueTexts[specRunes] = passages
		}
		return sample.issues(issueTexts[specRunes])
	}
	countsOne, countsTwo := windowCounts(sample.one), windowCounts(sample.two)
	sweep := append(FittedFloors(), ControlFloor)
	lowest := slices.Min(sweep).Value()
	var tested, tests int
	var testsTook time.Duration

	written := map[string]string{}
	for index, candidate := range cfg.candidates {
		if candidate.Steps == StepsNone {
			continue
		}
		client, pace, started := clients[index], NewPace(clients[index].Limits()), time.Now()
		vectors, err := EmbedTexts(ctx, client, candidate.Size, queryTexts(queries), embed.InputQuery, pace, cfg.concurrency)
		if err != nil {
			t.Fatalf("candidate %s: embed the queries: %v", candidate.Name, err)
		}
		ranked := make([]RankedQuery, len(queries))
		for at, query := range queries {
			ranked[at] = RankedQuery{Vector: vectors[at], Project: query.Project}
		}
		rank := func(what string, items []SampleItem) *Ranking {
			ranking, err := NewRanking(ranked)
			if err != nil {
				t.Fatalf("candidate %s: %v", candidate.Name, err)
			}
			count := 0
			for _, item := range items {
				count += len(item.Passages)
			}
			began := time.Now()
			if err := RankItems(ctx, client, candidate.Size, ranking, items, pace, cfg.concurrency, nil); err != nil {
				t.Fatalf("candidate %s: %s: %v", candidate.Name, what, err)
			}
			t.Logf("candidate %s: embedded %s, %d items in %d passages, in %s", candidate.Name, what, len(items), count, time.Since(began).Round(time.Second))
			return ranking
		}
		settings := func(text, issueText string) map[string]any {
			return map[string]any{
				"candidate": candidate.Name, "kind": candidate.Kind, "size": candidate.Size,
				"passage_text": text, "issue_text": issueText, "sample": cfg.sampleSize, "seed": cfg.seed,
			}
		}
		var setups []harnessSetup
		windowsTwo := rank("the passages at text version 2", sample.windowed(sample.two))
		if candidate.Steps == StepsAll {
			issuesOne := rank("the issues at text version 1", issuesAt(0))
			windowsOne := rank("the passages at text version 1", sample.windowed(sample.one))
			setups = append(setups,
				harnessSetup{label: TextOneLabel(candidate.Name), windows: windowsOne, issues: issuesOne, windowCounts: countsOne, settings: settings("1", "1")},
				harnessSetup{label: ContextLabel(candidate.Name), windows: windowsTwo, issues: issuesOne, windowCounts: countsTwo, settings: settings("2", "1")})
		}
		for _, specRunes := range cfg.specRunes {
			issues := rank(fmt.Sprintf("the issues at text version 2 and %d runes of the spec", specRunes), issuesAt(specRunes))
			setups = append(setups, harnessSetup{
				label: LengthLabel(candidate.Name, specRunes), windows: windowsTwo, issues: issues, windowCounts: countsTwo,
				settings: settings("2", "2 at "+strconv.Itoa(specRunes)+" runes of the spec"),
			})
		}
		for _, setup := range setups {
			write := func(label string, kinds []string, floor *Floor, results func(query int) []RunResult) {
				recorded := maps.Clone(setup.settings)
				recorded["item_kinds"] = kinds
				if floor != nil {
					recorded["floor"], recorded["keywords_run"] = floor.String(), cfg.keywords.Header.Label
				}
				run := AnswerRun(RunSpec{
					Label: label, SetVersion: cfg.set.Version, Limit: cfg.limit, Commit: cfg.commit,
					Settings: recorded, StartedAt: started, EndedAt: time.Now(),
				}, queries, results)
				path := filepath.Join(cfg.out, label+".jsonl.gz")
				if err := WriteSavedRun(path, run); err != nil {
					t.Fatal(err)
				}
				written[label] = path
			}
			lists := make([][]Row, len(queries))
			for query := range queries {
				lists[query] = setup.rows(query, listed, sample.times)
			}
			write(setup.label, listed, nil, func(query int) []RunResult { return MeaningResults(lists[query], cfg.limit) })
			write(DocumentsCommentsLabel(setup.label), documentCommentKinds, nil, func(query int) []RunResult {
				return MeaningResults(setup.rows(query, documentCommentKinds, sample.times), cfg.limit)
			})
			if answers == nil {
				continue
			}
			// The conditions of each query that writes an operator, tested on the meaning rows of
			// this list a fusion at the sweep's lowest floor can place, which hold those of every
			// floor of it (meaningPlaces).
			for query := range queries {
				began := time.Now()
				checked, err := testConditions(ctx, rig.database, &answers[query], meaningPlaces(lists[query], lowest))
				if err != nil {
					t.Fatalf("%s, query %s: %v", setup.label, queries[query].ID, err)
				}
				if checked > 0 {
					tested, tests, testsTook = tested+checked, tests+1, testsTook+time.Since(began)
				}
			}
			owns := make([]OwnWindows, len(queries))
			for query := range queries {
				owns[query] = setup.ownWindows(query)
			}
			for _, floor := range sweep {
				write(FloorLabel(setup.label, floor), listed, &floor, func(query int) []RunResult {
					return FusedResults(Fuse(answers[query], lists[query], owns[query], floor.Value()), cfg.limit)
				})
			}
			// cc-floor's negative control: above any similarity no meaning row is ranked, so the
			// fused answer is the keyword-only answer, hit for hit.
			for query := range queries {
				fused := FusedResults(Fuse(answers[query], lists[query], owns[query], ControlFloor.Value()), cfg.limit)
				keyword := answers[query].Hits[:min(len(answers[query].Hits), cfg.limit)]
				if !slices.EqualFunc(fused, keyword, func(a, b RunResult) bool { return a.Item() == b.Item() }) {
					t.Errorf("%s, query %s: at the floor %s the fused answer is not the keyword-only answer: the harness does not apply the floor, or does not fuse as the head does",
						setup.label, queries[query].ID, ControlFloor)
				}
			}
		}
		t.Logf("candidate %s: wrote %d setups in %s", candidate.Name, len(setups), time.Since(started).Round(time.Second))
	}
	if len(written) == 0 {
		t.Fatal("no candidate is measured: every candidate has steps=none")
	}
	if tests > 0 {
		t.Logf("the conditions tests of the meaning rows a fusion can place: %d rows tested in %d statements, in %s", tested, tests, testsTook.Round(time.Millisecond))
	}
	return written
}

// TestEmbeddingHarness is the harness of dispatch://INFRA-5538 (RC3, RC7; the checks cc-models
// and cc-floor): a measurement on a copy of the corpus, which packages/envoy/scripts/
// embed-harness.sh runs as a named script of a copy run. It runs only with DISPATCH_EMBED_HARNESS=1
// and the copy's database URL, so CI never runs it.
func TestEmbeddingHarness(t *testing.T) {
	// Not parallel: a measurement on a copy, which embeds through model services at their quota.
	if os.Getenv(harnessEnv) != "1" {
		t.Skip(harnessEnv + "=1 runs the embedding harness on the copy " + benchtime.DatabaseURLEnv + " names (scripts/embed-harness.sh); CI leaves both unset")
	}
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name a copy of the corpus (scripts/embed-harness.sh)")
	}
	rig := openCopy(t, databaseURL, os.Getenv(serverURLEnv))
	cfg := harnessConfigFromEnv(t, rig)
	written := runHarness(t, context.Background(), rig, cfg)
	t.Logf("the harness wrote %d saved runs of set version %d into %s, each of the tuning half's %d queries", len(written), cfg.set.Version, cfg.out, len(cfg.set.Tuning()))
}
