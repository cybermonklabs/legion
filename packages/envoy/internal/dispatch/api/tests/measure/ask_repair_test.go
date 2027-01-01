//go:build testhooks

package measure_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/holdmeasure"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func documentWithAsks(blocks int) string {
	prose := strings.Repeat("The mailbox holds her history with each sender, and the server reads it when she asks. ", 10)
	question := strings.Repeat("Where this runs decides who can reach it and what it may send. ", 7)
	var document strings.Builder
	document.WriteString("# Plan\n\n")
	for block := range blocks {
		fmt.Fprintf(&document, "## Part %d\n\n%s\n\n:::ask{#decision-%d urgency=\"med\" multiple=\"false\"}\n%s\n\n", block, prose, block, strings.TrimSpace(question))
		for option := range 3 {
			fmt.Fprintf(&document, "- Choice %d: Nothing new is exposed and the sign-in stays on her own computer, and the next part waits for it.\n", option)
		}
		document.WriteString(":::\n\n")
	}
	return document.String()
}

func TestMeasureIssueAskRepair(t *testing.T) {
	for _, size := range []struct {
		name          string
		blocks, plain int
	}{{"today", 9, 3}, {"ten times", 90, 30}} {
		t.Run(size.name, func(t *testing.T) {
			tracer := &holdmeasure.Tracer{}
			f := testserver.NewRepairFixtureWith(t, 20*time.Millisecond, tracer, "", nil)
			document := documentWithAsks(size.blocks)
			issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Closed with open asks", document)
			for ask := range size.plain {
				apitest.CreateSessionAsk(t, f.Handler, issue.Key, fmt.Sprintf("Which region takes part %d?", ask))
			}
			asks := size.blocks + size.plain
			testwait.Until(t, "the issue to hold its open asks", func() (int, bool) {
				open := len(apitest.ReadIssueDetail(t, f.Handler, issue.Key).OpenAsks)
				return open, open == asks
			})
			testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
			closer := apitest.RepairActor("session-closer")
			handled := testserver.HandledIssueWakes(t, f, issue.Key)
			if _, err := f.Database.Pool.Exec(poolguard.WithTransactionTracking(context.Background()),
				`update issues set status = 'done', closed_at = now() - interval '1 hour', updated_at = now() where key = $1`, issue.Key); err != nil {
				t.Fatal(err)
			}
			testserver.AppendIssueEvent(t, f, issue.Key, "issue.closed", "done", closer)
			testserver.SignalIssueChange(t, f, issue.Key)
			testserver.AwaitIssueWake(t, f, issue.Key, handled)
			holdmeasure.Settle(t, f.Database.Pool)

			tracer.Reset()
			repair := testserver.RepairNow(t, f)
			if repair.Withdrawn != asks {
				t.Fatalf("MEASURE failed | the repair withdrew %d asks, want %d", repair.Withdrawn, asks)
			}
			var longest holdmeasure.Hold
			holds := tracer.Holds()
			for _, hold := range holds {
				if hold.Held() > longest.Held() {
					longest = hold
				}
			}
			label := fmt.Sprintf("issue-ask-repair, %s: %d open asks, %d of them in one document of %d B", size.name, asks, size.blocks, len(document))
			t.Logf("MEASURE holds | %s | %d", label, len(holds))
			longest.Report(t, label, nil)
			longest.List(t, "issue-ask-repair, "+size.name, 14)
		})
	}
}
