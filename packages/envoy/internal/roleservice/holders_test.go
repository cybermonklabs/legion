package roleservice_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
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

func TestTheHoldersNameEachRoleWhoseLeaseCannotBeRead(t *testing.T) {
	service, listener := roleservice.Group{Side: roleservice.SideService}, roleservice.Group{Side: roleservice.SideListener}
	moves := roleservice.Group{Side: roleservice.SideMoving, From: roleservice.SideService}
	all := roleservice.Groups{Small: service, Rest: service}
	small := func(small, rest roleservice.Group) roleservice.Groups {
		return roleservice.Groups{Small: small, Rest: rest, InSmall: map[string]bool{"ACME.reviewer": true, "ACME.tester": true, "ACME.damaged": true}}
	}
	behindAListener := func(project string) rolelease.Caller {
		return rolelease.Caller{Kind: rolelease.CallerListener, Projects: []string{project}, Ceiling: rolelease.Visibility{Known: true, Projects: []string{project}}}
	}
	named := func(names ...string) (roles []native.RoleName) {
		for _, name := range names {
			project, role, _ := strings.Cut(name, ".")
			roles = append(roles, native.RoleName{Project: project, Role: role})
		}
		return roles
	}
	var many []string
	for i := range native.RoleHoldersMaxUnreadable + 1 {
		many = append(many, fmt.Sprintf("ACME.damaged-%03d", i))
	}
	both := []string{"ACME/reviewer", "ACME/tester"}
	for _, row := range []struct {
		what    string
		damaged []string
		groups  roleservice.Groups
		by      rolelease.Caller
		roles   []string
		want    []native.RoleName
	}{
		{"none", nil, all, dispatch, both, nil},
		{"one beside two good ones", []string{"ACME.damaged"}, all, dispatch, both, named("ACME.damaged")},
		{"some, in the order of the holders", []string{"ACME2.a", "ACME.z", "ACME.legion-acme-acme-1-architect"}, all, dispatch, both,
			named("ACME.legion-acme-acme-1-architect", "ACME.z", "ACME2.a")},
		{"one of a group that the listener serves", []string{"ACME.damaged", "ACME.other"}, small(service, listener), dispatch, both, named("ACME.damaged")},
		{"one of a group that moves to the listener", []string{"ACME.damaged", "ACME.other"}, small(moves, listener), dispatch, both, named("ACME.damaged")},
		{"one of a project that the listener does not serve", []string{"ACME2.damaged"}, all, behindAListener("ACME"), both, nil},
		{"one of the project that the listener serves", []string{"ACME.damaged", "ACME2.damaged"}, all, behindAListener("ACME2"), nil, named("ACME2.damaged")},
		{"100", many[1:], all, dispatch, both, named(many[1:]...)},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
			s.claims("tester", "ses_b", native.RoleClaimModeSoft)
			for _, role := range named(row.damaged...) {
				put(t, &s.world.Leases, rolelease.Role{Project: role.Project, Name: role.Role}.Key(), "{}")
			}
			s.world.Serve(row.groups)
			if roles, _, page := s.holders(s.engine, row.by, 1<<20); page.Result != native.RoleHoldersResultPage || !slices.Equal(roles, row.roles) || !slices.Equal(page.Unreadable, row.want) {
				t.Errorf("the answer is %+v, want the holders of %v and %v unreadable", page, row.roles, row.want)
			}
		})
	}
	t.Run("101", func(t *testing.T) {
		s := newPassScene(t)
		s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
		for _, key := range many {
			put(t, &s.world.Leases, key, "{}")
		}
		if got := s.engine.Holders(t.Context(), dispatch, native.RoleHoldersRequest{}); got.Result != native.RoleHoldersResultUnavailable {
			t.Errorf("101 leases that cannot be read give %+v, want unavailable", got)
		}
	})
	t.Run("on each page", func(t *testing.T) {
		s := newPassScene(t)
		want := named("ACME.a-damaged", "ACME.z-damaged")
		for _, role := range want {
			put(t, &s.world.Leases, role.Project+"."+role.Role, "{}")
		}
		for i := range 20 {
			s.claims(fmt.Sprintf("role-%02d", i), "ses_a", native.RoleClaimModeSoft)
		}
		const limit = 900
		stores := s.world.Stores()
		stores.MaxAnswer = limit
		engine, held, pages := s.on(stores), 0, 0
		for next := ""; pages == 0 || next != ""; pages++ {
			page := engine.Holders(t.Context(), dispatch, native.RoleHoldersRequest{After: next})
			text, err := native.EncodeRoleHoldersAnswer(page)
			if err != nil || len(text) > limit || !slices.Equal(page.Unreadable, want) {
				t.Fatalf("page %d of %d bytes is %+v (%v), want %v unreadable in at most %d bytes", pages, len(text), page, err, want, limit)
			}
			held, next = held+len(page.Holders), page.Next
		}
		if held != 20 || pages < 2 {
			t.Errorf("%d pages list %d holders, want 20 on more than one page", pages, held)
		}
	})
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
		{"none, while the copy of the leases is not whole", side(listener, listener), "Held.All", nil, true, false},
		{"one moves to the service while the copy of the leases is not whole", leaves(listener), "Held.All", nil, false, true},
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
