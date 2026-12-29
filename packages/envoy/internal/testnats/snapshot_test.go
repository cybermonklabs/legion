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

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
