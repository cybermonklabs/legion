package rolestore_test

import (
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStoreContract(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	client := bustest.Client(t, cluster.URL(), bustest.AnsweredOnTheWallClock(t)...)
	n := 0
	storetest.TestBucket(t, func(t *testing.T) roleservice.Bucket {
		n++
		config := &nats.KeyValueConfig{Bucket: fmt.Sprintf("contract_%d", n), Replicas: 3, Storage: nats.FileStorage}
		cluster.CreateKeyValue(t, client.Connection(), config)
		bucket, err := rolestore.OpenBucket(testwait.Context(t), client, config.Bucket)
		if err != nil {
			t.Fatal(err)
		}
		return bucket
	})
}
