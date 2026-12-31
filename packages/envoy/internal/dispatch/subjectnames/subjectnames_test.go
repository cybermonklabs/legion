package subjectnames_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// TestEachReaderReadsTheOneTableOfNames holds each Go reader of a recorded name, and each SQL
// expression over the same name as Postgres evaluates it, to the one table. The three per-session
// forms the outbox never sends on name their session to SessionOfSubject alone, and keep their own
// name as their old form, so the order key and the publication id of a copy on one stay its own.
func TestEachReaderReadsTheOneTableOfNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, name := range subjectnamestest.Names() {
		for _, reader := range []struct {
			what string
			read func(string) (string, bool)
			want string
		}{
			{"AgentSession", subjectnames.AgentSession, name.Session},
			{"SessionOfSubject", subjectnames.SessionOfSubject, name.AnyForm},
			{"RoleClaim", subjectnames.RoleClaim, name.Claim},
		} {
			if got, ok := reader.read(name.Subject); got != reader.want || ok != (reader.want != "") {
				t.Errorf("%s(%q) = %q, %t; want %q", reader.what, name.Subject, got, ok, reader.want)
			}
		}
		if got := subjectnames.OldForm(name.Subject); got != name.OldForm {
			t.Errorf("OldForm(%q) = %q, want %q", name.Subject, got, name.OldForm)
		}
		var session, claim *string
		if err := database.Pool.QueryRow(t.Context(),
			`select `+subjectnames.AgentSessionSQL("$1::text")+`, `+subjectnames.RoleClaimSQL("$1::text"), name.Subject,
		).Scan(&session, &claim); err != nil {
			t.Fatalf("read %q in SQL: %v", name.Subject, err)
		}
		requireNamed(t, "AgentSessionSQL", name.Subject, session, name.Session)
		requireNamed(t, "RoleClaimSQL", name.Subject, claim, name.Claim)
	}
}

// TestTheRoleReaderReadsTheSameUnderATurkishCollation holds RoleClaimSQL to the listener's claim key
// where upper('i') is not 'I', as in a database whose locale is Turkish.
func TestTheRoleReaderReadsTheSameUnderATurkishCollation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const subject = "notifications.role.INFRA.legion-infra-x-planner"
	var claim *string
	if err := database.Pool.QueryRow(t.Context(), `select `+subjectnames.RoleClaimSQL(`($1::text collate "tr-x-icu")`), subject).Scan(&claim); err != nil {
		t.Fatal(err)
	}
	requireNamed(t, "RoleClaimSQL", subject, claim, "legion-infra-x-planner")
}

func requireNamed(t *testing.T, reader, subject string, got *string, want string) {
	t.Helper()
	switch {
	case got == nil && want != "":
		t.Errorf("%s of %q is null, want %q", reader, subject, want)
	case got != nil && (want == "" || *got != want):
		t.Errorf("%s of %q is %q, want %q (empty is null)", reader, subject, *got, want)
	}
}

// TestOtherAgentFormsNameTheSessionAlone holds the forms a session's answers are read on to names
// that the one reader gives to that session: ZZ.reader is no session of its own, since its old form
// is reader's under project ZZ, and no copy is on a subject longer than the bus publishes on.
func TestOtherAgentFormsNameTheSessionAlone(t *testing.T) {
	t.Parallel()
	projects := []string{"TEST", "A1"}
	want := []string{
		"notifications.agent._.reader", "notifications.dispatch.agent._.reader",
		"notifications.agent.TEST.reader", "notifications.dispatch.agent.TEST.reader",
		"notifications.agent.A1.reader", "notifications.dispatch.agent.A1.reader",
	}
	if got := subjectnames.OtherAgentForms("reader", projects); !slices.Equal(got, want) {
		t.Errorf("the other forms of reader's copy are %q, want %q", got, want)
	}
	for _, session := range []string{"ZZ.reader", "ses.dotted.id", "", "*", strings.Repeat("s", contracts.SubjectMaxBytes)} {
		if got := subjectnames.OtherAgentForms(session, projects); len(got) != 0 {
			t.Errorf("a session id of %d bytes, %.20q, has the other forms %.80q, want none", len(session), session, got)
		}
	}
}
