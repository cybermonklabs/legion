package rights_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

const (
	ana   = "ana@example.com"
	kim   = "kim@example.com"
	linus = "linus@example.com"
	max   = "max@example.com"
	guest = "guest@example.net"
	job   = "example-org/example-repo/nightly"
)

func sourceList() accesswire.List {
	return accesswire.List{
		Projects: []accesswire.Project{
			{Key: "KITE", State: accesswire.Private, Named: []string{ana, guest, job, kim}},
			{Key: "LARK", State: accesswire.Public, Named: []string{job, kim}},
			{Key: "MOTH", State: accesswire.Public},
			{Key: "WREN", State: accesswire.Preparing, Named: []string{ana, linus}},
		},
		Limited: []string{kim},
		OnHold:  []string{linus},
	}
}

func changed(change func(*accesswire.List)) rights.View {
	list := sourceList()
	change(&list)
	return rights.New(list)
}

func colleague(name string, member rights.Member, granted ...string) rights.Subject {
	return rights.Subject{Person: name, Scope: rights.ScopePerson, Member: member, Granted: granted}
}

func requireNoLoss(t *testing.T, loss rights.Loss, when string) {
	t.Helper()
	if loss.Any() || loss.Hold || loss.Membership || len(loss.Projects) != 0 {
		t.Errorf("%s: loss %+v, want none", when, loss)
	}
}

func TestEffectiveRightsMatchTheSourceRule(t *testing.T) {
	t.Parallel()
	list := sourceList()
	view := rights.New(list)
	for _, who := range []string{ana, kim, linus, max, "ANA@EXAMPLE.COM", "Kim@example.com", "Linus@Example.com"} {
		for _, project := range []string{"KITE", "LARK", "MOTH", "WREN", "NONE", "kite"} {
			got := view.Check(colleague(who, rights.MemberUnknown, project)) == nil
			if want := list.Sees(who, project); got != want {
				t.Errorf("the colleague %s with %s: admitted %t, and the source's rule says %t", who, project, got, want)
			}
		}
	}
	for _, row := range []struct {
		name    string
		subject rights.Subject
		want    error
	}{
		{"no project", colleague(max, rights.MemberFull), nil},
		{"one of two projects is not theirs", colleague(ana, rights.MemberFull, "KITE", "NONE"), rights.ErrRenew},
		{"a limited person whose token says full", colleague(kim, rights.MemberFull, "KITE", "LARK"), nil},
		{"a limited person whose token says full, in an open project without them", colleague(kim, rights.MemberFull, "MOTH"), rights.ErrRenew},
		{"a limited person whose token says limited", colleague(kim, rights.MemberLimited, "KITE", "LARK"), nil},
		{"a full person whose token still says limited", colleague(ana, rights.MemberLimited, "KITE"), nil},
		{"on hold without a project", colleague(linus, rights.MemberFull), rights.ErrHeld},
		{"an outsider in an open project", rights.Subject{Person: guest, Member: rights.MemberLimited, Scope: rights.ScopePerson, Granted: []string{"MOTH"}}, rights.ErrRenew},
		{"an outsider in a project that names them", rights.Subject{Person: guest, Member: rights.MemberLimited, Scope: rights.ScopePerson, Granted: []string{"KITE"}}, nil},
		{"a verified full member without projects", rights.Subject{Person: guest, Scope: rights.ScopePerson, Member: rights.MemberFull}, nil},
		{"the person behind a machine", rights.Subject{Person: ana, Service: "example-box", Member: rights.MemberFull, Scope: rights.ScopeNamed, Granted: []string{"KITE"}}, nil},
		{"the person behind a machine is on hold", rights.Subject{Person: linus, Service: "example-box", Member: rights.MemberFull, Scope: rights.ScopeNamed}, rights.ErrHeld},
		{"a job in an open project", rights.Subject{Service: "another-job", Scope: rights.ScopeNamed, Granted: []string{"MOTH"}}, nil},
		{"a job in a private project that does not name it", rights.Subject{Service: "another-job", Scope: rights.ScopePublic, Granted: []string{"KITE"}}, rights.ErrRenew},
		{"a job in a private project that names it", rights.Subject{Service: job, Scope: rights.ScopePublic, Granted: []string{"KITE"}}, nil},
		{"a shared machine in an open project", rights.Subject{Service: job, SharedMachine: true, Scope: rights.ScopeNamed, Granted: []string{"LARK"}}, nil},
		{"a shared machine in a private project that names it", rights.Subject{Service: job, SharedMachine: true, Scope: rights.ScopeNamed, Granted: []string{"KITE"}}, rights.ErrRenew},
		{"a shared machine in a private project of the person who uses it", rights.Subject{Person: ana, Member: rights.MemberFull, SharedMachine: true, Scope: rights.ScopeNamed, Granted: []string{"KITE"}}, rights.ErrRenew},
		{"a shared machine whose person is on hold", rights.Subject{Person: linus, Member: rights.MemberFull, SharedMachine: true, Scope: rights.ScopeNamed}, rights.ErrHeld},
		{"a machine under the name of a held person", rights.Subject{Service: "example-box", HoldPerson: "Linus@Example.com", SharedMachine: true, Scope: rights.ScopePerson}, rights.ErrHeld},
		{"a machine under the name of a person in a private project", rights.Subject{Service: "example-box", HoldPerson: ana, Scope: rights.ScopeNamed, Granted: []string{"KITE"}}, rights.ErrRenew},
		{"a machine under the name of a limited person, in an open project", rights.Subject{Service: "example-box", HoldPerson: kim, Scope: rights.ScopeNamed, Granted: []string{"MOTH"}}, nil},
		{"nobody but the person of the name", rights.Subject{HoldPerson: ana, Scope: rights.ScopePerson}, rights.ErrScope},
		{"a Dispatch sign-in", rights.Subject{Person: ana, Member: rights.MemberFull, Scope: rights.ScopeConsented, Granted: []string{"KITE"}}, nil},
		{"a token that only reads", rights.Subject{Person: ana, Member: rights.MemberFull, Scope: "read-person", Granted: []string{"KITE"}}, rights.ErrScope},
		{"a token that only writes results", rights.Subject{Person: ana, Member: rights.MemberFull, Scope: "results", Granted: []string{"KITE"}}, rights.ErrScope},
		{"an approval-only token", rights.Subject{Person: ana, Member: rights.MemberFull, Scope: rights.ScopePerson, ApproveOnly: true, Granted: []string{"KITE"}}, rights.ErrScope},
		{"a read-only token with its base scope", rights.Subject{Person: ana, Member: rights.MemberFull, Scope: rights.ScopePerson, ReadOnly: true, Granted: []string{"KITE"}}, rights.ErrScope},
		{"an unknown membership word", colleague(ana, "future", "KITE"), rights.ErrScope},
		{"no scope", rights.Subject{Person: ana, Member: rights.MemberFull, Granted: []string{"KITE"}}, rights.ErrScope},
		{"nobody", rights.Subject{Scope: rights.ScopePerson}, rights.ErrScope},
		{"a personless platform session", rights.Subject{Service: "example-platform", Scope: rights.ScopePerson}, nil},
		{"a non-job personless session cannot name projects", rights.Subject{Service: "example-platform", Scope: rights.ScopePerson, Granted: []string{"LARK"}}, rights.ErrScope},
	} {
		if err := view.Check(row.subject); !errors.Is(err, row.want) {
			t.Errorf("%s: %v, want %v", row.name, err, row.want)
		}
	}
	if err := (rights.View{}).Check(colleague(max, rights.MemberFull)); !errors.Is(err, rights.ErrNoList) {
		t.Errorf("with no list: %v, want %v", err, rights.ErrNoList)
	}

	lifted := changed(func(list *accesswire.List) { list.OnHold = nil })
	if err := lifted.Check(colleague(linus, rights.MemberFull, "WREN")); err != nil {
		t.Errorf("after the hold: %v", err)
	}
	for name, held := range map[string]rights.Subject{
		"a person":                           colleague(linus, rights.MemberFull, "WREN"),
		"a machine under their session name": {Service: "example-box", HoldPerson: linus, SharedMachine: true, Scope: rights.ScopePerson},
	} {
		if loss := view.Losses(held); !loss.Hold || loss.Membership || len(loss.Projects) != 0 {
			t.Errorf("a hold of %s: loss %+v, want the hold alone", name, loss)
		}
		requireNoLoss(t, lifted.Losses(held), "the end of the hold of "+name)
	}

	preparing := changed(func(list *accesswire.List) { list.Projects[1].State = accesswire.Preparing })
	for _, row := range []struct {
		name    string
		subject rights.Subject
		want    []string
	}{
		{"a job that holds the project", rights.Subject{Service: "another-job", Scope: rights.ScopeNamed, Granted: []string{"LARK"}}, []string{"LARK"}},
		{"a job that the project names", rights.Subject{Service: job, Scope: rights.ScopeNamed, Granted: []string{"LARK"}}, nil},
		{"a shared machine that holds the project", rights.Subject{Service: job, SharedMachine: true, Scope: rights.ScopeNamed, Granted: []string{"LARK"}}, []string{"LARK"}},
		{"a person who holds it and another", colleague(ana, rights.MemberFull, "LARK", "KITE", "LARK"), []string{"LARK"}},
		{"a person whom the project names", colleague(kim, rights.MemberLimited, "LARK"), nil},
		{"a person who does not hold it", colleague(max, rights.MemberFull, "MOTH"), nil},
		{"a job for every open project that does not hold it", rights.Subject{Service: "another-job", Scope: rights.ScopePublic}, nil},
		{"a machine under the name of a person whom the project names", rights.Subject{Service: "example-box", HoldPerson: kim, Scope: rights.ScopeNamed, Granted: []string{"LARK"}}, []string{"LARK"}},
	} {
		requireNoLoss(t, view.Losses(row.subject), "before LARK turns private, "+row.name)
		loss := preparing.Losses(row.subject)
		if !slices.Equal(loss.Projects, row.want) || loss.Hold || loss.Membership || loss.Any() != (row.want != nil) {
			t.Errorf("LARK turns private, %s: loss %+v, want the projects %v", row.name, loss, row.want)
		}
		if err := preparing.Check(row.subject); (err != nil) != (row.want != nil) {
			t.Errorf("LARK turns private, %s signs in again: %v", row.name, err)
		}
	}

	requested := colleague(ana, rights.MemberFull, "LARK", "KITE")
	requested.Omitted = []string{"NONE", "KITE"}
	if got := requested.Requested(); !slices.Equal(got, []string{"KITE", "LARK", "NONE"}) {
		t.Errorf("requested %v, want KITE, LARK and NONE", got)
	}
	if err := view.Check(requested); err != nil {
		t.Errorf("a project that the token leaves out decided the sign-in: %v", err)
	}
	gone := changed(func(list *accesswire.List) { list.Projects[3].Named = nil })
	leftOut := colleague(ana, rights.MemberFull, "KITE")
	leftOut.Omitted = []string{"WREN"}
	requireNoLoss(t, gone.Losses(leftOut), "a project that the token leaves out is lost")
}

func TestRecreatedKeyUsesCurrentVisibility(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 11, 16, 1, 57, 36, 0, time.UTC)
	made := func(at time.Time, named ...string) rights.View {
		return changed(func(list *accesswire.List) {
			list.Projects[0].CreatedAt = at
			list.Projects[0].Named = named
		})
	}
	again := made(first.AddDate(0, 1, 0), ana)
	kept, lost := colleague(ana, rights.MemberFull, "KITE"), colleague(max, rights.MemberFull, "KITE")

	if err := again.Check(kept); err != nil {
		t.Errorf("the key names a new project that still names the person: %v", err)
	}
	requireNoLoss(t, made(first, ana, max).Losses(lost), "the key names the first project, with the person")
	requireNoLoss(t, again.Losses(kept), "the key names a new project that still names the person")

	if err := again.Check(lost); !errors.Is(err, rights.ErrRenew) {
		t.Errorf("the key names a new project without the person: %v, want %v", err, rights.ErrRenew)
	}
	if loss := again.Losses(lost); !slices.Equal(loss.Projects, []string{"KITE"}) || loss.Hold || loss.Membership {
		t.Errorf("the key names a new project without the person: loss %+v, want KITE", loss)
	}

	open := changed(func(list *accesswire.List) {
		list.Projects[0].CreatedAt, list.Projects[0].State = first.AddDate(0, 1, 0), accesswire.Public
	})
	requireNoLoss(t, open.Losses(lost), "the key names a new project that is open")
	restored := made(first, ana)
	if err := restored.Check(lost); !errors.Is(err, rights.ErrRenew) {
		t.Errorf("a restore brings the old private project back: %v, want %v", err, rights.ErrRenew)
	}
	if loss := restored.Losses(lost); !slices.Equal(loss.Projects, []string{"KITE"}) {
		t.Errorf("a restore brings the old private project back: loss %+v, want KITE", loss)
	}
}

func TestMissingMemberDoesNotInventALoss(t *testing.T) {
	t.Parallel()
	before := rights.New(sourceList())
	after := changed(func(list *accesswire.List) { list.Limited = append(list.Limited, ana) })
	for _, row := range []struct {
		name   string
		list   rights.View
		member rights.Member
		want   bool
	}{
		{"full, and the list limits the person", after, rights.MemberFull, true},
		{"full, and the list does not", before, rights.MemberFull, false},
		{"unknown, and the list limits the person", after, rights.MemberUnknown, true},
		{"unknown, and the list does not", before, rights.MemberUnknown, false},
		{"limited, and so does the list", after, rights.MemberLimited, false},
		{"limited, and the list does not", before, rights.MemberLimited, false},
	} {
		loss := row.list.Losses(colleague(ana, row.member, "KITE"))
		if loss.Membership != row.want || loss.Any() != row.want || loss.Hold || len(loss.Projects) != 0 {
			t.Errorf("the token says %s: loss %+v, want the membership %t and nothing else", row.name, loss, row.want)
		}
	}
	if err := after.Check(colleague(ana, rights.MemberUnknown, "KITE")); err != nil {
		t.Errorf("an old token of a limited person, with a project that names them: %v", err)
	}
	if err := after.Check(colleague(ana, rights.MemberUnknown, "MOTH")); !errors.Is(err, rights.ErrRenew) {
		t.Errorf("an old token of a limited person, with an open project: %v, want %v", err, rights.ErrRenew)
	}
	if loss := after.Losses(colleague(ana, rights.MemberUnknown, "MOTH")); !slices.Equal(loss.Projects, []string{"MOTH"}) || !loss.Membership {
		t.Errorf("an old login with an open project whose person becomes limited: loss %+v, want MOTH and membership", loss)
	}
	if err := after.Check(colleague(ana, rights.MemberLimited, "KITE")); err != nil {
		t.Errorf("a replacement token after the kind changes is refused: %v", err)
	}
	requireNoLoss(t, rights.View{}.Losses(colleague(ana, rights.MemberFull, "KITE")), "no list can be read")
}

func TestAlreadyAdmittedAuthorityStillLosesWithUnknownWords(t *testing.T) {
	t.Parallel()
	held := changed(func(list *accesswire.List) { list.OnHold = append(list.OnHold, ana) })
	private := changed(func(list *accesswire.List) { list.Projects[1].State = accesswire.Preparing })
	for _, row := range []struct {
		name    string
		subject rights.Subject
	}{
		{"future scope", rights.Subject{Person: ana, Scope: "future", Member: rights.MemberFull, Granted: []string{"LARK"}}},
		{"future membership", colleague(ana, "future", "LARK")},
		{"old metadata", rights.Subject{Person: ana, Granted: []string{"LARK"}}},
	} {
		if loss := held.Losses(row.subject); !loss.Hold {
			t.Errorf("%s hid a new hold: %+v", row.name, loss)
		}
		if loss := private.Losses(row.subject); !slices.Equal(loss.Projects, []string{"LARK"}) {
			t.Errorf("%s hid a project loss: %+v", row.name, loss)
		}
	}
}

func TestVerifiedMemberIsTheOnlyColleagueEvidence(t *testing.T) {
	t.Parallel()
	view := rights.New(sourceList())
	for _, row := range []struct {
		name      string
		member    rights.Member
		project   string
		admitted  bool
		dependent bool
	}{
		{"full-public", rights.MemberFull, "MOTH", true, false},
		{"limited-public-unnamed", rights.MemberLimited, "MOTH", false, true},
		{"limited-private-named", rights.MemberLimited, "KITE", true, true},
		{"old-public", rights.MemberUnknown, "MOTH", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			subject := rights.Subject{Person: ana, Member: row.member, Scope: rights.ScopePerson, Granted: []string{row.project}}
			if err := view.Check(subject); (err == nil) != row.admitted {
				t.Errorf("member %q with %s: verdict %v, admitted want %t", row.member, row.project, err, row.admitted)
			}
			if got := view.Dependent(subject); got != row.dependent {
				t.Errorf("member %q with %s: dependent %t, want %t", row.member, row.project, got, row.dependent)
			}
			if loss := view.Losses(subject); loss.Any() == row.admitted {
				t.Errorf("member %q with %s: loss %+v of an authority that is admitted: %t", row.member, row.project, loss, row.admitted)
			}
		})
	}
	machine := rights.Subject{Service: "example-box", HoldPerson: kim, Scope: rights.ScopeNamed, Granted: []string{"MOTH"}}
	if view.Dependent(machine) {
		t.Error("a machine in an open project ends with the contact for the limits of the person whose session name it has")
	}
}
