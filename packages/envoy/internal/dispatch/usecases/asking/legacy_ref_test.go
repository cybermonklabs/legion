package asking

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const legacyTarget = "dispatch://ACME-1"

// legacyQuestion is a question as the old CLI stored it with a reference: the wording, then a
// paragraph of the reference.
func legacyQuestion(wording, target string) string {
	return wording + "\n\nRef: " + target
}

// requireInferred holds the inference to the footer that ends question.
func requireInferred(t *testing.T, what, question string, ref *model.AskAttachments) {
	t.Helper()
	if ref == nil || ref.Ref != legacyTarget || ref.FooterAt == nil || question[*ref.FooterAt:] != "\n\nRef: "+legacyTarget {
		t.Fatalf("%s: inferred %+v from %q, want %s with its footer", what, ref, question, legacyTarget)
	}
}

// A footer inside a fenced code block that runs to the end of the question is text, not a
// reference. The same footer in prose is inferred.
func TestALegacyFooterInsideCodeInfersNothing(t *testing.T) {
	t.Parallel()
	prose := legacyQuestion("Which way?\n\nnotes", legacyTarget)
	requireInferred(t, "the footer in prose", prose, legacyRefFooter(prose))

	fenced := legacyQuestion("Which way?\n\n```\nnotes", legacyTarget)
	if ref := legacyRefFooter(fenced); ref != nil {
		t.Fatalf("the footer inside the open fence of %q inferred %+v, want nothing", fenced, ref)
	}
}

// A footer naming a party is a mention of somebody, not an attached record.
func TestALegacyFooterNamingAPartyInfersNothing(t *testing.T) {
	t.Parallel()
	requireInferred(t, "the footer naming a record", legacyQuestion("Which way?", legacyTarget),
		legacyRefFooter(legacyQuestion("Which way?", legacyTarget)))

	const party = "dispatch://person/alice@example.com"
	if ref, ok := text.ParseRef(party, text.Origins{}); !ok || !ref.IsParty() {
		t.Fatalf("%s reads as %+v (%t), want a party reference", party, ref, ok)
	}
	if ref := legacyRefFooter(legacyQuestion("Which way?", party)); ref != nil {
		t.Fatalf("the footer naming %s inferred %+v, want nothing", party, ref)
	}
}
