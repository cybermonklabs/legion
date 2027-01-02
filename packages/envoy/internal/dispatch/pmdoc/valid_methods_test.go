package pmdoc

import (
	"fmt"
	"testing"
)

func validOf(t *testing.T, tree *Node) ValidDocument {
	t.Helper()
	valid, err := ValidateDocument(tree, "test")
	if err != nil {
		t.Fatalf("ValidateDocument: %v", err)
	}
	return valid
}

func sameAnswer(wantValue, gotValue any, wantErr, gotErr error) string {
	if (wantErr == nil) != (gotErr == nil) {
		return fmt.Sprintf("errors: want %v, got %v", wantErr, gotErr)
	}
	if wantErr != nil {
		if wantErr.Error() != gotErr.Error() {
			return fmt.Sprintf("errors: want %q, got %q", wantErr, gotErr)
		}
		return ""
	}
	if want, got := fmt.Sprintf("%#v", wantValue), fmt.Sprintf("%#v", gotValue); want != got {
		return fmt.Sprintf("values: want %s, got %s", want, got)
	}
	return ""
}

func quoteProbes(tree *Node) []string {
	probes := []string{"", " ", "no document holds this text \u2014 zzqq", "the"}
	text := TextContent(tree)
	for _, width := range []int{5, 17, 40} {
		if len(text) > width {
			probes = append(probes, text[:width])
		}
	}
	return probes
}

func TestValidDocumentQuoteFinderAnswersFindQuote(t *testing.T) {
	t.Parallel()
	for _, document := range corpusMarkdown(t) {
		t.Run(document.name, func(t *testing.T) {
			tree := recorded(t, document.markdown)
			finder := validOf(t, tree).QuoteFinder()
			for _, quote := range quoteProbes(tree) {
				wantRange, wantErr := FindQuote(tree, quote, nil)
				gotRange, gotErr := finder.Find(quote, nil)
				if diff := sameAnswer(wantRange, gotRange, wantErr, gotErr); diff != "" {
					t.Fatalf("QuoteFinder().Find(%q) %s", quote, diff)
				}
			}
		})
	}
}

func TestTheZeroValidDocumentWantsADocument(t *testing.T) {
	t.Parallel()
	zero := ValidDocument{}
	for _, test := range []struct {
		name string
		got  func() error
	}{
		{"BlockRange", func() error { _, err := zero.BlockRange("b"); return err }},
		{"BlockDescendantIDs", func() error { _, err := zero.BlockDescendantIDs("b"); return err }},
	} {
		t.Run(test.name, func(t *testing.T) {
			want := wantsDocument(test.name)
			if diff := sameAnswer(nil, nil, want, test.got()); diff != "" {
				t.Fatalf("the zero ValidDocument's %s %s", test.name, diff)
			}
		})
	}
	_, wantErr := FindQuote(nil, "x", nil)
	_, gotErr := zero.QuoteFinder().Find("x", nil)
	if diff := sameAnswer(nil, nil, wantErr, gotErr); diff != "" {
		t.Fatalf("the zero ValidDocument's finder %s", diff)
	}
}

func isSchemaRefusal(err error, reason string) bool {
	return err != nil && err.Error() == fmt.Sprintf("%v: %s", ErrSchema, reason)
}
