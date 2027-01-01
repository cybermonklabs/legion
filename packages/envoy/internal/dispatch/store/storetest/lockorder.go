//go:build testhooks

package storetest

import (
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

func init() {
	advisorystore.RecordTo(os.Getenv(advisorystore.RecordEnv))
}
