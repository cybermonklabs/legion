package cievents

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

func bytesHeld(t *testing.T, js natsgo.JetStreamContext) int {
	t.Helper()
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	return int(info.State.Bytes)
}

// A pass reads lost objects until their answers hold CIRepairAnswerBytesPerPass bytes, and objects that
// the record proves owed until theirs hold CIRepairNeedAnswerBytesPerPass. It asks before each read, so
// the last one can go over the limit. The rows set a lower limit.
//
//   - Commits owe 100 check runs each. With room for one byte a pass asks for the list of the first one.
//     With room for 150 answers the next pass asks for two lists, since the second goes at 100 answers,
//     and the pass after it for the last.
//   - With the needs at their limit after one read, the lost objects take the rest of the hundred. With the
//     lost objects at theirs after one read, all needs go that the pass can send.
//   - While no publish goes through, each pass stores the 30 answers that its limit has room for. Those of
//     the passes before wait in the outbox, and a pass that publishes them still reads 30 objects.
//   - The scan of the other missed copies ends at the limit too and leaves its place, so the next pass reads
//     the object after the last one.
//
// Controls: an answer of a lost object counts at its publish; an answer that waited counts in the pass that
// publishes it; each limit stops all reads; the scan does not ask for the limit; nothing counts.
func TestAPassEndsEachKindOfReadAtItsBytes(t *testing.T) {
	t.Parallel()
	t.Run("lists", func(t *testing.T) {
		t.Parallel()
		const heads, onEach = 4, 100
		rig := newNeedsRig(t)
		rig.loseCopies(heads * onEach)
		lists := make([]string, heads)
		for head := range lists {
			sha := headSHA(790 + head)
			checks := make([]githubObject, onEach)
			for n := range checks {
				id := int64(1000*(head+1) + n)
				rig.receipt(head*onEach+n+1, sha, contracts.GithubCheckRun, id, "", 0)
				checks[onEach-1-n] = checkAt(sha, id)
			}
			lists[head] = checksPage(sha, 1)
			rig.set(lists[head], listOf("check_runs", checks, onEach))
		}
		empty := bytesHeld(t, rig.js)
		rig.step.answerBytes = 1
		pass := func(minute int, want []string) {
			t.Helper()
			if got := rig.passAt(mins(minute), time.Minute); !slices.Equal(got, want) {
				t.Fatalf("with room for %d bytes the pass asked for %q, want %q\n%s", rig.step.answerBytes, got, want, rig.logs)
			}
		}
		pass(29, lists[:1])
		rig.step.answerBytes = (bytesHeld(t, rig.js) - empty) * 3 / 2
		pass(34, lists[1:3])
		pass(39, lists[3:])
	})

	const statuses, runs = 15, 45
	for _, row := range []struct {
		name string
		at   func(s *RepairStep)
		want passReads
	}{
		{"the needs at their limit", func(s *RepairStep) { s.needAnswerBytes = 1 }, passReads{lost: CIRepairReadsPerPass - 1}},
		{"the lost objects at theirs", func(s *RepairStep) { s.answerBytes = 1 }, passReads{statuses: NeedGraphQLReadsPerPass, runs: runs, lost: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: "acme", id: 101, objects: 2 * CIRepairReadsPerPass, used: 1,
				reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
			rig := newBudgetRig(t, budgetSetup{}, acme)
			rig.seedNeeds(statuses, runs)
			rig.seen(acme)
			rig.step.ReadPace = time.Millisecond
			row.at(rig.step)
			rig.pass(t.Context())
			got := rig.readSoFar(statuses)
			if needs := got.statuses + got.runs; row.want.lost > 1 && needs == 1 {
				got.statuses, got.runs = 0, 0
			}
			if got.statuses != row.want.statuses || got.runs != row.want.runs || got.lost != row.want.lost {
				t.Errorf("GitHub was asked for %+v, want %+v and, at the limit of the needs, one of them\n%s", got, row.want, rig.logs)
			}
		})
	}

	t.Run("no publish goes through", func(t *testing.T) {
		t.Parallel()
		const room = 30
		acme := &budgetAccount{name: "acme", id: 101, objects: 5 * room, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
		rig := newBudgetRig(t, budgetSetup{}, acme)
		rig.seen(acme)
		rig.step.ReadPace = time.Millisecond
		rig.step.answerBytes = 1
		empty := bytesHeld(t, rig.jetStream())
		if read := rig.pass(t.Context()); len(read) != 1 {
			t.Fatalf("with room for one byte the pass read %v, want one object\n%s", read, rig.logs)
		}
		one := bytesHeld(t, rig.jetStream()) - empty
		rig.step.answerBytes = room*one - one/2
		refused := errors.New("the broker takes no message")
		for i, pass := range []struct {
			refused error
			waiting int
		}{{refused, room}, {refused, 2 * room}, {nil, 0}} {
			rig.step.publishRefused = func() error { return pass.refused }
			if read := rig.pass(t.Context()); len(read) != room {
				t.Errorf("pass %d read %d objects, want the %d whose answers fit", i+1, len(read), room)
			}
			if waiting := rig.count(`select count(*) from ci_repair_outbox`); waiting != pass.waiting {
				t.Errorf("after pass %d %d answers wait, want %d\n%s", i+1, waiting, pass.waiting, rig.logs)
			}
		}
	})

	t.Run("the scan of the other missed copies", func(t *testing.T) {
		t.Parallel()
		rig := newCIAllowanceRepairRig(t, []exactCIReceipt{
			{raw: 4, receipt: 7, id: 91, guid: "allowance-first"},
			{raw: 5, receipt: 8, id: 92, guid: "allowance-second"},
		}, 0, 4, 5)
		rig.step.ReadsPerPass, rig.step.answerBytes = CIRepairReadsPerPass, 1
		for claimed := 1; claimed <= 2; claimed++ {
			if err := rig.pass(t); err != nil {
				t.Fatal(err)
			}
			requireCIAllowanceDebts(t, rig, claimed, 0)
		}
	})
}

// The bytes of an answer that a pass counts when it stores it are those that the stream counts for its
// message, also where the hub stores it under a keyed id. Controls: the count leaves out the subject; it
// takes the readable id in place of the stored one.
func TestAStoredAnswerCountsAsItsMessage(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		t.Run(fmt.Sprintf("with a message id key %t", keyed), func(t *testing.T) {
			t.Parallel()
			rig := newNeedsRig(t)
			publisher := rig.step.Publisher
			if keyed {
				publisher.Bus = keyedClient(t, publisher.Bus.Connection().ConnectedUrl())
			}
			subject := contracts.GithubCIRepairSubject("octo-org", "octo-repo")
			in := contracts.RepairInput{Kind: contracts.GithubCheckRun, Repo: testRepo, ObjectID: 7, HeadSHA: headSHA(790), Reason: contracts.RepairOverdue,
				Need: receiptNeed, Boundary: 3, BoundaryEpoch: rig.epoch, ReadAt: mins(20), Status: http.StatusOK,
				Body: []byte(runJSON(7, 1, testApp, headSHA(790), "completed", "success", mins(15)))}
			counted, err := publisher.StoredBytes(subject, in)
			if err != nil {
				t.Fatal(err)
			}
			before := bytesHeld(t, rig.js)
			acks, _, err := publisher.PublishInputs(t.Context(), subject, []contracts.RepairInput{in})
			if err != nil {
				t.Fatal(err)
			}
			if held := bytesHeld(t, rig.js) - before; counted != held || counted != acks[0].Bytes {
				t.Errorf("the answer counts %d bytes, its acknowledgement says %d and the stream grew by %d, want one number", counted, acks[0].Bytes, held)
			}
		})
	}
}

func keyedClient(t *testing.T, url string) *envoybustest.Client {
	t.Helper()
	path := filepath.Join(t.TempDir(), "message-id-key")
	if err := os.WriteFile(path, []byte(strings.Repeat("19", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	seed := testnats.SeedOnly("")
	return envoybustest.TestClient(t, url, envoybustest.Answered(t, envoybustest.WithEnvironment(func(name string) (string, bool) {
		if name == "ENVOY_MESSAGE_ID_KEY_FILE" {
			return path, true
		}
		return seed(name)
	}))...)
}
