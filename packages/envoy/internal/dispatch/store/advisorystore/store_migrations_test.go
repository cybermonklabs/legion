package advisorystore_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func init() { advisorystore.Migrations = store.Migrations() }
