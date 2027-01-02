package model

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	documentwire "github.com/sjawhar/envoy/dispatchwire/documents"
)

func wireMembers(t *testing.T, v any) []string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode %#v: %v", v, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("%s is no JSON object: %v", encoded, err)
	}
	var members []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatalf("read a member name of %s: %v", encoded, err)
		}
		members = append(members, token.(string))
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("read member %v of %s: %v", token, encoded, err)
		}
	}
	return members
}

func TestApprovalWireProjections(t *testing.T) {
	at := time.Date(2026, 12, 7, 2, 3, 4, 500, time.UTC)
	alice := Actor{Kind: "user", ID: "alice", Proven: true}
	session := Actor{Kind: "session", ID: "session-0123456789abcdef"}
	digest, source := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "insert"
	carriedReason := "Carried forward from the approval of version 1: this version's text is that version's, unchanged."
	changesReason := "Name the rollback path."
	askID := "00000000-0000-4000-8000-000000000002"
	sequence := int64(41)
	one, three := 1, 3

	reviewMembers := []string{"id", "artifact_id", "version", "state", "kind", "carries_version", "actor", "reason", "ask_id", "created_at", "content_sha256", "content_sha256_source"}
	approvalMembers := func(members ...string) []string { return append([]string{"state", "latest_version"}, members...) }
	payloadMembers := []string{"artifact_id", "name", "version", "kind", "carries_version", "actor", "reason", "ask_id"}

	for _, tc := range []struct {
		name  string
		value any
		want  []string
	}{
		{"a person's own approval", ArtifactReview{ID: "r1", ArtifactID: "a1", Version: 1, State: "approved", Kind: "person", Actor: alice,
			CreatedAt: at, ContentSHA256: &digest, ContentSHA256Source: &source, EventSeq: &sequence}, reviewMembers},
		{"a carried approval", ArtifactReview{ID: "r2", ArtifactID: "a1", Version: 3, State: "approved", Kind: "person", Actor: alice,
			CarriesVersion: &one, Reason: &carriedReason, CreatedAt: at, EventSeq: &sequence}, reviewMembers},
		{"a plan review's approval", ArtifactReview{ID: "r3", ArtifactID: "a2", Version: 1, State: "approved", Kind: "plan_review", Actor: session,
			CreatedAt: at}, reviewMembers},
		{"a request for changes", ArtifactReview{ID: "r4", ArtifactID: "a3", Version: 1, State: "changes_requested", Kind: "person", Actor: alice,
			Reason: &changesReason, AskID: &askID, CreatedAt: at}, reviewMembers},

		{"a draft", ArtifactApproval{State: "draft", LatestVersion: 1, DocumentsUnknown: true}, approvalMembers("carries_version")},
		{"an approval of the latest version", ArtifactApproval{State: "approved", LatestVersion: 1, Version: &one, By: &alice, At: new("2026-12-07T02:03:04.0000005Z"),
			Seq: &sequence, ContentSHA256: &digest, ContentSHA256Source: &source, Kind: "person"},
			approvalMembers("version", "by", "at", "seq", "content_sha256", "content_sha256_source", "kind", "carries_version")},
		{"a carried approval", ArtifactApproval{State: "approved", LatestVersion: 3, Version: &three, By: &alice, At: new("2026-12-07T02:03:04Z"),
			Seq: &sequence, Reason: &carriedReason, Kind: "person", CarriesVersion: &one},
			approvalMembers("version", "by", "at", "seq", "reason", "kind", "carries_version")},
		{"an awaiting request over two documents", ArtifactApproval{State: "awaiting", LatestVersion: 2, AskID: &askID, RequestedBy: &session, WaitingOn: "human",
			Documents: []AskApprovalDocument{{ArtifactID: "a1", Name: "spec.md", Version: 2, RequestedVersion: 2}, {ArtifactID: "a4", Name: "verification.md", Version: 1, RequestedVersion: 1}}},
			approvalMembers("ask_id", "requested_by", "waiting_on", "carries_version", "documents")},

		{"a person's own artifact.approved", ArtifactReviewEventPayload{ArtifactID: "a1", Name: "spec.md", Version: 1, Kind: "person", Actor: alice,
			ContentSHA256: ReviewHashOf(&digest), ContentSHA256Source: ReviewHashOf(&source)}, append(slices.Clone(payloadMembers), "content_sha256", "content_sha256_source")},
		{"a carried artifact.approved", ArtifactReviewEventPayload{ArtifactID: "a1", Name: "notes.md", Version: 3, Kind: "person", Actor: alice,
			CarriesVersion: &one, Reason: &carriedReason}, payloadMembers},
		{"an artifact.changes_requested", ArtifactReviewEventPayload{ArtifactID: "a3", Name: "changes.md", Version: 1, Kind: "person", Actor: alice,
			Reason: &changesReason, AskID: &askID}, payloadMembers},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := wireMembers(t, tc.value)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("%T writes the members %v, want %v", tc.value, got, tc.want)
			}
		})
	}

	t.Run("parent approval", func(t *testing.T) {
		parent := "ACME-1"
		architect := Actor{Kind: "session", ID: session.ID, Proven: true}
		for _, projection := range []any{
			ArtifactReview{ID: "r5", ArtifactID: "a5", Version: 1, State: "approved", Kind: "parent_owner",
				Actor: architect, ParentIssueKey: &parent, CreatedAt: at, ContentSHA256: &digest, ContentSHA256Source: &source},
			ArtifactReviewEventPayload{ArtifactID: "a5", Name: "spec.md", Version: 1, Kind: "parent_owner",
				Actor: architect, ParentIssueKey: &parent, ContentSHA256: ReviewHashOf(&digest), ContentSHA256Source: ReviewHashOf(&source)},
		} {
			encoded, err := json.Marshal(projection)
			if err != nil {
				t.Fatalf("encode %T: %v", projection, err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatalf("decode %T: %v", projection, err)
			}
			if kind, key := string(fields["kind"]), string(fields["parent_issue_key"]); kind != `"parent_owner"` || key != `"ACME-1"` {
				t.Errorf("%T writes kind %q and parent_issue_key %q, want parent_owner and ACME-1: %s", projection, kind, key, encoded)
			}
		}
	})

	file := Artifact{ArtifactLookup: documentwire.ArtifactLookup{ID: "a5", Slug: "diagram-png", Name: "diagram.png"}, Kind: "image", CreatedBy: alice, CreatedAt: at, Versions: []Version{}}
	if members := wireMembers(t, file); slices.Contains(members, "approval") {
		t.Fatalf("an image writes %v, want no approval member", members)
	}
	file.Kind, file.Approval = "doc", &ArtifactApproval{State: "draft", LatestVersion: 1}
	if members := wireMembers(t, file); !slices.Contains(members, "approval") {
		t.Fatalf("a document writes %v, want its approval", members)
	}
}
