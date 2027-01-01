// Package queuetest provides local wire servers for the intake queue clients.
package queuetest

import (
	"context"
	"slices"
	"sync"
	"testing"

	"cloud.google.com/go/pubsub/v2/pstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
)

// Hook intercepts a request before the server acts. The operation is its API
// method name and the resource is the Pub/Sub resource name or SQS queue URL.
type Hook func(ctx context.Context, operation, resource string) error

// Fixture serves a set of independent queues on one local endpoint.
type Fixture struct {
	mu      sync.Mutex
	queues  map[string][2]string
	records []callRecord
	env     []string
	hook    Hook
	create  func(testing.TB, string) [2]string
	open    func(testing.TB, string) queue.Queue
	pubsub  *pstest.Server
}

type callRecord struct {
	operation         string
	resource          string
	maximum           int32
	waitSeconds       int32
	visibilitySeconds int32
	attributeCount    int
	body              string
	id                string
}

// Addresses provisions the named pair once and returns the producer and consumer addresses.
func (f *Fixture) Addresses(t testing.TB, name string) (publish, consume string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	addresses, ok := f.queues[name]
	if !ok {
		addresses = f.create(t, name)
		f.queues[name] = addresses
	}
	return addresses[0], addresses[1]
}

// Env returns the endpoint and credentials settings for commands using the fixture.
func (f *Fixture) Env() []string { return slices.Clone(f.env) }

// Queue opens a producer and a consumer of the named queue through the real clients.
func (f *Fixture) Queue(t testing.TB, name string) (publish, consume queue.Queue) {
	t.Helper()
	putAddress, takeAddress := f.Addresses(t, name)
	if putAddress == takeAddress {
		q := f.open(t, putAddress)
		return q, q
	}
	return f.open(t, putAddress), f.open(t, takeAddress)
}

func (f *Fixture) record(ctx context.Context, call callRecord) error {
	f.mu.Lock()
	f.records = append(f.records, call)
	f.mu.Unlock()
	if f.hook != nil {
		return f.hook(ctx, call.operation, call.resource)
	}
	return nil
}

func (f *Fixture) calls() []callRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.records)
}
