package mentions

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestAScannedMentionSetKeepsWholeContextAndCanSelectItsCandidates(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		body string
		want []text.Located
	}{
		{
			"Before CORE-1.\n\nKeep `CORE-1` and dispatch://CORE-2.\n\nAfter #q2.\n",
			[]text.Located{
				{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-1", ID: "CORE-1"}, InCode: true},
				{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-2", ID: "CORE-2"}, Address: true},
			},
		},
		{
			"~~~\nBefore.\n\nKeep CORE-1 and dispatch://CORE-2.\n\nAfter.\n~~~\n",
			[]text.Located{
				{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-1", ID: "CORE-1"}, InCode: true},
				{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-2", ID: "CORE-2"}, InCode: true, Address: true},
			},
		},
		{
			"Before.\n\n    Keep CORE-1 and dispatch://CORE-2.\n\nAfter.\n",
			[]text.Located{
				{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-1", ID: "CORE-1"}, InCode: true},
				{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-2", ID: "CORE-2"}, InCode: true, Address: true},
			},
		},
		{
			"Before.\n\nKeep [@Alice](dispatch://person/alice@example.com) and CORE-1.\n\nAfter.\n",
			[]text.Located{
				{Ref: text.Ref{Kind: "person", ID: "alice@example.com"}, Address: true, PersonMention: true},
				{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-1", ID: "CORE-1"}},
			},
		},
		{
			"Before.\n\n\ufeffKeep CORE-1 and dispatch://CORE-2.\n\nAfter.\n",
			[]text.Located{
				{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-1", ID: "CORE-1"}},
				{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-2", ID: "CORE-2"}, Address: true},
			},
		},
	} {
		body := row.body
		t.Run(body, func(t *testing.T) {
			resolver := mapResolver{issues: map[string]bool{"CORE-1": true}, questions: map[string]text.Ref{"q2": {Kind: "ask", IssueKey: "CORE-1", ID: "a2"}}}
			origins := text.NewOrigins("https://dispatch.test")
			scan := ScanCandidates(body)
			got, err := scan.Mentions(origins, resolver)
			want, wholeErr := Mentions(body, origins, resolver)
			if err != nil || wholeErr != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("whole scan = %#v, %v; want %#v, %v", got, err, want, wholeErr)
			}
			from := strings.Index(body, "Keep")
			to := strings.Index(body[from:], "\n\n") + from
			selected, ok := scan.Within([][2]int{{from, to}})
			if !ok {
				t.Fatal("complete candidates were refused")
			}
			got, err = selected.Mentions(origins, resolver)
			kept := row.want
			for at := range kept {
				needle := kept[at].ID
				if kept[at].Address {
					needle = "dispatch://" + kept[at].ID
					if kept[at].Kind == "person" {
						needle = "dispatch://person/" + kept[at].ID
					}
				}
				kept[at].Offset = from + strings.Index(body[from:to], needle)
			}
			if err != nil || !reflect.DeepEqual(got, kept) {
				t.Fatalf("selected = %#v, %v; want %#v", got, err, kept)
			}
			again, err := scan.Mentions(origins, resolver)
			if err != nil || !reflect.DeepEqual(again, want) {
				t.Fatalf("selection changed its source: %#v, %v; want %#v", again, err, want)
			}
		})
	}
	const bodyWithGap = "dispatch://CORE-1 skip CORE-1 keep dispatch://CORE-2 tail #q2."
	gapScan := ScanCandidates(bodyWithGap)
	last := strings.Index(bodyWithGap, "dispatch://CORE-2")
	only, ok := gapScan.Within([][2]int{{0, len("dispatch://CORE-1")}, {last, len(bodyWithGap)}})
	if !ok {
		t.Fatal("disjoint complete candidates were refused")
	}
	resolver := &countingResolver{mapResolver: mapResolver{
		issues:    map[string]bool{"CORE-1": true},
		questions: map[string]text.Ref{"q2": {Kind: "ask", IssueKey: "CORE-1", ID: "a2"}},
	}}
	found, err := only.Mentions(text.Origins{}, resolver)
	expected := []text.Located{
		{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-1", ID: "CORE-1"}, Offset: 0, Address: true},
		{Ref: text.Ref{Kind: "issue", IssueKey: "CORE-2", ID: "CORE-2"}, Offset: last, Address: true},
		{Ref: text.Ref{Kind: "ask", IssueKey: "CORE-1", ID: "a2"}, Offset: strings.Index(bodyWithGap, "#q2")},
	}
	if err != nil || !reflect.DeepEqual(found, expected) || len(resolver.issueCalls) != 0 || resolver.questionCalls != 1 {
		t.Fatalf("disjoint selection = %#v, %v, issue calls %v, question calls %d; want %#v, no issue read and one question read", found, err, resolver.issueCalls, resolver.questionCalls, expected)
	}
	const body = "Keep dispatch://CORE-2 and CORE-1."
	scan := ScanCandidates(body)
	for _, cut := range []int{strings.Index(body, "CORE-2") + 1, len(body) - 2} {
		if _, ok := scan.Within([][2]int{{0, cut}}); ok {
			t.Fatalf("range ending inside a candidate at %d was accepted", cut)
		}
	}
}
