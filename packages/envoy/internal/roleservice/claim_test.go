package roleservice_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func agent(session string) rolelease.Caller {
	return rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-1", Session: session, Projects: []string{"ACME"}}
}

func soft(process string) native.RoleClaimRequest {
	return native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: process, Mode: native.RoleClaimModeSoft}
}

// readTogether holds the first reads until each claimant has read, so that all of them decide on one state.
type readTogether struct {
	roleservice.Bucket
	first *sync.WaitGroup
	once  func()
}

func (b readTogether) Read(ctx context.Context, key string) (roleservice.Record, error) {
	record, err := b.Bucket.Read(ctx, key)
	b.once()
	b.first.Wait()
	return record, err
}

func TestOneOfManyClaimsWins(t *testing.T) {
	world := storetest.NewWorld(time.Now())
	const claimants = 100
	var first sync.WaitGroup
	first.Add(claimants)
	answers := make(chan native.RoleClaimAnswer)
	for i := range claimants {
		by := agent("ses_" + string(rune('a'+i/26)) + string(rune('a'+i%26)))
		world.Seen(by.Session, "p")
		stores := world.Stores()
		stores.Leases = readTogether{stores.Leases, &first, sync.OnceFunc(first.Done)}
		engine := world.EngineOn(stores)
		go func() { answers <- engine.Claim(t.Context(), by, soft("p")) }()
	}
	held := 0
	for range claimants {
		switch answer := <-answers; answer.Result {
		case native.RoleClaimResultHeld:
			held++
		case native.RoleClaimResultRefused:
		default:
			t.Errorf("a claim = %+v", answer)
		}
	}
	if held != 1 {
		t.Errorf("%d of %d claims hold the role", held, claimants)
	}
}

func TestASessionThatGoesOnInOneProcessIsLinkedToTheLastOne(t *testing.T) {
	world := storetest.NewWorld(time.Now())
	engine := world.Engine()
	old, successor := agent("ses_old"), agent("ses_new")
	world.Seen(old.Session, "p1")
	first := engine.Claim(t.Context(), old, soft("p1"))
	ask := soft("p1")
	ask.PreviousSessionID = old.Session
	second := engine.Claim(t.Context(), successor, ask)
	if first.Result != native.RoleClaimResultHeld || second.Result != native.RoleClaimResultHeld || second.HolderEpoch <= first.HolderEpoch {
		t.Fatalf("the claims = %+v, then %+v", first, second)
	}
	link := rolelease.Link{Session: successor.Session, Replaced: old.Session}
	if record, err := world.Links.Read(t.Context(), link.Key()); err != nil || !record.Found {
		t.Errorf("the link is read as %+v (%v)", record, err)
	}
	release := native.RoleReleaseRequest{Mode: native.RoleReleaseModeRelease,
		HeldRole: native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: first.HolderEpoch}}
	if got := engine.Release(t.Context(), old, release); got.Result != native.RoleEndResultSuperseded {
		t.Errorf("the replaced session's release = %+v, want superseded", got)
	}
	release.HolderEpoch = second.HolderEpoch
	if got := engine.Release(t.Context(), successor, release); got.Result != native.RoleEndResultDone {
		t.Errorf("the holder's release = %+v, want done", got)
	}
}

const suspendedKey = "suspended.ACME.reviewer"

func suspend(t *testing.T, world *storetest.World, holder rolelease.Caller, process string, epoch uint64) {
	t.Helper()
	world.Mark(holder.Session, rolelease.Mark{Stands: rolelease.Yes, Number: 7})
	key, err := rolelease.EncodeSuspendedRole(rolelease.SuspendedRole{
		Role: rolelease.Role{Project: "ACME", Name: "reviewer"}, Session: holder.Session, Process: process,
		Principal: holder.Principal, Epoch: epoch, Mark: 7,
	})
	if err != nil {
		t.Fatal(err)
	}
	if landed, err := world.Links.Write(t.Context(), suspendedKey, key, 0); err != nil || !landed {
		t.Fatalf("write the key: %t (%v)", landed, err)
	}
}

func keyStands(t *testing.T, world *storetest.World) bool {
	t.Helper()
	record, err := world.Links.Read(t.Context(), suspendedKey)
	if err != nil {
		t.Fatal(err)
	}
	return record.Found
}

func TestAKeyKeepsTheRoleOfASuspendedHolderUntilAnotherTakesIt(t *testing.T) {
	world := storetest.NewWorld(time.Now())
	engine := world.Engine()
	suspended, other := agent("ses_suspended"), agent("ses_other")
	world.Seen(suspended.Session, "p1")
	world.Seen(other.Session, "p2")
	first := engine.Claim(t.Context(), suspended, soft("p1"))
	suspend(t, world, suspended, "p1", first.HolderEpoch)
	for _, lost := range []bool{false, true} {
		if lost {
			world.Leases.Lose()
		}
		if got := engine.Claim(t.Context(), other, soft("p2")); got.Result != native.RoleClaimResultRefused || !keyStands(t, world) {
			t.Fatalf("leases lost %t: a soft claim of a suspended role = %+v, and its key stands %t", lost, got, keyStands(t, world))
		}
		if got := engine.Claim(t.Context(), suspended, soft("p1")); got.Result != native.RoleClaimResultHeld || !keyStands(t, world) {
			t.Fatalf("leases lost %t: its own claim = %+v, and its key stands %t", lost, got, keyStands(t, world))
		}
	}
	hard := soft("p2")
	hard.Mode = native.RoleClaimModeHard
	if got := engine.Claim(t.Context(), other, hard); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= first.HolderEpoch || keyStands(t, world) {
		t.Errorf("a hard claim of a suspended role = %+v, and its key stands %t; want an epoch above %d and no key", got, keyStands(t, world), first.HolderEpoch)
	}
}

// Had the release left the key, B would hear after the loss that the suspended agent holds the role.
func TestAReleaseEndsTheKeySoThatTheNextHolderSurvivesALoss(t *testing.T) {
	world := storetest.NewWorld(time.Now())
	engine := world.Engine()
	a, b := agent("ses_a"), agent("ses_b")
	world.Seen(a.Session, "p1")
	world.Seen(b.Session, "p2")
	first := engine.Claim(t.Context(), a, soft("p1"))
	suspend(t, world, a, "p1", first.HolderEpoch)
	release := native.RoleReleaseRequest{Mode: native.RoleReleaseModeRelease,
		HeldRole: native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: first.HolderEpoch}}
	if got := engine.Release(t.Context(), a, release); got.Result != native.RoleEndResultDone || keyStands(t, world) {
		t.Fatalf("the release = %+v, and the key stands %t", got, keyStands(t, world))
	}
	second := engine.Claim(t.Context(), b, soft("p2"))
	world.Pass(time.Second)
	world.Leases.Lose()
	if again := engine.Claim(t.Context(), b, soft("p2")); again.Result != native.RoleClaimResultHeld || again.HolderEpoch <= second.HolderEpoch {
		t.Errorf("after the loss B's claim = %+v, want an epoch above %d", again, second.HolderEpoch)
	}
}

type unreadable struct{ roleservice.Bucket }

func (unreadable) Read(context.Context, string) (roleservice.Record, error) {
	return roleservice.Record{}, errors.New("the record is there and cannot be read")
}

func TestNothingIsDecidedOnARecordThatCannotBeRead(t *testing.T) {
	for name, hide := range map[string]func(*roleservice.Stores){
		"the lease":                   func(s *roleservice.Stores) { s.Leases = unreadable{s.Leases} },
		"the key of a suspended role": func(s *roleservice.Stores) { s.Links = unreadable{s.Links} },
	} {
		t.Run(name, func(t *testing.T) {
			world := storetest.NewWorld(time.Now())
			stores := world.Stores()
			hide(&stores)
			engine := world.EngineOn(stores)
			by, hard := agent("ses_a"), soft("p1")
			hard.Mode = native.RoleClaimModeHard
			if got := engine.Claim(t.Context(), by, hard); got.Result != native.RoleClaimResultUnavailable || got.RetryAfterMs == 0 {
				t.Errorf("Claim = %+v, want unavailable", got)
			}
			if got, err := engine.ReadHolder(t.Context(), by, native.RoleLeaseReadRequest{Role: "reviewer", Project: "ACME"}); err != nil || got.Result != native.LeaseResultUnavailable {
				t.Errorf("ReadHolder = %+v (%v), want unavailable", got, err)
			}
			ask := native.RoleReleaseRequest{Mode: native.RoleReleaseModeRelease, HeldRole: native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: 1}}
			if got := engine.Release(t.Context(), by, ask); got.Result != native.RoleEndResultUnavailable {
				t.Errorf("Release = %+v, want unavailable", got)
			}
			if record, err := world.Leases.Read(t.Context(), "ACME.reviewer"); err != nil || record.Found {
				t.Errorf("a lease was written: %+v (%v)", record, err)
			}
		})
	}
}

func TestOnlyTheSideThatServesDecides(t *testing.T) {
	service, listener, moving := roleservice.Group{Side: roleservice.SideService}, roleservice.Group{Side: roleservice.SideListener}, roleservice.Group{}
	inSmall := map[string]bool{"ACME.reviewer": true}
	for _, row := range []struct {
		what     string
		groups   roleservice.Groups
		behind   time.Duration
		claims   bool
		reads    bool
		listener bool
	}{
		{"its small group is with the service", roleservice.Groups{Small: service, Rest: listener, InSmall: inSmall}, 0, true, true, false},
		{"its small group is with the listener", roleservice.Groups{Small: listener, Rest: service, InSmall: inSmall}, 0, false, false, true},
		{"it is in the rest", roleservice.Groups{Small: listener, Rest: service}, 0, true, true, false},
		{"its group moves", roleservice.Groups{Small: moving, Rest: service, InSmall: inSmall}, 0, false, false, false},
		{"the store's clock is 10 s behind", roleservice.Groups{Small: service, Rest: service}, 10 * time.Second, true, true, false},
		{"the store's clock is further behind", roleservice.Groups{Small: service, Rest: service}, 10*time.Second + 1, false, true, false},
		{"the store's clock is further ahead", roleservice.Groups{Small: service, Rest: service}, -10*time.Second - 1, false, true, false},
	} {
		t.Run(row.what, func(t *testing.T) {
			world := storetest.NewWorld(time.Now())
			world.Serve(row.groups)
			world.StoreBehind(row.behind)
			engine := world.Engine()
			want := native.RoleClaimResultUnavailable
			if row.claims {
				want = native.RoleClaimResultHeld
			}
			if got := engine.Claim(t.Context(), agent("ses_a"), soft("p1")); got.Result != want {
				t.Errorf("Claim = %+v, want %s", got, want)
			}
			got, err := engine.ReadHolder(t.Context(), agent("ses_a"), native.RoleLeaseReadRequest{Role: "reviewer", Project: "ACME"})
			if errors.Is(err, roleservice.ErrListenerServes) != row.listener || err == nil && (got.Result != native.LeaseResultUnavailable) != row.reads {
				t.Errorf("ReadHolder = %+v (%v)", got, err)
			}
		})
	}
}

func TestAnAnswerAboutTheGroupsCountsForTenSeconds(t *testing.T) {
	world := storetest.NewWorld(time.Now())
	engine := world.Engine()
	claim := func() string { return engine.Claim(t.Context(), agent("ses_a"), soft("p1")).Result }
	first := claim()
	world.Serve(roleservice.Groups{})
	world.Pass(10*time.Second - 1)
	within := claim()
	world.Pass(1)
	if after := claim(); first != native.RoleClaimResultHeld || within != native.RoleClaimResultHeld || after != native.RoleClaimResultUnavailable {
		t.Errorf("claims = %s, within 10 seconds %s, after them %s", first, within, after)
	}
}
