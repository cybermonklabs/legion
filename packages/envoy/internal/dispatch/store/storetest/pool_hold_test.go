package storetest

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const poolHoldEnv = "STORETEST_POOL_HOLD"

type stopsOnFatal struct {
	*testing.T
	failed   chan<- string
	returned <-chan struct{}
}

func (s stopsOnFatal) Fatalf(format string, args ...any) {
	select {
	case <-s.returned:
		s.T.Helper()
		s.T.Fatalf(format, args...)
	default:
	}
	s.failed <- fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (s stopsOnFatal) Fatal(args ...any) {
	select {
	case <-s.returned:
		s.T.Helper()
		s.T.Fatal(args...)
	default:
	}
	s.failed <- fmt.Sprint(args...)
	runtime.Goexit()
}

func fatalOf(t *testing.T, call func(t testing.TB)) string {
	failed := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		call(stopsOnFatal{T: t, failed: failed, returned: done})
	}()
	<-done
	select {
	case message := <-failed:
		return message
	default:
		return ""
	}
}

func TestATestsAdminStatementEndsByTheConnectEndWhileDropsHoldThePool(t *testing.T) {
	if os.Getenv(poolHoldEnv) == "" {
		t.Skip(poolHoldEnv + " is not set: this row holds the admin pool's logins for most of the binary's run")
	}
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	if !bounded {
		t.Skip("the row needs a -timeout: without one no connect has an end")
	}
	ctx := context.Background()
	slots := int(shared.admin.Config().MaxConns)
	names := make([]string, slots)
	dropped := false
	for i := range names {
		names[i] = randomName(t, testDatabasePrefix)
		if _, err := shared.admin.Exec(ctx, "create database "+names[i]+" strategy file_copy"); err != nil {
			t.Fatalf("create a database to drop: %v", err)
		}
		if _, err := shared.admin.Exec(ctx, testdb.WithoutJIT(names[i])); err != nil {
			t.Fatalf("turn JIT off on a database to drop: %v", err)
		}
	}
	testcleanup.Add(t, func() {
		if !dropped {
			for _, name := range names {
				dropDatabase(name)
			}
		}
	})
	trigger := fmt.Sprintf("storetest_pool_hold_%d", os.Getpid())
	control, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, "postgres"))+"&application_name=storetest-pool-hold")
	if err != nil {
		t.Fatalf("connect for the hold: %v", err)
	}
	testcleanup.Add(t, func() {
		_, _ = control.Exec(context.Background(), "drop event trigger if exists "+trigger)
		_, _ = control.Exec(context.Background(), "drop function if exists "+trigger+"()")
		_ = control.Close(context.Background())
	})
	hold := time.Until(end) + (testwait.Margin()/2+hangGuardPastEnd())/2
	name := strings.ReplaceAll(adminApplicationName(), "'", "")
	for _, statement := range []string{
		fmt.Sprintf("create or replace function %s() returns event_trigger language plpgsql as $f$ begin if current_setting('application_name') = '%s' then perform pg_sleep(%f); end if; end $f$", trigger, name, hold.Seconds()),
		"create event trigger " + trigger + " on login execute function " + trigger + "()",
	} {
		if _, err := control.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	shared.admin.Reset()
	dropped = true
	for _, name := range names {
		dropDatabase(name)
	}
	testwait.Until(t, "the drops to fill the admin pool", func() (string, bool) {
		stat := shared.admin.Stat()
		return fmt.Sprintf("%d of %d connections being made", stat.ConstructingConns(), slots), int(stat.ConstructingConns()) >= slots
	})
	t.Logf("%d drops wait on logins held %s from %s; the connect end is in %s", slots, hold.Round(time.Second), time.Now().UTC().Format(time.RFC3339), time.Until(end).Round(time.Second))

	failed := make(chan string, 1)
	done := make(chan struct{})
	began := time.Now()
	go func() {
		defer close(done)
		Empty(stopsOnFatal{T: t, failed: failed, returned: done})
	}()
	giveUp := time.NewTimer(time.Until(end.Add(testwait.Margin() / 2)))
	defer giveUp.Stop()
	select {
	case <-done:
		left := time.Until(end)
		select {
		case message := <-failed:
			t.Logf("Empty's statement ended %s after it began, %s before the connect end: %s", time.Since(began).Round(time.Second), left.Round(time.Second), message)
			if left > 5*time.Second {
				t.Fatalf("Empty's statement ended %s before the connect end; want it to end at that end, its bound", left.Round(time.Second))
			}
		default:
			t.Fatal("Empty made its database while the drops held every connection of the admin pool: the pool was not full, so this run proves nothing")
		}
	case <-giveUp.C:
		t.Errorf("Empty's statement had not ended %s after it began, %s past the connect end: its wait for one of the admin pool's connections outlasts that end", time.Since(began).Round(time.Second), time.Since(end).Round(time.Second))
		guard := time.NewTimer(time.Until(hangGuardAt(end)))
		defer guard.Stop()
		select {
		case <-done:
		case <-guard.C:
		}
	}
}
