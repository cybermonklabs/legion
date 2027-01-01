//go:build testhooks

package access_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sightWorld is the world that a part of the walk reads, and it says who its readers are.
type sightWorld int

const (
	// sightWhilePrivate is the world of TestTheMountedServerHoldsAHiddenViewerOnEveryRow: HIDDEN
	// has turned private, and its readers are the people and credentials that its list does not
	// name.
	sightWhilePrivate sightWorld = iota
	// sightWhilePublic is the world of TestALimitedMemberSeesNoUnlistedProjectOnEveryRow: no
	// project is private, and its readers are a limited member, whom HIDDEN's list does not name,
	// and their credentials.
	sightWhilePublic
)

const (
	sightLimitedReader         = "limited"
	sightLimitedAgentReader    = "limited-agent"
	sightLimitedNoListReader   = "limited-agent-no-list"
	sightLimitedTokenReader    = "limited-personal-token"
	sightLimitedUnseeingReader = "limited-agent-for-HIDDEN"
)

// TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart1 to Part12 walk every row that the
// server mounts, as TestTheMountedServerHoldsAHiddenViewerOnEveryRow does, in its world and with
// its planted words, but for one thing: HIDDEN never turns private. It stays public and its list
// names the member, so no project is private, and a person who joins now as a limited member of
// SEEN alone must find nothing of HIDDEN. The readers are that member at their own sign-in; their
// agent with a token for SEEN, with a token that names no project and with a token that names
// HIDDEN; and their personal token. The member of HIDDEN and HIDDEN's agent get the planted words
// as in the walk, so a row that shows nothing to anybody proves nothing here either. Every reader
// is held as the walk holds its own: HIDDEN answers like a project that nobody holds, on each row
// and in each write that touches it.
func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart1(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart2(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart3(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart4(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart5(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart6(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart7(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart8(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart9(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart10(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart11(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart12(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func (world sightWorld) tests() []func(*testing.T) {
	if world == sightWhilePrivate {
		return sightWalkTests()
	}
	return []func(*testing.T){
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart1,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart2,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart3,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart4,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart5,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart6,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart7,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart8,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart9,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart10,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart11,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart12,
	}
}

func (world sightWorld) fixture(t *testing.T, rig *testserver.BrokerTokenRig, seed func(*testserver.SightFixture)) *testserver.SightFixture {
	t.Helper()
	if world == sightWhilePrivate {
		return testserver.SightFixtureOn(t, rig, seed)
	}
	return testserver.SightFixtureWhilePublicOn(t, rig, seed)
}

func (world sightWorld) hiddenPrivate() bool { return world == sightWhilePrivate }

// agentsPerson is the person for whom the agents among the readers work.
func (world sightWorld) agentsPerson() string {
	if world == sightWhilePrivate {
		return apitest.SightControl
	}
	return apitest.SightRestricted
}

// reportReader is the person for whom a signed worker of SEEN asks for HIDDEN's run report.
func (world sightWorld) reportReader() string {
	if world == sightWhilePrivate {
		return apitest.SightOutsider
	}
	return apitest.SightRestricted
}

// limitedKnownRowsFile lists what a reader of the world where no project is private still gets of
// HIDDEN, one line for each route, field and reader, with the issue that repairs it. A row that
// shows it and has no line fails, and so does a line whose row is right now.
const limitedKnownRowsFile = "testdata/limited_known_rows.tsv"

// knownFile is the file that lists what the world's readers still get of HIDDEN, and its cells.
func (world sightWorld) knownFile() (string, []string) {
	if world == sightWhilePrivate {
		return sightKnownLeaksFile, []string{"route", "field", "reader"}
	}
	return limitedKnownRowsFile, []string{"route", "field", "reader", "the issue that repairs it"}
}

// sightLimitedKinds are the kinds of decided entry that pass for a limited member
// (dispatch://INFRA-7181/comment/aa4daf14-7aa3-4787-910e-1904f0e87f7e). A person's name and a
// repository's rows are decided for readers who see people and repositories that a limited member
// never gets.
var sightLimitedKinds = []string{"agent", "collaborator", sightItemKind, sightCountedKind}

// lets says whether a decided entry of the kind passes for the world's readers.
func (world sightWorld) lets(kind string) bool {
	return world == sightWhilePrivate || slices.Contains(sightLimitedKinds, kind)
}

// admitLimited gives the readers of the world where no project is private: the limited member
// stands where the outsider stands in the walk, their credentials where the member's stand, and
// the restricted member and the shared token of the walk are no readers here, since the one is
// this member and the other sees every public project.
func (w *sightWalk) admitLimited() {
	w.t.Helper()
	person := apitest.SightRestricted
	noList := testserver.NewBrokerCaller(w.t)
	answer := apitest.PersonScopedTokenAnswer(noList.Jkt)
	answer.Person, answer.Session = person, "session-of-limited-no-list"
	w.tour.BrokerSays(answer.Session, answer)
	w.member = sightCaller{who: sightMember, login: apitest.SightControl}
	w.hiddenAgent = sightCaller{who: sightHiddenAgentReader, agent: &w.f.HiddenAgent}
	w.outsider = sightCaller{who: sightLimitedReader, login: person}
	w.agent = sightCaller{who: sightLimitedAgentReader, agent: w.agentOf("session-of-limited-1", person, apitest.SightSeen)}
	w.noList = sightCaller{who: sightLimitedNoListReader, agent: &testserver.TourCaller{Token: answer.Session, Broker: noList}}
	w.unseeing = sightCaller{who: sightLimitedUnseeingReader, agent: w.agentOf("session-of-limited-2", person, apitest.SightHidden),
		nobodys: w.agentOf("session-of-limited-3", person, "ZNOPE"), refusedElsewhere: true}
	if known := w.send(w.unseeing, sightWrite{step: "who it is", method: http.MethodGet, path: "/api/v1/whoami"}); !taken(known) {
		w.t.Errorf("seed the limited member's agent whose token names HIDDEN: %d %.300s", known.Code, known.Body.String())
	}
	w.token = sightCaller{who: sightLimitedTokenReader, bearer: testserver.PersonalTokenOwnedBy(w.t, w.tour.Database, person, model.ScopePerson)}
}
