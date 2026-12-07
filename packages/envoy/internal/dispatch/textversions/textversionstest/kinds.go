package textversionstest

import (
	"math/rand/v2"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// VersionKinds is what WriteVersionKinds wrote that a test needs to know.
type VersionKinds struct {
	// Issues is each issue it wrote, in number order.
	Issues []ShapeIssue
	// Differing is the spec version whose stored document vector (artifact_versions.search) it
	// wrote apart from what the trigger makes (WriteDifferingSpecVector), so the issue row that
	// names it does not recompose from it; NoMarkdown is the spec version with no markdown, whose
	// document vector is null; and Long is the spec version of about kindsLongBytes of distinct
	// words, whose issue row, once narrowed, holds the most bytes of vectors of the fixture's issue
	// rows. A later version of its issue replaces each.
	Differing, NoMarkdown, Long SpecVersion
}

// The issues of WriteVersionKinds, each holding the posts or one special version.
const (
	// kindsPostsIssue holds the fixture's posts (kindsPosts).
	kindsPostsIssue = iota + 1
	// kindsNoMarkdownIssue's version kindsReplaced has no markdown.
	kindsNoMarkdownIssue
	// kindsRetitledIssue changes its title after its version kindsRetitledAfter, so two of its
	// issue rows name that spec version.
	kindsRetitledIssue
	// kindsRepeatsTitleIssue's version 1 says its title titleRepeats times, past the 256 positions
	// a lexeme keeps.
	kindsRepeatsTitleIssue
	// kindsAdjacentIssue's title is adjacentTitle, and each of its versions holds
	// adjacentParagraph, in which two of the title's words, apart in it, stand next to each other.
	kindsAdjacentIssue
	// kindsAskBlockIssue's version 1 holds askBlock, which a document vector and an issue vector
	// both leave out.
	kindsAskBlockIssue
	// kindsLongIssue's version kindsReplaced is the long version (kindsLong).
	kindsLongIssue
	// kindsDifferingIssue's version kindsReplaced has the differing stored document vector.
	kindsDifferingIssue
	// kindsIssues is how many issues the fixture has, one for each of the above.
	kindsIssues = kindsDifferingIssue
)

// The fixture's versions and text.
const (
	// kindsSpecVersions is the versions of each issue's primary document: its issue.created's and
	// four later ones.
	kindsSpecVersions = 5
	// kindsReplaced is the number of the version with no markdown, of the long version and of the
	// differing one, each of which its issue's next version replaces.
	kindsReplaced = 2
	// kindsRetitledAfter is the spec version after which kindsRetitledIssue changes its title.
	kindsRetitledAfter = 3
	// kindsTitleWords and kindsSpecWords are the words of an issue's title and of the paragraph of
	// each of its short spec versions, so each issue's text takes kindsIssueWords of the
	// vocabulary (kindsPhrase).
	kindsTitleWords = 3
	kindsSpecWords  = 12
	kindsIssueWords = kindsTitleWords + kindsSpecVersions*kindsSpecWords
	// kindsLongBytes is the bytes of the long version's distinct words (kindsLong).
	kindsLongBytes = 16 << 10
)

// WriteVersionKinds writes, in project ACME, which must be there (SeedProject), kindsIssues issues
// of short specs whose issue rows hold each kind of version the keyword table's pass, the relation
// and the restore must handle, in a fraction of what WriteProductionShape costs, for a test that
// holds nothing to production's byte shape. Each issue has its issue.created and four later spec
// versions (kindsSpecVersions). It writes through the helpers the tests write with (InsertIssue,
// WrittenIssue.InsertVersion, AppendEvents), each issue event with the posts of its step in one
// transaction of its own, the issues' steps in turn as WriteProductionShape writes them, so each
// version starts at a time of its own.
//
// Each spec version is its issue's title as its first heading and a paragraph of words of its own
// (kindsShortSpec): the corpus's made-up words (kindsVocabulary), so each run writes the same text.
// Among the versions a later one replaces are each special version: the one with no markdown, two
// rows that name one spec version, the title's words repeated past the positions a lexeme keeps, a
// title whose words stand next to each other only in the spec, an ask block, the long version, and
// a differing stored document vector, which it writes after the rest, as WriteProductionShape
// writes its Differing ones. Issue ACME-1 also has a comment with an edit, a message, and an ask
// with an edit and an answer (kindsPosts).
func WriteVersionKinds(t Failer, database *store.Store, broker *events.Broker) VersionKinds {
	t.Helper()
	w := kindsWriter{t: t, database: database, broker: broker, vocabulary: kindsVocabulary(),
		issues: make([]ShapeIssue, kindsIssues+1)}
	steps := make([][]string, kindsIssues+1)
	rounds := 0
	for n := 1; n <= kindsIssues; n++ {
		steps[n] = kindsSteps(n)
		rounds = max(rounds, len(steps[n]))
	}
	for round := range rounds {
		for n := 1; n <= kindsIssues; n++ {
			if round < len(steps[n]) {
				w.writeStep(n, round, steps[n][round])
			}
		}
	}
	WriteDifferingSpecVector(t, database.Pool, w.kinds.Differing)
	w.kinds.Issues = w.issues[1:]
	return w.kinds
}

// WriteHalvedVersion writes, in project ACME, which must be there (SeedProject), issue ACME-n with
// a short spec as version 1 (kindsShortSpec), the halved spec (HalvedSpec) as version 2 and a short
// spec as version 3, each step, its issue event with the version it names, in one transaction of
// its own, and answers version 2. Its title holds words the halved spec does not (kindsTitle), so
// issue_search_vector halves that spec in the issue row that names it. The halved version is
// replaced, so the pass examines that row, and its parts pass the pass's size guard, so the pass
// keeps the row whole. Writing and filling it takes more than a second, so it is apart from
// WriteVersionKinds, for a test that holds the guard to write once.
func WriteHalvedVersion(t Failer, database *store.Store, broker *events.Broker, n int) SpecVersion {
	t.Helper()
	vocabulary := kindsVocabulary()
	title := kindsTitle(vocabulary, n)
	var issue WrittenIssue
	Commit(t, database, func(tx pgx.Tx) {
		issue = InsertIssue(t, tx, n, title, kindsShortSpec(vocabulary, n, title, 1))
		AppendEvents(t, tx, broker, issue.Event("issue.created", title))
	})
	Commit(t, database, func(tx pgx.Tx) {
		AppendEvents(t, tx, broker, issue.InsertVersion(t, tx, 2, HalvedSpec()))
	})
	Commit(t, database, func(tx pgx.Tx) {
		AppendEvents(t, tx, broker, issue.InsertVersion(t, tx, 3, kindsShortSpec(vocabulary, n, title, 3)))
	})
	return SpecVersion{Issue: issue.Key, Artifact: issue.Artifact, Number: 2}
}

// kindsSteps is the issue event of each step of issue n, in order: its issue.created, an
// artifact.version of each later spec version, and for kindsRetitledIssue an issue.updated after
// its version kindsRetitledAfter.
func kindsSteps(n int) []string {
	steps := []string{"issue.created"}
	for number := 2; number <= kindsSpecVersions; number++ {
		steps = append(steps, "artifact.version")
		if n == kindsRetitledIssue && number == kindsRetitledAfter {
			steps = append(steps, "issue.updated")
		}
	}
	return steps
}

// kindsWriter writes WriteVersionKinds' issues, one step at a time, and keeps what it wrote.
type kindsWriter struct {
	t          Failer
	database   *store.Store
	broker     *events.Broker
	vocabulary []string
	// issues is each issue as written so far, issues[n] issue n's.
	issues []ShapeIssue
	kinds  VersionKinds
}

// writeStep writes the step at round of issue n, whose issue event is event, in one transaction:
// that event, with the version of the primary document an artifact.version names, and the posts
// kindsPostsIssue writes at round.
func (w *kindsWriter) writeStep(n, round int, event string) {
	t := w.t
	t.Helper()
	issue := &w.issues[n]
	Commit(t, w.database, func(tx pgx.Tx) {
		var appended []model.Event
		switch event {
		case "issue.created":
			title := kindsTitle(w.vocabulary, n)
			if n == kindsAdjacentIssue {
				title = adjacentTitle
			}
			markdown := w.spec(n, title, 1)
			issue.WrittenIssue = InsertIssue(t, tx, n, title, markdown)
			issue.LatestTitle, issue.SpecVersions, issue.Markdown = title, 1, markdown
			appended = append(appended, issue.Event("issue.created", title))
		case "artifact.version":
			issue.SpecVersions++
			appended = append(appended, w.specVersion(tx, issue))
		case "issue.updated":
			issue.LatestTitle = issue.Title + ", revision 1"
			appended = append(appended, issue.Event("issue.updated", issue.LatestTitle))
		}
		if n == kindsPostsIssue {
			appended = append(appended, kindsPosts(issue.WrittenIssue, round)...)
		}
		issue.LatestEvent = AppendEvents(t, tx, w.broker, appended...)[0]
	})
}

// specVersion writes issue's next spec version in tx and answers its artifact.version event: the
// version with no markdown where issue holds it, and otherwise the version's markdown (spec). It
// keeps each special version it writes in w.kinds.
func (w *kindsWriter) specVersion(tx pgx.Tx, issue *ShapeIssue) model.Event {
	t := w.t
	t.Helper()
	version := SpecVersion{Issue: issue.Key, Artifact: issue.Artifact, Number: issue.SpecVersions}
	if version.Number == kindsReplaced {
		switch issue.N {
		case kindsNoMarkdownIssue:
			w.kinds.NoMarkdown = version
			return issue.insertNoMarkdownVersion(t, tx, version.Number)
		case kindsLongIssue:
			w.kinds.Long = version
		case kindsDifferingIssue:
			w.kinds.Differing = version
		}
	}
	issue.Markdown = w.spec(issue.N, issue.Title, version.Number)
	return issue.InsertVersion(t, tx, version.Number, issue.Markdown)
}

// spec is the markdown of version number of issue n, whose title is title: its short spec
// (kindsShortSpec), with what a special issue's version holds besides.
func (w *kindsWriter) spec(n int, title string, number int) string {
	markdown := kindsShortSpec(w.vocabulary, n, title, number)
	switch {
	case n == kindsRepeatsTitleIssue && number == 1:
		markdown += "\n\n" + strings.TrimSpace(strings.Repeat(title+". ", titleRepeats))
	case n == kindsAdjacentIssue:
		markdown += "\n\n" + adjacentParagraph
	case n == kindsAskBlockIssue && number == 1:
		markdown += "\n\n" + askBlock
	case n == kindsLongIssue && number == kindsReplaced:
		markdown += "\n\n" + kindsLong(w.vocabulary)
	}
	return markdown
}

// kindsPosts is the posts the step at round of issue writes after its issue event, the events
// postEvents writes for each kind: a comment and its edit at round 1, a message at round 2, and an
// ask, its edit and its answer at round 3. Their ids and bodies are fixed, so the fixture is the
// same at each run.
func kindsPosts(issue WrittenIssue, round int) []model.Event {
	id := func(post string) string {
		return uuid.NewSHA1(uuid.NameSpaceOID, []byte("version kinds, "+post)).String()
	}
	switch round {
	case 1:
		comment := id("comment")
		return []model.Event{
			issue.postEvent("comment.created", comment, "The verifiers read the old key until Monday."),
			issue.postEvent("comment.edited", comment, "The verifiers read the old key until Tuesday."),
		}
	case 2:
		return []model.Event{issue.postEvent("message.created", id("message"), "Can the rotation wait for the freeze to end?")}
	case 3:
		ask, question, note := id("ask"), "Rotate the signing keys now?", "Rotate them before the audit."
		return []model.Event{
			issue.askEvent("ask.opened", ask, question, nil),
			issue.askEvent("ask.edited", ask, question+" (edit 1)", nil),
			issue.askEvent("ask.answered", ask, question+" (edit 1)",
				&model.AskAnswer{User: "alice", Selected: []string{"Rotate now"}, Text: &note, At: shapeAnswered}),
		}
	}
	return nil
}

// kindsVocabulary is the words of the fixture's titles and specs: the corpus's made-up words
// (corpusWords), drawn from the seed generateSpecCorpus draws them from, so each run writes the
// same text. They are distinct, the shortest first.
func kindsVocabulary() []string {
	return corpusWords(rand.New(rand.NewPCG(shapeSeed, 0)))
}

// kindsTitle is issue n's title: the first kindsTitleWords of its words (kindsPhrase).
func kindsTitle(vocabulary []string, n int) string {
	return kindsPhrase(vocabulary, (n-1)*kindsIssueWords, kindsTitleWords)
}

// kindsShortSpec is version number of issue n's short spec: title as its first heading, then a
// sentence of kindsSpecWords of the issue's words, the version's own (kindsPhrase).
func kindsShortSpec(vocabulary []string, n int, title string, number int) string {
	at := (n-1)*kindsIssueWords + kindsTitleWords + (number-1)*kindsSpecWords
	return "# " + title + "\n\n" + kindsPhrase(vocabulary, at, kindsSpecWords) + "."
}

// kindsPhrase is count words of the vocabulary's first half from its word at on, wrapping past the
// half's end, the first capitalized. Each issue takes kindsIssueWords of them in number order, so
// the half's 2,500 words give each of the first 39 issues words of its own; the long version takes
// the second half (kindsLong), so it shares no word with them.
func kindsPhrase(vocabulary []string, at, count int) string {
	half := vocabulary[:len(vocabulary)/2]
	words := make([]string, count)
	for i := range words {
		words[i] = half[(at+i)%len(half)]
	}
	words[0] = strings.ToUpper(words[0][:1]) + words[0][1:]
	return strings.Join(words, " ")
}

// kindsLong is the long version's paragraph: the words of the vocabulary's second half in order,
// each once, until they hold kindsLongBytes. Its issue row, narrowed, keeps a lexeme of each
// without positions, and its document vector each with its position: on PostgreSQL 18 the two
// come to 46,203 bytes as the restore reads them (pg_column_size), and those of any other narrowed
// issue row of the fixture's, whose specs hold a few dozen distinct words, to at most 1,862. So a
// batch of the restore that holds this row alone can pass a byte bound that each other row keeps
// within.
func kindsLong(vocabulary []string) string {
	var b strings.Builder
	for _, word := range vocabulary[len(vocabulary)/2:] {
		if b.Len() >= kindsLongBytes {
			break
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(word)
	}
	return b.String()
}
