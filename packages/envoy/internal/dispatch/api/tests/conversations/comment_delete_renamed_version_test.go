//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheDeleteOfAnAcceptedSuggestionNamesTheVersionItRenamed(t *testing.T) {
	t.Parallel()
	_, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Name the renamed version", "The quick brown fox")
	const phrase = "zarquonversionbody"
	comment := acceptSuggestionNamed(t, handler, issue.Key, "quick", phrase)
	accepted := versionNamed(t, documentVersionNames(t, handler, issue.PrimaryArtifactID), phrase)
	const renamed = `Accepted suggestion: "quick" → "slow"`
	want := map[string]any{"artifact_id": issue.PrimaryArtifactID, "number": float64(accepted), "summary": renamed}

	beforeDelete := apitest.LastEventID(t, database)
	apitest.DeleteThreadComment(t, handler, comment.ID, "alice")

	if after := documentVersionNames(t, handler, issue.PrimaryArtifactID); after[accepted] != renamed {
		t.Fatalf("version %d after the delete is named %q, want %q", accepted, after[accepted], renamed)
	}
	deletes := 0
	for _, event := range apitest.StoredCommentEvents(t, database, comment.ID, beforeDelete) {
		if event.EventType != "comment.deleted" {
			continue
		}
		deletes++
		if got := event.Payload["renamed_version"]; !reflect.DeepEqual(got, want) {
			t.Errorf("the stored comment.deleted names the renamed version %#v, want %#v", got, want)
		}
		if strings.Contains(event.Raw, phrase) {
			t.Errorf("the stored comment.deleted carries the comment's words %q: %s", phrase, event.Raw)
		}
	}
	if deletes != 1 {
		t.Fatalf("the delete stored %d comment.deleted events, want one", deletes)
	}
	read := 0
	for _, event := range decodedIssueEvents(t, handler, issue.Key) {
		if event.Type != "comment.deleted" || event.Payload["id"] != comment.ID {
			continue
		}
		read++
		if got := event.Payload["renamed_version"]; !reflect.DeepEqual(got, want) {
			t.Errorf("the event log's comment.deleted names the renamed version %#v, want %#v", got, want)
		}
		encoded, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatalf("encode the event log's comment.deleted: %v", err)
		}
		if strings.Contains(string(encoded), phrase) {
			t.Errorf("the event log's comment.deleted carries the comment's words %q: %s", phrase, encoded)
		}
	}
	if read != 1 {
		t.Fatalf("the event log reads %d comment.deleted events of the comment, want one", read)
	}
}
