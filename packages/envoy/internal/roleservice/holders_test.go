package roleservice_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// holders reads every page as Dispatch does, holds each to the contract and to the limit of an answer,
// and gives the names of the roles with the number of pages.
func (s *passScene) holders(engine *roleservice.Engine, limit int) (roles []string, pages int, last native.RoleHoldersAnswer) {
	s.Helper()
	for {
		last = engine.Holders(s.Context(), native.RoleHoldersRequest{After: last.Next})
		text, err := native.EncodeRoleHoldersAnswer(last)
		if err != nil || len(text) > limit {
			s.Fatalf("a page of %d bytes, and %d are allowed: %v", len(text), limit, err)
		}
		for _, h := range last.Holders {
			roles = append(roles, h.Project+"/"+h.Role)
		}
		if pages++; last.Next == "" {
			return roles, pages, last
		}
	}
}

func TestTheHoldersAreThoseWithAPresence(t *testing.T) {
	s := newPassScene(t)
	epoch := s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	s.claims("tester", "ses_gone", native.RoleClaimModeSoft)
	s.world.Gone("ses_gone", "p")
	s.releases("released", "ses_a", native.RoleReleaseModeRelease, s.claims("released", "ses_a", native.RoleClaimModeSoft))
	s.releases("handed-back", "ses_a", native.RoleReleaseModeHandBack, s.claims("handed-back", "ses_a", native.RoleClaimModeSoft))
	put(t, &s.world.Leases, "ACME.damaged", "{}")
	s.world.Pass(5 * time.Minute)
	s.releases("handed-back-now", "ses_a", native.RoleReleaseModeHandBack, s.claims("handed-back-now", "ses_a", native.RoleClaimModeSoft))
	roles, _, page := s.holders(s.engine, 1<<20)
	if want := []string{"ACME/handed-back-now", "ACME/reviewer"}; !slices.Equal(roles, want) {
		t.Fatalf("the holders are those of %v, want %v", roles, want)
	}
	want := native.RoleHeldBy{HeldRole: native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: epoch}, Session: "ses_a", ClientInstanceID: "p"}
	if !reflect.DeepEqual(page.Holders[1], want) {
		t.Errorf("the holder = %+v, want %+v", page.Holders[1], want)
	}
}

func TestTheHoldersAreThoseOfTheGroupsThatTheServiceServes(t *testing.T) {
	side := func(small, rest roleservice.Side) roleservice.Groups {
		return roleservice.Groups{Small: roleservice.Group{Side: small}, Rest: roleservice.Group{Side: rest}, InSmall: map[string]bool{"ACME.reviewer": true}}
	}
	const service, listener, moving, missing = roleservice.SideService, roleservice.SideListener, roleservice.SideMoving, roleservice.SideMissing
	for _, row := range []struct {
		what         string
		groups       roleservice.Groups
		refused      string
		roles        []string
		listener     bool
		noneCanSayIt bool
	}{
		{"both", side(service, service), "", []string{"ACME/reviewer", "ACME/tester"}, false, false},
		{"the small one", side(service, listener), "", []string{"ACME/reviewer"}, false, false},
		{"the rest, while the small one moves", side(moving, service), "", []string{"ACME/tester"}, false, false},
		{"none", side(listener, listener), "", nil, true, false},
		{"none, and one moves", side(listener, moving), "", nil, false, false},
		{"the record of the rest is missing", side(service, missing), "", nil, false, true},
		{"both records are missing", side(missing, missing), "", nil, false, true},
		{"the records cannot be read", side(service, service), "Groups.Read", nil, false, true},
		{"the copy of the leases is not whole", side(service, service), "Held.All", nil, false, true},
		{"the presences cannot be listed", side(service, service), "Presence.Known", nil, false, true},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
			s.claims("tester", "ses_b", native.RoleClaimModeSoft)
			s.world.Serve(row.groups)
			roles, _, page := s.holders(s.on(storetest.Around(s.world.Stores(), refuses(row.refused))), 1<<20)
			if (page.Result == native.RoleHoldersResultUnavailable) != row.noneCanSayIt || page.ListenerServesAll != row.listener || !slices.Equal(roles, row.roles) {
				t.Errorf("the answer = %+v, want the holders of %v, listener_serves_all %t, unavailable %t", page, row.roles, row.listener, row.noneCanSayIt)
			}
		})
	}
}

func TestTheHoldersComeInOrderInPagesThatFit(t *testing.T) {
	s := newPassScene(t)
	var want []string
	for _, project := range []string{"ACME", "ACME2", "_"} {
		for i := range 20 {
			name := fmt.Sprintf("role-%02d", i)
			by := agent("ses_a")
			by.Projects = []string{"ACME", "ACME2"}
			s.world.Seen("ses_a", "p")
			ask := native.RoleClaimRequest{Role: name, Project: project, ClientInstanceID: "p", Mode: native.RoleClaimModeSoft}
			if got := s.engine.Claim(t.Context(), by, ask); got.Result != native.RoleClaimResultHeld {
				t.Fatalf("Claim = %+v", got)
			}
			want = append(want, project+"/"+name)
		}
	}
	const limit = 1000
	stores := s.world.Stores()
	stores.MaxAnswer = limit
	roles, pages, _ := s.holders(s.on(stores), limit)
	if !slices.Equal(roles, want) {
		t.Errorf("the pages hold %v, want %v", roles, want)
	}
	// One holder takes about 115 bytes, so a page that is filled holds 8.
	if pages > 8 {
		t.Errorf("60 holders take %d pages of %d bytes, want at most 8", pages, limit)
	}
}
