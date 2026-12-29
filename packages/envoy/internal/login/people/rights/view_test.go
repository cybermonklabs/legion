package rights_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func sourceList() accesswire.List {
	return accesswire.List{
		Projects: []accesswire.Project{
			{Key: "OPEN", State: accesswire.Public, Named: []string{"limited@example.com", "named-job"}},
			{Key: "PRIVATE", State: accesswire.Private, Named: []string{"colleague@example.com", "limited@example.com", "named-job", "outside@example.net"}},
			{Key: "PREPARING", State: accesswire.Preparing, Named: []string{"colleague@example.com", "named-job"}},
			{Key: "OTHER", State: accesswire.Public},
		},
		Limited: []string{"limited@example.com"},
		OnHold: []string{"held@example.com"},
	}
}

func person(name string, member rights.Member, projects ...string) rights.Subject {
	return rights.Subject{Session: "session-one", Person: name, Colleague: true, Scope: rights.ScopePerson, Granted: projects, Member: member}
}

func TestEffectiveRightsMatchTheSourceRule(t *testing.T) {
	t.Parallel()
	list := sourceList()
	view := rights.New(list)
	for _, who := range []string{"colleague@example.com", "limited@example.com", "held@example.com", "unlisted@example.com", "COLLEAGUE@EXAMPLE.COM"} {
		for _, project := range []string{"OPEN", "PRIVATE", "PREPARING", "OTHER", "MISSING", "private"} {
			subject := person(who, rights.MemberUnknown, project)
			if got, want := view.Check(subject) == nil, list.Sees(who, project); got != want {
				t.Errorf("verified colleague %s, project %s: allowed %t, source rule %t", who, project, got, want)
			}
		}
	}
	for _, row := range []struct {
		name    string
		subject rights.Subject
		want    error
	}{
		{"retained private key", person("colleague@example.com", rights.MemberFull, "PRIVATE"), nil},
		{"old full word", person("limited@example.com", rights.MemberFull, "PRIVATE"), rights.ErrRenew},
		{"limited word stays narrow after membership expands", person("colleague@example.com", rights.MemberLimited, "PRIVATE"), nil},
		{"held person", person("HELD@EXAMPLE.COM", rights.MemberUnknown, "OPEN"), rights.ErrHeld},
		{"outside address does not prove colleague", rights.Subject{Session: "s", Person: "outside@example.net", Member: rights.MemberFull, Scope: rights.ScopePerson, Granted: []string{"OTHER"}}, rights.ErrRenew},
		{"explicitly named outsider", rights.Subject{Session: "s", Person: "outside@example.net", Scope: rights.ScopePerson, Granted: []string{"PRIVATE"}}, nil},
		{"person behind a machine", rights.Subject{Session: "s", Person: "colleague@example.com", Identity: "machine", Colleague: true, Scope: rights.ScopeNamed, Granted: []string{"PRIVATE"}}, nil},
		{"held person behind a machine", rights.Subject{Session: "s", Person: "held@example.com", Identity: "machine", Colleague: true, Scope: rights.ScopeNamed, Granted: []string{"OPEN"}}, rights.ErrHeld},
		{"unnamed job cannot claim private", rights.Subject{Session: "s", Identity: "other-job", Scope: rights.ScopeNamed, Granted: []string{"PRIVATE"}}, rights.ErrRenew},
		{"named job keeps private", rights.Subject{Session: "s", Identity: "named-job", Scope: rights.ScopePublic, Granted: []string{"PRIVATE"}}, nil},
		{"shared machine gets no private even when named", rights.Subject{Session: "s", Identity: "named-job", SharedMachine: true, Scope: rights.ScopeNamed, Granted: []string{"PRIVATE"}}, rights.ErrRenew},
		{"shared machine keeps public", rights.Subject{Session: "s", Identity: "machine", SharedMachine: true, Scope: rights.ScopeNamed, Granted: []string{"OPEN"}}, nil},
		{"read-only stays refused", rights.Subject{Session: "s", Person: "colleague@example.com", Colleague: true, Scope: rights.ScopePerson, ReadOnly: true}, rights.ErrScope},
		{"approval-only stays refused", rights.Subject{Session: "s", Person: "colleague@example.com", Colleague: true, Scope: rights.ScopePerson, ApproveOnly: true}, rights.ErrScope},
		{"results scope stays refused", rights.Subject{Session: "s", Person: "colleague@example.com", Colleague: true, Scope: "results", Granted: []string{"PRIVATE"}}, rights.ErrScope},
		{"unknown scope stays refused", rights.Subject{Session: "s", Scope: "future"}, rights.ErrScope},
		{"no session stays refused", rights.Subject{Scope: rights.ScopeNamed}, rights.ErrScope},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := view.Check(row.subject); !errors.Is(err, row.want) {
				t.Errorf("Check = %v, want %v", err, row.want)
			}
		})
	}
	if err := (rights.View{}).Check(person("colleague@example.com", rights.MemberUnknown, "OPEN")); !errors.Is(err, rights.ErrUnavailable) {
		t.Errorf("missing source = %v, want unavailable", err)
	}
	lifted := sourceList()
	lifted.OnHold = nil
	if err := rights.New(lifted).Check(person("held@example.com", rights.MemberFull, "OPEN")); err != nil {
		t.Errorf("lifted hold = %v", err)
	}
	t.Run("token restrictions and omissions", func(t *testing.T) {
		before := rights.New(sourceList())
		afterList := sourceList()
		afterList.Projects[1].Named = nil
		after := rights.New(afterList)
		subject := person("colleague@example.com", rights.MemberFull, "OPEN")
		subject.Omitted = []string{"PRIVATE", "OPEN", "PRIVATE"}
		if err := after.Check(subject); err != nil {
			t.Fatalf("omitted authority was treated as retained: %v", err)
		}
		if loss := before.Losses(after, subject); len(loss.Projects) != 0 {
			t.Errorf("unretained private authority caused a loss: %+v", loss)
		}
		if got := subject.RequestedProjects(); !slices.Equal(got, []string{"OPEN", "PRIVATE"}) {
			t.Errorf("requested keys %v, want OPEN PRIVATE", got)
		}
	})
	t.Run("job loses public project on preparation", func(t *testing.T) {
		before := rights.New(sourceList())
		afterList := sourceList()
		afterList.Projects[0].State = accesswire.Preparing
		after := rights.New(afterList)
		for _, row := range []struct {
			identity string
			lost     bool
		}{{"unnamed-job", true}, {"named-job", false}} {
			subject := rights.Subject{Session: "job", Identity: row.identity, Scope: rights.ScopePublic, Granted: []string{"OPEN"}}
			loss := before.Losses(after, subject)
			if got := slices.Contains(loss.Projects, "OPEN"); got != row.lost {
				t.Errorf("%s lost OPEN %t, want %t: %+v", row.identity, got, row.lost, loss)
			}
			if err := after.Check(subject); (err != nil) != row.lost {
				t.Errorf("%s check after preparation = %v", row.identity, err)
			}
		}
	})
	t.Run("token membership remains a restriction", func(t *testing.T) {
		beforeList := sourceList()
		afterList := sourceList()
		afterList.Projects[3].State = accesswire.Preparing
		subject := person("colleague@example.com", rights.MemberLimited, "PRIVATE")
		if loss := rights.New(beforeList).Losses(rights.New(afterList), subject); len(loss.Projects) != 0 {
			t.Errorf("limited token gained implicit OTHER: %+v", loss)
		}
	})
}

func TestRecreatedKeyUsesCurrentVisibility(t *testing.T) {
	t.Parallel()
	old := sourceList()
	old.Projects[1].CreatedAt = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	recreated := sourceList()
	recreated.Projects[1].CreatedAt = time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	before, after := rights.New(old), rights.New(recreated)
	for _, subject := range []rights.Subject{person("colleague@example.com", rights.MemberFull, "PRIVATE"), person("limited@example.com", rights.MemberLimited, "PRIVATE")} {
		if err := before.Check(subject); err != nil {
			t.Fatal(err)
		}
		if err := after.Check(subject); err != nil {
			t.Errorf("recreated visible key refused: %v", err)
		}
		if loss := before.Losses(after, subject); loss.Held || loss.Member || len(loss.Projects) != 0 {
			t.Errorf("creation time invented a loss: %+v", loss)
		}
	}
	lost := sourceList()
	lost.Projects[1].Named = []string{"limited@example.com"}
	lost.Projects[1].CreatedAt = recreated.Projects[1].CreatedAt
	without := rights.New(lost)
	subject := person("colleague@example.com", rights.MemberFull, "PRIVATE")
	if err := without.Check(subject); !errors.Is(err, rights.ErrRenew) {
		t.Errorf("lost recreated key = %v", err)
	}
	if loss := before.Losses(without, subject); !slices.Equal(loss.Projects, []string{"PRIVATE"}) || loss.Held || loss.Member {
		t.Errorf("lost recreated key = %+v, want only PRIVATE", loss)
	}
	later := sourceList()
	later.Projects[1].CreatedAt = recreated.Projects[1].CreatedAt.Add(time.Hour)
	if loss := without.Losses(rights.New(later), subject); loss.Held || loss.Member || len(loss.Projects) != 0 {
		t.Errorf("regain invented another recreation loss: %+v", loss)
	}
	if err := before.Check(person("unlisted@example.com", rights.MemberFull, "PRIVATE")); !errors.Is(err, rights.ErrRenew) {
		t.Errorf("old-private restore opened the project: %v", err)
	}
}

func TestMissingMemberDoesNotInventALoss(t *testing.T) {
	t.Parallel()
	fullList := sourceList()
	limitedList := sourceList()
	limitedList.Limited = append(limitedList.Limited, "colleague@example.com")
	before, after := rights.New(fullList), rights.New(limitedList)
	for _, member := range []rights.Member{rights.MemberUnknown, rights.MemberLimited} {
		subject := person("colleague@example.com", member, "PRIVATE")
		if loss := before.Losses(after, subject); loss.Member {
			t.Errorf("member %q invented full-to-limited: %+v", member, loss)
		}
		if err := after.Check(subject); err != nil {
			t.Errorf("current limited rights refused %q: %v", member, err)
		}
	}
	full := person("colleague@example.com", rights.MemberFull, "PRIVATE")
	if loss := before.Losses(after, full); !loss.Member || len(loss.Projects) != 0 {
		t.Errorf("full-to-limited without private-row change = %+v, want membership loss alone", loss)
	}
	if err := after.Check(full); !errors.Is(err, rights.ErrRenew) {
		t.Errorf("old full token = %v", err)
	}
	heldList := sourceList()
	heldList.OnHold = append(heldList.OnHold, "colleague@example.com")
	if loss := before.Losses(rights.New(heldList), full); !loss.Held {
		t.Errorf("new hold = %+v", loss)
	}
	if loss := after.Losses(before, full); loss.Member {
		t.Errorf("regain invented member loss: %+v", loss)
	}
}
