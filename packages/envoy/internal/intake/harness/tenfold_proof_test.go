//go:build intake_harness && unix

package harness

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTenfoldFollowAdvancesSeenOnlyAfterVisitReturns(t *testing.T) {
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const stream = "TENFOLD_FOLLOW_TEST"
	testnats.CreateStreamOn(t, conn, nats.StreamConfig{
		Name:     stream,
		Subjects: []string{"tenfold.follow.>"},
		Storage:  nats.MemoryStorage,
	})
	if _, err := js.Publish("tenfold.follow.a", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("tenfold.follow.b", []byte("two")); err != nil {
		t.Fatal(err)
	}

	enteredSecond := make(chan struct{})
	releaseSecond := make(chan struct{})
	var visited []uint64
	var mu sync.Mutex
	reader := tenfoldFollow(t, js, stream, "tenfold.follow.>", 1, false, func(_ *nats.Msg, metadata *nats.MsgMetadata) {
		if metadata.Sequence.Stream == 2 {
			close(enteredSecond)
			<-releaseSecond
		}
		mu.Lock()
		visited = append(visited, metadata.Sequence.Stream)
		mu.Unlock()
	})
	t.Cleanup(func() {
		select {
		case <-releaseSecond:
		default:
			close(releaseSecond)
		}
	})

	select {
	case <-enteredSecond:
	case <-time.After(5 * time.Second):
		t.Fatal("tenfoldFollow did not invoke visit for sequence 2")
	}
	seen, count, err := reader.Seen()
	if err != nil || seen != 1 || count != 1 {
		t.Fatalf("Seen while visit(2) is still running = (seq=%d, count=%d, err=%v), want (1, 1, nil)", seen, count, err)
	}
	if tenfoldAwaitReader(reader, 2, 120*time.Millisecond) {
		t.Fatal("tenfoldAwaitReader declared sequence 2 complete before visit returned")
	}

	close(releaseSecond)
	if !tenfoldAwaitReader(reader, 2, 5*time.Second) {
		seen, count, err := reader.Seen()
		t.Fatalf("tenfoldAwaitReader did not observe sequence 2 after visit returned: seq=%d count=%d err=%v", seen, count, err)
	}
	seen, count, err = reader.Seen()
	if err != nil || seen != 2 || count != 2 {
		t.Fatalf("Seen after visit(2) returned = (seq=%d, count=%d, err=%v), want (2, 2, nil)", seen, count, err)
	}
	mu.Lock()
	gotVisited := slices.Clone(visited)
	mu.Unlock()
	if !slices.Equal(gotVisited, []uint64{1, 2}) {
		t.Fatalf("visited sequences = %v, want [1 2]", gotVisited)
	}
}

func TestTenfoldDurableSamplerReadsConcurrentlyInStableOrder(t *testing.T) {
	t.Run("concurrent three-way barrier and stable evidence order", func(t *testing.T) {
		srv := testnats.StartWithoutJetStream(t)
		responder, err := nats.Connect(srv.URL(), nats.Name(t.Name()+"-responder"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(responder.Close)
		client, err := nats.Connect(srv.URL(), nats.Name(t.Name()+"-client"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		js, err := client.JetStream()
		if err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var allOnce sync.Once
		replies := map[string]string{}
		allArrived := make(chan struct{})
		sub, err := responder.Subscribe("$JS.API.CONSUMER.INFO.>", func(msg *nats.Msg) {
			parts := strings.Split(msg.Subject, ".")
			durable := parts[len(parts)-1]
			mu.Lock()
			replies[durable] = msg.Reply
			ready := len(replies) == 3
			mu.Unlock()
			if ready {
				allOnce.Do(func() { close(allArrived) })
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
		if err := responder.FlushTimeout(5 * time.Second); err != nil {
			t.Fatal(err)
		}

		dir := t.TempDir()
		log := tenfoldOpenLog(t, dir, "durable-samples.jsonl")
		sampler := &tenfoldDurableSampler{js: js, log: log, latest: map[string]tenfoldDurable{}}
		armedAt := time.Now()
		sampler.ArmBacklog(armedAt)

		done := make(chan struct{})
		go func() {
			defer close(done)
			sampler.readAll(context.Background())
		}()

		select {
		case <-allArrived:
		case <-time.After(2 * time.Second):
			t.Fatal("readAll did not issue all three ConsumerInfo requests concurrently")
		}

		// Answer in reverse order with staggered timestamps so evidence order and per-reading
		// timestamps are tested independently of request order.
		answer := func(stream, durable string) {
			mu.Lock()
			reply := replies[durable]
			mu.Unlock()
			payload, err := json.Marshal(nats.ConsumerInfo{
				Stream:        stream,
				Name:          durable,
				NumPending:    0,
				NumAckPending: 0,
				Delivered:     nats.SequenceInfo{Stream: 7, Consumer: 7},
				AckFloor:      nats.SequenceInfo{Stream: 7, Consumer: 7},
			})
			if err != nil {
				t.Errorf("marshal consumer info for %s: %v", durable, err)
				return
			}
			if err := responder.Publish(reply, payload); err != nil {
				t.Errorf("reply for %s: %v", durable, err)
			}
			_ = responder.FlushTimeout(2 * time.Second)
		}
		answer(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable)
		time.Sleep(15 * time.Millisecond)
		answer(bus.IntakeDeliveriesStream, bus.IntakeSlackDurable)
		time.Sleep(15 * time.Millisecond)
		answer(bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable)

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("readAll did not join all three concurrent requests")
		}
		finishedAt := time.Now()

		pendingReading, okPending := sampler.Latest(bus.IntakeCIPendingDurable)
		slackReading, okSlack := sampler.Latest(bus.IntakeSlackDurable)
		githubReading, okGitHub := sampler.Latest(bus.IntakeGitHubDurable)
		if !okPending || !okSlack || !okGitHub {
			t.Fatalf("Latest missing readings: github=%t slack=%t pending=%t", okGitHub, okSlack, okPending)
		}
		for _, r := range []tenfoldDurable{githubReading, slackReading, pendingReading} {
			if r.ReadAt.Before(armedAt) || r.ReadAt.After(finishedAt) {
				t.Fatalf("durable %s ReadAt=%s outside [%s, %s]", r.Durable, r.ReadAt, armedAt, finishedAt)
			}
		}
		wantZeroAt := githubReading.ReadAt
		if slackReading.ReadAt.After(wantZeroAt) {
			wantZeroAt = slackReading.ReadAt
		}
		zeroAt, gotGitHub, gotSlack, _, zero := sampler.BacklogZero()
		if !zero {
			t.Fatal("BacklogZero did not fire when both delivery durables reported NumPending=0")
		}
		if !zeroAt.Equal(wantZeroAt) || !gotGitHub.ReadAt.Equal(githubReading.ReadAt) || !gotSlack.ReadAt.Equal(slackReading.ReadAt) {
			t.Fatalf("BacklogZero timestamps inconsistent: zeroAt=%s want=%s github=%s slack=%s", zeroAt, wantZeroAt, gotGitHub.ReadAt, gotSlack.ReadAt)
		}

		log.flush()
		file, err := os.Open(filepath.Join(dir, "durable-samples.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		var order []string
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			var row tenfoldDurable
			if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
				t.Fatal(err)
			}
			order = append(order, row.Durable)
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		wantOrder := []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable, bus.IntakeCIPendingDurable}
		if !slices.Equal(order, wantOrder) {
			t.Fatalf("evidence durable order = %v, want %v", order, wantOrder)
		}
	})

	t.Run("real JetStream durables decode and respect pre-arm readings", func(t *testing.T) {
		_, uri := testnats.Start(t)
		conn := testnats.Connect(t, uri)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		testnats.CreateStreamOn(t, conn, nats.StreamConfig{
			Name:     bus.IntakeDeliveriesStream,
			Subjects: []string{bus.IntakeDeliverySubjects + ".>"},
			Storage:  nats.MemoryStorage,
		})
		testnats.CreateStreamOn(t, conn, nats.StreamConfig{
			Name:     bus.IntakeCIPendingStream,
			Subjects: []string{bus.IntakeCIPendingSubjects + ".>"},
			Storage:  nats.MemoryStorage,
		})
		for _, spec := range []struct{ stream, durable, filter string }{
			{bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable, bus.IntakeDeliverySubjects + ".github.>"},
			{bus.IntakeDeliveriesStream, bus.IntakeSlackDurable, bus.IntakeDeliverySubjects + ".slack.>"},
			{bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable, bus.IntakeCIPendingSubjects + ".github.>"},
		} {
			if _, err := js.AddConsumer(spec.stream, &nats.ConsumerConfig{
				Durable:       spec.durable,
				FilterSubject: spec.filter,
				AckPolicy:     nats.AckExplicitPolicy,
			}); err != nil {
				t.Fatalf("add consumer %s/%s: %v", spec.stream, spec.durable, err)
			}
		}

		log := tenfoldOpenLog(t, t.TempDir(), "durable-real.jsonl")
		sampler := &tenfoldDurableSampler{js: js, log: log, latest: map[string]tenfoldDurable{}}
		sampler.ArmBacklog(time.Now().Add(time.Hour))
		sampler.readAll(context.Background())
		if _, _, _, _, zero := sampler.BacklogZero(); zero {
			t.Fatal("BacklogZero fired for readings taken before armed")
		}
		sampler.ArmBacklog(time.Now())
		sampler.readAll(context.Background())
		if _, _, _, _, zero := sampler.BacklogZero(); !zero {
			t.Fatal("BacklogZero did not fire for real empty JetStream durables after arming")
		}
	})
}

func TestTenfoldAwaitCopiesReconcilesPaginatedSubjectsAndRespectsDeadline(t *testing.T) {
	t.Run("real JetStream matches only exact pending copy subjects and respects short deadline", func(t *testing.T) {
		_, uri := testnats.Start(t)
		conn := testnats.Connect(t, uri)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		testnats.CreateStreamOn(t, conn, nats.StreamConfig{
			Name:     bus.IntakeCIPendingStream,
			Subjects: []string{bus.IntakeCIPendingSubjects + ".>"},
			Storage:  nats.MemoryStorage,
		})
		sendA := tenfoldSend{SenderID: "sender-alpha"}
		sendB := tenfoldSend{SenderID: "sender-beta"}
		sendMissing := tenfoldSend{SenderID: "sender-decoy-only"}
		tokA := bus.SenderToken(sendA.SenderID)
		tokB := bus.SenderToken(sendB.SenderID)
		tokMissing := bus.SenderToken(sendMissing.SenderID)

		for _, subject := range []string{
			bus.IntakeCIPendingSubjects + ".github." + tokA + ".att1.copy1",
			bus.IntakeCIPendingSubjects + ".github." + tokB + ".att2.copy2",
			bus.IntakeCIPendingFenceSubject,
			bus.IntakeCIPendingSubjects + ".github." + tokMissing + ".onlyattempt",
			bus.IntakeCIPendingSubjects + ".github." + tokMissing + ".att.copy.extra",
			bus.IntakeCIPendingSubjects + ".github." + tokMissing + "." + strings.Repeat("a", 23) + ".copy",
			bus.IntakeCIPendingSubjects + ".slack." + tokMissing + ".att.copy",
		} {
			if _, err := js.Publish(subject, []byte("x")); err != nil {
				t.Fatalf("publish %s: %v", subject, err)
			}
		}

		started := time.Now()
		got := tenfoldAwaitCopies(t, js, []tenfoldSend{sendA, sendB, sendMissing}, started.Add(180*time.Millisecond))
		elapsed := time.Since(started)
		if got.found != 2 || !slices.Equal(got.missing, []string{sendMissing.SenderID}) {
			t.Fatalf("tenfoldAwaitCopies = %+v, want found=2 missing=[%s]", got, sendMissing.SenderID)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("tenfoldAwaitCopies slept past caller deadline: elapsed=%s", elapsed)
		}
	})

	t.Run("paginated StreamInfo reconciliation, follower rejection, and past-deadline zero requests", func(t *testing.T) {
		srv := testnats.StartWithoutJetStream(t)
		responder, err := nats.Connect(srv.URL(), nats.Name(t.Name()+"-responder"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(responder.Close)
		client, err := nats.Connect(srv.URL(), nats.Name(t.Name()+"-client"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		js, err := client.JetStream()
		if err != nil {
			t.Fatal(err)
		}

		sends := []tenfoldSend{
			{SenderID: "page-1-sender"},
			{SenderID: "page-2-sender"},
			{SenderID: "page-3-sender"},
		}
		prefix := bus.IntakeCIPendingSubjects + ".github."
		allSubjects := []string{
			prefix + bus.SenderToken(sends[0].SenderID) + ".a1.c1",
			prefix + bus.SenderToken("unrelated-1") + ".a1.c1",
			prefix + bus.SenderToken(sends[1].SenderID) + ".a2.c2",
			prefix + bus.SenderToken("unrelated-2") + ".a2.c2",
			prefix + bus.SenderToken(sends[2].SenderID) + ".a3.c3",
		}
		slices.Sort(allSubjects)

		type pagedResponse struct {
			Total  int `json:"total"`
			Offset int `json:"offset"`
			Limit  int `json:"limit"`
			*nats.StreamInfo
		}

		var mode atomic.Int32 // 0 = follower, 1 = paginated leader
		var requests atomic.Int32
		var pagesSeen atomic.Int32
		sub, err := responder.Subscribe("$JS.API.STREAM.INFO."+bus.IntakeCIPendingStream, func(msg *nats.Msg) {
			requests.Add(1)
			var req nats.StreamInfoRequest
			_ = json.Unmarshal(msg.Data, &req)
			cluster := &nats.ClusterInfo{
				Name:     "tenfold",
				Leader:   "n1",
				Replicas: []*nats.PeerInfo{{Name: "n2", Current: true}},
			}
			if mode.Load() == 0 {
				// Answering server names another peer as leader: follower reply must be refused.
				cluster = &nats.ClusterInfo{
					Name:     "tenfold",
					Leader:   "n2",
					Replicas: []*nats.PeerInfo{{Name: "n2", Current: true}},
				}
			}
			const pageSize = 2
			start := min(req.Offset, len(allSubjects))
			end := min(start+pageSize, len(allSubjects))
			page := map[string]uint64{}
			for _, subject := range allSubjects[start:end] {
				page[subject] = 1
			}
			if mode.Load() == 1 {
				pagesSeen.Add(1)
			}
			body, err := json.Marshal(pagedResponse{
				Total:  len(allSubjects),
				Offset: start,
				Limit:  pageSize,
				StreamInfo: &nats.StreamInfo{
					Config:  nats.StreamConfig{Name: bus.IntakeCIPendingStream},
					State:   nats.StreamState{Msgs: uint64(len(allSubjects)), Subjects: page},
					Cluster: cluster,
				},
			})
			if err != nil {
				t.Errorf("marshal stream info: %v", err)
				return
			}
			_ = responder.Publish(msg.Reply, body)
			_ = responder.FlushTimeout(2 * time.Second)
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
		if err := responder.FlushTimeout(5 * time.Second); err != nil {
			t.Fatal(err)
		}

		// Follower answers must be refused and surfaced in readErrors.
		mode.Store(0)
		followerGot := tenfoldAwaitCopies(t, js, sends, time.Now().Add(180*time.Millisecond))
		if followerGot.found != 0 || len(followerGot.missing) != len(sends) {
			t.Fatalf("follower reply accepted copies: %+v", followerGot)
		}
		if len(followerGot.readErrors) == 0 || !strings.Contains(followerGot.readErrors[0], "follower") {
			t.Fatalf("follower refusal not surfaced in readErrors: %+v", followerGot.readErrors)
		}

		// Paginated leader listing across 3 pages reconciles every expected sender.
		mode.Store(1)
		pagesSeen.Store(0)
		got := tenfoldAwaitCopies(t, js, sends, time.Now().Add(5*time.Second))
		if got.found != len(sends) || len(got.missing) != 0 || len(got.readErrors) != 0 {
			t.Fatalf("paginated reconciliation failed: %+v", got)
		}
		if pagesSeen.Load() < 3 {
			t.Fatalf("expected 3 paginated StreamInfo requests, saw %d", pagesSeen.Load())
		}

		// Past-deadline calls must not issue any request.
		beforePast := requests.Load()
		pastGot := tenfoldAwaitCopies(t, js, sends, time.Now().Add(-time.Second))
		if requests.Load() != beforePast || len(pastGot.missing) != len(sends) {
			t.Fatalf("past-deadline tenfoldAwaitCopies issued %d requests (got %+v)", requests.Load()-beforePast, pastGot)
		}
		_, emptied, emptyErr := tenfoldAwaitPendingEmpty(js, time.Now().Add(-time.Second))
		if emptied || emptyErr == nil || requests.Load() != beforePast {
			t.Fatalf("past-deadline tenfoldAwaitPendingEmpty = (emptied=%t, err=%v, extraRequests=%d)", emptied, emptyErr, requests.Load()-beforePast)
		}
	})
}

func TestIntakeCIEventsMeasurementCompletenessAndNoOutputReasons(t *testing.T) {
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	testnats.CreateStreamOn(t, conn, nats.StreamConfig{
		Name:     bus.CIEventsStream,
		Subjects: []string{bus.CISubjects + ".>"},
		Storage:  nats.FileStorage,
	})

	jobBody := []byte(`{"action":"completed","repository":{"id":9007199254740997,"full_name":"owner/repo"},"workflow_job":{"id":9007199254740993,"run_id":9007199254740995,"run_attempt":2,"status":"completed","conclusion":"success","labels":["linux","x64"]}}`)
	runBody := []byte(`{"action":"completed","repository":{"id":9007199254740997,"full_name":"owner/repo"},"workflow_run":{"id":9007199254740995,"run_attempt":2,"status":"completed","conclusion":null}}`)
	checkBody := []byte(`{"action":"completed","repository":{"id":9007199254740997,"full_name":"owner/repo"},"check_run":{"id":9007199254741005,"status":"completed","app":{"id":1000015}}}`)
	pushBody := []byte(`{"repository":{"id":9007199254740997,"full_name":"owner/repo"}}`)
	missingRepoID := []byte(`{"action":"completed","repository":{"full_name":"owner/repo"},"check_run":{"id":123}}`)
	badLabel := []byte(`{"action":"completed","repository":{"id":1,"full_name":"owner/repo"},"workflow_job":{"id":123,"labels":[42]}}`)
	trailingJSON := []byte(`{"action":"completed","repository":{"id":1,"full_name":"owner/repo"},"check_run":{"id":123}} trailing`)

	sends := map[string]ciMeasureInput{
		"id-job":      ciMeasurePlanInput("id-job", "job.json", "workflow_job", "completed", jobBody),
		"id-run":      ciMeasurePlanInput("id-run", "run.json", "workflow_run", "completed", runBody),
		"id-check":    ciMeasurePlanInput("id-check", "check.json", "check_run", "completed", checkBody),
		"id-push":     ciMeasurePlanInput("id-push", "push.json", "push", "", pushBody),
		"id-no-repo":  ciMeasurePlanInput("id-no-repo", "bad-repo.json", "check_run", "completed", missingRepoID),
		"id-bad-lbl":  ciMeasurePlanInput("id-bad-lbl", "bad-label.json", "workflow_job", "completed", badLabel),
		"id-trailing": ciMeasurePlanInput("id-trailing", "trailing.json", "check_run", "completed", trailingJSON),
	}

	if !sends["id-job"].Projectable || !sends["id-run"].Projectable || !sends["id-check"].Projectable {
		t.Fatalf("valid CI deliveries marked non-projectable: %+v", sends)
	}
	wantReasons := map[string]string{
		"id-push":     "event_not_ci_kind:push",
		"id-no-repo":  "invalid_repository_id",
		"id-bad-lbl":  "invalid_workflow_job_label_element",
		"id-trailing": "invalid_json_body",
	}
	for id, want := range wantReasons {
		if sends[id].Projectable || sends[id].NoOutputReason != want {
			t.Fatalf("input %s = (projectable=%t, reason=%q), want (false, %q)", id, sends[id].Projectable, sends[id].NoOutputReason, want)
		}
	}

	publish := func(subject, id string) {
		t.Helper()
		msg := nats.NewMsg(subject)
		msg.Header.Set(nats.MsgIdHdr, "github."+id)
		msg.Data = []byte(`{"event":"` + id + `"}`)
		if _, err := js.PublishMsg(msg); err != nil {
			t.Fatalf("publish %s: %v", id, err)
		}
	}
	collect := func() ciMeasureSummary {
		t.Helper()
		info, err := js.StreamInfo(bus.CIEventsStream)
		if err != nil {
			t.Fatal(err)
		}
		return ciMeasureCollect(t, conn, info, sends)
	}

	// Empty stream satisfies byte equality and unmapped==0, but must fail completeness.
	empty := collect()
	if empty.Accounted != empty.StreamBytes || empty.Unmapped != 0 {
		t.Fatalf("empty stream baseline unexpected: accounted=%d bytes=%d unmapped=%d", empty.Accounted, empty.StreamBytes, empty.Unmapped)
	}
	if empty.Complete() || !slices.Equal(empty.MissingExpected, []string{"id-check", "id-job", "id-run"}) {
		t.Fatalf("empty stream must fail completeness with all expected IDs missing: %+v", empty)
	}

	// Partial output must fail naming the exact missing delivery ID.
	publish(bus.CISubjects+".owner.repo.workflow_job", "id-job")
	publish(bus.CISubjects+".owner.repo.workflow_run", "id-run")
	partial := collect()
	if partial.Complete() || !slices.Equal(partial.MissingExpected, []string{"id-check"}) {
		t.Fatalf("partial stream must report only id-check missing: %+v", partial)
	}

	// Complete valid output must pass with exact byte accounting and explicit no-output reasons.
	publish(bus.CISubjects+".owner.repo.check_run", "id-check")
	complete := collect()
	if !complete.Complete() || complete.Accounted != complete.StreamBytes || complete.ExpectedCount != 3 || complete.NoOutputCount != 4 {
		t.Fatalf("complete stream failed: %+v", complete)
	}
	if complete.NoOutputReasons["event_not_ci_kind:push"] != 1 || complete.NoOutputReasons["invalid_repository_id"] != 1 {
		t.Fatalf("no-output reasons missing expected entries: %+v", complete.NoOutputReasons)
	}

	// Publishing a non-projectable input must fail completeness.
	publish(bus.CISubjects+".owner.repo.push", "id-push")
	extra := collect()
	if extra.Complete() || len(extra.NonProjectablePublished) != 1 || !strings.Contains(extra.NonProjectablePublished[0], "id-push") {
		t.Fatalf("non-projectable publication must fail completeness: %+v", extra)
	}
}

// A window's offered load is accepted only when the receiver answered each of its sends 2xx: one
// 503 refuses the window it was sent in and no other, a replay segment of a minute in the window
// that met a 503 refuses it, a send begun in it with no answer yet leaves it unaccepted, and a
// window with no send proves nothing.
func TestTenfoldOfferedLoadRefusesAWindowWithA503(t *testing.T) {
	dir := t.TempDir()
	stack := &Stack{receiver: &Program{Address: "127.0.0.1:1", Env: map[string]string{}}}
	traffic := tenfoldNewTraffic(stack, &tenfoldCorpus{}, tenfoldOpenLog(t, dir, "sends.jsonl"), tenfoldOpenLog(t, dir, "replay-minutes.jsonl"), tenfoldOpenLog(t, dir, "failing-lane-check-runs.jsonl"), "unit")
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	traffic.t0 = t0
	at := func(offset time.Duration) time.Time { return t0.Add(offset) }
	for _, send := range []tenfoldSend{
		{Kind: tenfoldReplay, Route: "/webhook/github", SentAt: at(10 * time.Second), Status: 202},
		{Kind: tenfoldSlackKey, Route: "/webhook/slack", SentAt: at(20*time.Second + 500*time.Millisecond), Status: 200},
		{Kind: tenfoldReplay, Route: "/webhook/github", SentAt: at(70 * time.Second), Status: 202},
		{Kind: tenfoldPair, Route: "/webhook/github", SentAt: at(75 * time.Second), Status: 503},
	} {
		traffic.account(send, send.Kind != tenfoldReplay)
	}
	if first := traffic.Offered(at(0), at(time.Minute)); !first.Accepted() {
		t.Fatalf("a window answered 2xx throughout was refused: %+v", first)
	}
	refused := traffic.Offered(at(time.Minute), at(2*time.Minute))
	if refused.Accepted() || refused.Sends[tenfoldPair+" /webhook/github"].Refused != 1 || refused.Sends[tenfoldReplay+" /webhook/github"].Accepted != 1 {
		t.Fatalf("a window with a 503 was accepted, or its answers were miscounted: %+v", refused)
	}
	if both := traffic.Offered(at(0), at(2*time.Minute)); both.Accepted() {
		t.Fatalf("a window holding a 503 was accepted: %+v", both)
	}
	if empty := traffic.Offered(at(5*time.Minute), at(6*time.Minute)); empty.Accepted() {
		t.Fatalf("a window with no send was accepted: %+v", empty)
	}

	traffic.segments = append(traffic.segments, map[string]any{"minute": 0, "rate_per_s": float64(2), "sent": 120, "by_status": map[int]int{202: 119, 503: 1}})
	if segment := traffic.Offered(at(0), at(time.Minute)); segment.Accepted() || len(segment.ShortSegments) != 1 {
		t.Fatalf("a window whose replay segment met a 503 was accepted: %+v", segment)
	}
	if tenfoldSegmentWhole(map[string]any{"minute": 1, "rate_per_s": float64(2), "sent": 119, "by_status": map[int]int{202: 119}}) {
		t.Fatal("a replay segment that sent short of its minute counted as whole")
	}

	now := time.Now()
	traffic.account(tenfoldSend{Kind: tenfoldSlackKey, Route: "/webhook/slack", SentAt: now, Status: 200}, true)
	begun := traffic.begin()
	if open := traffic.Offered(now.Add(-time.Minute), now.Add(time.Minute)); open.Accepted() || open.Unanswered != 1 {
		t.Fatalf("a window with a send still unanswered was accepted: %+v", open)
	}
	traffic.done(begun)
	if answered := traffic.Offered(now.Add(-time.Minute), now.Add(time.Minute)); !answered.Accepted() {
		t.Fatalf("a window whose sends all answered 2xx was refused: %+v", answered)
	}
}

// A failed store read is no reading: a store whose every read in a window failed is unread and
// fails the 70% check with its failed reads counted, and never stands in the evidence at a use of
// zero; a store read once and then unanswered for over a minute to the window's close fails it too.
func TestTenfoldFailedStoreReadsFailClosed(t *testing.T) {
	sampler := &tenfoldStoreSampler{log: tenfoldOpenLog(t, t.TempDir(), "store-samples.jsonl"), stores: tenfoldStores(),
		windows: map[string]map[string]*tenfoldMax{}, open: map[string]bool{}}
	sampler.Open("window")
	failing := bus.IntakeDeliveriesStream
	for _, store := range tenfoldStores() {
		now := time.Now()
		if store.Name != failing {
			sampler.record(tenfoldReading{Store: store.Name, AskedAt: now, ReadAt: now, Bytes: 10, MaxBytes: 100, Use: 0.1})
			continue
		}
		for range 3 {
			sampler.record(tenfoldReading{Store: store.Name, AskedAt: now, ReadAt: now, Error: "nats: timeout"})
		}
	}
	window := sampler.Close("window")
	if m := window[failing]; m.Readings != 0 || m.Failed != 3 {
		t.Fatalf("failed reads were counted as readings: %+v", m)
	}
	within, observed := tenfoldWithinLimit(window)
	if within {
		t.Fatalf("a store no read answered passed the 70%% check: %+v", observed)
	}
	if reason := observed["unread"].(map[string]string)[failing]; !strings.Contains(reason, "3 failed") {
		t.Fatalf("the unread store's reason %q does not count its failed reads", reason)
	}
	if reading, ok := observed["largest"].(map[string]tenfoldReading)[failing]; ok {
		t.Fatalf("the unread store stands in the evidence at use %v", reading.Use)
	}
	if over := observed["over"].(map[string]tenfoldReading); len(over) != 0 {
		t.Fatalf("stores read at 10%% of their limit were over it: %+v", over)
	}

	stale := window[failing]
	stale.Readings, stale.LongestGap, stale.Reading = 1, 2*time.Minute, tenfoldReading{Store: failing, Use: 0.1}
	window[failing] = stale
	if within, observed := tenfoldWithinLimit(window); within || tenfoldUnread(stale) == "" {
		t.Fatalf("a store unanswered for 2m to the window's close passed: %+v", observed)
	}
	window[failing] = tenfoldMax{Readings: 120, Failed: 2, LongestGap: 2 * time.Second, Reading: tenfoldReading{Store: failing, Use: 0.5}}
	if within, observed := tenfoldWithinLimit(window); !within {
		t.Fatalf("stores read throughout at most at the limit failed: %+v", observed)
	}
}

// The stack-log archive holds the log of each NATS server, the receiver, the processor and
// Dispatch, scrubbed of the stack's secrets, and no other log of the stack; a log over
// tenfoldStackLogLimit keeps its first and last lines around one naming the bytes left out; and
// with no stack the archive is written empty.
func TestTenfoldStackLogArchiveHoldsScrubbedProgramLogs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stack-logs.tar.gz")
	if logs, err := tenfoldArchiveStackLogs(path, nil); err != nil || len(logs) != 0 {
		t.Fatalf("the archive with no stack = (%+v, %v), want empty", logs, err)
	}
	if archived := tenfoldReadArchive(t, path); len(archived) != 0 {
		t.Fatalf("the archive with no stack holds %d logs", len(archived))
	}

	stack := &Stack{Dir: filepath.Join(dir, "stack"), secrets: []string{"s3cret-token"}}
	logsDir := filepath.Join(stack.Dir, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	large := "first line s3cret-token\n" + strings.Repeat(strings.Repeat("x", 1023)+"\n", tenfoldStackLogLimit/1024) + "last line s3cret-token\n"
	for name, body := range map[string]string{
		"nats-0-1.log": "nats s3cret-token\n", "receiver-1.log": "receiver\n", "processor-2.log": large, "dispatch-1.log": "dispatch\n",
		"broker-stack-1.log": "broker s3cret-token\n", "provision-1.log": "provision\n",
	} {
		if err := os.WriteFile(filepath.Join(logsDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	logs, err := tenfoldArchiveStackLogs(path, stack)
	if err != nil {
		t.Fatal(err)
	}
	archived := tenfoldReadArchive(t, path)
	var names []string
	for name, body := range archived {
		names = append(names, name)
		if strings.Contains(body, "s3cret-token") {
			t.Fatalf("%s holds the stack's secret", name)
		}
	}
	slices.Sort(names)
	if want := []string{"dispatch-1.log", "nats-0-1.log", "processor-2.log", "receiver-1.log"}; !slices.Equal(names, want) || len(logs) != len(want) {
		t.Fatalf("archived %v (recorded %+v), want %v", names, logs, want)
	}
	processor := archived["processor-2.log"]
	if !strings.HasPrefix(processor, "first line [credential withheld]\n") || !strings.HasSuffix(processor, "last line [credential withheld]\n") ||
		!strings.Contains(processor, "bytes of this log left out") || len(processor) > tenfoldStackLogLimit+1024 {
		t.Fatalf("the long log was not kept as its first and last lines around a cut (%d bytes)", len(processor))
	}
	for _, log := range logs {
		if log.Name == "processor-2.log" && (!log.Cut || log.Bytes != int64(len(large)) || log.Archived != len(processor)) {
			t.Fatalf("the long log's record %+v does not name its cut", log)
		}
	}
}

const (
	tenfoldStartupFailureOptIn         = "INTAKE_TENFOLD_STARTUP_FAILURE"
	tenfoldStartupFailureChild         = "INTAKE_TENFOLD_STARTUP_FAILURE_CHILD"
	tenfoldStartupFailureInitialSecret = "tenfold-startup-initial-credential"
	tenfoldStartupFailureLaterSecret   = "tenfold-startup-accumulated-credential"
)

// TestIntakeTenfoldStartupFailureKeepsScrubbedLogs needs the compiled native stack and a
// disposable Postgres server. Run it through external_test in a builds Job, not in the pod:
//
//	INTAKE_TENFOLD_STARTUP_FAILURE=1 go test -p=1 -count=1 -tags=intake_harness -run '^TestIntakeTenfoldStartupFailureKeepsScrubbedLogs$' -timeout 100m -v ./internal/intake/harness
//
// RUN holds each failed child's tenfold/stack-logs.tar.gz, evidence and failing verdict under
// tenfold-startup-failure/{early-nats,later-dispatch}. Raw stack directories stay in child scratch.
func TestIntakeTenfoldStartupFailureKeepsScrubbedLogs(t *testing.T) {
	if os.Getenv(tenfoldStartupFailureChild) != "" {
		t.Fatal("a startup-failure child must not start another test binary")
	}
	if os.Getenv(tenfoldStartupFailureOptIn) != "1" {
		t.Skip("set INTAKE_TENFOLD_STARTUP_FAILURE=1 in an external_test builds Job")
	}
	run := os.Getenv("RUN")
	if run == "" {
		t.Fatal("set RUN to the startup-failure regression's evidence directory")
	}
	run, err := filepath.Abs(run)
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"early-nats", "later-dispatch"} {
		t.Run(phase, func(t *testing.T) {
			out := filepath.Join(run, "tenfold-startup-failure", phase)
			if err := os.MkdirAll(out, 0o700); err != nil {
				t.Fatal(err)
			}
			// The exact test selector is safe even without TestMain: this helper starts no copy.
			cmd := exec.Command(os.Args[0], "-test.run=^TestIntakeTenfoldStartupFailureLogChild$", "-test.v", "-test.count=1", "-test.timeout=45m")
			cmd.Env = append(os.Environ(), tenfoldStartupFailureChild+"="+phase, "RUN="+out)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("startup-failure child did not fail with exit 1: %v", err)
			}
			text := string(output)
			failure, failedLog, diagnostic := "NATS exited before readiness:", "nats-0-1.log", "not a valid subject"
			want := []string{"nats-0-1.log", "nats-1-1.log", "nats-2-1.log"}
			if phase == "later-dispatch" {
				failure, failedLog, diagnostic = "dispatch did not reach readiness", "dispatch-1.log", "DISPATCH_CI_LOOPS"
				want = append(want, "receiver-1.log", "processor-1.log", "dispatch-1.log")
			}
			if !strings.Contains(text, failure) || !strings.Contains(text, "--- FAIL: TestIntakeTenfoldStartupFailureLogChild") {
				t.Fatal("the named child did not fail at the injected startup failure; its output is withheld")
			}
			if strings.Contains(text, tenfoldStartupFailureInitialSecret) || strings.Contains(text, tenfoldStartupFailureLaterSecret) ||
				postgresURL.MatchString(text) || jwtToken.MatchString(text) {
				t.Fatal("the failed child's output contains an unscrubbed credential; its output is withheld")
			}
			var verdict Verdict
			readJSON(t, filepath.Join(out, "verdict-startup-failure.json"), &verdict)
			if verdict.Check != "tenfold-startup-failure" || verdict.Pass || len(verdict.Assertions) != 1 ||
				verdict.Assertions[0].ID != "initialized-before-first-program" || !verdict.Assertions[0].Pass {
				t.Fatal("the child did not keep its initialized-before-start assertion and a failing verdict")
			}
			var evidence struct {
				Joined   bool              `json:"programs_joined_before_archive"`
				Scrubbed bool              `json:"scrubbed_all_stack_secrets"`
				Logs     []tenfoldStackLog `json:"stack_logs"`
			}
			readJSON(t, filepath.Join(out, "tenfold", "evidence.json"), &evidence)
			if !evidence.Joined || !evidence.Scrubbed {
				t.Fatal("the archive did not follow child joins or retained a stack credential")
			}
			archived := tenfoldReadArchive(t, filepath.Join(out, "tenfold", "stack-logs.tar.gz"))
			if len(archived) != len(want) || len(evidence.Logs) != len(want) {
				t.Fatalf("the partial stack archived %d logs and recorded %d, want %d", len(archived), len(evidence.Logs), len(want))
			}
			for _, name := range want {
				body := archived[name]
				if strings.TrimSpace(body) == "" || strings.Contains(body, "[log unavailable]") {
					t.Fatalf("%s lost the real child's log", name)
				}
				if strings.Contains(body, tenfoldStartupFailureInitialSecret) || strings.Contains(body, tenfoldStartupFailureLaterSecret) ||
					postgresURL.MatchString(body) || jwtToken.MatchString(body) {
					t.Fatalf("%s retains an unscrubbed credential", name)
				}
			}
			for _, log := range evidence.Logs {
				if log.Error != "" || log.Cut || log.Bytes <= 0 || log.Archived != len(archived[log.Name]) {
					t.Fatalf("%s did not record a complete nonempty startup log", log.Name)
				}
			}
			if body := archived[failedLog]; !strings.Contains(body, diagnostic) || !strings.Contains(body, "[credential withheld]") {
				t.Fatalf("%s lost the startup diagnostic or its scrubbed credential", failedLog)
			}
		})
	}
}

// TestIntakeTenfoldStartupFailureLogChild runs only in the parent's exactly selected subprocess.
// Both injected settings make a real child log and exit before Start returns; no fatal is caught.
func TestIntakeTenfoldStartupFailureLogChild(t *testing.T) {
	phase := os.Getenv(tenfoldStartupFailureChild)
	if phase == "" {
		t.Skip("subprocess of TestIntakeTenfoldStartupFailureKeepsScrubbedLogs")
	}
	if phase != "early-nats" && phase != "later-dispatch" {
		t.Fatal("unknown startup-failure phase")
	}
	run := os.Getenv("RUN")
	if run == "" {
		t.Fatal("startup-failure child needs RUN")
	}
	dir := t.TempDir()
	evidenceDir := filepath.Join(run, "tenfold")
	if err := os.MkdirAll(evidenceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	verdict := NewVerdict("tenfold-startup-failure")
	t.Cleanup(func() { verdict.Write(t, filepath.Join(run, "verdict-startup-failure.json")) })
	evidence := &tenfoldEvidence{values: map[string]any{}}
	t.Cleanup(func() { evidence.write(t, filepath.Join(evidenceDir, "evidence.json")) })
	var stack *Stack
	t.Cleanup(func() {
		joined := stack != nil && len(stack.instances) > 0
		if stack != nil {
			for _, in := range stack.instances {
				select {
				case <-in.done:
				default:
					joined = false
				}
			}
		}
		evidence.set("programs_joined_before_archive", joined)
		path := filepath.Join(evidenceDir, "stack-logs.tar.gz")
		logs, err := tenfoldArchiveStackLogs(path, stack)
		evidence.set("stack_logs", logs)
		if err != nil {
			t.Errorf("archive the failed stack's logs: %v", err)
			return
		}
		scrubbed := stack != nil
		if stack != nil {
			for _, body := range tenfoldReadArchive(t, path) {
				for _, secret := range stack.secrets {
					if secret != "" && strings.Contains(body, secret) {
						scrubbed = false
					}
				}
			}
		}
		evidence.set("scrubbed_all_stack_secrets", scrubbed)
	})
	opts := Options{
		Dir:         dir,
		Dispatch:    phase == "later-dispatch",
		DispatchEnv: map[string]string{"DISPATCH_AGENT_TOKEN": tenfoldStartupFailureInitialSecret},
		onInitialized: func(s *Stack) {
			stack = s
			verdict.Assert(t, "initialized-before-first-program", len(s.instances) == 0 &&
				slices.Contains(s.secrets, tenfoldStartupFailureInitialSecret), map[string]int{"started_programs": len(s.instances)})
		},
	}
	if phase == "early-nats" {
		// NATS rejects a > wildcard anywhere but the final token, logging the invalid subject.
		opts.ExtraUsers = map[string]natsgrant.Permissions{
			"startup-failure": {Publish: []string{tenfoldStartupFailureInitialSecret + ".>.invalid"}},
		}
	} else {
		// Grow the secret list after initialization, then make Dispatch log that later secret
		// as an invalid setting once NATS, the broker, receiver and processor have started.
		opts.ConfigureFixtures = func(t testing.TB, _ string) {
			stack.secrets = append(stack.secrets, tenfoldStartupFailureLaterSecret)
			stack.dispatchEnv["DISPATCH_CI_LOOPS"] = tenfoldStartupFailureLaterSecret
		}
	}
	stack = Start(t, opts)
	t.Fatal("the injected startup failure unexpectedly let Start return")
}

// tenfoldReadArchive is each file of a stack-log archive, by name.
func tenfoldReadArchive(t *testing.T, path string) map[string]string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	zipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	archive := tar.NewReader(zipped)
	out := map[string]string{}
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		out[header.Name] = string(data)
	}
}
