package checkapply

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAVerificationBasisHoldsOnlyOnItsBranchWithEveryWordKnown(t *testing.T) {
	t.Parallel()
	checks := []Check{
		{ID: "scoped", When: "before_merge", Branches: []string{"legion/X-a"}, RequiredWords: "scoped-1"},
		{ID: "whole", When: "before_merge", RequiredWords: "whole-1"},
		{ID: "later", When: "after_merge", Branches: []string{"legion/X-a"}, RequiredWords: "later-1"},
		{ID: "scoped", When: "before_merge", Branches: []string{"legion/X-a"}, RequiredWords: "scoped-2", Words: "said-2"},
	}
	basis := VerificationBasis{Artifact: "a1", Branch: "legion/X-a", Sequence: 7}
	if got, want := basis.Of("acme/one", checks).Checks, map[string]string{"scoped": "scoped-2"}; !maps.Equal(got, want) {
		t.Fatalf("the checks on %s = %v, want %v: the named check alone, the later of its two words, no after_merge check", basis.Branch, got, want)
	}
	other := VerificationBasis{Branch: "legion/X"}
	if got, want := other.Of("acme/one", checks).Checks, map[string]string{"whole": "whole-1"}; !maps.Equal(got, want) {
		t.Fatalf("the checks on %s = %v, want %v", other.Branch, got, want)
	}

	basis = basis.Of("acme/one", checks)
	if !basis.On("legion/X-a") || basis.On("legion/X") {
		t.Fatalf("On(%q) = %t and On(%q) = %t, want only the basis's own branch", "legion/X-a", basis.On("legion/X-a"), "legion/X", basis.On("legion/X"))
	}
	unknown := VerificationBasis{Branch: "legion/X-a", Checks: map[string]string{"scoped": "scoped-2", "whole": ""}}
	if unknown.On("legion/X-a") {
		t.Fatalf("a basis with no words for one of its checks holds on its branch: %+v", unknown)
	}

	if !basis.Matches("acme/one", checks) {
		t.Fatalf("the checks the basis was taken from do not match it: %+v", basis)
	}
	unscopedEdit := append([]Check(nil), checks...)
	unscopedEdit[1].RequiredWords = "whole-2"
	if !basis.Matches("acme/one", unscopedEdit) {
		t.Fatal("an edit of a check that does not apply to the basis's branch changed its match")
	}
	scopedEdit := append([]Check(nil), checks...)
	scopedEdit[3].RequiredWords, scopedEdit[3].Words = "scoped-3", "said-3"
	if basis.Matches("acme/one", scopedEdit) {
		t.Fatal("an edit of the words of an applicable check still matches the basis")
	}
	respelled := append([]Check(nil), checks...)
	respelled[3].RequiredWords = "scoped-2 in another spelling"
	if !basis.Matches("acme/one", respelled) {
		t.Fatal("a check with the same words in another spelling does not match the basis")
	}
	recordedBefore := VerificationBasis{Branch: basis.Branch, Checks: basis.Checks}
	if !recordedBefore.Matches("acme/one", checks) || recordedBefore.Matches("acme/one", respelled) {
		t.Fatal("a basis that holds no Words does not compare the spelling alone")
	}
	added := append(append([]Check(nil), checks...), Check{ID: "extra", When: "before_merge", Branches: []string{"legion/X-a"}, RequiredWords: "extra-1"})
	if basis.Matches("acme/one", added) {
		t.Fatal("a check newly applicable to the basis's branch still matches the basis")
	}
	if basis.Matches("acme/two", []Check{{ID: "scoped", When: "before_merge", CIRepo: "acme/one", Branches: []string{"legion/X-a"}, RequiredWords: "scoped-2"}}) {
		t.Fatal("a check kept to another repository matches the basis in this one")
	}

	for _, row := range []struct {
		check Check
		want  bool
	}{
		{check: Check{ID: "scoped", RequiredWords: "scoped-2"}, want: true},
		{check: Check{ID: "scoped", RequiredWords: "scoped-1", Words: "said-2"}, want: true},
		{check: Check{ID: "scoped", RequiredWords: "scoped-1", Words: "said-1"}},
		{check: Check{ID: "scoped", RequiredWords: "scoped-1"}},
		{check: Check{ID: "scoped", RequiredWords: ""}},
		{check: Check{ID: "missing", RequiredWords: ""}},
		{check: Check{ID: "missing", RequiredWords: "scoped-2"}},
	} {
		if got := basis.Proves(row.check); got != row.want {
			t.Errorf("Proves(%+v) = %t, want %t", row.check, got, row.want)
		}
	}
}

func TestTheWordsOfACheckDoNotDependOnItsSpelling(t *testing.T) {
	t.Parallel()
	blocks := func(codec doctext.Codec, markdown string) []*pmdoc.Node {
		t.Helper()
		readings, err := codec.Read(t.Context(), []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole}})
		if err != nil || readings[0].Refused != nil || len(readings[0].Blocks) != 1 {
			t.Fatalf("read %q: %d blocks, refused %v, error %v; want one check", markdown, len(readings[0].Blocks), readings[0].Refused, err)
		}
		return readings[0].Blocks
	}
	const check = ":::check{#k1 run=\"go test\" branches=\"work\"}\nThe server answers [x] and **y**.\n:::\n"
	written := blocks(doctext.Go(), check)
	words := Words(written[0])
	for _, codec := range []doctext.Codec{doctext.Go(), doctexttest.Respelled()} {
		writings, err := codec.Write(t.Context(), []doctext.Run{{Blocks: written, Place: doctext.Whole}})
		if err != nil || writings[0].Refused != nil {
			t.Fatalf("writer %d: refused %v, error %v", codec.Writer(), writings[0].Refused, err)
		}
		if got := Words(blocks(codec, writings[0].Markdown)[0]); got != words {
			t.Errorf("the words of %q by writer %d are %s, want %s", writings[0].Markdown, codec.Writer(), got, words)
		}
	}
	for _, row := range []struct {
		name, find, with string
		same             bool
	}{
		{name: "another spelling", find: "[x] and **y**.", with: `\[x\] and __y__\.`, same: true},
		{name: "other branches", find: `branches="work"`, with: `branches="other"`, same: true},
		{name: "no branches", find: ` branches="work"`, with: "", same: true},
		{name: "another word", find: "answers", with: "refuses"},
		{name: "a word no longer bold", find: "**y**", with: "y"},
		{name: "another command", find: `run="go test"`, with: `run="go vet"`},
	} {
		changed := strings.Replace(check, row.find, row.with, 1)
		if changed == check {
			t.Fatalf("%s: the check holds no %q", row.name, row.find)
		}
		if got := Words(blocks(doctext.Go(), changed)[0]) == words; got != row.same {
			t.Errorf("%s: the same words %t, want %t", row.name, got, row.same)
		}
	}
}
