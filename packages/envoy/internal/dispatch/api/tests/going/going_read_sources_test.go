//go:build testhooks

package going_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
