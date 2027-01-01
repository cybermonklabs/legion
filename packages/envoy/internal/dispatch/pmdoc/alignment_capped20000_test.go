//go:build capped20000 && testhooks

package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"strconv"
	"testing"
)

func TestTwentyThousandShrunkCappedUploadsAgreeWithTheReadingOracle(t *testing.T) {
	const required = 20_000
	count := required
	if value, set := os.LookupEnv("PMDOC_CAPPED20000_COUNT"); set {
		var err error
		count, err = strconv.Atoi(value)
		if err != nil || count < 1 || count > required {
			t.Fatalf("PMDOC_CAPPED20000_COUNT must be an integer from 1 to %d, got %q", required, value)
		}
	}
	var total, read, refused, excluded, oneCap, twoCaps int
	exclusions := map[string]int{}
	defer func() {
		t.Logf("capped uploads: total=%d read=%d refused=%d excluded=%d target=%d required=%d requirement_met=%t capped=%d multiple_capped_contents=%d exclusions=%v",
			total, read, refused, excluded, count, required, read >= required && !t.Failed(), oneCap, twoCaps, exclusions)
	}()
	t.Logf("input: PCG(seed,7439), consecutive seeds from 0, cappedDocument/cappedEdit only; places=2 rows=2; at most 24 live/26 uploaded blocks and four live/six uploaded count paragraphs; repeated-count edit demand must exceed its whole-upload surplus across distinct parents; oracle limit=%d steps per set; budgets=%d,0", oracleStandsLimit, alignBudget)
	for seed := uint64(0); read < count && seed < uint64(1_000+100*count); seed++ {
		total++
		g := &alignGen{rng: rand.New(rand.NewPCG(seed, 7439)), capped: alignGenCapped{places: 2, rows: 2}}
		drawn := g.cappedDocument()
		live, err := Parse(drawn)
		if err != nil {
			t.Fatalf("seed %d: parse capped document: %v\n%s", seed, err, drawn)
		}
		g.decorate(live)
		g.objects(live)
		_, _, live = writeLiveDocument(t, live)
		edited := cloneNode(live)
		origins := alignGenOrigins(live, edited)
		edits := g.cappedEdit(edited)
		reason := capped20000Domain(live, edited, origins)
		if reason != "" {
			excluded++
			exclusions[reason]++
			continue
		}
		liveText, err := Render(live)
		if err != nil {
			t.Fatalf("seed %d: render live document: %v", seed, err)
		}
		upload, err := Render(edited)
		if err != nil {
			t.Fatalf("seed %d: render capped edits %v: %v", seed, edits, err)
		}
		next, err := parseUnstamped(upload, NewWriteBudget())
		if err != nil {
			t.Fatalf("seed %d: parse capped upload: %v\n%s", seed, err, upload)
		}
		ref := newAlignRef(StripAnchorMarks(live), next, writtenBlockIDs(next))
		if _, sameShape := alignGenSources(ref, live, edited, origins); !sameShape {
			excluded++
			exclusions["render changed the generated block shape"]++
			continue
		}
		failure, fits, alignment := capped20000Judge(t, liveText, upload, live, alignBudget)
		if fits && failure == "" {
			failure, fits, _ = capped20000Judge(t, liveText, upload, live, 0)
		}
		if !fits {
			refused++
			continue
		}
		read++
		if alignment.capped > 0 && !alignment.fellBack && alignment.degraded == 0 {
			oneCap++
			if alignment.capContents > 1 {
				twoCaps++
			}
		}
		if failure != "" {
			t.Fatalf("seed %d, edits %v: %s\nlive markdown:\n%s\nuploaded markdown:\n%s", seed, edits, failure, liveText, upload)
		}
		if read%1_000 == 0 {
			t.Logf("capped uploads: total=%d read=%d refused=%d excluded=%d", total, read, refused, excluded)
		}
	}
	if read != count || total != read+refused+excluded {
		t.Fatalf("oracle judged %d uploads, want %d; total=%d refused=%d excluded=%d", read, count, total, refused, excluded)
	}
	if count == required {
		if oneCap < 20 || twoCaps < 5 {
			t.Errorf("oracle-judged uploads exercised caps %d times and multiple capped contents %d times, want at least 20 and 5", oneCap, twoCaps)
		}
	} else {
		t.Logf("smoke run only: %d oracle-judged uploads do not establish the %d-upload requirement", read, required)
	}
}

func capped20000Domain(live, next *Node, origins map[*Node]*Node) string {
	if len(blockPaths(live)) > 24 || len(blockPaths(next)) > 26 {
		return "block count outside oracle domain"
	}
	counts := func(tree *Node) (map[string]int, map[string]map[*Node]bool, int) {
		found, parents := map[string]int{}, map[string]map[*Node]bool{}
		tables := 0
		for _, spot := range alignGenSpots(tree) {
			block := spot.block()
			if block.Type == "table" {
				tables++
			}
			text := TextContent(block)
			if block.Type != "paragraph" || text != "0" && text != "1" && text != "2" {
				continue
			}
			found[text]++
			if parents[text] == nil {
				parents[text] = map[*Node]bool{}
			}
			parents[text][spot.parent] = true
		}
		return found, parents, tables
	}
	before, parents, liveTables := counts(live)
	after, _, nextTables := counts(next)
	if liveTables > 1 || nextTables > 1 {
		return "multiple tables outside oracle domain"
	}
	if before["0"]+before["1"]+before["2"] > 4 || after["0"]+after["1"]+after["2"] > 6 {
		return "count alphabet multiplicity outside oracle domain"
	}
	changed := map[string]int{}
	for _, spot := range alignGenSpots(next) {
		block := spot.block()
		if from := origins[block]; from != nil && block.Type == "paragraph" && TextContent(block) != TextContent(from) {
			changed[TextContent(from)]++
		}
	}
	for text, edits := range changed {
		if before[text] >= 2 && len(parents[text]) >= 2 && after[text] > 0 && edits > max(0, before[text]-after[text]) {
			return ""
		}
	}
	return "no repeated-count cap coupling remains"
}

func capped20000Judge(t *testing.T, liveText, upload string, live *Node, budget int) (string, bool, *alignedUpload) {
	t.Helper()
	next, err := parseUnstamped(upload, NewWriteBudget())
	if err != nil {
		t.Fatalf("parse upload at budget %d: %v", budget, err)
	}
	compared := StripAnchorMarks(live)
	alignment := alignForTest(compared, next, writtenBlockIDs(next), budget)
	livePaths, nextPaths := blockPaths(compared), blockPaths(next)
	stands := map[string]string{}
	liveAt, nextAt := map[string]*Node{}, map[string]*Node{}
	for block, path := range livePaths {
		liveAt[path] = block
	}
	for block, path := range nextPaths {
		nextAt[path] = block
	}
	for block, pair := range alignment.pairs {
		if pair.standsIn {
			stands[livePaths[block]] = nextPaths[pair.next]
		}
	}
	if budget == alignBudget {
		if failure := pastWithinShare(alignment, compared, next, writtenBlockIDs(next)); failure != "" {
			return fmt.Sprintf("budget %d: %s", budget, failure), true, alignment
		}
	}
	asked := func(string, string) bool { return true }
	exempt := func(path string) bool { return alignment.unread[liveAt[path]] }
	failure, fits := oracleStands(liveText, upload, stands, asked, exempt)
	if !fits || failure != "" {
		return fmt.Sprintf("budget %d stand-ins: %s", budget, failure), fits, alignment
	}
	var parsed *Node
	var parsedStands map[*Node]*Node
	if budget == alignBudget {
		result, aligned, _, parseErr := ParseWritten(upload, live)
		err = parseErr
		if err == nil {
			parsed = asUploadedCopy(result)
			parsedStands, err = aligned.In(live, parsed)
		}
	} else {
		parsed, err = parseUnstamped(upload, NewWriteBudget())
		if err == nil {
			var aligned *StandIns
			aligned, err = carryBlockIDsWithin(parsed, live, writtenBlockIDs(parsed), budget)
			if err == nil {
				EnsureBlockIDs(parsed)
				parsedStands, err = aligned.In(live, parsed)
			}
		}
	}
	if err != nil {
		return fmt.Sprintf("budget %d upload: %v", budget, err), true, alignment
	}
	originalPaths, resultPaths := blockPaths(live), blockPaths(parsed)
	actualStands, carried := map[string]string{}, map[string]string{}
	byID := map[string]string{}
	for block, path := range originalPaths {
		if previous, twice := byID[block.ID()]; block.ID() == "" || twice {
			return fmt.Sprintf("live id %q at %s is empty or also held at %s", block.ID(), path, previous), true, alignment
		}
		byID[block.ID()] = path
	}
	seen := map[string]string{}
	for block, path := range resultPaths {
		if previous, twice := seen[block.ID()]; block.ID() == "" || twice {
			return fmt.Sprintf("budget %d uploaded id %q at %s is empty or also held at %s", budget, block.ID(), path, previous), true, alignment
		}
		seen[block.ID()] = path
		if held, known := byID[block.ID()]; known {
			carried[held] = path
		}
	}
	for held, stand := range parsedStands {
		actualStands[originalPaths[held]] = resultPaths[stand]
	}
	if !maps.Equal(stands, actualStands) {
		return fmt.Sprintf("budget %d parse stand-ins %v differ from alignment %v", budget, actualStands, stands), true, alignment
	}
	ref := newAlignRef(compared, next, writtenBlockIDs(next))
	for _, held := range ref.liveBlocks {
		if uploaded := ref.partner[held]; uploaded != nil {
			livePath, nextPath := ref.path[held], ref.path[uploaded]
			if carried[livePath] != nextPath {
				return fmt.Sprintf("budget %d unique whole content %s did not carry its id to %s", budget, livePath, nextPath), true, alignment
			}
		}
	}
	failure, fits = capped20000OracleIDs(liveText, upload, carried, alignment)
	if failure != "" {
		failure = fmt.Sprintf("budget %d ids: %s", budget, failure)
	}
	return failure, fits, alignment
}

func capped20000OracleIDs(liveText, upload string, carried map[string]string, alignment *alignedUpload) (string, bool) {
	return oracleIDs(liveText, upload, carried, alignment)
}
