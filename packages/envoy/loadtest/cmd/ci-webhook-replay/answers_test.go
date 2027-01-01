package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func TestAnswersNameEachReceiptsObjectOnce(t *testing.T) {
	type key struct {
		kind string
		id   int64
	}
	seen := map[key]bool{}
	kinds := map[string]int{}
	for i := range 2 * answerHeadObjects {
		o := answerObjectAt(i)
		if k := (key{o.kind, o.id}); seen[k] {
			t.Fatalf("object %d is %s %d, which another receipt names", i, o.kind, o.id)
		} else {
			seen[k] = true
		}
		kinds[o.kind]++
		var body struct {
			ID      int64  `json:"id"`
			HeadSHA string `json:"head_sha"`
			Status  string `json:"status"`
		}
		if err := json.Unmarshal(o.body(time.Now()), &body); err != nil || body.ID != o.id || body.HeadSHA != o.sha() || body.Status != "completed" {
			t.Fatalf("the body of %s %d reads %+v, err=%v", o.kind, o.id, body, err)
		}
	}
	for kind, want := range map[string]int{contracts.GithubWorkflowRun: 2, contracts.GithubCheckSuite: 16,
		contracts.GithubCheckRun: 242, contracts.GithubWorkflowJob: 240} {
		if kinds[kind] != want {
			t.Errorf("%d objects of kind %s, want %d", kinds[kind], kind, want)
		}
	}
}

func TestASampleMarksAPassTakenByDispatchAndTheListenerApart(t *testing.T) {
	began := time.Now()
	pass := &answerPass{Began: began, last: 100}
	passes := []*answerPass{pass, nil}
	at := func(seconds int, applied, floor, waiting uint64) {
		takeSample(passes, answerSample{Time: began.Add(time.Duration(seconds) * time.Second), AnswersApplied: applied, ListenerFloor: floor,
			DispatchPending: waiting, ListenerPending: waiting + 1}, time.Minute)
	}
	at(10, 99, 100, 7)
	if pass.DispatchSeconds != 0 || pass.ListenerSeconds != 10 {
		t.Fatalf("after sequence 99 and floor 100: Dispatch %v and listener %v seconds, want 0 and 10", pass.DispatchSeconds, pass.ListenerSeconds)
	}
	at(20, 100, 100, 3)
	at(70, 200, 200, 50)
	if pass.DispatchSeconds != 20 || pass.ListenerSeconds != 10 {
		t.Fatalf("Dispatch %v and listener %v seconds, want 20 and 10", pass.DispatchSeconds, pass.ListenerSeconds)
	}
	if pass.DispatchWaiting != 3 || pass.ListenerWaiting != 4 {
		t.Fatalf("%d and %d waiting when the next pass was due, want 3 and 4", pass.DispatchWaiting, pass.ListenerWaiting)
	}
}
