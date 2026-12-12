package topology_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const consumerReplicasExceedStream uint16 = 10126

// assignmentObservations holds real one- and three-copy API envelopes with deliberately
// rewritten cluster observations. The requester controls assignment progress independently
// of accepted config. Later consumer reads and writes reach the real cluster.
type assignmentObservations struct {
	hub                    *hub
	store                  topology.Store
	oneStream, oneConsumer []byte
	threeStream            []byte
	pending                [][]byte
	created                time.Time
}

func observeAssignments(t *testing.T) *assignmentObservations {
	t.Helper()
	h := startHub(t)
	inputs := topology.DefaultInputs()
	inputs.Replicas = 1
	rows := topology.DeclaredFor(inputs)
	one := rows[rowIndex(t, rows, topology.CIRevisionsStream)]
	h.applied(t, []topology.Store{one})
	h.updateConsumer(t, one.Name(), one.Consumers[0].Config.Durable, func(c *nats.ConsumerConfig) { c.AckWait = time.Minute })
	read := func(subject string) []byte {
		msg, err := h.conn.RequestWithContext(testwait.Context(t), subject, nil)
		if err != nil {
			t.Fatalf("capture %s: %v", subject, err)
		}
		return msg.Data
	}
	observed := &assignmentObservations{
		hub: h, store: revisionsRow(t),
		oneStream:   read("$JS.API.STREAM.INFO." + one.Name()),
		oneConsumer: read("$JS.API.CONSUMER.INFO." + one.Name() + "." + one.Consumers[0].Config.Durable),
	}
	var consumer nats.ConsumerInfo
	if err := json.Unmarshal(observed.oneConsumer, &consumer); err != nil {
		t.Fatalf("decode the one-copy consumer: %v", err)
	}
	observed.created = consumer.Created
	testnats.UpdateStream(t, h.admin, observed.store.Config())
	testnats.AwaitConsumerCopies(t, h.admin, one.Name(), one.Consumers[0].Config.Durable, 3)
	testwait.Until(t, "the parent assignment has three peers and no desired state", func() (string, bool) {
		info, err := h.admin.StreamInfo(one.Name())
		if err != nil {
			return fmt.Sprint(err), false
		}
		cluster := info.Cluster
		return fmt.Sprintf("cluster %+v", cluster), cluster != nil && cluster.Leader != "" && len(cluster.Replicas) == 2 && cluster.Desired == nil
	})
	observed.threeStream = read("$JS.API.STREAM.INFO." + one.Name())
	var before, after nats.StreamInfo
	if err := json.Unmarshal(observed.oneStream, &before); err != nil {
		t.Fatalf("decode the one-copy stream: %v", err)
	}
	if err := json.Unmarshal(observed.threeStream, &after); err != nil {
		t.Fatalf("decode the three-copy stream: %v", err)
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(observed.threeStream, &answer); err != nil {
		t.Fatalf("decode the stream answer: %v", err)
	}
	withCluster := func(cluster *nats.ClusterInfo) []byte {
		data, err := json.Marshal(cluster)
		if err != nil {
			t.Fatalf("encode the observed cluster: %v", err)
		}
		answer["cluster"] = data
		data, err = json.Marshal(answer)
		if err != nil {
			t.Fatalf("encode the stream observation: %v", err)
		}
		return data
	}
	// Requested config at three with the old actual assignment must not release the write.
	observed.pending = append(observed.pending, withCluster(before.Cluster))
	// clusterInfo can include desired peers in Replicas before the assignment converges.
	moving := *after.Cluster
	moving.Desired = &nats.DesiredClusterInfo{Created: after.Created, Name: after.Cluster.Name}
	observed.pending = append(observed.pending, withCluster(&moving))
	// A leaderless peer list is not proof of an assignment that can accept the dependent write.
	leaderless := *after.Cluster
	leaderless.Leader = ""
	observed.pending = append(observed.pending, withCluster(&leaderless))
	// Assignment, not peer health, releases the dependency. Keep the observed members, but
	// report unavailable followers so a blanket all-online/current wait fails deterministically.
	ready := *after.Cluster
	ready.Replicas = make([]*nats.PeerInfo, len(after.Cluster.Replicas))
	for i, original := range after.Cluster.Replicas {
		peer := *original
		peer.Current, peer.Offline = false, true
		ready.Replicas[i] = &peer
	}
	observed.threeStream = withCluster(&ready)
	return observed
}

type assignmentRequester struct {
	*assignmentObservations
	earlier                    bool
	streamReads, consumerReads int
	streamUpdates              int
	consumerWrites             []string
	assigned                   bool
	waitAnswer                 func(context.Context) (*nats.Msg, error)
	beforeReread               func(context.Context) error
}

func (a *assignmentRequester) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	stream := a.store.Name()
	durable := a.store.Consumers[0].Config.Durable
	switch {
	case subject == "$JS.API.STREAM.INFO."+stream:
		a.streamReads++
		if a.streamReads == 1 {
			if a.earlier {
				return &nats.Msg{Data: a.pending[0]}, nil
			}
			return &nats.Msg{Data: a.oneStream}, nil
		}
		if a.waitAnswer != nil {
			return a.waitAnswer(ctx)
		}
		if index := a.streamReads - 2; index < len(a.pending) {
			return &nats.Msg{Data: a.pending[index]}, nil
		}
		if a.assigned {
			return nil, errors.New("the parent assignment was sufficient, but Apply kept waiting")
		}
		a.assigned = true
		return &nats.Msg{Data: a.threeStream}, nil
	case subject == "$JS.API.STREAM.UPDATE."+stream:
		a.streamUpdates++
	case subject == "$JS.API.CONSUMER.INFO."+stream+"."+durable:
		a.consumerReads++
		if a.consumerReads == 1 {
			return &nats.Msg{Data: a.oneConsumer}, nil
		}
		if !a.assigned {
			return nil, errors.New("consumer reread before the parent assignment")
		}
		if a.beforeReread != nil {
			if err := a.beforeReread(ctx); err != nil {
				return nil, err
			}
			a.beforeReread = nil
		}
	case strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."):
		var body struct {
			Action string `json:"action"`
		}
		if err := json.Unmarshal(data, &body); err != nil {
			return nil, err
		}
		a.consumerWrites = append(a.consumerWrites, body.Action)
		if !a.assigned {
			return nil, errors.New("consumer write before the parent assignment")
		}
	}
	return a.hub.conn.RequestWithContext(ctx, subject, data)
}

// Removing only awaitStreamAssignment's synchronization releases the consumer reread before
// the pending observations clear. The requester rejects that ordering even if the real cluster
// already migrated the consumer, so the regression does not depend on the cluster's timing.
func TestApplyWaitsForTheParentAssignmentBeforeAConsumerWrite(t *testing.T) {
	t.Parallel()
	observed := observeAssignments(t)
	for _, names := range []reconcile.ConsumerNames{reconcile.FixedNames, reconcile.FreshNames} {
		for _, earlier := range []bool{false, true} {
			for _, migrated := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/earlier=%t/migrated=%t", names, earlier, migrated), func(t *testing.T) {
					ackWait := time.Minute
					if migrated {
						ackWait = observed.store.Consumers[0].Config.AckWait
					}
					observed.hub.updateConsumer(t, observed.store.Name(), observed.store.Consumers[0].Config.Durable, func(c *nats.ConsumerConfig) { c.AckWait = ackWait })
					api := &assignmentRequester{assignmentObservations: observed, earlier: earlier}
					_, err := reconcile.Apply(testwait.Context(t), api, []topology.Store{observed.store}, names)
					if err != nil {
						t.Fatalf("apply: %v", err)
					}
					wantUpdates := 1
					if earlier {
						wantUpdates = 0
					}
					if api.streamUpdates != wantUpdates || api.streamReads != len(observed.pending)+2 || api.consumerReads != 2 {
						t.Errorf("observed %d stream updates, %d stream reads and %d consumer reads, want %d, %d and 2", api.streamUpdates, api.streamReads, api.consumerReads, wantUpdates, len(observed.pending)+2)
					}
					if migrated && len(api.consumerWrites) != 0 {
						t.Errorf("the server migrated the consumer, but Apply sent %v", api.consumerWrites)
					}
					if !migrated && (len(api.consumerWrites) != 1 || api.consumerWrites[0] != "update") {
						t.Errorf("consumer writes %v, want one update-only request", api.consumerWrites)
					}
					after, err := observed.hub.admin.ConsumerInfo(observed.store.Name(), observed.store.Consumers[0].Config.Durable)
					if err != nil {
						t.Fatalf("read the consumer after Apply: %v", err)
					}
					if !after.Created.Equal(observed.created) || after.Config.Replicas != 3 || after.Config.AckWait != observed.store.Consumers[0].Config.AckWait {
						t.Errorf("after Apply the consumer is %+v, want the original durable at three copies and the declared ack wait", after)
					}
				})
			}
		}
	}
}

func TestApplyCancelsTheParentAssignmentWait(t *testing.T) {
	t.Parallel()
	observed := observeAssignments(t)
	for _, names := range []reconcile.ConsumerNames{reconcile.FixedNames, reconcile.FreshNames} {
		t.Run(names.String(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			api := &assignmentRequester{assignmentObservations: observed, earlier: true}
			api.waitAnswer = func(context.Context) (*nats.Msg, error) {
				cancel()
				return &nats.Msg{Data: observed.pending[0]}, nil
			}
			_, err := reconcile.Apply(ctx, api, []topology.Store{observed.store}, names)
			if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), observed.store.Name()) {
				t.Errorf("Apply returned %v, want cancellation naming the parent stream", err)
			}
			if api.streamReads != 2 || api.consumerReads != 1 || len(api.consumerWrites) != 0 {
				t.Errorf("after cancellation: %d stream reads, %d consumer reads, writes %v", api.streamReads, api.consumerReads, api.consumerWrites)
			}
		})
	}
}

func TestApplyDoesNotRecreateAConsumerLostDuringTheParentWait(t *testing.T) {
	t.Parallel()
	for _, names := range []reconcile.ConsumerNames{reconcile.FixedNames, reconcile.FreshNames} {
		t.Run(names.String(), func(t *testing.T) {
			t.Parallel()
			observed := observeAssignments(t)
			api := &assignmentRequester{assignmentObservations: observed, earlier: true}
			api.beforeReread = func(ctx context.Context) error {
				return observed.hub.admin.DeleteConsumer(observed.store.Name(), observed.store.Consumers[0].Config.Durable, nats.Context(ctx))
			}
			_, err := reconcile.Apply(testwait.Context(t), api, []topology.Store{observed.store}, names)
			if err == nil || !strings.Contains(err.Error(), "vanished") || !strings.Contains(err.Error(), "nothing was made under its name") {
				t.Errorf("Apply returned %v, want refusal to recreate the vanished durable", err)
			}
			if len(api.consumerWrites) != 0 {
				t.Errorf("Apply sent %v for the vanished durable", api.consumerWrites)
			}
			if consumers := observed.hub.consumersOn(t, observed.store.Name()); len(consumers) != 0 {
				t.Errorf("consumers after Apply: %v, want none", consumers)
			}
		})
	}
}

func TestApplyReturnsParentAssignmentReadErrorsWithoutRetry(t *testing.T) {
	t.Parallel()
	observed := observeAssignments(t)
	transport := errors.New("the assignment connection closed")
	for _, row := range []struct {
		name    string
		data    []byte
		err     error
		apiCode uint16
	}{
		{name: "transport", err: transport},
		{name: "missing parent", data: []byte(`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`), apiCode: uint16(nats.JSErrCodeStreamNotFound)},
		{name: "replica refusal", data: []byte(`{"error":{"code":400,"err_code":10126,"description":"consumer config replica count exceeds parent stream"}}`), apiCode: consumerReplicasExceedStream},
		{name: "malformed answer", data: []byte(`{`)},
		{name: "missing config", data: []byte(`{"cluster":{}}`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			api := &assignmentRequester{assignmentObservations: observed, earlier: true}
			api.waitAnswer = func(context.Context) (*nats.Msg, error) { return &nats.Msg{Data: row.data}, row.err }
			_, err := reconcile.Apply(testwait.Context(t), api, []topology.Store{observed.store}, reconcile.FixedNames)
			if err == nil || !strings.Contains(err.Error(), observed.store.Name()) {
				t.Errorf("Apply returned %v, want an error naming the parent stream", err)
			}
			if row.err != nil && !errors.Is(err, row.err) {
				t.Errorf("Apply returned %v, want the transport error %v", err, row.err)
			}
			var apiErr *reconcile.APIError
			if row.apiCode != 0 && (!errors.As(err, &apiErr) || apiErr.ErrCode != row.apiCode) {
				t.Errorf("Apply returned %v, want API error %d", err, row.apiCode)
			}
			if api.streamReads != 2 || api.consumerReads != 1 || len(api.consumerWrites) != 0 {
				t.Errorf("after the read error: %d stream reads, %d consumer reads, writes %v", api.streamReads, api.consumerReads, api.consumerWrites)
			}
		})
	}
}

type assignmentRequestFunc func(context.Context, string, []byte) (*nats.Msg, error)

func (f assignmentRequestFunc) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return f(ctx, subject, data)
}

// The captured API answers stay inside the bubble. No real network call or wall-clock wait
// runs there. Each request must fit both the API's five seconds and the remaining wait budget.
func TestApplyBoundsTheParentAssignmentWait(t *testing.T) {
	t.Parallel()
	observed := observeAssignments(t)
	for _, row := range []struct {
		name   string
		bound  time.Duration
		caller bool
	}{
		{"without a caller deadline", 5 * time.Second, false},
		{"with an earlier caller deadline", time.Second, true},
		{"with a later caller deadline", 10 * time.Second, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx := context.Background()
				if row.caller {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, row.bound)
					defer cancel()
				}
				writes, streamReads := 0, 0
				api := assignmentRequestFunc(func(requestCtx context.Context, subject string, data []byte) (*nats.Msg, error) {
					deadline, bounded := requestCtx.Deadline()
					if !bounded || deadline.After(start.Add(row.bound)) || time.Until(deadline) > 5*time.Second {
						t.Errorf("request %s has deadline %s at %s, want it within the remaining %s budget", subject, deadline, time.Now(), row.bound)
					}
					if err := requestCtx.Err(); err != nil {
						return nil, err
					}
					if !time.Now().Before(start.Add(row.bound)) {
						return nil, context.DeadlineExceeded
					}
					switch {
					case strings.HasPrefix(subject, "$JS.API.STREAM.INFO."):
						streamReads++
						return &nats.Msg{Data: observed.pending[0]}, nil
					case strings.HasPrefix(subject, "$JS.API.CONSUMER.INFO."):
						return &nats.Msg{Data: observed.oneConsumer}, nil
					default:
						writes++
						return nil, fmt.Errorf("unexpected write %s", subject)
					}
				})
				_, err := reconcile.Apply(ctx, api, []topology.Store{observed.store}, reconcile.FixedNames)
				if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), observed.store.Name()) {
					t.Errorf("Apply returned %v, want deadline exceeded naming the parent stream", err)
				}
				if elapsed := time.Since(start); elapsed != row.bound {
					t.Errorf("Apply ended after %s, want the %s budget", elapsed, row.bound)
				}
				if writes != 0 || streamReads < 2 {
					t.Errorf("Apply sent %d writes and read the stream %d times, want no write and repeated assignment reads", writes, streamReads)
				}
			})
		})
	}
}

func TestApplyRaisesDeclaredConsumerCopiesAfterTheParentAssignment(t *testing.T) {
	t.Parallel()
	for _, names := range []reconcile.ConsumerNames{reconcile.FixedNames, reconcile.FreshNames} {
		t.Run(names.String(), func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			inputs := topology.DefaultInputs()
			inputs.Replicas = 1
			rows := topology.DeclaredFor(inputs)
			one := rows[rowIndex(t, rows, topology.CIRevisionsStream)]
			h.applied(t, []topology.Store{one})
			before, err := h.admin.ConsumerInfo(one.Name(), one.Consumers[0].Config.Durable)
			if err != nil {
				t.Fatalf("read the one-copy durable: %v", err)
			}
			store := revisionsRow(t)
			if _, err := h.applyIn(t, []topology.Store{store}, names); err != nil {
				t.Fatalf("raise the parent and its declared consumer: %v", err)
			}
			testnats.AwaitConsumerCopies(t, h.admin, store.Name(), store.Consumers[0].Config.Durable, 3)
			after, err := h.admin.ConsumerInfo(store.Name(), store.Consumers[0].Config.Durable)
			if err != nil {
				t.Fatalf("read the three-copy durable: %v", err)
			}
			if !after.Created.Equal(before.Created) {
				t.Errorf("the durable was recreated: %s before, %s after", before.Created, after.Created)
			}
		})
	}
}

func TestApplyWaitsForTheParentBeforeMakingAMissingConsumer(t *testing.T) {
	t.Parallel()
	observed := observeAssignments(t)
	stream, durable := observed.store.Name(), observed.store.Consumers[0].Config.Durable
	if err := observed.hub.admin.DeleteConsumer(stream, durable); err != nil {
		t.Fatalf("delete the durable before Apply: %v", err)
	}
	missing, err := observed.hub.conn.RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.INFO."+stream+"."+durable, nil)
	if err != nil {
		t.Fatalf("capture the missing consumer answer: %v", err)
	}
	observed.oneConsumer = missing.Data
	// Fresh mode must leave the missing Dispatch durable to its creator. Fixed mode then
	// creates it, only after the parent assignment, with the declared explicit replica count.
	for _, names := range []reconcile.ConsumerNames{reconcile.FreshNames, reconcile.FixedNames} {
		t.Run(names.String(), func(t *testing.T) {
			api := &assignmentRequester{assignmentObservations: observed, earlier: true}
			_, err := reconcile.Apply(testwait.Context(t), api, []topology.Store{observed.store}, names)
			if err != nil {
				t.Fatalf("apply with a missing consumer: %v", err)
			}
			if names == reconcile.FreshNames {
				if len(api.consumerWrites) != 0 || api.streamReads != 1 {
					t.Errorf("fresh mode sent writes %v and read the stream %d times, want no write and no assignment wait", api.consumerWrites, api.streamReads)
				}
				return
			}
			if len(api.consumerWrites) != 1 || api.consumerWrites[0] != "create" || api.consumerReads != 2 {
				t.Errorf("writes %v and %d consumer reads, want one create after a reread", api.consumerWrites, api.consumerReads)
			}
			testnats.AwaitConsumerCopies(t, observed.hub.admin, stream, durable, 3)
		})
	}
}

func TestApplyReturnsAnInvalidConsumerReplicaRaiseWithoutWaiting(t *testing.T) {
	t.Parallel()
	observed := observeAssignments(t)
	for _, names := range []reconcile.ConsumerNames{reconcile.FixedNames, reconcile.FreshNames} {
		t.Run(names.String(), func(t *testing.T) {
			store := revisionsRow(t)
			store.Consumers[0].Config.Replicas = 4
			// The real parent already has three assigned peers. Let the invalid update reach
			// that cluster without the requester's dependency-order gate intercepting it.
			api := &assignmentRequester{assignmentObservations: observed, earlier: true, assigned: true}
			_, err := reconcile.Apply(testwait.Context(t), api, []topology.Store{store}, names)
			var apiErr *reconcile.APIError
			if !errors.As(err, &apiErr) || apiErr.ErrCode != consumerReplicasExceedStream {
				t.Errorf("Apply returned %v, want the invalid-replica API refusal", err)
			}
			if api.streamReads != 1 || api.consumerReads != 1 || len(api.consumerWrites) != 1 || api.consumerWrites[0] != "update" {
				t.Errorf("Apply made %d stream reads, %d consumer reads and writes %v, want no wait and one update attempt", api.streamReads, api.consumerReads, api.consumerWrites)
			}
		})
	}
}
