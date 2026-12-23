package model

import (
	"encoding/json"
	"testing"
)

func TestWholeIssueEventCarriesWorkflowIdentity(t *testing.T) {
	t.Parallel()
	var issue Issue
	if err := json.Unmarshal([]byte(`{"key":"CORE-1","run_epoch":1,"mode":"a2","mode_epoch":1}`), &issue); err != nil {
		t.Fatal(err)
	}
	payload := NewIssueEventPayload(issue, ReferenceChanges{})
	wire, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		RunEpoch         int64  `json:"run_epoch"`
		PreviousRunEpoch int64  `json:"previous_run_epoch"`
		Mode             string `json:"mode"`
		ModeEpoch        int64  `json:"mode_epoch"`
	}
	if err := json.Unmarshal(wire, &got); err != nil {
		t.Fatal(err)
	}
	if got.RunEpoch != 1 || got.PreviousRunEpoch != 1 || got.Mode != "a2" || got.ModeEpoch != 1 {
		t.Fatalf("issue event omitted its workflow identity: %+v", got)
	}
}
