//go:build intake_harness && unix

package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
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
