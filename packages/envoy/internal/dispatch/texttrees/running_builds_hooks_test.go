//go:build testhooks

package texttrees

import (
	"encoding/json"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAReadTakesNoBuildThatRunsSinceAnEarlierInstallOfItsSchema(t *testing.T) {
	built := pmdoc.ServedSchema()
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	first := pmdoc.ServedSchema()
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	between := pmdoc.ServedSchema()
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	again := pmdoc.ServedSchema()

	if first.Digest() != again.Digest() || first.Digest() == between.Digest() {
		t.Fatalf("the installs give the digests %s, %s and %s (built %s), want the first and the last alike", first.Digest(), between.Digest(), again.Digest(), built.Digest())
	}
	if runningUnder(first, "A text.") == runningUnder(again, "A text.") {
		t.Fatal("a read after the third install shares a build that began before the second one")
	}

	synctest.Test(t, func(t *testing.T) {
		const text = "A text that two reads draw at once."
		running, proceed := json.RawMessage(`"the running build"`), make(chan struct{})
		go func() {
			_, _, _ = latestBuilds.Do(runningUnder(again, text), func() (any, error) {
				<-proceed
				return running, nil
			})
		}()
		synctest.Wait()
		var built json.RawMessage
		go func() { built = BuildUnder(again, pmdoc.TextSum(text), text, pmdoc.DisplayLatest) }()
		synctest.Wait()
		close(proceed)
		synctest.Wait()
		if string(built) != string(running) {
			t.Errorf("a read beside a build of its text under its schema draws %s, want the running build's %s", built, running)
		}
	})
}
