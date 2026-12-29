package delivery

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	ciDurableMadeAgainLine = "dispatch ci intake: made the lost durable again from its topology row"
	ciDurableMovedLine     = "dispatch ci intake: moved a durable this lane never bound to its stored position"
	ciBindFailedLine       = "dispatch ci intake: bind the durable"
)

// dispatchGrantedServer starts a NATS server whose one user holds Dispatch's grant, the grant
// production's Dispatch user holds, so a call the grant does not admit is refused here too.
func dispatchGrantedServer(t *testing.T) (*testnats.Granted, string) {
	t.Helper()
	seed, public := testnats.User(t)
	permissions := natsgrant.Dispatch("ci-intake")
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: permissions.Publish, Deny: permissions.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: permissions.Subscribe, Deny: permissions.SubscribeDeny},
	}})
	return server, seed
}

// startLaneAs runs the dedicated lane of durable as the granted user seed, as startLane does as
// the administrator.
func (r *ciRig) startLaneAs(url, seed, durable string) (*CIIntake, func()) {
	r.t.Helper()
	for _, lane := range dedicatedCILanes {
		if lane.durable != durable {
			continue
		}
		client, err := bus.Connect([]string{url}, bus.WithName(ciIntakeConnectionName), bus.WithEnvironment(testnats.SeedOnly(seed)))
		if err != nil {
			r.t.Fatalf("connect the CI intake as Dispatch's user: %v", err)
		}
		intake := newCILane(r.tuning, client, r.pool, storetest.RawLeases(r.t, r.pool), r.registry, lane.stream, lane.durable, lane.positionKey)
		met := metrics.New()
		intake.metrics = registerCIIntakeMetrics(met, intake.heldCount, func() map[string]int { return nil })
		intake.windowFailures = ciIntakeWindowFailures(met)
		return intake, r.run(intake, client)
	}
	r.t.Fatalf("no dedicated CI lane binds %s", durable)
	return nil, nil
}

func laneGapCount(lane *CIIntake) int64 {
	var total int64
	for _, sample := range lane.metrics.gapMessages.Samples() {
		total += sample.Value
	}
	return total
}

func topologyRowOf(t *testing.T, stream string) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Stream != nil && store.Name() == stream {
			if len(store.Consumers) != 1 {
				t.Fatalf("the topology row of %s declares %d consumers, want 1", stream, len(store.Consumers))
			}
			return store
		}
	}
	t.Fatalf("the topology declares no %s", stream)
	return topology.Store{}
}

// provisionFromRow makes the durable of stream's topology row as the topology Job makes it.
func provisionFromRow(t *testing.T, js natsgo.JetStreamContext, stream string) *natsgo.ConsumerInfo {
	t.Helper()
	config := topologyRowOf(t, stream).Consumers[0].Config
	info, err := js.AddConsumer(stream, &config)
	if err != nil {
		t.Fatalf("provision %s on %s from its topology row: %v", config.Durable, stream, err)
	}
	return info
}

func streamNamesOf(t *testing.T, js natsgo.JetStreamContext) []string {
	t.Helper()
	var names []string
	for name := range js.StreamNames() {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

type dedicatedLaneCase struct {
	name, stream, subjects, durable string
	message                         func(n int) contracts.Envelope
	gaps                            int
}

func dedicatedLaneCases() []dedicatedLaneCase {
	return []dedicatedLaneCase{
		{
			name: "copies", stream: cievidence.CopiesStream, subjects: cievidence.CopiesSubjects, durable: bus.DispatchCIDurable, gaps: 1,
			message: func(n int) contracts.Envelope {
				msg := ciEnvelope(contracts.GithubCheckRun, fmt.Sprintf("remade-copy-%d", n), checkRunBodyAt(int64(9100+n), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "success"))
				msg.Topic = contracts.GitHubCICopyReferenceStreamSubject(msg.Topic)
				return msg
			},
		},
		{
			name: "receipts", stream: cievidence.ReceiptsStream, subjects: cievidence.ReceiptsSubjects, durable: cievidence.ReceiptsDurable, gaps: 0,
			message: func(n int) contracts.Envelope {
				return laneReceipt(fmt.Sprintf("remade-receipt-%d", n), 3500+n, 50+n)
			},
		},
	}
}

// A dedicated lane whose durable the hub lost makes it again from its topology row, through the
// grant Dispatch's user holds, and moves it to the position the lane stored: it delivers what was
// published after that position, and not what it had applied. A durable that another made again
// while the lane did not hold it is moved the same way. No stream is made. The copy lane records
// the change of durable as one gap; the receipts lane records none.
func TestALostDedicatedCIDurableIsMadeAgainFromItsRowAtItsPosition(t *testing.T) {
	t.Parallel()
	for _, lane := range dedicatedLaneCases() {
		for _, madeByAnother := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/made-again-by-another=%t", lane.name, madeByAnother), func(t *testing.T) {
				t.Parallel()
				server, seed := dispatchGrantedServer(t)
				r := newCIRigOn(t, server.AdminURL, cievents.Default(), ciRigOptions{noDurable: true})
				makeDedicatedTestStream(t, r.js, lane.stream, lane.subjects)
				provisioned := provisionFromRow(t, r.js, lane.stream)
				first, stop := r.startLaneAs(server.URL(), seed, lane.durable)
				applied := r.publish(lane.message(1))
				r.awaitLane(first, applied, provisioned.Created)
				stop()

				r.publish(lane.message(2))
				if err := r.js.DeleteConsumer(lane.stream, lane.durable); err != nil {
					t.Fatal(err)
				}
				if madeByAnother {
					provisionFromRow(t, r.js, lane.stream)
				}
				last := r.publish(lane.message(3))
				streams := streamNamesOf(t, r.js)

				second, _ := r.startLaneAs(server.URL(), seed, lane.durable)
				remade := testwait.Until(t, lane.durable+" on "+lane.stream+" to exist as a durable other than the one deleted", func() (*natsgo.ConsumerInfo, bool) {
					info, err := r.js.ConsumerInfo(lane.stream, lane.durable)
					if errors.Is(err, natsgo.ErrConsumerNotFound) {
						return nil, false
					}
					if err != nil {
						t.Fatal(err)
					}
					return info, !info.Created.Equal(provisioned.Created)
				})
				r.awaitLane(second, last, remade.Created)
				info, err := r.js.ConsumerInfo(lane.stream, lane.durable)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(info.Config, provisioned.Config) {
					t.Errorf("%s is configured %+v, want as its topology row provisions it %+v", lane.durable, info.Config, provisioned.Config)
				}
				if info.Delivered.Consumer != 2 || info.Delivered.Stream != last {
					t.Errorf("%s delivered %d messages up to sequence %d, want 2 (sequences %d and %d), not the one applied at %d",
						lane.durable, info.Delivered.Consumer, info.Delivered.Stream, applied+1, last, applied)
				}
				line, other := ciDurableMadeAgainLine, ciDurableMovedLine
				if madeByAnother {
					line, other = other, line
				}
				records := r.logged(line)
				if len(records) != 1 || records[0]["durable"] != lane.durable || records[0]["stream"] != lane.stream ||
					fmt.Sprint(records[0]["start_seq"]) != fmt.Sprint(applied+1) || records[0]["at_stored_position"] != true {
					t.Errorf("logged %q %+v, want once for %s on %s at start_seq %d at its stored position", line, records, lane.durable, lane.stream, applied+1)
				}
				if records := r.logged(other); len(records) != 0 {
					t.Errorf("logged %q %+v, want none", other, records)
				}
				if got := streamNamesOf(t, r.js); !slices.Equal(got, streams) {
					t.Errorf("streams %v after the bind, want %v: the lane makes no stream", got, streams)
				}
				gaps := r.gapRows()
				if len(gaps) != lane.gaps || laneGapCount(second) != int64(lane.gaps) {
					t.Fatalf("gap rows %+v and gap count %d, want %d", gaps, laneGapCount(second), lane.gaps)
				}
				if lane.gaps == 1 && (gaps[0].firstSeq != applied+1 || gaps[0].lastSeq != applied+1) {
					t.Errorf("gap %+v, want one of unknown size at %d", gaps[0], applied+1)
				}
			})
		}
	}
}

// A dedicated lane binds a durable that is present as it stands across a change of holder: it
// makes nothing, moves nothing and records no gap, and the durable keeps its creation and its
// configuration.
func TestAPresentDedicatedCIDurableIsBoundAndNotMadeAgain(t *testing.T) {
	t.Parallel()
	for _, lane := range dedicatedLaneCases() {
		t.Run(lane.name, func(t *testing.T) {
			t.Parallel()
			server, seed := dispatchGrantedServer(t)
			r := newCIRigOn(t, server.AdminURL, cievents.Default(), ciRigOptions{noDurable: true})
			makeDedicatedTestStream(t, r.js, lane.stream, lane.subjects)
			provisioned := provisionFromRow(t, r.js, lane.stream)
			first, stop := r.startLaneAs(server.URL(), seed, lane.durable)
			r.awaitLane(first, r.publish(lane.message(1)), provisioned.Created)
			stop()
			last := r.publish(lane.message(2))
			second, _ := r.startLaneAs(server.URL(), seed, lane.durable)
			r.awaitLane(second, last, provisioned.Created)
			info, err := r.js.ConsumerInfo(lane.stream, lane.durable)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(info.Config, provisioned.Config) || info.Delivered.Consumer != 2 {
				t.Errorf("%s is configured %+v with %d delivered, want as provisioned %+v with 2", lane.durable, info.Config, info.Delivered.Consumer, provisioned.Config)
			}
			for _, line := range []string{ciDurableMadeAgainLine, ciDurableMovedLine} {
				if records := r.logged(line); len(records) != 0 {
					t.Errorf("logged %q %+v, want none", line, records)
				}
			}
			if gaps := r.gapRows(); len(gaps) != 0 {
				t.Errorf("gap rows %+v, want none", gaps)
			}
		})
	}
}

// A dedicated lane whose stream is missing makes neither the stream nor its durable, even on a
// connection whose user may make both: each bind fails, and the lane tries again.
func TestADedicatedCILaneWhoseStreamIsMissingMakesNothing(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	streams := streamNamesOf(t, r.js)
	r.startLane(bus.DispatchCIDurable)
	testwait.Until(t, "two failed binds of "+bus.DispatchCIDurable, func() (int, bool) {
		var failed int
		for _, record := range r.logged(ciBindFailedLine) {
			if record["durable"] == bus.DispatchCIDurable {
				failed++
			}
		}
		return failed, failed >= 2
	})
	if got := streamNamesOf(t, r.js); !slices.Equal(got, streams) {
		t.Errorf("streams %v, want %v: the lane makes no stream", got, streams)
	}
	if info, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable); err == nil {
		t.Errorf("the durable of the missing stream reads %+v, want none", info)
	}
}
