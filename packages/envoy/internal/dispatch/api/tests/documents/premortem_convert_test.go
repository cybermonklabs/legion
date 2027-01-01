//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheParserReadsTheCapturedPremortem(t *testing.T) {
	t.Parallel()
	capture := apitest.ReadPremortemCapture(t)
	document, err := documents.ParsePremortemForTest(capture.Document.Markdown)
	if err != nil {
		t.Fatalf("parse the captured pre-mortem: %v", err)
	}
	if documents.PremortemVerdictForTest(&document) != capture.Verdict {
		t.Errorf("the verdict reads %q, want the capture's %q", documents.PremortemVerdictForTest(&document), capture.Verdict)
	}
	if len(documents.PremortemRisksForTest(&document)) != 11 || len(capture.Risks) != 11 {
		t.Fatalf("the parser reads %d risks and the capture records %d, want eleven each", len(documents.PremortemRisksForTest(&document)), len(capture.Risks))
	}
	for index, risk := range documents.PremortemRisksForTest(&document) {
		recorded := capture.Risks[index]
		t.Logf("risk %d: %s", documents.PremortemRiskNumberForTest(&risk), documents.PremortemRiskHeadingForTest(&risk))
		if documents.PremortemRiskNumberForTest(&risk) != index || recorded.Index != index {
			t.Errorf("risk %d is numbered %d, and the capture's %d, want %d", index, documents.PremortemRiskNumberForTest(&risk), recorded.Index, index)
		}
		if documents.PremortemRiskHeadingForTest(&risk) != recorded.Title {
			t.Errorf("risk %d's heading reads %q, want the capture's %q", index, documents.PremortemRiskHeadingForTest(&risk), recorded.Title)
		}
		if documents.PremortemRiskEarlyWarningForTest(&risk) == "" || !strings.Contains(recorded.Markdown, "- **Early warning:** "+documents.PremortemRiskEarlyWarningForTest(&risk)+"\n") {
			t.Errorf("risk %d's early warning %q is not its section's item word for word", index, documents.PremortemRiskEarlyWarningForTest(&risk))
		}
		if documents.PremortemRiskPreventionForTest(&risk) == "" || !strings.HasSuffix(recorded.Markdown, "- **Prevention:** "+documents.PremortemRiskPreventionForTest(&risk)) {
			t.Errorf("risk %d's prevention %q is not its section's last item word for word", index, documents.PremortemRiskPreventionForTest(&risk))
		}
	}
	worldClass := "## What a world-class implementation looks like\n\n" + documents.PremortemWorldClassForTest(&document) +
		"\n\n## The smallest first slice that proves the model\n\n"
	if !strings.HasPrefix(documents.PremortemWorldClassForTest(&document), "The pattern that works is **tuples as the internal log") ||
		!strings.HasSuffix(documents.PremortemWorldClassForTest(&document), "and a small set of named queries, each authorized per kind.") ||
		!strings.Contains(capture.Document.Markdown, worldClass) {
		t.Errorf("the first closing section is not the document's word for word: %q", documents.PremortemWorldClassForTest(&document))
	}
	if !strings.HasPrefix(documents.PremortemFirstSliceForTest(&document), "Two queries, one shared foundation;") ||
		!strings.HasSuffix(documents.PremortemFirstSliceForTest(&document), "neither cost a single breaking change to an agent.") ||
		!strings.HasSuffix(capture.Document.Markdown, "\n\n"+documents.PremortemFirstSliceForTest(&document)+"\n") {
		t.Errorf("the second closing section is not the document's word for word: %q", documents.PremortemFirstSliceForTest(&document))
	}
	if want := capture.Verdict + "\n\n" + worldClass + documents.PremortemFirstSliceForTest(&document); documents.PremortemLensVerdictForTest(document) != want {
		t.Errorf("the lens's verdict reads %q, want the verdict and then both closing sections under their headings", documents.PremortemLensVerdictForTest(document))
	}

	t.Run("a section the document lacks is named", func(t *testing.T) {
		for _, missing := range []struct {
			cut   string
			names []string
		}{
			{"## Verdict (confidence: high)", []string{"## Verdict"}},
			{"## What a world-class implementation looks like", []string{"## What a world-class implementation looks like"}},
			{"- **Prevention:** additive only.", []string{"10", "**Prevention:**"}},
		} {
			_, err := documents.ParsePremortemForTest(strings.Replace(capture.Document.Markdown, missing.cut, "Some prose.", 1))
			if err == nil || !graphstoretest.NamesAsAWord(err.Error(), missing.names...) {
				t.Errorf("the document without %q is refused %v, want it naming %q", missing.cut, err, missing.names)
			}
		}
	})
	t.Run("a heading inside a fenced code block is no heading", func(t *testing.T) {
		for _, code := range []string{
			"```\n## Risk 11, a heading in code\n```",
			"```\n``` an info string closes no fence\n## Risk 11, a heading in code\n```",
		} {
			fenced := strings.Replace(capture.Document.Markdown, "## The ten ways it goes wrong",
				code+"\n\n## The ten ways it goes wrong", 1)
			read, err := documents.ParsePremortemForTest(fenced)
			if err != nil || len(documents.PremortemRisksForTest(&read)) != 11 {
				t.Fatalf("the document with the fenced heading %q reads %d risks (%v), want eleven", code, len(documents.PremortemRisksForTest(&read)), err)
			}
		}
	})
	t.Run("a list item inside a code block is no item", func(t *testing.T) {
		for _, code := range []string{
			"- ~~~markdown\n  - **Early warning:** Example only\n  - Another example\n  ~~~\n",
			"- ```markdown\n  - **Early warning:** Example only\n  - Another example\n  ```\n",
			"~~~markdown\n- **Early warning:** Example only\n- Another example\n~~~\n\n",
			"-     **Early warning:** Example only\n",
		} {
			read, err := documents.ParsePremortemForTest(strings.Replace(capture.Document.Markdown, "- **Early warning:**", code+"- **Early warning:**", 1))
			if err != nil || !slices.Equal(read.Risks, document.Risks) {
				t.Errorf("the document with the example %q reads the risks %+v (%v), want those of the document without it", code, read.Risks, err)
			}
		}
	})
	t.Run("an item that holds only code ends the item before it", func(t *testing.T) {
		for _, code := range []string{
			"-     sample\n",
			"- ~~~\n  Example only\n  ~~~\n",
			"1. ~~~\n   Example only\n   ~~~\n",
			"  - ~~~\n    Example only\n    ~~~\n",
		} {
			item := "- **Early warning:** Watch latency.\n" + code
			read, err := documents.ParsePremortemForTest(strings.Replace(capture.Document.Markdown, "- **Early warning:**", item+"- **Early warning:**", 1))
			if err != nil {
				t.Errorf("the document with the item before %q is refused: %v", code, err)
				continue
			}
			if got := read.Risks[0].EarlyWarning; got != "Watch latency." {
				t.Errorf("the item before %q reads %q, want %q", code, got, "Watch latency.")
			}
		}
	})
	t.Run("a line outside an item ends it beside a code block", func(t *testing.T) {
		for _, c := range []struct{ after, want string }{
			{"~~~\n- Example only\n~~~\n", "Watch latency."},
			{"  ~~~\n  a line of the log\n  ~~~\nOutside the item.\n", "Watch latency.\n~~~\na line of the log\n~~~"},
			{"\t~~~\n\ta line of the log\n> Outside the item.\n", "Watch latency.\n~~~\na line of the log"},
			{"  ~~~\n  a line of the log\n\n", "Watch latency.\n~~~\na line of the log"},
		} {
			item := "- **Early warning:** Watch latency.\n" + c.after
			read, err := documents.ParsePremortemForTest(strings.Replace(capture.Document.Markdown, "- **Early warning:**", item+"- **Early warning:**", 1))
			if err != nil {
				t.Errorf("the document with %q after an item is refused: %v", c.after, err)
				continue
			}
			if got := read.Risks[0].EarlyWarning; got != c.want {
				t.Errorf("the item before %q reads %q, want %q", c.after, got, c.want)
			}
		}
	})
	t.Run("a code line inside an item does not end it", func(t *testing.T) {
		item := "- **Early warning:** Watch the log:\n  ~~~\n  - a line of the log\n\n  # another\n  ~~~\n  then act.\n"
		read, err := documents.ParsePremortemForTest(strings.Replace(capture.Document.Markdown, "- **Early warning:**", item+"- **Early warning:**", 1))
		if err != nil {
			t.Fatalf("the document with an item that holds a code block is refused: %v", err)
		}
		if got, want := read.Risks[0].EarlyWarning, "Watch the log:\n~~~\n- a line of the log\n\n# another\n~~~\nthen act."; got != want {
			t.Errorf("the item with a code block reads %q, want %q", got, want)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestTheParserReadsAPremortemBehindAByteOrderMark(t *testing.T) {
	t.Parallel()
	capture := apitest.ReadPremortemCapture(t)
	_, fromVerdict, found := strings.Cut(capture.Document.Markdown, "\n## Verdict")
	if !found {
		t.Fatal("the captured pre-mortem holds no line opening with \"## Verdict\"")
	}
	opensWithVerdict := "## Verdict" + fromVerdict
	for _, markdown := range []string{
		opensWithVerdict,
		"```\n## Risk 11, a heading in code\n```\n\n" + opensWithVerdict,
	} {
		want, err := documents.ParsePremortemForTest(markdown)
		if err != nil || len(documents.PremortemRisksForTest(&want)) != 11 {
			t.Fatalf("the document opening with %.40q reads %d risks (%v), want eleven", markdown, len(documents.PremortemRisksForTest(&want)), err)
		}
		got, err := documents.ParsePremortemForTest("\ufeff" + markdown)
		if err != nil || documents.PremortemVerdictForTest(&got) != documents.PremortemVerdictForTest(&want) || documents.PremortemWorldClassForTest(&got) != documents.PremortemWorldClassForTest(&want) ||
			documents.PremortemFirstSliceForTest(&got) != documents.PremortemFirstSliceForTest(&want) || !slices.Equal(documents.PremortemRisksForTest(&got), documents.PremortemRisksForTest(&want)) {
			t.Errorf("the document opening with %.40q behind a byte order mark reads %d risks (%v), want it read as without the mark",
				markdown, len(documents.PremortemRisksForTest(&got)), err)
		}
	}
	unclosed := "\ufeff\ufeff~~~\n\n" + opensWithVerdict
	if read, err := documents.ParsePremortemForTest(unclosed); err != nil || len(read.Risks) != 11 {
		t.Errorf("the document whose fence stands behind two byte order marks reads %d risks (%v), want eleven: the second mark is text, so no fence opens",
			len(read.Risks), err)
	}
	if _, err := documents.ParsePremortemForTest("\ufeff\ufeff" + opensWithVerdict); err == nil || !graphstoretest.NamesAsAWord(err.Error(), "## Verdict") {
		t.Errorf("the document behind two byte order marks is refused %v, want it naming %q", err, "## Verdict")
	}
}

// If this test fails because it is brittle, delete it.
func TestConvertPremortemWritesTheLensItsRisksAndTheirChecksOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	document, err := documents.ParsePremortemForTest(rig.Capture.Document.Markdown)
	if err != nil {
		t.Fatalf("parse the capture: %v", err)
	}
	before := rig.StoreCounts()

	t.Run("each refusal of the map names its entry and writes nothing", func(t *testing.T) {
		withEntry := func(change func([]documents.PremortemEntry) []documents.PremortemEntry) []documents.PremortemEntry {
			return change(rig.PremortemMap())
		}
		unheld := "dispatch://" + rig.Issue + "/artifact/verification-md#b-k404"
		for _, refused := range []struct {
			name        string
			entries     []documents.PremortemEntry
			entry, risk int
			names       []string
		}{
			{"a risk the document does not hold", withEntry(func(entries []documents.PremortemEntry) []documents.PremortemEntry {
				return append(entries, documents.PremortemEntry{Risk: 11, Checks: []string{}, Reason: "A risk the document lacks."})
			}), 12, 11, []string{"11", "0", "10"}},
			{"a number twice", withEntry(func(entries []documents.PremortemEntry) []documents.PremortemEntry {
				return append(entries, documents.PremortemEntry{Risk: 4, Checks: []string{}, Reason: "Risk 4 again."})
			}), 12, 4, []string{"4", "5"}},
			{"a risk with no entry", withEntry(func(entries []documents.PremortemEntry) []documents.PremortemEntry {
				return slices.Delete(entries, 10, 11)
			}), 0, 10, nil},
			{"an address that names no block", withEntry(func(entries []documents.PremortemEntry) []documents.PremortemEntry {
				entries[2].Checks = []string{unheld}
				return entries
			}), 3, 2, []string{unheld}},
			{"a block that is no check", withEntry(func(entries []documents.PremortemEntry) []documents.PremortemEntry {
				entries[5].Checks = []string{rig.Requirement}
				return entries
			}), 6, 5, []string{rig.Requirement}},
			{"a blank reason", withEntry(func(entries []documents.PremortemEntry) []documents.PremortemEntry {
				entries[7].Reason = " "
				return entries
			}), 8, 7, []string{"reason"}},
			{"a check named twice", withEntry(func(entries []documents.PremortemEntry) []documents.PremortemEntry {
				entries[0].Checks = []string{rig.Check, rig.Check}
				return entries
			}), 1, 0, []string{rig.Check}},
		} {
			_, err := rig.Convert(refused.entries, false)
			t.Logf("%s: %v", refused.name, err)
			var mapError *documents.PremortemMapError
			if !errors.As(err, &mapError) || mapError.Entry != refused.entry || mapError.Risk != refused.risk ||
				!graphstoretest.NamesAsAWord(mapError.Problem, refused.names...) {
				t.Errorf("%s is refused %v, want entry %d, risk %d, naming %q", refused.name, err, refused.entry, refused.risk, refused.names)
			}
			if after := rig.StoreCounts(); after != before {
				t.Errorf("%s left %v nodes and tuples, want the %v it found", refused.name, after, before)
			}
		}
	})

	t.Run("a dry run answers what it would write and writes nothing", func(t *testing.T) {
		report, err := rig.Convert(rig.PremortemMap(), true)
		if err != nil {
			t.Fatalf("the dry run: %v", err)
		}
		t.Logf("the dry run: %s", report.Summary)
		if !report.DryRun || report.AlreadyConverted || report.Lens.Address != nil || report.Document.MovedTo != nil ||
			report.Document.Address != rig.Address || report.Lens.Kind != graphstore.LensKindPreMortem ||
			report.Lens.Verdict == nil || *report.Lens.Verdict != documents.PremortemLensVerdictForTest(document) || len(report.Risks) != 11 {
			t.Fatalf("the dry run answers %+v", report)
		}
		if got := report.Risks[0].PreventedBy; !slices.Equal(got, []string{rig.Check, rig.SecondCheck}) {
			t.Errorf("the dry run's risk 0 is prevented by %v, want both checks", got)
		}
		if got := report.Risks[8].PreventedBy; !slices.Equal(got, []string{rig.OtherIssueCheck}) {
			t.Errorf("the dry run's risk 8 is prevented by %v, want the second issue's check", got)
		}
		for _, risk := range report.Risks {
			if risk.Address != nil {
				t.Errorf("the dry run names risk %d at %s, an address nothing holds", risk.Number, *risk.Address)
			}
		}
		if after := rig.StoreCounts(); after != before {
			t.Errorf("the dry run left %v nodes and tuples, want the %v it found", after, before)
		}
		if retirements := rig.Retirements(report.Document.ID); len(retirements) != 0 ||
			!slices.Contains(testserver.IssueDocumentIDs(t, rig.Handler, rig.Issue), report.Document.ID) {
			t.Errorf("after the dry run the document is listed %t and holds the document.retired events %v, want it listed and none",
				slices.Contains(testserver.IssueDocumentIDs(t, rig.Handler, rig.Issue), report.Document.ID), retirements)
		}
	})

	apitest.CreateReferenceAPIComment(t, rig.Handler, rig.OtherIssue, "As "+rig.Address+" warns.")
	report, err := rig.Convert(rig.PremortemMap(), false)
	if err != nil {
		t.Fatalf("convert the pre-mortem: %v", err)
	}
	t.Logf("the conversion: %s", report.Summary)
	if report.DryRun || report.AlreadyConverted || report.Lens.Address == nil || report.Document.MovedTo == nil ||
		*report.Document.MovedTo != *report.Lens.Address || len(report.Risks) != 11 {
		t.Fatalf("the conversion answers %+v", report)
	}
	lens := strings.TrimPrefix(*report.Lens.Address, "dispatch://"+graphstore.KindLens+"/")
	var verdict, visibility, state string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select attributes->>'`+graphstore.AttributeVerdict+`', visibility, state from graph_nodes where kind = $1 and id = $2
	`, graphstore.KindLens, lens).Scan(&verdict, &visibility, &state); err != nil {
		t.Fatalf("read the lens %s: %v", lens, err)
	}
	if verdict != documents.PremortemLensVerdictForTest(document) || !strings.HasPrefix(verdict, rig.Capture.Verdict+"\n\n") ||
		!strings.Contains(verdict, "## What a world-class implementation looks like") ||
		!strings.Contains(verdict, "## The smallest first slice that proves the model") {
		t.Errorf("the lens's verdict reads %q, want the verdict and both closing sections", verdict)
	}
	if visibility != graphstore.VisibilityProject || state != graphstore.StateLive {
		t.Errorf("the lens is %s and %s, want project and live", visibility, state)
	}
	if got := rig.Current(graphstore.KindLens, lens, graphstore.TupleHasKind); !slices.Equal(got, []string{"lens_kind/" + graphstore.LensKindPreMortem}) {
		t.Errorf("the lens has kind %v, want lens_kind/pre-mortem", got)
	}
	if got := rig.Current(graphstore.KindLens, lens, graphstore.TuplePartOf); !slices.Equal(got, []string{"issue/" + rig.Issue}) {
		t.Errorf("the lens stands under %v, want the issue", got)
	}

	risks, err := apitest.ReadStrings(context.Background(), rig.Database.Pool, `
		select from_id from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3 and from_kind = $4 order by seq
	`, graphstore.TuplePartOf, graphstore.KindLens, lens, graphstore.KindRisk)
	if err != nil {
		t.Fatalf("read the risks under the lens: %v", err)
	}
	if len(risks) != 11 {
		t.Fatalf("%d risks stand under the lens, want eleven", len(risks))
	}
	wantChecks := map[int][]string{
		0: {"block/" + rig.CheckNode, "block/" + rig.SecondCheckNode},
		8: {"block/" + rig.OtherIssueCheckNode},
	}
	for index, id := range risks {
		parsed, answered := documents.PremortemRisksForTest(&document)[index], report.Risks[index]
		if answered.Address == nil || *answered.Address != "dispatch://"+graphstore.KindRisk+"/"+id || answered.Number != index {
			t.Errorf("risk %d stands under the lens at %s, and the report names %+v", index, id, answered)
		}
		var heading, earlyWarning, prevention string
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select attributes->>'`+graphstore.AttributeHeading+`', attributes->>'`+graphstore.AttributeEarlyWarning+`',
			       attributes->>'`+graphstore.AttributePrevention+`'
			from graph_nodes where kind = $1 and id = $2
		`, graphstore.KindRisk, id).Scan(&heading, &earlyWarning, &prevention); err != nil {
			t.Fatalf("read risk %d: %v", index, err)
		}
		if heading != rig.Capture.Risks[index].Title || earlyWarning != documents.PremortemRiskEarlyWarningForTest(&parsed) || prevention != documents.PremortemRiskPreventionForTest(&parsed) {
			t.Errorf("risk %d holds %q, %q, %q, want its section's heading, early warning and prevention", index, heading, earlyWarning, prevention)
		}
		want := wantChecks[index]
		if want == nil {
			want = []string{}
		}
		slices.Sort(want)
		if got := rig.Current(graphstore.KindRisk, id, graphstore.TuplePreventedBy); !slices.Equal(got, want) {
			t.Errorf("risk %d is prevented by %v, want %v", index, got, want)
		}
		if got := rig.Current(graphstore.KindRisk, id, graphstore.TuplePartOf); !slices.Equal(got, []string{"lens/" + lens}) {
			t.Errorf("risk %d stands under %v, want the lens alone", index, got)
		}
	}
	if got := rig.Current(graphstore.KindArtifact, rig.RefKey, graphstore.TupleMovedTo); !slices.Equal(got, []string{"lens/" + lens}) {
		t.Errorf("the document's address moved to %v, want the lens", got)
	}

	if ids := testserver.IssueDocumentIDs(t, rig.Handler, rig.Issue); slices.Contains(ids, report.Document.ID) {
		t.Errorf("the issue's document list is %v, which holds the converted document %s", ids, report.Document.ID)
	}
	ops := map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "More."}}, "summary": "edit"}
	apitest.RequireRefusedNaming(t, "an edit of the converted document", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		"/api/v1/issues/"+rig.Issue+"/artifacts/"+rig.Slug+"/edits", ops, "alice"), http.StatusConflict, "DOCUMENT_RETIRED", rig.Slug, report.Document.ID)
	if retirements, want := rig.Retirements(report.Document.ID), "converted into the pre-mortem lens "+*report.Lens.Address; len(retirements) != 1 || retirements[0] != want {
		t.Errorf("the converted document holds the document.retired events %q, want one whose reason is %q", retirements, want)
	}
	redirected := apitest.DispatchReferences(t, rig.Handler, rig.Address, "alice")
	if redirected.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?to=%s: status=%d body=%s", rig.Address, redirected.Code, redirected.Body.String())
	}
	if node := apitest.DecodeBody[model.GraphReferences](t, redirected).Node; node.Kind != graphstore.KindLens || node.ID != lens || node.Ref != *report.Lens.Address {
		t.Errorf("GET /api/v1/references?to=%s names %s %s (%s), want the lens %s", rig.Address, node.Kind, node.ID, node.Ref, *report.Lens.Address)
	}
	closure := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+rig.OtherIssue+"/references", nil, "alice")
	if closure.Code != http.StatusOK {
		t.Fatalf("GET the closure of %s: status=%d body=%s", rig.OtherIssue, closure.Code, closure.Body.String())
	}
	if members := apitest.DecodeBody[model.IssueReferences](t, closure).Members; len(members) != 1 || members[0].Kind != graphstore.KindLens ||
		members[0].Address != *report.Lens.Address || members[0].Artifact.ID != report.Document.ID {
		t.Errorf("the closure of %s, whose comment cites %s, holds %+v; want the lens %s, the retired document beside it",
			rig.OtherIssue, rig.Address, members, *report.Lens.Address)
	}
	var documentState string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select state from graph_nodes where kind = $1 and id = $2`,
		graphstore.KindArtifact, rig.RefKey).Scan(&documentState); err != nil || documentState != graphstore.StateGone {
		t.Errorf("the node of the converted document %s is %q (%v), want it gone", rig.RefKey, documentState, err)
	}

	converted := rig.StoreCounts()
	again, err := rig.Convert(rig.PremortemMap(), false)
	if err != nil {
		t.Fatalf("convert the pre-mortem again: %v", err)
	}
	t.Logf("the second call: %s", again.Summary)
	if !again.AlreadyConverted || again.Lens.Address == nil || *again.Lens.Address != *report.Lens.Address || len(again.Risks) != 0 {
		t.Errorf("the second call answers %+v, want the document already converted into %s", again, *report.Lens.Address)
	}
	if after := rig.StoreCounts(); after != converted {
		t.Errorf("the second call left %v nodes and tuples, want the %v the conversion left", after, converted)
	}
}

func TestThePremortemRouteRefusesAnEntryNamingItsPosition(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	path := "/api/v1/issues/" + rig.Issue + "/artifacts/" + rig.Slug + "/premortem-convert"
	before := rig.StoreCounts()

	withRisk11 := append(rig.PremortemMap(), documents.PremortemEntry{Risk: 11, Checks: []string{}, Reason: "A risk the document lacks."})
	apitest.RequireRefusedNaming(t, "an entry for risk 11", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
		map[string]any{"prevented_by": withRisk11}, "alice"),
		http.StatusBadRequest, "ARTIFACT_INPUT", "prevented_by", "12", "11")
	mistyped := []any{map[string]any{"risk": 0, "checks": []string{}, "reason": "None."}, map[string]any{"risk": "x", "checks": []string{}, "reason": "None."}}
	apitest.RequireRefusedNaming(t, "an entry whose risk is no number", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
		map[string]any{"prevented_by": mistyped}, "alice"),
		http.StatusBadRequest, "ARTIFACT_INPUT", "prevented_by", "2", "risk")
	apitest.RequireRefusedNaming(t, "an entry without its checks", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
		map[string]any{"prevented_by": []any{map[string]any{"risk": 3, "reason": "None."}}}, "alice"),
		http.StatusBadRequest, "ARTIFACT_INPUT", "prevented_by", "1", "3", "checks")
	notJSON := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"prevented_by": [`))
	notJSON.Header.Set("Content-Type", "application/json")
	notJSON.Header.Set("X-Dispatch-User", "alice")
	answered := httptest.NewRecorder()
	rig.Handler.ServeHTTP(answered, notJSON)
	apitest.RequireRefusedNaming(t, "a body that is not JSON", answered, http.StatusBadRequest, "INVALID_JSON")
	if after := rig.StoreCounts(); after != before {
		t.Errorf("the refused calls left %v nodes and tuples, want the %v they found", after, before)
	}

	previewed := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
		map[string]any{"prevented_by": rig.PremortemMap(), "dry_run": true}, "alice")
	if previewed.Code != http.StatusOK {
		t.Fatalf("the dry run: status=%d body=%s", previewed.Code, previewed.Body.String())
	}
	report := apitest.DecodeBody[documents.PremortemReport](t, previewed)
	if !report.DryRun || len(report.Risks) != 11 || report.Lens.Address != nil ||
		!slices.Equal(report.Risks[8].PreventedBy, []string{rig.OtherIssueCheck}) || len(report.Risks[3].PreventedBy) != 0 {
		t.Errorf("the dry run answers %+v", report)
	}
	if after := rig.StoreCounts(); after != before {
		t.Errorf("the dry run left %v nodes and tuples, want the %v it found", after, before)
	}
}

func TestThePremortemRouteCountsItsRetirementsEventOnceItCommits(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	rig := testserver.NewPremortemRigOn(t, testserver.TestServerOptions{Metrics: registry})
	testserver.AwaitSettledDocuments(t, rig.Database)
	path := "/api/v1/issues/" + rig.Issue + "/artifacts/" + rig.Slug + "/premortem-convert"
	t.Cleanup(rig.Deps.Events.Count(registry, rig.Database.Pool))
	beforeRows := apitest.EventTypeRows(t, rig.Database)

	previewed := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, map[string]any{"prevented_by": rig.PremortemMap(), "dry_run": true}, "alice")
	if previewed.Code != http.StatusOK {
		t.Fatalf("the dry run: status=%d body=%s", previewed.Code, previewed.Body.String())
	}
	if rows, counted := apitest.GainedSince(beforeRows, apitest.EventTypeRows(t, rig.Database)), apitest.CommittedCounts(t, registry); len(rows) != 0 || len(counted) != 0 {
		t.Fatalf("the dry run persisted %v and counted %v, want neither after its savepoint rolled back and outer transaction committed", rows, counted)
	}
	converted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, map[string]any{"prevented_by": rig.PremortemMap()}, "alice")
	if converted.Code != http.StatusOK {
		t.Fatalf("the conversion: status=%d body=%s", converted.Code, converted.Body.String())
	}
	if report := apitest.DecodeBody[documents.PremortemReport](t, converted); report.DryRun || report.AlreadyConverted || report.Lens.Address == nil {
		t.Fatalf("the conversion answers %+v, want the document converted", report)
	}
	want := map[string]int64{"document.retired": 1}
	if rows, counted := apitest.GainedSince(beforeRows, apitest.EventTypeRows(t, rig.Database)), apitest.CommittedCounts(t, registry); !maps.Equal(rows, want) || !maps.Equal(counted, want) {
		t.Fatalf("the conversion persisted %v and counted %v, want %v", rows, counted, want)
	}
}

// The conversion retires its document in the running server, so with recipients recorded at the
// commit the retirement's event has them as every other write's has.
func TestTheRetirementOfAConvertedPremortemRecordsItsRecipientsAtTheCommit(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPremortemRigOn(t, testserver.TestServerOptions{RecipientsAtCommit: true})
	testserver.AwaitSettledDocuments(t, rig.Database)
	w := &testserver.AtCommitWorld{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps}
	w.Route(t, rig.Issue, "session:"+apitest.AtCommitRouted)
	since := w.Since(t)
	w.Must(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/artifacts/"+rig.Slug+"/premortem-convert",
		map[string]any{"prevented_by": rig.PremortemMap()}, "alice")

	event := w.Written(t, model.DocumentRetiredEventType, since)
	_, named := w.Describe(t, event)
	if !w.Marked(t, event, named) {
		t.Errorf("%s has no row in event_recipients_written", named)
	}
	if rows := w.RecipientRows(t, event, named); rows[apitest.SessionAddressee(apitest.AtCommitRouted)] != model.RecipientReasonRoute {
		t.Errorf("%s: event_recipients holds %v, want %s with reason %s", named, rows, apitest.AtCommitRouted, model.RecipientReasonRoute)
	}
}

func TestAConversionMapNamingACheckOfAnotherProjectWritesNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	foreign, _ := rig.OtherProjectCheck()
	entries := rig.PremortemMap()
	entries[5].Checks, entries[5].Reason = []string{foreign}, "A check of another project."
	names := []string{graphstore.TuplePreventedBy, foreign, "RSN", "FAR"}
	path := "/api/v1/issues/" + rig.Issue + "/artifacts/" + rig.Slug + "/premortem-convert"
	before := rig.StoreCounts()
	unchanged := func(name string) {
		t.Helper()
		if after := rig.StoreCounts(); after != before {
			t.Errorf("%s left %v nodes and tuples, want the %v it found", name, after, before)
		}
		if moved := rig.Current(graphstore.KindArtifact, rig.RefKey, graphstore.TupleMovedTo); len(moved) != 0 {
			t.Errorf("after %s the document's address moved to %v, want nowhere", name, moved)
		}
		if retirements := rig.Retirements(rig.DocumentID); len(retirements) != 0 ||
			!slices.Contains(testserver.IssueDocumentIDs(t, rig.Handler, rig.Issue), rig.DocumentID) {
			t.Errorf("after %s the document holds the document.retired events %v, or left the issue's list; want it listed and none", name, retirements)
		}
	}

	for _, dryRun := range []bool{true, false} {
		name := fmt.Sprintf("the conversion with dry run %t", dryRun)
		_, err := rig.Convert(entries, dryRun)
		t.Logf("%s: %v", name, err)
		var mapError *documents.PremortemMapError
		if !errors.As(err, &mapError) || !errors.Is(err, graphstore.ErrInvalidPointer) || mapError.Entry != 6 || mapError.Risk != 5 ||
			!graphstoretest.NamesAsAWord(err.Error(), names...) {
			t.Errorf("%s is refused %v, want the store's refusal of entry 6, risk 5, naming %q", name, err, names)
		}
		unchanged(name)

		name = fmt.Sprintf("the route with dry_run %t", dryRun)
		apitest.RequireRefusedNaming(t, name, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
			map[string]any{"prevented_by": entries, "dry_run": dryRun}, "alice"), http.StatusBadRequest, "INVALID_POINTER",
			append([]string{"6", "5"}, names...)...)
		unchanged(name)
	}
}

func TestAPreventionsCheckIsLookedUpWithItsReader(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	foreign, _ := rig.OtherProjectCheck()
	foreignIssue, _, _ := strings.Cut(strings.TrimPrefix(foreign, "dispatch://"), "/")
	absent := refs.BlockRef("dispatch://"+foreignIssue+"/artifact/absent-md", "k7")
	premortem := rig.Invoke(rig.Requirement, graphstore.LensKindPreMortem, "alice", nil)
	riskBody := func(check string) map[string]any {
		return map[string]any{
			"lens": premortem.Address, "heading": "A job runs twice.",
			"early_warning": "Two drainers.", "prevention": "One drainer.", "prevented_by": check,
		}
	}
	written := rig.Post("/risks", riskBody(rig.Check), "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write the risk: status=%d body=%s", written.Code, written.Body.String())
	}
	conversion := func(dryRun bool) func(string) map[string]any {
		return func(check string) map[string]any {
			entries := rig.PremortemMap()
			entries[5].Checks, entries[5].Reason = []string{check}, "One check covers it."
			return map[string]any{"prevented_by": entries, "dry_run": dryRun}
		}
	}
	convertPath := "/artifacts/" + rig.Slug + "/premortem-convert"
	writes := []struct {
		name, path string
		body       func(check string) map[string]any
		refused    int
		code       string
		taken      int
	}{
		{"a risk", "/risks", riskBody, http.StatusNotFound, "NOT_FOUND", http.StatusCreated},
		{"an append", apitest.NodePath(apitest.DecodeBody[issues.RiskWrittenForTest](t, written).Address, "pointers"), func(check string) map[string]any {
			return map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": check}
		}, http.StatusNotFound, "NOT_FOUND", http.StatusOK},
		{"a dry run", convertPath, conversion(true), http.StatusBadRequest, "ARTIFACT_INPUT", http.StatusOK},
		{"a conversion", convertPath, conversion(false), http.StatusBadRequest, "ARTIFACT_INPUT", http.StatusOK},
	}
	setVisibility := func(t *testing.T, visibility string) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "make the other project "+visibility, `
			update projects set owner = 'alice', visibility = $1 where key = (select project_key from issues where key = $2)
		`, visibility, foreignIssue)
	}
	project, _, _ := strings.Cut(rig.Issue, "-")
	token := apitest.MintListingToken(t, rig.Handler, "alice", "lists one project", []string{project})
	for index, write := range writes {
		late := fmt.Sprintf("late-%d", index)
		type lookup struct {
			name, check, held, token string
			whileItWaits             func(t *testing.T)
		}
		refusedAs := func(t *testing.T, lookup lookup) string {
			t.Helper()
			setVisibility(t, "private")
			path, body := "/api/v1/issues/"+rig.Issue+write.path, write.body(lookup.check)
			request := apitest.NewDispatchRequest(t, http.MethodPost, path, body, "bob")
			if lookup.token != "" {
				body["actor"] = map[string]any{"kind": "session", "id": apitest.UnreadableRowSession}
				request = apitest.BrokerRequest(t, http.MethodPost, path, body, "Bearer "+lookup.token, "")
			}
			_, handler, pid := testserver.OneConnectionServerOn(t, rig.Deps, rig.Database.Pool.Config())
			hold := apitest.HoldKeyOwner(t, rig.Database, lookup.held)
			defer hold.Release()
			var answer *httptest.ResponseRecorder
			if lookup.whileItWaits != nil {
				answered := apitest.StartResultRequest(handler, request)
				if early, answeredEarly := storetest.WaitForQueuedBehind(t, hold.Tx, pid, answered); answeredEarly {
					t.Fatalf("%s answered %d %s before it held its issue", write.name, early.Code, early.Body)
				}
				lookup.whileItWaits(t)
				hold.Release()
				answer = testwait.Receive(t, write.name+"'s answer", answered)
			} else {
				answer = apitest.AnsweredAtOnce(t, hold, handler, pid, request, write.name)
			}
			refusal := apitest.RequireRefusedNaming(t, write.name, answer, write.refused, write.code, lookup.check)
			return strings.ReplaceAll(refusal.Error, lookup.check, "<check>")
		}
		want := refusedAs(t, lookup{name: "absent", check: absent, held: foreignIssue})
		lateCheck := refs.BlockRef("dispatch://"+rig.OtherIssue+"/artifact/"+late+"-md", "k9")
		for _, lookup := range []lookup{
			{name: "another reader's", check: foreign, held: foreignIssue},
			{name: "outside its token's projects", check: foreign, held: foreignIssue, token: token},
			{name: "another reader's until the write holds its owners", check: foreign, held: rig.Issue,
				whileItWaits: func(t *testing.T) { setVisibility(t, "public") }},
			{name: "that appears while the write waits", check: lateCheck, held: rig.Issue, whileItWaits: func(t *testing.T) {
				uploaded := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.OtherIssue, late+".md",
					apitest.CheckServing("k9", refs.BlockRef("dispatch://"+rig.OtherIssue+"/spec", "r9")))
				if made := refs.BlockRef("dispatch://"+rig.OtherIssue+"/artifact/"+uploaded.Artifact.Slug, "k9"); made != lateCheck {
					t.Fatalf("the uploaded check is %s, want the %s that the write names", made, lateCheck)
				}
			}},
		} {
			t.Run(write.name+" with a check "+lookup.name, func(t *testing.T) {
				if got := refusedAs(t, lookup); got != want {
					t.Errorf("%s is refused %q, want an absent check's %q", write.name, got, want)
				}
			})
		}
	}
	for _, write := range writes {
		t.Run(write.name+" with a check its reader finds", func(t *testing.T) {
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+write.path, write.body(rig.OtherIssueCheck), "bob")
			_, handler, pid := testserver.OneConnectionServerOn(t, rig.Deps, rig.Database.Pool.Config())
			hold := apitest.HoldKeyOwner(t, rig.Database, rig.OtherIssue)
			defer hold.Release()
			answered := apitest.StartResultRequest(handler, request)
			if early, answeredEarly := storetest.WaitForQueuedBehind(t, hold.Tx, pid, answered); answeredEarly {
				t.Fatalf("%s answered %d %s before it held the check's issue", write.name, early.Code, early.Body)
			}
			hold.Release()
			if answer := testwait.Receive(t, write.name+"'s answer", answered); answer.Code != write.taken {
				t.Errorf("%s answers %d %s, want %d", write.name, answer.Code, answer.Body, write.taken)
			}
		})
	}
}
