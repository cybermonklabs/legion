//go:build unix

package testnats

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

const snapshotAbortBudget = natsgo.DefaultTimeout

func TestRestoreStreamAbortsAFailedTransfer(t *testing.T) {
	cluster := StartCluster(t, 3)
	nonce := strings.TrimPrefix(natsgo.NewInbox(), "_INBOX.")
	stream := "RESTORE_ABORT_" + nonce
	inboxPrefix := "_INBOX.RESTORE_ABORT_" + nonce
	clientName := "restore-abort-" + nonce
	conn := Connect(t, cluster.Servers[0].URL(), natsgo.Name(clientName), natsgo.CustomInboxPrefix(inboxPrefix))
	t.Cleanup(conn.Close)
	witness := Connect(t, cluster.Servers[0].URL())
	t.Cleanup(witness.Close)
	clientID, err := conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	clientServer := conn.ConnectedServerName()
	requestSubject := "$JS.API.STREAM.RESTORE." + stream
	createdSubject := "$JS.EVENT.ADVISORY.STREAM.RESTORE_CREATE." + stream
	completedSubject := "$JS.EVENT.ADVISORY.STREAM.RESTORE_COMPLETE." + stream
	deliveryPrefix := "$JS.SNAPSHOT.RESTORE." + stream + "."
	subscribe := func(subject string) *natsgo.Subscription {
		t.Helper()
		sub, err := witness.SubscribeSync(subject)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
		return sub
	}
	requests := subscribe(requestSubject)
	responses := subscribe(inboxPrefix + ".>")
	creates := subscribe(createdSubject)
	completions := subscribe(completedSubject)
	transfers := subscribe(deliveryPrefix + "*")
	setupCtx := Context(t)
	if err := witness.FlushWithContext(setupCtx); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{requestSubject, inboxPrefix + ".probe", createdSubject, completedSubject, deliveryPrefix + "probe"} {
		cluster.AwaitInterest(t, subject)
	}
	cluster.AwaitMetaApplied(t)

	observer := snapshotAbortObserver{buffer: make([]byte, 1<<20)}
	workers := observer.read()
	if !workers.server || workers.total() != 0 {
		t.Fatalf("cannot isolate restore workers: server_frames=%t parser=%d progress=%d other=%d\n%s", workers.server, workers.parser, workers.progress, workers.other, workers.stacks)
	}
	logOffsets := make([]int, len(cluster.Servers))
	for i, server := range cluster.Servers {
		logOffsets[i] = len(server.Log())
	}
	config, err := json.Marshal(map[string]any{
		"name": stream, "subjects": []string{"restore.abort." + nonce}, "storage": "file", "num_replicas": 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := StreamSnapshot{
		config: config,
		state:  json.RawMessage(`{}`),
		chunks: [][]byte{make([]byte, int(conn.MaxPayload())+1)},
	}
	var delivery string
	reaped := false
	t.Cleanup(func() {
		if delivery == "" || reaped {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), min(snapshotAbortBudget, cleanupBound(t).left()))
		defer cancel()
		if err := witness.Publish(delivery, nil); err != nil {
			t.Errorf("abort the known restore attempt on %s during cleanup: %v", delivery, err)
		}
		if err := witness.FlushWithContext(cleanupCtx); err != nil {
			t.Errorf("flush the known restore attempt's cleanup abort: %v", err)
		}
		if !snapshotAbortWait(cleanupCtx, func() bool {
			workers = observer.read()
			return workers.server && workers.total() == 0
		}) {
			t.Errorf("the known restore attempt's cleanup left parser=%d progress=%d other=%d\n%s", workers.parser, workers.progress, workers.other, workers.stacks)
		}
		t.Logf("safety_abort_subject=%q parser=%d progress=%d other=%d server_frames=%t", delivery, workers.parser, workers.progress, workers.other, workers.server)
	})
	answers := make(chan error, 1)
	go func() { answers <- RestoreStream(setupCtx, conn, stream, snap) }()

	request, err := requests.NextMsgWithContext(setupCtx)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := responses.NextMsgWithContext(setupCtx)
	if err != nil {
		t.Fatalf("observe the helper's initial response; attempt identity is unknown: %v", err)
	}
	var started natsserver.JSApiStreamRestoreResponse
	if err := json.Unmarshal(answer.Data, &started); err != nil || started.Error != nil || started.Type != natsserver.JSApiStreamRestoreResponseType || !strings.HasPrefix(started.DeliverSubject, deliveryPrefix) {
		t.Fatalf("invalid initial response; attempt identity is unknown: decode_error=%v response=%s", err, answer.Data)
	}
	suffix := strings.TrimPrefix(started.DeliverSubject, deliveryPrefix)
	if suffix == "" || strings.ContainsAny(suffix, ".* >\t\r\n") {
		t.Fatalf("invalid exact delivery subject %q; attempt identity is unknown", started.DeliverSubject)
	}
	if request.Subject != requestSubject || request.Reply == "" || answer.Subject != request.Reply || !strings.HasPrefix(request.Reply, inboxPrefix+".") {
		t.Fatalf("initial response is not bound to the helper's request: request=%q reply=%q response_subject=%q", request.Subject, request.Reply, answer.Subject)
	}
	delivery = started.DeliverSubject
	createdMessage, err := creates.NextMsgWithContext(setupCtx)
	if err != nil {
		t.Fatal(err)
	}
	matchClient := func(client *natsserver.ClientInfo) bool {
		return client != nil && client.ID == clientID && client.Name == clientName && client.Server == clientServer
	}
	var created natsserver.JSRestoreCreateAdvisory
	if err := json.Unmarshal(createdMessage.Data, &created); err != nil || createdMessage.Subject != createdSubject || created.Type != natsserver.JSRestoreCreateAdvisoryType || created.Stream != stream || created.ID == "" || created.Time.IsZero() || !matchClient(created.Client) {
		t.Fatalf("restore-create advisory does not identify this attempt: decode_error=%v advisory=%s", err, createdMessage.Data)
	}
	observeCtx, cancel := context.WithDeadline(setupCtx, created.Time.Add(snapshotAbortBudget))
	defer cancel()
	t.Logf("server_version=%q stream=%q client_id=%d client_server=%q api_subject=%q api_reply=%q delivery_subject=%q create_id=%q create_time=%s rejected_chunk_bytes=%d", conn.ConnectedServerVersion(), stream, clientID, clientServer, request.Subject, request.Reply, delivery, created.ID, created.Time.Format(time.RFC3339Nano), len(snap.chunks[0]))
	var restoreErr error
	select {
	case restoreErr = <-answers:
	case <-observeCtx.Done():
		t.Fatalf("RestoreStream did not return within the attempt's 2s observation budget: %v", observeCtx.Err())
	}
	if !errors.Is(restoreErr, natsgo.ErrMaxPayload) {
		t.Fatalf("RestoreStream returned %v, want the original chunk failure wrapping ErrMaxPayload", restoreErr)
	}
	abort, err := transfers.NextMsgWithContext(observeCtx)
	if err != nil {
		workers = observer.read()
		t.Fatalf("RestoreStream preserved its transfer error but sent no abort for %s before the 2s bound: %v; server_frames=%t parser=%d progress=%d other=%d\n%s", delivery, err, workers.server, workers.parser, workers.progress, workers.other, workers.stacks)
	}
	if abort.Subject != delivery || abort.Reply != "" || len(abort.Data) != 0 {
		t.Fatalf("restore abort = subject %q reply %q bytes %d, want the exact attempt's %q with no reply and no data", abort.Subject, abort.Reply, len(abort.Data), delivery)
	}
	completedMessage, err := completions.NextMsgWithContext(observeCtx)
	if err != nil {
		t.Fatalf("the server did not finish the aborted attempt within 2s: %v", err)
	}
	var completed natsserver.JSRestoreCompleteAdvisory
	if err := json.Unmarshal(completedMessage.Data, &completed); err != nil || completedMessage.Subject != completedSubject || completed.Type != natsserver.JSRestoreCompleteAdvisoryType || completed.Stream != stream || completed.ID == "" || !completed.Start.Equal(created.Time) || completed.End.Before(completed.Start) || completed.Bytes != 0 || !matchClient(completed.Client) {
		t.Fatalf("restore-complete advisory is not bound to this attempt: decode_error=%v advisory=%s", err, completedMessage.Data)
	}
	if completed.End.Sub(completed.Start) >= 5*time.Second {
		t.Fatalf("the attempt ended at or after the 5s inactivity watchdog: advisory=%s", completedMessage.Data)
	}
	var warning, success, stalled bool
	var logs string
	if !snapshotAbortWait(observeCtx, func() bool {
		warning, success, stalled, logs = snapshotAbortLogEvidence(cluster, logOffsets, stream)
		workers = observer.read()
		return warning && workers.server && workers.total() == 0
	}) {
		t.Fatalf("the server did not observe the abort and reap its workers within 2s: no_reply_warning=%t server_frames=%t parser=%d progress=%d other=%d logs=%q\n%s", warning, workers.server, workers.parser, workers.progress, workers.other, logs, workers.stacks)
	}
	if success || stalled {
		t.Fatalf("the aborted attempt logged success or reached its inactivity watchdog: logs=%q", logs)
	}
	if !time.Now().Before(created.Time.Add(5 * time.Second)) {
		t.Fatal("worker reaping was not observed before the 5s inactivity watchdog")
	}
	if pending, _, err := requests.Pending(); err != nil || pending != 0 {
		t.Fatalf("the helper made another restore request: pending=%d error=%v", pending, err)
	}
	reaped = true
	t.Logf("original_error=%q abort_subject=%q abort_reply=%q completed_start=%s completed_end=%s parser=0 progress=0 other=0 before_5s_watchdog=true server_logs=%q", restoreErr, abort.Subject, abort.Reply, completed.Start.Format(time.RFC3339Nano), completed.End.Format(time.RFC3339Nano), logs)
}

type snapshotAbortObserver struct {
	buffer []byte
}

type snapshotAbortWorkers struct {
	parser, progress, other int
	server                  bool
	stacks                  string
}

func (w snapshotAbortWorkers) total() int { return w.parser + w.progress + w.other }

func (o *snapshotAbortObserver) read() snapshotAbortWorkers {
	var dump []byte
	for {
		n := runtime.Stack(o.buffer, true)
		if n < len(o.buffer) {
			dump = o.buffer[:n]
			break
		}
		o.buffer = make([]byte, 2*len(o.buffer))
	}
	const restoreFrame = serverFrame + "(*Server).processStreamRestore.func"
	workers := snapshotAbortWorkers{server: bytes.Contains(dump, []byte(serverFrame))}
	var stacks strings.Builder
	for _, block := range bytes.Split(dump, []byte("\n\n")) {
		if !bytes.Contains(block, []byte(restoreFrame)) {
			continue
		}
		switch {
		case bytes.Contains(block, []byte(restoreFrame+"3(")):
			workers.parser++
		case bytes.Contains(block, []byte(restoreFrame+"5(")):
			workers.progress++
		default:
			workers.other++
		}
		stacks.Write(block)
		stacks.WriteString("\n\n")
	}
	workers.stacks = stacks.String()
	return workers
}

func snapshotAbortWait(ctx context.Context, holds func() bool) bool {
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if holds() {
			return ctx.Err() == nil
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
	return false
}

func snapshotAbortLogEvidence(cluster *Cluster, offsets []int, stream string) (warning, success, stalled bool, lines string) {
	marker := "'$G > " + stream + "'"
	var matched strings.Builder
	for i, server := range cluster.Servers {
		for _, line := range strings.Split(server.Log()[offsets[i]:], "\n") {
			if !strings.Contains(line, marker) {
				continue
			}
			warning = warning || strings.Contains(line, "[WRN] restore for stream "+marker+" requires reply subject for each chunk")
			success = success || strings.Contains(line, "Completed restore of ")
			stalled = stalled || strings.Contains(line, "restore for stream "+marker+" is stalled")
			fmt.Fprintf(&matched, "%s: %s\n", server.Name(), line)
		}
	}
	return warning, success, stalled, matched.String()
}

func TestRestoreStreamRejectsAnUnknownAttemptIdentity(t *testing.T) {
	_, uri := Start(t)
	nonce := strings.TrimPrefix(natsgo.NewInbox(), "_INBOX.")
	stream := "RESTORE_IDENTITY_" + nonce
	prefix := "$JS.SNAPSHOT.RESTORE." + stream + "."
	response := func(subject string) []byte {
		return fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.stream_restore_response","deliver_subject":%q}`, subject)
	}
	for _, row := range []struct {
		name     string
		response []byte
	}{
		{"missing response", nil},
		{"malformed JSON", []byte(`{`)},
		{"missing subject", []byte(`{"type":"io.nats.jetstream.api.v1.stream_restore_response"}`)},
		{"wrong subject type", []byte(`{"deliver_subject":17}`)},
		{"missing response type", fmt.Appendf(nil, `{"deliver_subject":%q}`, prefix+"attempt")},
		{"wrong response type", fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.stream_create_response","deliver_subject":%q}`, prefix+"attempt")},
		{"API error", fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.stream_restore_response","deliver_subject":%q,"error":{"code":400,"description":"restore refused"}}`, prefix+"attempt")},
		{"unrelated subject", response("unrelated.restore." + nonce)},
		{"another stream", response("$JS.SNAPSHOT.RESTORE.OTHER_" + nonce + ".attempt")},
		{"empty attempt", response(prefix)},
		{"wildcard attempt", response(prefix + "*")},
		{"tail wildcard attempt", response(prefix + ">")},
		{"empty token", response(prefix + ".attempt")},
		{"extra token", response(prefix + "attempt.extra")},
		{"whitespace", response(prefix + "bad subject")},
	} {
		t.Run(row.name, func(t *testing.T) {
			proxy := StartProxy(t, uri)
			conn := Connect(t, proxy.URL())
			t.Cleanup(conn.Close)
			witness := Connect(t, uri)
			t.Cleanup(witness.Close)
			traffic, err := witness.SubscribeSync(">")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = traffic.Unsubscribe() })
			setupCtx := Context(t)
			if err := witness.FlushWithContext(setupCtx); err != nil {
				t.Fatal(err)
			}
			held := &Withheld{proxy: proxy, contains: []byte(`"deliver_subject"`), held: make(chan struct{})}
			proxy.mu.Lock()
			proxy.replies = append(proxy.replies, held)
			proxy.mu.Unlock()
			config, err := json.Marshal(map[string]any{
				"name": stream, "subjects": []string{"restore.identity." + nonce}, "storage": "file",
			})
			if err != nil {
				t.Fatal(err)
			}
			snap := StreamSnapshot{
				config: config,
				state:  json.RawMessage(`{}`),
				chunks: [][]byte{make([]byte, int(conn.MaxPayload())+1)},
			}
			callCtx, cancel := context.WithCancel(setupCtx)
			t.Cleanup(cancel)
			answers := make(chan error, 1)
			before := conn.Stats().OutMsgs
			go func() { answers <- RestoreStream(callCtx, conn, stream, snap) }()
			receive(t, boundOf(t), "the real server's initial restore response to reach the relay", held.Held())

			delivery := func() string {
				held.mu.Lock()
				defer held.mu.Unlock()
				if len(held.ops) != 1 {
					t.Fatalf("the relay held %d restore responses, want one", len(held.ops))
				}
				frame := &held.ops[0]
				_, payload, fields, err := ReadMessage(bufio.NewReader(bytes.NewReader(frame.data)), "MSG", "HMSG")
				if err != nil || len(fields) != 4 || fields[0] != "MSG" {
					t.Fatalf("read the real server's restore response: fields=%q error=%v", fields, err)
				}
				var started natsserver.JSApiStreamRestoreResponse
				if err := json.Unmarshal(payload[:len(payload)-2], &started); err != nil || started.Error != nil || started.Type != natsserver.JSApiStreamRestoreResponseType || !strings.HasPrefix(started.DeliverSubject, prefix) {
					t.Fatalf("the real server did not supply a valid restore identity: error=%v response=%s", err, payload)
				}
				if row.response != nil {
					fields[3] = strconv.Itoa(len(row.response))
					frame.data = append([]byte(strings.Join(fields, " ")+"\r\n"), row.response...)
					frame.data = append(frame.data, '\r', '\n')
				}
				return started.DeliverSubject
			}()
			t.Cleanup(func() {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), min(snapshotAbortBudget, cleanupBound(t).left()))
				defer cancel()
				if err := witness.Publish(delivery, nil); err != nil {
					t.Errorf("abort only the attempt identified by the real response on %s: %v", delivery, err)
				}
				if err := witness.FlushWithContext(cleanupCtx); err != nil {
					t.Errorf("flush the known attempt's safety abort: %v", err)
				}
				observer := snapshotAbortObserver{buffer: make([]byte, 1<<20)}
				var workers snapshotAbortWorkers
				if !snapshotAbortWait(cleanupCtx, func() bool {
					workers = observer.read()
					return workers.server && workers.total() == 0
				}) {
					t.Errorf("safety cleanup left parser=%d progress=%d other=%d\n%s", workers.parser, workers.progress, workers.other, workers.stacks)
				}
			})
			end := waitEnd{end: time.Now().Add(snapshotAbortBudget), bounded: true}
			if row.response == nil {
				cancel()
			} else {
				held.Release()
			}
			restoreErr := receive(t, end, "RestoreStream to reject the unknown attempt identity", answers)
			if restoreErr == nil {
				t.Error("RestoreStream accepted an initial response without a valid attempt identity")
			} else if row.response == nil {
				if !errors.Is(restoreErr, context.Canceled) {
					t.Errorf("the missing response lost the original request cancellation: %v", restoreErr)
				}
			} else if errors.Is(restoreErr, natsgo.ErrMaxPayload) || errors.Is(restoreErr, natsgo.ErrBadSubject) {
				t.Errorf("an invalid initial response reached the transfer instead of being rejected: %v", restoreErr)
			}
			flushCtx, cancelFlush := context.WithTimeout(setupCtx, snapshotAbortBudget)
			defer cancelFlush()
			if err := conn.FlushWithContext(flushCtx); err != nil {
				t.Fatalf("flush the helper's connection after rejecting the response: %v", err)
			}
			if err := witness.FlushWithContext(setupCtx); err != nil {
				t.Fatal(err)
			}
			if sent := conn.Stats().OutMsgs - before; sent != 1 {
				t.Errorf("RestoreStream published %d messages, want only its initial request and no chunk, abort, or stream deletion", sent)
			}
			var observed []string
			for {
				pending, _, err := traffic.Pending()
				if err != nil {
					t.Fatal(err)
				}
				if pending == 0 {
					break
				}
				message, err := traffic.NextMsgWithContext(setupCtx)
				if err != nil {
					t.Fatal(err)
				}
				if message.Subject == "$JS.API.STREAM.RESTORE."+stream || strings.HasPrefix(message.Subject, "$JS.EVENT.") || strings.HasPrefix(message.Subject, "_INBOX.") {
					continue
				}
				observed = append(observed, fmt.Sprintf("subject=%q reply=%q bytes=%d", message.Subject, message.Reply, len(message.Data)))
			}
			if len(observed) != 0 {
				t.Errorf("the real server observed traffic after the invalid initial response: %s", strings.Join(observed, "; "))
			}
			t.Logf("server_version=%q real_delivery_subject=%q helper_response=%s original_error=%v", conn.ConnectedServerVersion(), delivery, row.response, restoreErr)
		})
	}
}
