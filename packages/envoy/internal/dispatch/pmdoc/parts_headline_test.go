package pmdoc

import (
	"strings"
	"testing"
)

// split is source with each `.`, `:` or `/` between two letters or digits written as a space, as
// the page statement writes it (searchSentinelLateralSQL in internal/dispatch/api/search.go).
func split(source string) string {
	out := []byte(source)
	alnum := func(at int) bool {
		if at < 0 || at >= len(out) {
			return false
		}
		return out[at] >= '0' && out[at] <= '9' || out[at] >= 'a' && out[at] <= 'z' || out[at] >= 'A' && out[at] <= 'Z'
	}
	for at, char := range out {
		if (char == '.' || char == ':' || char == '/') && alnum(at-1) && alnum(at+1) {
			out[at] = ' '
		}
	}
	return string(out)
}

// split counts an ASCII letter or digit on each side, where the page statement's `[[:alnum:]]`
// under en_US.utf8 counts a letter of any script, so a source holding `日本語.テキスト` or `é.ü` is
// split here where SQL splits it and here alone where it does not. No row below writes one.
//
// PartsHeadline writes the headline ts_headline cut from the split text as ts_headline would write
// it for the source: the separators the split put back, each tag of the source as one space, and
// the sentinels where the headline holds them. A tag in the cut is the case SearchSnippet cannot
// place otherwise, since it reads no headline that holds a byte of a tag, and the source then
// reaches the reader as the raw cut, unwidened and able to start inside a link. It answers no
// headline, so the first one stands, where the texts differ in length, where the cut stands
// nowhere in the split text's view, where the parser reads different tags in the two texts, and
// where a sentinel is empty.
//
// Negative controls, each seen failing: a version that copies the source's own bytes over the
// cut's range answers `<b>` in full for the tag rows, which SearchSnippet cannot place; one that
// reads the split text's tags alone answers the two angled rows with the source's bytes written
// over by the view's spaces.
func TestPartsHeadline(t *testing.T) {
	t.Parallel()
	const start, stop = "\ue000", "\ue001"
	mark := func(text string) string { return start + text + stop }
	for name, row := range map[string]struct {
		source, headline, want string
		ok                     bool
	}{
		"a dotted name": {
			source:   "Refit R:DS-wq-queue.slub-flushwq-fallible.1 now",
			headline: "Refit R DS-wq-queue " + mark("slub") + "-flushwq-fallible 1 now",
			want:     "Refit R:DS-wq-queue." + mark("slub") + "-flushwq-fallible.1 now",
			ok:       true,
		},
		// The substitution starts a tag's attributes with the space it writes, so the split holds
		// a tag where the source holds none. Its view writes one space for bytes the source
		// writes in full, so no range of the source stands for the cut, and the first headline
		// must stand.
		"a split that makes a tag of an angled path": {
			source:   "Clone <org/repo> and read search.go now",
			headline: "Clone   and read " + mark("search") + " go now",
		},
		"a split that makes a tag of an angled URL": {
			source:   "Open <www.example.com/path> and read search.go now",
			headline: "Open   and read " + mark("search") + " go now",
		},
		"a path beside a tag": {
			source:   "See <b>packages/envoy/internal/search.go</b> now",
			headline: "See  packages envoy internal " + mark("search") + " go  now",
			want:     "See  packages/envoy/internal/" + mark("search") + ".go  now",
			ok:       true,
		},
		"a tag before the cut": {
			source:   "A <br> then users:read.email here",
			headline: "A   then users " + mark("read") + " email here",
			want:     "A   then users:" + mark("read") + ".email here",
			ok:       true,
		},
		"a comment tag holding the words": {
			source:   "Note <!-- see users:read.email --> and users:read.email again",
			headline: "Note   and users " + mark("read") + " email again",
			want:     "Note   and users:" + mark("read") + ".email again",
			ok:       true,
		},
		// The ASCII separators alone are split here; `日本語.テキスト` stands as the source writes it,
		// where SQL would split it too (the helper's note above).
		"multibyte text before the name": {
			source:   "Prüfe café: packages/envoy/search.go für 日本語.テキスト",
			headline: "Prüfe café: packages envoy " + mark("search") + " go für 日本語.テキスト",
			want:     "Prüfe café: packages/envoy/" + mark("search") + ".go für 日本語.テキスト",
			ok:       true,
		},
		"a cut that stands nowhere": {
			source:   "See packages/envoy/search.go now",
			headline: "See other " + mark("words") + " here",
		},
		"texts of different lengths": {
			source:   "short",
			headline: "a much longer " + mark("headline") + " indeed",
		},
		"a headline of sentinels alone": {
			source:   "See packages/envoy/search.go now",
			headline: start + stop,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			from := split(row.source)
			if name == "texts of different lengths" {
				from = "a much longer split text than the source"
			}
			got, ok := PartsHeadline(row.headline, from, row.source, start, stop)
			if ok != row.ok {
				t.Fatalf("PartsHeadline(%q, …) answered ok %v, want %v (answer %q)", row.headline, ok, row.ok, got)
			}
			if ok && got != row.want {
				t.Errorf("PartsHeadline(%q, …) = %q, want %q", row.headline, got, row.want)
			}
		})
	}
	t.Run("an empty sentinel", func(t *testing.T) {
		t.Parallel()
		source := "See packages/envoy/search.go now"
		if _, ok := PartsHeadline("See packages envoy "+mark("search")+" go now", split(source), source, "", stop); ok {
			t.Error("PartsHeadline answered a headline for an empty start sentinel; want none")
		}
	})
}

// A headline PartsHeadline wrote for a source whose cut holds a tag is one SearchSnippet sets back
// into that source: the snippet holds the marked word and the whole of the link the cut began
// inside, since the placement widens the cut to the link's own text.
//
// Negative control: the version that copied the source's own bytes answers the tag in full,
// SearchSnippet places it nowhere, and its snippet is the cut alone, starting inside the link.
func TestPartsHeadlineIsSetBackIntoASourceHoldingATag(t *testing.T) {
	t.Parallel()
	const start, stop = "\ue000", "\ue001"
	source := "The reviewer flagged [the bold claim in the change notes](https://example.com/x) about " +
		"packages/envoy/internal/search.go and <b>asked</b> us to look again."
	headline := "notes](https://example com x) about packages envoy internal " +
		start + "search" + stop + " go and  asked  us"
	placed, ok := PartsHeadline(headline, split(source), source, start, stop)
	if !ok {
		t.Fatal("PartsHeadline answered no headline for a cut holding a tag")
	}
	if strings.Contains(placed, "<b>") {
		t.Errorf("the headline holds the tag in full: %q", placed)
	}
	// The snippet keeps the sentinels; api's markSnippet writes them as <mark> afterwards.
	snippet := SearchSnippet(placed, source, start, stop, DisplayBody).Markdown
	if !strings.Contains(snippet, start+"search"+stop) {
		t.Errorf("the snippet marks no search: %q", snippet)
	}
	if !strings.Contains(snippet, "[the bold claim in the change notes](https://example.com/x)") {
		t.Errorf("the snippet does not widen the cut to the link's whole text: %q", snippet)
	}
	if strings.HasPrefix(snippet, "notes](") {
		t.Errorf("the snippet starts inside the link: %q", snippet)
	}
}
