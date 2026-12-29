package rolelease_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func link(session, replaced string) rolelease.Link {
	return rolelease.Link{Session: session, Replaced: replaced, Principal: "ann", Owner: "daemon-1", At: ago(24 * time.Hour)}
}

func TestLinksAreReadWholeOrNotAtAll(t *testing.T) {
	good, ownerless := link("s2", "s1"), link("s2", "s1")
	ownerless.Owner = ""
	codec(t, rolelease.EncodeLink, func(raw []byte) (rolelease.Link, error) { return rolelease.DecodeLink("link.s2.s1", raw) },
		[]rolelease.Link{good, ownerless},
		map[string]rolelease.Link{
			"nothing":                    {},
			"to itself":                  link("s1", "s1"),
			"no principal":               {Session: "s2", Replaced: "s1", At: now},
			"no time":                    {Session: "s2", Replaced: "s1", Principal: "ann"},
			"a pattern":                  link("s2", "*"),
			"an owner that names no key": {Session: "s2", Replaced: "s1", Principal: "ann", Owner: "daemon.*", At: now},
		})
	if good.Key() != "link.s2.s1" || rolelease.LinksOf("s2") != "link.s2.*" {
		t.Errorf("the keys are %q and %q", good.Key(), rolelease.LinksOf("s2"))
	}
	raw, err := rolelease.EncodeLink(good)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := rolelease.DecodeLink("link.s3.s1", raw); !errors.Is(err, rolelease.ErrUnreadable) {
		t.Errorf("the link of another session is read as %+v, %v", l, err)
	}
	for age, over := range map[time.Duration]bool{30*24*time.Hour - 1: false, 30 * 24 * time.Hour: true} {
		if l := (rolelease.Link{At: ago(age)}); l.Over(now) != over {
			t.Errorf("a link of %v is over: %v", age, !over)
		}
	}
}

func TestTheWholeChain(t *testing.T) {
	bobs := link("s3", "s2")
	bobs.Principal = "bob"
	old := link("s3", "s2")
	old.At = ago(30 * 24 * time.Hour)
	asBob := link("s4", "s3")
	asBob.Principal, asBob.At = "bob", ago(48*time.Hour)
	for _, row := range []struct {
		what  string
		links []rolelease.Link
		want  []string
	}{
		{"it replaced nobody", nil, nil},
		{"three behind it", []rolelease.Link{link("s4", "s3"), link("s3", "s2"), link("s2", "s1")}, []string{"s3", "s2", "s1"}},
		{"another person's session in between", []rolelease.Link{link("s4", "s3"), bobs, link("s2", "s1")}, []string{"s3"}},
		{"it was another person's before", []rolelease.Link{asBob, link("s4", "s2"), link("s3", "s0"), link("s2", "s1")}, []string{"s2", "s1"}},
		{"a link that is over", []rolelease.Link{link("s4", "s3"), old, link("s2", "s1")}, []string{"s3"}},
		{"two that replaced each other", []rolelease.Link{link("s4", "s3"), link("s3", "s4"), link("s3", "s2")}, []string{"s3", "s2"}},
		{"two behind one, with one behind both", []rolelease.Link{link("s4", "s3"), link("s4", "s2"), link("s3", "s1"), link("s2", "s1")}, []string{"s3", "s1", "s2"}},
	} {
		chain, err := rolelease.Chain("s4", now, func(session string) ([]rolelease.Link, error) {
			return slices.DeleteFunc(slices.Clone(row.links), func(l rolelease.Link) bool { return l.Session != session }), nil
		})
		var got []string
		for _, l := range chain {
			got = append(got, l.Replaced)
		}
		if err != nil || !slices.Equal(got, row.want) {
			t.Errorf("%s: %v, %v", row.what, got, err)
		}
	}
	lost := errors.New("no answer")
	if chain, err := rolelease.Chain("s4", now, func(session string) ([]rolelease.Link, error) {
		if session == "s4" {
			return []rolelease.Link{link("s4", "s3")}, nil
		}
		return nil, lost
	}); !errors.Is(err, lost) || chain != nil {
		t.Errorf("a chain that could not be read to its end is %v, %v", chain, err)
	}
}
