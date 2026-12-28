package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	dispatchtext "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const replaySeedActorID = "ses-replay-seed"

const placeholderTitle = "placeholder"

const padToken = "zqpad"

type seedIssuePlan struct {
	Key    string
	Number int
	Issue  *replayIssue
}

func (p seedIssuePlan) placeholder() bool { return p.Issue == nil }

func readKeysFile(path string) (map[string]bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	keys := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		for _, k := range strings.FieldsFunc(line, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
			keys[k] = true
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("keys file %s names no issue", path)
	}
	return keys, nil
}

func planIssues(st replayState, keys map[string]bool) ([]seedIssuePlan, error) {
	plans := make([]seedIssuePlan, 0, len(st.Issues))
	seen := map[string]bool{}
	for i := range st.Issues {
		is := &st.Issues[i]
		if is.Number != i+1 || is.Key != fmt.Sprintf("%s-%d", st.Project, is.Number) {
			return nil, fmt.Errorf("state.json issue %d is %s (number %d): the issues must be every number from 1 in order", i+1, is.Key, is.Number)
		}
		p := seedIssuePlan{Key: is.Key, Number: is.Number}
		if is.Exists && (keys == nil || keys[is.Key]) {
			p.Issue = is
			seen[is.Key] = true
		}
		plans = append(plans, p)
	}
	var missing []string
	for k := range keys {
		if !seen[k] {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("keys file names issues the bundle does not hold at its instant: %s", strings.Join(missing, ", "))
	}
	return plans, nil
}

type commentStepKind string

const (
	commentAnchored commentStepKind = "comment-anchored"
	commentReply    commentStepKind = "comment-reply"
	commentPlain    commentStepKind = "comment-plain"
)

type commentStep struct {
	C       replayComment
	Kind    commentStepKind
	RootDoc string
}

type commentPlan struct {
	Main                                       []commentStep
	ByAsk                                      map[string][]commentStep
	Resolve                                    []replayComment
	SkippedResolved, SkippedAsk, SkippedOrphan int
}

func planComments(is *replayIssue) commentPlan {
	plan := commentPlan{ByAsk: map[string][]commentStep{}}
	openAsk := map[string]bool{}
	for _, a := range is.Asks {
		openAsk[a.ID] = a.State != "resolved"
	}
	roots := map[string]*replayComment{}
	for i := range is.Comments {
		if c := &is.Comments[i]; c.ReplyTo == nil {
			roots[c.ID] = c
		}
	}
	for _, c := range is.Comments {
		root := &c
		if c.ReplyTo != nil {
			id := *c.ReplyTo
			if c.ThreadRootID != nil {
				id = *c.ThreadRootID
			}
			if root = roots[id]; root == nil {
				plan.SkippedOrphan++
				continue
			}
		}
		if !root.Open && !root.WindowRefs {
			plan.SkippedResolved++
			continue
		}
		if root.AskID != nil && !openAsk[*root.AskID] {
			plan.SkippedAsk++
			continue
		}
		step := commentStep{C: c, Kind: commentPlain}
		if root.Anchor != nil {
			step.RootDoc = root.Anchor.ArtifactID
		}
		switch {
		case c.ReplyTo != nil:
			step.Kind = commentReply
		case c.Anchor != nil:
			step.Kind = commentAnchored
		}
		if root.AskID != nil {
			plan.ByAsk[*root.AskID] = append(plan.ByAsk[*root.AskID], step)
		} else {
			plan.Main = append(plan.Main, step)
		}
		if c.ReplyTo == nil && !c.Open {
			plan.Resolve = append(plan.Resolve, c)
		}
	}
	return plan
}

func splitAtAnswer(thread []commentStep, answer *replayAskAnswer) (before, after []commentStep) {
	if answer == nil {
		return thread, nil
	}
	for i, s := range thread {
		if !s.C.CreatedAt.Before(answer.At) {
			return thread[:i], thread[i:]
		}
	}
	return thread, nil
}

const fallbackSyntax = "`*_~[](){}<>#|\\!:=&\"$^@"

var blockMarker = regexp.MustCompile(`^(?:[-*+]|\d+[.)]|>)\s+`)

func withoutBlockMarkers(text string) string {
	for loc := blockMarker.FindStringIndex(text); loc != nil; loc = blockMarker.FindStringIndex(text) {
		text = text[loc[1]:]
	}
	return text
}

func fallbackCandidates(text string) []string {
	var out []string
	seen := map[string]bool{}
	code := dispatchtext.CodeBlockLines(text)
	inFront := false
	directive := 0
	for i, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if i == 0 && trimmed == "---" {
			inFront = true
			continue
		}
		if inFront {
			if trimmed == "---" {
				inFront = false
			}
			continue
		}
		if code[i] {
			continue
		}
		if strings.HasPrefix(trimmed, ":::") {
			if trimmed == ":::" {
				directive = max(0, directive-1)
			} else {
				directive++
			}
			continue
		}
		if directive > 0 || strings.HasPrefix(line, "    ") {
			continue
		}
		trimmed = withoutBlockMarkers(trimmed)
		segments := []string{trimmed}
		if strings.HasPrefix(trimmed, "|") {
			segments = strings.Split(trimmed, "|")
		}
		var lineSentences []string
		for _, seg := range segments {
			lineSentences = append(lineSentences, sentences(strings.TrimSpace(seg))...)
		}
		for _, s := range lineSentences {
			if len(s) < 20 || len(s) > 200 || seen[s] {
				continue
			}
			seen[s] = true
			r := s[0]
			if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z') || strings.ContainsAny(s, fallbackSyntax+"\t") ||
				strings.Contains(s, "  ") || strings.Contains(s, padToken) || strings.Count(text, s) != 1 {
				continue
			}
			out = append(out, s)
		}
	}
	return out
}

func sentences(line string) []string {
	var out []string
	for line != "" {
		cut := -1
		for i := 0; i+1 < len(line); i++ {
			if (line[i] == '.' || line[i] == '?' || line[i] == ';') && line[i+1] == ' ' {
				cut = i + 1
				break
			}
		}
		if cut < 0 {
			out = append(out, strings.TrimSpace(line))
			break
		}
		out = append(out, strings.TrimSpace(line[:cut]))
		line = line[cut:]
	}
	return out
}

const fallbackAttempts = 8

func fallbackOrder(rngSeed uint64, docID, itemID string, candidates []string) []string {
	if len(candidates) == 0 {
		return nil
	}
	h := fnv.New64a()
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], rngSeed)
	h.Write(b[:])
	h.Write([]byte(docID))
	stream := h.Sum64()
	h.Reset()
	h.Write([]byte(itemID))
	r := rand.New(rand.NewPCG(stream, h.Sum64()))
	perm := r.Perm(len(candidates))
	out := make([]string, 0, min(len(perm), fallbackAttempts))
	for _, i := range perm[:min(len(perm), fallbackAttempts)] {
		out = append(out, candidates[i])
	}
	return out
}

var approvalPrefix = regexp.MustCompile(`^Approve .* \(version \d+\)\?( |$)`)

func approvalSummary(question string) string {
	loc := approvalPrefix.FindStringIndex(question)
	if loc == nil {
		return strings.TrimSpace(question)
	}
	return strings.TrimSpace(question[loc[1]:])
}

func reviewFor(ans *replayAskAnswer) (map[string]any, error) {
	if ans == nil || len(ans.Selected) != 1 {
		return nil, fmt.Errorf("an approval answer selects exactly one option")
	}
	switch ans.Selected[0] {
	case "Approve":
		body := map[string]any{"state": "approved"}
		if ans.Text != nil && strings.TrimSpace(*ans.Text) != "" {
			body["reason"] = *ans.Text
		}
		return body, nil
	case "Request changes":
		if ans.Text == nil || strings.TrimSpace(*ans.Text) == "" {
			return nil, fmt.Errorf("a request for changes needs the answer's text as its reason")
		}
		return map[string]any{"state": "changes_requested", "reason": *ans.Text}, nil
	}
	return nil, fmt.Errorf("approval option %d characters long is neither Approve nor Request changes", len(ans.Selected[0]))
}

type liveIssue struct {
	Status    string   `json:"status"`
	Priority  *int     `json:"priority"`
	Labels    []string `json:"labels"`
	Parent    *string  `json:"parent"`
	BlockedBy []string `json:"blocked_by"`
	Route     *string  `json:"route"`
	Claim     *struct {
		Actor replayActor `json:"actor"`
		At    time.Time   `json:"at"`
	} `json:"claim"`
}

func issuePatch(cur liveIssue, want *replayIssue) map[string]any {
	body := map[string]any{}
	if want == nil {
		if cur.Status != "done" {
			body["status"] = "done"
		}
		return nilIfEmpty(body)
	}
	if want.Status != "" && want.Status != cur.Status {
		body["status"] = want.Status
	}
	if !equalIntPtr(want.Priority, cur.Priority) {
		body["priority"] = want.Priority
	}
	if !sameSet(want.Labels, cur.Labels) {
		body["labels"] = nonNil(want.Labels)
	}
	if !equalStrPtr(want.Parent, cur.Parent) {
		body["parent"] = want.Parent
	}
	if !sameSet(want.BlockedBy, cur.BlockedBy) {
		body["blocked_by"] = nonNil(want.BlockedBy)
		body["needs"] = body["blocked_by"]
	}
	if want.Route != nil && !equalStrPtr(want.Route, cur.Route) {
		body["route"] = *want.Route
	}
	return nilIfEmpty(body)
}

func nilIfEmpty(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	return m
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func equalIntPtr(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func equalStrPtr(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func sameSet(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}

func claimWanted(cur liveIssue, want *replayIssue) bool {
	if want == nil || want.Claim == nil {
		return false
	}
	return cur.Claim == nil || cur.Claim.Actor.Kind != want.Claim.Actor.Kind || cur.Claim.Actor.ID != want.Claim.Actor.ID
}

func maskAnsweredAt(markdown string) string {
	return rewriteAskDirectives(markdown, func(_, _ string, attrs *pmdoc.BlockValues) bool {
		view := pmdoc.AskOfValues(attrs)
		if at, held := view.AnsweredAt(); !held || at == "" {
			return false
		}
		view.SetAnsweredAt("")
		return true
	})
}

func expectedOpenAnchored(is *replayIssue) map[string]int {
	out := map[string]int{}
	plan := planComments(is)
	resolved := map[string]bool{}
	for _, c := range plan.Resolve {
		resolved[c.ID] = true
	}
	count := func(steps []commentStep) {
		for _, s := range steps {
			if s.Kind == commentAnchored && !resolved[s.C.ID] {
				out[s.C.Anchor.ArtifactID]++
			}
		}
	}
	count(plan.Main)
	for _, thread := range plan.ByAsk {
		count(thread)
	}
	for _, a := range is.Asks {
		if a.BlockID == nil && a.Approval == nil && a.Anchor != nil {
			out[a.Anchor.ArtifactID]++
		}
	}
	return out
}

type windowWrites struct {
	Writes        map[string]int
	AnchoredRoots map[string]int
}

func countWindowWrites(window []replayEvent) windowWrites {
	ww := windowWrites{Writes: map[string]int{}, AnchoredRoots: map[string]int{}}
	for _, ev := range window {
		if ev.IssueKey == nil {
			continue
		}
		switch ev.Type {
		case evArtifactVersion:
			ww.Writes[*ev.IssueKey]++
		case evCommentCreated:
			var p struct {
				Anchor  *replayAnchor `json:"anchor"`
				ReplyTo *string       `json:"reply_to"`
			}
			if json.Unmarshal(ev.Payload, &p) != nil || (p.Anchor == nil && p.ReplyTo == nil) {
				continue
			}
			ww.Writes[*ev.IssueKey]++
			if p.Anchor != nil && p.ReplyTo == nil {
				ww.AnchoredRoots[p.Anchor.ArtifactID]++
			}
		}
	}
	return ww
}

func distribution(values []int, weights []int) (median, weightedMean float64) {
	if len(values) == 0 {
		return 0, 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	mid := len(sorted) / 2
	median = float64(sorted[mid])
	if len(sorted)%2 == 0 {
		median = float64(sorted[mid-1]+sorted[mid]) / 2
	}
	var sum, wsum float64
	for i, v := range values {
		sum += float64(v) * float64(weights[i])
		wsum += float64(weights[i])
	}
	if wsum > 0 {
		weightedMean = sum / wsum
	}
	return median, weightedMean
}
