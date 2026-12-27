package listenerwire_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestADeliveryReportHasOneFormForBothServers(t *testing.T) {
	t.Parallel()
	const wire = `{"session_id":"ses_s","post":{"kind":"comment","id":"c-1"},"target":"session:ses_t","attempt":2,"mode":"btw","event_id":"event-1","reason":"btw_shown_as_comment"}`
	report := listenerwire.DeliveryReport{SessionID: "ses_s", Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: "c-1"},
		Target: "session:ses_t", Attempt: 2, Mode: "btw", EventID: "event-1", Reason: listenerwire.ReportBtwShownAsComment}
	encoded, err := json.Marshal(report)
	if err != nil || string(encoded) != wire {
		t.Errorf("a report is written %s (%v), want %s", encoded, err, wire)
	}
	var read listenerwire.DeliveryReport
	if err := json.Unmarshal([]byte(wire), &read); err != nil || read != report {
		t.Errorf("the report reads as %+v (%v), want %+v", read, err, report)
	}
	if encoded, err := json.Marshal(listenerwire.DeliveryReportResponse{}); err != nil || string(encoded) != `{"recorded":0}` {
		t.Errorf("the answer to a report that changed nothing is %s (%v), want its count written", encoded, err)
	}
}

func TestOnlyACountedWithholdIsAWithheldReason(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]bool{
		"not_in_project": true, "project_not_held": true, "ambiguous_key": true, "prototype_key": true,
		"dispatch_project_unread": true, "answer_unknown": true, "private_project_not_named": true, "frame_unread": true,
		"btw_shown_as_comment": false, "not_admitted": false, "notice_unread": false, "too_large": false, "": false, "Project_Not_Held": false,
	} {
		if got := listenerwire.IsWithheldReason(reason); got != want {
			t.Errorf("IsWithheldReason(%q) = %t, want %t", reason, got, want)
		}
	}
}
