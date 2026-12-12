package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	pollsWorkers            = 8
	pollsBlockSpecCount     = 300 // 120×1 + 120×2 + 60×3 = 540 question blocks
	pollsCopyDocCount       = 60  // copy documents sharing q1 with their issue's spec
	pollsChainDepth1Count   = 60
	pollsChainDepth5Count   = 30
	pollsChainDepth50Count  = 10
	pollsChainCount         = pollsChainDepth1Count + pollsChainDepth5Count + pollsChainDepth50Count
	pollsUnanchoredAskCount = 100
	pollsAnchoredAskCount   = 100
	pollsMessageCount       = 100
	pollsSessionCount       = 400 // 200 empty windows, 200 populated windows
	pollsPassingWindowMin   = 20  // windows whose total text passes max_chars=8000
	pollsAnswersMaxChars    = 8000
	pollsCopyDocName        = "polls-copy-q1.md"
	pollsSettleTimeout      = 15 * time.Minute
	pollsSettlePoll         = 250 * time.Millisecond
)

// pollsSeed is polls-seed.json, written beside seed.json under $LOADTEST_ROOT by `loadgen
// seed-polls`, read by `loadgen run` for the polls route-mix placeholders, by `stack.sh seed --polls`
// to link reply chains, and by `polls-check.sh` before each step window. Each of those reads its
// own keys and none reads Page, the question page's seeded ids, which the page scenario reads.
type pollsSeed struct {
	QmapDocBlocks       []string             `json:"qmap_doc_blocks"`
	QmapDocCopies       []string             `json:"qmap_doc_copies"`
	QmapDocPlain        []string             `json:"qmap_doc_plain"`
	QmapAsk             []string             `json:"qmap_ask"`
	QmapComment         []string             `json:"qmap_comment"`
	QmapMessage         []string             `json:"qmap_message"`
	AnswersSessionEmpty []string             `json:"answers_session_empty"`
	AnswersSessionFull  []string             `json:"answers_session_full"`
	BlockDocs           []pollsBlockDoc      `json:"block_docs,omitempty"`
	CopiedDocs          []pollsCopyDoc       `json:"copied_docs,omitempty"`
	ReplyChains         []pollsReplyChain    `json:"reply_chains,omitempty"`
	UnanchoredAsks      []string             `json:"unanchored_asks,omitempty"`
	AnchoredAsks        []string             `json:"anchored_asks,omitempty"`
	AnswersWindows      []pollsSessionWindow `json:"answers_windows,omitempty"`
	Page                *pollsPageSeed       `json:"page,omitempty"`
}

// pollsPageSeed is polls-seed.json's page key: the question page's graph (map-page-seed.json,
// page_scenario.go) as seed-polls seeded it, each synthetic id of the graph with its real id:
// the issue's key for the issue, and a uuid for each document, write and settled block ask.
// Writer is the agent session the page's writes went as, the real value a scenario's {writer}
// stands for on this stack.
type pollsPageSeed struct {
	GraphSHA256 string            `json:"graph_sha256"`
	Project     string            `json:"project"`
	IssueKey    string            `json:"issue_key"`
	Writer      string            `json:"writer"`
	IDs         map[string]string `json:"ids"`
}

// pollsPageWriter is the session writePollsPage writes the page graph as, the one every write of
// the polls seed goes as, recorded as the page key's writer.
const pollsPageWriter = "ses-polls"

// check refuses a page key that is not the seed of graph, whose bytes are raw: another graph's
// digest or project, an issue key ids does not name, no writer, or ids that miss a synthetic id
// of the graph or name one it lacks.
func (p *pollsPageSeed) check(g pageGraph, raw []byte) error {
	if sum := sha256Hex(raw); p.GraphSHA256 != sum {
		return fmt.Errorf("page seed: graph_sha256 %s, and the page graph's is %s", p.GraphSHA256, sum)
	}
	if p.Project != g.Project.Key || p.IssueKey == "" || p.IDs[g.Issue.ID] != p.IssueKey {
		return fmt.Errorf("page seed: project %q and issue_key %q, want project %s and ids[%s] the issue's key", p.Project, p.IssueKey, g.Project.Key, g.Issue.ID)
	}
	if p.Writer == "" {
		return errors.New("page seed: writer is empty; it names the session the page's writes went as, which a scenario's {writer} stands for")
	}
	want := g.syntheticIDs()
	var missing []string
	for _, id := range want {
		if p.IDs[id] == "" {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("page seed: ids holds no real id for %s", strings.Join(missing, ", "))
	}
	if len(p.IDs) != len(want) {
		for id := range p.IDs {
			if !slices.Contains(want, id) {
				return fmt.Errorf("page seed: ids names %s, which the page graph lacks", id)
			}
		}
	}
	return nil
}

type pollsBlockDoc struct {
	IssueKey   string `json:"issue_key"`
	ArtifactID string `json:"artifact_id"`
	Blocks     int    `json:"blocks"`
}

type pollsCopyDoc struct {
	IssueKey         string `json:"issue_key"`
	ArtifactID       string `json:"artifact_id"`
	SourceArtifactID string `json:"source_artifact_id"`
	BlockID          string `json:"block_id"`
	SourceAskID      string `json:"source_ask_id"`
}

type pollsReplyChain struct {
	IssueKey   string   `json:"issue_key"`
	Depth      int      `json:"depth"`
	CommentIDs []string `json:"comment_ids"`
}

type pollsSessionWindow struct {
	SessionID      string `json:"session_id"`
	IssueKey       string `json:"issue_key"`
	Items          int    `json:"items"`
	TotalChars     int    `json:"total_chars"`
	BodyBytes      int    `json:"body_bytes"`
	PassesMaxChars bool   `json:"passes_max_chars"`
}

// values are the ids of the class the polls placeholder names (pollsPlaceholders), nil for a name
// that is none.
func (ps *pollsSeed) values(placeholder string) []string {
	if ps == nil {
		return nil
	}
	if src := pollsSourceOf(placeholder); src != nil {
		return src.values(ps)
	}
	return nil
}

func readPollsSeed(path string) (*pollsSeed, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read polls seed %s (seed with `stack.sh seed --polls` or `loadgen seed-polls`): %w", path, err)
	}
	var ps pollsSeed
	if err := json.Unmarshal(b, &ps); err != nil {
		return nil, fmt.Errorf("polls seed %s: %w", path, err)
	}
	return &ps, nil
}

type pollsBlockSpecPlan struct {
	issue     seedIssue
	questions []pollsBlockQuestion
}

type pollsBlockQuestion struct {
	blockID  string
	question string
}

type pollsCopyPlan struct {
	issue            seedIssue
	sourceArtifactID string
	blockID          string
	question         string
}

type pollsChainPlan struct {
	issue seedIssue
	depth int
}

type pollsAskPlan struct {
	issue    seedIssue
	anchored bool
	quote    string
	question string
}

type pollsMessagePlan struct {
	issue seedIssue
	body  string
}

type pollsWindowPlan struct {
	sessionID      string
	issue          seedIssue
	items          int
	textLen        int
	passesMaxChars bool
	person         string
}

type pollsPlan struct {
	blockSpecs    []pollsBlockSpecPlan
	plainDocIDs   []string
	copies        []pollsCopyPlan
	chains        []pollsChainPlan
	asks          []pollsAskPlan
	messages      []pollsMessagePlan
	emptySessions []string
	fullWindows   []pollsWindowPlan
}

type blockAskKey struct {
	issueKey string
	blockID  string
}

// makePollsPlan builds the deterministic plan of the poll fixtures from seed.json.
//
// The first 400 issues (in sorted key order, routed to session:ses-lg-0000 .. ses-lg-0399) serve
// the 400 polled sessions: 200 even-indexed sessions receive person comments populating their
// answers windows (1 to 25 items, spanning ~110 bytes to ~18 KB with 20 windows passing
// max_chars=8000), while the 200 odd-indexed sessions receive no person writes so their windows
// stay empty. Question-block specs, copy documents, reply chains, asks and issue messages are
// placed on issues outside the 400 polled sessions' issues and written as an agent session, so
// none of them leaks into any polled session's answers window.
func makePollsPlan(sf seedFile) (pollsPlan, error) {
	if len(sf.Issues) < pollsSessionCount+pollsBlockSpecCount {
		return pollsPlan{}, fmt.Errorf("seed holds %d issues, need at least %d (%d polled sessions + %d block specs)",
			len(sf.Issues), pollsSessionCount+pollsBlockSpecCount, pollsSessionCount, pollsBlockSpecCount)
	}
	for i := range pollsSessionCount {
		wantRoute := "session:" + sessionID(i)
		if sf.Issues[i].Route != wantRoute {
			return pollsPlan{}, fmt.Errorf("seed issue %d (%s) has route %q, want %q", i, sf.Issues[i].Key, sf.Issues[i].Route, wantRoute)
		}
	}

	var p pollsPlan
	otherCount := len(sf.Issues) - pollsSessionCount
	blockIdxSet := map[int]bool{}
	blockCounts := [5]int{1, 1, 2, 2, 3} // 120×1, 120×2, 60×3 over 300 specs = 540 blocks

	for k := range pollsBlockSpecCount {
		idx := pollsSessionCount + (k*otherCount)/pollsBlockSpecCount
		is := sf.Issues[idx]
		blockIdxSet[idx] = true
		nBlocks := blockCounts[k%len(blockCounts)]
		qs := make([]pollsBlockQuestion, nBlocks)
		for b := range nBlocks {
			bid := fmt.Sprintf("q%d", b+1)
			qs[b] = pollsBlockQuestion{
				blockID:  bid,
				question: fmt.Sprintf("Polls fixture %s block %s: which option should %s take?", is.Key, bid, is.Key),
			}
		}
		p.blockSpecs = append(p.blockSpecs, pollsBlockSpecPlan{
			issue:     is,
			questions: qs,
		})
	}

	for i, is := range sf.Issues {
		if !blockIdxSet[i] {
			p.plainDocIDs = append(p.plainDocIDs, is.ArtifactID)
		}
	}

	// 60 copy documents across the 300 block specs, spanning 1-, 2-, and 3-block specs evenly.
	for c := range pollsCopyDocCount {
		k := 5*c + (c % 5)
		bs := p.blockSpecs[k]
		q1 := bs.questions[0]
		p.copies = append(p.copies, pollsCopyPlan{
			issue:            bs.issue,
			sourceArtifactID: bs.issue.ArtifactID,
			blockID:          q1.blockID,
			question:         q1.question,
		})
	}

	// 100 reply chains: 60 of depth 1, 30 of depth 5, 10 of depth 50.
	for i := range pollsChainCount {
		depth := 1
		switch {
		case i >= pollsChainDepth1Count+pollsChainDepth5Count:
			depth = 50
		case i >= pollsChainDepth1Count:
			depth = 5
		}
		p.chains = append(p.chains, pollsChainPlan{
			issue: p.blockSpecs[3*i].issue,
			depth: depth,
		})
	}

	// 100 unanchored asks and 100 asks anchored to their issue's spec.
	for i := range pollsUnanchoredAskCount {
		is := p.blockSpecs[3*i+1].issue
		p.asks = append(p.asks, pollsAskPlan{
			issue:    is,
			anchored: false,
			question: fmt.Sprintf("Polls unanchored ask %03d on %s: confirm rollout window?", i+1, is.Key),
		})
	}
	for i := range pollsAnchoredAskCount {
		is := p.blockSpecs[3*i+2].issue
		if len(is.Quotes) == 0 {
			return pollsPlan{}, fmt.Errorf("seed issue %s has no quotes to anchor an ask", is.Key)
		}
		p.asks = append(p.asks, pollsAskPlan{
			issue:    is,
			anchored: true,
			quote:    is.Quotes[0],
			question: fmt.Sprintf("Polls anchored ask %03d on %s: confirm requirement wording?", i+1, is.Key),
		})
	}

	// 100 issue messages.
	for i := range pollsMessageCount {
		is := p.blockSpecs[3*i].issue
		p.messages = append(p.messages, pollsMessagePlan{
			issue: is,
			body:  fmt.Sprintf("Polls fixture message %03d on %s for question-map scope.", i+1, is.Key),
		})
	}

	// 400 polled sessions: odd sessions empty (200), even sessions populated (200).
	for s := range pollsSessionCount {
		sid := sessionID(s)
		if s%2 == 1 {
			p.emptySessions = append(p.emptySessions, sid)
			continue
		}
		m := s / 2 // 0..199
		is := sf.Issues[s]
		var items, textLen int
		passes := m%10 == 0 // 20 windows pass max_chars=8000
		if passes {
			j := m / 10 // 0..19
			// Span 5 to 25 items; choose textLen so (items-1)*textLen > 8000 while
			// (items-2)*textLen <= 8000, so max_chars=8000 truncates the window and at
			// items=25 the JSON response body reaches ~17-18 KB.
			items = 5 + (j*20)/19
			textLen = (pollsAnswersMaxChars / (items - 1)) + 1
		} else {
			items = 1 + (m % 25)
			textLen = 20 + ((m * 13) % 221)
		}
		p.fullWindows = append(p.fullWindows, pollsWindowPlan{
			sessionID:      sid,
			issue:          is,
			items:          items,
			textLen:        textLen,
			passesMaxChars: passes,
			person:         fmt.Sprintf("person-%d", m%7),
		})
	}

	return p, nil
}

func runSeedPolls(args []string) error {
	fs := flag.NewFlagSet("seed-polls", flag.ExitOnError)
	var f refsFlags
	f.register(fs)
	out := fs.String("out", "", "polls-seed.json path (default $LOADTEST_ROOT/polls-seed.json)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *out == "" {
		*out = filepath.Join(loadtestRoot(), "polls-seed.json")
	}
	ctx := context.Background()
	a, sf, err := f.resolveRefs(ctx)
	if err != nil {
		return err
	}
	ps, err := seedPolls(ctx, a, sf)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return err
	}
	tmp := *out + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, *out)
}

func seedPolls(ctx context.Context, a *api, sf seedFile) (pollsSeed, error) {
	plan, err := makePollsPlan(sf)
	if err != nil {
		return pollsSeed{}, err
	}
	start := time.Now()
	log.Printf("seed-polls: writing %d block specs, %d copy docs, %d reply chains, %d asks, %d messages, %d full answer windows",
		len(plan.blockSpecs), len(plan.copies), len(plan.chains), len(plan.asks), len(plan.messages), len(plan.fullWindows))

	// Phase 1: append question blocks to 300 seeded specs.
	if err := writePollsBlockSpecs(ctx, a, plan.blockSpecs); err != nil {
		return pollsSeed{}, err
	}
	log.Printf("seed-polls: uploaded %d specs with question blocks in %s; waiting for ask-block settlement",
		len(plan.blockSpecs), time.Since(start).Round(time.Second))

	// Phase 2: wait for settlement to index every block ask on those 300 specs.
	blockAskIDs, err := awaitPollsBlockAsks(ctx, a, plan.blockSpecs)
	if err != nil {
		return pollsSeed{}, err
	}
	log.Printf("seed-polls: %d block asks settled in %s; uploading %d copy documents",
		len(blockAskIDs), time.Since(start).Round(time.Second), len(plan.copies))

	// Phase 3: upload 60 copy documents on the same issues with exact matching q1 blocks.
	copyDocs, err := writePollsCopyDocs(ctx, a, plan.copies, blockAskIDs)
	if err != nil {
		return pollsSeed{}, err
	}

	// Phase 4: wait until settlement creates all 60 copied_from tuples pointing to the spec asks.
	if err := awaitPollsCopyTuples(ctx, a, copyDocs); err != nil {
		return pollsSeed{}, err
	}
	log.Printf("seed-polls: %d copy documents settled with copied_from tuples in %s",
		len(copyDocs), time.Since(start).Round(time.Second))

	// Phase 5: write 100 reply chains through the API (replies to root; stack.sh seed --polls
	// updates reply_to to chain them in one SQL statement).
	chains, err := writePollsReplyChains(ctx, a, plan.chains)
	if err != nil {
		return pollsSeed{}, err
	}
	log.Printf("seed-polls: wrote %d reply chains in %s", len(chains), time.Since(start).Round(time.Second))

	// Phase 6: write 100 unanchored asks, 100 spec-anchored asks, and 100 issue messages.
	unanchoredAsks, anchoredAsks, err := writePollsAsks(ctx, a, plan.asks)
	if err != nil {
		return pollsSeed{}, err
	}
	messages, err := writePollsMessages(ctx, a, plan.messages)
	if err != nil {
		return pollsSeed{}, err
	}
	log.Printf("seed-polls: wrote %d asks (%d unanchored, %d anchored) and %d messages in %s",
		len(unanchoredAsks)+len(anchoredAsks), len(unanchoredAsks), len(anchoredAsks), len(messages), time.Since(start).Round(time.Second))

	// Phase 7: write person comments for 200 polled sessions' answer windows.
	if err := writePollsAnswerComments(ctx, a, plan.fullWindows); err != nil {
		return pollsSeed{}, err
	}
	log.Printf("seed-polls: wrote person comments for %d sessions in %s; verifying read-back through API",
		len(plan.fullWindows), time.Since(start).Round(time.Second))

	// Phase 8: assemble pollsSeed and read back every count through Dispatch's API.
	ps := pollsSeed{
		QmapDocBlocks:       make([]string, len(plan.blockSpecs)),
		QmapDocCopies:       make([]string, len(copyDocs)),
		QmapDocPlain:        plan.plainDocIDs,
		QmapAsk:             append(slices.Clone(unanchoredAsks), anchoredAsks...),
		QmapComment:         make([]string, len(chains)),
		QmapMessage:         messages,
		AnswersSessionEmpty: plan.emptySessions,
		AnswersSessionFull:  make([]string, len(plan.fullWindows)),
		BlockDocs:           make([]pollsBlockDoc, len(plan.blockSpecs)),
		CopiedDocs:          copyDocs,
		ReplyChains:         chains,
		UnanchoredAsks:      unanchoredAsks,
		AnchoredAsks:        anchoredAsks,
	}
	for i, bs := range plan.blockSpecs {
		ps.QmapDocBlocks[i] = bs.issue.ArtifactID
		ps.BlockDocs[i] = pollsBlockDoc{
			IssueKey:   bs.issue.Key,
			ArtifactID: bs.issue.ArtifactID,
			Blocks:     len(bs.questions),
		}
	}
	for i, cd := range copyDocs {
		ps.QmapDocCopies[i] = cd.ArtifactID
	}
	for i, ch := range chains {
		ps.QmapComment[i] = ch.CommentIDs[len(ch.CommentIDs)-1]
	}
	for i, w := range plan.fullWindows {
		ps.AnswersSessionFull[i] = w.sessionID
	}

	windows, err := verifyPollsReadBack(ctx, a, plan, ps)
	if err != nil {
		return pollsSeed{}, err
	}
	ps.AnswersWindows = windows

	// Phase 9: the question page's graph on an issue of a project of its own, recorded under
	// the page key.
	if ps.Page, err = seedPollsPage(ctx, a, pageGraphJSON); err != nil {
		return pollsSeed{}, err
	}
	log.Printf("seed-polls: seeded the question page's graph on %s (%d ids) in %s",
		ps.Page.IssueKey, len(ps.Page.IDs), time.Since(start).Round(time.Second))
	log.Printf("seed-polls: done and verified in %s", time.Since(start).Round(time.Second))
	return ps, nil
}

// seedPollsPage seeds the page graph whose bytes are raw (map-page-seed.json): its writes in the
// graph's order (writePollsPage), then the wait until settlement makes each block's ask, as the
// browser fixture waits for it (awaitPollsPageBlocks), then the check that each anchored write is
// anchored to its document (checkPollsPageAnchors). It answers the page key, refused where it
// misses an id of the graph.
func seedPollsPage(ctx context.Context, a *api, raw []byte) (*pollsPageSeed, error) {
	g, err := parsePageGraph(raw)
	if err != nil {
		return nil, err
	}
	ids, err := writePollsPage(ctx, a, g)
	if err != nil {
		return nil, err
	}
	if err := awaitPollsPageBlocks(ctx, a, g, ids); err != nil {
		return nil, err
	}
	if err := checkPollsPageAnchors(ctx, a, g, ids); err != nil {
		return nil, err
	}
	page := &pollsPageSeed{GraphSHA256: sha256Hex(raw), Project: g.Project.Key, IssueKey: ids[g.Issue.ID], Writer: pollsPageWriter, IDs: ids}
	if err := page.check(g, raw); err != nil {
		return nil, err
	}
	return page, nil
}
