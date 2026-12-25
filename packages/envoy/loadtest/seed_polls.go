package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	pollsWorkers            = 8
	pollsBlockSpecCount     = 300
	pollsCopyDocCount       = 60
	pollsChainDepth1Count   = 60
	pollsChainDepth5Count   = 30
	pollsChainDepth50Count  = 10
	pollsChainCount         = pollsChainDepth1Count + pollsChainDepth5Count + pollsChainDepth50Count
	pollsUnanchoredAskCount = 100
	pollsAnchoredAskCount   = 100
	pollsMessageCount       = 100
	pollsSessionCount       = 400
	pollsPassingWindowMin   = 20
	pollsAnswersMaxChars    = 8000
	pollsCopyDocName        = "polls-copy-q1.md"
	pollsSettleTimeout      = 15 * time.Minute
	pollsSettlePoll         = 250 * time.Millisecond
)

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
	sessionID string
	issue     seedIssue
	items     int
	textLen   int
	person    string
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
	blockCounts := [5]int{1, 1, 2, 2, 3}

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

	for i := range pollsMessageCount {
		is := p.blockSpecs[3*i].issue
		p.messages = append(p.messages, pollsMessagePlan{
			issue: is,
			body:  fmt.Sprintf("Polls fixture message %03d on %s for question-map scope.", i+1, is.Key),
		})
	}

	for s := range pollsSessionCount {
		sid := sessionID(s)
		if s%2 == 1 {
			p.emptySessions = append(p.emptySessions, sid)
			continue
		}
		m := s / 2
		is := sf.Issues[s]
		var items, textLen int
		passes := m%10 == 0
		if passes {
			j := m / 10
			items = 5 + (j*20)/19
			textLen = (pollsAnswersMaxChars / (items - 1)) + 1
		} else {
			items = 1 + (m % 25)
			textLen = 20 + ((m * 13) % 221)
		}
		p.fullWindows = append(p.fullWindows, pollsWindowPlan{
			sessionID: sid,
			issue:     is,
			items:     items,
			textLen:   textLen,
			person:    fmt.Sprintf("person-%d", m%7),
		})
	}

	return p, nil
}

func runSeedPolls(args []string) error {
	fs := newCommandFlagSet("seed-polls", "[flags]", fmt.Sprintf(`Adds the polls run's fixtures to the seed through the Dispatch API, planned from seed.json, and
writes polls-seed.json once Dispatch's API reads every fixture back. stack.sh seed --polls runs it
after seed-refs. The seed needs at least %d issues, the first %d routed to ses-lg-0000 onward.

Fixtures, each written as an agent session on an issue outside the polled sessions' issues:
  question blocks on %d seeded specs, one, two or three blocks each; the seed waits for
    Dispatch's settlement to index each block's ask;
  %d copy documents (%s) that repeat a spec's first block, and the copied_from tuple
    settlement makes from each to its spec's ask;
  %d reply chains, %d of depth 1, %d of depth 5 and %d of depth 50, each comment written as a
    reply to its root; stack.sh seed --polls then links each chain's reply_to in one statement;
  %d unanchored asks, %d asks anchored on their issue's spec, and %d issue messages.
And person comments in the answers windows of the even polled sessions: %d sessions with 1 to 25
items each, %d of them whose text passes the answers poll's max_chars=%d. The odd %d sessions stay
empty. A settlement wait gives up after %s.

polls-seed.json holds the ids the polls route mix's placeholders take (qmap_doc_blocks,
qmap_doc_copies, qmap_doc_plain, qmap_ask, qmap_comment, qmap_message, answers_session_empty,
answers_session_full) and the fixtures as read back (block_docs, copied_docs, reply_chains,
unanchored_asks, anchored_asks, answers_windows). loadgen run reads it for the polls route mix,
stack.sh seed --polls for the reply chains, and polls-check.sh before each polls step's window.`,
		pollsSessionCount+pollsBlockSpecCount, pollsSessionCount,
		pollsBlockSpecCount,
		pollsCopyDocCount, pollsCopyDocName,
		pollsChainCount, pollsChainDepth1Count, pollsChainDepth5Count, pollsChainDepth50Count,
		pollsUnanchoredAskCount, pollsAnchoredAskCount, pollsMessageCount,
		pollsSessionCount/2, pollsPassingWindowMin, pollsAnswersMaxChars, pollsSessionCount/2,
		pollsSettleTimeout))
	var f refsFlags
	f.register(fs)
	out := fs.String("out", "", "polls-seed.json path (default $LOADTEST_ROOT/polls-seed.json)")
	if err := parseCommandFlags(fs, args); err != nil {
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
	ps, err := seedPolls(ctx, a, sf, newLogger("seed-polls"))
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

func seedPolls(ctx context.Context, a *api, sf seedFile, lg *log.Logger) (pollsSeed, error) {
	plan, err := makePollsPlan(sf)
	if err != nil {
		return pollsSeed{}, err
	}
	start := time.Now()
	lg.Printf("writing %d block specs, %d copy docs, %d reply chains, %d asks, %d messages, %d full answer windows",
		len(plan.blockSpecs), len(plan.copies), len(plan.chains), len(plan.asks), len(plan.messages), len(plan.fullWindows))

	if err := writePollsBlockSpecs(ctx, a, plan.blockSpecs, lg); err != nil {
		return pollsSeed{}, err
	}
	lg.Printf("uploaded %d specs with question blocks in %s; waiting for ask-block settlement",
		len(plan.blockSpecs), time.Since(start).Round(time.Second))

	blockAskIDs, err := awaitPollsBlockAsks(ctx, a, plan.blockSpecs)
	if err != nil {
		return pollsSeed{}, err
	}
	lg.Printf("%d block asks settled in %s; uploading %d copy documents",
		len(blockAskIDs), time.Since(start).Round(time.Second), len(plan.copies))

	copyDocs, err := writePollsCopyDocs(ctx, a, plan.copies, blockAskIDs)
	if err != nil {
		return pollsSeed{}, err
	}

	if err := awaitPollsCopyTuples(ctx, a, copyDocs); err != nil {
		return pollsSeed{}, err
	}
	lg.Printf("%d copy documents settled with copied_from tuples in %s",
		len(copyDocs), time.Since(start).Round(time.Second))

	chains, err := writePollsReplyChains(ctx, a, plan.chains)
	if err != nil {
		return pollsSeed{}, err
	}
	lg.Printf("wrote %d reply chains in %s", len(chains), time.Since(start).Round(time.Second))

	unanchoredAsks, anchoredAsks, err := writePollsAsks(ctx, a, plan.asks)
	if err != nil {
		return pollsSeed{}, err
	}
	messages, err := writePollsMessages(ctx, a, plan.messages)
	if err != nil {
		return pollsSeed{}, err
	}
	lg.Printf("wrote %d asks (%d unanchored, %d anchored) and %d messages in %s",
		len(unanchoredAsks)+len(anchoredAsks), len(unanchoredAsks), len(anchoredAsks), len(messages), time.Since(start).Round(time.Second))

	if err := writePollsAnswerComments(ctx, a, plan.fullWindows, lg); err != nil {
		return pollsSeed{}, err
	}
	lg.Printf("wrote person comments for %d sessions in %s; verifying read-back through API",
		len(plan.fullWindows), time.Since(start).Round(time.Second))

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

	windows, err := verifyPollsReadBack(ctx, a, plan, ps, lg)
	if err != nil {
		return pollsSeed{}, err
	}
	ps.AnswersWindows = windows
	lg.Printf("done and verified in %s", time.Since(start).Round(time.Second))
	return ps, nil
}
