package legionfacts

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// treeRootOf is the issue nothing stands above that the links climb to from key (projectLinks).
func treeRootOf(links map[string]string, key string) string {
	for seen := map[string]bool{}; links[key] != "" && !seen[key]; {
		seen[key] = true
		key = links[key]
	}
	return key
}

// heldTree is two processes of one stamped release over one history: the holder, which has just
// computed the tree of open after an observation of it and so keeps that tree's inputs, and the
// other process, whose next pass comes after the holder's page as the one that found the lease held
// does. elsewhere is an open issue of another tree, which a case writes to.
type heldTree struct {
	holder, other   *consumer
	open, elsewhere string
}

// newHeldTree seeds the history, runs the holder's whole read and the pass that reads its change
// rows, starts the other process with its first pass, and has the holder compute open's tree after
// an observation of open, so the holder's last committed page is the one that computed it.
func newHeldTree(t *testing.T) heldTree {
	t.Helper()
	seeded := seed(t, 2)
	held := heldTree{holder: startConsumer(seeded, stampedTestBuild, seeded.now), open: seeded.fixture.Open[0]}
	held.holder.pass(t)
	held.holder.pass(t)
	held.other = startConsumer(seeded, stampedTestBuild, seeded.now)
	held.other.pass(t)
	links := projectLinks(t, seeded.database.Pool, seeded.fixture.Project)
	for _, key := range seeded.fixture.Open {
		if treeRootOf(links, key) != treeRootOf(links, held.open) {
			held.elsewhere = key
			break
		}
	}
	if held.elsewhere == "" {
		t.Fatalf("no open issue of %v stands in a tree other than %s's", seeded.fixture.Open, held.open)
	}
	held.holder.at = held.holder.at.Add(time.Minute)
	held.holder.observe(t, held.open, legion.FieldPhase, legion.PhaseTesting, held.holder.at.Add(-time.Second))
	if changed := held.holder.pass(t); !slices.Contains(changed, held.open) {
		t.Fatalf("the holder's pass after an observation of %s changed %v, which does not hold it", held.open, changed)
	}
	return held
}

// otherPage runs the other process's pass a moment after the holder's, traced, and fails the test
// unless it read a page: its cursor rows stand other than they stood, the change cursor among them
// moved past the change rows the holder's write appended. It answers the keys it changed.
func (h heldTree) otherPage(t *testing.T) []string {
	t.Helper()
	h.other.at = h.holder.at.Add(time.Second)
	before := h.other.cursors(t)
	_, changed := tracedPass(t, h.other)
	after := h.other.cursors(t)
	if sameCursorRows(after, before) || after[changesCursor].position <= before[changesCursor].position {
		t.Fatalf("the other process's pass left the change cursor at %d, where it stood at %d, so it read no page past the holder's change rows",
			after[changesCursor].position, before[changesCursor].position)
	}
	return changed
}

// holderReadsCold runs the holder's pass after a second observation of open, traced, and answers
// whether it read the whole observations of a scope holding open (keyedReads[0]): the read a
// computation sends of an issue whose inputs it does not keep.
func (h heldTree) holderReadsCold(t *testing.T) bool {
	t.Helper()
	h.holder.at = h.holder.at.Add(time.Minute)
	h.holder.observe(t, h.open, legion.FieldPhase, legion.PhaseReviewing, h.holder.at.Add(-time.Second))
	statements, changed := tracedPass(t, h.holder)
	if !slices.Contains(changed, h.open) {
		t.Fatalf("the holder's pass after a second observation of %s changed %v, which does not hold it", h.open, changed)
	}
	for _, statement := range statements {
		if keyedReads[0].is(compactSQL(statement.SQL)) && slices.Contains(scopeKeys(t, keyedReads[0].name, statement), h.open) {
			return true
		}
	}
	return false
}

// TestAProcessKeepsItsInputsAcrossAnotherProcesssPageThatMovedNothing: the other process's pass
// after the holder's page reads a page of the change log alone, the change rows the holder's write
// appended, and moves no event, no observation, no change of a pull request and no whole read of a
// project; the holder's next page finds the cursor rows the other page wrote, judges that page quiet
// (quietSince) and keeps its inputs, so its next computation of open's tree reads no whole
// observations of it.
func TestAProcessKeepsItsInputsAcrossAnotherProcesssPageThatMovedNothing(t *testing.T) {
	held := newHeldTree(t)
	if changed := held.otherPage(t); len(changed) != 0 {
		t.Fatalf("the other process's page over the holder's change rows changed %v, so it moved an input", changed)
	}
	if held.holderReadsCold(t) {
		t.Errorf("the holder read the whole observations of %s's tree after the other process's page moved nothing, so it forgot inputs nothing moved", held.open)
	}
}

// TestAProcessForgetsItsInputsAfterAnotherProcesssPageMovedAnInput: where the other process's page
// moved an input, of a tree other than the one the holder keeps, the holder forgets everything it
// keeps and its next computation of open's tree reads it cold, the whole observations of it: the
// holder never heard which issues that page's rows named. Each case writes one input before the
// other process's pass:
//
//   - an observation of an issue of another tree, which the other page reads and computes;
//   - an event of that issue;
//   - a pull request merged on that issue, a change of the kind the consumer reads;
//   - the project's record of its whole read deleted, so the other page reads the project whole;
//   - a process of another stamped build in the registry, so the other page finds a roll.
func TestAProcessForgetsItsInputsAfterAnotherProcesssPageMovedAnInput(t *testing.T) {
	for _, step := range []struct {
		name  string
		write func(t *testing.T, held heldTree)
	}{
		{"an observation of another tree", func(t *testing.T, held heldTree) {
			held.other.observe(t, held.elsewhere, legion.FieldPhase, legion.PhaseTesting, held.holder.at)
		}},
		{"an event of another tree", func(t *testing.T, held heldTree) {
			held.other.writeEvent(t, held.elsewhere, "implementer", "issue.updated", `{"status":"in_progress"}`, held.holder.at)
		}},
		{"a pull request merged on another tree", func(t *testing.T, held heldTree) {
			held.other.exec(t, "merge a pull request of "+held.elsewhere, `
				insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
				values ('cybermonklabs/legion', 9301, 'A pull request', 'https://example.test/pull/9301', 'alice', $1, $2, $3)
			`, held.holder.at.Add(-time.Hour), held.holder.at.Add(-30*time.Second), held.elsewhere)
		}},
		{"the project read whole", func(t *testing.T, held heldTree) {
			held.other.exec(t, "delete the project's record of its whole read",
				`delete from issue_facts_computed where project_key = $1`, held.other.fixture.Project)
		}},
		{"a roll", func(t *testing.T, held heldTree) {
			register(t, held.other, previousRelease)
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			held := newHeldTree(t)
			step.write(t, held)
			held.otherPage(t)
			if !held.holderReadsCold(t) {
				t.Errorf("after the other process's page read %s, the holder computed %s's tree from the inputs it kept", step.name, held.open)
			}
		})
	}
}
