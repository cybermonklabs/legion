package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestVersionSourceKeepInputsGroup runs the keep_inputs group alone, until
// TestVersionSourceRetentionAndLegacy runs it among the others.
func TestVersionSourceKeepInputsGroup(t *testing.T) {
	t.Parallel()
	versionSourceGroupKeepInputs(t)
}

// versionSourceGroupKeepInputs is the keep_inputs group: each Keep writer records the input it
// consumed beside the decision_keeps row it writes, in that row's transaction - the bytes the
// Keep's sum covers, the unprojected tree it read them from, a selector that repeats the selection
// in that tree, and their DecisionContentDigest, which the stored source re-derives. The input is
// what the Keep read under the issue's owner lock, never the version its row names as
// changed_version: a node Keep records the block as it stands, whose reading a later version
// edited, and a heading Keep records the section the room holds before any settlement saves it. A
// second keeper's Keep replaces the input, leaving one, and an /api/v2 Keep that changes nothing
// leaves the input and its time as they were. The conversion records its converted decision and
// the original heading Keep it carries, with that Keep's keeper, time and event, matched where the
// Keep was of the section as it stands and unconfirmed, with its real input, where it was not.
func versionSourceGroupKeepInputs(t *testing.T) {
	t.Run("a node Keep records the block it read under the lock", keepInputOfANodeKeep)
	t.Run("a heading Keep records the unsettled section it kept", keepInputOfAnUnsettledHeadingKeep)
	t.Run("the conversion records its decision and the Keep it carries", keepInputOfTheConversion)
}

// keptInputRow is the decision_keeps row of one Keep beside what decision_keep_inputs and
// decision_keep_owed hold for it: how many inputs, whether it is owed, and whether its input was
// written by the transaction that wrote the row.
type keptInputRow struct {
	sum, keptBy    string
	changedVersion int
	keptAt         time.Time
	inputs         int
	owed, sameTx   bool
}

func readKeptInputRow(t *testing.T, database *store.Store, artifactID, blockID string) keptInputRow {
	t.Helper()
	var row keptInputRow
	if err := database.Pool.QueryRow(context.Background(), `
		select k.text_sha256, k.kept_by, k.changed_version, k.kept_at,
		       (select count(*) from decision_keep_inputs i where i.artifact_id = k.artifact_id and i.block_id = k.block_id),
		       exists (select 1 from decision_keep_owed o where o.artifact_id = k.artifact_id and o.block_id = k.block_id),
		       coalesce((select xid(i.writer_txid) = k.xmin from decision_keep_inputs i
		                 where i.artifact_id = k.artifact_id and i.block_id = k.block_id), false)
		from decision_keeps k where k.artifact_id = $1::uuid and k.block_id = $2
	`, artifactID, blockID).Scan(&row.sum, &row.keptBy, &row.changedVersion, &row.keptAt, &row.inputs, &row.owed, &row.sameTx); err != nil {
		t.Fatalf("read the decision_keeps row of %s of %s: %v", blockID, artifactID, err)
	}
	return row
}

// requireKeepInput reads the input of the Keep of blockID of artifactID and requires it native,
// bound to the decision_keeps row it stands beside - the row's sum, version, keeper and time, and
// the row's own transaction - the one input of that Keep, which owes nothing.
func requireKeepInput(t *testing.T, database *store.Store, what, artifactID, blockID string) (store.KeepInput, keptInputRow) {
	t.Helper()
	input, found, err := store.ReadKeepInput(context.Background(), database.Pool, artifactID, blockID)
	if err != nil || !found {
		t.Fatalf("%s: the Keep of %s holds no input (%t, %v)", what, blockID, found, err)
	}
	row := readKeptInputRow(t, database, artifactID, blockID)
	if input.Basis != store.KeepInputNative || input.ReaderIdentity == "" || input.RendererIdentity == "" {
		t.Errorf("%s: the input's basis is %q, read by %q and rendered by %q, want native with both identities",
			what, input.Basis, input.ReaderIdentity, input.RendererIdentity)
	}
	if input.TextSHA256 != row.sum || input.ChangedVersion != row.changedVersion || input.KeptBy != row.keptBy || !input.KeptAt.Equal(row.keptAt) {
		t.Errorf("%s: the input is bound to sum %q, version %d, %s at %s, want the decision_keeps row's %+v",
			what, input.TextSHA256, input.ChangedVersion, input.KeptBy, input.KeptAt, row)
	}
	if row.inputs != 1 || row.owed || !row.sameTx {
		t.Errorf("%s: the Keep holds %d inputs, owed %t, its input written in the row's transaction %t; want one, owing nothing, written with the row",
			what, row.inputs, row.owed, row.sameTx)
	}
	return input, row
}

// requireDigestOf requires the input's digest to be the DecisionContentDigest of want at the
// revision the input records it at.
func requireDigestOf(t *testing.T, what string, input store.KeepInput, want *pmdoc.Node) {
	t.Helper()
	digest, err := pmdoc.DecisionContentDigest(want)
	if err != nil {
		t.Fatalf("%s: digest the expected input: %v", what, err)
	}
	if input.ContentDigest == nil || *input.ContentDigest != digest ||
		(pmdoc.ContentRevision{P: input.ContentRevisionP, S: input.ContentRevisionS}) != pmdoc.FirstContentRevision {
		t.Errorf("%s: the input's digest is %x at (%d, %d), want %x at %+v", what, input.ContentDigest,
			input.ContentRevisionP, input.ContentRevisionS, digest, pmdoc.FirstContentRevision)
	}
}

// decodedSource is the tree the input's source holds.
func decodedSource(t *testing.T, what string, input store.KeepInput) *pmdoc.Node {
	t.Helper()
	if input.SourceCodecRevision != pmdoc.SourceCodecRevision {
		t.Fatalf("%s: the input's source stands at codec revision %d, want %d", what, input.SourceCodecRevision, pmdoc.SourceCodecRevision)
	}
	tree, err := pmdoc.DecodeSource(input.SourceBytes)
	if err != nil {
		t.Fatalf("%s: decode the input's source: %v", what, err)
	}
	return tree
}

// typedBlockOf is the block whose id is id in the tree markdown reads as.
func typedBlockOf(t *testing.T, markdown, id string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("read %q: %v", markdown, err)
	}
	var found *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() == id && pmdoc.IsTypedBlock(node.Type) {
			found = node
		}
		return found == nil
	})
	if found == nil {
		t.Fatalf("%q holds no typed block %s", markdown, id)
	}
	return found
}

// readingText is the text of the one reading block holds.
func readingText(block *pmdoc.Node) string {
	text := ""
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		if node.Type == "reading" {
			text = strings.TrimSpace(pmdoc.TextContent(node))
		}
		return text == ""
	})
	return text
}

// An agent's decision d1 closes with its reading g1, which is none of its words. alice's Keep
// records the block as the read under the lock selected it, reading included, and its words, and
// the source re-derives the digest of the block. An edit of the reading moves the block's text
// and not its words: the next Keep's row names the version the words last changed in, and its
// input is the block as it stands, holding the edited reading, read off the newest version. bob's
// Keep replaces the input, and a Keep of a sum d1 never had is refused and leaves it as it was;
// bob's /api/v2 Keep of the same sum writes nothing and leaves bob's input as it was, and alice's
// /api/v2 Keep of that sum replaces it again.
func keepInputOfANodeKeep(t *testing.T) {
	t.Parallel()
	handler, database, _, s := newRegisteredTestServer(t, testServerOptions{})
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "KIN")
	issue := createSpecIssue(t, handler, "KIN", "A spec.\n")
	requireAgentWrite(t, "the agent's decisions", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "choices.md", "content": keptDocument, "actor": sessionActor(),
	}), http.StatusCreated)
	choices := readDecisionDocument(t, database, issue.Key, "choices-md")
	document, err := s.loadArtifact(ctx, database.Pool, choices.id)
	if err != nil {
		t.Fatalf("load choices.md: %v", err)
	}
	decision, found, err := s.readDecisionNode(ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"}, document, "d1")
	if err != nil || !found {
		t.Fatalf("read d1: found %t, %v", found, err)
	}
	keepV1 := func(login string) {
		t.Helper()
		if kept := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+choices.id+"/blocks/d1/keep",
			map[string]any{"text_sha256": decision.TextSHA256}, login); kept.Code != http.StatusOK {
			t.Fatalf("%s keeps d1: status=%d body=%s", login, kept.Code, kept.Body.String())
		}
	}
	keepV2 := func(login string) model.DecisionKeep {
		t.Helper()
		kept := dispatchRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue.Key+"/decisions/d1/state",
			map[string]any{"state": "kept", "text_sha256": decision.TextSHA256}, login)
		if kept.Code != http.StatusOK {
			t.Fatalf("%s keeps d1 under /api/v2: status=%d body=%s", login, kept.Code, kept.Body.String())
		}
		return decodeBody[model.DecisionKeep](t, kept)
	}
	var selector struct {
		Path           string `json:"path"`
		BlockID        string `json:"block_id"`
		ReadVersion    int    `json:"read_version"`
		ChangedVersion int    `json:"changed_version"`
	}
	readSelector := func(what string, input store.KeepInput) {
		t.Helper()
		if err := json.Unmarshal(input.Selector, &selector); err != nil || selector.Path != "node" || selector.BlockID != "d1" {
			t.Fatalf("%s: the input's selector is %s (%v), want the node path of d1", what, input.Selector, err)
		}
	}
	const words = ":::decision{#d1 replaced=\"false\"}\n" + keptWords + "\n:::\n"

	keepV1("alice")
	first, row := requireKeepInput(t, database, "alice's Keep", choices.id, "d1")
	if string(first.ConsumedBytes) != words {
		t.Errorf("alice's Keep consumed %q, want d1's own words %q", first.ConsumedBytes, words)
	}
	block := decodedSource(t, "alice's Keep", first)
	if block.ID() != "d1" || readingText(block) != keptReading {
		t.Errorf("alice's Keep's source is the block %s holding the reading %q, want d1 holding its reading %q", block.ID(), readingText(block), keptReading)
	}
	requireDigestOf(t, "alice's Keep, recomputed from its source", first, block)
	requireDigestOf(t, "alice's Keep", first, typedBlockOf(t, "::::decision{#d1 replaced=\"false\"}\n"+keptWords+"\n\n:::reading{#g1}\n"+keptReading+"\n:::\n::::\n", "d1"))
	readSelector("alice's Keep", first)
	if selector.ReadVersion != latestVersion(t, database, choices.id).Number || selector.ChangedVersion != row.changedVersion {
		t.Errorf("alice's Keep read d1 at version %d, attributed to %d; want the newest version %d, attributed to the row's %d",
			selector.ReadVersion, selector.ChangedVersion, latestVersion(t, database, choices.id).Number, row.changedVersion)
	}

	const edited = "The agent reads it as REST for every public service."
	agentEdit(t, handler, choices.id, latestVersion(t, database, choices.id).Number+1, replaceOp("for every service.", "for every public service."))
	keepV1("alice")
	again, row := requireKeepInput(t, database, "alice's Keep after the reading's edit", choices.id, "d1")
	newest := latestVersion(t, database, choices.id).Number
	if row.changedVersion >= newest {
		t.Fatalf("the Keep after the reading's edit names version %d and the newest is %d; this case needs the words older than the block's text", row.changedVersion, newest)
	}
	if block := decodedSource(t, "alice's Keep after the reading's edit", again); string(again.ConsumedBytes) != words || readingText(block) != edited {
		t.Errorf("alice's Keep after the reading's edit consumed %q from a block holding the reading %q, want %q from the block as it stands, holding %q, not the block of version %d",
			again.ConsumedBytes, readingText(block), words, edited, row.changedVersion)
	}
	readSelector("alice's Keep after the reading's edit", again)
	if selector.ReadVersion != newest || selector.ChangedVersion != row.changedVersion {
		t.Errorf("alice's Keep after the reading's edit read d1 at version %d, attributed to %d; want %d, attributed to %d",
			selector.ReadVersion, selector.ChangedVersion, newest, row.changedVersion)
	}

	keepV1("bob")
	replaced, _ := requireKeepInput(t, database, "bob's Keep", choices.id, "d1")
	if replaced.KeptBy != "bob" || replaced.WriterTxID == again.WriterTxID {
		t.Errorf("bob's Keep left the input of %s written by transaction %d, want bob's own", replaced.KeptBy, replaced.WriterTxID)
	}
	expectRefusal(t, "alice's Keep of a sum d1 never had", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+choices.id+"/blocks/d1/keep",
		map[string]any{"text_sha256": decisionread.TextSum("We ship gRPC first.")}, "alice"), http.StatusConflict, "DECISION_CHANGED")
	if refused, _ := requireKeepInput(t, database, "alice's refused Keep", choices.id, "d1"); !reflect.DeepEqual(refused, replaced) {
		t.Errorf("alice's refused Keep left the input %+v, want bob's %+v: a refused Keep writes nothing", refused, replaced)
	}

	events := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from events where type = 'decision.kept' and payload->>'artifact_id' = $1`, choices.id).Scan(&count); err != nil {
			t.Fatalf("count the decision.kept events: %v", err)
		}
		return count
	}
	before := events()
	if kept := keepV2("bob"); kept.KeptBy != "bob" || !kept.KeptAt.Equal(replaced.KeptAt) {
		t.Errorf("bob's /api/v2 Keep of the sum he kept answers %+v, want his Keep as it stands", kept)
	}
	unchanged, _ := requireKeepInput(t, database, "bob's /api/v2 Keep of the sum he kept", choices.id, "d1")
	if !reflect.DeepEqual(unchanged, replaced) || events() != before {
		t.Errorf("bob's /api/v2 Keep of the sum he kept left the input %+v and %d decision.kept events, want %+v and %d: it changes nothing",
			unchanged, events(), replaced, before)
	}
	if kept := keepV2("alice"); kept.KeptBy != "alice" {
		t.Errorf("alice's /api/v2 Keep of bob's sum answers %+v, want the Keep moved to her", kept)
	}
	if moved, _ := requireKeepInput(t, database, "alice's /api/v2 Keep of bob's sum", choices.id, "d1"); moved.KeptBy != "alice" || moved.WriterTxID == replaced.WriterTxID {
		t.Errorf("alice's /api/v2 Keep of bob's sum left the input of %s written by transaction %d, want hers", moved.KeptBy, moved.WriterTxID)
	}
}

// requireHeadingSourceSelects requires the input's source to be a tree whose section, as the
// input's selector names it with the footnote definitions it adds, has the input's digest, and
// whose rendering holds the input's bytes where the selector cuts it.
func requireHeadingSourceSelects(t *testing.T, what string, input store.KeepInput) {
	t.Helper()
	var selector struct {
		Path      string   `json:"path"`
		TopLevel  [2]int   `json:"top_level"`
		Footnotes []string `json:"footnotes"`
		Cut       [2]int   `json:"cut"`
	}
	if err := json.Unmarshal(input.Selector, &selector); err != nil || selector.Path != "heading" {
		t.Fatalf("%s: the input's selector is %s (%v), want the heading path", what, input.Selector, err)
	}
	tree := decodedSource(t, what, input)
	if selector.TopLevel[0] < 0 || selector.TopLevel[1] > len(tree.Children) || selector.TopLevel[0] >= selector.TopLevel[1] {
		t.Fatalf("%s: the selector names the top-level blocks %v of a source holding %d", what, selector.TopLevel, len(tree.Children))
	}
	section := &pmdoc.Node{Type: "doc", Children: slices.Clone(tree.Children[selector.TopLevel[0]:selector.TopLevel[1]])}
	for _, label := range selector.Footnotes {
		var definition *pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			core, _ := node.Attrs.Core.(pmdoc.FootnoteAttrs)
			if held, ok := core.Label.Get(); node.Type == "footnote_definition" && ok && held == label {
				definition = node
			}
			return definition == nil
		})
		if definition == nil {
			t.Fatalf("%s: the source defines no footnote %q the selector names", what, label)
		}
		section.Children = append(section.Children, definition)
	}
	requireDigestOf(t, what+", recomputed from its source", input, section)
	markdown, _, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("%s: render the source: %v", what, err)
	}
	if selector.Cut[1] > len(markdown) || selector.Cut[0] > selector.Cut[1] || markdown[selector.Cut[0]:selector.Cut[1]] != string(input.ConsumedBytes) {
		t.Errorf("%s: the source's rendering holds no %q at %v:\n%s", what, input.ConsumedBytes, selector.Cut, markdown)
	}
}

// A decisions document's version 1 holds the section Transport as A. The room then takes C, which
// no settlement saves while the test runs, so no version holds it. The heading's section reads C,
// and alice's Keep of C's sum records C's text, its section with the footnote definition it calls
// from the end of the document, and the whole live tree, though the row's changed_version names
// version 1, which holds A. alice's /api/v2 Keep of the same sum writes nothing.
func keepInputOfAnUnsettledHeadingKeep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	service := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "KIH")
	issue := createSpecIssue(t, handler, "KIH", "A spec.\n")
	const stored = "# Decisions\n\n## Transport\n\nHTTP it is[^tls].\n\n## Storage\n\nPostgres holds the corpus.\n\n[^tls]: Over TLS 1.3.\n"
	decisions := seedDecisionsDocument(t, database, service, issue.Key, stored)
	heading := blockIDsByText(t, handler, decisions)["## Transport"]
	if heading == "" {
		t.Fatalf("the decisions document holds no heading ## Transport: %v", blockIDsByText(t, handler, decisions))
	}
	if _, err := replaceDocumentText(database, service, decisions, strings.Replace(stored, "HTTP it is", "HTTP/2 it is", 1), model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write C into the room: %v", err)
	}
	const keptText, storedText = "## Transport\n\nHTTP/2 it is[^tls].", "## Transport\n\nHTTP it is[^tls]."
	section, found, err := service.DecisionHeading(ctx, database.Pool, decisions, heading)
	if err != nil || !found || section.Text != keptText {
		t.Fatalf("the heading %s reads the section %q (%t, %v), want C's %q", heading, section.Text, found, err, keptText)
	}
	keepBlock(t, handler, decisions, heading, decisionread.TextSum(keptText))
	if newest := latestVersion(t, database, decisions).Number; newest != 1 {
		t.Fatalf("the decisions document's newest version is %d, want 1: this case needs C unsettled", newest)
	}

	input, row := requireKeepInput(t, database, "alice's Keep of C", decisions, heading)
	if row.changedVersion != 1 || string(input.ConsumedBytes) != keptText {
		t.Errorf("alice's Keep of C names version %d and consumed %q, want version 1 beside C's %q, not the %q version 1 holds",
			row.changedVersion, input.ConsumedBytes, keptText, storedText)
	}
	requireHeadingSourceSelects(t, "alice's Keep of C", input)
	requireDigestOf(t, "alice's Keep of C", input, mustParse(t, keptText+"\n\n[^tls]: Over TLS 1.3.\n"))

	kept := dispatchRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue.Key+"/decisions/"+heading+"/state",
		map[string]any{"state": "kept", "text_sha256": decisionread.TextSum(keptText)}, "alice")
	if kept.Code != http.StatusOK {
		t.Fatalf("alice's /api/v2 Keep of the sum she kept: status=%d body=%s", kept.Code, kept.Body.String())
	}
	if unchanged, _ := requireKeepInput(t, database, "alice's /api/v2 Keep of the sum she kept", decisions, heading); !reflect.DeepEqual(unchanged, input) {
		t.Errorf("alice's /api/v2 Keep of the sum she kept left the input %+v, want %+v: it changes nothing", unchanged, input)
	}
}

// mustParse is the tree markdown reads as.
func mustParse(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("read %q: %v", markdown, err)
	}
	return tree
}

// Three sections of a decisions document are kept: alice's and bob's through the Keep route,
// which appends each Keep's decision.kept, and carol's on its decision_keeps row alone, as the
// release before could write it. The room then changes bob's section. The conversion makes each
// section a decision of the spec and carries each Keep onto it, and records each converted input:
// the decision block and its own words, bound to the spec's row, which keeps the original keeper
// and time. Beside it stands the original Keep - the heading, its row, and the decision.kept that
// names its keeper, which carol's Keep has none of - with the transfer's outcome: alice's and
// carol's matched; bob's unconfirmed, with its real input and digest, and the decision waits for
// review.
func keepInputOfTheConversion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps, s := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	service := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "KIC")
	issue := createSpecIssue(t, handler, "KIC", "A spec.\n")
	const census, censusNow = "The census reads the corpus before any view of it.", "The census reads the corpus every night."
	const stored = "# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database.\n\n" +
		"## The census runs first\n\n" + census + "\n\n## Readers name their database\n\nEach reader names the database it reads.\n"
	decisions := seedDecisionsDocument(t, database, service, issue.Key, stored)
	blocks := blockIDsByText(t, handler, decisions)
	headings := map[string]string{
		"alice": blocks["## Files stay out of the corpus"], "bob": blocks["## The census runs first"], "carol": blocks["## Readers name their database"],
	}
	original := map[string]model.DecisionKeep{}
	sums := map[string]string{}
	for _, login := range []string{"alice", "bob"} {
		section, found, err := service.DecisionHeading(ctx, database.Pool, decisions, headings[login])
		if err != nil || !found {
			t.Fatalf("%s's heading %s reads no section (%t, %v)", login, headings[login], found, err)
		}
		sums[login] = section.TextSHA256
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+decisions+"/blocks/"+headings[login]+"/keep",
			map[string]any{"text_sha256": section.TextSHA256}, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s keeps %s: status=%d body=%s", login, headings[login], response.Code, response.Body.String())
		}
		original[login] = decodeBody[model.DecisionKeep](t, response)
	}
	carolSection, found, err := service.DecisionHeading(ctx, database.Pool, decisions, headings["carol"])
	if err != nil || !found {
		t.Fatalf("carol's heading reads no section (%t, %v)", found, err)
	}
	sums["carol"] = carolSection.TextSHA256
	var carol model.DecisionKeep
	if err := database.Pool.QueryRow(ctx, `
		insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
		values ($1::uuid, $2, $3, 1, 'carol')
		returning block_id, changed_version, kept_by, kept_at
	`, decisions, headings["carol"], sums["carol"]).Scan(&carol.BlockID, &carol.ChangedVersion, &carol.KeptBy, &carol.KeptAt); err != nil {
		t.Fatalf("write carol's Keep: %v", err)
	}
	original["carol"] = carol
	if _, err := replaceDocumentText(database, service, decisions, strings.Replace(stored, census, censusNow, 1), model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("change bob's section in the room: %v", err)
	}
	type keptEvent struct {
		id    int64
		actor json.RawMessage
	}
	events := map[string]keptEvent{}
	for _, login := range []string{"alice", "bob"} {
		var event keptEvent
		if err := database.Pool.QueryRow(ctx, `
			select id, actor from events where type = 'decision.kept' and payload->>'block_id' = $1 order by id desc limit 1
		`, headings[login]).Scan(&event.id, &event.actor); err != nil {
			t.Fatalf("read %s's decision.kept: %v", login, err)
		}
		events[login] = event
	}

	step := docs.NewDecisionStep(database, "", nil)
	step.UseDocuments(service)
	pass, err := step.RestoreAndConvert(ctx, "KIC", true, false)
	if err != nil || len(pass.Failed) > 0 || len(pass.Done) != 1 || pass.Done[0].Decisions != 3 {
		t.Fatalf("the conversion answered %+v, %+v, %v, want the issue's three sections decisions", pass.Done, pass.Failed, err)
	}
	specVersion := pass.Done[0].SpecVersion
	spec, err := s.loadArtifact(ctx, database.Pool, issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("load the spec: %v", err)
	}
	converted := map[string]string{}
	rows, err := database.Pool.Query(ctx, `select kept_by, block_id from decision_keeps where artifact_id = $1::uuid`, spec.ID)
	if err != nil {
		t.Fatalf("read the spec's Keeps: %v", err)
	}
	for rows.Next() {
		var login, block string
		if err := rows.Scan(&login, &block); err != nil {
			t.Fatalf("read a Keep of the spec: %v", err)
		}
		converted[login] = block
	}
	rows.Close()
	markdown := versionMarkdown(t, handler, spec.ID, specVersion)

	for _, test := range []struct {
		login   string
		outcome store.KeepTransferOutcome
		event   bool
	}{
		{"alice", store.KeepTransferMatched, true},
		{"bob", store.KeepTransferUnconfirmed, true},
		{"carol", store.KeepTransferMatched, false},
	} {
		what := "the conversion's Keep of " + test.login
		block := converted[test.login]
		if block == "" {
			t.Fatalf("%s: the spec holds no Keep of %s: %v", what, test.login, converted)
		}
		input, row := requireKeepInput(t, database, what, spec.ID, block)
		keep := original[test.login]
		if input.KeptBy != test.login || !input.KeptAt.Equal(keep.KeptAt) || input.ChangedVersion != specVersion {
			t.Errorf("%s: the input is %s's at %s for version %d, want %s's original time %s for the spec's version %d",
				what, input.KeptBy, input.KeptAt, input.ChangedVersion, test.login, keep.KeptAt, specVersion)
		}
		want := store.KeepOrigin{
			ArtifactID: decisions, BlockID: headings[test.login], ChangedVersion: keep.ChangedVersion, KeptBy: test.login,
			KeptAt: keep.KeptAt.UTC(), TextSHA256: sums[test.login],
		}
		if test.event {
			want.EventID = events[test.login].id
		}
		var got store.KeepOrigin
		if input.Original != nil {
			got = *input.Original
		}
		gotActor, wantActor := got.Actor, events[test.login].actor
		got.Actor = nil
		if !test.event {
			wantActor = nil
		}
		if input.Original == nil || !reflect.DeepEqual(got, want) || !sameJSON(gotActor, wantActor) || input.TransferOutcome != test.outcome {
			t.Errorf("%s: the original Keep is %+v (actor %s), outcome %q; want %+v (actor %s), %q",
				what, got, gotActor, input.TransferOutcome, want, wantActor, test.outcome)
		}
		decided := decodedSource(t, what, input)
		requireDigestOf(t, what+", recomputed from its source", input, decided)
		requireDigestOf(t, what, input, typedBlockOf(t, markdown, block))
		read, found, err := s.readDecisionNode(ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"}, spec, block)
		if err != nil || !found {
			t.Fatalf("%s: read the decision %s: %t, %v", what, block, found, err)
		}
		requireConvertedWords(t, what, input, row, read, test.outcome)
	}
	if bob, _, _ := store.ReadKeepInput(ctx, database.Pool, spec.ID, converted["bob"]); !strings.Contains(string(bob.ConsumedBytes), censusNow) {
		t.Errorf("the conversion's Keep of bob consumed %q, want the decision of the section as the room holds it, %q", bob.ConsumedBytes, censusNow)
	}
}

// requireConvertedWords requires a converted Keep's input to hold the words of the decision the
// conversion wrote: a matched Keep's sum covers them and its decision waits for no review; an
// unconfirmed one holds the empty sum, which no words have, and its decision waits for review.
func requireConvertedWords(t *testing.T, what string, input store.KeepInput, row keptInputRow, read displaymodel.Decision, outcome store.KeepTransferOutcome) {
	t.Helper()
	if string(input.ConsumedBytes) != read.Text {
		t.Errorf("%s: the input consumed %q, want the decision's words %q", what, input.ConsumedBytes, read.Text)
	}
	switch outcome {
	case store.KeepTransferMatched:
		if row.sum != decisionread.TextSum(read.Text) || read.WaitingReview {
			t.Errorf("%s: the row's sum is %q and the decision waits for review %t, want its words' sum and no review", what, row.sum, read.WaitingReview)
		}
	default:
		if row.sum != "" || !read.WaitingReview {
			t.Errorf("%s: the row's sum is %q and the decision waits for review %t, want the empty sum and a review waiting", what, row.sum, read.WaitingReview)
		}
	}
}

// sameJSON reports whether a and b hold the same JSON value, both nil included.
func sameJSON(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && reflect.DeepEqual(left, right)
}
