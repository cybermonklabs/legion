//go:build testhooks

package sight_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type sightWorld int

const (
	sightWhilePrivate sightWorld = iota
	sightWhilePublic
)

const (
	sightLimitedReader         = "limited"
	sightLimitedAgentReader    = "limited-agent"
	sightLimitedNoListReader   = "limited-agent-no-list"
	sightLimitedTokenReader    = "limited-personal-token"
	sightLimitedUnseeingReader = "limited-agent-for-HIDDEN"
)

// TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart1 to Part16 walk every row that the
// server mounts, as TestTheMountedServerHoldsAHiddenViewerOnEveryRow does, in its world and with
// its planted words, but for one thing: HIDDEN never turns private. It stays public and its list
// names the member, so no project is private, and a person who joins now as a limited member of
// SEEN alone must find nothing of HIDDEN. The readers are that member at their own sign-in; their
// agent with a token for SEEN, with a token that names no project and with a token that names
// HIDDEN; and their personal token. The member of HIDDEN and HIDDEN's agent get the planted words
// as in the walk, so a row that shows nothing to anybody proves nothing here either. Every reader
// is held as the walk holds its own: HIDDEN answers like a project that nobody holds, on each row
// and in each write that touches it. No project's daemon reads here, since each of them sees every
// public project. Two things are let through: what testdata/limited_decided.tsv
// and, for the kinds of sightLimitedKinds, testdata/sight_decided.tsv name; and the 403 at an address
// in which an agent of HIDDEN is all that is hidden. No list of known leaks stands for this world.
// A row that sets FullMembersOnly answers each of these readers 403 RESTRICTED_MEMBER, at SEEN too.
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

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart13(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart14(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart15(t *testing.T) {
	holdSightWalkIn(t, sightWhilePublic)
}

func TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart16(t *testing.T) {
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
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart13,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart14,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart15,
		TestALimitedMemberSeesNoUnlistedProjectOnEveryRowPart16,
	}
}

func (world sightWorld) readers() []string {
	if world == sightWhilePrivate {
		return []string{sightMember, sightHiddenAgentReader, sightOutsiderReader, sightRestrictedReader, sightAgentReader, sightNoListReader, sightTokenReader, sightSharedReader, sightUnseeingReader, sightDaemonReader, sightNobodysDaemonReader}
	}
	return []string{sightMember, sightHiddenAgentReader, sightLimitedReader, sightLimitedAgentReader, sightLimitedNoListReader, sightLimitedTokenReader, sightLimitedUnseeingReader}
}

func (world sightWorld) fixture(t *testing.T, rig *testserver.BrokerTokenRig, seed func(*routedrives.SightFixture)) *routedrives.SightFixture {
	t.Helper()
	if world == sightWhilePrivate {
		return routedrives.SightFixtureOn(t, rig, seed)
	}
	return routedrives.SightFixtureWhilePublicOn(t, rig, seed)
}

func (world sightWorld) agentsPerson() string {
	if world == sightWhilePrivate {
		return apitest.SightControl
	}
	return apitest.SightRestricted
}

func (world sightWorld) reportReader() string {
	if world == sightWhilePrivate {
		return apitest.SightOutsider
	}
	return apitest.SightRestricted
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

const sightTypedAgentKind = "a typed agent"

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

func (w *sightWalk) closedTo(route core.ApiRouteForTest, reader sightCaller) bool {
	return reader.limited && closedToLimitedMembers(route, apitest.SightRestricted)
}

func (w *sightWalk) admitLimited() {
	w.t.Helper()
	person := apitest.SightRestricted
	noList := testserver.NewBrokerCaller(w.t)
	answer := apitest.PersonScopedTokenAnswer(noList.Jkt)
	answer.Person, answer.Session = person, "session-of-limited-no-list"
	w.tour.BrokerSays(answer.Session, answer)
	w.member = sightCaller{who: sightMember, login: apitest.SightControl}
	w.hiddenAgent = sightCaller{who: sightHiddenAgentReader, agent: &w.f.HiddenAgent}
	w.outsider = sightCaller{who: sightLimitedReader, login: person, limited: true}
	apitest.SeedSession(w.t, w.tour.Database, "session-of-"+sightLimitedReader, apitest.SightSeen)
	w.agent = sightCaller{who: sightLimitedAgentReader, agent: w.agentOf("session-of-limited-1", person, apitest.SightSeen), limited: true}
	w.noList = sightCaller{who: sightLimitedNoListReader, agent: &testserver.TourCaller{Token: answer.Session, Broker: noList}, limited: true}
	w.unseeing = sightCaller{who: sightLimitedUnseeingReader, agent: w.agentOf("session-of-limited-2", person, apitest.SightHidden),
		nobodys: w.agentOf("session-of-limited-3", person, "ZNOPE"), refusedElsewhere: true, limited: true}
	if known := w.send(w.unseeing, sightWrite{step: "who it is", method: http.MethodGet, path: "/api/v1/whoami"}); !taken(known) {
		w.t.Errorf("seed the limited member's agent whose token names HIDDEN: %d %.300s", known.Code, known.Body.String())
	}
	w.token = sightCaller{who: sightLimitedTokenReader, bearer: testserver.PersonalTokenOwnedBy(w.t, w.tour.Database, person, model.ScopePerson), limited: true}
}

// TestWhatALimitedMemberMayGetPassesByItsValueAlone holds the passes of the world where no project is
// private to what stands beside them: the 403 at something hidden that is no agent, another refusal of
// an architecture source, and the same answers in the private world.
func TestWhatALimitedMemberMayGetPassesByItsValueAlone(t *testing.T) {
	t.Parallel()
	const agent = apitest.SightHiddenSession
	judge := func(t *testing.T, world sightWorld) *sightJudge {
		t.Helper()
		j := sightJudgeWithoutServer(t)
		j.world, j.decided = world, world.decided(t)
		return j
	}
	reported := func(j *sightJudge) []string {
		var fields []string
		for _, leak := range j.leaks() {
			fields = append(fields, strings.Split(leak, "\t")[2])
		}
		return fields
	}
	const told, source = "(tells) status 403, not 404", "(status 404 SOURCE_NOT_FOUND)"
	for _, row := range []struct {
		name, target     string
		limited, private []string
	}{
		{"a hidden agent", "/api/v2/agents/" + agent + "/messages", nil, []string{told}},
		{"a hidden agent with a UUID", "/api/v2/agents/" + sightUUIDSession + "/messages", nil, []string{told}},
		{"a hidden comment", "/api/v2/comments/" + sightTestItem, []string{told}, []string{told}},
		{"a hidden document", "/api/v2/artifacts/" + sightTestMarker, []string{told}, []string{told}},
		{"a hidden agent on a hidden issue", "/api/v2/issues/HIDDEN-2/agents/" + agent, []string{told}, []string{told}},
		{"an agent that HIDDEN does not hold", "/api/v2/agents/session-of-control-in-SEEN", []string{told}, []string{told}},
	} {
		for world, want := range map[sightWorld][]string{sightWhilePublic: row.limited, sightWhilePrivate: row.private} {
			j := judge(t, world)
			j.tells(core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/a-row"}}, sightLimitedReader,
				apitest.SightCall{Target: row.target + " (a step)"}, sightAnswerOf(http.StatusForbidden, `{}`), sightAnswerOf(http.StatusNotFound, `{}`))
			passed := j.let[sightDecided{sightTypedAgentKind, "GET /api/v2/a-row", told}][sightLimitedReader]
			if got := reported(j); !slices.Equal(got, want) || passed == (len(want) > 0) {
				t.Errorf("a 403 at %s, in world %d: the walk names %q and counts it as passed: %t; want %q", row.name, world, got, passed, want)
			}
		}
	}

	for _, row := range []struct {
		name, pattern, code string
		limited, private    []string
	}{
		{"an architecture source", "/api/v2/projects/{key}/architecture-syncs", "SOURCE_NOT_FOUND", nil, []string{source}},
		{"a source on another row", "/api/v2/projects/{key}/documents", "SOURCE_NOT_FOUND", []string{source}, []string{source}},
		{"another refusal there", "/api/v2/projects/{key}/architecture-syncs", "PROJECT_NOT_FOUND", []string{"(status 404 PROJECT_NOT_FOUND)"}, []string{"(status 404 PROJECT_NOT_FOUND)"}},
	} {
		for world, want := range map[sightWorld][]string{sightWhilePublic: row.limited, sightWhilePrivate: row.private} {
			j := judge(t, world)
			j.leak(core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: row.pattern}}, "(status 404 "+row.code+")", sightLimitedReader, "the member gets 200\t"+row.pattern)
			if got := reported(j); !slices.Equal(got, want) {
				t.Errorf("%s, in world %d: the walk names %q, want %q", row.name, world, got, want)
			}
		}
	}
}
