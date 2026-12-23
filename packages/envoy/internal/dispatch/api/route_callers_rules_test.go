package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// hidesTarget is whether the hidden-target check in front of the mount's handler (withinSeenTarget)
// marks what presented's path names as an object call's caller does not see: one that exists, in a
// project that caller's viewer does not read.
func (w *callerWorld) hidesTarget(t *testing.T, mount callerMount, presented *http.Request, call callerCall) bool {
	t.Helper()
	seen, _ := w.served.seenTargetOf(mount.route, nil)
	if mount.socket || seen == nil || viewerSeesEveryRow(call.viewer) {
		return false
	}
	asked := presented.Clone(presented.Context())
	for name, value := range call.path {
		asked.SetPathValue(name, value)
	}
	found, sees, err := seen(asof.WithoutCut(presented.Context()), w.database.Pool, asked, call.viewer)
	if err != nil {
		t.Fatalf("read whether %s's caller sees what its path names: %v", mount.name(), err)
	}
	return found && !sees
}

// callOf is what callerRuleTable reads of kind's request send to target on the mount, and false
// where its credential resolves to nobody (optionalActor). A row's request is resolved under the
// row's mount, as the server resolves it, so a service-account token a list holds to its routes
// resolves there (servesServiceToken); a socket's is at no route, as the server's is.
func (w *callerWorld) callOf(t *testing.T, mount callerMount, kind capturedCaller, send callerSend, target callerTarget) (callerCall, bool) {
	t.Helper()
	presented := kind.present(t, w, send.rekeyed(), target)
	var (
		actor model.Actor
		human bool
		err   error
	)
	resolve := func(_ http.ResponseWriter, r *http.Request) { actor, human, err = w.served.optionalActor(r) }
	if mount.socket {
		resolve(nil, presented)
	} else {
		withMountedRoute(mount.route, loneCRWarner{}, resolve)(httptest.NewRecorder(), presented)
	}
	if err != nil {
		return callerCall{}, false
	}
	viewer, err := w.served.viewerAt(presented.Context(), actor)
	if err != nil {
		t.Fatalf("read what %s sees on %s: %v", kind.id, mount.name(), err)
	}
	call := callerCall{actor: actor, human: human, viewer: viewer, path: mount.pathValues(send.target)}
	_, call.dpop = ciphertoken.Presented(presented)
	call.hidden = w.hidesTarget(t, mount, presented, call)
	if strings.HasPrefix(presented.Header.Get("Content-Type"), "application/json") {
		var body struct {
			Actor *model.Actor `json:"actor"`
		}
		raw, err := io.ReadAll(presented.Body)
		call.json = err == nil && json.Unmarshal(raw, &body) == nil
		call.supplied = body.Actor
	}
	return call, true
}

// admission is callerRuleTable's answer for the call on the mount, which refuses it early where the
// table states no rule of the mount's kind (pass (d) names that).
func (call callerCall) admission(w *callerWorld, mount callerMount) callerAdmission {
	if rule, stated := callerRuleTable[mount.rule().Kind]; stated {
		return rule(w, mount, call)
	}
	return callerRefusesEarly
}

// The early refusal is the zero value, so a credential the table was never asked of is admitted
// by no reader.
type callerAdmission int

const (
	callerRefusesEarly callerAdmission = iota
	callerRefusesLate
	callerAdmits
)

func (admission callerAdmission) String() string {
	switch admission {
	case callerAdmits:
		return "admits the caller"
	case callerRefusesLate:
		return "refuses it in its late part"
	}
	return "refuses it in its early part"
}

// callerCall is what callerRuleTable reads of one caller's request: the actor its credential
// resolves to, whether it is a person at a browser and whether it presents a token under DPoP,
// what that actor sees (viewerAt), the writer its JSON body names (nil for none) and whether its
// body is one JSON object, and the values of the mount's path; and, for the judge, whether the
// hidden-target check marks what its path names as a row its caller does not see.
type callerCall struct {
	actor    model.Actor
	human    bool
	dpop     bool
	viewer   model.Viewer
	hidden   bool
	supplied *model.Actor
	json     bool
	path     map[string]string
}

// proves is the session the caller's credential proved, "" for a credential that proves none.
func (call callerCall) proves() string {
	if call.actor.Kind != "session" {
		return ""
	}
	return call.actor.ID
}

// credential is the caller's credential, the zero credential where it carries none.
func (call callerCall) credential() model.Credential {
	if call.actor.Credential == nil {
		return model.Credential{}
	}
	return *call.actor.Credential
}

// holds is whether the caller's credential holds scope.
func (call callerCall) holds(scope string) bool { return call.actor.Credential.Holds(scope) }

// listedServiceAccount is whether the caller is a verified service-account token whose issuer and
// subject every world lists (callerProjectRepositoryReaders).
func (call callerCall) listedServiceAccount() bool {
	credential := call.credential()
	return call.actor.Service != nil && call.actor.Owner == nil && credential.ServiceAccount &&
		slices.Contains(callerProjectRepositoryReaders, ServiceSubject{Issuer: credential.ServiceAccountIssuer, Subject: *call.actor.Service})
}

// project is the one project the caller's broker token names, "" for none.
func (call callerCall) project() string {
	if call.actor.Project == nil {
		return ""
	}
	return *call.actor.Project
}

// writer is the session a write of the caller records as its writer, and false where the body's
// actor is refused: the session a broker token proved, where the body names it or no writer;
// otherwise the session the body names.
func (call callerCall) writer() (string, bool) {
	named := call.supplied != nil && (strings.TrimSpace(call.supplied.ID) != "" || strings.TrimSpace(call.supplied.Kind) != "")
	if proved := call.proves(); proved != "" {
		if named && (call.supplied.Kind != "session" || strings.TrimSpace(call.supplied.ID) != proved) {
			return "", false
		}
		return proved, true
	}
	if call.supplied == nil || call.supplied.Kind != "session" || strings.TrimSpace(call.supplied.ID) == "" {
		return "", false
	}
	return call.supplied.ID, true
}

// callerRuleTable is the test's own statement of each kind's rule: which callers it admits, read
// off the facts each caller's credential and request carry, and where it refuses the others. The
// judge reads it, never the head's rule, so a rule that admits a caller the base refused on its
// credential alone is no excuse for that caller's refusal; pass (d) holds the head's rule to it.
var callerRuleTable = map[callerKind]func(w *callerWorld, mount callerMount, call callerCall) callerAdmission{
	callerNone:          func(*callerWorld, callerMount, callerCall) callerAdmission { return callerAdmits },
	callerSignedIn:      func(*callerWorld, callerMount, callerCall) callerAdmission { return callerAdmits },
	callerPerson:        func(*callerWorld, callerMount, callerCall) callerAdmission { return callerAdmits },
	callerPersonApprove: func(*callerWorld, callerMount, callerCall) callerAdmission { return callerAdmits },
	// A person's pod's token holds person and is not the person, refused before anything is read.
	callerThePerson: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(!call.credential().PersonPod, false)
	},
	// A command-bar run's grant names a personal token of a person's, as no world's sign-in names
	// one (each world's sign-in is a stand-in that no grant names: goingGrantOf), and the run needs
	// person; the rest is refused once the project check has answered.
	callerPersonalCredential: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential := call.credential()
		personal := !call.human && credential.TokenID != "" && call.actor.Owner != nil &&
			(call.actor.Act == nil || call.actor.Act.Agent != model.ActAgentCommandBar)
		return callerExpect(personal && credential.Holds(model.ScopePerson), true)
	},
	// A person at a browser is refused a bearer's route, and every other caller a browser's.
	callerBearer: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(!call.human, false)
	},
	callerBrowser: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.human, false)
	},
	// A broker token that proved a session writes into that session alone, and, on a route the
	// decoder does not read, as that session alone where its JSON body names a writer.
	callerOwnSession: func(_ *callerWorld, mount callerMount, call callerCall) callerAdmission {
		proved := call.proves()
		switch {
		case proved != "" && call.path["session_id"] != proved:
			return callerRefusesEarly
		case proved != "" && !mount.route.decoded() && call.json:
			if _, ok := call.writer(); !ok {
				return callerRefusesLate
			}
		}
		return callerAdmits
	},
	callerLegionDaemon:     callerDaemonRule,
	callerRoleHolderDaemon: callerDaemonRule,
	// A CI job's results token, which names the run it was minted for.
	callerResultsToken: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.credential().ResultsOnly && call.credential().CI != nil, true)
	},
	// A credential that names an author: a person, an id of a kind that is no session or a session
	// its credential proved, or a service.
	callerAuthor: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		recorded := call.actor.Recorded()
		author := recorded.Owner != nil && *recorded.Owner != "" || recorded.Kind == "user" && recorded.ID != "" ||
			recorded.ID != "" && (recorded.Kind != "session" || recorded.Proven) || recorded.Service != nil && *recorded.Service != ""
		return callerExpect(author, false)
	},
	callerFollower:            callerPathSessionRule,
	callerSubscriptionRemover: callerPathSessionRule,
	// A verified service-account token whose issuer and subject the world's readers list.
	callerProjectRepositoryReader: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.listedServiceAccount(), false)
	},
	// The same listed service account, as every world lists one subject for each of these lists
	// (callerProjectRepositoryReaders); the rest is refused once the sight gate has answered.
	callerAccessAccount: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.listedServiceAccount(), true)
	},
	callerSessionMoveConsumer: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.listedServiceAccount(), true)
	},
	// A broker token minted on a box for its own session's person: it proves the session it names,
	// holds person, and is neither delegated nor a person's pod's token. The rest is refused once
	// the sight gate has answered.
	callerBoxSession: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential := call.credential()
		box := call.actor.Kind == "session" && call.actor.Proven && call.actor.Owner != nil && call.actor.ID != "" &&
			credential.Session == call.actor.ID && credential.BoxMachine != "" && !credential.Delegated && !credential.PersonPod &&
			call.holds(model.ScopePerson)
		return callerExpect(box, true)
	},
	// A credential that names a service and no person: a verified service-account token, or an
	// account entry's broker token that names no project.
	callerServiceAlone: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential := call.credential()
		service := call.actor.Service != nil && *call.actor.Service != "" && call.actor.Owner == nil && call.actor.Credential != nil &&
			(credential.ServiceAccount || credential.ProjectScope == ciphertoken.ProjectScopeNamed && len(credential.Projects) == 0)
		return callerExpect(service, false)
	},
	// A credential that names no one project.
	callerUnscoped: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.project() == "", false)
	},
	// A credential that holds person, or the broker token of the Legion daemon of the path's project.
	// Its late part reads the write's writer first, so a bearer whose body names none is refused
	// there whatever its credential holds.
	callerProjectController: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		if _, writes := call.writer(); !call.human && !writes {
			return callerRefusesLate
		}
		key := call.path["key"]
		daemon := call.proves() == legionDaemonSessionPrefix+key && call.actor.Proven && call.project() == key &&
			call.holds(model.ScopeLegionStatus)
		return callerExpect(call.holds(model.ScopePerson) || daemon, true)
	},
	// With the issue-create scope on, a credential that holds person or issue-create; every
	// signed-in caller with it off.
	callerIssueCreator: func(w *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(!w.server.issueCreateScope || call.holds(model.ScopePerson) || call.holds(model.ScopeIssueCreate), false)
	},
	// A credential that holds person, whose acceptance the transaction holds to the issue's
	// assignee, and every writer the daemon's rule admits; it refuses nobody before the body is read.
	callerStepWriter: func(w *callerWorld, mount callerMount, call callerCall) callerAdmission {
		if call.holds(model.ScopePerson) {
			return callerAdmits
		}
		return callerDaemonRule(w, mount, call)
	},
	// The broker token of the Legion daemon of the path's project, holding no person; every other
	// caller is refused once the project check has answered.
	callerProjectDaemon: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		key := call.path["key"]
		daemon := !call.holds(model.ScopePerson) && call.proves() == legionDaemonSessionPrefix+key && call.actor.Proven &&
			call.project() == key && call.holds(model.ScopeLegionStatus)
		return callerExpect(daemon, true)
	},
	// A person at a browser, or a token presented under DPoP that is not limited to reads, results,
	// approvals or a delegation, as the document socket's limited-token gate holds no such token.
	callerSignInOrBrokerToken: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential := call.credential()
		limited := credential.ReadOnly || credential.ResultsOnly || credential.ApproveOnly || credential.Delegated
		return callerExpect(call.human || call.dpop && !limited, false)
	},
	// The read-only broker token of the service the world lists as the reader of the path's
	// project's exclusion roster: naming that service as its session and its service, no person,
	// under the project scope none. Every other caller is refused once the sight gate has answered.
	callerExclusionRosterReader: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential, reader := call.credential(), callerExclusionRosterReaders[call.path["key"]]
		listed := reader != "" && call.actor.Owner == nil && call.actor.Service != nil && *call.actor.Service == reader &&
			credential.ReadOnly && !credential.ServiceAccount && credential.ProjectScope == ciphertoken.ProjectScopeNone &&
			credential.Session == reader
		return callerExpect(listed, true)
	},
	callerAdmin:        callerAdminRule,
	callerAdminApprove: callerAdminRule,
	callerSettings:     func(*callerWorld, callerMount, callerCall) callerAdmission { return callerAdmits },
	// A credential that holds settings. The controller gate refuses every other caller once the
	// project check has answered, since no world registers a project's Legion controller
	// (gateControllerRule); the scope part refuses before it each of them that proves no session.
	callerSettingsOrController: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.holds(model.ScopeSettings), true)
	},
}

// callerAdminRule is the members' rule: an administrator every world names (callerAdmins) who is
// a full member, on their own sign-in. Every other caller is refused once the sight gate has
// answered.
func callerAdminRule(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
	return callerExpect(call.human && !call.viewer.Restricted && slices.Contains(callerAdmins, call.viewer.Person), true)
}

// callerExpect is the rule admitting the caller, or refusing it in its late part where late, else
// in its early part.
func callerExpect(admits, late bool) callerAdmission {
	switch {
	case admits:
		return callerAdmits
	case late:
		return callerRefusesLate
	}
	return callerRefusesEarly
}

// callerDaemonRule is the rule of the Legion daemon's writes of an issue: a credential that holds
// person is refused before anything is read. Every other caller is refused once its body is read
// unless its writer is a Legion daemon's session it may write as: the daemon of the path's issue's
// project, which its broker token proved with legion-status or which a credential acting for no
// person names in its body, or another project's daemon whose own broker token names that project
// and holds legion-status.
func callerDaemonRule(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
	if call.holds(model.ScopePerson) {
		return callerRefusesEarly
	}
	writer, ok := call.writer()
	if !ok {
		return callerRefusesLate
	}
	project, _, _ := strings.Cut(call.path["key"], "-")
	proved := call.proves()
	switch {
	case writer == legionDaemonSessionPrefix+project && proved != "":
		return callerExpect(writer == proved && call.holds(model.ScopeLegionStatus), true)
	case writer == legionDaemonSessionPrefix+project:
		return callerExpect(call.actor.Owner == nil, true)
	case strings.HasPrefix(writer, legionDaemonSessionPrefix):
		return callerExpect(proved == writer && call.project() == strings.TrimPrefix(writer, legionDaemonSessionPrefix) &&
			call.holds(model.ScopeLegionStatus), true)
	}
	return callerRefusesLate
}

// callerPathSessionRule is the rule of a session's follow and of a subscriber's removal: a person
// at a browser and a credential that holds person act for any session. Every other caller is
// refused, once its body is read, a session other than the one the path names; an issue's removal
// first answers a caller who does not see the project of the path's issue that the issue is not
// found, before the rule judges it. A body whose writer is refused is left to the handler.
func callerPathSessionRule(_ *callerWorld, mount callerMount, call callerCall) callerAdmission {
	if call.human || call.holds(model.ScopePerson) {
		return callerAdmits
	}
	if key, issue := call.path["key"]; issue && mount.rule().Kind == callerSubscriptionRemover {
		project, _, _ := strings.Cut(key, "-")
		if !viewerReads(call.viewer, project) {
			return callerRefusesLate
		}
	}
	writer, ok := call.writer()
	path := call.path["session_id"]
	if mount.rule().Kind == callerFollower {
		path = strings.TrimSpace(path)
	}
	return callerExpect(!ok || writer == path, true)
}
