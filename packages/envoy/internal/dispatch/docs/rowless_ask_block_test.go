package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAVersionWrittenOnAFleetOfOneBuildHoldsNoneOfTheEightOnABlockWithNoAskRowThatIsNoCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const head = "# Spec\n\n:::requirement{#r1}\nThe corpus is written once.\n:::\n"
	const rowless = "q-closed"
	const retitled = "Spec, retitled once the fleet is one build"
	issue := newSpecIssue(t, head)
	alice := connectBrowser(t, newTestServer(t, issue.service).URL, issue.spec, "alice")
	if _, err := issue.database.Pool.Exec(ctx, `update issues set closed_at = now() + interval '1 minute' where key = 'DOC-1'`); err != nil {
		t.Fatalf("close DOC-1 in the database alone: %v", err)
	}
	editAsBrowser(t, issue.service, issue.spec, alice, head+"\n:::ask{#"+rowless+" urgency=\"med\" multiple=\"false\"}\nWas this asked after the close?\n:::\n")
	settleCurrentGeneration(t, issue.service, issue.spec)
	writeBlockState(t, issue.service, issue.spec, rowless, pmdoc.AskStateResolved)
	storeLiveTextAsTheLatestVersion(t, issue.service, issue.spec)
	if settled := openerOf(issue.latest(issue.spec), rowless); !strings.Contains(settled, `state="resolved"`) {
		t.Fatalf("the version holds alice's block as %q, want it resolved, as an earlier release's settlement saved it", settled)
	}
	if rows := askRowCount(t, issue.service, issue.spec, rowless); rows != 0 {
		t.Fatalf("alice's block has %d ask rows, want none", rows)
	}
	typeOverRecorded(t, issue.service, issue.spec, alice, "Spec", retitled)
	waitFor(t, roomWait(t), "the spec's room to take alice's keystroke", func() bool {
		return strings.Contains(residentRoomMarkdown(t, issue.service, issue.spec), retitled)
	})
	waitForLandedAppends(t, issue.service, issue.spec)

	before := latestVersionNumber(t, issue.service, issue.spec)
	if _, err := commentAnchor(issue.service, issue.spec, "c1", "The corpus is written once.", model.Actor{Kind: "user", ID: "bob"}); err != nil {
		t.Fatalf("bob's comment on the closed issue: %v", err)
	}
	rows, err := issue.database.Pool.Query(ctx, `
		select number, markdown from artifact_versions where artifact_id = $1 and number > $2 order by number
	`, issue.spec, before)
	if err != nil {
		t.Fatalf("read the versions of the spec past %d: %v", before, err)
	}
	written := 0
	for rows.Next() {
		var number int
		var markdown string
		if err := rows.Scan(&number, &markdown); err != nil {
			t.Fatal(err)
		}
		written++
		if !strings.Contains(markdown, retitled) {
			t.Errorf("version %d of the spec reads:\n%s\nwant alice's keystroke in it, which the store holds", number, markdown)
		}
		if held := blocksHoldingNoneOfTheEight(t, fmt.Sprintf("version %d of the spec bob's comment pinned", number), markdown, rowless); held != 1 {
			t.Errorf("version %d of the spec holds %d blocks %s, want alice's one; it reads:\n%s", number, held, rowless, markdown)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if written != 1 {
		t.Fatalf("bob's comment left %d versions of the spec past %d, want the one its anchor pins", written, before)
	}
}

func blocksHoldingNoneOfTheEight(t *testing.T, what, markdown, id string) int {
	t.Helper()
	held := 0
	for _, line := range strings.Split(markdown, "\n") {
		kind, attrs, opens := pmdoc.ParseTypedDirectiveOpen(strings.TrimLeft(line, " \t>"))
		if !opens || kind != "ask" || attrs[pmdoc.BlockIDAttr] != id {
			continue
		}
		held++
		for _, name := range pmdoc.ServerAttributes("ask") {
			if value, holds := attrs[name]; holds {
				t.Errorf("%s holds %s=%v on the block with no ask row that is no copy:\n%s\nwant none of the eight; it reads:\n%s",
					what, name, value, line, markdown)
			}
		}
	}
	return held
}

func openerOf(markdown, id string) string {
	start := strings.Index(markdown, "ask{#"+id+" ")
	if start < 0 {
		return ""
	}
	end := strings.Index(markdown[start:], "\n")
	if end < 0 {
		return markdown[start:]
	}
	return markdown[start : start+end]
}
