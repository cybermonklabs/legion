//go:build testhooks

package storetest

import (
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func init() {
	advisorystore.RecordTo(os.Getenv(advisorystore.RecordEnv))
}
