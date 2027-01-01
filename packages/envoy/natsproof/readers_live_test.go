package natsproof_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

type readersRig struct {
	*rig
	client  *nats.Conn
	readers []string
}

func startReadersRig(t *testing.T) *readersRig {
	t.Helper()
	r := &readersRig{rig: startRig(t, openText(t))}
	r.client = r.connect(t, r.readySeed)
	for _, config := range []nats.StreamConfig{
		{Name: declaredStore.Name, Subjects: declaredStore.Subjects},
		{Name: "EXAMPLE_READ", Subjects: []string{"example-read.>"}},
	} {
		config.Storage, config.Replicas = nats.MemoryStorage, 3
		testnats.CreateStreamOn(t, r.client, config)
	}
	return r
}

func (r *readersRig) addReader(t *testing.T, name, deliver string) {
	t.Helper()
	testnats.CreateConsumerOn(t, r.client, "EXAMPLE_READ", server.ConsumerConfig{
		Name: name, DeliverSubject: deliver, Direct: true, InactiveThreshold: time.Hour,
	})
	r.readers = append(r.readers, name)
}

func (r *readersRig) requireStored(t *testing.T, stores []natscensus.Store, says string) {
	t.Helper()
	r.proofs.put(t, "an old proof")
	digest, err := natsproof.Prove(testwait.Context(t), r.hub(), r.look(stores...))
	require.Empty(t, digest)
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	require.NotErrorIs(t, err, natsproof.ErrDiffers)
	require.ErrorContains(t, err, says)
	require.NotContains(t, err.Error(), "could not compare")
	r.requireNoReader(t, err)
	_, stands := r.proofs.proof(t)
	require.False(t, stands, "a proof stands after a failure")
}

func (r *readersRig) requireNoReader(t *testing.T, err error) {
	t.Helper()
	requireNoCrossing(t, err.Error())
	for _, name := range r.readers {
		require.NotContains(t, err.Error(), name)
	}
}

// A direct reader, which one server alone knows, keeps the key away where a store of its account takes the
// subject at which it delivers: a subject that the store takes now, also where the deploy takes it away,
// and one that only the deploy gives it. With the readers gone, the hub is proved again. Readers at subjects
// that no store takes keep no key away.
func TestLiveReadersThatAStoreTakesKeepTheKeyAway(t *testing.T) {
	t.Parallel()
	r := startReadersRig(t)
	for i := range 20 {
		r.addReader(t, fmt.Sprintf("example-good-%d", i), fmt.Sprintf("example-inbox.%d", i))
	}
	r.addReader(t, "example-later", "example-later.machine-9")
	r.requireProved(t)
	later := natscensus.Store{Name: declaredStore.Name, Subjects: append([]string{"example-later.>"}, declaredStore.Subjects...)}
	r.requireStored(t, []natscensus.Store{later}, `store "EXAMPLE_KEPT" of account "JETSTREAM": 1, of which 1 only after the deploy`)

	r.addReader(t, "example-now", "example-kept.project-7")
	r.requireStored(t, nil, `store "EXAMPLE_KEPT" of account "JETSTREAM": 1, of which 0 only after the deploy`)
	r.requireStored(t, []natscensus.Store{{Name: declaredStore.Name, Subjects: []string{"example-other.>"}}},
		`store "EXAMPLE_KEPT" of account "JETSTREAM": 1, of which 0 only after the deploy`)
	r.requireStored(t, []natscensus.Store{later}, `store "EXAMPLE_KEPT" of account "JETSTREAM": 2, of which 1 only after the deploy`)

	streams, err := r.client.JetStream()
	require.NoError(t, err)
	require.NoError(t, testnats.AwaitReply(t, "delete the stream of the readers", func(wait time.Duration) error {
		if err := streams.DeleteStream("EXAMPLE_READ", nats.MaxWait(wait)); !errors.Is(err, nats.ErrStreamNotFound) {
			return err
		}
		return nil
	}))
	r.requireProved(t)
}

func TestLiveReadersAreToldApartFromAccountsThatDiffer(t *testing.T) {
	t.Parallel()
	r := startReadersRig(t)
	r.addReader(t, "example-now", "example-kept.project-7")
	r.give(t, 1, []byte(replacedOnce(t, string(r.file), "  EXAMPLE_C {}\n", "")))
	digest, err := natsproof.Prove(testwait.Context(t), r.hub(), r.look())
	r.proofs.requireNone(t, digest, err, true)
	r.requireNoReader(t, err)
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	require.ErrorContains(t, err, `lacks the account "EXAMPLE_C"`)
	require.ErrorContains(t, err, `store "EXAMPLE_KEPT" of account "JETSTREAM": 1`)
}

var serverID = regexp.MustCompile(`"server_id":\s*"[^"]+"`)

// A server that says nothing of its stores, or that has started anew since it answered about its accounts,
// can hold a direct reader that no other server knows. So its hub is read again, until ctx ends.
func TestLiveReadersOfAnIncompleteLookAreReadAgain(t *testing.T) {
	t.Parallel()
	r := startReadersRig(t)
	for name, row := range map[string]struct {
		change func(answers []natscensus.JSZ) ([]natscensus.JSZ, error)
		says   string
	}{
		"a server that is missing": {func(answers []natscensus.JSZ) ([]natscensus.JSZ, error) {
			return answers[:2], nil
		}, `no JSZ from "n3"`},
		"a server that could not be asked": {func(answers []natscensus.JSZ) ([]natscensus.JSZ, error) {
			return answers[:2], errors.New("an example of a failure")
		}, "an example of a failure"},
		"a server that started anew": {func(answers []natscensus.JSZ) ([]natscensus.JSZ, error) {
			require.Regexp(t, serverID, string(answers[2].Data))
			answers[2].Data = serverID.ReplaceAll(answers[2].Data, []byte(`"server_id": "ID-of-another-start"`))
			return answers, nil
		}, `"n3" started anew`},
	} {
		incomplete := func(last int, ended func()) (natsproof.Look, *int) {
			look, looks := r.look(), 0
			read := look.Read
			look.Read = func(ctx context.Context) ([]natscensus.JSZ, error) {
				answers, err := read(ctx)
				if looks++; err != nil || looks > last {
					return answers, err
				}
				if looks == last {
					ended()
				}
				return row.change(answers)
			}
			return look, &looks
		}
		ctx, end := context.WithCancel(testwait.Context(t))
		defer end()
		look, looks := incomplete(3, end)
		r.proofs.put(t, "an old proof")
		digest, err := natsproof.Prove(ctx, r.hub(), look)
		require.Contains(t, r.proofs.requireNone(t, digest, err, false), row.says, name)
		require.NotErrorIs(t, err, natscensus.ErrStoredReader, name)
		require.Equal(t, 3, *looks, name)

		look, looks = incomplete(1, func() {})
		_, err = natsproof.Prove(testwait.Context(t), r.hub(), look)
		require.NoError(t, err, name)
		require.Equal(t, 2, *looks, name)
	}
}

// Where the end of ctx cuts a look off, the refusal says why the look before it did not count.
func TestLiveReadersOfALookThatTheTimeCutOffKeepTheCauseOfTheLastOne(t *testing.T) {
	t.Parallel()
	hub, _ := answeringHub(t, openFile(t), nil)
	hub, look := withoutReaders(hub)
	ctx, end := context.WithCancel(testwait.Context(t))
	looks := 0
	look.Read = func(ctx context.Context) ([]natscensus.JSZ, error) {
		if looks++; looks == 1 {
			return nil, errors.New("an example of a failure")
		}
		end()
		return nil, fmt.Errorf("an example of an end: %w", ctx.Err())
	}
	digest, err := natsproof.Prove(ctx, hub, look)
	refused := hub.Proofs.(*proofs).requireNone(t, digest, err, false)
	require.Contains(t, refused, "an example of a failure")
	require.NotContains(t, refused, "an example of an end")
	require.Equal(t, 2, looks)
}

// JetStream counts a server that has gone until somebody removes it from its group. Each server that runs has
// answered, so the look counts.
func TestLiveReadersAreLookedForWhereAServerHasGone(t *testing.T) {
	t.Parallel()
	hub, _ := answeringHub(t, openFile(t), nil)
	hub, look := withoutReaders(hub)
	read := look.Read
	ctx, end := context.WithCancel(testwait.Context(t))
	defer end()
	looks := 0
	look.Read = func(ctx context.Context) ([]natscensus.JSZ, error) {
		answers, err := read(ctx)
		for i := range answers {
			answers[i].Data = bytes.Replace(answers[i].Data, []byte("{"), []byte(`{"meta_cluster": {"cluster_size": 4}, `), 1)
		}
		if looks++; looks == 2 {
			end()
		}
		return answers, err
	}
	_, err := natsproof.Prove(ctx, hub, look)
	require.NoError(t, err)
	require.Equal(t, 1, looks)
}

// A server whose JetStream is off never gives a look that counts. A difference that two readings have shown
// ends the run all the same, and the error has both.
func TestLiveReadersOfALookThatNeverCountsKeepNoDifferenceWaiting(t *testing.T) {
	t.Parallel()
	hub, _ := answeringHub(t, openFile(t), func(_ int, servers []natscensus.ServerAccounts) { delete(servers[2].Accounts, "EXAMPLE_A") })
	hub, look := withoutReaders(hub)
	ctx, end := context.WithCancel(testwait.Context(t))
	defer end()
	looks := 0
	look.Read = func(context.Context) ([]natscensus.JSZ, error) {
		if looks++; looks == 3 {
			end()
		}
		return nil, errors.New("an example of a failure")
	}
	digest, err := natsproof.Prove(ctx, hub, look)
	refused := hub.Proofs.(*proofs).requireNone(t, digest, err, true)
	require.Contains(t, refused, `lacks the account "EXAMPLE_A"`)
	require.Contains(t, refused, "an example of a failure")
	require.Equal(t, 2, looks)
}

func TestAccountGateReadersCannotBeLeftOut(t *testing.T) {
	t.Parallel()
	hub, readings := answeringHub(t, openFile(t), nil)
	hub, look := withoutReaders(hub)
	for name, lacking := range map[string]natsproof.Look{"no look": {}, "no reader": {Stores: look.Stores}, "no store": {Read: look.Read}} {
		digest, err := natsproof.Prove(testwait.Context(t), hub, lacking)
		require.Contains(t, hub.Proofs.(*proofs).requireNone(t, digest, err, false), "the look at the readers", name)
		require.Zero(t, *readings, name)
	}
}
