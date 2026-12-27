package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/roleservice"
)

func TestStoreContract(t *testing.T) {
	TestBucket(t, func(*testing.T) roleservice.Bucket { return new(Bucket) })
}
