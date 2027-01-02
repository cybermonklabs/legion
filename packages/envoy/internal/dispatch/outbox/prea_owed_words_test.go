package outbox

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const taskADeliveryTable = "event_delivery_state"

const taskARoutineTarget = "routine-target:"

func TestAPreviousReleaseReadsTaskAsOwedWordsInTheCopyRule(t *testing.T) {
	t.Parallel()
	s1 := contracts.LegacyAgentSubject("s1")
	role := contracts.RoleTopicPrefix + "reviewer"
	const current = `(select last_seq from issues where key = 'T-1')`
	for _, row := range []struct {
		name  string
		owed  []string
		seq   string
		holds bool
	}{
		{name: "Task A's routine-target entry for the session", owed: []string{taskARoutineTarget + s1}, seq: current},
		{name: "control: the session's plain entry", owed: []string{s1}, seq: current, holds: true},
		{name: "Task A's routine-target entry for the role", owed: []string{taskARoutineTarget + role}, seq: current},
		{name: "control: the role's plain entry", owed: []string{role}, seq: current, holds: true},
		{name: "Task A's routine-target entry recorded before the comment", owed: []string{taskARoutineTarget + s1}, seq: current + " - 1", holds: true},
		{name: "Task A's search-intake entry", owed: []string{"search-intake:" + s1}, seq: current},
		{name: "Task A's unclassified entry", owed: []string{"unclassified:" + s1}, seq: current},
		{name: "Task A's issue-architect word", owed: []string{"issue-architect"}, seq: current},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			earlier, comment, _ := earlierEventAndComment(t, database, events.NewBroker())
			if _, err := database.Pool.Exec(ctx, `update `+taskADeliveryTable+` set owed_keys = $2, owed_seq = `+row.seq+` where id = $1`,
				earlier.ID, row.owed); err != nil {
				t.Fatalf("record the earlier event as owing %v: %v", row.owed, err)
			}
			holds := func(_ context.Context, held string) bool { return held == "reviewer" }
			by, err := copyrule.Holder(ctx, database.Pool, comment.ID, s1, holds)
			if err != nil {
				t.Fatalf("read the rule: %v", err)
			}
			t.Logf("PREA copy rule, %s: owed %v, s1's copy waits behind %s", row.name, row.owed, describeHolder(by))
			if (by != nil) != row.holds || (by != nil && by.EventID != earlier.ID) {
				t.Errorf("owed %v: s1's copy waits behind %s, want holding %v (event %d)", row.owed, describeHolder(by), row.holds, earlier.ID)
			}
		})
	}
}

func TestAPreviousReleaseSendsACopyTaskAOwesAsRoutineOnce(t *testing.T) {
	t.Parallel()
	s1 := contracts.LegacyAgentSubject("s1")
	for _, row := range []struct {
		name    string
		owed    []string
		reached bool
		want    int
	}{
		{name: "Task A's routine-target entry", owed: []string{taskARoutineTarget + s1}, want: 1},
		{name: "control: the entry this release writes", want: 1},
		{name: "control: the copy recorded as reached", owed: []string{taskARoutineTarget + s1}, reached: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s1Subject := sessionCopySubject(t)
			database := storetest.Open(t)
			broker := events.NewBroker()
			earlier, _, _ := earlierEventAndComment(t, database, broker)
			publisher := &recordingPublisher{failTopic: s1Subject}
			deps := Deps{Store: database, Publisher: publisher, Broker: broker}
			holding(t, deps).scan(ctx, unfenced{})
			owed, next, attempts, _ := eventRecord(t, database, earlier.ID)
			if next == nil || attempts == 0 || publishedAt(t, database, earlier.ID) != nil {
				t.Fatalf("the earlier event owes %v with next attempt %v and %d attempts, want it backed off and unpublished", owed, next, attempts)
			}
			_, _, reachedFirst := eventState(t, database, earlier.ID)
			t.Logf("PREA first record: owed_keys %v, published_destinations %v, s1 subject %s", owed, reachedFirst, s1Subject)
			if row.owed != nil {
				if _, err := database.Pool.Exec(ctx, `update `+taskADeliveryTable+` set owed_keys = $2 where id = $1`, earlier.ID, row.owed); err != nil {
					t.Fatalf("write Task A's owed words %v: %v", row.owed, err)
				}
			}
			if row.reached {
				if _, err := database.Pool.Exec(ctx, `update `+taskADeliveryTable+` set published_destinations = array_append(published_destinations, $2::text) where id = $1`,
					earlier.ID, s1Subject); err != nil {
					t.Fatalf("record %s as reached: %v", s1Subject, err)
				}
			}
			publisher.setFailTopic("")
			dueNow(t, database, earlier.ID)
			holding(t, deps).scan(ctx, unfenced{})
			afterRetry := sendsOf(publisher, earlier.ID)
			holding(t, deps).scan(ctx, unfenced{})
			afterNext := sendsOf(publisher, earlier.ID)
			owedAfter, _, _, _ := eventRecord(t, database, earlier.ID)
			t.Logf("PREA %s: sends of the earlier event after the retry %v, after the next scan %v, owed_keys %v", row.name, afterRetry, afterNext, owedAfter)
			if afterNext[s1Subject] != row.want {
				t.Errorf("s1 was sent the earlier event %d times, want %d", afterNext[s1Subject], row.want)
			}
			for subject, count := range afterNext {
				if count > 1 {
					t.Errorf("the earlier event went to %s %d times, want once", subject, count)
				}
				if afterRetry[subject] != count {
					t.Errorf("the scan after the retry sent the earlier event to %s again (%d, then %d)", subject, afterRetry[subject], count)
				}
			}
			if publishedAt(t, database, earlier.ID) == nil {
				t.Errorf("the earlier event is unpublished after the retry; owed_keys %v", owedAfter)
			}
		})
	}
}

func sendsOf(publisher *recordingPublisher, eventID int64) map[string]int {
	counts := map[string]int{}
	for _, item := range publisher.all() {
		if item.EventID == envelopeKey(eventID) {
			counts[item.Topic]++
		}
	}
	return counts
}

func sessionCopySubject(t *testing.T) string {
	t.Helper()
	database := storetest.Open(t)
	broker := events.NewBroker()
	earlier, _, _ := earlierEventAndComment(t, database, broker)
	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(context.Background(), unfenced{})
	var found []string
	for subject := range sendsOf(publisher, earlier.ID) {
		if strings.HasSuffix(subject, ".s1") {
			found = append(found, subject)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the earlier event went to s1 on %v, want one subject", found)
	}
	return found[0]
}
