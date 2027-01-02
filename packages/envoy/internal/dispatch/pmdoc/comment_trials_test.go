package pmdoc

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

const (
	commentTrialCases        = 600
	commentTrialPagesPerCase = 10
	commentTrialStream       = 7364
)

type commentTrials struct {
	Commit    string           `json:"commit"`
	Set       string           `json:"set"`
	Cases     []commentCase    `json:"cases"`
	Trials    []commentTrial   `json:"trials"`
	Rewritten []rewrittenState `json:"rewritten"`
}

type commentCase struct {
	Client uint64 `json:"client"`
	State  []byte `json:"state"`
	Write  []byte `json:"write"`
}

type commentTrial struct {
	Case int `json:"case"`
	Seed int `json:"seed"`
}

type rewrittenState struct {
	Shape      string           `json:"shape"`
	State      []byte           `json:"state"`
	Paragraphs [][]rewrittenRun `json:"paragraphs"`
}

type rewrittenRun struct {
	Text  string          `json:"text"`
	Marks crdt.Attributes `json:"marks"`
}

// TestCommentTrialWrites writes to COMMENT_TRIALS_OUT the documents, the server's writes and the
// pages that gen/comment-trials.ts plays. The writes of two commits compare only where they start
// from one state. In the set "second" that state depends on how the server wrote before, so
// COMMENT_TRIALS_FROM names the other commit's file, and the cases take their states from it.
func TestCommentTrialWrites(t *testing.T) {
	out, commit := os.Getenv("COMMENT_TRIALS_OUT"), os.Getenv("COMMENT_TRIALS_COMMIT")
	if out == "" || commit == "" {
		t.Skip("COMMENT_TRIALS_OUT or COMMENT_TRIALS_COMMIT unset; packages/envoy/scripts/comment-trials.sh runs this")
	}
	trials := commentTrials{Commit: commit, Set: os.Getenv("COMMENT_TRIALS_SET"), Rewritten: []rewrittenState{}}
	if !slices.Contains([]string{"first", "edges", "second"}, trials.Set) {
		t.Fatalf("COMMENT_TRIALS_SET is %q, want first, edges or second", trials.Set)
	}
	stored := make([][]byte, commentTrialCases)
	if from := os.Getenv("COMMENT_TRIALS_FROM"); from != "" && trials.Set == "second" {
		for index, other := range readCommentTrials(t, from, trials.Set).Cases {
			stored[index] = other.State
		}
	}
	for number := range commentTrialCases {
		trials.Cases = append(trials.Cases, newCommentCase(t, number, trials.Set, stored[number]))
	}
	for seed := range commentTrialCases * commentTrialPagesPerCase {
		trials.Trials = append(trials.Trials, commentTrial{Case: seed % commentTrialCases, Seed: seed})
	}
	if trials.Set == "first" {
		for _, shape := range []string{"words", "paragraphs"} {
			trials.Rewritten = append(trials.Rewritten, rewriteFiftyTimes(t, shape))
		}
	}
	encoded, err := json.Marshal(trials)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readCommentTrials(t *testing.T, path, set string) commentTrials {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var trials commentTrials
	if err := json.Unmarshal(raw, &trials); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if trials.Set != set || len(trials.Cases) != commentTrialCases {
		t.Fatalf("%s holds %d cases of the set %q, want %d of %q", path, len(trials.Cases), trials.Set, commentTrialCases, set)
	}
	return trials
}

func newCommentCase(t *testing.T, number int, set string, stored []byte) commentCase {
	t.Helper()
	random := rand.New(rand.NewPCG(uint64(number), commentTrialStream))
	paragraphs := make([]*Node, 12)
	for index := range paragraphs {
		paragraphs[index] = trialSentence(trialWords(random, 40))
	}
	first := trialParagraphs(paragraphs...)
	for index, paragraph := range first.Children {
		letters := lettersOf(paragraph)
		for comment := range 1 + random.IntN(3) {
			mark := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{
				ID: Some(fmt.Sprintf("c%d-%d-%d", number, index, comment)), By: Some("user:alice"),
			}}}
			from := random.IntN(len(letters) - 60)
			for at := from; at < from+4+random.IntN(56); at++ {
				letters[at].marks = append(slices.Clone(letters[at].marks), mark)
			}
		}
		paragraph.Children = runsOf(letters)
	}
	state := crdt.EncodeStateAsUpdateV1(writeTrialTree(t, nil, 7, first), nil)

	if set == "second" {
		rewritten := readTrialState(t, state)
		rewritePlaces(t, random, rewritten, true)
		rewritten = asStored(t, rewritten)
		if stored == nil {
			doc := trialDocument(t, crdt.EncodeStateAsUpdateV1(writeTrialTree(t, state, 900, rewritten), nil), 8)
			crdt.RunGC(doc)
			stored = crdt.EncodeStateAsUpdateV1(doc, nil)
		}
		if !readTrialState(t, stored).EqualWithBlockIDs(rewritten) {
			t.Fatalf("case %d: the state after the first rewrite reads as another document", number)
		}
		state = stored
	}

	want := readTrialState(t, state)
	rewritePlaces(t, random, want, set != "first")
	want = asStored(t, want)
	client := 1000 + random.Uint64N(1<<31)
	written := writeTrialTree(t, state, crdt.ClientID(client), want)
	return commentCase{
		Client: client,
		State:  state,
		Write:  crdt.EncodeStateAsUpdateV1(written, trialDocument(t, state, 1).StateVector()),
	}
}

func trialWords(random *rand.Rand, count int) [][]*Node {
	words := make([][]*Node, count)
	for index := range words {
		word := make([]byte, 3+random.IntN(7))
		for at := range word {
			word[at] = byte('a' + random.IntN(26))
		}
		switch form := random.IntN(24); {
		case form < 3:
			words[index] = runs(string(word), codeMark())
		case form == 3:
			words[index] = runs(string(word), linkMark(fmt.Sprintf("https://example.test/%s", word), Null[string]()))
		case form == 4:
			words[index] = runs(string(word), strongMark())
		default:
			words[index] = runs(string(word))
		}
	}
	return words
}

func trialSentence(words [][]*Node) *Node {
	return synthParagraph(joinedRuns("", runs("Part "), joinedRuns(" ", words...), runs("."))...)
}

func parseTrialText(t *testing.T, markdown string) *Node {
	t.Helper()
	return recordedWithIDs(t, markdown+"\n", counterBlockIDs())
}

func trialParagraphs(paragraphs ...*Node) *Node {
	doc := synthDoc(paragraphs...)
	ensureBlockIDs(doc, counterBlockIDs())
	return doc
}

type trialLetter struct {
	letter rune
	marks  []Mark
}

func lettersOf(paragraph *Node) []trialLetter {
	var letters []trialLetter
	for _, run := range paragraph.Children {
		for _, letter := range run.Text {
			letters = append(letters, trialLetter{letter, run.Marks})
		}
	}
	return letters
}

func runsOf(letters []trialLetter) []*Node {
	var runs []*Node
	for index, letter := range letters {
		if index == 0 || !marksEqual(letters[index-1].marks, letter.marks) {
			runs = append(runs, &Node{Type: "text", Marks: slices.Clone(letter.marks)})
		}
		runs[len(runs)-1].Text += string(letter.letter)
	}
	return runs
}

func rewritePlaces(t *testing.T, random *rand.Rand, tree *Node, atEdges bool) {
	t.Helper()
	for _, paragraph := range tree.Children {
		if random.IntN(3) == 0 {
			continue
		}
		letters := lettersOf(paragraph)
		for range 1 + random.IntN(3) {
			from, to := placeToRewrite(random, letters, atEdges)
			comments := commentsOverAll(letters[from:to])
			var next []trialLetter
			for _, letter := range lettersOf(trialSentence(trialWords(random, 1+random.IntN(10)))) {
				next = append(next, trialLetter{letter.letter, slices.Concat(letter.marks, comments)})
			}
			letters = slices.Concat(letters[:from], next, letters[to:])
		}
		paragraph.Children = runsOf(letters)
	}
}

func placeToRewrite(random *rand.Rand, letters []trialLetter, atEdges bool) (from, to int) {
	most := len(letters) * 3 / 5
	size := 3 + random.IntN(60)
	if random.IntN(4) == 0 {
		size = most
	}
	size = min(size, len(letters)-8)
	from = 1 + random.IntN(len(letters)-size-2)
	to = from + size
	if !atEdges {
		return from, to
	}
	edges := []int{0, len(letters)}
	for index := 1; index < len(letters); index++ {
		if !marksEqual(letters[index-1].marks, letters[index].marks) {
			edges = append(edges, index)
		}
	}
	moved := random.IntN(3)
	if moved != 1 {
		from = edges[random.IntN(len(edges))]
	}
	if moved != 0 {
		to = edges[random.IntN(len(edges))]
	}
	from, to = min(from, to), max(from, to)
	if to-from > most {
		if moved == 1 {
			from = to - most
		} else {
			to = from + most
		}
	}
	return from, to
}

func commentsOverAll(letters []trialLetter) []Mark {
	if len(letters) == 0 {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(letters[0].marks), func(mark Mark) bool {
		return mark.Type != "proofComment" || slices.ContainsFunc(letters, func(letter trialLetter) bool {
			return !slices.ContainsFunc(letter.marks, func(other Mark) bool { return marksEqual([]Mark{other}, []Mark{mark}) })
		})
	})
}

func trialDocument(t *testing.T, state []byte, client crdt.ClientID) *crdt.Doc {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(client), crdt.WithFormatCleanup(false))
	if state != nil {
		if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
			t.Fatal(err)
		}
	}
	return doc
}

func readTrialTree(t *testing.T, doc *crdt.Doc) *Node {
	t.Helper()
	tree, err := Read(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func readTrialState(t *testing.T, state []byte) *Node {
	t.Helper()
	return readTrialTree(t, trialDocument(t, state, 1))
}

func updateTrialTree(t *testing.T, state []byte, client crdt.ClientID, want *Node) *crdt.Doc {
	t.Helper()
	doc := trialDocument(t, state, client)
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, txn.GetXmlFragment("prosemirror"), want)
	}); err != nil {
		t.Fatal(err)
	}
	return doc
}

func asStored(t *testing.T, tree *Node) *Node {
	t.Helper()
	return readTrialTree(t, updateTrialTree(t, nil, 1, tree))
}

func writeTrialTree(t *testing.T, state []byte, client crdt.ClientID, want *Node) *crdt.Doc {
	t.Helper()
	doc := updateTrialTree(t, state, client, want)
	if !readTrialTree(t, doc).EqualWithBlockIDs(asStored(t, want)) {
		t.Fatal("the server's write reads back as another document")
	}
	return doc
}

func rewriteFiftyTimes(t *testing.T, shape string) rewrittenState {
	t.Helper()
	random := rand.New(rand.NewPCG(commentTrialStream, 3))
	paragraphs := make([][][]*Node, 330)
	for index := range paragraphs {
		paragraphs[index] = trialWords(random, 72)
	}
	tree := func() *Node {
		sentences := make([]*Node, len(paragraphs))
		for index, words := range paragraphs {
			sentences[index] = trialSentence(words)
		}
		return trialParagraphs(sentences...)
	}
	state := crdt.EncodeStateAsUpdateV1(writeTrialTree(t, nil, 7, tree()), nil)
	for rewrite := range 50 {
		for _, words := range paragraphs {
			length, from := len(words), 0
			if shape == "words" {
				length = len(words) * 3 / 5
				from = random.IntN(len(words) - length + 1)
			} else if random.IntN(5) >= 3 {
				continue
			}
			copy(words[from:from+length], trialWords(random, length))
		}
		doc := trialDocument(t, crdt.EncodeStateAsUpdateV1(writeTrialTree(t, state, crdt.ClientID(1000+rewrite), tree()), nil), 8)
		crdt.RunGC(doc)
		state = crdt.EncodeStateAsUpdateV1(doc, nil)
	}
	rewritten := rewrittenState{Shape: shape, State: state}
	for _, block := range updateTrialTree(t, nil, 1, tree()).GetXmlFragment("prosemirror").Children() {
		runs := []rewrittenRun{}
		for _, run := range block.(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText).ToDelta() {
			runs = append(runs, rewrittenRun{Text: run.Insert.(string), Marks: run.Attributes})
		}
		rewritten.Paragraphs = append(rewritten.Paragraphs, runs)
	}
	return rewritten
}
