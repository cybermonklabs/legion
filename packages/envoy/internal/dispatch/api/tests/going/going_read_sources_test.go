//go:build testhooks

package going_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAReadStillSeesWhatItsReaderSawAtTheReadAfterTheyLostIt: a name that the reader could see at
// the read stays seen after they lose sight of it, and with the viewer of now alone it is lost.
func TestAReadStillSeesWhatItsReaderSawAtTheReadAfterTheyLostIt(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	private := w.VaultIssue(t)
	server := going.Of(w.Server.Server)
	alice := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest, Proven: true}
	atRead, err := server.ViewerOf(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if seen, _, _, err := going.ServerNamesSeenForTest(server, ctx, alice, []string{private}, atRead); err != nil || !slices.Equal(seen, []string{private}) {
		t.Fatalf("control: alice, a member of VAULT, sees %v of %s (%v)", seen, private, err)
	}
	w.LeaveVault(t, private)
	now, err := server.ViewerOf(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if seen, _, _, err := going.ServerNamesSeenForTest(server, ctx, alice, []string{private}, atRead); err != nil || !slices.Equal(seen, []string{private}) {
		t.Errorf("alice saw %s at the read and lost VAULT since, and the read sees %v (%v), want it seen", private, seen, err)
	}
	if seen, _, lost, err := going.ServerNamesSeenForTest(server, ctx, alice, []string{private}, now); err != nil || len(seen) != 0 || !slices.Equal(lost, []string{private}) {
		t.Fatalf("control: with the viewer of now in place of the viewer of the read, alice sees %v and lost %v (%v), want %s lost", seen, lost, err, private)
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
