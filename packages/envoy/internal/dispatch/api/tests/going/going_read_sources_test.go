//go:build testhooks

package going_test

import (
	"context"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type namesSeenResult struct{ seen, mentioned, lost []string }

func namesSeenOneStatementEach(ctx context.Context, pool *store.Pool, names []string, viewers []model.Viewer) (namesSeenResult, error) {
	issues, projects := going.GoingNamesSplitForTest(names)
	visible, stands := map[string]bool{}, map[string]bool{}
	for _, viewer := range viewers {
		rows, err := pool.Query(ctx, `select k.key, not `+access.IssueKeyHiddenClause("k.key", "$3")+`,
			exists (select 1 from issues i where i.key = k.key) from unnest($1::text[]) as k(key)
		union all select p.key, `+access.ProjectClause("p.key", "$3")+`, true from projects p where p.key = any($2::text[])`,
			issues, projects, access.VisibilityArgument(viewer))
		if err != nil {
			return namesSeenResult{}, err
		}
		var name string
		var sees, held bool
		if _, err := pgx.ForEachRow(rows, []any{&name, &sees, &held}, func() error {
			visible[name], stands[name] = visible[name] || sees, stands[name] || held
			return nil
		}); err != nil {
			return namesSeenResult{}, err
		}
	}
	var result namesSeenResult
	for name, sees := range visible {
		switch {
		case sees && stands[name]:
			result.seen = append(result.seen, name)
		case stands[name]:
			result.mentioned, result.lost = append(result.mentioned, name), append(result.lost, name)
		default:
			result.mentioned = append(result.mentioned, name)
		}
	}
	slices.Sort(result.seen)
	slices.Sort(result.mentioned)
	slices.Sort(result.lost)
	return result, nil
}

func (r namesSeenResult) equal(other namesSeenResult) bool {
	return slices.Equal(r.seen, other.seen) && slices.Equal(r.mentioned, other.mentioned) && slices.Equal(r.lost, other.lost)
}

func TestOneStatementSeesTheNamesAsOneStatementForEachViewerDid(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	ferry := []string{
		testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable"),
		apitest.CreateIssue(t, w.Alice, map[string]string{"project": apitest.CommandWitnessProject, "title": "Ferry crew"}, "").Key,
	}
	vault := []string{w.VaultIssue(t)}
	vault = append(vault, apitest.CreateIssue(t, w.Alice, map[string]string{"project": "VAULT", "title": "Vault doors"}, "").Key)
	server := going.Of(w.Server.Server)
	pool := api.ServerDepsForTest(w.Server).Store.Pool
	universe := slices.Concat(ferry, vault, []string{"FERRY-999", "VAULT-999", "NOPE-1", "FERRY", "VAULT", "NOPE", "FERRY-1", "VAULT-1"})
	viewers := []model.Viewer{
		{All: true, Open: true},
		{Person: apitest.CommandWitnessAlice, Open: true, AnyPrivate: true, Sees: []string{"FERRY", "VAULT"}},
		{Person: apitest.CommandWitnessAlice, Open: true, AnyPrivate: true, Sees: []string{"FERRY"}},
		{Person: apitest.CommandWitnessAlice, Open: true, Sees: []string{"FERRY"}},
		{Person: apitest.CommandWitnessBob, Restricted: true, Sees: []string{"VAULT"}},
		{Person: apitest.CommandWitnessBob, Restricted: true},
		{Session: "session-1", Restricted: true, Sees: []string{"FERRY"}, Lists: []string{"FERRY", "VAULT"}},
	}
	check := func(name string, names []string, given []model.Viewer) (namesSeenResult, namesSeenResult) {
		t.Helper()
		want, err := namesSeenOneStatementEach(ctx, pool, names, given)
		if err != nil {
			t.Fatalf("%s: one statement for each viewer: %v", name, err)
		}
		seen, mentioned, lost, err := going.ServerNamesSeenByForTest(server, ctx, names, given)
		if err != nil {
			t.Fatalf("%s: one statement: %v", name, err)
		}
		got := namesSeenResult{seen, mentioned, lost}
		if !got.equal(want) {
			t.Errorf("%s: the names %v under %+v: one statement gives %+v, one statement for each viewer gave %+v", name, names, given, got, want)
		}
		return got, want
	}
	lostVault := []model.Viewer{viewers[1], viewers[2]}
	check("the same viewer before and after", universe, []model.Viewer{viewers[2], viewers[2]})
	check("a viewer who lost VAULT since", universe, lostVault)
	check("a viewer who gained VAULT since", universe, []model.Viewer{viewers[2], viewers[1]})
	if _, want := check("one name of VAULT", []string{vault[0]}, lostVault); !slices.Equal(want.seen, []string{vault[0]}) {
		t.Fatalf("control: %s, seen by the viewer before, is not seen by one statement for each viewer: %+v", vault[0], want)
	}
	if seen, _, _, err := going.ServerNamesSeenByForTest(server, ctx, []string{vault[0]}, lostVault[1:]); err != nil || slices.Contains(seen, vault[0]) {
		t.Fatalf("control: without the viewer before, one statement still sees %s (%v, %v), so the comparison cannot fail for a viewer it drops", vault[0], seen, err)
	}
	random := rand.New(rand.NewPCG(1588, 397))
	for range 300 {
		names := make([]string, random.IntN(8))
		for i := range names {
			names[i] = universe[random.IntN(len(universe))]
		}
		if len(names) == 0 {
			names = []string{universe[random.IntN(len(universe))]}
		}
		given := make([]model.Viewer, 1+random.IntN(3))
		for i := range given {
			given[i] = viewers[random.IntN(len(viewers))]
		}
		check("a seeded case", names, given)
	}
	alice := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest, Proven: true}
	w.LeaveVault(t, vault[0])
	if seen, _, _, err := going.ServerNamesSeenForTest(server, ctx, alice, []string{vault[0]}, viewers[1]); err != nil || !slices.Equal(seen, []string{vault[0]}) {
		t.Errorf("alice saw %s at the read and lost VAULT since, and the read sees %v (%v), want it seen", vault[0], seen, err)
	}
	if seen, _, lost, err := going.ServerNamesSeenForTest(server, ctx, alice, []string{vault[0]}); err != nil || len(seen) != 0 || !slices.Equal(lost, []string{vault[0]}) {
		t.Fatalf("control: with no viewer of the read, alice sees %v and lost %v (%v), want %s lost", seen, lost, err, vault[0])
	}
}

func TestAnAnswerFromThePersonsOwnReadsIsWithheldFromEveryoneElse(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	person := func(login string) model.Actor {
		return model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest, Proven: true}
	}
	own := *going.NewGoingSourceForTest(going.GoingSourceFieldsForTest{Kind: going.SourceOwnForTest, Id: apitest.CommandWitnessBob})
	inbox := *going.NewGoingSourceForTest(going.GoingSourceFieldsForTest{Kind: going.SourceOpenForTest, Id: "/api/v2/me/inbox"})
	outside := *going.NewGoingSourceForTest(going.GoingSourceFieldsForTest{Kind: "outside", Id: "nowhere"})
	wanted := going.GoingSourcesForTest{own: true, inbox: true, outside: true}
	for reader, want := range map[string]going.GoingSourcesForTest{
		apitest.CommandWitnessBob:   {outside: true},
		apitest.CommandWitnessAlice: {own: true, outside: true},
	} {
		hidden, err := going.Of(w.Server.Server).HiddenSources(ctx, person(reader), wanted)
		if err != nil {
			t.Fatal(err)
		}
		if len(hidden) != len(want) {
			t.Errorf("%s: hidden %v, want %v", reader, hidden, want)
		}
		for source := range want {
			if !hidden[source] {
				t.Errorf("%s: %v is not hidden", reader, source)
			}
		}
	}
	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessBob, "restricted", apitest.CommandWitnessProject)
	hidden, err := going.Of(w.Server.Server).HiddenSources(ctx, person(apitest.CommandWitnessBob), going.GoingSourcesForTest{inbox: true})
	if err != nil {
		t.Fatal(err)
	}
	if !hidden[inbox] {
		t.Errorf("a read that answers no restricted member is not hidden from one: %v", hidden)
	}
}
