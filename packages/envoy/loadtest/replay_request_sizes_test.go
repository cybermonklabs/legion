package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const localPlaceholder = "00000000-0000-4000-8000-000000000001"

type bodySizes struct {
	t        *testing.T
	measured map[string]int
}

func (b *bodySizes) body(kind, where string, body map[string]any) {
	b.t.Helper()
	if body == nil {
		b.t.Errorf("%s %s: absent JSON body", kind, where)
		return
	}
	b.measured[kind]++
	encoded, err := json.Marshal(body)
	if err != nil {
		b.t.Errorf("%s %s: encode request: %v", kind, where, err)
		return
	}
	if len(encoded) > contracts.JSONRequestMaxBytes {
		b.t.Errorf("%s %s: JSON body of %d bytes exceeds %d", kind, where, len(encoded), contracts.JSONRequestMaxBytes)
	}
	for _, field := range []string{"content", "spec"} {
		if text, ok := body[field].(string); ok {
			b.document(kind+" "+field, where, len(text))
		}
	}
}

func (b *bodySizes) document(kind, where string, n int) {
	b.t.Helper()
	b.measured[kind]++
	if n <= 0 || n > contracts.MarkdownDocumentMaxBytes {
		b.t.Errorf("%s %s: Markdown body of %d bytes outside 1..%d", kind, where, n, contracts.MarkdownDocumentMaxBytes)
	}
}

func (b *bodySizes) wantKinds(want ...string) {
	b.t.Helper()
	got := slices.Sorted(maps.Keys(b.measured))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		b.t.Errorf("measured kinds %q, want %q", got, want)
	}
}

func TestWholeReplayBundleRequestBodies(t *testing.T) {
	const phrase = "This sentence anchors the captured review."
	const text = phrase + "\n\nThe named edit starts here.\n\nAnother paragraph stays.\n"
	const created = "ACME-2"
	const daemon = "legion-daemon:ACME"
	dir := replayRequestBundle(t, text, []int{len(text) - 20, len(text) - 10, len(text), len(text)},
		captureEvent{"comment.created", `{"id":"C-new","body":"Review this fixture"}`},
		captureEvent{"comment.created", `{"id":"C-anchor","body":"Anchor this","anchor":{"artifact_id":"D1","quote":"` + phrase + `"}}`},
		captureEvent{"comment.created", `{"id":"C-reply","body":"Reply to the review","reply_to":"C-new"}`},
		captureEvent{"comment.resolved", `{"id":"C-anchor"}`},
		captureEvent{"comment.deleted", `{"id":"C-new"}`},
		captureEvent{"artifact.version", `{"artifact_id":"D1","name":"spec","diff":"@@ -3 +3 @@\n-The named edit starts here.\n+The named edit ends here.\n","version":{"size":101,"named":true,"summary":"review edit"}}`},
		captureEvent{"artifact.version", `{"artifact_id":"D1","name":"spec","diff":"@@ -5 +5 @@\n-Another paragraph stays.\n+Another changed paragraph stays.\n","version":{"size":111}}`},
		captureEvent{"artifact.created", `{"artifact":{"id":"D-new","name":"notes","kind":"doc","versions":[{"size":400}]}}`},
		captureEvent{"artifact.created", `{"artifact":{"id":"F-new","name":"review.md","kind":"file","versions":[{"size":600,"mime":"text/markdown"}]}}`},
		captureEvent{"artifact.version", `{"artifact_id":"F-new","name":"review.md","version":{"size":900,"mime":"text/markdown"}}`},
		captureEvent{"issue.updated", `{"status":"in_progress","title":"Sample issue"}`},
		captureEvent{"issue.updated", `{"status":"in_progress","title":"Revised title"}`},
		captureEvent{"issue.closed", `{"status":"done","title":"Revised title"}`},
		captureEvent{"message.created", `{"id":"M1","body":"Session message","deleted_at":"2026-01-01T00:00:00Z"}`},
		captureEvent{"message.deleted", `{"id":"M1"}`},
		captureEvent{"message.created", `{"id":"M2","body":"Daemon message"}`},
		captureEvent{"ask.opened", `{"id":"A1","kind":"question","question":"Proceed?","options":[{"label":"yes"}]}`},
		captureEvent{"ask.answered", `{"id":"A1","answer":{"user":"person-a","selected":["yes"]}}`},
		captureEvent{"ask.resolved", `{"id":"A1","resolution":{"kind":"resolved","reason":"confirmed"}}`},
		captureEvent{"issue.claimed", `{}`},
		captureEvent{"issue.created", `{"key":"ACME-2","title":"New issue","parent":"ACME-1","primary_artifact_id":"D2"}`},
	)
	b, err := readBundle(dir)
	if err != nil {
		t.Fatal(err)
	}
	b.Window[12].Actor.ID = daemon
	b.Window[15].Actor.ID = daemon
	b.Window[17].Actor = servedActor{Kind: "user", ID: "person-a"}
	b.Window[20].IssueKey = new(created)

	issue := &b.State.Issues[0]
	actor := b.Window[0].Actor
	issue.Claim = &servedIssueClaim{Actor: actor}
	secondary := issue.Artifacts[0]
	secondary.ID, secondary.Name, secondary.Primary = "D-secondary", "notes", false
	issue.Artifacts = append(issue.Artifacts, secondary, replayArtifact{
		ID: "seed-file", Kind: "file", Name: "seed.md", MIME: new("text/markdown"), Size: new(300),
	})
	anchor := &servedAnchor{ArtifactID: "D1", Quote: phrase}
	issue.Comments = []replayComment{
		{ID: "seed-plain", Actor: actor, Body: "seed root", WindowRefs: true, ResolvedBy: &actor},
		{ID: "seed-anchored", Actor: actor, Open: true, Body: "seed anchor", Anchor: anchor},
		{ID: "seed-reply", Actor: actor, Body: "seed reply", ReplyTo: new("seed-plain")},
	}
	issue.Asks = []replayAsk{
		{ID: "seed-question", Author: actor, State: "answered", Question: "Seed question?", Answer: &servedAskAnswer{User: "person-a", Selected: []string{"yes"}}},
		{ID: "seed-anchor", Author: actor, State: "open", Question: "About this sentence?", Anchor: anchor},
		{ID: "seed-review", Author: actor, State: "answered", Question: "Approve the draft?", Approval: &servedAskApproval{ArtifactID: "D1"},
			Answer: &servedAskAnswer{User: "person-a", Selected: []string{"Approve"}}},
		{ID: "seed-resolved", Author: actor, State: "resolved", BlockID: new("typed-block"), BlockArtifact: &servedAskBlockArtifact{ID: "D1"}, ResolveVersion: 4,
			Resolution: &servedAskResolution{Kind: "resolved", Reason: "decoded", Actor: actor}},
	}
	seed := bodySizes{t: t, measured: make(map[string]int)}
	plans, err := planIssues(b.State, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &replaySeeder{b: b, rngSeed: 1}
	for _, issue := range plans {
		seedBodies(t, s, issue, &seed)
	}
	seed.wantKinds("seed issue-create", "seed issue-create spec", "seed doc-create", "seed doc-create content",
		"seed file-create", "seed planned version", "seed history-edit restore", "seed history-edit padding", "seed patch", "seed claim",
		"seed comment-plain", "seed comment-anchored", "seed comment-reply", "seed resolve",
		"seed ask", "seed ask-anchored", "seed approval-request", "seed review", "seed answer", "seed ask-resolve")

	measure := bodySizes{t: t, measured: make(map[string]int)}
	for _, uploads := range []float64{0, 1} {
		plan, err := planReplay(b, replayOptions{inputs: dir, rate: 1, uploads: uploads, to: time.Minute, rngSeed: 1})
		if err != nil {
			t.Fatal(err)
		}
		for _, act := range plan.Actions {
			local := make(map[replayRef]string)
			for _, ref := range act.refs() {
				local[ref] = localPlaceholder
			}
			state := &replayActionState{token: "fixture-document-token", editedAt: json.RawMessage(`"2026-01-01T00:00:00Z"`)}
			where := fmt.Sprintf("%s event %d", act.Issue, act.EventID)
			for _, stage := range act.Stages {
				for _, req := range stage {
					if req.Body != nil {
						body, ok := renderBody(req.Body, local, state).(map[string]any)
						if !ok {
							t.Fatalf("%s %s did not render an object", act.Kind, where)
						}
						measure.body(act.Kind, where, body)
					}
					if req.File != nil && strings.HasPrefix(req.File.MIME, "text/markdown") {
						measure.document(act.Kind+" Markdown", where, req.File.Size)
					}
				}
			}
		}
	}
	measure.wantKinds("plain", "anchored", "reply", "resolve", "comment-delete", "edit", "edit-unnamed",
		"upload", "upload content", "doc-create", "doc-create content", "file-create Markdown", "file-version Markdown",
		"status", "fields", "daemon", "message", "message-delete", "daemon-message", "ask-open", "ask-answer", "ask-resolve",
		"claim", "issue-create", "issue-create spec")
}

// seedBodies measures every JSON body the seed sends for p, as replay_seed.go builds it: the
// issue's create, its documents' creates and histories (each padding edit over the padding the
// edit before it left, as Dispatch stores the words sent; the restore; the ask steps' answers and
// resolves), its comments (an anchored one with every quote anchored may try), its asks, their
// answers and resolves, and its fields and claim.
func seedBodies(t *testing.T, s *replaySeeder, p seedIssuePlan, sizes *bodySizes) {
	_, body, _, err := s.issueBody(p)
	if err != nil {
		t.Errorf("%s: %v", p.Key, err)
		return
	}
	sizes.body("seed issue-create", p.Key, body)
	if p.placeholder() {
		return
	}
	is := p.Issue
	docs := map[string]*issueDoc{}
	for i := range is.Artifacts {
		a := &is.Artifacts[i]
		where := p.Key + " " + a.ID
		if a.Kind != "doc" {
			if a.Size != nil && a.MIME != nil && strings.HasPrefix(*a.MIME, "text/markdown") {
				sizes.document("seed file-create", where, *a.Size)
			}
			continue
		}
		text, err := s.docText(a)
		if err != nil {
			t.Errorf("%s: %v", where, err)
			continue
		}
		plan, err := docPlan(is, a, text)
		if err != nil {
			t.Errorf("%s: %v", where, err)
			continue
		}
		docs[a.ID] = &issueDoc{a: a, text: text, plan: plan, is: is}
		first := firstVersionText(is, a, text, plan)
		if !a.Primary {
			sizes.body("seed doc-create", where, docCreateBody(a.Name, first))
		}
		for n, size := range plan.Sizes {
			sizes.document("seed planned version", where+" v"+strconv.Itoa(n+1), size)
		}
		pad := currentPad(first)
		for n := 2; n <= plan.Final; n++ {
			at := where + " v" + strconv.Itoa(n)
			switch {
			case len(plan.AskAt[n]) > 0:
				for _, st := range plan.AskAt[n] {
					askBodies(t, s, is.Asks[st.Ask], docs, sizes, st.Resolve)
				}
			case n == plan.Restore:
				padBlock, before := "", ""
				if pad != "" {
					padBlock = localPlaceholder
				}
				if plan.RunEnd < len(text) {
					before = localPlaceholder
				}
				sizes.body("seed history-edit restore", at, historyEditBody(restoreEditOps(padBlock, text[plan.RunStart:plan.RunEnd], before)))
				pad = ""
			default:
				next := padNext(pad, len(pad)+plan.Sizes[n-1]-plan.Sizes[n-2])
				sizes.body("seed history-edit padding", at, historyEditBody([]any{padEditOp(pad, next)}))
				pad = next
			}
		}
	}

	cp := planComments(is)
	var steps []commentStep
	steps = append(steps, cp.Main...)
	for _, k := range slices.Sorted(maps.Keys(cp.ByAsk)) {
		steps = append(steps, cp.ByAsk[k]...)
	}
	for _, st := range steps {
		c := &st.C
		parent, ask := "", ""
		if c.ReplyTo != nil {
			parent = localPlaceholder
		}
		if c.AskID != nil && c.ReplyTo == nil {
			ask = localPlaceholder
		}
		_, body, err := commentBody(c, parent, ask)
		if err != nil {
			t.Errorf("%s: %v", p.Key, err)
			continue
		}
		where := p.Key + " comment " + c.ID
		if st.Kind != commentAnchored {
			sizes.body("seed "+string(st.Kind), where, body)
			continue
		}
		anchoredBodies(s, docs[c.Anchor.ArtifactID], "seed comment-anchored", where, c.ID, c.Anchor, body, sizes)
	}
	for _, c := range cp.Resolve {
		_, actor, err := actorOf(c.ResolvedBy)
		if err != nil {
			t.Errorf("%s: %v", p.Key, err)
			continue
		}
		if actor != nil {
			sizes.body("seed resolve", p.Key+" comment "+c.ID, map[string]any{"actor": actor})
		}
	}
	for i := range is.Asks {
		a := &is.Asks[i]
		where := p.Key + " ask " + a.ID
		switch {
		case a.BlockID != nil:
		case a.Approval != nil:
			if _, body, err := approvalBody(a); err != nil {
				t.Errorf("%s: %v", where, err)
			} else {
				sizes.body("seed approval-request", where, body)
			}
		default:
			_, body, err := questionBody(a)
			if err != nil {
				t.Errorf("%s: %v", where, err)
				continue
			}
			if a.Anchor == nil {
				sizes.body("seed ask", where, body)
			} else {
				anchoredBodies(s, docs[a.Anchor.ArtifactID], "seed ask-anchored", where, a.ID, a.Anchor, body, sizes)
			}
		}
		if a.State == "answered" {
			askBodies(t, s, *a, docs, sizes, false)
		}
	}
	if patch := issuePatch(servedIssue{}, is); patch != nil {
		patch["actor"] = sessionActor(replaySeedActorID)
		sizes.body("seed patch", p.Key, patch)
	}
	if is.Claim != nil {
		_, actor, err := actorOf(&is.Claim.Actor)
		if err != nil {
			t.Errorf("%s: %v", p.Key, err)
		} else {
			sizes.body("seed claim", p.Key, withActor(map[string]any{}, actor))
		}
	}
}

// askBodies measures the answer (a review for an approval) or, with resolve, the resolve of ask a.
func askBodies(t *testing.T, s *replaySeeder, a replayAsk, docs map[string]*issueDoc, sizes *bodySizes, resolve bool) {
	where := a.ID
	switch {
	case resolve && a.Resolution != nil:
		if _, body, err := askResolveBody(&a); err != nil {
			t.Errorf("ask %s: %v", where, err)
		} else {
			sizes.body("seed ask-resolve", where, body)
		}
	case resolve || a.Answer == nil:
	case a.Approval != nil:
		if body, err := reviewFor(a.Answer); err != nil {
			t.Errorf("ask %s: %v", where, err)
		} else {
			sizes.body("seed review", where, body)
		}
	default:
		sizes.body("seed answer", where, answerBody(&a, json.RawMessage(`"2026-10-26T22:55:00.000000Z"`)))
	}
}

// anchoredBodies measures body anchored at every quote anchored may try for the logged anchor:
// the choice's candidates, and the choice's without the logged quote.
func anchoredBodies(s *replaySeeder, d *issueDoc, kind, where, logged string, a *servedAnchor, body map[string]any, sizes *bodySizes) {
	if d == nil {
		sizes.body(kind, where, body)
		return
	}
	for _, skip := range []bool{false, true} {
		choice := s.choose(d, logged, a, skip)
		for _, quote := range choice.Candidates {
			body["anchor"] = anchorField(localPlaceholder, quote, choice)
			sizes.body(kind, where, body)
		}
	}
	delete(body, "anchor")
}
