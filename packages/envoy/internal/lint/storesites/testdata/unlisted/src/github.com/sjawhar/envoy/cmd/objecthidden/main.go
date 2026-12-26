package main

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

type legacyManager interface {
	ObjectStore(bucket string) (nats.ObjectStore, error) // want `legacyManager\).ObjectStore reaches \(github.com/nats-io/nats.go.ObjectStoreManager\).ObjectStore.*parameter 0.*"names":"object","verbs":\["INFO"\]`
}

type modernManager interface {
	CreateObjectStore(ctx context.Context, cfg jetstream.ObjectStoreConfig) (jetstream.ObjectStore, error) // want `modernManager\).CreateObjectStore reaches \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).CreateObjectStore.*parameter 1.*"names":"object-config","verbs":\["CREATE"\]`
}

type legacyOpener interface {
	OpenLegacy(bucket string) error // want `legacyOpener\).OpenLegacy reaches \(github.com/sjawhar/envoy/internal/bus.ObjectOpener\).OpenLegacy.*parameter 0.*"names":"object","verbs":\["INFO"\]`
}

type legacyCreator interface {
	CreateLegacy(cfg *nats.ObjectStoreConfig) error // want `legacyCreator\).CreateLegacy reaches \(github.com/sjawhar/envoy/internal/bus.ObjectOpener\).CreateLegacy.*parameter 0.*"names":"object-config","verbs":\["CREATE"\]`
}

type modernOpener interface {
	OpenModern(ctx context.Context, bucket string) error // want `modernOpener\).OpenModern reaches \(github.com/sjawhar/envoy/internal/bus.ObjectOpener\).OpenModern.*parameter 1.*"names":"object","verbs":\["INFO"\]`
}

type modernCreator interface {
	CreateModern(ctx context.Context, cfg jetstream.ObjectStoreConfig) error // want `modernCreator\).CreateModern reaches \(github.com/sjawhar/envoy/internal/bus.ObjectOpener\).CreateModern.*parameter 1.*"names":"object-config","verbs":\["CREATE"\]`
}

var _ legacyOpener = bus.ObjectOpener{}
var _ legacyCreator = bus.ObjectOpener{}
var _ modernOpener = bus.ObjectOpener{}
var _ modernCreator = bus.ObjectOpener{}

func main() {}
