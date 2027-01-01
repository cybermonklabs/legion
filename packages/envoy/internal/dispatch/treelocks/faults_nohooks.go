//go:build !testhooks

package treelocks

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

func modeUnderFault(_ context.Context, _ string, mode advisorystore.Mode) advisorystore.Mode {
	return mode
}
