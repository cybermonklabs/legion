package api

import (
	"strings"
	"testing"
	"time"
)

func TestAnUndeliveredEventIsNamedByItsReference(t *testing.T) {
	t.Parallel()
	issue, document := new("T-1"), new("0b5a2f3e-0c57-4f0e-9a39-5b8f6f1d2c44")
	writtenAt := time.Date(2026, 12, 27, 21, 15, 40, 0, time.UTC)
	spec := undeliveredDocument{id: document, issueKey: issue, project: "TT", slug: "spec", kind: "doc", primary: true}
	notes := undeliveredDocument{id: document, project: "TT", slug: "notes-md", kind: "doc"}
	long := undeliveredDocument{id: document, project: "TT", slug: strings.Repeat("a", 5000), kind: "doc"}
	for _, row := range []struct {
		name  string
		event undeliveredEvent
		want  string
	}{
		{"an issue's comment", undeliveredEvent{eventType: "comment.created", issueKey: issue, postID: "c1"}, "`comment.created` about dispatch://T-1/comment/c1"},
		{"an issue's suggestion", undeliveredEvent{eventType: "suggestion.accepted", issueKey: issue, postID: "c2"}, "`suggestion.accepted` about dispatch://T-1/comment/c2"},
		{"an issue's answer", undeliveredEvent{eventType: "ask.answered", issueKey: issue, postID: "a1"}, "`ask.answered` about dispatch://T-1/ask/a1"},
		{"a project document's comment", undeliveredEvent{eventType: "comment.created", artifactID: document, postID: "c3", document: notes},
			"`comment.created` about dispatch://TT/artifact/notes-md/comment/c3"},
		{"a comment on an issue's document", undeliveredEvent{eventType: "comment.created", issueKey: issue, postID: "c4", document: spec}, "`comment.created` about dispatch://T-1/comment/c4"},
		{"an issue's document", undeliveredEvent{eventType: "artifact.version", issueKey: issue, document: spec}, "`artifact.version` about the document dispatch://T-1/spec"},
		{"a project's document", undeliveredEvent{eventType: "artifact.version", artifactID: document, document: notes},
			"`artifact.version` about the document dispatch://TT/artifact/notes-md"},
		{"an issue's event with no reference", undeliveredEvent{eventType: "issue.updated", issueKey: issue, writtenAt: writtenAt},
			"`issue.updated` about this issue, written at 2026-12-27 21:15 UTC,"},
		{"a project document's event with no reference", undeliveredEvent{eventType: "artifact.renamed", artifactID: document, writtenAt: writtenAt},
			"`artifact.renamed` about this document, written at 2026-12-27 21:15 UTC,"},
		{"a reference too long to write", undeliveredEvent{eventType: "artifact.version", artifactID: document, document: long},
			"`artifact.version` about the document with id " + *document},
	} {
		if got := row.event.name(); got != row.want {
			t.Errorf("%s is named %.200s, want %s", row.name, got, row.want)
		}
	}
}
