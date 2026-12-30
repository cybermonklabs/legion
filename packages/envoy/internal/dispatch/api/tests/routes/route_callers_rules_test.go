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

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (w *callerWorld) hidesTarget(t *testing.T, mount callerMount, presented *http.Request, call callerCall) bool {
	t.Helper()
	if mount.socket || access.SeesEveryRow(call.viewer) {
		return false
	}
	asked := presented.Clone(presented.Context())
	for name, value := range call.path {
		asked.SetPathValue(name, value)
	}
	if mount.rule().Kind == core.CallerResultSupersession {
		read, _ := w.served.SightOf(core.ProjectPathResultForTest)
		found, sees, err := read(asof.WithoutCut(presented.Context()), w.database.Pool, asked, call.viewer)
		if err != nil {
			t.Fatalf("read whether %s's caller sees the result its path names: %v", mount.Name(), err)
		}
		return !found || !sees
	}
	hides, _ := api.ServerSeenTargetOfForTest(w.served, mount.route, nil)
	if hides == nil {
		return false
	}
	hidden, err := hides(asof.WithoutCut(presented.Context()), w.database.Pool, asked, call.viewer)
	if err != nil {
		t.Fatalf("read whether %s's caller sees what its path names: %v", mount.Name(), err)
	}
	return hidden
}

// seesTarget reads whether the caller sees the row its path names, through the sight statement
// the server itself reads in callerReadsRow. A gate that reads that row before it judges the
// caller, as gateResultSupersession reads the result, answers a caller that does not see it as on
// a missing row, before it reaches refuseCaller. A route whose path names no such row, and a
// socket mount, read nothing.
func (w *callerWorld) seesTarget(t *testing.T, mount callerMount, presented *http.Request, call callerCall) bool {
	t.Helper()
	if mount.socket {
		return true
	}
	read, held := w.served.SightOf(core.ProjectPathOf(mount.route.ProjectOf, mount.route.Pattern))
	if !held {
		return true
	}
	viewer := call.viewer
	if access.SeesEveryRow(viewer) {
		viewer = *model.ServerViewer
	}
	asked := presented.Clone(presented.Context())
	for name, value := range call.path {
		asked.SetPathValue(name, value)
	}
	found, sees, err := read(asof.WithoutCut(asked.Context()), w.database.Pool, asked, viewer)
	if err != nil {
		t.Fatalf("read whether %s's caller sees the row its path names: %v", mount.Name(), err)
	}
	return found && sees
}

func (w *callerWorld) callOf(t *testing.T, mount callerMount, kind capturedCaller, send callerSend, target callerTarget) (callerCall, bool) {
	t.Helper()
	presented := kind.present(t, w, send.rekeyed(), target)
	var (
		actor model.Actor
		human bool
		err   error
	)
	resolve := func(_ http.ResponseWriter, r *http.Request) {
		actor, human, err = api.ServerOptionalActorForTest(w.served, r)
	}
	if mount.socket {
		resolve(nil, presented)
	} else {
		api.WithMountedRouteForTest(mount.route, core.LoneCRWarnerForTest{}, resolve)(httptest.NewRecorder(), presented)
	}
	if err != nil {
		return callerCall{}, false
	}
	viewer, err := api.ServerViewerAtForTest(w.served, presented.Context(), actor)
	if err != nil {
		t.Fatalf("read what %s sees on %s: %v", kind.id, mount.Name(), err)
	}
	call := callerCall{actor: actor, human: human, viewer: viewer, path: mount.pathValues(send.target)}
	_, call.dpop = ciphertoken.Presented(presented)
	call.hidden = w.hidesTarget(t, mount, presented, call)
	call.seesTarget = w.seesTarget(t, mount, presented, call)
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

func (call callerCall) admission(w *callerWorld, mount callerMount) callerAdmission {
	if rule, stated := callerRuleTable[mount.rule().Kind]; stated {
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
	seesTarget            bool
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
		slices.Contains(callerProjectRepositoryReaders, core.ServiceSubject{Issuer: credential.ServiceAccountIssuer, Subject: *call.actor.Service})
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

var callerRuleTable = map[core.CallerKindForTest]func(w *callerWorld, mount callerMount, call callerCall) callerAdmission{
	core.CallerNoneForTest:          func(*callerWorld, callerMount, callerCall) callerAdmission { return callerAdmits },
	core.CallerSignedInForTest:      func(*callerWorld, callerMount, callerCall) callerAdmission { return callerAdmits },
	core.CallerPersonForTest:        func(*callerWorld, callerMount, callerCall) callerAdmission { return callerAdmits },
	core.CallerPersonApproveForTest: func(*callerWorld, callerMount, callerCall) callerAdmission { return callerAdmits },
	core.CallerSignInPersonForTest:  callerSignedRunRule,
	core.CallerSignInApproveForTest: callerSignedRunRule,
	core.CallerThePersonForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(!call.Credential().PersonPod, false)
	},
	core.CallerPersonalCredentialForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential := call.Credential()
		personal := !call.human && credential.TokenID != "" && call.actor.Owner != nil &&
			(call.actor.Act == nil || call.actor.Act.Agent != model.ActAgentCommandBar)
		return callerExpect(personal && credential.Holds(model.ScopePerson), true)
	},
	core.CallerBearerForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(!call.human, false)
	},
	core.CallerBrowserForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.human, false)
	},
	core.CallerBrowserSignInForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.human, false)
	},
	core.CallerPrivacyStoreForTest: func(w *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential := call.Credential()
		if call.actor.Service == nil || call.actor.Owner != nil || !credential.ServiceAccount {
			return callerRefusesLate
		}
		listed := w.deps.PrivacyStores[core.ServiceSubject{Issuer: credential.ServiceAccountIssuer, Subject: *call.actor.Service}]
		named, names := call.path["store"]
		return callerExpect(listed != "" && (!names || named == listed), true)
	},
	core.CallerProvenSessionForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.dpop && call.actor.Kind == "session" && call.actor.Proven && call.actor.ID != "", true)
	},
	core.CallerResultSupersession: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		// gateResultSupersession calls requireResultV2 before it judges the caller, so a caller
		// that does not see the result is answered as on a missing one, whatever its credential
		// proves. It then calls refuseCaller for a caller that signs in at no browser and proves
		// no session of its own, and writeError for one that proved its session and whose body
		// attests to legacy branches. A person at a browser may attest.
		session := call.dpop && call.proves() != "" && call.actor.Proven && !call.attestsLegacyBranches
		return callerExpect(call.seesTarget && (call.human || session), true)
	},
	core.CallerWorkflowWaitSessionForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		session := call.proves()
		credential := call.Credential()
		return callerExpect(call.dpop && call.actor.Proven && session != "" && credential.Session == session && !credential.Delegated, true)
	},
	core.CallerOwnSessionForTest: func(_ *callerWorld, mount callerMount, call callerCall) callerAdmission {
		proved := call.proves()
		switch {
		case proved != "" && call.path["session_id"] != proved:
			return callerRefusesEarly
		case proved != "" && !core.ApiRouteDecodedForTest(mount.route) && call.json:
			if _, ok := call.Writer(); !ok {
				return callerRefusesLate
			}
		}
		return callerAdmits
	},
	core.CallerLegionDaemonForTest:     callerDaemonRule,
	core.CallerRoleHolderDaemonForTest: callerDaemonRule,
	core.CallerNoticeDaemonForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		project := call.Project()
		return callerExpect(project != "" && call.proves() == core.LegionDaemonSessionPrefixForTest+project, false)
	},
	core.CallerResultsTokenForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.Credential().ResultsOnly && call.Credential().CI != nil, true)
	},
	core.CallerAuthorForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		recorded := call.actor.Recorded()
		author := recorded.Owner != nil && *recorded.Owner != "" || recorded.Kind == "user" && recorded.ID != "" ||
			recorded.ID != "" && (recorded.Kind != "session" || recorded.Proven) || recorded.Service != nil && *recorded.Service != ""
		return callerExpect(author, false)
	},
	core.CallerFollowerForTest:            callerPathSessionRule,
	core.CallerSubscriptionRemoverForTest: callerSubscriptionRemoverRule,
	core.CallerProjectRepositoryReaderForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.listedServiceAccount(), false)
	},
	core.CallerAccessAccountForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.listedServiceAccount(), true)
	},
	core.CallerSessionMoveConsumerForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.listedServiceAccount(), true)
	},
	core.CallerBoxSessionForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential := call.Credential()
		box := call.actor.Kind == "session" && call.actor.Proven && call.actor.Owner != nil && model.CanonicalLogin(*call.actor.Owner) != "" && call.actor.ID != "" &&
			credential.Session == call.actor.ID && credential.BoxMachine != "" && !credential.Delegated && !credential.PersonPod &&
			call.Holds(model.ScopePerson)
		return callerExpect(box, true)
	},
	core.CallerServiceAloneForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential := call.Credential()
		service := call.actor.Service != nil && *call.actor.Service != "" && call.actor.Owner == nil && call.actor.Credential != nil &&
			(credential.ServiceAccount || credential.ProjectScope == ciphertoken.ProjectScopeNamed && len(credential.Projects) == 0)
		return callerExpect(service, false)
	},
	core.CallerUnscopedForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.Project() == "", false)
	},
	core.CallerProjectControllerForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		if _, writes := call.Writer(); !call.human && !writes {
			return callerRefusesLate
		}
		key := call.path["key"]
		daemon := call.proves() == core.LegionDaemonSessionPrefixForTest+key && call.actor.Proven && call.Project() == key &&
			call.Holds(model.ScopeLegionStatus)
		return callerExpect(call.Holds(model.ScopePerson) || daemon, true)
	},
	core.CallerIssueCreatorForTest: func(w *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(!w.server.issueCreateScope || call.Holds(model.ScopePerson) || call.Holds(model.ScopeIssueCreate), false)
	},
	core.CallerStepWriterForTest: func(w *callerWorld, mount callerMount, call callerCall) callerAdmission {
		if call.Holds(model.ScopePerson) {
			return callerAdmits
		}
		return callerDaemonRule(w, mount, call)
	},
	core.CallerProjectDaemonForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		key := call.path["key"]
		daemon := !call.Holds(model.ScopePerson) && call.proves() == core.LegionDaemonSessionPrefixForTest+key && call.actor.Proven &&
			call.Project() == key && call.Holds(model.ScopeLegionStatus)
		return callerExpect(daemon, true)
	},
	core.CallerPageOrBrokerTokenForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential := call.Credential()
		limited := credential.ReadOnly || credential.ResultsOnly || credential.ApproveOnly || credential.Delegated
		personal := !call.human && !call.dpop && credential.TokenID != "" && credential.Holds(model.ScopePerson) &&
			credential.Cut.IsZero() && !credential.ResultsOnly && !credential.ApproveOnly
		return callerExpect(call.human || call.dpop && !limited || personal, false)
	},
	core.CallerExclusionRosterReaderForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		credential, reader := call.Credential(), callerExclusionRosterReaders[call.path["key"]]
		listed := reader != "" && call.actor.Owner == nil && call.actor.Service != nil && *call.actor.Service == reader &&
			credential.ReadOnly && !credential.ServiceAccount && credential.ProjectScope == ciphertoken.ProjectScopeNone &&
			credential.Session == reader
		return callerExpect(listed, true)
	},
	core.CallerReportSessionForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.provesReportSession(), true)
	},
	core.CallerReportDaemonForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		project, _, _ := strings.Cut(call.path["key"], "-")
		return callerExpect(call.provesReportSession() && !call.Holds(model.ScopePerson) && call.Holds(model.ScopeLegionStatus) &&
			call.proves() == core.LegionDaemonSessionPrefixForTest+project && call.Project() == project, true)
	},
	core.CallerNamedSessionForTest: func(_ *callerWorld, mount callerMount, call callerCall) callerAdmission {
		if call.human {
			return callerRefusesLate
		}
		session := call.proves()
		if session == "" {
			session = call.path["session_id"]
			if writer, ok := call.Writer(); ok && mount.method != http.MethodGet {
				session = writer
			}
		}
		return callerExpect(session == call.path["session_id"], true)
	},
	core.CallerIssuePlanForTest: callerDaemonRule,
	core.CallerTaskExecutionDaemonForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		return callerExpect(call.provesProjectDaemon(call.Project()), true)
	},
	core.CallerIssueCloserForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		project, _, _ := strings.Cut(call.path["key"], "-")
		credential := call.Credential()
		// gateIssueCloser calls refuseCaller for a credential that is neither a person's nor a
		// session's, then requestWriter(r, nil), which reads no actor from the body: a bearer
		// that holds person and proves no session of its own is answered for its actor's kind.
		// With no reason it calls refuseCaller again for a caller that is no person and proves
		// no project daemon. A reason reaches prepareIssueClose, whose request.authorize reads
		// stored authority, and the close fixture of this sweep sends no reason.
		named := call.human || call.proves() != ""
		return callerExpect((credential.IsPerson() || call.provesProjectDaemon(project)) && named, true)
	},
	core.CallerTaskReleaseForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
		project, _, _ := strings.Cut(call.path["key"], "-")
		return callerExpect(call.human && call.actor.Kind == "user" || call.provesProjectDaemon(project), true)
	},
	core.CallerAdminForTest:        callerAdminRule,
	core.CallerAdminApproveForTest: callerAdminRule,
	core.CallerSettingsForTest:     func(*callerWorld, callerMount, callerCall) callerAdmission { return callerAdmits },
	core.CallerSettingsOrControllerForTest: func(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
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

func callerAdminRule(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
	return callerExpect(call.human && !call.viewer.Restricted && slices.Contains(callerAdmins, call.viewer.Person), true)
}

func callerSignedRunRule(w *callerWorld, _ callerMount, call callerCall) callerAdmission {
	allowed := false
	switch w.deps.Identity.(type) {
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

func callerDaemonRule(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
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

func callerPathSessionRule(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
	if call.human || call.Holds(model.ScopePerson) {
		return callerAdmits
	}
	writer, ok := call.proves(), true
	if writer == "" {
		writer, ok = call.Writer()
	}
	return callerExpect(!ok || writer == strings.TrimSpace(call.path["session_id"]), true)
}

func callerSubscriptionRemoverRule(_ *callerWorld, _ callerMount, call callerCall) callerAdmission {
	if call.human || call.Holds(model.ScopePerson) {
		return callerAdmits
	}
	if key, issue := call.path["key"]; issue {
		project, _, _ := strings.Cut(key, "-")
		if !core.ViewerReadsForTest(call.viewer, project) {
			return callerRefusesLate
		}
	}
	writer, ok := call.Writer()
	return callerExpect(ok && call.proves() != "" && writer == call.path["session_id"], true)
}
