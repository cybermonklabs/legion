package store

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// listMatchingInterests is how many interest rows the registry of
// TestListMatchingOverTwentyThousandInterestsAnswersOnlyTheTopicsFollowers holds, and
// listMatchingFollowers how many of them follow its topic.
const (
	listMatchingInterests = 20_000
	listMatchingFollowers = 50
)

// listMatchingTopic is the topic the test asks for, in its project form; its old form is
// notifications.dispatch.issue.INFRA-7.created (contracts.TopicForms).
const listMatchingTopic = "notifications.dispatch.issue.INFRA.INFRA-7.created"

// listMatchingFollowing is the topics a follower of listMatchingTopic follows, one each by turns:
// the topic in each of its forms, a wildcard over it in each form, one over any project's issue
// event of its kind, and one over every Dispatch topic. listMatchingNearMisses is what the other
// rows follow beside their own agent subject, one each by turns, none of which matches the topic
// in either form: another issue whose key the topic's key begins, another issue of the project,
// another event of the issue, another project, the issue's own subject with no event, another
// event of any project's issues, and topics of other families.
var (
	listMatchingFollowing = []string{
		listMatchingTopic,
		"notifications.dispatch.issue.INFRA-7.created",
		"notifications.dispatch.issue.INFRA-7.>",
		"notifications.dispatch.issue.INFRA.>",
		"notifications.dispatch.issue.*.*.created",
		"notifications.dispatch.>",
	}
	listMatchingNearMisses = []string{
		"notifications.dispatch.issue.INFRA-70.>",
		"notifications.dispatch.issue.INFRA.INFRA-8.>",
		"notifications.dispatch.issue.INFRA-7.updated",
		"notifications.dispatch.issue.OTHER.>",
		"notifications.dispatch.issue.INFRA-7",
		"notifications.dispatch.issue.*.*.updated",
		"notifications.team.squad-07",
		"notifications.github.repo-07.>",
	}
)

// Over 20,000 interest rows on 50 machines, stopped rows among them, the interests read for one
// topic (ListMatching, which GET /v1/interests/?subject= reads) answers the topic's 50 followers
// and no other row, each once and as it is stored, in session id order. A follower follows the
// topic in either of its forms or through a wildcard (listMatchingFollowing), and every other row
// follows near misses (listMatchingNearMisses); a scan of every row with listenerwire.Match over both
// forms of the topic and of each row's topics (contracts.TopicForms) names the same 50, so the
// rows are what the test says they are. A topic nobody follows answers no row. The rows are
// written to the bucket before the registry opens, so its first read of the bucket, which
// WaitForCacheReady waits for, holds every one. Control: a ListMatching that answers interests
// that do not follow the topic fails here.
func TestListMatchingOverTwentyThousandInterestsAnswersOnlyTheTopicsFollowers(t *testing.T) {
	t.Parallel()
	rows := map[string]Interest{}
	put := func(id string, i int, topics ...string) {
		item := Interest{SessionID: id, MachineID: fmt.Sprintf("machine-%02d", i%50), Dir: "/interest/" + id,
			Topics: append([]string{contracts.LegacyAgentSubject(id)}, topics...)}
		if i%5 == 0 {
			item.MachineID, item.Stopped = "", true
		}
		rows[id] = item
	}
	followers := make([]string, 0, listMatchingFollowers)
	for i := range listMatchingFollowers {
		id := fmt.Sprintf("ses_follower_%02d", i)
		put(id, i, listMatchingFollowing[i%len(listMatchingFollowing)])
		followers = append(followers, id)
	}
	for i := range listMatchingInterests - listMatchingFollowers {
		put(fmt.Sprintf("ses_other_%05d", i), i, listMatchingNearMisses[i%len(listMatchingNearMisses)])
	}
	scanned := map[string]bool{}
	for _, form := range contracts.TopicForms(listMatchingTopic) {
		for _, key := range followingKeys(rows, form) {
			scanned[key] = true
		}
	}
	if keys := slices.Sorted(maps.Keys(scanned)); !slices.Equal(keys, followers) {
		t.Fatalf("a scan of the rows finds %d followers of %s, want the %d the test wrote: %v", len(keys), listMatchingTopic, len(followers), keys)
	}

	conn := bustest.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Storage: natsgo.FileStorage})
	fillInterestBucket(t, conn, rows)
	registry, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the interest registry's first read of the filled bucket: %v", err)
	}
	if all, err := registry.List(); err != nil || len(all) != listMatchingInterests {
		t.Fatalf("the registry lists %d interest rows (%v), want every one of the %d written", len(all), err, listMatchingInterests)
	}

	got, err := registry.ListMatching(listMatchingTopic)
	if err != nil {
		t.Fatalf("ListMatching(%s): %v", listMatchingTopic, err)
	}
	ids := interestIDs(got)
	if !slices.Equal(ids, followers) {
		t.Fatalf("ListMatching(%s) over %d rows answers %d rows, starting %v; want exactly its %d followers %v",
			listMatchingTopic, listMatchingInterests, len(ids), ids[:min(len(ids), listMatchingFollowers)], len(followers), followers)
	}
	for i, item := range got {
		if i > 0 && got[i-1].SessionID >= item.SessionID {
			t.Errorf("ListMatching answers %s after %s, want session id order", item.SessionID, got[i-1].SessionID)
		}
		want := rows[item.SessionID]
		if item.MachineID != want.MachineID || item.Stopped != want.Stopped || item.Dir != want.Dir || !slices.Equal(item.Topics, want.Topics) {
			t.Errorf("ListMatching answers %+v, want the row as stored %+v", item, want)
		}
	}
	if none, err := registry.ListMatching("notifications.slack.nobody"); err != nil || len(none) != 0 {
		t.Errorf("ListMatching of a topic nobody follows = %v (%v), want no row", interestIDs(none), err)
	}
}

// fillInterestBucket writes each of rows to the interest bucket conn reaches, under its session's
// key, as the row the registry writes (interestFixture). The writes are asynchronous publishes to
// the keys' subjects, as startRoleScanServer writes its role claim bucket, so tens of thousands are
// written in seconds; it returns once the server has acknowledged every one.
func fillInterestBucket(t *testing.T, conn *natsgo.Conn, rows map[string]Interest) {
	t.Helper()
	failed := make(chan error, 1)
	js, err := conn.JetStream(testnats.MaxWait(t), natsgo.PublishAsyncMaxPending(1024),
		natsgo.PublishAsyncErrHandler(func(_ natsgo.JetStream, msg *natsgo.Msg, err error) {
			select {
			case failed <- fmt.Errorf("write %s: %w", msg.Subject, err):
			default:
			}
		}))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for key, item := range rows {
		if _, err := js.PublishAsync(testnats.KVSubject(bus.InterestBucket, key), interestFixture(t, key, item, time.Now), natsgo.StallWait(untilGiveUp(t))); err != nil {
			t.Fatalf("write %s's interest row: %v", key, err)
		}
	}
	testwait.Receive(t, "the server to acknowledge every row written to the interest bucket", js.PublishAsyncComplete())
	select {
	case err := <-failed:
		t.Fatal(err)
	default:
	}
}
