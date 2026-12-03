package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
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
// to link reply chains, and by `polls-check.sh` before each step window.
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
	switch placeholder {
	case "qmap_doc_blocks":
		return ps.QmapDocBlocks
	case "qmap_doc_copies":
		return ps.QmapDocCopies
	case "qmap_doc_plain":
		return ps.QmapDocPlain
	case "qmap_ask":
		return ps.QmapAsk
	case "qmap_comment":
		return ps.QmapComment
	case "qmap_message":
		return ps.QmapMessage
	case "answers_session_empty":
		return ps.AnswersSessionEmpty
	case "answers_session_full":
		return ps.AnswersSessionFull
	default:
		return nil
	}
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

func pollsQuestionBlockMarkdown(blockID, question string) string {
	return ":::ask{#" + blockID + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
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

// pollsCommentBody builds a deterministic ASCII string of exactly n bytes with no leading or
// trailing whitespace, so UTF-16 code units equal n and Dispatch's trim checks keep every byte.
func pollsCommentBody(seed uint64, prefix string, n int) string {
	if n <= 0 {
		return ""
	}
	r := rand.New(rand.NewPCG(seed, 7292))
	var b strings.Builder
	b.Grow(n + 32)
	b.WriteString(prefix)
	for b.Len() < n {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(words[r.IntN(len(words))])
	}
	out := []byte(b.String()[:n])
	if out[len(out)-1] == ' ' {
		out[len(out)-1] = '.'
	}
	if out[0] == ' ' {
		out[0] = 'P'
	}
	return string(out)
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
	log.Printf("seed-polls: done and verified in %s", time.Since(start).Round(time.Second))
	return ps, nil
}

func writePollsBlockSpecs(ctx context.Context, a *api, specs []pollsBlockSpecPlan) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	var done atomic.Int64
	for _, bs := range specs {
		g.Go(func() error {
			res := a.callRetry(gctx, http.MethodGet, "/api/v1/artifacts/"+bs.issue.ArtifactID+"/text", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read spec %s (%s): %d %s %v", bs.issue.Key, bs.issue.ArtifactID, res.status, trunc(res.body), res.err)
			}
			var doc struct {
				Markdown string `json:"markdown"`
				Token    string `json:"token"`
			}
			if err := json.Unmarshal(res.body, &doc); err != nil || doc.Token == "" {
				return fmt.Errorf("decode spec %s text: %v %s", bs.issue.Key, err, trunc(res.body))
			}
			var content strings.Builder
			content.WriteString(strings.TrimRight(doc.Markdown, "\n"))
			content.WriteString("\n\n## Polls Questions\n")
			for _, q := range bs.questions {
				content.WriteByte('\n')
				content.WriteString(pollsQuestionBlockMarkdown(q.blockID, q.question))
			}
			body := map[string]any{
				"name":         specName,
				"content":      content.String(),
				"summary":      "seed-polls question blocks",
				"precondition": map[string]any{"document": doc.Token},
				"actor":        sessionActor("ses-polls"),
			}
			up := a.callRetryKeyed(gctx, http.MethodPost, "/api/v1/issues/"+bs.issue.Key+"/artifacts", who{}, body, "polls-spec-"+bs.issue.Key)
			if !up.landed() && (up.err != nil || up.status != http.StatusCreated) {
				return fmt.Errorf("upload spec with blocks on %s: %d %s %v", bs.issue.Key, up.status, trunc(up.body), up.err)
			}
			if n := done.Add(1); n%100 == 0 {
				log.Printf("seed-polls: uploaded %d/%d block specs", n, len(specs))
			}
			return nil
		})
	}
	return g.Wait()
}

type blockAskKey struct {
	issueKey string
	blockID  string
}

func awaitPollsBlockAsks(ctx context.Context, a *api, specs []pollsBlockSpecPlan) (map[blockAskKey]string, error) {
	deadline := time.Now().Add(pollsSettleTimeout)
	found := map[blockAskKey]string{}
	pending := make([]pollsBlockSpecPlan, len(specs))
	copy(pending, specs)

	for len(pending) > 0 {
		var nextPending []pollsBlockSpecPlan
		for _, bs := range pending {
			res := a.callRetry(ctx, http.MethodGet, "/api/v1/issues/"+bs.issue.Key+"/asks?state=all", who{}, nil)
			if !res.ok() {
				return nil, fmt.Errorf("list asks on %s: %d %s %v", bs.issue.Key, res.status, trunc(res.body), res.err)
			}
			var asks []struct {
				ID            string  `json:"id"`
				BlockID       *string `json:"block_id"`
				BlockArtifact *struct {
					ID string `json:"id"`
				} `json:"block_artifact"`
			}
			if err := json.Unmarshal(res.body, &asks); err != nil {
				return nil, fmt.Errorf("decode asks on %s: %w", bs.issue.Key, err)
			}
			matched := 0
			for _, q := range bs.questions {
				for _, ask := range asks {
					if ask.BlockID != nil && *ask.BlockID == q.blockID && ask.BlockArtifact != nil && ask.BlockArtifact.ID == bs.issue.ArtifactID {
						found[blockAskKey{bs.issue.Key, q.blockID}] = ask.ID
						matched++
						break
					}
				}
			}
			if matched < len(bs.questions) {
				nextPending = append(nextPending, bs)
			}
		}
		pending = nextPending
		if len(pending) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for block asks to settle: %d specs still pending (first: %s)", len(pending), pending[0].issue.Key)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollsSettlePoll):
		}
	}
	return found, nil
}

func writePollsCopyDocs(ctx context.Context, a *api, copies []pollsCopyPlan, blockAskIDs map[blockAskKey]string) ([]pollsCopyDoc, error) {
	out := make([]pollsCopyDoc, len(copies))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, cp := range copies {
		sourceAskID := blockAskIDs[blockAskKey{cp.issue.Key, cp.blockID}]
		if sourceAskID == "" {
			return nil, fmt.Errorf("copy plan for %s %s has no settled source ask", cp.issue.Key, cp.blockID)
		}
		g.Go(func() error {
			body := map[string]any{
				"name":    pollsCopyDocName,
				"content": "# Copied Question\n\n" + pollsQuestionBlockMarkdown(cp.blockID, cp.question),
				"actor":   sessionActor("ses-polls"),
			}
			res := a.callRetryKeyed(gctx, http.MethodPost, "/api/v1/issues/"+cp.issue.Key+"/artifacts", who{}, body, "polls-copy-"+cp.issue.Key)
			landed := res.landed()
			if !landed && (res.err != nil || res.status != http.StatusCreated) {
				return fmt.Errorf("upload copy doc on %s: %d %s %v", cp.issue.Key, res.status, trunc(res.body), res.err)
			}
			artifactID := ""
			if !landed {
				artifactID = idOf(res.body)
			} else {
				var err error
				artifactID, err = refReadBack(gctx, a, cp.issue.Key, pollsCopyDocName)
				if err != nil {
					return err
				}
			}
			if artifactID == "" {
				return fmt.Errorf("upload copy doc on %s: no artifact id in %s", cp.issue.Key, trunc(res.body))
			}
			out[i] = pollsCopyDoc{
				IssueKey:         cp.issue.Key,
				ArtifactID:       artifactID,
				SourceArtifactID: cp.sourceArtifactID,
				BlockID:          cp.blockID,
				SourceAskID:      sourceAskID,
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

type pollsQuestionMapAnswer struct {
	Document  string `json:"document"`
	Questions []struct {
		BlockID   string `json:"block_id"`
		Ask       string `json:"ask"`
		Reference string `json:"reference"`
	} `json:"questions"`
}

func awaitPollsCopyTuples(ctx context.Context, a *api, copyDocs []pollsCopyDoc) error {
	deadline := time.Now().Add(pollsSettleTimeout)
	pending := slices.Clone(copyDocs)

	for len(pending) > 0 {
		var nextPending []pollsCopyDoc
		for _, cd := range pending {
			res := a.callRetry(ctx, http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+cd.ArtifactID, who{person: seedPerson}, nil)
			if !res.ok() {
				return fmt.Errorf("read question map of copy %s (%s): %d %s %v", cd.IssueKey, cd.ArtifactID, res.status, trunc(res.body), res.err)
			}
			var qm pollsQuestionMapAnswer
			if err := json.Unmarshal(res.body, &qm); err != nil {
				return fmt.Errorf("decode question map of copy %s: %w", cd.ArtifactID, err)
			}
			settledAsCopy := false
			for _, q := range qm.Questions {
				if q.BlockID == cd.BlockID {
					if q.Ask == cd.SourceAskID {
						settledAsCopy = true
					} else {
						return fmt.Errorf("copy doc %s on %s settled block %s to own ask %s instead of copying %s",
							cd.ArtifactID, cd.IssueKey, cd.BlockID, q.Ask, cd.SourceAskID)
					}
					break
				}
			}
			if !settledAsCopy {
				nextPending = append(nextPending, cd)
			}
		}
		pending = nextPending
		if len(pending) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %d copy documents to settle copied_from tuples (first: %s %s)",
				len(pending), pending[0].IssueKey, pending[0].ArtifactID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollsSettlePoll):
		}
	}
	return nil
}

// pollsWrittenID is the id of what a keyed write of the polls seed made: the id its 2xx answer
// names, or, for a write that landed with no answer to give (callResult.landed), the id of the
// element of the list a GET of list answers whose field (under within, where within is not "")
// holds text, as refReadBack finds a landed document by its name. Every body and question the
// polls seed writes is one object's own, so at most one element holds it.
func pollsWrittenID(ctx context.Context, a *api, res callResult, list, within, field, text string) (string, error) {
	if !res.landed() {
		if !res.ok() {
			return "", fmt.Errorf("%d %s %v", res.status, trunc(res.body), res.err)
		}
		if id := idOf(res.body); id != "" {
			return id, nil
		}
		return "", fmt.Errorf("no id in %s", trunc(res.body))
	}
	back := a.callRetry(ctx, http.MethodGet, list, who{}, nil)
	if !back.ok() {
		return "", fmt.Errorf("landed, and the read back of %s answered %d %s %v", list, back.status, trunc(back.body), back.err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(back.body, &rows); err != nil {
		return "", fmt.Errorf("landed, and the read back of %s: %w", list, err)
	}
	for _, row := range rows {
		if within != "" {
			var inner map[string]json.RawMessage
			if json.Unmarshal(row[within], &inner) != nil {
				continue
			}
			row = inner
		}
		var got, id string
		if json.Unmarshal(row[field], &got) == nil && got == text && json.Unmarshal(row["id"], &id) == nil && id != "" {
			return id, nil
		}
	}
	return "", fmt.Errorf("landed, and %s holds nothing whose %s is %q", list, field, text)
}

func writePollsReplyChains(ctx context.Context, a *api, chains []pollsChainPlan) ([]pollsReplyChain, error) {
	out := make([]pollsReplyChain, len(chains))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, ch := range chains {
		g.Go(func() error {
			comments := "/api/v1/issues/" + ch.issue.Key + "/comments"
			ids := make([]string, 0, ch.depth+1)
			rootText := fmt.Sprintf("Polls reply chain %03d root (depth %d) on %s.", i+1, ch.depth, ch.issue.Key)
			rootBody := map[string]any{
				"body":  rootText,
				"actor": sessionActor("ses-polls"),
			}
			rootRes := a.callRetryKeyed(gctx, http.MethodPost, comments, who{}, rootBody, fmt.Sprintf("polls-chain-%03d-0", i))
			rootID, err := pollsWrittenID(gctx, a, rootRes, comments, "", "body", rootText)
			if err != nil {
				return fmt.Errorf("create chain %d root on %s: %w", i, ch.issue.Key, err)
			}
			ids = append(ids, rootID)
			for step := 1; step <= ch.depth; step++ {
				replyText := fmt.Sprintf("Polls reply chain %03d step %d/%d on %s.", i+1, step, ch.depth, ch.issue.Key)
				replyBody := map[string]any{
					"body":     replyText,
					"reply_to": rootID,
					"actor":    sessionActor("ses-polls"),
				}
				res := a.callRetryKeyed(gctx, http.MethodPost, comments, who{}, replyBody, fmt.Sprintf("polls-chain-%03d-%d", i, step))
				cid, err := pollsWrittenID(gctx, a, res, comments, "", "body", replyText)
				if err != nil {
					return fmt.Errorf("create chain %d reply %d on %s: %w", i, step, ch.issue.Key, err)
				}
				ids = append(ids, cid)
			}
			out[i] = pollsReplyChain{
				IssueKey:   ch.issue.Key,
				Depth:      ch.depth,
				CommentIDs: ids,
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

func writePollsAsks(ctx context.Context, a *api, asks []pollsAskPlan) (unanchored, anchored []string, err error) {
	ids := make([]string, len(asks))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, ak := range asks {
		g.Go(func() error {
			body := map[string]any{
				"question": ak.question,
				"urgency":  "med",
				"actor":    sessionActor("ses-polls"),
			}
			if ak.anchored {
				body["anchor"] = map[string]any{"artifact": "spec", "quote": ak.quote}
			}
			asks := "/api/v1/issues/" + ak.issue.Key + "/asks"
			res := a.callRetryKeyed(gctx, http.MethodPost, asks, who{}, body, fmt.Sprintf("polls-ask-%03d", i))
			id, err := pollsWrittenID(gctx, a, res, asks+"?state=all", "", "question", ak.question)
			if err != nil {
				return fmt.Errorf("create ask %d on %s: %w", i, ak.issue.Key, err)
			}
			ids[i] = id
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, nil, err
	}
	for i, ak := range asks {
		if ak.anchored {
			anchored = append(anchored, ids[i])
		} else {
			unanchored = append(unanchored, ids[i])
		}
	}
	return unanchored, anchored, nil
}

func writePollsMessages(ctx context.Context, a *api, msgs []pollsMessagePlan) ([]string, error) {
	ids := make([]string, len(msgs))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, m := range msgs {
		g.Go(func() error {
			body := map[string]any{
				"body":  m.body,
				"actor": sessionActor("ses-polls"),
			}
			messages := "/api/v1/issues/" + m.issue.Key + "/messages"
			res := a.callRetryKeyed(gctx, http.MethodPost, messages, who{}, body, fmt.Sprintf("polls-msg-%03d", i))
			id, err := pollsWrittenID(gctx, a, res, messages, "message", "body", m.body)
			if err != nil {
				return fmt.Errorf("create message %d on %s: %w", i, m.issue.Key, err)
			}
			ids[i] = id
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return ids, nil
}

func writePollsAnswerComments(ctx context.Context, a *api, windows []pollsWindowPlan) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	var written atomic.Int64
	for wi, w := range windows {
		g.Go(func() error {
			for item := range w.items {
				prefix := fmt.Sprintf("Polls answer %s #%02d: ", w.sessionID, item+1)
				text := pollsCommentBody(uint64(wi)*100+uint64(item)+1, prefix, w.textLen)
				body := map[string]any{"body": text}
				res := a.callRetryKeyed(gctx, http.MethodPost, "/api/v1/issues/"+w.issue.Key+"/comments",
					who{person: w.person}, body, fmt.Sprintf("polls-ans-%03d-%02d", wi, item))
				if !res.landed() && !res.ok() {
					return fmt.Errorf("create person comment %d/%d on %s (%s): %d %s %v",
						item+1, w.items, w.issue.Key, w.sessionID, res.status, trunc(res.body), res.err)
				}
				if n := written.Add(1); n%500 == 0 {
					log.Printf("seed-polls: wrote %d person answer comments", n)
				}
			}
			return nil
		})
	}
	return g.Wait()
}

type pollsAnswersResp struct {
	SessionID string `json:"session_id"`
	Total     int    `json:"total"`
	Items     []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
		Text string `json:"text"`
	} `json:"items"`
}

func verifyPollsReadBack(ctx context.Context, a *api, plan pollsPlan, ps pollsSeed) ([]pollsSessionWindow, error) {
	// 1. Block asks across all 300 block specs.
	wantBlockAsks := 0
	for _, bs := range plan.blockSpecs {
		wantBlockAsks += len(bs.questions)
	}
	var gotBlockAsks atomic.Int64
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for _, bs := range plan.blockSpecs {
		g.Go(func() error {
			res := a.callRetry(gctx, http.MethodGet, "/api/v1/issues/"+bs.issue.Key+"/asks?state=all", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read back asks on %s: %d %s %v", bs.issue.Key, res.status, trunc(res.body), res.err)
			}
			var asks []struct {
				BlockID       *string `json:"block_id"`
				BlockArtifact *struct {
					ID string `json:"id"`
				} `json:"block_artifact"`
			}
			if err := json.Unmarshal(res.body, &asks); err != nil {
				return fmt.Errorf("decode asks on %s: %w", bs.issue.Key, err)
			}
			n := 0
			for _, ask := range asks {
				if ask.BlockID != nil && ask.BlockArtifact != nil && ask.BlockArtifact.ID == bs.issue.ArtifactID {
					n++
				}
			}
			if n < len(bs.questions) {
				return fmt.Errorf("read back %s: %d block asks, want %d", bs.issue.Key, n, len(bs.questions))
			}
			gotBlockAsks.Add(int64(n))
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	if int(gotBlockAsks.Load()) < wantBlockAsks {
		return nil, fmt.Errorf("read back block asks = %d, want at least %d", gotBlockAsks.Load(), wantBlockAsks)
	}

	// 2. Copied documents via question map.
	if err := awaitPollsCopyTuples(ctx, a, ps.CopiedDocs); err != nil {
		return nil, fmt.Errorf("read back copy docs: %w", err)
	}

	// 3. Reply chains via issue comments list.
	var gotChainComments atomic.Int64
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for _, ch := range ps.ReplyChains {
		g.Go(func() error {
			res := a.callRetry(gctx, http.MethodGet, "/api/v1/issues/"+ch.IssueKey+"/comments", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read back comments on %s: %d %s %v", ch.IssueKey, res.status, trunc(res.body), res.err)
			}
			var comments []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(res.body, &comments); err != nil {
				return fmt.Errorf("decode comments on %s: %w", ch.IssueKey, err)
			}
			present := make(map[string]bool, len(comments))
			for _, c := range comments {
				present[c.ID] = true
			}
			for _, cid := range ch.CommentIDs {
				if !present[cid] {
					return fmt.Errorf("read back chain comment %s on %s: missing", cid, ch.IssueKey)
				}
			}
			gotChainComments.Add(int64(len(ch.CommentIDs)))
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// 4. Unanchored and anchored asks.
	if len(ps.UnanchoredAsks) < pollsUnanchoredAskCount || len(ps.AnchoredAsks) < pollsAnchoredAskCount {
		return nil, fmt.Errorf("recorded asks: %d unanchored, %d anchored, want %d and %d",
			len(ps.UnanchoredAsks), len(ps.AnchoredAsks), pollsUnanchoredAskCount, pollsAnchoredAskCount)
	}
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, ak := range plan.asks {
		var wantID string
		if ak.anchored {
			wantID = ps.AnchoredAsks[i-pollsUnanchoredAskCount]
		} else {
			wantID = ps.UnanchoredAsks[i]
		}
		g.Go(func() error {
			res := a.callRetry(gctx, http.MethodGet, "/api/v1/issues/"+ak.issue.Key+"/asks?state=all", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read back ask on %s: %d %s %v", ak.issue.Key, res.status, trunc(res.body), res.err)
			}
			var asks []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(res.body, &asks); err != nil {
				return fmt.Errorf("decode asks on %s: %w", ak.issue.Key, err)
			}
			for _, row := range asks {
				if row.ID == wantID {
					return nil
				}
			}
			return fmt.Errorf("read back ask %s on %s: missing", wantID, ak.issue.Key)
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// 5. Issue messages.
	if len(ps.QmapMessage) < pollsMessageCount {
		return nil, fmt.Errorf("recorded messages = %d, want %d", len(ps.QmapMessage), pollsMessageCount)
	}
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, m := range plan.messages {
		wantID := ps.QmapMessage[i]
		g.Go(func() error {
			res := a.callRetry(gctx, http.MethodGet, "/api/v1/issues/"+m.issue.Key+"/messages", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read back messages on %s: %d %s %v", m.issue.Key, res.status, trunc(res.body), res.err)
			}
			var msgs []struct {
				Message struct {
					ID string `json:"id"`
				} `json:"message"`
			}
			if err := json.Unmarshal(res.body, &msgs); err != nil {
				return fmt.Errorf("decode messages on %s: %w", m.issue.Key, err)
			}
			for _, row := range msgs {
				if row.Message.ID == wantID {
					return nil
				}
			}
			return fmt.Errorf("read back message %s on %s: missing", wantID, m.issue.Key)
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// 6. All 200 full-window sessions: wait until outbox has published every person comment so
	// GET /api/v1/agents/{session_id}/answers?max_chars=8000 serves them.
	windows := make([]pollsSessionWindow, len(plan.fullWindows))
	deadline := time.Now().Add(pollsSettleTimeout)
	var mu sync.Mutex
	remaining := make([]int, len(plan.fullWindows))
	for i := range plan.fullWindows {
		remaining[i] = i
	}
	for len(remaining) > 0 {
		var next []int
		g, gctx = errgroup.WithContext(ctx)
		g.SetLimit(pollsWorkers)
		for _, idx := range remaining {
			w := plan.fullWindows[idx]
			g.Go(func() error {
				path := fmt.Sprintf("/api/v1/agents/%s/answers?max_chars=%d", w.sessionID, pollsAnswersMaxChars)
				res := a.callRetry(gctx, http.MethodGet, path, who{}, nil)
				if !res.ok() {
					return fmt.Errorf("read answers for %s: %d %s %v", w.sessionID, res.status, trunc(res.body), res.err)
				}
				var ans pollsAnswersResp
				if err := json.Unmarshal(res.body, &ans); err != nil {
					return fmt.Errorf("decode answers for %s: %w", w.sessionID, err)
				}
				if ans.Total < w.items {
					mu.Lock()
					next = append(next, idx)
					mu.Unlock()
					return nil
				}
				returnedChars := 0
				for _, it := range ans.Items {
					returnedChars += len(it.Text)
				}
				windows[idx] = pollsSessionWindow{
					SessionID:      w.sessionID,
					IssueKey:       w.issue.Key,
					Items:          ans.Total,
					TotalChars:     w.items * w.textLen,
					BodyBytes:      len(res.body),
					PassesMaxChars: len(ans.Items) < ans.Total || returnedChars > pollsAnswersMaxChars,
				}
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return nil, err
		}
		remaining = next
		if len(remaining) == 0 {
			break
		}
		if time.Now().After(deadline) {
			w := plan.fullWindows[remaining[0]]
			return nil, fmt.Errorf("timed out waiting for %d full-window sessions to publish answers (first: %s on %s, want %d items)",
				len(remaining), w.sessionID, w.issue.Key, w.items)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollsSettlePoll):
		}
	}

	passingCount, minFullBody, maxFullBody := 0, 0, 0
	for _, w := range windows {
		if w.PassesMaxChars {
			passingCount++
		}
		if minFullBody == 0 || w.BodyBytes < minFullBody {
			minFullBody = w.BodyBytes
		}
		if w.BodyBytes > maxFullBody {
			maxFullBody = w.BodyBytes
		}
	}
	if passingCount < pollsPassingWindowMin {
		return nil, fmt.Errorf("only %d answer windows pass max_chars=%d, want at least %d",
			passingCount, pollsAnswersMaxChars, pollsPassingWindowMin)
	}

	// 7. All 200 empty-window sessions must answer 0 items.
	minEmptyBody := 0
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for _, sid := range plan.emptySessions {
		g.Go(func() error {
			path := fmt.Sprintf("/api/v1/agents/%s/answers?max_chars=%d", sid, pollsAnswersMaxChars)
			res := a.callRetry(gctx, http.MethodGet, path, who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read empty answers for %s: %d %s %v", sid, res.status, trunc(res.body), res.err)
			}
			var ans pollsAnswersResp
			if err := json.Unmarshal(res.body, &ans); err != nil {
				return fmt.Errorf("decode empty answers for %s: %w", sid, err)
			}
			if ans.Total != 0 || len(ans.Items) != 0 {
				return fmt.Errorf("empty session %s returned %d total (%d items), want 0", sid, ans.Total, len(ans.Items))
			}
			mu.Lock()
			if minEmptyBody == 0 || len(res.body) < minEmptyBody {
				minEmptyBody = len(res.body)
			}
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	log.Printf("seed-polls: verified %d block asks, %d copy docs, %d chain comments, %d asks, %d messages, %d full windows (%d passing max_chars=%d, body %d..%d B), %d empty windows (body at least %d B)",
		gotBlockAsks.Load(), len(ps.CopiedDocs), gotChainComments.Load(), len(ps.QmapAsk), len(ps.QmapMessage),
		len(windows), passingCount, pollsAnswersMaxChars, minFullBody, maxFullBody, len(plan.emptySessions), minEmptyBody)
	return windows, nil
}
