package roleservice_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type passes struct {
	*passScene
	replicas []*roleservice.Engine
}

func passAlone(t *testing.T) passes {
	s := newPassScene(t)
	s.world.Alone()
	return passes{s, []*roleservice.Engine{s.engine}}
}

func (p passes) minutes(n int) {
	p.Helper()
	for range n {
		for _, engine := range p.replicas {
			if err := engine.Pass(p.Context()); err != nil {
				p.Fatal(err)
			}
		}
		p.world.Pass(time.Minute)
	}
}

func (p passes) claim(when string, by, mode, want string) {
	p.Helper()
	p.world.Seen(by, "p")
	for _, engine := range append(p.replicas, p.on(p.world.Stores())) {
		if got := p.claimsOn(engine, agent(by), "reviewer", mode); got.Result != want {
			p.Errorf("%s: the claim of %s hears %+v, want %s", when, by, got, want)
		}
	}
}

func TestNobodyCountsAsGoneAfterABreakOfTheService(t *testing.T) {
	p := passAlone(t)
	p.minutes(6)
	p.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	p.world.Pass(6 * time.Minute)
	p.claim("before the first pass", "ses_b", native.RoleClaimModeSoft, native.RoleClaimResultUnavailable)
	p.minutes(4)
	p.claim("four minutes after it", "ses_b", native.RoleClaimModeSoft, native.RoleClaimResultUnavailable)
	p.world.Seen("ses_a", "p")
	p.claim("once the holder is back", "ses_b", native.RoleClaimModeSoft, native.RoleClaimResultRefused)
	p.minutes(6)
	p.claim("once it is silent again", "ses_b", native.RoleClaimModeSoft, native.RoleClaimResultHeld)
}

func TestAHardClaimWaitsForNoPass(t *testing.T) {
	p := passAlone(t)
	p.minutes(6)
	p.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	p.world.Pass(6 * time.Minute)
	p.claim("before the first pass", "ses_b", native.RoleClaimModeHard, native.RoleClaimResultHeld)
}

func TestARollingDeployIsNoBreak(t *testing.T) {
	p := passAlone(t)
	p.minutes(6)
	p.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	p.world.Pass(time.Minute)
	p.replicas = []*roleservice.Engine{p.on(p.world.Stores())}
	p.minutes(5)
	p.claim("under the new replica alone", "ses_b", native.RoleClaimModeSoft, native.RoleClaimResultHeld)
}

func TestAPassThatFailsLaterIsNoBreak(t *testing.T) {
	p := passAlone(t)
	p.minutes(6)
	p.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	failing := p.on(storetest.Around(p.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Held.All" {
			return errors.New("the copy is not whole")
		}
		return do()
	}))
	for range 6 {
		if err := failing.Pass(p.Context()); err == nil {
			t.Fatal("the pass was whole")
		}
		p.world.Pass(time.Minute)
	}
	p.claim("while no pass is whole", "ses_b", native.RoleClaimModeSoft, native.RoleClaimResultHeld)
}

func TestWithoutTheNoteNobodyCountsAsGone(t *testing.T) {
	p := passAlone(t)
	p.minutes(6)
	p.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	p.minutes(6)
	blind := p.on(storetest.Around(p.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Links.Read" && call.Key == "passes" {
			return errors.New("no leader")
		}
		return do()
	}))
	p.world.Seen("ses_b", "p")
	if got := p.claimsOn(blind, agent("ses_b"), "reviewer", native.RoleClaimModeSoft); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("a claim hears %+v, want that nobody can say", got)
	}
}
