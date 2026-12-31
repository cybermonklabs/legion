//go:build testhooks

package going_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAnswerFromThePersonsOwnReadsIsWithheldFromEveryoneElse(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	person := func(login string) model.Actor {
		return model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest, Proven: true}
	}
	own := *core.NewGoingSourceForTest(core.GoingSourceFieldsForTest{Kind: core.SourceOwnForTest, Id: apitest.CommandWitnessBob})
	inbox := *core.NewGoingSourceForTest(core.GoingSourceFieldsForTest{Kind: core.SourceOpenForTest, Id: "/api/v2/me/inbox"})
	outside := *core.NewGoingSourceForTest(core.GoingSourceFieldsForTest{Kind: "outside", Id: "nowhere"})
	wanted := core.GoingSourcesForTest{own: true, inbox: true, outside: true}
	for reader, want := range map[string]core.GoingSourcesForTest{
		apitest.CommandWitnessBob:   {outside: true},
		apitest.CommandWitnessAlice: {own: true, outside: true},
	} {
		hidden, err := w.Server.HiddenSources(ctx, person(reader), wanted)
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
	hidden, err := w.Server.HiddenSources(ctx, person(apitest.CommandWitnessBob), core.GoingSourcesForTest{inbox: true})
	if err != nil {
		t.Fatal(err)
	}
	if !hidden[inbox] {
		t.Errorf("a read that answers no restricted member is not hidden from one: %v", hidden)
	}
}
