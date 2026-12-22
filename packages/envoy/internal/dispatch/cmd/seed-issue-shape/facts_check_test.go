package seedissueshape

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The actors of the facts shapes, each as loadgen issue-reads-shapes materialises one of a
// signature (dispatch://INFRA-7290/artifact/facts-contract-md §1), compact, as a shape file that
// json.Marshal wrote holds them.
const (
	factsCreator   = `{"act":{"scopes":["scope-1","scope-2"],"session":"session-1","token_id":"token_id-1","token_name":"token_name-1"},"id":"actor-1","kind":"user","proven":true}`
	factsClaimer   = `{"id":"session-9","kind":"session","origin":{"cwd":"cwd-2","host":"host-2","machine":"machine-2","session_title":"session_title-2"},"owner":"owner-2@example.com"}`
	factsAsker     = `{"id":"actor-3","kind":"user","proven":true}`
	factsReplier   = `{"id":"session-4","kind":"session","origin":{"host":"host-4","machine":"machine-4"},"service":"service-4"}`
	factsRequester = `{"id":"actor-5","kind":"service","project":"project-5"}`
	factsReviewer  = `{"act":{"scopes":["scope-1"],"session":"session-6","session_proven":true},"id":"actor-6","kind":"user","proven":true}`
	factsAuthorA   = `{"id":"session-7","kind":"session","origin":{"cwd":"cwd-7","host":"host-7"}}`
	factsAuthorB   = `{"id":"actor-8","kind":"user"}`
	factsChild     = `{"id":"session-10","kind":"session","owner":"owner-10@example.com"}`
)

// factsShapes are the three shapes of the checked list that give every fact (§4), which no shape
// before them gave:
//
//   - PRJB-1, closed and done, of no priority or repository of its own under three ancestors
//     (two of its project, the second of a priority and a repository and the first of components,
//     and one of project ANC), its project of a default repository, two labels, an assignee, a
//     live session's claim, a role route whose holder is unresponsive, two blockers, three
//     external links, two design gates, a merged pull request, a task count, advances of its own
//     (two, one live, which its parent and its ancestor of ANC each advance live too), three
//     children of two tuples, asks of six groups (open questions handed on, anchored, edited and
//     replied to, an open approval of two documents handed back, an open block ask, answered
//     questions and an answered approval, a resolved question), and documents whose approvals
//     stand approved, stale, changes requested and awaiting (two documents), versions dealt their
//     authors, summaries, names and mimes, and a text target the block ask must not name;
//   - project PRJB's document awaiting an approval request that moved, which names it and a
//     document since removed;
//   - PRJB-2, of one live advance under a parent of two live and one gone and a grandparent of two
//     live, which advance more priorities than the issue.
func factsShapes() []Shape {
	created := checkedCreatedAt
	yes, no, human, agent, merged := true, false, "human", "agent", "merged"
	live, one := "live", 1
	zip := "application/zip"
	raw := func(actor string) json.RawMessage { return json.RawMessage(actor) }
	list := func(actors ...string) json.RawMessage {
		encoded := "["
		for index, actor := range actors {
			if index > 0 {
				encoded += ","
			}
			encoded += actor
		}
		return json.RawMessage(encoded + "]")
	}
	return []Shape{
		{
			Source: "TestSeedIssueShape's checked list: an issue of every fact", Key: "PRJB-1", SourcesProject: "SRC", CreatedAt: &created,
			Children: 3, Subtree: &Subtree{Depth: 1, Size: 3}, BlockedIssues: 1,
			OpenAsks: 4, AnsweredAsks: 3, ResolvedAsks: 1, OwnComments: 9,
			Claim: &Claim{Kind: "session", Holder: "session-9"}, Route: "route-2",
			Artifacts: []Artifact{
				{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 4, Bytes: 400,
					Reads: []VersionRead{
						{Number: 2, Representation: representationMarkdown, Bytes: 100},
						{Number: 4, Representation: representationMarkdown, Bytes: 100, Authors: list(factsAuthorA, factsAuthorB), Summary: &yes, Named: &no},
					},
					Facts: &ArtifactFacts{CreatedBy: raw(factsCreator),
						Authors:   []AuthorsGroup{{N: 1, Authors: list(factsAuthorA)}, {N: 1, Authors: raw("null")}},
						Summaries: 1, MarkdownMimes: 1, Named: 2,
						Approval: &ApprovalFacts{Reviews: 2, Latest: &ReviewFacts{State: "approved", Kind: "person", Ask: true, Seq: true,
							SHA256: true, Actor: raw(factsReviewer)}}}},
				{Name: "doc-2", Filename: "doc-2.md", Kind: "doc", Role: "plan", Versions: 3, Bytes: 300,
					Facts: &ArtifactFacts{CreatedBy: raw(factsAsker),
						Approval: &ApprovalFacts{Reviews: 1, Latest: &ReviewFacts{State: "approved", Kind: "plan_review", Behind: 1, Actor: raw(factsReviewer)}}}},
				{Name: "doc-3", Filename: "doc-3.md", Kind: "doc", Versions: 2, Bytes: 200,
					Facts: &ArtifactFacts{CreatedBy: raw(factsAsker),
						Approval: &ApprovalFacts{Reviews: 1, Latest: &ReviewFacts{State: "changes_requested", Kind: "person", Reason: true,
							Seq: true, SHA256: true, Actor: raw(factsReviewer)}}}},
				{Name: "doc-4", Filename: "doc-4.md", Kind: "doc", Versions: 1, Bytes: 100,
					Facts: &ArtifactFacts{CreatedBy: raw(factsAsker), Approval: &ApprovalFacts{Request: &ApprovalRequestFacts{
						Documents: 2, Replies: 1, LastTurn: &agent, HandedBack: true, Author: raw(factsRequester)}}}},
				{Name: "doc-5", Filename: "doc-5.md", Kind: "doc", Versions: 1, Bytes: 100,
					Facts: &ArtifactFacts{CreatedBy: raw(factsAsker), Approval: &ApprovalFacts{Request: &ApprovalRequestFacts{
						Documents: 2, Replies: 1, LastTurn: &agent, HandedBack: true, Author: raw(factsRequester)}}}},
				{Name: "doc-6", Filename: "doc-6.md", Kind: "doc", Versions: 2, Bytes: 200, TextTarget: true},
				{Name: "file-7", Filename: "file-7.pdf", Kind: "file", Versions: 3, Bytes: 30, Mime: "application/pdf", Source: sourceRow,
					Facts: &ArtifactFacts{CreatedBy: raw(factsAsker), Authors: []AuthorsGroup{{N: 3, Authors: list(factsAuthorA)}},
						Mimes: []MimeGroup{{N: 1, Mime: &zip}, {N: 1}}}},
			},
			Facts: &IssueFacts{
				Status: "done", Assignee: true, Closed: true, Labels: 2, CreatedBy: raw(factsCreator),
				Claim: &ClaimFacts{Actor: raw(factsClaimer), Holder: &live},
				Route: &RouteFacts{Form: "role", Holder: "unresponsive"}, BlockedBy: 2,
				ExternalLinks: map[string]int{"github_issue": 1, "url": 2},
				DesignGates:   []DesignGateFacts{{Step: "spec", Holds: &yes}, {Step: "decisions"}},
				PullRequest:   &merged, Tasks: &TasksFacts{Done: 2, Total: 5}, Advances: IssueAdvancesFacts{AdvancesFacts: AdvancesFacts{Tuples: 2, Live: 1}},
				ProjectDefaultRepo: true,
				Ancestors: []AncestorFacts{
					{SameProject: true, Advances: AdvancesFacts{Tuples: 1, Live: 1}, Components: &ComponentsFacts{Mode: "explicit", Members: 3, Known: 2}},
					{SameProject: true, Priority: true, Repo: true, Advances: AdvancesFacts{Tuples: 1}},
					{Advances: AdvancesFacts{Tuples: 1, Live: 1}, Components: &ComponentsFacts{Mode: "none", Reason: true}},
				},
				Children: []ChildGroup{
					{N: 2, Status: "in_progress", Links: map[string]int{"github_issue": 1}, Needs: 2, Claim: raw(factsChild)},
					{N: 1, Status: "done", Links: map[string]int{}, Claim: raw("null")},
				},
				Asks: []AskGroup{
					{N: 2, State: "open", Kind: "question", Options: 3, Multiple: true, Urgency: "high", AskedOf: true, Anchored: true,
						Edited: true, Replies: 2, LastTurn: &agent, Author: raw(factsAsker), LastReply: raw(factsReplier)},
					{N: 1, State: "open", Kind: "approval", Options: 2, Urgency: "high", ApprovalDocuments: 2, Replies: 1, LastTurn: &agent,
						Author: raw(factsRequester), LastReply: raw(factsReplier)},
					{N: 1, State: "open", Kind: "question", Block: true, Options: 2, Urgency: "med", Author: raw(factsAsker), LastReply: raw("null")},
					{N: 2, State: "answered", Kind: "question", Options: 2, Urgency: "med", Replies: 1, LastTurn: &human,
						AnswerSelected: &one, AnswerText: true, Author: raw(factsAsker), LastReply: raw(factsReplier)},
					{N: 1, State: "answered", Kind: "approval", Options: 2, Urgency: "high", ApprovalDocuments: 1, AnswerSelected: &one,
						Author: raw(factsRequester), LastReply: raw("null")},
					{N: 1, State: "resolved", Kind: "question", Options: 2, Urgency: "low", Resolution: true, Author: raw(factsAsker),
						LastReply: raw("null")},
				},
			},
		},
		{
			Source: "TestSeedIssueShape's checked list: a project's document awaiting approval",
			Artifacts: []Artifact{
				{Name: "doc-8", Filename: "doc-8.md", Kind: "doc", OwnerKind: ownerProject, Owner: "PRJB", Versions: 2, Bytes: 20,
					Facts: &ArtifactFacts{CreatedBy: raw(factsCreator), Approval: &ApprovalFacts{Request: &ApprovalRequestFacts{
						Documents: 2, Moved: true, Replies: 2, LastTurn: &human, Author: raw(factsRequester)}}}},
			},
		},
		{
			Source: "TestSeedIssueShape's checked list: an issue under ancestors of more advances", Key: "PRJB-2",
			Facts: &IssueFacts{Advances: IssueAdvancesFacts{AdvancesFacts: AdvancesFacts{Tuples: 1, Live: 1}}, Ancestors: []AncestorFacts{
				{SameProject: true, Advances: AdvancesFacts{Tuples: 3, Live: 2}},
				{SameProject: true, Advances: AdvancesFacts{Tuples: 2, Live: 2}},
			}},
		},
	}
}

// signatureOf is the signature of a decoded JSON value (§1, here to every depth): an object the
// object of its keys, kind's value kept and every other value's own signature; an array its
// length; any other value its JSON type's name. Two actors of one signature are what the
// read-back's skeleton tells apart no further.
func signatureOf(value any) any {
	switch value := value.(type) {
	case map[string]any:
		signature := map[string]any{}
		for key, inner := range value {
			if key == "kind" {
				signature[key] = inner
				continue
			}
			signature[key] = signatureOf(inner)
		}
		return signature
	case []any:
		return float64(len(value))
	case string:
		return "string"
	case bool:
		return "boolean"
	case nil:
		return "null"
	default:
		return "number"
	}
}

// sameActors says the read answered actors of the signatures of want: one actor, or a list of
// them, or JSON null.
func sameActors(t *testing.T, read json.RawMessage, want string) bool {
	t.Helper()
	signatures := func(raw []byte) any {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		if values, isList := value.([]any); isList {
			listed := make([]any, len(values))
			for index, actor := range values {
				listed[index] = signatureOf(actor)
			}
			return listed
		}
		return signatureOf(value)
	}
	if len(read) == 0 {
		read = json.RawMessage("null")
	}
	return reflect.DeepEqual(signatures(read), signatures([]byte(want)))
}

// factsVersion is a version as the v1 reads answer one.
type factsVersion struct {
	Number  int             `json:"number"`
	Named   bool            `json:"named"`
	Summary *string         `json:"summary"`
	Authors json.RawMessage `json:"authors"`
	Mime    *string         `json:"mime"`
}

// factsArtifact is a document's read, GET /api/v1/artifacts/{id}.
type factsArtifact struct {
	CreatedBy json.RawMessage `json:"created_by"`
	Versions  []factsVersion  `json:"versions"`
	Approval  *struct {
		State         string            `json:"state"`
		Version       *int              `json:"version"`
		By            json.RawMessage   `json:"by"`
		Seq           *int64            `json:"seq"`
		Reason        *string           `json:"reason"`
		AskID         *string           `json:"ask_id"`
		ContentSHA256 *string           `json:"content_sha256"`
		Kind          string            `json:"kind"`
		RequestedBy   json.RawMessage   `json:"requested_by"`
		WaitingOn     string            `json:"waiting_on"`
		Documents     []json.RawMessage `json:"documents"`
	} `json:"approval"`
}

// factsClaim is a claim as an issue's read and its children's answer one.
type factsClaim struct {
	Actor json.RawMessage `json:"actor"`
}

// factsIssue is what GET /api/v1/issues/{key} answers of the facts.
type factsIssue struct {
	Status           string                `json:"status"`
	Priority         *int                  `json:"priority"`
	ResolvedPriority *int                  `json:"resolved_priority"`
	PriorityFrom     *string               `json:"priority_from"`
	Repo             *string               `json:"repo"`
	ResolvedRepo     *string               `json:"resolved_repo"`
	Assignee         *string               `json:"assignee"`
	ClosedAt         *time.Time            `json:"closed_at"`
	Labels           []string              `json:"labels"`
	CreatedBy        json.RawMessage       `json:"created_by"`
	Claim            *factsClaim           `json:"claim"`
	RouteStatus      *string               `json:"route_status"`
	HolderState      *string               `json:"holder_state"`
	BlockedBy        []string              `json:"blocked_by"`
	ExternalLinks    []model.ExternalLink  `json:"external_links"`
	Advances         []model.IssueAdvance  `json:"advances"`
	Components       model.IssueComponents `json:"components"`
	DesignGates      []struct {
		Step  string `json:"step"`
		Holds *bool  `json:"holds"`
	} `json:"design_gates"`
	PullRequest *struct {
		Repo  string `json:"repo"`
		State string `json:"state"`
	} `json:"pull_request"`
	Progress struct {
		Tasks *model.ProgressCount `json:"tasks"`
	} `json:"progress"`
	Children []struct {
		Status        string               `json:"status"`
		ExternalLinks []model.ExternalLink `json:"external_links"`
		Needs         []string             `json:"needs"`
		Claim         *factsClaim          `json:"claim"`
	} `json:"children"`
	OpenAsks []struct {
		ID       string            `json:"id"`
		Kind     string            `json:"kind"`
		Options  []json.RawMessage `json:"options"`
		AskedOf  *string           `json:"asked_of"`
		EditedAt *string           `json:"edited_at"`
		Author   json.RawMessage   `json:"author"`
		Anchor   *struct {
			ArtifactID string `json:"artifact_id"`
		} `json:"anchor"`
		BlockArtifact *struct {
			ID string `json:"id"`
		} `json:"block_artifact"`
		Approval *struct {
			Documents []json.RawMessage `json:"documents"`
		} `json:"approval"`
		LastReply *struct {
			Author json.RawMessage `json:"author"`
		} `json:"last_reply"`
	} `json:"open_asks"`
	CommentCount int `json:"comment_count"`
}

// checkTheFacts reads the facts shapes back through Dispatch's routes, each fact the way
// production's reads answer it (factsShapes): PRJB-1's v1 read, its asks by state, its documents'
// and its file's reads, and project PRJB's document's; PRJB-2's advances; and PRJA-1, a shape with
// no facts, whose versions read as every version did before the facts. A fact the seed does not
// write fails here, named.
func checkTheFacts(t *testing.T, handler http.Handler, database *store.Store) {
	ctx := t.Context()
	lookup := func(query string, args ...any) string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(ctx, query, args...).Scan(&value); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return value
	}
	id := func(ref string) string { return lookup(`select id::text from artifacts where ref_key = $1`, ref) }
	parent := func(key string) string { return lookup(`select parent_key from issues where key = $1`, key) }
	nearest := parent("PRJB-1")
	second := parent(nearest)
	third := parent(second)
	if project, _, _ := splitKey(third); project != ancestorProject || !slices.Equal([]string{nearest[:4], second[:4]}, []string{"PRJB", "PRJB"}) {
		t.Errorf("PRJB-1's ancestors are %s, %s and %s; want two of PRJB and one of ANC", nearest, second, third)
	}
	issue := readJSON[factsIssue](t, handler, "/api/v1/issues/PRJB-1", false)
	secondRepo := lookup(`select repo from issues where key = $1`, second)
	children := map[string]int{}
	for _, child := range issue.Children {
		claimed := child.Claim != nil && sameActors(t, child.Claim.Actor, factsChild)
		children[child.Status+" links "+strconv.Itoa(len(child.ExternalLinks))+" needs "+strconv.Itoa(len(child.Needs))+
			" claimed "+strconv.FormatBool(claimed)]++
	}
	ownAdvances, inherited := advancesRead(issue.Advances)
	kinds := map[string]int{}
	for _, link := range issue.ExternalLinks {
		kinds[link.Kind]++
	}
	gates := map[string]*bool{}
	for _, gate := range issue.DesignGates {
		gates[gate.Step] = gate.Holds
	}
	closed := checkedCreatedAt.Add(time.Hour)
	for _, fact := range []struct {
		name string
		held bool
		read any
	}{
		{"status", issue.Status == "done", issue.Status},
		{"priority, resolved_priority and priority_from", issue.Priority == nil && issue.ResolvedPriority != nil &&
			*issue.ResolvedPriority == 1 && issue.PriorityFrom != nil && *issue.PriorityFrom == second,
			[]any{issue.Priority, issue.ResolvedPriority, issue.PriorityFrom}},
		{"repo and resolved_repo", issue.Repo == nil && issue.ResolvedRepo != nil && *issue.ResolvedRepo == secondRepo,
			[]any{issue.Repo, issue.ResolvedRepo}},
		{"assignee", issue.Assignee != nil, issue.Assignee},
		{"closed_at", issue.ClosedAt != nil && issue.ClosedAt.Equal(closed), issue.ClosedAt},
		{"labels", slices.Equal(issue.Labels, []string{"label-1", "label-2"}), issue.Labels},
		{"created_by", sameActors(t, issue.CreatedBy, factsCreator), string(issue.CreatedBy)},
		{"claim", issue.Claim != nil && sameActors(t, issue.Claim.Actor, factsClaimer), issue.Claim},
		{"holder_state", issue.HolderState != nil && *issue.HolderState == "live", issue.HolderState},
		{"route_status", issue.RouteStatus != nil && *issue.RouteStatus == model.RouteHolderUnresponsive, issue.RouteStatus},
		{"blocked_by", len(issue.BlockedBy) == 2, issue.BlockedBy},
		{"external_links", reflect.DeepEqual(kinds, map[string]int{"github_issue": 1, "url": 2}), issue.ExternalLinks},
		// The seed stores both rows, as production holds them; the read leaves out the row of the
		// retired `decisions` step (issueDesignGatesStatement, model.GatedStepsKnown).
		{"design_gates", len(issue.DesignGates) == 1 && gates["spec"] != nil && *gates["spec"],
			issue.DesignGates},
		{"pull_request", issue.PullRequest != nil && issue.PullRequest.State == "merged", issue.PullRequest},
		{"progress.tasks", issue.Progress.Tasks != nil && *issue.Progress.Tasks == model.ProgressCount{Done: 2, Total: 5}, issue.Progress.Tasks},
		// The boot's recount takes every count without its stamp again, from the seeded document,
		// which holds no task item; a seeded count it would take is not production's.
		{"no task count the boot would count again", lookup(`select count(*)::text from issues i where i.tasks_total is not null and `+docs.TaskProgressDrift) == "0",
			lookup(`select coalesce(string_agg(i.key, ' ' order by i.key), '') from issues i where i.tasks_total is not null and ` + docs.TaskProgressDrift)},
		{"advances, one of its own that its ancestors advance too", ownAdvances == 1 && inherited == 0, issue.Advances},
		{"components", issue.Components.Mode == "explicit" && len(issue.Components.IDs) == 2 && len(issue.Components.Unknown) == 1 &&
			issue.Components.Reason == nil && issue.Components.InheritedFrom != nil && *issue.Components.InheritedFrom == nearest,
			issue.Components},
		{"children", reflect.DeepEqual(children, map[string]int{
			"in_progress links 1 needs 2 claimed true": 2, "done links 0 needs 0 claimed false": 1}), children},
		{"comment_count", issue.CommentCount == 9, issue.CommentCount},
	} {
		if !fact.held {
			t.Errorf("PRJB-1's %s reads back %+v, not the facts' (factsShapes)", fact.name, fact.read)
		}
	}
	// PRJB-2's parent advances the issue's one live priority and one more, and its grandparent
	// those two: the read answers two, the issue's own and one inherited (writeAdvances).
	under := readJSON[factsIssue](t, handler, "/api/v1/issues/PRJB-2", false)
	if own, inherited := advancesRead(under.Advances); own != 1 || inherited != 1 {
		t.Errorf("PRJB-2's advances read back %+v, %d of its own and %d inherited; want one of each (factsShapes)",
			under.Advances, own, inherited)
	}
	doc := func(name string) string { return id("PRJB-1/" + name) }
	asked := map[string]int{}
	for _, ask := range issue.OpenAsks {
		var shape string
		switch {
		case ask.Kind == "approval":
			shape = "approval of " + strconv.Itoa(len(ask.Approval.Documents)) + " documents"
		case ask.BlockArtifact != nil:
			shape = "block ask on doc-1 " + strconv.FormatBool(ask.BlockArtifact.ID == doc("doc-1"))
		default:
			described := 0
			for _, raw := range ask.Options {
				var option struct {
					Description string `json:"description"`
				}
				if err := json.Unmarshal(raw, &option); err != nil {
					t.Fatal(err)
				}
				if len(option.Description) == optionDescriptionBytes {
					described++
				}
			}
			shape = "question of " + strconv.Itoa(len(ask.Options)) + " options, " + strconv.Itoa(described) + " described, handed on " +
				strconv.FormatBool(ask.AskedOf != nil) + " edited " + strconv.FormatBool(ask.EditedAt != nil) + " anchored on doc-1 " +
				strconv.FormatBool(ask.Anchor != nil && ask.Anchor.ArtifactID == doc("doc-1"))
		}
		author := factsAsker
		if ask.Kind == "approval" {
			author = factsRequester
		}
		replied := ask.LastReply != nil && sameActors(t, ask.LastReply.Author, factsReplier)
		asked[shape+" by its author "+strconv.FormatBool(sameActors(t, ask.Author, author))+" replied "+strconv.FormatBool(replied)]++
	}
	if want := map[string]int{
		"question of 3 options, 3 described, handed on true edited true anchored on doc-1 true by its author true replied true": 2,
		"approval of 2 documents by its author true replied true":                                                               1,
		"block ask on doc-1 true by its author true replied false":                                                              1,
	}; !reflect.DeepEqual(asked, want) {
		t.Errorf("PRJB-1's open_asks read back %v, want %v", asked, want)
	}
	type askRow struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Kind  string `json:"kind"`
	}
	states := map[string]int{}
	approvalAsks := map[string]bool{}
	for _, state := range []string{"open", "answered", "all"} {
		rows := readJSON[[]askRow](t, handler, "/api/v1/issues/PRJB-1/asks?state="+state, false)
		states[state] = len(rows)
		for _, row := range rows {
			if state == "all" {
				states["row "+row.State]++
				approvalAsks[row.ID] = row.Kind == "approval"
			}
		}
	}
	if want := map[string]int{"open": 4, "answered": 3, "all": 8, "row open": 4, "row answered": 3, "row resolved": 1}; !reflect.DeepEqual(states, want) {
		t.Errorf("PRJB-1's asks by state read back %v, want %v", states, want)
	}
	summary := func(n int) *string { text := "Version " + strconv.Itoa(n); return &text }
	markdown, pdf, zip := "text/markdown", "application/pdf", "application/zip"
	seedAuthors := "[" + shapeActor + "]"
	type wantVersion struct {
		named   bool
		summary *string
		authors string
		mime    *string
	}
	for _, document := range []struct {
		ref, creator string
		versions     map[int]wantVersion
		approval     func(read factsArtifact) bool
	}{
		{"PRJB-1/doc-1", factsCreator, map[int]wantVersion{
			1: {true, summary(1), "[" + factsAuthorA + "]", &markdown},
			2: {true, nil, "null", nil},
			3: {false, nil, seedAuthors, nil},
			4: {false, summary(4), "[" + factsAuthorA + "," + factsAuthorB + "]", nil},
		}, func(read factsArtifact) bool {
			a := read.Approval
			return a.State == "approved" && a.Version != nil && *a.Version == 4 && sameActors(t, a.By, factsReviewer) &&
				a.Seq != nil && *a.Seq == 2 && a.AskID != nil && approvalAsks[*a.AskID] && a.ContentSHA256 != nil && a.Kind == "person"
		}},
		{"PRJB-1/doc-2", factsAsker, nil, func(read factsArtifact) bool {
			a := read.Approval
			return a.State == "stale" && a.Version != nil && *a.Version == 2 && a.Kind == "plan_review" && a.Seq == nil &&
				a.ContentSHA256 == nil && a.AskID == nil
		}},
		{"PRJB-1/doc-3", factsAsker, nil, func(read factsArtifact) bool {
			a := read.Approval
			return a.State == "changes_requested" && a.Reason != nil && a.ContentSHA256 != nil && a.Seq != nil
		}},
		{"PRJB-1/doc-4", factsAsker, nil, func(read factsArtifact) bool {
			a := read.Approval
			return a.State == "awaiting" && sameActors(t, a.RequestedBy, factsRequester) && len(a.Documents) == 2 && a.WaitingOn == "human"
		}},
		{"PRJB-1/doc-5", factsAsker, nil, func(read factsArtifact) bool {
			a := read.Approval
			return a.State == "awaiting" && len(a.Documents) == 2
		}},
		{"PRJB-1/file-7", factsAsker, map[int]wantVersion{
			1: {false, nil, "[" + factsAuthorA + "]", &zip},
			2: {false, nil, "[" + factsAuthorA + "]", nil},
			3: {false, nil, "[" + factsAuthorA + "]", &pdf},
		}, nil},
		{"PRJB/doc-8", factsCreator, map[int]wantVersion{
			1: {false, nil, seedAuthors, nil},
			2: {false, nil, seedAuthors, nil},
		}, func(read factsArtifact) bool {
			a := read.Approval
			return a.State == "awaiting" && a.WaitingOn == "agent" && sameActors(t, a.RequestedBy, factsRequester) && len(a.Documents) == 2
		}},
		{"PRJA-1/doc-2", shapeActor, map[int]wantVersion{
			1: {true, summary(1), seedAuthors, &markdown},
			2: {false, summary(2), seedAuthors, &markdown},
			3: {false, summary(3), seedAuthors, &markdown},
		}, nil},
	} {
		read := readJSON[factsArtifact](t, handler, "/api/v1/artifacts/"+id(document.ref), false)
		if !sameActors(t, read.CreatedBy, document.creator) {
			t.Errorf("%s's created_by reads back %s, not of the signature of %s", document.ref, read.CreatedBy, document.creator)
		}
		if document.approval != nil && (read.Approval == nil || !document.approval(read)) {
			t.Errorf("%s's approval reads back %+v, not the facts' (factsShapes)", document.ref, read.Approval)
		}
		if document.versions == nil {
			continue
		}
		got := map[int]factsVersion{}
		for _, version := range read.Versions {
			got[version.Number] = version
		}
		for number, want := range document.versions {
			version, held := got[number]
			if !held || version.Named != want.named || !reflect.DeepEqual(version.Summary, want.summary) ||
				!reflect.DeepEqual(version.Mime, want.mime) || !sameActors(t, version.Authors, want.authors) {
				t.Errorf("%s's version %d reads back named %v, summary %v, mime %v, authors %s; want %v, %v, %v, %s",
					document.ref, number, version.Named, deref(version.Summary), deref(version.Mime), version.Authors,
					want.named, deref(want.summary), deref(want.mime), want.authors)
			}
		}
	}
	after := checkedCreatedAt.Add(2 * time.Hour).Format(time.RFC3339)
	if atCut := readJSON[factsIssue](t, handler, "/api/v1/issues/PRJB-1?as_of="+after, false); atCut.Status != "done" ||
		len(atCut.Labels) != 2 || len(atCut.BlockedBy) != 2 {
		t.Errorf("PRJB-1 read at %s, after its creation, answers status %s, labels %v and blocked_by %v: its issue.created states no row of its facts",
			after, atCut.Status, atCut.Labels, atCut.BlockedBy)
	}
}

// advancesRead counts the advances an issue's read answers: those of its own and those it
// inherits.
func advancesRead(advances []model.IssueAdvance) (own, inherited int) {
	for _, advance := range advances {
		if advance.Inherited {
			inherited++
		} else {
			own++
		}
	}
	return own, inherited
}

// An issue's own and inherited live priorities must form the union the skeleton answered.
// Reuse after reaching that size must not give one ancestor duplicate tuples to the same priority.
func checkAnsweredAdvances(t *testing.T) {
	two, three, four, zero := 2, 3, 4, 0
	rows := []struct {
		key       string
		live      []int
		answered  *int
		inherited int
	}{
		{"PRJC-2", []int{1, 1}, &two, 1},
		{"PRJC-3", []int{1, 1}, nil, 0},
		{"PRJC-4", []int{1, 3, 2}, &three, 2},
		{"PRJC-5", []int{2, 3, 2}, &four, 2},
		{"PRJC-6", []int{0, 0}, &zero, 0},
	}
	var shapes []Shape
	for _, row := range rows {
		facts := &IssueFacts{Advances: IssueAdvancesFacts{
			AdvancesFacts: AdvancesFacts{Tuples: row.live[0] + 1, Live: row.live[0]}, Answered: row.answered}}
		for _, live := range row.live[1:] {
			facts.Ancestors = append(facts.Ancestors, AncestorFacts{SameProject: true, Advances: AdvancesFacts{Tuples: live + 1, Live: live}})
		}
		shapes = append(shapes, Shape{Key: row.key, Facts: facts})
	}
	if refusal := shapesRefusal(shapes); refusal != "" {
		t.Fatal(refusal)
	}
	database := storetest.Open(t)
	if report, err := seed(t.Context(), database, nil, shapes); err != nil || len(report.Mismatches) != 0 {
		t.Fatalf("seed advances: report=%+v, error=%v", report, err)
	}
	handler := newReadServer(t, database, nil)
	for _, row := range rows {
		for _, route := range []string{"/api/v1/issues/", "/api/v2/issues/"} {
			issue := readJSON[factsIssue](t, handler, route+row.key, false)
			if own, inherited := advancesRead(issue.Advances); own != row.live[0] || inherited != row.inherited {
				t.Errorf("%s%s advances: own %d, inherited %d; want own %d, inherited %d",
					route, row.key, own, inherited, row.live[0], row.inherited)
			}
		}
		key := row.key
		for _, wantLive := range row.live {
			var tuples, live int
			var parent *string
			if err := database.Pool.QueryRow(t.Context(), `
				select i.parent_key, count(t.*), count(distinct t.to_id) filter (where p.state = 'live')
				from issues i left join priority_tuples t on t.from_kind = 'issue' and t.from_id = i.key and t.kind = 'advances'
				left join priority_nodes p on p.kind = t.to_kind and p.id = t.to_id
				where i.key = $1 group by i.parent_key`, key).Scan(&parent, &tuples, &live); err != nil {
				t.Fatal(err)
			}
			if tuples != wantLive+1 || live != wantLive {
				t.Errorf("%s has %d tuples, %d distinct live priorities; want %d, %d", key, tuples, live, wantLive+1, wantLive)
			}
			if parent != nil {
				key = *parent
			}
		}
	}
}

// Only a document whose owner issue has no keyed shape can acquire an extra review ask: no census
// count constrains that issue's asks. The ask must read as answered, name its document and owner,
// precede the review, and credit the review's actor in its answer and answer event.
func checkReviewedAsks(t *testing.T) {
	document := func(name, owner, state, actor string, linked, hash bool) Artifact {
		return Artifact{Name: name, Filename: name + ".md", Kind: "doc", OwnerKind: ownerIssue, Owner: owner,
			CreatedAt: &checkedCreatedAt, Versions: 2, Bytes: 40, Facts: &ArtifactFacts{Approval: &ApprovalFacts{
				Reviews: 1, Latest: &ReviewFacts{State: state, Kind: "person", Ask: linked, SHA256: hash, Actor: json.RawMessage(actor)}}}}
	}
	shapes := []Shape{
		{Key: "PRJA-1", Artifacts: []Artifact{document("doc-1", "PRJA-1", "approved", factsReviewer, true, true)}},
		{Artifacts: []Artifact{
			document("doc-2", "PRJA-2", "approved", factsReviewer, true, true),
			document("doc-3", "PRJA-2", "changes_requested", factsChild, true, false),
			document("doc-4", "PRJA-2", "approved", factsReviewer, false, true),
			document("doc-5", "PRJA-1", "approved", factsReviewer, true, true),
		}},
	}
	if refusal := shapesRefusal(shapes); refusal != "" {
		t.Fatal(refusal)
	}
	database := storetest.Open(t)
	if report, err := seed(t.Context(), database, nil, shapes); err != nil || len(report.Mismatches) != 0 {
		t.Fatalf("seed review asks: report=%+v, error=%v", report, err)
	}
	handler := newReadServer(t, database, nil)
	for _, row := range []struct {
		ref, actor string
		linked     bool
	}{
		{"PRJA-1/doc-1", factsReviewer, false},
		{"PRJA-2/doc-2", factsReviewer, true},
		{"PRJA-2/doc-3", factsChild, true},
		{"PRJA-2/doc-4", factsReviewer, false},
		{"PRJA-1/doc-5", factsReviewer, false},
	} {
		var id string
		if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts where ref_key = $1`, row.ref).Scan(&id); err != nil {
			t.Fatal(err)
		}
		document := readJSON[factsArtifact](t, handler, "/api/v1/artifacts/"+id, false)
		if document.Approval == nil || (document.Approval.AskID != nil) != row.linked {
			t.Errorf("%s approval: %+v; want ask_id present: %t", row.ref, document.Approval, row.linked)
			continue
		}
		if !row.linked {
			continue
		}
		askID := *document.Approval.AskID
		read := readJSON[struct {
			Ask model.Ask `json:"ask"`
		}](t, handler, "/api/v1/asks/"+askID, false)
		ask := read.Ask
		var actor model.Actor
		if err := json.Unmarshal([]byte(row.actor), &actor); err != nil {
			t.Fatal(err)
		}
		if ask.IssueKey == nil || *ask.IssueKey != "PRJA-2" || ask.ArtifactID != nil || ask.Kind != "approval" ||
			ask.State != "answered" || ask.Answer == nil || ask.Answer.User != actor.ID ||
			ask.Approval == nil || len(ask.Approval.Documents) != 1 || ask.Approval.Documents[0].ArtifactID != id {
			t.Errorf("%s review ask: %+v; want an answered approval on PRJA-2, naming %s, answered by %s", row.ref, ask, id, actor.ID)
		}
		var precedes bool
		var opened, answered int
		if err := database.Pool.QueryRow(t.Context(), `
			select a.created_at < r.created_at,
			       (select count(*) from events where type = 'ask.opened' and issue_key = a.issue_key and payload->>'id' = a.id::text),
			       (select count(*) from events where type = 'ask.answered' and issue_key = a.issue_key and payload->>'id' = a.id::text
			        and actor->>'id' = $2)
			from artifact_reviews r join asks a on a.id = r.ask_id where r.artifact_id = $1`,
			id, actor.ID).Scan(&precedes, &opened, &answered); err != nil {
			t.Fatal(err)
		}
		if !precedes || opened != 1 || answered != 1 {
			t.Errorf("%s ask precedes review: %t, opening events: %d, answer events by reviewer: %d; want true, 1, 1",
				row.ref, precedes, opened, answered)
		}
	}
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from asks`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("seed wrote %d asks, want one for each of the two keyless documents with latest.ask", count)
	}
}
