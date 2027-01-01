//go:build testhooks

package access_test

import (
	"net/http"
	"regexp"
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

// sightAgentTitleKind is the one entry of limitedKnownRowsFile that stands for a form rather than a
// row: "*<TAB>an agent's title<TAB>*<TAB>issue" lists every agent's title that a reader of the world
// gets, wherever it stands (sightIsAgentTitle). A part whose member gets an agent's title while no
// reader of it does fails, so the entry goes once nothing needs it.
const sightAgentTitleKind = "an agent's title"

var (
	sightAgentTitleField = regexp.MustCompile(`(^|\.)origin\.session_title$|^(agents|followers)\[\]\.title$`)
	// sightNamedAgentTitle is the words that name an agent by its id, which may be blank, and its
	// title: in a refused claim, and in why a delivery to the agent failed.
	sightNamedAgentTitle = regexp.MustCompile(`session \S* \([^)]*planted\w+\) (claimed|does not advertise)`)
	sightDeliveryError   = regexp.MustCompile(`(^|\.)deliveries\[\]\.(error|resolve_error)$`)
	// sightSessionTitle is the whole of a session title that a hidden agent carried when it acted.
	sightSessionTitle = regexp.MustCompile(`"An agent at work planted\w+"`)
)

// sightIsAgentTitle says whether a row shows an agent's title: an origin's session_title, the title
// in a list of agents, collaborators or followers, the title of the session that an event's payload
// names, or the words of a refused claim or of a failed delivery, which name the agent with its title.
func sightIsAgentTitle(route, field, evidence string) bool {
	if strings.HasPrefix(field, "(") {
		_, field, _ = strings.Cut(field, ") ")
	}
	switch {
	case sightAgentTitleField.MatchString(field):
		return true
	case field == "items[].title":
		return strings.HasSuffix(route, "/collaborators")
	case field == "error" || field == "detail":
		return strings.HasSuffix(route, "/claim") && sightNamedAgentTitle.MatchString(evidence)
	case sightDeliveryError.MatchString(field):
		return sightNamedAgentTitle.MatchString(evidence)
	case strings.HasSuffix(field, "payload.title"):
		return strings.HasSuffix(route, "/events") && sightSessionTitle.MatchString(evidence)
	}
	return false
}

// sightAgentTitleWord says whether a planted word is the title of an agent's session.
func sightAgentTitleWord(planted testserver.SightPlanted) bool {
	return strings.Contains(planted.What, "session title") || strings.Contains(planted.What, "title of the") && strings.Contains(planted.What, "session")
}

// sightLimitedAgentIDs are the rows where a reader of the world gets an agent's id, which is of the
// kind agent, in a field that sight_decided.tsv does not name because no reader of the private
// world gets it there (dispatch://INFRA-7181, the architect's answer of 2027-01-01 05:57Z).
var sightLimitedAgentIDs = map[string][]string{
	"GET /api/v1/issues/{key}/events": {"[].payload.ask_sessions[]"},
	"GET /api/v2/issues/{key}/events": {"items[].payload.ask_sessions[]"},
	"GET /api/v1/settings/new-issue":  {"session"},
	"GET /api/v2/settings/new-issue":  {"session"},
}

// sightLimitedSourceless are the routes that answer a limited member as a project without an
// architecture source: what comes from a repository is open to no limited member.
var sightLimitedSourceless = []string{
	"POST /api/v1/projects/{key}/architecture-source/sync",
	"POST /api/v1/projects/{key}/architecture-sources/sync",
	"POST /api/v2/projects/{key}/architecture-syncs",
}

// letsLimited says whether a row that a reader of the world where no project is private gets stands
// as the architect of INFRA-7181 let it: an agent's id (sightLimitedAgentIDs); a refusal of the kind
// of sightLimitedSourceless; and a 403 in place of the answer at a made-up agent, at an id that the
// caller typed, which tells only that an agent exists to somebody who already holds its id.
func (world sightWorld) letsLimited(route, field, evidence string) bool {
	switch {
	case world == sightWhilePrivate:
		return false
	case slices.Contains(sightLimitedAgentIDs[route], field):
		return true
	case field == "(status 404 SOURCE_NOT_FOUND)":
		return slices.Contains(sightLimitedSourceless, route)
	}
	_, target, _ := strings.Cut(evidence, "\t")
	typed := strings.Contains(target, "session-of-") || strings.Contains(target, sightAskedByOutsider) || sightID.MatchString(target)
	return strings.HasPrefix(field, "(tells) status 403, not ") && typed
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
