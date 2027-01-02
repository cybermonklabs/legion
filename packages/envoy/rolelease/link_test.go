package rolelease_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func link(session, replaced string) rolelease.Link {
	return rolelease.Link{Session: session, Replaced: replaced, Principal: "ann", At: ago(24 * time.Hour)}
}

func TestLinksAreReadWholeOrNotAtAll(t *testing.T) {
	good := link("s2", "s1")
	codec(t, rolelease.EncodeLink, func(raw []byte) (rolelease.Link, error) { return rolelease.DecodeLink("link.s2.s1", raw) },
		[]rolelease.Link{good},
		map[string]rolelease.Link{
			"nothing":      {},
			"to itself":    link("s1", "s1"),
			"no principal": {Session: "s2", Replaced: "s1", At: now},
			"no time":      {Session: "s2", Replaced: "s1", Principal: "ann"},
			"a pattern":    link("s2", "*"),
		})
	if good.Key() != "link.s2.s1" || rolelease.LinksOf("s2") != "link.s2.*" || rolelease.LinksTo("s1") != "link.*.s1" {
		t.Errorf("the keys are %q, %q and %q", good.Key(), rolelease.LinksOf("s2"), rolelease.LinksTo("s1"))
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

func TestEverySessionThatReplacedOne(t *testing.T) {
	bobs := link("s3", "s2")
	bobs.Principal = "bob"
	old := link("s3", "s2")
	old.At = ago(30 * 24 * time.Hour)
	for _, row := range []struct {
		what  string
		links []rolelease.Link
		want  []string
	}{
		{"nobody replaced it", []rolelease.Link{link("s1", "s0")}, nil},
		{"three after it", []rolelease.Link{link("s2", "s1"), link("s3", "s2"), link("s4", "s3")}, []string{"s2", "s3", "s4"}},
		{"two after it, each with one after that", []rolelease.Link{link("s2", "s1"), link("s5", "s1"), link("s3", "s2"), link("s6", "s5")}, []string{"s2", "s3", "s5", "s6"}},
		{"two after it that one replaced", []rolelease.Link{link("s2", "s1"), link("s5", "s1"), link("s3", "s2"), link("s3", "s5")}, []string{"s2", "s3", "s5"}},
		{"another person's session in between", []rolelease.Link{link("s2", "s1"), bobs, link("s4", "s3")}, []string{"s2"}},
		{"a link that is over", []rolelease.Link{link("s2", "s1"), old, link("s4", "s3")}, []string{"s2"}},
		{"it took its role back", []rolelease.Link{link("s2", "s1"), link("s1", "s2")}, []string{"s2"}},
	} {
		after, err := rolelease.ReplacedBy("s1", now, func(replaced string) ([]rolelease.Link, error) {
			return slices.DeleteFunc(slices.Clone(row.links), func(l rolelease.Link) bool { return l.Replaced != replaced }), nil
		})
		var got []string
		for _, l := range after {
			got = append(got, l.Session)
		}
		if err != nil || !slices.Equal(got, row.want) {
			t.Errorf("%s: %v, %v", row.what, got, err)
		}
	}
}
