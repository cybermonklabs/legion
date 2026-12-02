package textversionstest

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ProductionKind is one kind of item of production's keyword table, as INFRA's controller read it
// for dispatch://INFRA-7359 (dispatch://INFRA-7359/comment/4405eb35-e0a8-4a72-b133-727c3650b0c8,
// its block 3, read 2026-12-02T00:46:30Z): the rows, the items they are versions of, and the
// bytes of their body and search columns as stored (sum of pg_column_size).
type ProductionKind struct {
	Kind                   string
	Rows, Items            int
	BodyBytes, SearchBytes int64
}

// BytesARow is the kind's bytes of body and search a row.
func (k ProductionKind) BytesARow() float64 {
	return float64(k.BodyBytes+k.SearchBytes) / float64(k.Rows)
}

// RowsAnIssue is the kind's rows for each issue of production (Production's issue items).
func (k ProductionKind) RowsAnIssue() float64 {
	return float64(k.Rows) / float64(Production[0].Items)
}

// Production is production's keyword table by kind, the issues first: 18,531 bytes an issue row,
// 2,396 a comment row, 2,287 an ask row and 1,982 a message row.
var Production = []ProductionKind{
	{Kind: "issue", Rows: 110_761, Items: 16_958, BodyBytes: 14_009_678, SearchBytes: 2_038_488_807},
	{Kind: "comment", Rows: 271_557, Items: 269_480, BodyBytes: 280_008_780, SearchBytes: 370_694_271},
	{Kind: "ask", Rows: 28_403, Items: 13_303, BodyBytes: 28_856_686, SearchBytes: 36_106_125},
	{Kind: "message", Rows: 31_857, Items: 31_820, BodyBytes: 26_598_782, SearchBytes: 36_546_530},
}

// ProductionRetitleRows is the issue rows of production an issue.updated started, of its 110,761
// (the same read, its block 5): the rest are one issue.created an issue and the artifact.version
// rows of their primary documents' versions.
const ProductionRetitleRows = 2_165

// ProductionRecomposed and ProductionRecomposeSample are a 5 % sample of production's issue rows
// (5,627, each naming a spec version with a document vector) and those of them whose vector equals
// ts_filter(search, '{a}') || setweight(artifact_versions.search, 'C') (5,230), as INFRA's
// controller read them (dispatch://INFRA-7359/comment/fd0a2732-ca1a-40d2-b519-b281268c44ec, read
// 2026-12-02T01:28:22Z): 7.1 % do not recompose.
const (
	ProductionRecomposed      = 5_230
	ProductionRecomposeSample = 5_627
)

// ProductionShape is what WriteProductionShape wrote that a test needs to know.
type ProductionShape struct {
	// Issues is each issue it wrote, in number order.
	Issues []ShapeIssue
	// Differing is each spec version whose stored document vector (artifact_versions.search) it
	// wrote apart from what the trigger makes now, as an older trigger wrote 7.1 % of
	// production's: the trigger's vector less its first lexeme, so the issue row that names it
	// does not recompose from it.
	Differing []SpecVersion
	// Halved is the spec version whose words, with its issue's key and title, pass the bytes one
	// tsvector holds, so issue_search_vector halves it and the issue row holds the first half of its
	// words where the document vector holds them all; NoMarkdown is the spec version with no
	// markdown, whose document vector is null. A later version of its issue replaces each.
	Halved, NoMarkdown SpecVersion
	// Events is how many events it appended, the last of them LastEvent.
	Events    int
	LastEvent int64
}

// ShapeIssue is an issue WriteProductionShape wrote.
type ShapeIssue struct {
	WrittenIssue
	// LatestTitle is the issue's title as its latest issue version holds it, which a retitle
	// changes; WrittenIssue.Title is the title it was created with.
	LatestTitle string
	// SpecVersions is how many versions of its primary document it wrote, the latest one's
	// number, and Markdown the markdown of the latest one with markdown.
	SpecVersions int
	Markdown     string
	// LatestEvent is the event that started the issue's latest version, which no later version
	// replaces.
	LatestEvent int64
}

// SpecVersion is a version of an issue's primary document.
type SpecVersion struct {
	Issue    string // the issue's key
	Artifact string // its primary document's id
	Number   int
}

// The fixture's own bounds and special issues.
const (
	// shapeSeed seeds every choice WriteProductionShape makes, with its scale.
	shapeSeed = 7359
	// specMinBytes and specMaxBytes bound the markdown files the specs are made from, and
	// specLargeBytes splits them in two for the choice of each issue's file.
	specMinBytes   = 8 << 10
	specMaxBytes   = 200 << 10
	specLargeBytes = 20 << 10
	// halvedRepeats and halvedWords make the halved spec: one word said halvedRepeats times, whose
	// lexeme keeps 256 positions, then halvedWords distinct words, w000001 onwards. Its vector's
	// lexemes and positions come to 1,048,564 bytes, 11 under the 1,048,575 one tsvector holds
	// (migration 0087), so the document vector holds every word; with the issue's key and title
	// they pass it, so issue_search_vector halves the text, and its first half is the repeated
	// word alone. Its issue row stays small, and its document vector, 1.4 MB in memory, fails the
	// pass's size guard.
	halvedRepeats = 77_700
	halvedWords   = 87_337
	// titleRepeats is how many times a spec of repeatsTitleIssue says its title, past the 256
	// positions a lexeme keeps.
	titleRepeats = 300
)

// The issues that hold each special version, of the six every fixture has: the halved spec (its
// version 2), the spec version with no markdown (its version 2), a title change between two spec
// versions (after its version 2), specs that repeat the title's words, a title whose words stand
// next to each other only in the spec, and an ask block in the spec.
const (
	halvedIssue = iota + 1
	noMarkdownIssue
	retitledIssue
	repeatsTitleIssue
	adjacentIssue
	askBlockIssue
	shapeSpecials = askBlockIssue
)

// adjacentTitle is adjacentIssue's title, and adjacentParagraph the paragraph of its specs in which
// two of its words, apart in the title, stand next to each other.
const (
	adjacentTitle     = "Keys rotate before the signing audit"
	adjacentParagraph = "Each region's audit confirms that the signing keys rotate on time."
)

// askBlock is the ask block askBlockIssue's specs hold, which a document vector and an issue
// vector both leave out (search_document_text).
const askBlock = ":::ask{#rotation urgency=\"med\" multiple=\"false\"}\nShould the signing keys rotate before the audit?\n:::"

// shapeAnswered is the time of each answer the fixture's asks carry, fixed so the fixture is the
// same at each run.
var shapeAnswered = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// WriteProductionShape writes, in project ACME, which must be there (SeedProject), scale issues
// (at least six) whose keyword versions stand in production's ratios (Production): 6.5 versions
// an issue (its issue.created, an artifact.version of each later version of its primary
// document, and an issue.updated for 0.13 of them), and for each issue 16 comments, 1.9 messages
// and 0.8 asks of 2.1 versions each, a few comments and messages edited. It writes through the
// helpers the tests write with (InsertIssue, WrittenIssue.InsertVersion, AppendEvents), each issue
// event with the posts of its step in one transaction of its own, the issues' steps in turn, so
// each version starts at a time of its own.
//
// The specs are this repository's markdown files of 8 to 200 KB (skills/**/*.md and
// docs/**/*.md of the checkout), in sorted path order, each issue's version 1 a file and each
// later version an edit of the one before it (a paragraph replaced or added). Each issue's file
// is the next one, in an order the seed shuffles, of the large files (20 KB or more) while the
// issue rows written so far stand below production's 18,531 bytes a row, and of the small ones
// otherwise, so their bytes a row come near production's. The posts are paragraphs of the same
// files, about as long as production's posts. Each choice comes from one seed and scale, so a
// checkout and a scale give one fixture.
//
// Of the issue rows that name a spec version with a vector, 7.1 % do not recompose from it, as
// production's sample: its Differing versions, which it writes after the rest, and its Halved one.
// Its first six issues hold each special version the rule must keep: the halved spec, the spec
// version with no markdown, a title change between two spec versions, specs that repeat the
// title's words past the positions a lexeme keeps, a title whose words stand next to each other
// only in the spec, and an ask block.
func WriteProductionShape(t testing.TB, database *store.Store, broker *events.Broker, scale int) ProductionShape {
	t.Helper()
	if scale < shapeSpecials {
		t.Fatalf("the production shape needs at least %d issues, one for each special version; scale is %d", shapeSpecials, scale)
	}
	rng := rand.New(rand.NewPCG(shapeSeed, uint64(scale)))
	corpus := readSpecCorpus(t)
	plan := planShape(rng, scale)
	w := shapeWriter{t: t, database: database, broker: broker, rng: rng, corpus: corpus, plan: plan,
		issues: make([]ShapeIssue, scale+1), prior: make([]string, scale+1), retitles: make([]int, scale+1)}
	w.large, w.small = corpus.split(rng)

	rounds := 0
	for _, steps := range plan.steps {
		rounds = max(rounds, len(steps))
	}
	for round := range rounds {
		for n := 1; n <= scale; n++ {
			if round < len(plan.steps[n]) {
				w.writeStep(n, plan.steps[n][round])
			}
		}
	}
	w.shape.Issues = w.issues[1:]
	w.writeDiffering()
	return w.shape
}

// shapePlan is the fixture's issues' steps, each one transaction: steps[n] is issue n's, in order.
type shapePlan struct {
	steps [][]shapeStep
}

// shapeStep is one step of an issue: its issue event (issue.created, artifact.version or
// issue.updated) and the posts written after it in the same transaction.
type shapeStep struct {
	event string
	posts []shapePost
}

// shapePost is a post a step writes: its kind and how many versions it has after its first, each
// an edit of a comment or a message, or an ask's edit or answer.
type shapePost struct {
	kind  string
	edits int
}

// planShape lays out scale issues' steps from rng, in production's ratios (Production): how many
// spec versions each issue has, where the retitles fall, and which step of which issue writes
// each post.
func planShape(rng *rand.Rand, scale int) shapePlan {
	perIssue := func(rows int) int {
		return int(math.Round(float64(scale) * float64(rows) / float64(Production[0].Items)))
	}
	issue, comment, ask, message := Production[0], Production[1], Production[2], Production[3]
	// Each issue has at least two spec versions after its first, so a special one at version 2 is
	// replaced by version 3.
	specs := make([]int, scale+1)
	total := 0
	for n := 1; n <= scale; n++ {
		specs[n] = 2 + rng.IntN(8)
		total += specs[n]
	}
	for want := perIssue(issue.Rows - issue.Items - ProductionRetitleRows); total != want; {
		n := 1 + rng.IntN(scale)
		switch {
		case total > want && specs[n] > 2:
			specs[n]--
			total--
		case total < want:
			specs[n]++
			total++
		}
	}
	steps := make([][]shapeStep, scale+1)
	for n := 1; n <= scale; n++ {
		steps[n] = append(steps[n], shapeStep{event: "issue.created"})
		for range specs[n] {
			steps[n] = append(steps[n], shapeStep{event: "artifact.version"})
		}
	}
	// The retitled issue changes its title between its versions 2 and 3, the steps at 1 and 2;
	// each other retitle falls after a step of an issue that holds no special version, where there
	// is one.
	retitle := func(n, at int) {
		steps[n] = slices.Insert(steps[n], at, shapeStep{event: "issue.updated"})
	}
	retitle(retitledIssue, 2)
	for range max(1, perIssue(ProductionRetitleRows)) - 1 {
		n := retitledIssue
		if scale > shapeSpecials {
			n = shapeSpecials + 1 + rng.IntN(scale-shapeSpecials)
		}
		retitle(n, 1+rng.IntN(len(steps[n])))
	}
	place := func(kind string, items, edits int) {
		posts := make([]shapePost, items)
		for range edits {
			posts[rng.IntN(items)].edits++
		}
		for _, post := range posts {
			post.kind = kind
			n := 1 + rng.IntN(scale)
			step := &steps[n][rng.IntN(len(steps[n]))]
			step.posts = append(step.posts, post)
		}
	}
	commentItems, messageItems, askItems := perIssue(comment.Items), perIssue(message.Items), max(1, perIssue(ask.Items))
	place("comment", commentItems, max(1, perIssue(comment.Rows)-commentItems))
	place("message", messageItems, max(1, perIssue(message.Rows)-messageItems))
	place("ask", askItems, max(1, perIssue(ask.Rows)-askItems))
	return shapePlan{steps: steps}
}

// shapeWriter writes a planned fixture, one step at a time, and keeps what it wrote.
type shapeWriter struct {
	t        testing.TB
	database *store.Store
	broker   *events.Broker
	rng      *rand.Rand
	corpus   specCorpus
	plan     shapePlan
	// large and small are the corpus's files of each size, in the order the issues take them,
	// and taken how many of each the issues took.
	large, small           []specFile
	takenLarge, takenSmall int
	// rowBytes and rows are the bytes and the rows of the issue versions the issues' first spec
	// versions stand for, each issue's first version's bytes once for each of its versions.
	rowBytes, rows float64
	issues         []ShapeIssue
	// prior is each issue's markdown that its next spec version edits: its latest version's but
	// for a special one, which the next version does not edit. retitles is how many times each
	// issue's title changed, and posts how many posts the fixture wrote, whose ids it derives
	// from that count.
	prior    []string
	retitles []int
	posts    int
	shape    ProductionShape
}

// writeStep writes step of issue n in one transaction: its issue event, with the version of the
// primary document an artifact.version names, and its posts.
func (w *shapeWriter) writeStep(n int, step shapeStep) {
	t := w.t
	t.Helper()
	issue := &w.issues[n]
	var appended []model.Event
	var issueEvent int
	Commit(t, w.database, func(tx pgx.Tx) {
		switch step.event {
		case "issue.created":
			title, markdown := w.firstSpec(n)
			issue.WrittenIssue = InsertIssue(t, tx, n, title, markdown)
			issue.LatestTitle, issue.SpecVersions, issue.Markdown = title, 1, markdown
			w.prior[n] = markdown
			appended = append(appended, issue.Event("issue.created", title))
		case "artifact.version":
			issue.SpecVersions++
			appended = append(appended, w.specVersion(tx, issue))
		case "issue.updated":
			w.retitles[n]++
			issue.LatestTitle = fmt.Sprintf("%s, revision %d", issue.WrittenIssue.Title, w.retitles[n])
			appended = append(appended, issue.Event("issue.updated", issue.LatestTitle))
		}
		issueEvent = len(appended) - 1
		for _, post := range step.posts {
			appended = append(appended, w.postEvents(issue.WrittenIssue, post)...)
		}
		ids := AppendEvents(t, tx, w.broker, appended...)
		issue.LatestEvent = ids[issueEvent]
		w.shape.Events += len(ids)
		w.shape.LastEvent = ids[len(ids)-1]
	})
	if step.event == "issue.created" {
		w.measureFirstSpec(n)
	}
}

// firstSpec is issue n's title and its spec's version 1: the next file of the large or the small
// ones, as the bytes a row of the issues written so far stand against production's, with what a
// special issue's specs hold besides.
func (w *shapeWriter) firstSpec(n int) (title, markdown string) {
	var file specFile
	if (w.rows == 0 || w.rowBytes/w.rows < Production[0].BytesARow()) && len(w.large) > 0 || len(w.small) == 0 {
		file = w.large[w.takenLarge%len(w.large)]
		w.takenLarge++
	} else {
		file = w.small[w.takenSmall%len(w.small)]
		w.takenSmall++
	}
	title, markdown = file.title, file.markdown
	switch n {
	case repeatsTitleIssue:
		markdown += "\n\n" + strings.TrimSpace(strings.Repeat(title+". ", titleRepeats))
	case adjacentIssue:
		title, markdown = adjacentTitle, markdown+"\n\n"+adjacentParagraph
	case askBlockIssue:
		markdown += "\n\n" + askBlock
	}
	return title, markdown
}

// measureFirstSpec counts issue n's first version into the bytes a row of the issues written so
// far, once for each issue version n has: the bytes of its title and of the vector
// issue_search_vector makes of its key, its title and its spec's version 1.
func (w *shapeWriter) measureFirstSpec(n int) {
	t := w.t
	t.Helper()
	issue := w.issues[n]
	var bytes int64
	if err := w.database.Pool.QueryRow(t.Context(), `
		select pg_column_size($2::text) + pg_column_size(issue_search_vector($1, $2, a.markdown))
		  from artifact_versions a where a.artifact_id = $3::uuid and a.number = 1`,
		issue.Key, issue.Title, issue.Artifact).Scan(&bytes); err != nil {
		t.Fatalf("measure the first version of %s: %v", issue.Key, err)
	}
	versions := len(w.plan.steps[n])
	w.rowBytes += float64(bytes) * float64(versions)
	w.rows += float64(versions)
}

// specVersion writes issue's next spec version in tx and answers its artifact.version event: the
// halved spec or the version with no markdown where issue holds that special version, and
// otherwise an edit of the issue's prior markdown.
func (w *shapeWriter) specVersion(tx pgx.Tx, issue *ShapeIssue) model.Event {
	t := w.t
	t.Helper()
	number := issue.SpecVersions
	version := SpecVersion{Issue: issue.Key, Artifact: issue.Artifact, Number: number}
	switch {
	case issue.N == halvedIssue && number == 2:
		w.shape.Halved = version
		return issue.InsertVersion(t, tx, number, HalvedSpec())
	case issue.N == noMarkdownIssue && number == 2:
		w.shape.NoMarkdown = version
		const content = "%PDF-1.7 a spec version uploaded as a file, with no markdown"
		if _, err := tx.Exec(t.Context(), `
			insert into artifact_versions (artifact_id, number, content, mime, size, authors)
			values ($1::uuid, $2, $3, 'application/pdf', $4, '[]')`, issue.Artifact, number, []byte(content), len(content)); err != nil {
			t.Fatalf("insert version %d of %s's primary document, with no markdown: %v", number, issue.Key, err)
		}
		return issue.versionEvent(number, len(content))
	}
	markdown := w.corpus.edit(w.rng, w.prior[issue.N])
	w.prior[issue.N], issue.Markdown = markdown, markdown
	return issue.InsertVersion(t, tx, number, markdown)
}

// postEvents is the events of post on issue: its first, a comment.created, a message.created or
// an ask.opened, and an edit for each of its edits, or of an ask an ask.edited for each but the
// last of two or more, which is an ask.answered. Each body is paragraphs of the corpus.
func (w *shapeWriter) postEvents(issue WrittenIssue, post shapePost) []model.Event {
	w.posts++
	id := uuid.NewSHA1(uuid.NameSpaceOID, fmt.Appendf(nil, "production shape %d, post %d", len(w.issues)-1, w.posts)).String()
	switch post.kind {
	case "ask":
		question := w.corpus.body(w.rng, 300+w.rng.IntN(1100))
		out := []model.Event{issue.askEvent("ask.opened", id, question, nil)}
		for edit := range post.edits {
			if post.edits > 1 && edit == post.edits-1 {
				note := w.corpus.body(w.rng, 40)
				out = append(out, issue.askEvent("ask.answered", id, question,
					&model.AskAnswer{User: "alice", Selected: []string{"Rotate now"}, Text: &note, At: shapeAnswered}))
				continue
			}
			question = fmt.Sprintf("%s (edit %d)", question, edit+1)
			out = append(out, issue.askEvent("ask.edited", id, question, nil))
		}
		return out
	case "message":
		out := []model.Event{issue.postEvent("message.created", id, w.corpus.body(w.rng, 250+w.rng.IntN(1000)))}
		for range post.edits {
			out = append(out, issue.postEvent("message.edited", id, w.corpus.body(w.rng, 250+w.rng.IntN(1000))))
		}
		return out
	}
	out := []model.Event{issue.postEvent("comment.created", id, w.corpus.body(w.rng, 300+w.rng.IntN(1200)))}
	for range post.edits {
		out = append(out, issue.postEvent("comment.edited", id, w.corpus.body(w.rng, 300+w.rng.IntN(1200))))
	}
	return out
}

// writeDiffering writes, after the rest, the document vectors of the Differing spec versions: as
// many as bring the issue rows that do not recompose, with the halved one, to production's share
// (ProductionRecomposed of ProductionRecomposeSample) of the rows that name a spec version with a
// vector, chosen by the seed among the spec versions one issue row names. None is of the issues
// of the halved spec and of the version with no markdown, and none is a special issue's version 1,
// which holds what makes it special.
func (w *shapeWriter) writeDiffering() {
	t := w.t
	t.Helper()
	var rows int
	var candidates []SpecVersion
	for n := 1; n <= len(w.issues)-1; n++ {
		number := 0
		named := map[int]int{}
		for _, step := range w.plan.steps[n] {
			switch step.event {
			case "issue.created", "artifact.version":
				number++
			}
			named[number]++
			rows++
		}
		if n == halvedIssue || n == noMarkdownIssue {
			continue
		}
		for version := 1; version <= number; version++ {
			if named[version] == 1 && (n > shapeSpecials || version > 1) {
				candidates = append(candidates, SpecVersion{Issue: w.issues[n].Key, Artifact: w.issues[n].Artifact, Number: version})
			}
		}
	}
	rows-- // the row of the spec version with no markdown, which names no vector
	share := 1 - float64(ProductionRecomposed)/float64(ProductionRecomposeSample)
	differing := max(1, int(math.Round(float64(rows)*share))-1)
	if differing > len(candidates) {
		t.Fatalf("the production shape needs %d spec versions whose vector differs and has %d to choose from", differing, len(candidates))
	}
	for _, index := range w.rng.Perm(len(candidates))[:differing] {
		version := candidates[index]
		WriteDifferingSpecVector(t, w.database.Pool, version)
		w.shape.Differing = append(w.shape.Differing, version)
	}
	slices.SortFunc(w.shape.Differing, func(a, b SpecVersion) int {
		return strings.Compare(fmt.Sprintf("%s/%06d", a.Issue, a.Number), fmt.Sprintf("%s/%06d", b.Issue, b.Number))
	})
}

// Execer is what WriteDifferingSpecVector writes through: a store's pool, or a transaction a test
// holds.
type Execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// WriteDifferingSpecVector writes the stored document vector of version, through db, as one that
// differs from the vector issue_search_vector makes of its markdown: its first lexeme deleted, so
// no issue row that names the version recomposes from it, and the keyword table's pass keeps such
// a row whole. It fails t unless it wrote that one row, whose vector must hold a lexeme.
// WriteProductionShape writes its Differing versions so, and the search test of the API at a past
// time (TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce) one of its issues' spec
// versions.
func WriteDifferingSpecVector(t testing.TB, db Execer, version SpecVersion) {
	t.Helper()
	if tag, err := db.Exec(t.Context(), `
		update artifact_versions set search = ts_delete(search, (tsvector_to_array(search))[1])
		 where artifact_id = $1::uuid and number = $2 and length(search) > 0`, version.Artifact, version.Number); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write the differing document vector of %s's version %d: %v, %d rows", version.Issue, version.Number, err, tag.RowsAffected())
	}
}

// HalvedSpec is the halved spec's markdown (halvedRepeats, halvedWords): its document vector holds
// every word, and with any issue's key and a title that holds a word of its own,
// issue_search_vector halves it, so the issue row that names it holds its first half alone, the
// repeated word. WriteProductionShape writes it as its Halved version, and the search test of the
// API at a past time (TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce) as one of its
// issues' spec versions.
func HalvedSpec() string {
	var b strings.Builder
	b.Grow(halvedRepeats*9 + halvedWords*8)
	b.WriteString(strings.Repeat("rotation ", halvedRepeats))
	for word := 1; word <= halvedWords; word++ {
		fmt.Fprintf(&b, "w%06d ", word)
	}
	return strings.TrimSpace(b.String())
}

// specCorpus is the markdown files the fixture's specs are made from, and the paragraphs of them
// its edits and posts take.
type specCorpus struct {
	files      []specFile
	paragraphs []string
}

// specFile is one markdown file of the corpus: its title, its first heading or else its name, and
// its markdown.
type specFile struct {
	title, markdown string
}

// readSpecCorpus reads the corpus from the checkout: every file under skills and docs whose name
// ends .md and whose size is specMinBytes to specMaxBytes, in sorted path order, and of them each
// paragraph of prose of 200 to 1,600 bytes, in order.
func readSpecCorpus(t testing.TB) specCorpus {
	t.Helper()
	root := checkoutRoot(t)
	var paths []string
	for _, top := range []string{"skills", "docs"} {
		if err := filepath.WalkDir(filepath.Join(root, top), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".md") {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Size() >= specMinBytes && info.Size() <= specMaxBytes {
				paths = append(paths, path)
			}
			return nil
		}); err != nil {
			t.Fatalf("list the checkout's markdown under %s: %v", top, err)
		}
	}
	slices.Sort(paths)
	var corpus specCorpus
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		file := specFile{title: strings.TrimSuffix(filepath.Base(path), ".md"), markdown: string(markdown)}
		for _, line := range strings.Split(file.markdown, "\n") {
			if heading, ok := strings.CutPrefix(line, "# "); ok && strings.TrimSpace(heading) != "" {
				file.title = strings.TrimSpace(heading)
				break
			}
		}
		if runes := []rune(file.title); len(runes) > 120 {
			file.title = strings.TrimSpace(string(runes[:120]))
		}
		corpus.files = append(corpus.files, file)
		for _, paragraph := range strings.Split(file.markdown, "\n\n") {
			paragraph = strings.TrimSpace(paragraph)
			if len(paragraph) >= 200 && len(paragraph) <= 1_600 && !strings.Contains(paragraph, "```") &&
				!strings.HasPrefix(paragraph, "|") && !strings.HasPrefix(paragraph, "#") {
				corpus.paragraphs = append(corpus.paragraphs, paragraph)
			}
		}
	}
	if len(corpus.files) == 0 || len(corpus.paragraphs) == 0 {
		t.Fatalf("the checkout at %s holds %d markdown files of %d to %d bytes under skills and docs, and %d paragraphs of them; the production shape needs some",
			root, len(corpus.files), specMinBytes, specMaxBytes, len(corpus.paragraphs))
	}
	return corpus
}

// split is the corpus's large files (specLargeBytes or more) and its small ones, each in an order
// rng shuffles.
func (c specCorpus) split(rng *rand.Rand) (large, small []specFile) {
	for _, file := range c.files {
		if len(file.markdown) >= specLargeBytes {
			large = append(large, file)
		} else {
			small = append(small, file)
		}
	}
	rng.Shuffle(len(large), func(i, j int) { large[i], large[j] = large[j], large[i] })
	rng.Shuffle(len(small), func(i, j int) { small[i], small[j] = small[j], small[i] })
	return large, small
}

// edit is markdown with one edit rng chooses: a paragraph of it replaced by one of the corpus, or
// one of the corpus added between two of its paragraphs.
func (c specCorpus) edit(rng *rand.Rand, markdown string) string {
	paragraphs := strings.Split(markdown, "\n\n")
	paragraph := c.paragraphs[rng.IntN(len(c.paragraphs))]
	if rng.IntN(2) == 0 && len(paragraphs) > 1 {
		paragraphs[rng.IntN(len(paragraphs))] = paragraph
	} else {
		paragraphs = slices.Insert(paragraphs, rng.IntN(len(paragraphs)+1), paragraph)
	}
	return strings.Join(paragraphs, "\n\n")
}

// body is a post's body of at least size bytes: paragraphs of the corpus in order, from one rng
// chooses.
func (c specCorpus) body(rng *rand.Rand, size int) string {
	var b strings.Builder
	for index := rng.IntN(len(c.paragraphs)); b.Len() < size; index = (index + 1) % len(c.paragraphs) {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(c.paragraphs[index])
	}
	return b.String()
}

// checkoutRoot is the directory of the checkout the test runs in: the nearest one above the
// test's own directory that holds a repository (.jj or .git, a directory or a worktree's file)
// and the skills and docs directories the corpus is read from.
func checkoutRoot(t testing.TB) string {
	t.Helper()
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("read the test's own directory: %v", err)
	}
	exists := func(path string, directory bool) bool {
		info, err := os.Stat(path)
		return err == nil && (!directory || info.IsDir())
	}
	for directory := here; ; {
		if (exists(filepath.Join(directory, ".jj"), true) || exists(filepath.Join(directory, ".git"), false)) &&
			exists(filepath.Join(directory, "skills"), true) && exists(filepath.Join(directory, "docs"), true) {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no checkout holding skills and docs above %s", here)
		}
		directory = parent
	}
}
