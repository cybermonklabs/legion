//go:build testhooks

package access_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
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

func (world sightWorld) readers() []string {
	if world == sightWhilePrivate {
		return []string{sightMember, sightHiddenAgentReader, sightOutsiderReader, sightRestrictedReader, sightAgentReader, sightNoListReader, sightTokenReader, sightSharedReader, sightUnseeingReader}
	}
	return []string{sightMember, sightHiddenAgentReader, sightLimitedReader, sightLimitedAgentReader, sightLimitedNoListReader, sightLimitedTokenReader, sightLimitedUnseeingReader}
}

func (world sightWorld) fixture(t *testing.T, rig *testserver.BrokerTokenRig, seed func(*testserver.SightFixture)) *testserver.SightFixture {
	t.Helper()
	if world == sightWhilePrivate {
		return testserver.SightFixtureOn(t, rig, seed)
	}
	return testserver.SightFixtureWhilePublicOn(t, rig, seed)
}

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

var sightLimitedKinds = []string{"agent", "collaborator", sightItemKind, sightCountedKind}

const limitedDecidedFile = "testdata/limited_decided.tsv"

func (world sightWorld) decided(t *testing.T) []sightDecided {
	t.Helper()
	decided := readSightDecided(t, sightDecidedFile)
	if world == sightWhilePrivate {
		return decided
	}
	decided = slices.DeleteFunc(decided, func(one sightDecided) bool { return !slices.Contains(sightLimitedKinds, one.kind) })
	return append(decided, readSightDecided(t, limitedDecidedFile)...)
}

const (
	sightAgentWordKind  = "an agent's title, folder or machine"
	sightAgentWordAt    = "GET /api/v2/issues/{key}/comments"
	sightTypedAgentKind = "a typed agent"
)

var sightAgentWords = []string{
	"planted05sessiontitle", "planted05sessionfolder", "planted05sessionmachine",
	"planted17sessiontitle", "planted17sessionfolder", "planted17sessionmachine",
	"planted70folder", "planted70machine",
	"planted90sessiontitle", "planted90sessionfolder", "planted90sessionmachine",
	"planted125title", "planted125folder", "planted125machine",
	sightActorTitle, "planted126title",
}

func (j *sightJudge) typesAgentAlone(call apitest.SightCall) bool {
	address, _, _ := strings.Cut(call.Target, " (")
	if plain, err := url.QueryUnescape(address); err == nil {
		address = plain
	}
	rest := address
	for _, agent := range j.f.HiddenAgents() {
		rest = apitest.WithoutEcho(rest, agent)
	}
	return rest != address && !slices.ContainsFunc(j.markers, func(marker string) bool { return marker != "" && strings.Contains(rest, marker) })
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
