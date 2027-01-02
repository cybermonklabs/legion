package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A receipt that is missing and one that is stored twice give the same number of receipts as
// deliveries, so the reading names the deliveries and does not compare the numbers.
func TestTheReceiptsAreComparedByDelivery(t *testing.T) {
	t.Parallel()
	many := map[string]bool{}
	for n := range 60 {
		many[fmt.Sprintf("id-%02d", n)] = true
	}
	for name, row := range map[string]struct {
		sent                   map[string]bool
		stored                 map[string]int
		messages               int
		missing, unsent, twice string
	}{
		"each once":                    {map[string]bool{"a": true, "b": true}, map[string]int{"a": 1, "b": 1}, 2, "0 []", "0 []", "0 []"},
		"one is missing":               {map[string]bool{"a": true, "b": true}, map[string]int{"a": 1}, 1, "1 [b]", "0 []", "0 []"},
		"one is stored twice":          {map[string]bool{"a": true, "b": true}, map[string]int{"a": 1, "b": 2}, 3, "0 []", "0 []", "1 [b]"},
		"one missing and one twice":    {map[string]bool{"a": true, "b": true}, map[string]int{"a": 2}, 2, "1 [b]", "0 []", "1 [a]"},
		"one that nobody sent":         {map[string]bool{"a": true}, map[string]int{"a": 1, "c": 1}, 2, "0 []", "1 [c]", "0 []"},
		"more missing than are listed": {many, map[string]int{}, 0, "60 50 ids", "0 []", "0 []"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := compareReceipts(row.sent, row.stored)
			shown := func(list idList) string {
				if len(list.IDs) == idsListed {
					return fmt.Sprintf("%d %d ids", list.Count, len(list.IDs))
				}
				return fmt.Sprintf("%d %v", list.Count, list.IDs)
			}
			if shown(got.SentNotStored) != row.missing || shown(got.StoredNotSent) != row.unsent || shown(got.StoredMoreOften) != row.twice || got.MessagesStored != row.messages {
				t.Errorf("the reading is %+v, want %d messages, missing %s, not sent %s, twice %s", got, row.messages, row.missing, row.unsent, row.twice)
			}
		})
	}
}

func TestTheServersMemoryIsTheHighestReadOfEachPhase(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	phases, memory := filepath.Join(dir, "phases.tsv"), filepath.Join(dir, "nats-memory.jsonl")
	marks := "1x\tstart\t" + at(0) + "\n1x\tend\t" + at(100) + "\nlive\tstart\t" + at(200) + "\nrebind\tstart\t" + at(201) + "\n"
	reads := []string{
		fmt.Sprintf(`{"time":%q,"server":0,"mem":10}`, at(10)), fmt.Sprintf(`{"time":%q,"server":0,"mem":30}`, at(70)), fmt.Sprintf(`{"time":%q,"server":0,"mem":20}`, at(130)),
		fmt.Sprintf(`{"time":%q,"server":1,"mem":null}`, at(10)), fmt.Sprintf(`{"time":%q,"server":0,"mem":7}`, at(260)),
	}
	for path, body := range map[string]string{phases: marks, memory: strings.Join(reads, "\n") + "\n"} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := json.Marshal(readMemory(memory, phases).Servers)
	want := `[{"phase":"1x","server":0,"reads":3,"not_read":0,"highest_bytes":30},{"phase":"1x","server":1,"reads":0,"not_read":1,"highest_bytes":null},{"phase":"live","server":0,"reads":1,"not_read":0,"highest_bytes":7}]`
	if err != nil || string(got) != want {
		t.Errorf("the memory reads %s, %v; want %s", got, err, want)
	}
}

// Neither reading judges the run, so one that cannot be made says so and is no error.
func TestAReadingThatCannotBeMadeIsNoError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sent, out := filepath.Join(dir, "sent.jsonl"), filepath.Join(dir, "readings.json")
	if err := os.WriteFile(sent, []byte(`{"guid":"a","event":"check_run","status":202}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var printed strings.Builder
	if err := readings(t.Context(), []string{"-nats", "nats://127.0.0.1:1", "-memory", filepath.Join(dir, "none"), "-phases", filepath.Join(dir, "none"), "-out", out, sent}, &printed); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got readingsResult
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Receipts.NotRead == "" || got.Receipts.IDsSent != 1 || got.Memory.NotRead == "" {
		t.Errorf("the readings are %s, want none read and one delivery sent", printed.String())
	}

}

// The reading counts as sent what the listener stores with a receipt, by the listener's own rule. The
// background has such deliveries too, for a merge queue sends more than the intake's kinds.
func TestTheDeliveriesWithAReceiptAreTheOnesThatTheListenerCopies(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"check_run", "check_suite", "workflow_job", "workflow_run", "status", "merge_group", "pull_request", "push", "issue_comment"} {
		for _, action := range []string{"created", "completed", "enqueued", "dequeued", "synchronize"} {
			body := fmt.Sprintf(`{"action":%q,"state":"success","context":"c","sha":%q,"repository":{"id":1,"name":"r","full_name":"o/r","owner":{"login":"o"}},%q:{"id":5,"number":7,"head_sha":%[2]q,"head":{"sha":%[2]q},"run_attempt":1}}`,
				action, headSHA(1), event)
			var decoded map[string]any
			if err := json.Unmarshal([]byte(body), &decoded); err != nil {
				t.Fatal(err)
			}
			_, copied := contracts.GithubCICopy(contracts.GithubEnvelopeInput{Event: event, Delivery: "d", Body: decoded}, []byte(body))
			if got := copiedToReceipts(event, action); got != copied {
				t.Errorf("a %s %s counts as sent with a receipt: %v, and the listener copies it: %v", event, action, got, copied)
			}
		}
	}
}
