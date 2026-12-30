package people_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/natslevel"
)

const nightlyJob = "example-org/example-repo/nightly.yaml@refs/heads/main"

func lossBody(t *testing.T, state accesswire.ProjectState, limited, held []string) []byte {
	t.Helper()
	body, err := accesswire.Encode(accesswire.List{Projects: []accesswire.Project{
		{Key: "P", State: state, Named: []string{"example-fleet", nightlyJob, "kept@example.com"}},
		{Key: "Q", State: accesswire.Public},
	}, Limited: limited, OnHold: held})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func cutLabel(kind, id string) string { return "label:" + kind + ":" + id }

func isPersonCutLabel(label string) bool { return strings.HasPrefix(label, "label:person:") }

func authorityReader(a applying, reads *int) people.AuthorityReader {
	return func(ctx context.Context, tx pgx.Tx) (people.Authorities, error) {
		*reads++
		held, err := (sessionlist.Store{Schema: a.store.Schema}).ReadHeld(ctx, tx)
		if err != nil {
			return people.Authorities{}, err
		}
		var out people.Authorities
		for _, row := range held {
			out.Held = append(out.Held, people.Authority{Session: row.Session, ID: row.ID, Subject: row.List.Subject()})
		}
		out.Legacy = []people.Path{{Session: "old-path", ID: "known-legacy"}}
		return out, nil
	}
}

func holdAuthority(t *testing.T, a applying, session, identity string, projects []string, member rights.Member) string {
	t.Helper()
	id, differs, err := (sessionlist.Store{Pool: a.store.Pool, Schema: a.store.Schema}).Hold(t.Context(), session,
		sessionlist.List{Access: rights.ScopeNamed, Identity: identity, Projects: projects, Member: member}, time.Hour)
	if err != nil || id == "" || differs != nil {
		t.Fatalf("hold %s: %q, %q, %v", session, id, differs, err)
	}
	return id
}

func TestLossResolutionUsesAdmittedAuthority(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	apply(t, a, 10, lossBody(t, accesswire.Public, nil, nil))
	lists := map[string]string{}
	for _, row := range []struct {
		session, identity string
		projects          []string
		member            rights.Member
	}{
		{"lost", "person:lost@example.com", []string{"P", "Q"}, rights.MemberFull},
		{"q-only", "person:lost@example.com", []string{"Q"}, rights.MemberFull},
		{"kept", "person:kept@example.com", []string{"P"}, rights.MemberFull},
		{"job", "service:unnamed-job", []string{"P"}, rights.MemberUnknown},
		{"named-job", "service:" + nightlyJob, []string{"P"}, rights.MemberUnknown},
		{"named-machine", "service:example-fleet", []string{"P"}, rights.MemberUnknown},
		{"machine-under-a-name", "service:example-fleet", []string{"Q"}, rights.MemberUnknown},
		{"old-path", "person:lost@example.com", []string{"P"}, rights.MemberFull},
		{"limited", "person:limited@example.com", []string{"Q"}, rights.MemberFull},
		{"limited-unknown", "person:limited@example.com", []string{"Q"}, rights.MemberUnknown},
		{"already-limited", "person:limited@example.com", []string{"Q"}, rights.MemberLimited},
		{"machine", "person:held@example.com", nil, rights.MemberFull},
	} {
		lists[row.session] = holdAuthority(t, a, row.session, row.identity, row.projects, row.member)
	}
	for i := range 1000 {
		session := fmt.Sprintf("many-%04d", i)
		lists[session] = holdAuthority(t, a, session, "person:lost@example.com", []string{"P"}, rights.MemberFull)
	}
	loss := apply(t, a, 11, lossBody(t, accesswire.Private, []string{"limited@example.com"}, []string{"held@example.com"}))
	open, err := (ends.Store{Pool: a.store.Pool, Schema: a.store.Schema}).Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	open = slices.DeleteFunc(open, func(row ends.Row) bool { return !slices.Contains(loss.Cuts, row.Number) })
	open = append(open, ends.Row{Number: -1, Kind: "credential", Record: "P"}, ends.Row{Number: -2, Kind: "dispatch-later", Record: "P"})
	reads := 0
	resolved, err := a.store.Resolve(t.Context(), open, &people.Access{Keys: a.keys}, authorityReader(a, &reads), cutLabel, isPersonCutLabel)
	if err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Fatalf("resolution read authority %d times, want one snapshot for every session", reads)
	}
	byKind := map[string]people.Resolved{}
	for _, row := range resolved.Rows {
		byKind[row.Row.Kind] = row
	}
	for _, unknown := range []string{"credential", "dispatch-later"} {
		if row, resolved := byKind[unknown]; resolved {
			t.Errorf("unknown-kind: a row of the kind %s is resolved, and cuts a connection without labels: %t", unknown, row.Holds("session/lost", nil))
		}
	}
	list := func(id string) string { return cutLabel("list", id) }
	hold := func(person string) string { return cutLabel("hold", person+"@example.com") }
	for _, row := range []struct {
		name, kind, session string
		labels              []string
		want                bool
	}{
		{"P-lost", people.KindProject, "lost", []string{list(lists["lost"])}, true},
		{"Q-kept", people.KindProject, "q-only", []string{list(lists["q-only"])}, false},
		{"other-person-P-kept", people.KindProject, "kept", []string{list(lists["kept"])}, false},
		{"kept-beside-its-login-level", people.KindProject, "kept", []string{natslevel.Tag(natslevel.Newest()), list(lists["kept"])}, false},
		{"unnamed-job", people.KindProject, "job", []string{list(lists["job"])}, true},
		{"named-job", people.KindProject, "named-job", []string{list(lists["named-job"])}, false},
		{"machines-own-service-that-P-names", people.KindProject, "named-machine", []string{list(lists["named-machine"])}, true},
		{"positive-old-path", people.KindProject, "old-path", []string{list(lists["old-path"]), cutLabel("path", "known-legacy")}, false},
		{"unknown-path", people.KindProject, "old-path", []string{list(lists["old-path"]), cutLabel("path", "unknown-path")}, true},
		{"old-program-on-native", people.KindProject, "old-program", []string{list(people.NoList), cutLabel("path", "native-path"), cutLabel("person", "lost@example.com")}, false},
		{"native-without-a-word-of-its-list", people.KindProject, "old-program", []string{cutLabel("path", "native-path"), cutLabel("person", "lost@example.com")}, true},
		{"missing-list", people.KindProject, "missing", nil, true},
		{"superseded-list", people.KindProject, "q-only", []string{list("older-list")}, true},
		{"unknown-list", people.KindProject, "lost", []string{list("unresolved")}, true},
		{"unknown-list-under-the-name-of-P", people.KindProject, "lost", []string{list("unresolved"), hold("kept")}, true},
		{"member-loss", people.KindMember, "limited", []string{list(lists["limited"])}, true},
		{"unknown-member-open-loss", people.KindMember, "limited-unknown", []string{list(lists["limited-unknown"])}, true},
		{"limited-authority-kept", people.KindMember, "already-limited", []string{list(lists["already-limited"]), cutLabel("member", "limited"), cutLabel("person", "limited@example.com")}, false},
		{"other-member-kept", people.KindMember, "kept", []string{list(lists["kept"])}, false},
		{"machine-under-the-name-of-a-limited-person", people.KindMember, "machine-under-a-name", []string{list(lists["machine-under-a-name"]), hold("limited")}, false},
		{"represented-machine-hold", people.KindHold, "machine", []string{list(lists["machine"])}, true},
		{"machine-under-the-name-of-a-held-person", people.KindHold, "machine-under-a-name", []string{list(lists["machine-under-a-name"]), hold("held")}, true},
		{"machine-under-the-name-of-another-person", people.KindHold, "machine-under-a-name", []string{list(lists["machine-under-a-name"]), hold("kept")}, false},
		{"machine-from-before-the-label", people.KindHold, "machine-under-a-name", []string{list(lists["machine-under-a-name"])}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			resolved, ok := byKind[row.kind]
			if !ok || resolved.Holds == nil {
				t.Fatalf("%s: no semantic matcher for %s", row.name, row.kind)
			}
			if got := resolved.Holds("session/"+row.session, row.labels); got != row.want {
				t.Fatalf("%s: matched %t, want %t", row.name, got, row.want)
			}
		})
	}
	project, ok := byKind[people.KindProject]
	if !ok || project.Holds == nil {
		t.Fatal("P-lost: no project matcher")
	}
	for i := range 1000 {
		session := fmt.Sprintf("many-%04d", i)
		if !project.Holds("session/"+session, []string{cutLabel("list", lists[session])}) {
			t.Fatalf("thousand-sessions: session %d was not matched", i)
		}
	}
}

func TestUnknownListUsesPresentNamedAuthority(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	body := lossBody(t, accesswire.Public, nil, nil)
	apply(t, a, 10, body)
	lostList := accesswire.List{Projects: []accesswire.Project{{Key: "P", State: accesswire.Private}, {Key: "Q", State: accesswire.Public}}}
	lostBody, err := accesswire.Encode(lostList)
	if err != nil {
		t.Fatal(err)
	}
	loss := apply(t, a, 11, lostBody)
	apply(t, a, 12, lossBody(t, accesswire.Private, nil, nil))
	resolved := resolveCuts(t, a, loss.Cuts)
	if len(resolved.Rows) != 1 {
		t.Fatalf("project loss resolved %d rows, want one", len(resolved.Rows))
	}
	for _, row := range []struct {
		name, person string
		want         bool
	}{
		{"regained-named-P", "kept@example.com", false},
		{"other-person-without-P", "lost@example.com", true},
		{"no-person-label", "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			labels := []string{cutLabel("list", "old-id")}
			if row.person != "" {
				labels = append(labels, cutLabel("person", row.person))
			}
			if got := resolved.Rows[0].Holds("session/old", labels); got != row.want {
				t.Fatalf("%s: old-id matched %t, want %t", row.name, got, row.want)
			}
		})
	}
}

func TestEachConnectionCarriesItsOwnMemberKind(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	apply(t, a, 10, lossBody(t, accesswire.Public, nil, nil))
	id := holdAuthority(t, a, "session", "person:limited@example.com", []string{"Q"}, rights.MemberFull)
	lost := apply(t, a, 11, lossBody(t, accesswire.Public, []string{"limited@example.com"}, nil))
	resolved := resolveCuts(t, a, lost.Cuts)
	var member people.Resolved
	for _, row := range resolved.Rows {
		if row.Row.Kind == people.KindMember {
			member = row
		}
	}
	if member.Holds == nil {
		t.Fatal("no membership-loss predicate")
	}
	for _, row := range []struct {
		name   string
		member rights.Member
		want   bool
	}{
		{"old-full-connection", rights.MemberFull, true},
		{"renewed-limited-same-session", rights.MemberLimited, false},
		{"unlabelled-kind-counts-as-full", rights.MemberUnknown, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			labels := []string{cutLabel("person", "limited@example.com"), cutLabel("list", id)}
			if row.member != rights.MemberUnknown {
				labels = append(labels, cutLabel("member", string(row.member)))
			}
			if got := member.Holds("session/session", labels); got != row.want {
				t.Fatalf("connection-member-kind: matched %t, want %t", got, row.want)
			}
		})
	}
	t.Run("kind-overrides-a-limited-held-row", func(t *testing.T) {
		again, differs, err := (sessionlist.Store{Pool: a.store.Pool, Schema: a.store.Schema}).Hold(t.Context(), "session",
			sessionlist.List{Access: rights.ScopeNamed, Identity: "person:limited@example.com", Projects: []string{"Q"}, Member: rights.MemberLimited}, time.Hour)
		if err != nil || differs != nil || again == id {
			t.Fatalf("renew held membership: %q, %q, %v", again, differs, err)
		}
		resolved := resolveCuts(t, a, lost.Cuts)
		for _, row := range resolved.Rows {
			if row.Row.Kind == people.KindMember && !row.Holds("session/session", []string{cutLabel("person", "limited@example.com"), cutLabel("list", again), cutLabel("member", "full")}) {
				t.Fatal("connection-member-kind: the held row hid a full connection")
			}
		}
	})
}

func predicateOf(t *testing.T, resolved people.Resolution, kind string) func(string, []string) bool {
	t.Helper()
	for _, row := range resolved.Rows {
		if row.Row.Kind == kind {
			return row.Holds
		}
	}
	t.Fatalf("no row of the kind %s is resolved", kind)
	return nil
}

func TestTheNextLookJudgesTheSameConnectionAnew(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	apply(t, a, 10, lossBody(t, accesswire.Public, nil, nil))
	hold := apply(t, a, 11, lossBody(t, accesswire.Public, nil, []string{"held@example.com"}))
	labels := []string{cutLabel("person", "held@example.com"), cutLabel("list", "unresolved")}
	if held := predicateOf(t, resolveCuts(t, a, hold.Cuts), people.KindHold); !held("session/held", labels) {
		t.Fatal("the hold does not reach the connection of the held person")
	}
	apply(t, a, 12, lossBody(t, accesswire.Public, nil, nil))
	if lifted := predicateOf(t, resolveCuts(t, a, hold.Cuts), people.KindHold); lifted("session/held", labels) {
		t.Fatal("the hold still reaches the connection after it is lifted")
	}
}

func TestTheListsOfSeveralServersAreJudgedAtTheSameTime(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	apply(t, a, 10, lossBody(t, accesswire.Public, nil, nil))
	hold := apply(t, a, 11, lossBody(t, accesswire.Public, nil, []string{"held@example.com"}))
	held := predicateOf(t, resolveCuts(t, a, hold.Cuts), people.KindHold)
	var servers sync.WaitGroup
	for server := range 3 {
		servers.Go(func() {
			for i := range 1000 {
				person, want := "other@example.com", false
				if (i+server)%2 == 0 {
					person, want = "held@example.com", true
				}
				labels := []string{cutLabel("person", person), cutLabel("list", "unresolved")}
				for range 2 {
					if got := held(fmt.Sprintf("session/s%d", i), labels); got != want {
						t.Errorf("server %d, connection %d of %s: matched %t, want %t", server, i, person, got, want)
					}
				}
			}
		})
	}
	servers.Wait()
}

func TestUnknownListUsesCurrentMemberAndProjectRights(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	apply(t, a, 10, lossBody(t, accesswire.Public, nil, nil))
	loss := apply(t, a, 11, lossBody(t, accesswire.Private, nil, nil))
	apply(t, a, 12, lossBody(t, accesswire.Public, []string{"limited@example.com"}, []string{"held@example.com"}))
	project := resolveCuts(t, a, loss.Cuts).Rows[0]
	for _, row := range []struct {
		name, person string
		member       rights.Member
		want         bool
	}{
		{"full-keeps-public", "other@example.com", rights.MemberFull, false},
		{"old-kind-keeps-public", "other@example.com", rights.MemberUnknown, false},
		{"limited-unnamed-loses-public", "other@example.com", rights.MemberLimited, true},
		{"limited-named-keeps-public", "kept@example.com", rights.MemberLimited, false},
		{"current-limit-removes-public", "limited@example.com", rights.MemberFull, true},
		{"current-hold-removes-public", "held@example.com", rights.MemberFull, true},
		{"no-person-is-conservative", "", rights.MemberUnknown, true},
		{"member-without-person-proves-nothing", "", rights.MemberFull, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			labels := []string{cutLabel("list", "missing")}
			if row.person != "" {
				labels = append(labels, cutLabel("person", row.person))
			}
			if row.member != rights.MemberUnknown {
				labels = append(labels, cutLabel("member", string(row.member)))
			}
			if got := project.Holds("session/unknown", labels); got != row.want {
				t.Fatalf("unknown-current-right: matched %t, want %t", got, row.want)
			}
		})
	}
}
