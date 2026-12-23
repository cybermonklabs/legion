package duty_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAHoldTakeCarriesOnlyTheBuildNamedByThePreviousHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		exists     bool
		named      bool
		mismatched bool
		sameHolder bool
		wantNamed  bool
	}{
		{name: "fresh name"},
		{name: "unknown previous build", exists: true},
		{name: "another holder's build marker", exists: true, mismatched: true},
		{name: "previous holder named this build", exists: true, named: true, wantNamed: true},
		{name: "same holder named this build", exists: true, named: true, sameHolder: true, wantNamed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			previous, next := uuid.New(), uuid.New()
			if row.sameHolder {
				next = previous
			}
			var named *uuid.UUID
			if row.named {
				named = &previous
			} else if row.mismatched {
				named = new(uuid.New())
			}
			if row.exists {
				if _, err := database.Pool.Exec(ctx, `
					insert into duty_holds (name, holder, token, expires_at, build_holder)
					values ($1, $2, 'old', now() - interval '1 second', $3)`, holdName, previous, named); err != nil {
					t.Fatalf("seed the previous hold: %v", err)
				}
			}
			opts := tokenHoldOptions("next")
			opts.CarryBuild = true
			hold := mustTakeHold(t, database.Pool, next, opts)
			if got := hold.BuildNamed(); got != row.wantNamed {
				t.Errorf("BuildNamed = %t, want %t", got, row.wantNamed)
			}
			var holder uuid.UUID
			var build *uuid.UUID
			var token string
			if err := database.Pool.QueryRow(ctx, `select holder, build_holder, token from duty_holds where name = $1`, holdName).Scan(&holder, &build, &token); err != nil {
				t.Fatal(err)
			}
			if holder != next || token != "next" {
				t.Errorf("hold row = holder %s token %q, want %s and next", holder, token, next)
			}
			if row.wantNamed {
				if build == nil || *build != next {
					t.Errorf("build_holder = %v, want the new holder %s", build, next)
				}
			} else if build != nil {
				t.Errorf("build_holder = %s, want null", *build)
			}
		})
	}
}

func TestAHoldsBuildAnswerIsTheTakeAnswer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	opts := tokenHoldOptions("")
	opts.CarryBuild = true
	hold := mustTakeHold(t, database.Pool, uuid.New(), opts)
	if hold.BuildNamed() {
		t.Fatal("a fresh take named a build")
	}
	if _, err := database.Pool.Exec(t.Context(), `update duty_holds set build_holder = holder where name = $1`, holdName); err != nil {
		t.Fatal(err)
	}
	if hold.BuildNamed() {
		t.Fatal("BuildNamed changed after the take's row was updated")
	}
}

func TestACarryBuildTakePreservesTheLiveHolderAndComparedToken(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	first := mustTakeHold(t, database.Pool, uuid.New(), tokenHoldOptions("current"))
	if _, err := database.Pool.Exec(ctx, `update duty_holds set build_holder = holder where name = $1`, holdName); err != nil {
		t.Fatal(err)
	}
	opts := tokenHoldOptions("current")
	opts.CarryBuild = true
	if hold, err := duty.TryHold(ctx, database.Pool, holdName, uuid.New(), opts); err != nil || hold != nil {
		if hold != nil {
			_ = hold.Release(ctx)
		}
		t.Fatalf("take another holder's live row = %v, %v; want nil, nil", hold, err)
	}
	if err := first.Lapse(ctx); err != nil {
		t.Fatal(err)
	}
	opts.CompareToken = true
	opts.Token = "stale"
	if hold, err := duty.TryHold(ctx, database.Pool, holdName, uuid.New(), opts); err != nil || hold != nil {
		if hold != nil {
			_ = hold.Release(ctx)
		}
		t.Fatalf("take with stale token = %v, %v; want nil, nil", hold, err)
	}
	opts.Token = "current"
	if hold := mustTakeHold(t, database.Pool, uuid.New(), opts); !hold.BuildNamed() {
		t.Fatal("a refused take erased the previous holder's build")
	}
}

func TestAHoldsBuildSurvivesLapseButNotReleaseOrAnEarlierBuildsTake(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"lapse", "release", "expiry"} {
		for _, earlierBuild := range []bool{false, true} {
			name := ending + "/this build"
			if earlierBuild {
				name = ending + "/earlier build"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				ctx := context.Background()
				opts := tokenHoldOptions("")
				opts.CarryBuild = true
				first := mustTakeHold(t, database.Pool, uuid.New(), opts)
				if _, err := database.Pool.Exec(ctx, `update duty_holds set build_holder = holder where name = $1`, holdName); err != nil {
					t.Fatal(err)
				}
				switch ending {
				case "lapse":
					if err := first.Lapse(ctx); err != nil {
						t.Fatal(err)
					}
				case "release":
					if err := first.Release(ctx); err != nil {
						t.Fatal(err)
					}
				case "expiry":
					if _, err := database.Pool.Exec(ctx, `update duty_holds set expires_at = now() - interval '1 second' where name = $1`, holdName); err != nil {
						t.Fatal(err)
					}
				}
				if earlierBuild {
					older := opts
					older.CarryBuild = false
					base := mustTakeHold(t, database.Pool, uuid.New(), older)
					if err := base.Lapse(ctx); err != nil {
						t.Fatal(err)
					}
				}
				next := mustTakeHold(t, database.Pool, uuid.New(), opts)
				want := ending != "release" && !earlierBuild
				if got := next.BuildNamed(); got != want {
					t.Errorf("BuildNamed = %t, want %t", got, want)
				}
			})
		}
	}
}

func TestACarryBuildTakeReadsTheRowItReplacesAfterWaiting(t *testing.T) {
	t.Parallel()
	for _, namedAtCommit := range []bool{false, true} {
		name := "marker cleared while taking"
		if namedAtCommit {
			name = "marker set while taking"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			previous := uuid.New()
			var before *uuid.UUID
			if !namedAtCommit {
				before = &previous
			}
			if _, err := database.Pool.Exec(ctx, `insert into duty_holds (name, holder, expires_at, build_holder)
				values ($1, $2, now() - interval '1 second', $3)`, holdName, previous, before); err != nil {
				t.Fatal(err)
			}
			locked, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer locked.Rollback(ctx)
			var after *uuid.UUID
			if namedAtCommit {
				after = &previous
			}
			if _, err := locked.Exec(ctx, `update duty_holds set build_holder = $2 where name = $1`, holdName, after); err != nil {
				t.Fatal(err)
			}
			second := storetest.SecondProcess(t, database)
			conn, err := second.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			opts := tokenHoldOptions("")
			opts.CarryBuild = true
			type result struct {
				hold *duty.Hold
				err  error
			}
			answered := make(chan result, 1)
			var got result
			received := false
			t.Cleanup(func() {
				_ = locked.Rollback(context.Background())
				if !received {
					got = testwait.Receive(t, "the take after the row lock is released", answered)
				}
				if got.hold != nil {
					_ = got.hold.Release(context.Background())
				}
				conn.Release()
			})
			go func() {
				hold, err := duty.TryHold(ctx, conn, holdName, uuid.New(), opts)
				answered <- result{hold, err}
			}()
			var early bool
			got, early = storetest.WaitForQueuedBehind(t, locked, conn.Conn().PgConn().PID(), answered)
			if early {
				received = true
				t.Fatalf("take answered before waiting for the previous row: %v", got.err)
			}
			if err := locked.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			got = testwait.Receive(t, "the take after the previous row commits", answered)
			received = true
			if got.err != nil || got.hold == nil {
				t.Fatalf("take = %v, %v; want a hold", got.hold, got.err)
			}
			if got.hold.BuildNamed() != namedAtCommit {
				t.Errorf("BuildNamed = %t, want the locked row's committed %t", got.hold.BuildNamed(), namedAtCommit)
			}
			var matches bool
			if err := database.Pool.QueryRow(ctx, `select coalesce(build_holder = holder, false) from duty_holds where name = $1`, holdName).Scan(&matches); err != nil {
				t.Fatal(err)
			}
			if matches != namedAtCommit {
				t.Errorf("stored build matches its holder = %t, want %t", matches, namedAtCommit)
			}
		})
	}
}
