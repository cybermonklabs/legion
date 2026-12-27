package roleservice_test

import (
	"testing"
	"time"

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

func TestOneOfManyClaimsWins(t *testing.T) {
	world := storetest.NewWorld(time.Now())
	answers := make(chan native.RoleClaimAnswer)
	const claimants = 100
	for i := range claimants {
		by := agent("ses_" + string(rune('a'+i/26)) + string(rune('a'+i%26)))
		world.Seen(by.Session, "p")
		go func() { answers <- world.Engine().Claim(t.Context(), by, soft("p")) }()
	}
	held := map[uint64]int{}
	for range claimants {
		if answer := <-answers; answer.Result == native.RoleClaimResultHeld {
			held[answer.HolderEpoch]++
		}
	}
	if len(held) != 1 {
		t.Errorf("%d claims hold the role: %v", len(held), held)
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

func TestAClaimEndsTheKeyOfTheRoleThatItTakes(t *testing.T) {
	world := storetest.NewWorld(time.Now())
	engine := world.Engine()
	suspended, other := agent("ses_suspended"), agent("ses_other")
	world.Seen(suspended.Session, "p1")
	world.Seen(other.Session, "p2")
	first := engine.Claim(t.Context(), suspended, soft("p1"))
	world.Mark(suspended.Session, rolelease.Mark{Stands: rolelease.Yes, Number: 7})
	role := rolelease.Role{Project: "ACME", Name: "reviewer"}
	key, err := rolelease.EncodeSuspendedRole(rolelease.SuspendedRole{
		Role: role, Session: suspended.Session, Process: "p1", Principal: suspended.Principal, Epoch: first.HolderEpoch, Mark: 7,
	})
	if err != nil {
		t.Fatal(err)
	}
	if landed, err := world.Links.Write(t.Context(), rolelease.SuspendedKey(role), key, 0); err != nil || !landed {
		t.Fatalf("write the key: %t (%v)", landed, err)
	}
	stands := func() bool {
		record, err := world.Links.Read(t.Context(), rolelease.SuspendedKey(role))
		if err != nil {
			t.Fatal(err)
		}
		return record.Found
	}
	for _, lost := range []bool{false, true} {
		if lost {
			world.Leases.Lose()
		}
		if got := engine.Claim(t.Context(), other, soft("p2")); got.Result != native.RoleClaimResultRefused || !stands() {
			t.Fatalf("lost %t: a soft claim of a suspended role = %+v, and its key stands %t", lost, got, stands())
		}
	}
	hard := soft("p2")
	hard.Mode = native.RoleClaimModeHard
	if got := engine.Claim(t.Context(), other, hard); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= first.HolderEpoch || stands() {
		t.Errorf("a hard claim of a suspended role = %+v, and its key stands %t; want an epoch above %d and no key", got, stands(), first.HolderEpoch)
	}
}
