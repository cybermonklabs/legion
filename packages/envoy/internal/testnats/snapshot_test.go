package testnats_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARestoreSendsAChunkThatNoServerTookAgain(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", nil, true)
	connect := func() *natsgo.Conn {
		conn, err := natsgo.Connect(url, natsgo.NoReconnect())
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return conn
	}
	client, server := connect(), connect()
	ctx := testwait.Context(t)
	subscribe := func(t *testing.T, subject string) *natsgo.Subscription {
		t.Helper()
		sub, err := server.SubscribeSync(subject)
		require.NoError(t, err)
		t.Cleanup(func() { _ = sub.Unsubscribe() })
		require.NoError(t, server.FlushWithContext(ctx))
		return sub
	}
	snapshotRequests := subscribe(t, "$JS.API.STREAM.SNAPSHOT.ONE")
	type snapshotResult struct {
		snapshot testnats.StreamSnapshot
		err      error
	}
	snapshots := make(chan snapshotResult, 1)
	snapshotDone := make(chan struct{})
	snapshotCtx, cancelSnapshot := context.WithCancel(ctx)
	go func() {
		defer close(snapshotDone)
		snapshot, err := testnats.SnapshotStream(snapshotCtx, client, "ONE")
		snapshots <- snapshotResult{snapshot, err}
	}()
	t.Cleanup(func() {
		cancelSnapshot()
		testwait.ReceiveInCleanup(t, "the snapshot call to stop", snapshotDone)
	})
	request, err := snapshotRequests.NextMsgWithContext(ctx)
	require.NoError(t, err)
	var to struct {
		Subject string `json:"deliver_subject"`
	}
	require.NoError(t, json.Unmarshal(request.Data, &to))
	require.NoError(t, request.Respond([]byte(`{"config":{},"state":{}}`)))
	for _, chunk := range []string{"first", "second", ""} {
		require.NoError(t, server.Publish(to.Subject, []byte(chunk)))
	}
	snapshot := testwait.Receive(t, "the snapshot", snapshots)
	require.NoError(t, snapshot.err)
	restoreRequests := subscribe(t, "$JS.API.STREAM.RESTORE.ONE")
	startRestore := func(t *testing.T, ctx context.Context) (<-chan error, string, uint64) {
		t.Helper()
		ctx, cancel := context.WithCancel(ctx)
		restored := make(chan error, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			restored <- testnats.RestoreStream(ctx, client, "ONE", snapshot.snapshot)
		}()
		t.Cleanup(func() {
			cancel()
			testwait.ReceiveInCleanup(t, "the restore call to stop", done)
		})
		request, err := restoreRequests.NextMsgWithContext(ctx)
		require.NoError(t, err)
		subject := natsgo.NewInbox()
		answer, err := json.Marshal(map[string]string{"deliver_subject": subject})
		require.NoError(t, err)
		before := client.Stats().OutMsgs
		require.NoError(t, request.Respond(answer))
		return restored, subject, before
	}
	awaitRetry := func(t *testing.T, restored <-chan error, before uint64) {
		t.Helper()
		testwait.UntilBeforeAnswer(t, "two attempts with no chunk responder", "the restore", restored, func() (uint64, bool) {
			sent := client.Stats().OutMsgs
			return sent, sent >= before+2
		})
	}
	takeChunks := func(t *testing.T, ctx context.Context, subject string) uint64 {
		t.Helper()
		beforeTaken := server.Stats().InMsgs
		chunks := subscribe(t, subject)
		var before uint64
		for _, want := range []string{"first", "second"} {
			chunk, err := chunks.NextMsgWithContext(ctx)
			require.NoError(t, err)
			require.Equal(t, want, string(chunk.Data))
			if want == "second" {
				require.NoError(t, chunks.Unsubscribe())
				require.NoError(t, server.FlushWithContext(ctx))
				require.Equal(t, beforeTaken+2, server.Stats().InMsgs, "an accepted chunk arrived more than once")
			}
			before = client.Stats().OutMsgs
			require.NoError(t, chunk.Respond([]byte(`{}`)))
		}
		return before
	}
	t.Run("accepted chunks and end arrive once in order", func(t *testing.T) {
		restored, subject, before := startRestore(t, ctx)
		awaitRetry(t, restored, before)
		before = takeChunks(t, ctx, subject)
		awaitRetry(t, restored, before)
		ends := subscribe(t, subject)
		end, err := ends.NextMsgWithContext(ctx)
		require.NoError(t, err)
		require.Empty(t, end.Data)
		require.NoError(t, end.Respond([]byte(`{}`)))
		require.NoError(t, testwait.Receive(t, "the restore", restored))
		require.NoError(t, client.FlushWithContext(ctx))
		require.NoError(t, server.FlushWithContext(ctx))
		pending, _, err := ends.Pending()
		require.NoError(t, err)
		require.Zero(t, pending, "a chunk or end that a server took was sent again")
	})
	for _, phase := range []struct {
		name string
		end  bool
	}{
		{name: "chunk"},
		{name: "end", end: true},
	} {
		for _, stop := range []struct {
			name    string
			context func(context.Context) (context.Context, context.CancelFunc)
			want    error
		}{
			{name: "cancellation", context: context.WithCancel, want: context.Canceled},
			{
				name: "deadline",
				context: func(ctx context.Context) (context.Context, context.CancelFunc) {
					return context.WithTimeout(ctx, time.Second)
				},
				want: context.DeadlineExceeded,
			},
		} {
			t.Run(phase.name+" retry ends on "+stop.name, func(t *testing.T) {
				limited, cancel := stop.context(ctx)
				defer cancel()
				restored, subject, before := startRestore(t, limited)
				if phase.end {
					before = takeChunks(t, limited, subject)
				}
				awaitRetry(t, restored, before)
				if stop.want == context.Canceled {
					cancel()
				}
				err := testwait.Receive(t, "the restore to stop retrying", restored)
				require.ErrorIs(t, err, natsgo.ErrNoResponders)
				require.ErrorIs(t, err, stop.want)
				if phase.end {
					require.ErrorContains(t, err, "end of data")
				} else {
					require.ErrorContains(t, err, "chunk 0")
				}
			})
		}
	}
	t.Run("cancellation while a retried request awaits its answer", func(t *testing.T) {
		limited, cancel := context.WithCancel(ctx)
		defer cancel()
		restored, subject, before := startRestore(t, limited)
		awaitRetry(t, restored, before)
		chunks := subscribe(t, subject)
		chunk, err := chunks.NextMsgWithContext(limited)
		require.NoError(t, err)
		require.Equal(t, "first", string(chunk.Data))
		cancel()
		err = testwait.Receive(t, "the restore waiting for its chunk's answer", restored)
		require.ErrorIs(t, err, natsgo.ErrNoResponders)
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("another error ends retrying", func(t *testing.T) {
		restored, _, before := startRestore(t, ctx)
		awaitRetry(t, restored, before)
		client.Close()
		err := testwait.Receive(t, "the restore on the closed connection", restored)
		require.ErrorIs(t, err, natsgo.ErrConnectionClosed)
		require.NotErrorIs(t, err, natsgo.ErrNoResponders)
	})
}

func TestSnapshotAndRestoreKeepTheirFailurePhase(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"snapshot", "restore"} {
		for _, outcome := range []string{"unanswered", "refused", "after admission", "final refusal", "terminal 408", "terminal 500", "terminal 204", "terminal headerless", "chunk refusal", "chunk empty ack", "chunk ordinary ack"} {
			if verb == "snapshot" && outcome == "final refusal" {
				continue
			}
			if (verb == "restore" && strings.HasPrefix(outcome, "terminal ")) || (verb == "snapshot" && strings.HasPrefix(outcome, "chunk ")) {
				continue
			}
			t.Run(verb+"/"+outcome, func(t *testing.T) {
				t.Parallel()
				_, url := testnats.StartConfig(t, "", nil, true)
				client, err := natsgo.Connect(url, natsgo.NoReconnect())
				require.NoError(t, err)
				t.Cleanup(client.Close)
				server, err := natsgo.Connect(url, natsgo.NoReconnect())
				require.NoError(t, err)
				t.Cleanup(server.Close)
				subject := "$JS.API.STREAM." + strings.ToUpper(verb) + ".ONE"
				requests, err := server.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, server.Flush())
				ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
				defer cancel()
				var snapshot testnats.StreamSnapshot
				if strings.HasPrefix(outcome, "chunk ") {
					prepares, err := server.SubscribeSync("$JS.API.STREAM.SNAPSHOT.PREPARE")
					require.NoError(t, err)
					require.NoError(t, server.Flush())
					prepared := make(chan testnats.StreamSnapshot, 1)
					prepareErr := make(chan error, 1)
					go func() {
						snap, err := testnats.SnapshotStream(ctx, client, "PREPARE")
						prepared <- snap
						prepareErr <- err
					}()
					request, err := prepares.NextMsgWithContext(ctx)
					require.NoError(t, err)
					var to struct {
						Subject string `json:"deliver_subject"`
					}
					require.NoError(t, json.Unmarshal(request.Data, &to))
					require.NoError(t, request.Respond([]byte(`{"config":{},"state":{}}`)))
					require.NoError(t, server.Publish(to.Subject, []byte("snapshot data")))
					require.NoError(t, server.Publish(to.Subject, nil))
					snapshot = testwait.Receive(t, "the controlled nonempty snapshot", prepared)
					require.NoError(t, testwait.Receive(t, "the controlled snapshot result", prepareErr))
				}
				done := make(chan error, 1)
				go func() {
					if verb == "snapshot" {
						_, err := testnats.SnapshotStream(ctx, client, "ONE")
						done <- err
					} else {
						done <- testnats.RestoreStream(ctx, client, "ONE", snapshot)
					}
				}()
				request, err := requests.NextMsgWithContext(ctx)
				require.NoError(t, err)
				const refusal = `{"error":{"code":400,"err_code":10130,"description":"synthetic API refusal"}}`
				switch outcome {
				case "unanswered":
					cancel()
				case "refused":
					require.NoError(t, request.Respond([]byte(refusal)))
				default:
					if verb == "snapshot" {
						var to struct {
							Subject string `json:"deliver_subject"`
						}
						require.NoError(t, json.Unmarshal(request.Data, &to))
						acks, err := server.SubscribeSync(natsgo.NewInbox())
						require.NoError(t, err)
						require.NoError(t, server.Flush())
						require.NoError(t, request.Respond([]byte(`{"config":{},"state":{}}`)))
						require.NoError(t, server.PublishRequest(to.Subject, acks.Subject, []byte("chunk")))
						_, err = acks.NextMsgWithContext(ctx)
						require.NoError(t, err)
						if strings.HasPrefix(outcome, "terminal ") {
							terminal := natsgo.NewMsg(to.Subject)
							if outcome != "terminal headerless" {
								terminal.Header.Set("Status", strings.TrimPrefix(outcome, "terminal "))
								terminal.Header.Set("Description", "controlled terminal outcome")
							}
							require.NoError(t, server.PublishMsg(terminal))
						} else {
							cancel()
						}
					} else {
						chunks, err := server.SubscribeSync(natsgo.NewInbox())
						require.NoError(t, err)
						require.NoError(t, server.Flush())
						require.NoError(t, request.Respond([]byte(`{"deliver_subject":"`+chunks.Subject+`"}`)))
						end, err := chunks.NextMsgWithContext(ctx)
						require.NoError(t, err)
						if strings.HasPrefix(outcome, "chunk ") {
							require.Equal(t, "snapshot data", string(end.Data))
							if outcome == "chunk refusal" {
								require.NoError(t, end.Respond([]byte(refusal)))
								require.NoError(t, chunks.Unsubscribe())
							} else {
								ack := []byte(nil)
								if outcome == "chunk ordinary ack" {
									ack = []byte(`{"success":true}`)
								}
								require.NoError(t, end.Respond(ack))
								end, err = chunks.NextMsgWithContext(ctx)
								require.NoError(t, err)
								require.Empty(t, end.Data)
								require.NoError(t, end.Respond([]byte(`{"success":true}`)))
							}
						} else if outcome == "final refusal" {
							require.Empty(t, end.Data)
							require.NoError(t, end.Respond([]byte(refusal)))
						} else {
							cancel()
						}
					}
				}
				err = testwait.Receive(t, "the failed "+verb, done)
				if outcome == "terminal 204" || outcome == "terminal headerless" || outcome == "chunk empty ack" || outcome == "chunk ordinary ack" {
					require.NoError(t, err)
					return
				}
				require.Error(t, err)
				var unanswered *testnats.UnansweredRequest
				if outcome == "unanswered" {
					require.ErrorAs(t, err, &unanswered)
				} else {
					require.False(t, errors.As(err, &unanswered), "an admitted transfer cannot become an unanswered initial request")
				}
				if outcome == "refused" || outcome == "final refusal" || outcome == "chunk refusal" {
					var api *natsgo.APIError
					require.ErrorAs(t, err, &api)
					require.EqualValues(t, 10130, api.ErrorCode)
					require.Equal(t, "synthetic API refusal", api.Description)
					if outcome == "chunk refusal" {
						require.ErrorContains(t, err, "chunk 0")
						require.NotErrorIs(t, err, context.DeadlineExceeded)
					}
				} else if strings.HasPrefix(outcome, "terminal ") {
					require.ErrorContains(t, err, strings.TrimPrefix(outcome, "terminal "))
					require.ErrorContains(t, err, "controlled terminal outcome")
					var api *natsgo.APIError
					require.False(t, errors.As(err, &api), "a transport status is no JetStream API code")
				} else {
					require.ErrorIs(t, err, context.Canceled)
					if outcome == "after admission" {
						phase := "chunk 1"
						if verb == "restore" {
							phase = "end of data"
						}
						require.ErrorContains(t, err, phase)
					}
				}
			})
		}
	}
}
