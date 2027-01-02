// Package mergenewstest stores the lists of sessions that follow a pull request, and answers as GitHub
// does for its merge state.
package mergenewstest

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// OneInstallation gives every repository the same installation of the App.
func OneInstallation(context.Context, string, string) (int64, error) { return 1, nil }

// ConflictingRead is GitHub's answer that each of pulls is open at head and conflicts with main.
func ConflictingRead(pulls []mergestate.PullRequest, head string) mergestate.Read {
	read := mergestate.Read{Answers: map[mergestate.PullRequest]mergestate.Answer{}, Sent: true}
	for _, p := range pulls {
		read.Answers[p] = mergestate.Answer{PullRequest: p, State: "OPEN", Head: head, Base: "main", Mergeable: mergestate.Conflicting}
	}
	return read
}

// StoreSessionList stores in the log the one list of session, which follows topics.
func StoreSessionList(t testing.TB, client *bus.Client, session string, topics ...string) {
	t.Helper()
	const lane = native.SessionListPrefix + ">"
	js, wait := client.JS(), natsgo.Context(testwait.Context(t))
	info, err := js.StreamInfo(bus.Stream, wait)
	if err != nil {
		t.Fatalf("read %s before it carries the session lists: %v", bus.Stream, err)
	}
	if !slices.Contains(info.Config.Subjects, lane) {
		bustest.SetStreamSubjects(t, js, append(slices.Clone(info.Config.Subjects), lane))
	}
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: listentry.List{
		ContextID: strings.Repeat("c", 64), ListID: "list", Scope: json.RawMessage(`{}`), Topics: topics, TakenOff: map[string][]string{},
	}})
	if err != nil {
		t.Fatalf("encode the list of %s: %v", session, err)
	}
	if _, err := js.PublishMsg(&natsgo.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body}, wait); err != nil {
		t.Fatalf("store the list of %s: %v", session, err)
	}
}

// SessionLists reads the lists in the log until the test ends, with waits that last as long as the test.
func SessionLists(t testing.TB, client *bus.Client) *store.ListFollowers {
	t.Helper()
	return store.OpenListFollowers(t.Context(), client, clocktest.TimeoutsAtGiveUp(t, clock.Real()), bustest.Logger(t))
}
