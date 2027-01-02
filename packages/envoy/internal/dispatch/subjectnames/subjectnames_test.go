package subjectnames_test

import (
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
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
		var session, stored, claim *string
		if err := database.Pool.QueryRow(t.Context(),
			`select `+subjectnames.AgentSessionSQL("$1::text")+`, subject_session($1::text), `+subjectnames.RoleClaimSQL("$1::text"), name.Subject,
		).Scan(&session, &stored, &claim); err != nil {
			t.Fatalf("read %q in SQL: %v", name.Subject, err)
		}
		requireNamed(t, "AgentSessionSQL", name.Subject, session, name.Session)
		requireNamed(t, "the function subject_session", name.Subject, stored, name.Session)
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

func TestRoleTopicNamesTheRolesOwnProject(t *testing.T) {
	t.Parallel()
	route := regexp.MustCompile(model.RoleRoutePattern)
	for _, row := range []struct {
		role, topic string
		routable    bool
	}{
		{"legion-test-x-planner", "notifications.role.TEST.legion-test-x-planner", true},
		{"legion-tt-controller", "notifications.role.TT.legion-tt-controller", true},
		{"lead-reviewer", "notifications.role._.lead-reviewer", true},
		{"-reviewer", "notifications.role._.-reviewer", true},
		{"legion-planner", "notifications.role._.legion-planner", true},
		{"legion-abcdefghijk-x", "notifications.role._.legion-abcdefghijk-x", true},
		{"PRIV.lead-reviewer", "notifications.role.PRIV.lead-reviewer", false},
		{"OTHER.legion-test-x-planner", "notifications.role.OTHER.legion-test-x-planner", false},
	} {
		topic := subjectnames.RoleTopic(row.role)
		if topic != row.topic {
			t.Errorf("RoleTopic(%q) = %q, want %q", row.role, topic, row.topic)
		}
		if routable := route.MatchString("role:" + row.role); routable != row.routable {
			t.Errorf("a route can name role %q: %t, want %t", row.role, routable, row.routable)
		}
		if !row.routable {
			continue
		}
		old := contracts.RoleTopicPrefix + row.role
		if got := subjectnames.OldForm(topic); got != old {
			t.Errorf("OldForm(%q) = %q, want %q", topic, got, old)
		}
		if forms := contracts.TopicForms(old); !slices.Contains(forms, topic) {
			t.Errorf("the forms of %q are %q, want %q among them", old, forms, topic)
		}
	}
	if got, want := subjectnames.OldForm(subjectnames.RoleTopic("PRIV.lead-reviewer")), "notifications.role.PRIV.lead-reviewer"; got != want {
		t.Errorf("the old form of a free-form role's topic under a project is %q, want %q", got, want)
	}
}
