package mentions

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// twoOrigins is a Dispatch that answers at a canonical origin and at a second served address.
var twoOrigins = text.NewOrigins("https://a.example.test", "https://b.example.test")

// A dashboard URL of either origin a Dispatch answers at is the reference its `dispatch://` form
// is: an issue page names the issue, and a spec page's block fragment names the block, whichever
// origin wrote the link. Every reader takes the same origins: text.Extract, text.ParseRef and Mentions.
func TestADashboardURLOfEitherOriginIsAReference(t *testing.T) {
	for _, tc := range []struct {
		dispatch string
		pages    []string
	}{
		{"dispatch://ABC-1", []string{"https://a.example.test/issues/ABC-1", "https://b.example.test/issues/ABC-1"}},
		{"dispatch://ABC-1/spec#b-x", []string{"https://a.example.test/issues/ABC-1/spec#b-x", "https://b.example.test/issues/ABC-1/spec#b-x"}},
	} {
		want := text.Extract(tc.dispatch, twoOrigins)
		if len(want) != 1 || want[0].Kind == "url" {
			t.Fatalf("Extract(%q) = %+v, want one reference", tc.dispatch, want)
		}
		for _, page := range tc.pages {
			if got := text.Extract("see "+page+" now", twoOrigins); !reflect.DeepEqual(got, want) {
				t.Errorf("Extract(%q) = %+v, want %+v, as %s reads", page, got, want, tc.dispatch)
			}
			if got, ok := text.ParseRef(page, twoOrigins); !ok || !reflect.DeepEqual(got, want[0]) {
				t.Errorf("ParseRef(%q) = %+v, %t; want %+v", page, got, ok, want[0])
			}
			located, err := Mentions(page, twoOrigins, nil)
			if err != nil || len(located) != 1 || !reflect.DeepEqual(located[0].Ref, want[0]) {
				t.Errorf("Mentions(%q) = %+v, %v; want %+v", page, located, err, want[0])
			}
		}
	}
}

// A head cut (HeadRefs: an Inbox subject, a candidate's first line, an excerpt) reads the server's
// list too: a cut that falls inside a link at the canonical, a served or a former address moves
// back before the link, as one inside any reference does, and a cut inside a link at another
// address is a cut by length, since that link names nothing Dispatch holds.
func TestAHeadCutKeepsALinkAtAServedOrFormerAddressWhole(t *testing.T) {
	origins := text.ServerOrigins("https://a.example.test", []string{"https://b.example.test"}, []string{"https://old.example.test"})
	const limit = 30
	for page, reference := range map[string]bool{
		"https://a.example.test/issues/ABC-1234":     true,
		"https://b.example.test/issues/ABC-1234":     true,
		"https://old.example.test/issues/ABC-1234":   true,
		"https://other.example.test/issues/ABC-1234": false,
	} {
		value := "see " + page + " now"
		want := text.HeadRunes(value, limit-1) + "…"
		if reference {
			want = "see…"
		}
		if got := HeadRefs(value, limit, "…", origins); got != want {
			t.Errorf("HeadRefs(%q, %d) = %q, want %q", value, limit, got, want)
		}
	}
}
