//go:build testhooks

package outbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

func TestEdgeProjectsStatusSummaryFromOutbox(t *testing.T) {
	t.Parallel()
	const hidden = "PRIV-2"
	body := "Dispatch reopened this issue because " + hidden + " is open."
	author := model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}
	stored, err := json.Marshal(struct {
		Author model.Actor `json:"author"`
		Body   string      `json:"body"`
		ID     string      `json:"id"`
	}{author, body, "6f1c2a3b-4d5e-4f60-8a1b-2c3d4e5f6a7b"})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := model.DecodeEventPayload("comment.created", stored)
	if err != nil {
		t.Fatal(err)
	}
	event := model.Event{ID: 41, IssueKey: new("ALPHA-1"), Project: "ALPHA", Seq: 7, Type: "comment.created", Actor: author, Notify: true,
		CreatedAt: time.Date(2026, time.November, 23, 20, 0, 0, 0, time.UTC), Payload: payload}
	item, _, err := Envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(item.PayloadSummary, hidden) {
		t.Fatalf("outbox did not include the issue in the old summary: %q", item.PayloadSummary)
	}
	item.Topic = contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", event.Type)
	const fixture, name = "packages/envoy/cmd/listener/testdata/dispatch-frames.json", "the outbox's copy of a status comment on ALPHA-1 naming PRIV-2 in its summary"
	var written struct {
		Frames map[string]string `json:"frames"`
	}
	data, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), fixture))
	if err == nil {
		err = json.Unmarshal(data, &written)
	}
	if err != nil {
		t.Fatalf("read %s: %v", fixture, err)
	}
	var judged contracts.Envelope
	if err := json.Unmarshal([]byte(written.Frames[name]), &judged); err != nil {
		t.Fatalf("decode %s's frame %q: %v", fixture, name, err)
	}
	if !reflect.DeepEqual(item, judged) {
		t.Fatalf("the outbox writes the status comment as %+v, and the frame the listener's tests read is %+v (internal/dispatch/envoy/listener_fixtures_test.go writes it)", item, judged)
	}
}
