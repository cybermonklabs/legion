package schemanodes

import (
	"bytes"
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

const RetryInterval = 30 * time.Second

type Installer struct {
	Store    store.Snapshots
	Wake     <-chan struct{}
	Retry    time.Duration
	Clock    clock.Clock
	OnSwitch func()
}

func RegisterWake(hub *pglisten.Hub) <-chan struct{} {
	return hub.Wake(Channel)
}

func InstallFromStore(ctx context.Context, db store.Snapshots) error {
	value, err := Read(ctx, db)
	if err != nil {
		return err
	}
	return pmdoc.Install(value)
}

func (i *Installer) Run(ctx context.Context) {
	duty.RunWoken(ctx, duty.WokenLoop{Wake: i.Wake, Clock: i.clock(), Pass: func(ctx context.Context) time.Time {
		if i.reload(ctx) {
			return time.Time{}
		}
		return i.clock().Now().Add(i.retryInterval())
	}})
}

func (i *Installer) reload(ctx context.Context) bool {
	value, err := Read(ctx, i.Store)
	if err != nil {
		slog.Warn("dispatch: read the block schema from the store", "error", err)
		return false
	}
	before := pmdoc.SchemaJSON()
	if err := pmdoc.Install(value); err != nil {
		slog.Error("dispatch: the store's block schema was not installed; this process keeps the schema it has and reads the store again",
			"error", err, "store_version", value.Version, "built_version", pmdoc.BuiltSchemaVersion(), "retry_in", i.retryInterval())
		return false
	}
	if i.OnSwitch != nil && !bytes.Equal(pmdoc.SchemaJSON(), before) {
		i.OnSwitch()
	}
	return true
}

func (i *Installer) retryInterval() time.Duration {
	if i.Retry > 0 {
		return i.Retry
	}
	return RetryInterval
}

func (i *Installer) clock() clock.Clock {
	if i.Clock != nil {
		return i.Clock
	}
	return clock.Real()
}
