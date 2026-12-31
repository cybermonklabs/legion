package upkeep_test

import (
	"crypto/sha256"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

// A mark that waits on a version keeps that version's text when the version pass stores the
// version as a delta and a delete then removes its row, and the demotion itself marks nothing.
func TestAWaitingMarkGivesTheTextOfAVersionDemotedAndThenDeleted(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	x := f.create(t, "X", "The first text of X.\n")
	drain(t, w, f)

	const marked, newer = "The text that the mark waits on.\n", "The newer text of X.\n"
	f.upload(t, x.Key, "spec.md", marked)
	f.upload(t, x.Key, "spec.md", newer)
	marks := func() int {
		return number(t, f, `select count(*) from search_upkeep_marks where source = any($1) and key = $2`, upkeep.OwnSources, x.Key)
	}
	waiting := marks()
	id := textAt(t, f, `select id::text from artifact_versions where artifact_id = $1 and markdown = $2`, x.PrimaryArtifactID, marked)
	base := number(t, f, `select max(number) from artifact_versions where artifact_id = $1`, x.PrimaryArtifactID)
	sum := sha256.Sum256([]byte(marked))
	exec(t, f.Pool, versions.DemoteStatement, id, base, string(versions.Encode(newer, marked)), sum[:], len(marked))
	if n := number(t, f, `select count(*) from artifact_versions where id = $1::uuid and markdown is null`, id); n != 1 {
		t.Fatalf("%d rows of the marked version are deltas, want 1", n)
	}
	if got := marks(); got != waiting {
		t.Errorf("%d marks wait after the demotion, want the %d before it: a demotion changes no text", got, waiting)
	}
	exec(t, f.Pool, `delete from artifact_versions where id = $1::uuid`, id)

	tx, err := f.Pool.Begin(t.Context())
	must(t, err)
	defer func() { _ = tx.Rollback(t.Context()) }()
	states, err := upkeep.ReadIssueTextStates(t.Context(), tx, []string{x.Key}, upkeep.IssueTextReadOptions{Texts: true})
	must(t, err)
	var texts []string
	for _, mark := range states[x.Key].Marks {
		if mark.Text != nil {
			texts = append(texts, *mark.Text)
		}
	}
	if !strings.Contains(strings.Join(texts, "\x00"), strings.TrimSpace(marked)) {
		t.Errorf("no waiting mark of X gives the text of the deleted version; the marks give %q", texts)
	}
	must(t, tx.Rollback(t.Context()))
	drain(t, w, f)
	if n := marks(); n != 0 {
		t.Errorf("%d marks of X wait after the upkeep ran again, want none", n)
	}
}
