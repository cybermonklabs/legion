//go:build testhooks

package routes_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func callerWorldHidesTarget(w *callerfixture.CallerWorld, t *testing.T, mount callerfixture.CallerMount, presented *http.Request, call callerCall) bool {
	t.Helper()
	if mount.Socket || access.SeesEveryRow(call.viewer) {
		return false
	}
	asked := presented.Clone(presented.Context())
	for name, value := range call.path {
		asked.SetPathValue(name, value)
	}
	if callerMountRule(mount).Kind == routing.CallerResultSupersession {
		found, sees, err := core.ReadSightRow(asof.WithoutCut(presented.Context()), w.Database.Pool, routing.ProjectPathResult, asked, call.viewer)
		if err != nil {
			t.Fatalf("read whether %s's caller sees the result its path names: %v", mount.Name(), err)
		}
		return !found || !sees
	}
	hides, _ := api.ServerSeenTargetOfForTest(w.Served, mount.Route, nil)
	if hides == nil {
		return false
	}
	hidden, err := hides(asof.WithoutCut(presented.Context()), w.Database.Pool, asked, call.viewer)
	if err != nil {
		t.Fatalf("read whether %s's caller sees what its path names: %v", mount.Name(), err)
	}
	return hidden
}

func callerWorldReadsTarget(w *callerfixture.CallerWorld, t *testing.T, mount callerfixture.CallerMount, presented *http.Request, call callerCall) bool {
	t.Helper()
	if mount.Socket || callerMountRule(mount).Kind != routing.CallerResultSupersession {
		return true
	}
	asked := presented.Clone(presented.Context())
	for name, value := range call.path {
		asked.SetPathValue(name, value)
	}
	reads, err := core.ServerCallerReadsRowForTest(w.Served.Server, asked, call.actor, routing.ProjectPathResult)
	if err != nil {
		t.Fatalf("read whether %s's caller reads what its path names: %v", mount.Name(), err)
	}
	return reads
}

func callerWorldCallOf(w *callerfixture.CallerWorld, t *testing.T, mount callerfixture.CallerMount, kind callerfixture.CapturedCaller, send callerfixture.CallerSend, target callerfixture.CallerTarget) (callerCall, bool) {
	t.Helper()
	presented := kind.Present(t, w, callerSendRekeyed(send.AtEntry()), target)
	var (
		actor model.Actor
		human bool
		err   error
	)
	resolve := func(_ http.ResponseWriter, r *http.Request) {
		actor, human, err = api.ServerOptionalActorForTest(w.Served, r)
	}
	if mount.Socket {
		resolve(nil, presented)
	} else {
		api.WithMountedRouteForTest(mount.Route, core.LoneCRWarnerForTest{}, resolve)(httptest.NewRecorder(), presented)
	}
	if err != nil {
		return callerCall{}, false
	}
	viewer, err := api.ServerViewerAtForTest(w.Served, presented.Context(), actor)
	if err != nil {
		t.Fatalf("read what %s sees on %s: %v", kind.Id, mount.Name(), err)
	}
	call := callerCall{actor: actor, human: human, viewer: viewer, path: mount.PathValues(send.Target)}
	_, call.dpop = ciphertoken.Presented(presented)
	call.hidden = callerWorldHidesTarget(w, t, mount, presented, call)
	call.reads = callerWorldReadsTarget(w, t, mount, presented, call)
	if strings.HasPrefix(presented.Header.Get("Content-Type"), "application/json") {
		var body struct {
			Actor                *model.Actor `json:"actor"`
			AttestLegacyBranches bool         `json:"attest_legacy_branches"`
		}
		raw, err := io.ReadAll(presented.Body)
		call.json = err == nil && json.Unmarshal(raw, &body) == nil
		call.supplied = body.Actor
		call.attestsLegacyBranches = body.AttestLegacyBranches
	}
	return call, true
}

func (call callerCall) admission(w *callerfixture.CallerWorld, mount callerfixture.CallerMount) callerAdmission {
	if rule, stated := callerRuleTable[callerMountRule(mount).Kind]; stated {
		return rule(w, mount, call)
	}
	return callerRefusesEarly
}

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

type callerCall struct {
	actor                 model.Actor
	human                 bool
	dpop                  bool
	viewer                model.Viewer
	hidden                bool
	reads                 bool
	attestsLegacyBranches bool
	supplied              *model.Actor
	json                  bool
	path                  map[string]string
}

func (call callerCall) proves() string {
	if call.actor.Kind != "session" {
		return ""
	}
	return call.actor.ID
}

func (call callerCall) Credential() model.Credential {
	if call.actor.Credential == nil {
		return model.Credential{}
	}
	return *call.actor.Credential
}

func (call callerCall) Holds(scope string) bool { return call.actor.Credential.Holds(scope) }

func (call callerCall) listedServiceAccount() bool {
	credential := call.Credential()
	return call.actor.Service != nil && call.actor.Owner == nil && credential.ServiceAccount &&
		slices.Contains(callerfixture.CallerProjectRepositoryReaders, core.ServiceSubject{Issuer: credential.ServiceAccountIssuer, Subject: *call.actor.Service})
}

func (call callerCall) Project() string {
	if call.actor.Project == nil {
		return ""
	}
	return *call.actor.Project
}

func (call callerCall) Writer() (string, bool) {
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

var callerRuleTable = map[routing.CallerKind]func(w *callerfixture.CallerWorld, mount callerfixture.CallerMount, call callerCall) callerAdmission{
	routing.CallerNone: func(*callerfixture.CallerWorld, callerfixture.CallerMount, callerCall) callerAdmission {
		return callerAdmits
	},
	routing.CallerSignedIn: func(*callerfixture.CallerWorld, callerfixture.CallerMount, callerCall) callerAdmission {
		return callerAdmits
	},
	routing.CallerPerson: func(*callerfixture.CallerWorld, callerfixture.CallerMount, callerCall) callerAdmission {
		return callerAdmits
	},
	routing.CallerPersonApprove: func(*callerfixture.CallerWorld, callerfixture.CallerMount, callerCall) callerAdmission {
		return callerAdmits
	},
	routing.CallerSignInPerson:  callerSignedRunRule,
	routing.CallerSignInApprove: callerSignedRunRule,
	routing.CallerThePerson: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(!call.Credential().PersonPod, false)
	},
	routing.CallerPersonalCredential: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		credential := call.Credential()
		personal := !call.human && credential.TokenID != "" && call.actor.Owner != nil &&
			(call.actor.Act == nil || call.actor.Act.Agent != model.ActAgentCommandBar)
		return callerExpect(personal && credential.Holds(model.ScopePerson), true)
	},
	routing.CallerBearer: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(!call.human, false)
	},
	routing.CallerBrowser: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.human, false)
	},
	routing.CallerBrowserSignIn: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.human, false)
	},
	routing.CallerPrivacyStore: func(w *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		credential := call.Credential()
		if call.actor.Service == nil || call.actor.Owner != nil || !credential.ServiceAccount {
			return callerRefusesLate
		}
		listed := w.Deps.PrivacyStores[core.ServiceSubject{Issuer: credential.ServiceAccountIssuer, Subject: *call.actor.Service}]
		named, names := call.path["store"]
		return callerExpect(listed != "" && (!names || named == listed), true)
	},
	routing.CallerProvenSession: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.dpop && call.actor.Kind == "session" && call.actor.Proven && call.actor.ID != "", true)
	},
	routing.CallerResultSupersession: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		session := call.dpop && call.proves() != "" && call.actor.Proven && !call.attestsLegacyBranches
		return callerExpect(call.reads && (call.human || session), true)
	},
	routing.CallerWorkflowWaitSession: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		session := call.proves()
		credential := call.Credential()
		return callerExpect(call.dpop && call.actor.Proven && session != "" && credential.Session == session && !credential.Delegated, true)
	},
	routing.CallerOwnSession: func(_ *callerfixture.CallerWorld, mount callerfixture.CallerMount, call callerCall) callerAdmission {
		proved := call.proves()
		switch {
		case proved != "" && call.path["session_id"] != proved:
			return callerRefusesEarly
		case proved != "" && !core.ApiRouteDecodedForTest(mount.Route) && call.json:
			if _, ok := call.Writer(); !ok {
				return callerRefusesLate
			}
		}
		return callerAdmits
	},
	routing.CallerFenceRaiser: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.proves() == core.LegionDaemonSessionPrefixForTest+call.path["key"] && call.Holds(model.ScopeLegionStatus) &&
			!call.Holds(model.ScopePerson), true)
	},
	routing.CallerLegionDaemon:     callerDaemonRule,
	routing.CallerRoleHolderDaemon: callerDaemonRule,
	routing.CallerNoticeDaemon: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		project := call.Project()
		return callerExpect(project != "" && call.proves() == core.LegionDaemonSessionPrefixForTest+project, false)
	},
	routing.CallerResultsToken: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.Credential().ResultsOnly && call.Credential().CI != nil, true)
	},
	routing.CallerAuthor: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		recorded := call.actor.Recorded()
		author := recorded.Owner != nil && *recorded.Owner != "" || recorded.Kind == "user" && recorded.ID != "" ||
			recorded.ID != "" && (recorded.Kind != "session" || recorded.Proven) || recorded.Service != nil && *recorded.Service != ""
		return callerExpect(author, false)
	},
	routing.CallerFollower:            callerPathSessionRule,
	routing.CallerSubscriptionRemover: callerSubscriptionRemoverRule,
	routing.CallerProjectRepositoryReader: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.listedServiceAccount(), false)
	},
	routing.CallerAccessAccount: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.listedServiceAccount(), true)
	},
	routing.CallerSessionMoveConsumer: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.listedServiceAccount(), true)
	},
	routing.CallerBoxSession: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		credential := call.Credential()
		box := call.actor.Kind == "session" && call.actor.Proven && call.actor.Owner != nil && model.CanonicalLogin(*call.actor.Owner) != "" && call.actor.ID != "" &&
			credential.Session == call.actor.ID && credential.BoxMachine != "" && !credential.Delegated && !credential.PersonPod &&
			call.Holds(model.ScopePerson)
		return callerExpect(box, true)
	},
	routing.CallerServiceAlone: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		credential := call.Credential()
		service := call.actor.Service != nil && *call.actor.Service != "" && call.actor.Owner == nil && call.actor.Credential != nil &&
			(credential.ServiceAccount || credential.ProjectScope == cipheroauth.ProjectScopeNamed && len(credential.Projects) == 0)
		return callerExpect(service, false)
	},
	routing.CallerUnscoped: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.Project() == "", false)
	},
	routing.CallerProjectController: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		if _, writes := call.Writer(); !call.human && !writes {
			return callerRefusesLate
		}
		key := call.path["key"]
		daemon := call.proves() == core.LegionDaemonSessionPrefixForTest+key && call.actor.Proven && call.Project() == key &&
			call.Holds(model.ScopeLegionStatus)
		return callerExpect(call.Holds(model.ScopePerson) || daemon, true)
	},
	routing.CallerIssueCreator: func(w *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(!w.Server.IssueCreateScope || call.Holds(model.ScopePerson) || call.Holds(model.ScopeIssueCreate), false)
	},
	routing.CallerStepWriter: func(w *callerfixture.CallerWorld, mount callerfixture.CallerMount, call callerCall) callerAdmission {
		if call.Holds(model.ScopePerson) {
			return callerAdmits
		}
		return callerDaemonRule(w, mount, call)
	},
	routing.CallerProjectDaemon: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		key := call.path["key"]
		daemon := !call.Holds(model.ScopePerson) && call.proves() == core.LegionDaemonSessionPrefixForTest+key && call.actor.Proven &&
			call.Project() == key && call.Holds(model.ScopeLegionStatus)
		return callerExpect(daemon, true)
	},
	routing.CallerPageOrBrokerToken: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		credential := call.Credential()
		limited := credential.ReadOnly || credential.ResultsOnly || credential.ApproveOnly || credential.Delegated
		personal := !call.human && !call.dpop && credential.TokenID != "" && credential.Holds(model.ScopePerson) &&
			credential.Cut.IsZero() && !credential.ResultsOnly && !credential.ApproveOnly
		return callerExpect(call.human || call.dpop && !limited || personal, false)
	},
	routing.CallerExclusionRosterReader: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		credential, reader := call.Credential(), callerfixture.CallerExclusionRosterReaders[call.path["key"]]
		listed := reader != "" && call.actor.Owner == nil && call.actor.Service != nil && *call.actor.Service == reader &&
			credential.ReadOnly && !credential.ServiceAccount && credential.ProjectScope == cipheroauth.ProjectScopeNone &&
			credential.Session == reader
		return callerExpect(listed, true)
	},
	routing.CallerReportSession: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.provesReportSession(), true)
	},
	routing.CallerReportDaemon: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		project, _, _ := strings.Cut(call.path["key"], "-")
		return callerExpect(call.provesReportSession() && !call.Holds(model.ScopePerson) && call.Holds(model.ScopeLegionStatus) &&
			call.proves() == core.LegionDaemonSessionPrefixForTest+project && call.Project() == project, true)
	},
	routing.CallerNamedSession: func(_ *callerfixture.CallerWorld, mount callerfixture.CallerMount, call callerCall) callerAdmission {
		if call.human {
			return callerRefusesLate
		}
		session := call.proves()
		if session == "" {
			session = call.path["session_id"]
			if writer, ok := call.Writer(); ok && mount.Method != http.MethodGet {
				session = writer
			}
		}
		return callerExpect(session == call.path["session_id"], true)
	},
	routing.CallerIssuePlan: func(w *callerfixture.CallerWorld, mount callerfixture.CallerMount, call callerCall) callerAdmission {
		if mount.Name() != internalPlanWrite || call.Holds(model.ScopePerson) {
			return callerDaemonRule(w, mount, call)
		}
		project, _, _ := strings.Cut(call.path["key"], "-")
		return callerExpect(call.provesProjectDaemon(project), true)
	},
	routing.CallerTaskExecutionDaemon: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.provesProjectDaemon(call.Project()), true)
	},
	routing.CallerIssueCloser: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		project, _, _ := strings.Cut(call.path["key"], "-")
		credential := call.Credential()
		return callerExpect(credential.IsPerson() || call.provesProjectDaemon(project), true)
	},
	routing.CallerTaskRelease: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		project, _, _ := strings.Cut(call.path["key"], "-")
		return callerExpect(call.human && call.actor.Kind == "user" || call.provesProjectDaemon(project), true)
	},
	routing.CallerAdmin:        callerAdminRule,
	routing.CallerAdminApprove: callerAdminRule,
	routing.CallerSettings: func(*callerfixture.CallerWorld, callerfixture.CallerMount, callerCall) callerAdmission {
		return callerAdmits
	},
	routing.CallerSettingsOrController: func(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
		return callerExpect(call.Holds(model.ScopeSettings), true)
	},
}

func (call callerCall) provesReportSession() bool {
	credential := call.Credential()
	return call.proves() != "" && call.actor.Proven && !credential.Delegated && credential.Session == call.actor.ID
}

func (call callerCall) provesProjectDaemon(project string) bool {
	return project != "" && call.proves() == core.LegionDaemonSessionPrefixForTest+project && call.Project() == project &&
		call.provesReportSession() && !call.Holds(model.ScopePerson) && call.Holds(model.ScopeLegionStatus)
}

func callerAdminRule(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
	return callerExpect(call.human && !call.viewer.Restricted && slices.Contains(callerfixture.CallerAdmins, call.viewer.Person), true)
}

func callerSignedRunRule(w *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
	allowed := false
	switch w.Deps.Identity.(type) {
	case identity.CookieIdentity, identity.IAPIdentity, identity.HeaderIdentity:
		allowed = call.human && (call.actor.Act == nil || call.actor.Act.Agent != model.ActAgentCommandBar)
	}
	return callerExpect(allowed, true)
}

func callerExpect(admits, late bool) callerAdmission {
	switch {
	case admits:
		return callerAdmits
	case late:
		return callerRefusesLate
	}
	return callerRefusesEarly
}

func callerDaemonRule(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
	if call.Holds(model.ScopePerson) {
		return callerRefusesEarly
	}
	writer, ok := call.Writer()
	if !ok {
		return callerRefusesLate
	}
	project, _, _ := strings.Cut(call.path["key"], "-")
	proved := call.proves()
	switch {
	case writer == core.LegionDaemonSessionPrefixForTest+project && proved != "":
		return callerExpect(writer == proved && call.Holds(model.ScopeLegionStatus), true)
	case writer == core.LegionDaemonSessionPrefixForTest+project:
		return callerExpect(call.actor.Owner == nil, true)
	case strings.HasPrefix(writer, core.LegionDaemonSessionPrefixForTest):
		return callerExpect(proved == writer && call.Project() == strings.TrimPrefix(writer, core.LegionDaemonSessionPrefixForTest) &&
			call.Holds(model.ScopeLegionStatus), true)
	}
	return callerRefusesLate
}

func callerPathSessionRule(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
	if call.human || call.Holds(model.ScopePerson) {
		return callerAdmits
	}
	writer, ok := call.proves(), true
	if writer == "" {
		writer, ok = call.Writer()
	}
	return callerExpect(!ok || writer == strings.TrimSpace(call.path["session_id"]), true)
}

func callerSubscriptionRemoverRule(_ *callerfixture.CallerWorld, _ callerfixture.CallerMount, call callerCall) callerAdmission {
	if call.human || call.Holds(model.ScopePerson) {
		return callerAdmits
	}
	if key, issue := call.path["key"]; issue {
		project, _, _ := strings.Cut(key, "-")
		if !call.viewer.Reads(project) {
			return callerRefusesLate
		}
	}
	writer, ok := call.Writer()
	return callerExpect(ok && call.proves() != "" && writer == call.path["session_id"], true)
}
