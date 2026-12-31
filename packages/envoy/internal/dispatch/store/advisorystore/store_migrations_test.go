package advisorystore_test

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

func init() { advisorystore.Migrations = store.Migrations() }
