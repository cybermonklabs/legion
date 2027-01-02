package postref

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
)

func exitOf(t *testing.T, err error) (int, clikit.Problem) {
	t.Helper()
	var ce *clikit.CommandError
	if !errors.As(err, &ce) {
		t.Fatalf("error %v is no command error", err)
	}
	return ce.Exit, ce.Problem
}

func TestWholeTakesEachSpellingOfAnID(t *testing.T) {
	const want = "01234567-89ab-cdef-0123-456789abcdef"
	for _, in := range []string{
		"01234567-89ab-cdef-0123-456789abcdef",
		"0123456789ABCDEF0123456789abcdef",
		"{01234567-89AB-cdef-0123-456789abcdef}",
		"urn:uuid:01234567-89ab-cdef-0123-456789abcdef",
	} {
		if got, ok := Whole(in); !ok || got != want {
			t.Errorf("Whole(%q) = %q, %t; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"01234567", "01234567-89ab-cdef-0123-456789abcde", "0123456789abcdef0123456789abcdeg", ""} {
		if got, ok := Whole(in); ok {
			t.Errorf("Whole(%q) = %q; want no whole id", in, got)
		}
	}
}

func TestCheckStartRefusesShortOrMisplacedStartsBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct{ id, want string }{
		{"0123456", "comment id 0123456 must be a full uuid or a prefix of at least 8 hex characters"},
		{"0123-4567", "comment id 0123-4567 must have the hyphens of a uuid in their places: write 01234567"},
		{"g1234567", "comment id g1234567 must be a full uuid or a prefix of at least 8 hex characters"},
		{"0123456789", "comment id 0123456789 must have the hyphens of a uuid in their places: write 01234567-89"},
		{"01234567-89abcdef", "comment id 01234567-89abcdef must have the hyphens of a uuid in their places: write 01234567-89ab-cdef"},
	} {
		exit, p := exitOf(t, CheckStart(Comment, tc.id))
		if exit != 2 || len(p.Problems) != 1 || p.Problems[0] != tc.want {
			t.Errorf("CheckStart(%q) = exit %d %q; want exit 2 %q", tc.id, exit, p.Problems, tc.want)
		}
	}
	for _, id := range []string{"01234567", "01234567-", "01234567-89", "01234567-89ab-cdef-0123-4567", "01234567-89ab-cdef-0123-456789abcdef"} {
		if err := CheckStart(Comment, id); err != nil {
			t.Errorf("CheckStart(%q) = %v; want nil", id, err)
		}
	}
}

func TestMatchTakesTheOneIDThatStartsSoAndRefusesNoneOrSeveralWithExit1(t *testing.T) {
	ids := []string{"01234567-89ab-cdef-0123-456789abcdef", "01234567-aaaa-cdef-0123-456789abcdef", "fedcba98-89ab-cdef-0123-456789abcdef"}
	if got, err := Match(Comment, "FEDCBA98", "DSP-1", ids); err != nil || got != ids[2] {
		t.Fatalf("Match one = %q, %v; want %q", got, err, ids[2])
	}
	exit, p := exitOf(t, mustErr(Match(Comment, "01234567", "DSP-1", ids)))
	if exit != 1 || p.Detail != "comment id 01234567 matches 2 comments on DSP-1; use the full id" {
		t.Errorf("Match several = exit %d %q", exit, p.Detail)
	}
	exit, p = exitOf(t, mustErr(Match(Message, "abcdef01", "DSP-1", ids)))
	if exit != 1 || p.Detail != "message id abcdef01 matches none of the messages on DSP-1; use the full id" {
		t.Errorf("Match none = exit %d %q", exit, p.Detail)
	}
}

func mustErr(_ string, err error) error { return err }

func TestParseReadsIssueAndDocumentAddressesWithTheirBlocks(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Ref
	}{
		{"dispatch://DSP-12/comment/01234567#b-abc", Ref{Kind: Comment, Issue: "DSP-12", ID: "01234567", Block: "abc"}},
		{"dispatch://DSP-12/message/01234567-89ab", Ref{Kind: Message, Issue: "DSP-12", ID: "01234567-89ab"}},
		{"dispatch://DSP-12/ask/01234567", Ref{Kind: Ask, Issue: "DSP-12", ID: "01234567"}},
		{"dispatch://DSP/artifact/plan-md/comment/01234567", Ref{Kind: Comment, Project: "DSP", Document: "plan-md", ID: "01234567"}},
	} {
		got, ok := Parse(tc.in)
		if !ok || got != tc.want {
			t.Errorf("Parse(%q) = %+v, %t; want %+v", tc.in, got, ok, tc.want)
		}
	}
	for _, in := range []string{"dispatch://DSP-12", "dispatch://DSP/artifact/plan-md@v2/comment/01234567", "dispatch://DSP/artifact/plan-md/message/01234567", "01234567"} {
		if got, ok := Parse(in); ok {
			t.Errorf("Parse(%q) = %+v; want no post address", in, got)
		}
	}
}

func TestCheckStandRefusesAPostOfAnotherOwnerAndNamesItsOwnAddress(t *testing.T) {
	ref, _ := Parse("dispatch://DSP-1/comment/01234567")
	if err := CheckStand(ref, "dispatch://DSP-1/comment/01234567", Stand{ID: "id-1", Issue: "DSP-1"}, ""); err != nil {
		t.Fatalf("a comment of DSP-1 = %v; want nil", err)
	}
	exit, p := exitOf(t, CheckStand(ref, "dispatch://DSP-1/comment/01234567", Stand{ID: "id-1", Issue: "DSP-2"}, ""))
	if exit != 1 || p.Detail != "dispatch://DSP-1/comment/01234567 names comment id-1 on DSP-1, but it is on DSP-2; name it dispatch://DSP-2/comment/id-1" {
		t.Errorf("another issue = exit %d %q", exit, p.Detail)
	}
	message, _ := Parse("dispatch://DSP-1/message/01234567")
	_, p = exitOf(t, CheckStand(message, "dispatch://DSP-1/message/01234567", Stand{ID: "id-2"}, ""))
	if !strings.HasSuffix(p.Detail, "but it is on no issue: it is a message of a direct conversation") {
		t.Errorf("a direct message = %q", p.Detail)
	}
	document, _ := Parse("dispatch://DSP/artifact/plan-md/comment/01234567")
	if err := CheckStand(document, "x", Stand{ID: "id-3", Documents: []string{"doc-9", "doc-1"}}, "doc-1"); err != nil {
		t.Errorf("a comment anchored in the document = %v; want nil", err)
	}
	_, p = exitOf(t, CheckStand(document, "x", Stand{ID: "id-3", Documents: []string{"doc-9"}}, "doc-1"))
	if p.Detail != "x names comment id-3 on DSP/plan-md, but it is on another document" {
		t.Errorf("another document = %q", p.Detail)
	}
}
