package roleservice_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

func (s *passScene) holders(engine *roleservice.Engine, by rolelease.Caller, limit int) (roles []string, pages int, last native.RoleHoldersAnswer) {
	s.Helper()
	for {
		last = engine.Holders(s.Context(), by, native.RoleHoldersRequest{After: last.Next})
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
	s.world.LosePresence()
	s.world.Seen("ses_a", "p")
	s.releases("released", "ses_a", native.RoleReleaseModeRelease, s.claims("released", "ses_a", native.RoleClaimModeSoft))
	s.releases("handed-back", "ses_a", native.RoleReleaseModeHandBack, s.claims("handed-back", "ses_a", native.RoleClaimModeSoft))
	put(t, &s.world.Leases, "ACME.damaged", "{}")
	s.world.Pass(5 * time.Minute)
	s.releases("handed-back-now", "ses_a", native.RoleReleaseModeHandBack, s.claims("handed-back-now", "ses_a", native.RoleClaimModeSoft))
	roles, _, page := s.holders(s.engine, dispatch, 1<<20)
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
	leaves := func(from roleservice.Side) roleservice.Groups {
		groups := side(moving, listener)
		groups.Small.From = from
		return groups
	}
	for _, row := range []struct {
		what         string
		groups       roleservice.Groups
		refused      string
		roles        []string
		listener     bool
		noneCanSayIt bool
	}{
		{"the small one", side(service, listener), "", []string{"ACME/reviewer"}, false, false},
		{"none", side(listener, listener), "", nil, true, false},
		{"the small one, which moves to the listener", leaves(service), "", []string{"ACME/reviewer"}, false, false},
		{"none, and one moves to the service", leaves(listener), "", nil, false, false},
		{"the record of the rest is missing", side(service, missing), "", nil, false, true},
		{"the record of the small one is missing", side(missing, service), "", nil, false, true},
		{"the records cannot be read", side(service, service), "Groups.Read", nil, false, true},
		{"the copy of the leases is not whole", side(service, service), "Held.All", nil, false, true},
		{"the presences cannot be listed", side(service, service), "Presence.Known", nil, false, true},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
			s.claims("tester", "ses_b", native.RoleClaimModeSoft)
			s.world.Serve(row.groups)
			roles, _, page := s.holders(s.on(storetest.Around(s.world.Stores(), refuses(row.refused))), dispatch, 1<<20)
			if (page.Result == native.RoleHoldersResultUnavailable) != row.noneCanSayIt || page.ListenerServesAll != row.listener || !slices.Equal(roles, row.roles) {
				t.Errorf("the answer = %+v, want the holders of %v, listener_serves_all %t, unavailable %t", page, row.roles, row.listener, row.noneCanSayIt)
			}
		})
	}
}

func TestTheHoldersComeWithTheNumberOfEachGroupsRecord(t *testing.T) {
	s := newPassScene(t)
	groups := roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService, Number: 9}, Rest: roleservice.Group{Side: roleservice.SideListener, Number: 7}}
	for _, want := range []native.RoleHoldersAnswer{
		{Small: native.RoleGroupState{Side: native.RoleGroupSideService, Number: 9}, Rest: native.RoleGroupState{Side: native.RoleGroupSideListener, Number: 7}},
		{Small: native.RoleGroupState{Side: native.RoleGroupSideService, Number: 10}, Rest: native.RoleGroupState{Side: native.RoleGroupSideListener, Number: 7}},
	} {
		groups.Small.Number = want.Small.Number
		s.world.Serve(groups)
		s.world.Pass(time.Minute)
		if _, _, page := s.holders(s.engine, dispatch, 1<<20); page.Small != want.Small || page.Rest != want.Rest {
			t.Errorf("the page says %+v and %+v of the groups, want %+v and %+v", page.Small, page.Rest, want.Small, want.Rest)
		}
	}
}

func TestTheHoldersComeInOrderInPagesThatFit(t *testing.T) {
	s := newPassScene(t)
	by := agent("ses_a")
	by.Projects = []string{"ACME", "ACME2"}
	s.world.Seen("ses_a", "p")
	want := []string{"ACME/legion-acme-acme-1-architect"}
	for _, project := range []string{"ACME", "ACME2", "_"} {
		for i := range 20 {
			want = append(want, fmt.Sprintf("%s/role-%02d", project, i))
		}
	}
	for _, role := range want {
		project, name, _ := strings.Cut(role, "/")
		ask := native.RoleClaimRequest{Role: name, Project: project, ClientInstanceID: "p", Mode: native.RoleClaimModeSoft}
		if got := s.engine.Claim(t.Context(), by, ask); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("Claim = %+v", got)
		}
	}
	for limit := 900; limit < 1050; limit += 11 {
		stores := s.world.Stores()
		stores.MaxAnswer = limit
		roles, pages, _ := s.holders(s.on(stores), dispatch, limit)
		if !slices.Equal(roles, want) {
			t.Fatalf("the pages of %d bytes hold %v, want %v", limit, roles, want)
		}
		if pages > 13 {
			t.Errorf("61 holders take %d pages of %d bytes, want at most 13", pages, limit)
		}
	}
	behindAListener := rolelease.Caller{Kind: rolelease.CallerListener, Projects: []string{"ACME2"}, Ceiling: rolelease.Visibility{Known: true, Projects: []string{"ACME2"}}}
	stores := s.world.Stores()
	stores.MaxAnswer = 900
	if roles, _, _ := s.holders(s.on(stores), behindAListener, 900); !slices.Equal(roles, want[21:41]) {
		t.Errorf("a listener of ACME2 alone reads the holders of %v, want %v", roles, want[21:41])
	}
	if got := s.engine.Holders(t.Context(), dispatch, native.RoleHoldersRequest{After: "no role"}); got.Result != native.RoleHoldersResultUnavailable || got.RetryAfterMs != 60_000 {
		t.Errorf("a page after something that no answer gave = %+v, want unavailable for a minute", got)
	}
}
