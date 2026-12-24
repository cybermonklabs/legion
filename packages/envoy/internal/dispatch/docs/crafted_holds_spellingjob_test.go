//go:build spellingjob

package docs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The decode-cap rows run again with each spelling slowed by 1 s, and the hold path's rows, each
// slowed past the real H (holdBound), which the Verification times them against. Each slows every
// spelling of the process (pmdoc.SlowSpellingsForTest), so none runs beside another test.

// The two decode-cap rows of c-round-trip, an insert into a document whose live history is within
// a few items of the decode cap, with no room open and with one open, run as an edit request, each
// spelling slowed by 1 s: the write is stored as those rows hold it, and its owner lock, summed over
// every hold, is held at most 250 ms longer than main holds it for the same write, judged on the
// median of decodeCapRounds paired rounds. Each round holds the head's write once and main's once
// in the same process tree, their order alternating from round to round with the head's first, so
// the machine's drift falls on both sides of a pair; one pair of single runs minutes apart is
// decided by the database's spread on the machine, not by the write. Main's hold comes from
// mainHoldOnce. The row prints each pair (JOBPAIR) beside each write's own line.
//
//nolint:paralleltest // it slows every spelling of the process (pmdoc.SlowSpellingsForTest) and records every spelling and owner-lock hold of it (recordJob: SpellingsForTest, OwnerLockHoldsForTest).
func TestJobRowTheDecodeCapRowsSlowed(t *testing.T) {
	record := recordJob(t)
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("room open=%t", open), func(t *testing.T) {
			row := map[bool]string{false: "decode-cap/closed", true: "decode-cap/open"}[open]
			differences := make([]time.Duration, 0, decodeCapRounds)
			for round := range decodeCapRounds {
				var headHeld, mainHeld time.Duration
				if round%2 == 0 {
					headHeld = decodeCapWrite(t, record, open)
					mainHeld = mainHoldOnce(t, row)
				} else {
					mainHeld = mainHoldOnce(t, row)
					headHeld = decodeCapWrite(t, record, open)
				}
				fmt.Printf("JOBPAIR %s round=%d head_first=%t head_hold_ms=%.1f main_hold_ms=%.1f\n", row, round+1, round%2 == 0,
					float64(headHeld.Microseconds())/1000, float64(mainHeld.Microseconds())/1000)
				differences = append(differences, headHeld-mainHeld)
			}
			slices.Sort(differences)
			if median := differences[len(differences)/2]; median > 250*time.Millisecond {
				t.Fatalf("the insert held its owner lock a median %s longer than main held it for the same write over %d paired rounds, past 250 ms", median, decodeCapRounds)
			}
		})
	}
}

// decodeCapRounds is how many paired rounds judge a decode-cap row.
const decodeCapRounds = 5

// decodeCapWrite runs one decode-cap row's write in a new document, with a room open where open
// says so, checks that it is stored as the row holds it, and answers its owner-lock holds summed.
func decodeCapWrite(t *testing.T, record *jobRecord, open bool) time.Duration {
	t.Helper()
	service, artifactID, logs, registry := craftedService(t)
	inserted := parsed(t, "Inserted.\n").Children[0]
	written := nearCapHistory(t, service, artifactID, insertRoom(t, inserted))
	if open {
		liveTree(t, service, artifactID)
	}
	head := historyHeadOf(t, service, artifactID)
	restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(time.Second))
	defer restore()
	record.take()
	started := time.Now()
	tries := editRequest(t, service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted.\n"}}, nil)
	took := time.Since(started)
	restore()
	holds, spellings := record.take()
	var spans []string
	for _, hold := range holds {
		spans = append(spans, strconv.FormatInt(hold.end.Sub(hold.start).Milliseconds(), 10))
	}
	printRow("decode-cap-slowed", jobWrite{path: "edit", took: took, holds: holds, spellings: spellings},
		fmt.Sprintf("room_open=%t tries=%d hold_ms_each=%s", open, tries, strings.Join(spans, ",")),
		countsField(spellingEventCounts(t, registry)))
	written.Children = append(written.Children, inserted)
	want, err := pmdoc.Render(written)
	if err != nil {
		t.Fatal(err)
	}
	if stored := latestVersionMarkdown(t, service, artifactID); stored != want {
		t.Fatalf("the version stores %d bytes, want the written tree's rendering, %d", len(stored), len(want))
	}
	if !holdsHTML(liveTree(t, service, artifactID), "~~~") || !holdsHTML(nearCapStoredTree(t, service, artifactID), "~~~") {
		t.Fatal("the room or the history lost the written HTML value")
	}
	requireLossLines(t, logs, "edit", "decode-cap", slices.Repeat([]string{"writer=html shape=not-one-construct"}, nearCapHTML)...)
	requireHistoryKept(t, service, artifactID, head)
	return summed(holds)
}

// mainHoldOnce is main's owner-lock hold of one write of row, measured once on the machine the row
// runs on: SPELLINGJOB_MAIN_HOLD_COMMAND is run by sh with SPELLINGJOB_MAIN_HOLD set to row, and
// its stdout's last line is the hold in milliseconds. Its stderr is the row's.
func mainHoldOnce(t *testing.T, row string) time.Duration {
	t.Helper()
	command := os.Getenv("SPELLINGJOB_MAIN_HOLD_COMMAND")
	if command == "" {
		t.Fatalf("SPELLINGJOB_MAIN_HOLD_COMMAND names no command holding main's owner lock for %s: measure it at main on this machine", row)
	}
	run := exec.Command("sh", "-c", command)
	run.Env = append(os.Environ(), "SPELLINGJOB_MAIN_HOLD="+row)
	run.Stderr = os.Stderr
	out, err := run.Output()
	if err != nil {
		t.Fatalf("measure main's hold of %s: %v", row, err)
	}
	lines := strings.Split(string(bytes.TrimSpace(out)), "\n")
	ms, err := strconv.ParseFloat(strings.TrimSpace(lines[len(lines)-1]), 64)
	if err != nil {
		t.Fatalf("main's hold of %s reads %q: %v", row, out, err)
	}
	return time.Duration(ms * float64(time.Millisecond))
}

// linkedText is the text text linking to https://u.test under title.
func linkedText(text, title string) *pmdoc.Node {
	return &pmdoc.Node{Type: "text", Text: text, Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(title)}}}}}
}

// heldDocument is a document whose first choice the reader takes: a title whose first choice reads
// back, a blank empty code block, a title holding a line feed, and a code span whose raw second line
// opens a tilde fence at its first choice, so that block's stored parse differs from the block
// written.
func heldDocument() *pmdoc.Node {
	fenced := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
		{Type: "text", Text: "x "}, {Type: "text", Text: "a\n~~~", Marks: []pmdoc.Mark{{Type: "inlineCode"}}}, {Type: "text", Text: " y"},
	}}
	doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "see "}, linkedText("x", "a\n# b")}},
		pmdoctest.BlankEmptyCode(),
		{Type: "paragraph", Children: []*pmdoc.Node{linkedText("y", "a\nb")}},
		fenced,
	}}
	pmdoc.EnsureBlockIDs(doc)
	return doc
}

// heldLine is the one hold-bound line logged for artifactID, its blocks and its passes.
func heldLine(t *testing.T, logs *storetest.LockedLog, artifactID string) (blocks []string, passes string) {
	t.Helper()
	lines := jobLines(logs, holdBoundStopMessage, artifactID)
	if len(lines) != 1 || lossField(lines[0], "cause") != spellingEventHoldBound {
		t.Fatalf("the hold-bound lines of the document are %q, want one with cause=hold-bound", lines)
	}
	named := strings.Trim(lossField(lines[0], "blocks"), `"`)
	if named != "" {
		blocks = strings.Split(named, ",")
	}
	sort.Strings(blocks)
	return blocks, lossField(lines[0], "passes")
}

// differingBlocks is the id of each top-level block of written whose block in stored's parse
// differs from it, sorted.
func differingBlocks(t *testing.T, stored string, written *pmdoc.Node) []string {
	t.Helper()
	back, err := pmdoc.ParseRendering(stored)
	if err != nil {
		t.Fatalf("the stored bytes do not read: %v", err)
	}
	if len(back.Children) != len(written.Children) {
		t.Fatalf("the stored bytes read as %d blocks, want %d", len(back.Children), len(written.Children))
	}
	var blocks []string
	for index, block := range written.Children {
		if !back.Children[index].Equal(block) {
			blocks = append(blocks, block.ID())
		}
	}
	sort.Strings(blocks)
	return blocks
}

// heldWrite runs write, a room's settlement or an upload, slowed past the real H, and answers how
// long it took and the series' counts.
func heldWrite(t *testing.T, write func() time.Duration, registry *metrics.Registry) (time.Duration, map[string]int) {
	t.Helper()
	restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(holdBound + 2*time.Second))
	defer restore()
	took := write()
	restore()
	return took, spellingEventCounts(t, registry)
}

// requireHeld fails unless a write slowed past H that took took was stored after H and within
// afterH after it, its hold counted once with no retry and no deferral; a refused write already
// failed in its write. before is what the write does before it takes its place, which H does not
// count: an upload's parse of its body (parseTime).
func requireHeld(t *testing.T, took, before, afterH time.Duration, counts map[string]int) {
	t.Helper()
	if took < holdBound || took > before+holdBound+afterH {
		t.Fatalf("the write took %s, %s of it before its place, want it stored within %s after H (%s)", took, before, afterH, holdBound)
	}
	if counts[spellingEventHoldBound] != 1 || counts[spellingEventRetry] != 0 || counts[spellingEventDeferral] != 0 {
		t.Fatalf("the series counts %v, want one stop at the hold bound, no retry and no deferral", counts)
	}
}

// parseTime is how long the write's parse of markdown takes, which an upload makes before it takes
// its place.
func parseTime(t *testing.T, markdown string) time.Duration {
	t.Helper()
	started := time.Now()
	if _, err := pmdoc.ParseForWrite(markdown, nil); err != nil {
		t.Fatal(err)
	}
	return time.Since(started)
}

// A write whose first choice the reader takes, slowed past H, on the upload path and through the
// room: stored within 5 s after H in its first choice, never refused, logged once with
// cause=hold-bound naming each top-level block whose stored parse differs from the written block,
// and counted. Through the room, the room keeps the written tree and the document owes no
// settlement; on the upload path, the answer is the stored bytes and the room holds their parse.
// Its document holds a blank empty code block.
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowTheHoldPathTakesTheFirstChoice(t *testing.T) {
	record := recordJob(t)
	t.Run("room", func(t *testing.T) {
		service, artifactID, logs, registry := craftedService(t)
		doc := heldDocument()
		seedRoom(t, service, artifactID, "Start.\n", doc)
		record.take()
		took, counts := heldWrite(t, func() time.Duration {
			started := time.Now()
			settleBrowserWrite(t, service, artifactID)
			return time.Since(started)
		}, registry)
		requireHeld(t, took, 0, holdPathBound, counts)
		holds, spellings := record.take()
		stored := latestVersionMarkdown(t, service, artifactID)
		if first := pmdoctest.FirstChoice(t, doc); stored != first {
			t.Fatalf("the settlement versioned %d bytes, want the first choice, %d", len(stored), len(first))
		}
		blocks, passes := heldLine(t, logs, artifactID)
		if want := []string{doc.Children[len(doc.Children)-1].ID()}; !slices.Equal(blocks, want) {
			t.Fatalf("the hold-bound line names %v, want the code span's block alone, %v, whose first choice opens a fence", blocks, want)
		}
		if room := liveTree(t, service, artifactID); !room.EqualWithBlockIDs(doc) {
			t.Fatal("the settlement changed the room's tree, want it kept as written")
		}
		if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || owed {
			t.Fatalf("the document owes a settlement: %t (%v), want none", owed, err)
		}
		printRow("hold-path/first-choice", jobWrite{path: "room", took: took, holds: holds, spellings: spellings},
			fmt.Sprintf("after_h_ms=%d passes=%s held_blocks=%d", (took-holdBound).Milliseconds(), passes, len(blocks)), countsField(counts))
	})
	t.Run("upload", func(t *testing.T) {
		service, artifactID, logs, registry := craftedService(t)
		markdown := seedlessUpload(t, heldDocument())
		written, err := pmdoc.ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		seedRoom(t, service, artifactID, "Start.\n", nil)
		record.take()
		var answer string
		before := parseTime(t, markdown)
		took, counts := heldWrite(t, func() time.Duration {
			started := time.Now()
			answer = uploadRequest(t, service, artifactID, markdown)
			return time.Since(started)
		}, registry)
		requireHeld(t, took, before, holdPathBound, counts)
		holds, spellings := record.take()
		if first := pmdoctest.FirstChoice(t, written); answer != first {
			t.Fatalf("the upload answered %d bytes, want its tree's first choice, %d", len(answer), len(first))
		}
		back, err := pmdoc.ParseRendering(answer)
		if err != nil {
			t.Fatal(err)
		}
		if room := liveTree(t, service, artifactID); !pmdoc.StripAnchorMarks(room).Equal(back) {
			t.Fatal("the room holds another tree than the parse of the upload's answer")
		}
		blocks, passes := heldLine(t, logs, artifactID)
		if want := differingBlocks(t, answer, written); len(blocks) != len(want) {
			t.Fatalf("the hold-bound line names %v, want each block whose stored parse differs, %v", blocks, want)
		}
		printRow("hold-path/first-choice", jobWrite{path: "upload", took: took, holds: holds, spellings: spellings},
			fmt.Sprintf("after_h_ms=%d passes=%s held_blocks=%d", (took-holdBound).Milliseconds(), passes, len(blocks)), countsField(counts))
	})
}

// A slowed write whose first choice the reader refuses, the 300-node document's, through the room:
// within 5 s after H its stored bytes read, and its line names the paragraph whose candidates took
// their last rungs, after one pass at least.
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowTheHoldPathTakesARefusedBlockToItsLastRungs(t *testing.T) {
	record := recordJob(t)
	service, artifactID, logs, registry := craftedService(t)
	doc := pmdoctest.CraftedDocument()
	if _, err := pmdoc.ParseForWrite(pmdoctest.FirstChoice(t, doc), nil); err == nil {
		t.Fatal("the reader takes the crafted document's first choice, so it plants no refusal")
	}
	seedRoom(t, service, artifactID, "Start.\n", doc)
	record.take()
	took, counts := heldWrite(t, func() time.Duration {
		started := time.Now()
		settleBrowserWrite(t, service, artifactID)
		return time.Since(started)
	}, registry)
	requireHeld(t, took, 0, holdPathBound, counts)
	holds, spellings := record.take()
	if _, err := pmdoc.ParseRendering(latestVersionMarkdown(t, service, artifactID)); err != nil {
		t.Fatalf("the stored bytes do not read: %v", err)
	}
	blocks, passes := heldLine(t, logs, artifactID)
	if !slices.Contains(blocks, doc.Children[0].ID()) || passes == "0" {
		t.Fatalf("the hold-bound line names %v after %s passes, want the crafted paragraph after a pass", blocks, passes)
	}
	printRow("hold-path/refused-first-choice", jobWrite{path: "room", took: took, holds: holds, spellings: spellings},
		fmt.Sprintf("after_h_ms=%d passes=%s held_blocks=%d", (took-holdBound).Milliseconds(), passes, len(blocks)), countsField(counts))
}

// A slowed write holding a block that no rendering of the hold path lets the reader take
// (plantZeroSizedTask): the room's settlement stores what the release before versions for the tree
// (pmdoc.BaseBytes), names every top-level block held, and is counted.
//
//nolint:paralleltest // it slows every spelling of the process (pmdoc.SlowSpellingsForTest) and records every spelling and owner-lock hold of it (recordJob: SpellingsForTest, OwnerLockHoldsForTest).
func TestJobRowTheHoldPathAnswersAsTheReleaseBeforeForAnUnreadableBlock(t *testing.T) {
	record := recordJob(t)
	service, artifactID, logs, registry := craftedService(t)
	doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "see "}, linkedText("x", "a\nb")}},
	}}
	pmdoc.EnsureBlockIDs(doc)
	seedRoom(t, service, artifactID, "Start.\n", doc)
	plantZeroSizedTask(t, service, artifactID)
	written := liveTree(t, service, artifactID)
	record.take()
	restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(holdBound + 2*time.Second))
	defer restore()
	started := time.Now()
	settleBrowserWrite(t, service, artifactID)
	took := time.Since(started)
	restore()
	holds, spellings := record.take()
	var held []string
	for _, s := range spellings {
		if s.spelling.Held != nil {
			held = append(held, fmt.Sprintf("%d/%d", len(s.spelling.Held.Blocks), s.spelling.Held.Passes))
		}
	}
	counts := spellingEventCounts(t, registry)
	printRow("hold-path/unreadable", jobWrite{path: "room", took: took, holds: holds, spellings: spellings},
		fmt.Sprintf("after_h_ms=%d held_blocks_and_passes=%s versions=%d", (took-holdBound).Milliseconds(), strings.Join(held, ","), latestVersionNumber(t, service, artifactID)), countsField(counts))
	if took < holdBound || took > holdBound+holdPathBound || counts[spellingEventHoldBound] != 1 {
		t.Fatalf("the write took %s and the series counts %v, want it stored within %s after H with one stop at the hold bound", took, counts, holdPathBound)
	}
	blocks, _ := heldLine(t, logs, artifactID)
	base, err := pmdoc.BaseBytes(written)
	if err != nil {
		t.Fatal(err)
	}
	if stored := latestVersionMarkdown(t, service, artifactID); stored != base {
		t.Fatalf("the settlement versioned %q, want the release before's bytes %q", stored, base)
	}
	if len(blocks) != len(written.Children) {
		t.Fatalf("the hold-bound line names %v, want every top-level block, as the release before's outcome does", blocks)
	}
}

// plantedText is the text of the planted paragraph a near-bound row's document holds
// (plantedNearBound), whose readings pmdoc.PlantHoldRefusalForTest refuses.
const plantedText = "Planted."

// plantedNearBound is the near-bound crafted document of crafted paragraphs
// (pmdoctest.NearBoundDocument) with the planted paragraph after its last block: a plain
// paragraph, which no write's spelling reads otherwise until a test plants its refusal. Its block
// ids are stamped in document order rather than at random, since a typed block writes its id in
// its markdown, so its upload (plantedUpload) is the same bytes on every run, which main's answer
// to it is keyed by (mainUploadAnswers).
func plantedNearBound(t *testing.T, crafted int) *pmdoc.Node {
	t.Helper()
	doc := pmdoctest.NearBoundDocument(t, crafted)
	doc.Children = append(doc.Children, plainParagraph(plantedText))
	pmdoc.EnsureBlockIDs(doc)
	stamp := 0
	pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
		if node.ID() != "" {
			node.SetID(fmt.Sprintf("00000000-0000-4000-8000-%012d", stamp))
			stamp++
		}
		return true
	})
	return doc
}

// plantedUpload is doc's seedless upload (seedlessUpload), holding its planted paragraph.
func plantedUpload(t *testing.T, doc *pmdoc.Node) string {
	t.Helper()
	markdown := seedlessUpload(t, doc)
	if !strings.HasSuffix(markdown, "\n\n"+plantedText+"\n") {
		t.Fatal("the upload leaves out the planted paragraph")
	}
	return markdown
}

// mainUploadAnswer is main's whole answer to a planted upload, as main's build in the same Job
// gives it: the sha256 of the markdown it was given, in hex, and the markdown it stored or its
// refusal's whole text.
type mainUploadAnswer struct {
	SHA256 string `json:"sha256"`
	Stored string `json:"stored"`
	Error  string `json:"error"`
}

// mainUploadAnswers is main's answer to each planted upload (plantedUpload), by its row's name
// ("crafted=25"), from the JSON file SPELLINGJOB_MAIN_UPLOAD_ANSWERS names, which main's harness
// (zz_mainholds.sh) writes in the same Job; nil where it names none, which fails the full run.
func mainUploadAnswers(t *testing.T) map[string]mainUploadAnswer {
	t.Helper()
	path := os.Getenv("SPELLINGJOB_MAIN_UPLOAD_ANSWERS")
	if path == "" {
		if jobFull() {
			t.Fatal("SPELLINGJOB_MAIN_UPLOAD_ANSWERS names no file of main's answers to the planted uploads: run main's harness first")
		}
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read main's answers to the planted uploads: %v", err)
	}
	var answers map[string]mainUploadAnswer
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatalf("read main's answers to the planted uploads from %s: %v", path, err)
	}
	return answers
}

// answerText is an upload's whole answer: its refusal's text, or else the markdown it stored.
func answerText(answer string, refusal error) string {
	if refusal != nil {
		return refusal.Error()
	}
	return answer
}

// sha256Hex is text's sha256, in hex.
func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// mainAnswerMismatch is how this build's answer to an upload of markdown, the markdown it stored
// or its refusal from the same layer as main's (ReplaceText), differs from main's answer, "" where
// it does not: main answered those very bytes, and this build refused them in main's very words
// where main refused them, or stored main's very bytes where main stored them.
func mainAnswerMismatch(main mainUploadAnswer, markdown, answer string, refusal error) string {
	if sum := sha256Hex(markdown); sum != main.SHA256 {
		return fmt.Sprintf("main answered an upload of sha256 %s, and this one's is %s", main.SHA256, sum)
	}
	switch {
	case main.Error != "" && (refusal == nil || refusal.Error() != main.Error):
		return fmt.Sprintf("main refused the upload with %q, and this build answered %q", main.Error, answerText(answer, refusal))
	case main.Error == "" && (refusal != nil || answer != main.Stored):
		return fmt.Sprintf("main stored %d bytes (sha256 %s), and this build answered %d bytes (sha256 %s, refused: %t)",
			len(main.Stored), sha256Hex(main.Stored), len(answerText(answer, refusal)), sha256Hex(answerText(answer, refusal)), refusal != nil)
	}
	return ""
}

// mainAnswerFields are a line's fields of main's answer and this build's: each one's kind, sha256
// and length, and a refusal's words in full, so a reader compares the two refusals themselves.
func mainAnswerFields(main mainUploadAnswer, answer string, refusal error) string {
	mainText, mainKind := main.Stored, "stored"
	if main.Error != "" {
		mainText, mainKind = main.Error, "refused"
	}
	headText, headKind := answerText(answer, refusal), "stored"
	if refusal != nil {
		headKind = "refused"
	}
	line := fmt.Sprintf("main_answer=%s main_answer_sha256=%s main_answer_len=%d head_answer=%s head_answer_sha256=%s head_answer_len=%d",
		mainKind, sha256Hex(mainText), len(mainText), headKind, sha256Hex(headText), len(headText))
	if main.Error != "" {
		line += fmt.Sprintf(" main_refusal=%q", main.Error)
	}
	if refusal != nil {
		line += fmt.Sprintf(" head_refusal=%q", refusal.Error())
	}
	return line
}

// withPlantedRefusal is write with the hold path's readings of a document holding the planted
// paragraph refused (pmdoc.PlantHoldRefusalForTest): its first readings, or every one where
// readings is negative, at that paragraph's line where namesLine says, and at none otherwise.
func withPlantedRefusal(write func() time.Duration, readings int, namesLine bool) func() time.Duration {
	return func() time.Duration {
		defer pmdoc.PlantHoldRefusalForTest(plantedText, readings, namesLine)()
		return write()
	}
}

// The near-bound crafted documents of 25 and 40 paragraphs, each with a blank empty code block,
// slowed past H through an upload and a room edit, once on the normal path and once with both of
// the hold path's passes forced. Each document is first written unslowed into a room under the
// raised H (referenceRoomWrite), and each slowed write of it is stored after H with at most its
// document's ratio (slowedRatios) times that reference write's time after H, logs cause=hold-bound,
// and is counted. Both passes run where the first choice and the first pass's rendering are
// refused: each document holds a planted paragraph (plantedNearBound), and the forced write's
// first two readings are refused at its line (withPlantedRefusal), on the upload path as through
// the room, so the first pass takes the nearest block before it that holds a candidate, the second
// every candidate, and the third reading stores. The documents are near the byte bound at any
// size, so the row runs at its full size in the pod too.
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest) and plants a refusal of its hold path (pmdoc.PlantHoldRefusalForTest).
func TestJobRowTheNearBoundDocumentsSlowedPastH(t *testing.T) {
	record := recordJob(t)
	// held runs setUp's write slowed past H, its passes forced where forced says, and holds its work
	// after H to ratio times reference. before is the write's work before its place.
	held := func(t *testing.T, name, path string, forced bool, ratio float64, reference, before time.Duration, setUp func() (artifactID string, logs *storetest.LockedLog, registry *metrics.Registry, write func() time.Duration)) {
		t.Helper()
		if reference == 0 {
			t.Fatal("the document has no reference write to judge the slowed write by")
		}
		artifactID, logs, registry, write := setUp()
		if forced {
			write = withPlantedRefusal(write, 2, true)
		}
		record.take()
		took, counts := heldWrite(t, write, registry)
		holds, spellings := record.take()
		_, passes := heldLine(t, logs, artifactID)
		afterH, bound := took-before-holdBound, time.Duration(ratio*float64(reference))
		printRow("hold-path/near-bound", jobWrite{path: path, took: took, holds: holds, spellings: spellings}, name,
			fmt.Sprintf("before_ms=%d passes=%s %s after_h_ms=%d ratio=%.3f ratio_bound=%.3f bound_ms=%d", before.Milliseconds(), passes,
				referenceFields(reference), afterH.Milliseconds(), float64(afterH)/float64(reference), ratio, bound.Milliseconds()), countsField(counts))
		requireHeld(t, took, before, bound, counts)
		if forced && passes != "2" {
			t.Fatalf("the forced write took %s passes, want both", passes)
		}
	}
	for _, crafted := range []int{25, 40} {
		doc := plantedNearBound(t, crafted)
		ratio := slowedRatios[crafted]
		var reference time.Duration
		t.Run(fmt.Sprintf("crafted=%d reference", crafted), func(t *testing.T) {
			record.take()
			took := referenceRoomWrite(t, doc)
			holds, spellings := record.take()
			printRow("hold-path/near-bound-reference", jobWrite{path: "room", took: took, holds: holds, spellings: spellings},
				fmt.Sprintf("crafted=%d %s", crafted, referenceFields(took)))
			reference = took
		})
		for _, forced := range []bool{false, true} {
			name := fmt.Sprintf("crafted=%d forced=%t", crafted, forced)
			t.Run(name+"/room", func(t *testing.T) {
				held(t, name, "room", forced, ratio, reference, 0, func() (string, *storetest.LockedLog, *metrics.Registry, func() time.Duration) {
					service, artifactID, logs, registry := craftedService(t)
					seedRoom(t, service, artifactID, "Start.\n", doc)
					return artifactID, logs, registry, func() time.Duration {
						started := time.Now()
						settleBrowserWrite(t, service, artifactID)
						return time.Since(started)
					}
				})
			})
			t.Run(name+"/upload", func(t *testing.T) {
				markdown := plantedUpload(t, doc)
				held(t, name, "upload", forced, ratio, reference, parseTime(t, markdown), func() (string, *storetest.LockedLog, *metrics.Registry, func() time.Duration) {
					service, artifactID, logs, registry := craftedService(t)
					seedRoom(t, service, artifactID, "Start.\n", nil)
					return artifactID, logs, registry, func() time.Duration {
						started := time.Now()
						uploadRequest(t, service, artifactID, markdown)
						return time.Since(started)
					}
				})
			})
		}
	}
}

// The near-bound crafted documents of 25 and 40 paragraphs, each holding a planted paragraph that
// no rendering of the hold path lets the reader take (every reading refused, withPlantedRefusal),
// slowed past H through a room edit and an upload: once on the normal path, the refusal naming no
// line, as the refusal of an id two blocks name does, so one pass takes every candidate before the
// hold path ends, and once with both passes forced, the refusal naming the paragraph's line. The
// hold path ends in the release before's outcome (pmdoc.HeldSpelling.Base), and each line prints
// its work after H, the same Job's unslowed reference room write of the document under the raised
// H (referenceRoomWrite), their ratio, the document's ratio (slowedRatios) it is judged by, and the
// readings the write made past H (pmdoc.ReadingsPastDeadlineForTest), whose count it holds: the
// settlement reads the hold path's readings alone, two on the normal path and three forced, and
// reads the release before's bytes not at all; the upload reads them once more, three and four.
// The room's settlement stores the release before's bytes with no read-back (pmdoc.BaseBytes). The
// upload is answered as the release before answers it (pmdoc.BaseOutcome): stored in its bytes, or
// refused in its words (pmdoc.HeldRefusal), which stores nothing; and its whole answer is main's
// own to the same bytes (mainUploadAnswers), from main's build in the same Job, which each line
// prints beside it. Either way the write names every top-level block held, logs cause=hold-bound
// once and is counted once.
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob), slows every spelling of it, plants a refusal of its hold path (pmdoc.PlantHoldRefusalForTest) and counts its readings past H.
func TestJobRowTheNearBoundDocumentsWithAnUnreadableBlockSlowedPastH(t *testing.T) {
	record := recordJob(t)
	answers := mainUploadAnswers(t)
	// heldWriteReadings is heldWrite of write with the readings it made past H.
	heldWriteReadings := func(t *testing.T, write func() time.Duration, registry *metrics.Registry) (time.Duration, map[string]int, uint64) {
		t.Helper()
		readings := pmdoc.ReadingsPastDeadlineForTest()
		took, counts := heldWrite(t, write, registry)
		return took, counts, pmdoc.ReadingsPastDeadlineForTest() - readings
	}
	// fields are the line's fields of a write that took took, before of it before its place,
	// judged by ratio times reference, that read readings times past H where it should want.
	fields := func(outcome string, took, before, reference time.Duration, ratio float64, blocks int, readings, want uint64) string {
		afterH, bound := took-before-holdBound, time.Duration(ratio*float64(reference))
		return fmt.Sprintf("outcome=%s before_ms=%d %s after_h_ms=%d ratio=%.3f ratio_bound=%.3f bound_ms=%d held_blocks=%d readings_after_h=%d readings_after_h_want=%d", outcome, before.Milliseconds(),
			referenceFields(reference), afterH.Milliseconds(), float64(afterH)/float64(reference), ratio, bound.Milliseconds(), blocks, readings, want)
	}
	// requireAsBase fails unless each spelling the hold path held of the write's kept spellings is
	// the release before's outcome, and one is.
	requireAsBase := func(t *testing.T, spellings []jobSpelling) {
		t.Helper()
		based := 0
		for _, s := range spellings {
			switch held := s.spelling.Held; {
			case held != nil && !held.Base:
				t.Fatalf("the write kept a spelling held as %+v, want the release before's outcome", held)
			case held != nil:
				based++
			}
		}
		if based == 0 {
			t.Fatal("the write kept no spelling the hold path held as the release before's outcome")
		}
	}
	// requireHeldBlocks fails unless the write's one hold-bound line names every top-level block of
	// written, and the write read want times past H.
	requireHeldBlocks := func(t *testing.T, blocks []string, written *pmdoc.Node, readings, want uint64) {
		t.Helper()
		if len(blocks) != len(written.Children) {
			t.Fatalf("the hold-bound line names %d blocks, want every top-level block, %d", len(blocks), len(written.Children))
		}
		if readings != want {
			t.Fatalf("the write read %d times past H, want %d", readings, want)
		}
	}
	for _, crafted := range []int{25, 40} {
		doc := plantedNearBound(t, crafted)
		ratio := slowedRatios[crafted]
		var reference time.Duration
		t.Run(fmt.Sprintf("crafted=%d reference", crafted), func(t *testing.T) {
			record.take()
			took := referenceRoomWrite(t, doc)
			holds, spellings := record.take()
			printRow("hold-path/unreadable-near-bound-reference", jobWrite{path: "room", took: took, holds: holds, spellings: spellings},
				fmt.Sprintf("crafted=%d %s", crafted, referenceFields(took)))
			reference = took
		})
		for _, forced := range []bool{false, true} {
			name := fmt.Sprintf("crafted=%d forced=%t", crafted, forced)
			// readings is the hold path's whole readings past H: its first and one after each pass.
			readings := map[bool]uint64{false: 2, true: 3}[forced]
			t.Run(name+"/room", func(t *testing.T) {
				if reference == 0 {
					t.Fatal("the document has no reference write to judge the slowed write by")
				}
				service, artifactID, logs, registry := craftedService(t)
				seedRoom(t, service, artifactID, "Start.\n", doc)
				written := liveTree(t, service, artifactID)
				base, err := pmdoc.BaseBytes(written)
				if err != nil {
					t.Fatal(err)
				}
				record.take()
				took, counts, read := heldWriteReadings(t, withPlantedRefusal(func() time.Duration {
					started := time.Now()
					settleBrowserWrite(t, service, artifactID)
					return time.Since(started)
				}, -1, forced), registry)
				holds, spellings := record.take()
				blocks, _ := heldLine(t, logs, artifactID)
				printRow("hold-path/unreadable-near-bound", jobWrite{path: "room", took: took, holds: holds, spellings: spellings}, name,
					fields("base-bytes", took, 0, reference, ratio, len(blocks), read, readings), countsField(counts))
				requireHeld(t, took, 0, time.Duration(ratio*float64(reference)), counts)
				requireAsBase(t, spellings)
				requireHeldBlocks(t, blocks, written, read, readings)
				if stored := latestVersionMarkdown(t, service, artifactID); stored != base {
					t.Fatalf("the settlement versioned %d bytes, want the release before's bytes, %d", len(stored), len(base))
				}
			})
			t.Run(name+"/upload", func(t *testing.T) {
				if reference == 0 {
					t.Fatal("the document has no reference write to judge the slowed write by")
				}
				markdown := plantedUpload(t, doc)
				written, err := pmdoc.ParseForWrite(markdown, nil)
				if err != nil {
					t.Fatal(err)
				}
				base, baseErr := pmdoc.BaseOutcome(written)
				before := parseTime(t, markdown)
				service, artifactID, logs, registry := craftedService(t)
				seedRoom(t, service, artifactID, "Start.\n", nil)
				number := latestVersionNumber(t, service, artifactID)
				record.take()
				var answer string
				var refusal error
				took, counts, read := heldWriteReadings(t, withPlantedRefusal(func() time.Duration {
					started := time.Now()
					answer, refusal = uploadAnswer(t, service, artifactID, markdown)
					return time.Since(started)
				}, -1, forced), registry)
				holds, spellings := record.take()
				blocks, _ := heldLine(t, logs, artifactID)
				outcome := map[bool]string{false: "base-bytes", true: "base-refusal"}[baseErr != nil]
				mainFields, mismatch := "main_answer=-", ""
				if answers != nil {
					main, ok := answers[fmt.Sprintf("crafted=%d", crafted)]
					if !ok {
						t.Fatalf("main's answers name no upload of crafted=%d", crafted)
					}
					mainFields, mismatch = mainAnswerFields(main, answer, refusal), mainAnswerMismatch(main, markdown, answer, refusal)
				}
				printRow("hold-path/unreadable-near-bound", jobWrite{path: "upload", took: took, holds: holds, spellings: spellings}, name,
					fields(outcome, took, before, reference, ratio, len(blocks), read, readings+1), mainFields, countsField(counts))
				if mismatch != "" {
					t.Fatal(mismatch)
				}
				requireHeld(t, took, before, time.Duration(ratio*float64(reference)), counts)
				requireHeldBlocks(t, blocks, written, read, readings+1)
				if baseErr != nil {
					// The upload's answer is the release before's refusal in its words after the
					// write's own refusal (renderTreeError), which keeps no kind of it.
					if refusal == nil || !strings.HasSuffix(refusal.Error(), baseErr.Error()) {
						t.Fatalf("the upload answered %v, want the release before's refusal %v", refusal, baseErr)
					}
					if after := latestVersionNumber(t, service, artifactID); after != number {
						t.Fatalf("the refused upload left version %d as the latest, want %d: nothing stored", after, number)
					}
					return
				}
				if refusal != nil {
					t.Fatalf("the upload answered %v, want the release before's bytes stored", refusal)
				}
				requireAsBase(t, spellings)
				if answer != base {
					t.Fatalf("the upload answered %d bytes, want the release before's bytes, %d", len(answer), len(base))
				}
			})
		}
	}
}
