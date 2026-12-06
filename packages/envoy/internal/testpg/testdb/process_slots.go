package testdb

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/pgdsn"
)

var processSlotsTaken struct {
	once  sync.Once
	slots Slots
	err   error
}

// TakeProcessSlot reserves one slot of adminURL's server budget for a process with no tests.
// Discovery, the settings read and the wait use ctx, not testing flags. The slot is kept until
// process exit; subsequent calls return the first result. A copy uses its live holder's slots
// instead, as TakeSlots does. All of the process's connections must fit in SlotConnections.
func TakeProcessSlot(ctx context.Context, adminURL string) (Slots, error) {
	processSlotsTaken.once.Do(func() {
		processSlotsTaken.slots, processSlotsTaken.err = takeProcessSlot(ctx, adminURL)
	})
	return processSlotsTaken.slots, processSlotsTaken.err
}

func takeProcessSlot(ctx context.Context, adminURL string) (Slots, error) {
	const setting = "the process connection budget URL"
	if err := pgdsn.Refusal(setting, adminURL); err != nil {
		return Slots{}, err
	}
	server, err := url.Parse(adminURL)
	if err != nil {
		return Slots{}, fmt.Errorf("testdb: the process connection budget URL does not parse")
	}
	// Parse the pool settings as well, but use only its connection configuration: pool keys
	// must never be sent as Postgres runtime settings. DatabaseURL keeps pgx options' escapes.
	config, err := pgxpool.ParseConfig(DatabaseURL(*server, "postgres"))
	if err != nil {
		return Slots{}, fmt.Errorf("testdb: read the connection budget: %w", pgdsn.ConnectError(setting, adminURL, err))
	}
	address := net.JoinHostPort(config.ConnConfig.Host, strconv.Itoa(int(config.ConnConfig.Port)))
	count, id, err := func() (int, string, error) {
		conn, err := pgx.ConnectConfig(ctx, config.ConnConfig)
		if err != nil {
			return 0, "", err
		}
		defer conn.Close(context.Background())
		return readServerSlots(ctx, conn, address)
	}()
	if err != nil {
		return Slots{}, fmt.Errorf("testdb: read the connection budget: %w", pgdsn.ConnectError(setting, adminURL, err))
	}
	override, err := slotsOverride()
	if err != nil {
		return Slots{}, err
	}
	if override > 0 {
		count = override
	}
	shared := filepath.Join(os.TempDir(), "dispatch-test-slots")
	dir := filepath.Join(shared, id)
	for _, level := range []string{shared, dir} {
		if err := shareDir(level); err != nil {
			return Slots{}, err
		}
	}
	// A caller already covered by this process's TestMain must not take a second reservation.
	holders, err := slotHolders(dir)
	if err != nil {
		return Slots{}, err
	}
	for _, holder := range holders {
		if holder.pid == os.Getpid() {
			return Slots{Of: count, Copy: true, Dir: dir}, nil
		}
	}
	return takeSlotsWaiting(dir, address, count, need{}, os.Stderr, processSlotWait(ctx, dir, count, 1))
}

// processSlotWait supplies cancellation to the same acquisition machinery test binaries use.
// The caller releases its partial take and gate before returning the error.
func processSlotWait(ctx context.Context, dir string, count, requested int) func(string, func() bool) error {
	return func(what string, holds func() bool) error {
		tick := time.NewTicker(testwait.Poll)
		defer tick.Stop()
		for {
			if ctx.Err() != nil {
				free := count
				holders, err := slotHolders(dir)
				if err != nil {
					return fmt.Errorf("testdb: connection budget wait for %s: %w; read free slots: %v", what, context.Cause(ctx), err)
				}
				for _, holder := range holders {
					free -= holder.slots
				}
				return fmt.Errorf("testdb: connection budget wait for %s: %w; requested %d slots, %d free at cancellation", what, context.Cause(ctx), requested, max(0, free))
			}
			if holds() {
				// A cancellation concurrent with the take must release it, not keep it.
				if ctx.Err() == nil {
					return nil
				}
				continue
			}
			select {
			case <-ctx.Done():
			case <-tick.C:
			}
		}
	}
}
