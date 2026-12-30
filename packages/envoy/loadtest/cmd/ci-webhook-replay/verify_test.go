package main

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

type verifyCase struct {
	sent   []sentLine
	copies []copyLine
	facts  map[string]dbFacts
	runs   map[int64]bool
}

func goodRun() verifyCase {
	at := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	const epoch = 1_766_088_000_000_000
	return verifyCase{
		sent: []sentLine{
			{GUID: "run-1", Event: "check_run", SHA256: "sum-run-1", CopySHA256: "copy-run-1", Status: 202, Time: at},
			{GUID: "job-1", Event: "workflow_job", SHA256: "sum-job-1", CopySHA256: "copy-job-1", Status: 202, Time: at},
			{GUID: "wfr-1", Event: "workflow_run", SHA256: "sum-wfr-1", CopySHA256: "copy-wfr-1", Status: 200, Time: at},
			{GUID: "push-1", Event: "push", SHA256: "sum-push-1", Status: 202, Time: at},
			{GUID: "st-1", Event: "status", SHA256: "sum-st-1", CopySHA256: "copy-st-1", Status: 200, Time: at},
		},
		copies: []copyLine{
			{GUID: "run-1", Kind: "check_run", SHA256: "copy-run-1", Epoch: epoch, Sequence: 10, RunID: 90_000_000_000},
			{GUID: "job-1", Kind: "workflow_job", SHA256: "copy-job-1", Epoch: epoch, Sequence: 11},
			{GUID: "wfr-1", Kind: "workflow_run", SHA256: "copy-wfr-1", Epoch: epoch, Sequence: 12},
			{GUID: "st-1", Kind: "status", SHA256: "copy-st-1", Epoch: epoch, Sequence: 14},
		},
		facts: map[string]dbFacts{
			"run-1": {Effects: map[string]int{"ci_check_run": 1}},
			"job-1": {Effects: map[string]int{"ci_workflow_job": 1}},
			"wfr-1": {Effects: map[string]int{"ci_workflow_run": 1}},
			"st-1":  {Effects: map[string]int{"ci_status": 1}},
		},
		runs: map[int64]bool{90_000_000_000: true},
	}
}

func TestVerifyPassesOnlyWhenEveryDeliveryHasItsOneOutcome(t *testing.T) {
	if problems := judge(goodRun().sent, goodRun().copies, goodRun().facts, goodRun().runs); len(problems) != 0 {
		t.Fatalf("the good run has mismatches: %v", problems)
	}
	redelivered := goodRun()
	redelivered.copies = append(redelivered.copies, redelivered.copies[0])
	if problems := judge(redelivered.sent, redelivered.copies, redelivered.facts, redelivered.runs); len(problems) != 0 {
		t.Errorf("a copy delivered again at its own sequence is a mismatch: %v", problems)
	}
	for _, row := range []struct {
		name, names string
		mutate      func(*verifyCase)
	}{
		{"no copy", "job-1", func(c *verifyCase) { c.copies = c.copies[:1] }},
		{"a copy stored twice", "run-1", func(c *verifyCase) {
			twice := c.copies[0]
			twice.Sequence = 13
			c.copies = append(c.copies, twice)
		}},
		{"a copy under another kind", "job-1", func(c *verifyCase) { c.copies[1].Kind = "workflow_run" }},
		{"an invalid copy", "job-1", func(c *verifyCase) { c.copies[1].Invalid = "the envelope's dedupe key is github.job-1" }},
		{"a copy of other bytes", "wfr-1", func(c *verifyCase) { c.copies[2].SHA256 = "other" }},
		{"a copy of the whole body", "wfr-1", func(c *verifyCase) { c.copies[2].SHA256 = "sum-wfr-1" }},
		{"an answer that is not 2xx", "job-1", func(c *verifyCase) { c.sent[1].Status = 503 }},
		{"a request with no answer", "job-1", func(c *verifyCase) { c.sent[1].Status, c.sent[1].Error = 0, "connection refused" }},
		{"no claim", "run-1", func(c *verifyCase) { delete(c.facts, "run-1") }},
		{"a claim of another effect", "run-1", func(c *verifyCase) { c.facts["run-1"] = dbFacts{Effects: map[string]int{"ci_workflow_job": 1}} }},
		{"a second effect", "job-1", func(c *verifyCase) { c.facts["job-1"].Effects["ci_check_run"] = 1 }},
		{"applied and parked", "run-1", func(c *verifyCase) {
			c.facts["run-1"] = dbFacts{Effects: map[string]int{"ci_check_run": 1}, Parked: []parkedRow{{Kind: "check_run", Reason: "poison", Seq: 10}}}
		}},
		{"a workflow run parked, not applied", "wfr-1", func(c *verifyCase) {
			c.facts["wfr-1"] = dbFacts{Parked: []parkedRow{{Kind: "workflow_run", Reason: "no_handler", Seq: 12}}}
		}},
		{"a status parked, not applied", "st-1", func(c *verifyCase) {
			c.facts["st-1"] = dbFacts{Parked: []parkedRow{{Kind: "status", Reason: "no_handler", Seq: 14}}}
		}},
		{"a held claim", "job-1", func(c *verifyCase) {
			f := c.facts["job-1"]
			f.Held = 1
			c.facts["job-1"] = f
		}},
		{"no check run row", "run-1", func(c *verifyCase) { c.runs = map[int64]bool{} }},
		{"nothing sent", "UNKNOWN", func(c *verifyCase) { c.sent = c.sent[3:4] }},
		{"no copy seen", "UNKNOWN", func(c *verifyCase) { c.copies = nil }},
		{"one GUID sent twice", "run-1", func(c *verifyCase) { c.sent = append(c.sent, c.sent[0]) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := goodRun()
			row.mutate(&c)
			problems := judge(c.sent, c.copies, c.facts, c.runs)
			if len(problems) == 0 || !strings.Contains(strings.Join(problems, "\n"), row.names) {
				t.Errorf("mismatches %v, want one naming %s", problems, row.names)
			}
		})
	}
}

func TestVerifyAcceptsSavedWholeBodyDigests(t *testing.T) {
	c := goodRun()
	c.sent[0].CopySHA256, c.sent[1].CopySHA256 = "", ""
	c.copies[0].SHA256, c.copies[1].SHA256 = "sum-run-1", "sum-job-1"
	if problems := judge(c.sent, c.copies, c.facts, c.runs); len(problems) != 0 {
		t.Fatalf("saved whole-body digests do not verify beside projected digests: %v", problems)
	}
	c.copies[1].SHA256 = "other"
	problems := judge(c.sent, c.copies, c.facts, c.runs)
	if len(problems) != 1 || !strings.Contains(problems[0], "job-1") {
		t.Errorf("a wrong whole-body digest produced %v, want one mismatch for job-1", problems)
	}
}

func TestTheSignatureControlIsItsRunsOnlyMismatch(t *testing.T) {
	c := goodRun()
	c.sent = append(c.sent, sentLine{GUID: "bad-1", Event: "check_run", SHA256: "sum-bad-1", CopySHA256: "copy-bad-1", Status: 401, BadSignature: true})
	problems := judge(c.sent, c.copies, c.facts, c.runs)
	if len(problems) != 1 || !strings.Contains(problems[0], "delivery bad-1 (check_run): answered status 401") {
		t.Errorf("mismatches %v, want one naming bad-1 and its 401", problems)
	}
	c.copies = append(c.copies, copyLine{GUID: "bad-1", Kind: "check_run", SHA256: "copy-bad-1", Sequence: 20})
	if problems := judge(c.sent, c.copies, c.facts, c.runs); len(problems) != 2 {
		t.Errorf("a refused delivery with a copy gives mismatches %v, want two", problems)
	}
}

func TestACopyIsTheCopyOfOneDelivery(t *testing.T) {
	const subject = "envoy.ci.copies.o.r.check_run.completed"
	envelope := func(source, dedupe, topic string) []byte {
		return []byte(`{"source":"` + source + `","source_event_id":"guid-1","dedupe_key":"` + dedupe + `","topic":"` + topic + `","payload":"{\"check_run\":{\"id\":42}}"}`)
	}
	c := copyFromMessage(subject, envelope("github", "github-ci.guid-1", subject), 7)
	sum := sha256.Sum256([]byte(`{"check_run":{"id":42}}`))
	if c.Invalid != "" || c.GUID != "guid-1" || c.Kind != "check_run" || c.RunID != 42 || c.Sequence != 7 || c.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("the copy reads as %+v", c)
	}
	for name, bad := range map[string]copyLine{
		"another topic":             copyFromMessage(subject, envelope("github", "github-ci.guid-1", "envoy.ci.copies.o.r.check_run.created"), 7),
		"the normalized dedupe key": copyFromMessage(subject, envelope("github", "github.guid-1", subject), 7),
		"another source":            copyFromMessage(subject, envelope("dispatch-repair", "github-ci.guid-1", subject), 7),
		"a short subject":           copyFromMessage("envoy.ci.copies.o.r.check_run", envelope("github", "github-ci.guid-1", "envoy.ci.copies.o.r.check_run"), 7),
		"no envelope":               copyFromMessage(subject, []byte("not json"), 7),
	} {
		if bad.Invalid == "" {
			t.Errorf("%s: the copy %+v reads as valid", name, bad)
		}
	}
}

// A follower's whole body stored beside the fields is a second copy of its delivery; a second copy
// of the fields is not.
func TestVerifyAcceptsAFollowersWholeBodyBesideTheFields(t *testing.T) {
	c := goodRun()
	whole := c.copies[0]
	whole.SHA256, whole.Sequence = "sum-run-1", 20
	c.copies = append(c.copies, whole)
	if problems := judge(c.sent, c.copies, c.facts, c.runs); len(problems) != 0 {
		t.Fatalf("the fields and a follower's whole body do not verify: %v", problems)
	}
	twice := goodRun()
	again := twice.copies[0]
	again.Sequence = 20
	twice.copies = append(twice.copies, again)
	if problems := judge(twice.sent, twice.copies, twice.facts, twice.runs); len(problems) != 1 || !strings.Contains(problems[0], "run-1") {
		t.Errorf("two copies of the fields produced %v, want one mismatch for run-1", problems)
	}
}
