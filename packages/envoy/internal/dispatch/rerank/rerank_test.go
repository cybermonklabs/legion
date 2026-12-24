package rerank

import "testing"

func TestDocumentHead(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input Input
		want  string
	}{
		{"an issue", Input{Kind: "issue", OwnerKey: "INFRA-5540", OwnerTitle: "Dispatch search reranker"}, "issue · INFRA-5540: Dispatch search reranker"},
		{"a document of an issue", Input{Kind: "document", OwnerKey: "INFRA-1", OwnerTitle: "t", DocumentName: "spec.md"}, "document · INFRA-1: t · spec.md"},
		{"an ask on an issue's document", Input{Kind: "ask", OwnerKey: "INFRA-1", OwnerTitle: "t", DocumentName: "spec.md"}, "ask · INFRA-1: t · spec.md"},
		{"a comment on an issue's document", Input{Kind: "comment", OwnerKey: "INFRA-1", OwnerTitle: "t", DocumentName: "plan.md"}, "comment · INFRA-1: t · plan.md"},
		{"a document of a project", Input{Kind: "document", OwnerKey: "INFRA", OwnerTitle: "log.md", DocumentName: "log.md"}, "document · INFRA: log.md · log.md"},
		{"a comment on a document of no owner key", Input{Kind: "comment", DocumentName: "log.md"}, "comment · log.md"},
		{"a document with no name", Input{Kind: "document", OwnerKey: "INFRA-1", OwnerTitle: "t"}, "document · INFRA-1: t"},
		{"a comment", Input{Kind: "comment", OwnerKey: "INFRA-1", OwnerTitle: "t"}, "comment · INFRA-1: t"},
		{"a title with no owner key", Input{Kind: "comment", OwnerTitle: "t"}, "comment"},
		{"an owner key with no title", Input{Kind: "issue", OwnerKey: "INFRA-1"}, "issue · INFRA-1: "},
		{"no kind", Input{OwnerKey: "INFRA-1", OwnerTitle: "t"}, "INFRA-1: t"},
		{"nothing", Input{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := documentHead(tc.input); got != tc.want {
				t.Errorf("documentHead(%+v) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
