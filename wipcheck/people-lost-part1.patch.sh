diff --git a/packages/envoy/internal/dispatch/api/bridge_access_testhooks.go b/packages/envoy/internal/dispatch/api/bridge_access_testhooks.go
index 8dcb963b2dc..621cf0f2246 100644
--- a/packages/envoy/internal/dispatch/api/bridge_access_testhooks.go
+++ b/packages/envoy/internal/dispatch/api/bridge_access_testhooks.go
@@ -6,6 +6,7 @@ import (
 	"context"
 	"sync/atomic"
 
+	"github.com/sjawhar/envoy/internal/dispatch/api/core"
 	"github.com/sjawhar/envoy/internal/dispatch/auth"
 	"github.com/sjawhar/envoy/internal/dispatch/model"
 )
@@ -49,9 +50,13 @@ func PremortemCheckNodeOfForTest(v premortemCheck) model.GraphNode { return v.no
 
 var PremortemChecksForTest = premortemChecks
 
-var RefuseRetractionOfUncoveredCheckForTest = refuseRetractionOfUncoveredCheck
+func RefuseRetractionOfUncoveredCheckForTest(ctx context.Context, q core.Queryer, caller, checkIssue string) error {
+	return refuseRetractionOfUncoveredCheck(ctx, q, core.TiedTo(caller), checkIssue)
+}
 
-var RefuseUncoveredCheckForTest = refuseUncoveredCheck
+func RefuseUncoveredCheckForTest(ctx context.Context, q core.Queryer, caller, checkIssue, check string) error {
+	return refuseUncoveredCheck(ctx, q, core.TiedTo(caller), checkIssue, check)
+}
 
 var RegisterAuthSecondsForTest = registerAuthSeconds
 
diff --git a/packages/envoy/internal/dispatch/api/bridge_rest_testhooks.go b/packages/envoy/internal/dispatch/api/bridge_rest_testhooks.go
index df1f51d1202..e915da6516e 100644
--- a/packages/envoy/internal/dispatch/api/bridge_rest_testhooks.go
+++ b/packages/envoy/internal/dispatch/api/bridge_rest_testhooks.go
@@ -255,7 +255,10 @@ var ServerBearerSessionActorForTest = (*server).BearerSessionActor
 var ServerCallerPrincipalForTest = (*server).callerPrincipal
 
 func ServerCallerProjectFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
-	return v.CallerProject
+	return func(r *http.Request) (string, bool, error) {
+		tie, err := v.CallerProject(r)
+		return tie.Key(), tie.Tied(), err
+	}
 }
 
 func ServerCallerSessionFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
diff --git a/packages/envoy/internal/dispatch/api/capability_judge.go b/packages/envoy/internal/dispatch/api/capability_judge.go
index 1d2655999db..54f4aa3624d 100644
--- a/packages/envoy/internal/dispatch/api/capability_judge.go
+++ b/packages/envoy/internal/dispatch/api/capability_judge.go
@@ -245,8 +245,8 @@ func (s *server) judgeSight(ctx context.Context, q core.Queryer, caller core.Rul
 	if !sightHoldsNoRow(route.Sight) {
 		ctx = core.WithHeldViewer(ctx, caller.Viewer)
 	}
-	if !holdsEveryCaller(route) && caller.Project != "" {
-		holdListedProject(ctx, caller.Viewer, caller.Project)
+	if !holdsEveryCaller(route) && caller.Project.Tied() {
+		holdListedProject(ctx, caller.Viewer, caller.Project.Key())
 		return layerJudgement{marked: ctx}, nil
 	}
 	if route.IDs != nil && route.IDs.Kind == "comment" {
diff --git a/packages/envoy/internal/dispatch/api/capability_judges_records.go b/packages/envoy/internal/dispatch/api/capability_judges_records.go
index 6ff498b7209..6e34f988494 100644
--- a/packages/envoy/internal/dispatch/api/capability_judges_records.go
+++ b/packages/envoy/internal/dispatch/api/capability_judges_records.go
@@ -215,7 +215,7 @@ func resultIndexAtCall(err error) (*core.RuleAtCall, error) {
 }
 
 func (s *server) resolveResultCheckForStep(ctx context.Context, q core.Queryer, caller core.RuleCaller, key, value string) (resolvedCheck, error) {
-	if caller.Project == "" || caller.Viewer.Reads(caller.Project) {
+	if !caller.Project.Tied() || caller.Viewer.Reads(caller.Project.Key()) {
 		return s.resolveCheckRows(ctx, q, key, caller.Project, value)
 	}
 	read, readErr := s.resolveCheckRows(core.WithHeldViewer(ctx, caller.Viewer), q, key, caller.Project, value)
diff --git a/packages/envoy/internal/dispatch/api/controller_rule.go b/packages/envoy/internal/dispatch/api/controller_rule.go
index bf0a597ce95..75751f477d9 100644
--- a/packages/envoy/internal/dispatch/api/controller_rule.go
+++ b/packages/envoy/internal/dispatch/api/controller_rule.go
@@ -48,11 +48,7 @@ func (s *server) controllerAdmissionFor(ctx context.Context, q core.Queryer, rou
 	if err != nil || project == "" {
 		return controllerAdmission{}, false, err
 	}
-	listed := ""
-	if caller.Project != nil {
-		listed = *caller.Project
-	}
-	role, err := core.ControllerRole(ctx, q, core.IssueWriter{Actor: caller, Credential: caller.Credential, CallerProject: listed}, project)
+	role, err := core.ControllerRole(ctx, q, core.IssueWriter{Actor: caller, Credential: caller.Credential, CallerProject: core.TieOf(caller)}, project)
 	if err != nil || role == "" {
 		return controllerAdmission{}, false, err
 	}
diff --git a/packages/envoy/internal/dispatch/api/core/bridge_access_testhooks.go b/packages/envoy/internal/dispatch/api/core/bridge_access_testhooks.go
index d17d6db8fd5..2a0ad362a7f 100644
--- a/packages/envoy/internal/dispatch/api/core/bridge_access_testhooks.go
+++ b/packages/envoy/internal/dispatch/api/core/bridge_access_testhooks.go
@@ -4,11 +4,14 @@ package core
 
 import (
 	"container/list"
+	"context"
 
 	"sync"
 
 	"time"
 
+	"github.com/jackc/pgx/v5"
+
 	"github.com/sjawhar/envoy/internal/metrics"
 )
 
@@ -161,7 +164,9 @@ type ParentStatusConflictIssueForTest = parentStatusConflictIssue
 
 var ProjectKeptIssueKeysForTest = ProjectKeptIssueKeys
 
-var ReadCreateParentForTest = readCreateParent
+func ReadCreateParentForTest(ctx context.Context, q Queryer, caller, parent string) (string, *string, error) {
+	return readCreateParent(ctx, q, TiedTo(caller), parent)
+}
 
 var ReadNoHistoryForTest = ReadNoHistory
 
@@ -217,10 +222,14 @@ var SpecFormRefusalHeldToForTest = (*specFormRefusal).heldTo
 
 var SpecFormResultSummaryForForTest = specFormResult.SummaryFor
 
-var ValidateIssueParentForTest = validateIssueParent
+func ValidateIssueParentForTest(ctx context.Context, q Queryer, key, caller, parent string) error {
+	return validateIssueParent(ctx, q, key, TiedTo(caller), parent)
+}
 
 var VerifyServiceTokenForTest = verifyServiceToken
 
-var WriteBlockedByForTest = writeBlockedBy
+func WriteBlockedByForTest(ctx context.Context, tx pgx.Tx, issue, project, caller string, waits IssueWaitsInput) error {
+	return writeBlockedBy(ctx, tx, issue, project, TiedTo(caller), waits)
+}
 
 type WriteScopeForTest = writeScope
diff --git a/packages/envoy/internal/dispatch/api/core/bridge_legion_testhooks.go b/packages/envoy/internal/dispatch/api/core/bridge_legion_testhooks.go
index 1c18d431e50..42d8efda8fc 100644
--- a/packages/envoy/internal/dispatch/api/core/bridge_legion_testhooks.go
+++ b/packages/envoy/internal/dispatch/api/core/bridge_legion_testhooks.go
@@ -3,6 +3,8 @@
 package core
 
 import (
+	"context"
+
 	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
 
 	"github.com/sjawhar/envoy/internal/dispatch/model"
@@ -62,7 +64,9 @@ var ReadTaskPlanHolderForTest = ReadTaskPlanHolder
 
 const ReportSessionRefusalForTest = reportSessionRefusal
 
-var TaskDependencyContextForTest = TaskDependencyContext
+func TaskDependencyContextForTest(ctx context.Context, callerProject string) context.Context {
+	return TaskDependencyContext(ctx, TiedTo(callerProject))
+}
 
 const TelemetryNotConfiguredForTest = telemetryNotConfigured
 
diff --git a/packages/envoy/internal/dispatch/api/core/bridge_shared_testhooks.go b/packages/envoy/internal/dispatch/api/core/bridge_shared_testhooks.go
index 2507c8393ba..4a00dfe52d8 100644
--- a/packages/envoy/internal/dispatch/api/core/bridge_shared_testhooks.go
+++ b/packages/envoy/internal/dispatch/api/core/bridge_shared_testhooks.go
@@ -15,6 +15,7 @@ import (
 	pgx "github.com/jackc/pgx/v5"
 
 	"github.com/sjawhar/envoy/dispatchwire"
+	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
 	"github.com/sjawhar/envoy/internal/dispatch/asof"
 	"github.com/sjawhar/envoy/internal/dispatch/delivery"
 	"github.com/sjawhar/envoy/internal/dispatch/duty"
@@ -831,7 +832,9 @@ const OptionIncludeChildrenForTest = OptionIncludeChildren
 
 const OptionUnlinkChildrenForTest = OptionUnlinkChildren
 
-var OutsideProjectScopeErrorForTest = OutsideProjectScopeError
+func OutsideProjectScopeErrorForTest(covers string) *apicode.Refused {
+	return OutsideProjectScopeError(TiedTo(covers))
+}
 
 var OwnerEventForTest = Owner.Event
 
diff --git a/packages/envoy/internal/dispatch/api/core/delegation_policy.go b/packages/envoy/internal/dispatch/api/core/delegation_policy.go
index 4a7b5c9f197..9e4dbc60e4c 100644
--- a/packages/envoy/internal/dispatch/api/core/delegation_policy.go
+++ b/packages/envoy/internal/dispatch/api/core/delegation_policy.go
@@ -126,7 +126,7 @@ func DelegationRefusal(reason string) *apicode.Refused {
 		"this credential is a delegation-only token: it may read as its session and write only text answers and thread resolutions in its own project, or reply to its own delivered conversation; %s", reason)
 }
 
-func OutsideScopeRefusal(callerProject string, delegatedWrite bool) *apicode.Refused {
+func OutsideScopeRefusal(callerProject ProjectTie, delegatedWrite bool) *apicode.Refused {
 	if delegatedWrite {
 		return DelegationRefusal("this write does not resolve within the delegated project")
 	}
diff --git a/packages/envoy/internal/dispatch/api/core/hidden_rows.go b/packages/envoy/internal/dispatch/api/core/hidden_rows.go
index 55a30c57505..fa66762d5a9 100644
--- a/packages/envoy/internal/dispatch/api/core/hidden_rows.go
+++ b/packages/envoy/internal/dispatch/api/core/hidden_rows.go
@@ -61,11 +61,11 @@ func ReadCallerRow(ctx context.Context, q Queryer, of ProjectPathForAPI, path Pa
 }
 
 func (s *Server) hiddenRowRefusal(r *http.Request, missing error) error {
-	covers, scoped, err := s.CallerProject(r)
+	covers, err := s.CallerProject(r)
 	if err != nil {
 		return err
 	}
-	if !scoped {
+	if !covers.Tied() {
 		return missing
 	}
 	delegated, err := DelegatedCaller(r)
diff --git a/packages/envoy/internal/dispatch/api/core/issue_create.go b/packages/envoy/internal/dispatch/api/core/issue_create.go
index c431c2b7caa..3ad8337f991 100644
--- a/packages/envoy/internal/dispatch/api/core/issue_create.go
+++ b/packages/envoy/internal/dispatch/api/core/issue_create.go
@@ -649,13 +649,13 @@ func (s *Server) CreateIssueFrom(w http.ResponseWriter, r *http.Request, input C
 }
 
 // readCreateParent reads, under a create's locks, the parent that the create names: the project
-// of that issue and its assignee. A parent may be an issue of any project. caller is the one
-// project the request's credential names, empty for a credential that names none. A parent that
+// of that issue and its assignee. A parent may be an issue of any project. caller is the
+// project that the request's credential is bound to. A parent that
 // no issue holds answers parentNotFound. A credential that names one project is asked about the
 // parent again here, under the locks, as the lock step asked before them
 // (lockIssueDependencyWrite), and this read is the final check. A parent of a private project
 // that the credential does not name answers parentNotFound too, as a parent that does not exist.
-func readCreateParent(ctx context.Context, q Queryer, caller, parent string) (string, *string, error) {
+func readCreateParent(ctx context.Context, q Queryer, caller ProjectTie, parent string) (string, *string, error) {
 	var project string
 	var assignee *string
 	var private bool
@@ -671,7 +671,7 @@ func readCreateParent(ctx context.Context, q Queryer, caller, parent string) (st
 	if err != nil {
 		return "", nil, err
 	}
-	if caller != "" && !access.CredentialCovers(ListedCredential(ctx, caller), project, private) {
+	if caller.Tied() && !access.CredentialCovers(ListedCredential(ctx, caller), project, private) {
 		return "", nil, parentNotFound(parent)
 	}
 	return project, assignee, nil
diff --git a/packages/envoy/internal/dispatch/api/core/issue_create_read.go b/packages/envoy/internal/dispatch/api/core/issue_create_read.go
index 453f657d947..fbf630f928b 100644
--- a/packages/envoy/internal/dispatch/api/core/issue_create_read.go
+++ b/packages/envoy/internal/dispatch/api/core/issue_create_read.go
@@ -69,12 +69,12 @@ func (s *Server) readIssueCreate(ctx context.Context, q Queryer, caller IssueWri
 				return issueCreate{}, err
 			}
 		}
-		if callerProject != "" {
+		if callerProject.Tied() {
 			private, found, err := ProjectVisibility(ctx, q, input.Project)
 			if err != nil {
 				return issueCreate{}, err
 			}
-			credential := access.Credential{Listed: []string{callerProject}, Restricted: viewer.Restricted}
+			credential := callerProject.Credential(viewer.Restricted)
 			if !found || !access.CredentialCovers(credential, input.Project, private) {
 				return issueCreate{}, pgx.ErrNoRows
 			}
@@ -83,7 +83,7 @@ func (s *Server) readIssueCreate(ctx context.Context, q Queryer, caller IssueWri
 			return issueCreate{}, pgx.ErrNoRows
 		}
 	}
-	if (callerProject != "" || ViewerHidesRows(ctx)) && (create.parentKey != "" || len(create.waits.targets) > 0) {
+	if (callerProject.Tied() || ViewerHidesRows(ctx)) && (create.parentKey != "" || len(create.waits.targets) > 0) {
 		if _, err := foreignDependencyTargets(ctx, q, input.Project, callerProject, create.waits, create.parentKey); err != nil {
 			return issueCreate{}, err
 		}
diff --git a/packages/envoy/internal/dispatch/api/core/issue_create_scope.go b/packages/envoy/internal/dispatch/api/core/issue_create_scope.go
index 16e9fff68c6..ad68d7ac06b 100644
--- a/packages/envoy/internal/dispatch/api/core/issue_create_scope.go
+++ b/packages/envoy/internal/dispatch/api/core/issue_create_scope.go
@@ -35,9 +35,9 @@ func refuseIssueCreateWithoutScope(on bool, writer IssueWriter, project string,
 			project + "'s outage issue only where DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS names " + project + ", and it does not")
 	case !gated && !writer.Credential.Holds(model.ScopeIssueCreate):
 		return IssueCreateScopeRefusal(IssueCreateNeitherScopeText)
-	case writer.CallerProject != "" && writer.CallerProject != project:
+	case !writer.CallerProject.Allows(project):
 		refusal := IssueCreateScopeRefusal("this credential's " + model.ScopeIssueCreate + " scope is bound to project " +
-			writer.CallerProject + " and cannot create issues in another project")
+			writer.CallerProject.Key() + " and cannot create issues in another project")
 		refusal.Input = "project"
 		return refusal
 	}
diff --git a/packages/envoy/internal/dispatch/api/core/issue_fold.go b/packages/envoy/internal/dispatch/api/core/issue_fold.go
index ae1607af258..c62fb21764a 100644
--- a/packages/envoy/internal/dispatch/api/core/issue_fold.go
+++ b/packages/envoy/internal/dispatch/api/core/issue_fold.go
@@ -63,7 +63,7 @@ func (fold issueFold) verifyTarget(ctx context.Context, q Queryer, writer IssueW
 	}
 	target := found[0]
 	if target.project == "" || !ReferenceSeen(ctx)(target.project) ||
-		(writer.CallerProject != "" && !access.CredentialCovers(ListedCredential(ctx, writer.CallerProject), target.project, target.private)) {
+		(writer.CallerProject.Tied() && !access.CredentialCovers(ListedCredential(ctx, writer.CallerProject), target.project, target.private)) {
 		return Errorf(apicode.InvalidIssue, "fold target %s not found", fold.target)
 	}
 	return nil
@@ -77,7 +77,7 @@ func (fold issueFold) mark(actor model.Actor) *model.IssueCloseMark {
 func authorizeChildFold(ctx context.Context, q Queryer, writer IssueWriter, step IssueWriteStep) (statusAuthorization, error) {
 	refusal := fmt.Sprintf("%s stays %s: folding a child needs the current parent's proven architect.", step.Key, step.StatusBefore)
 	if step.ParentBefore == nil || !provenFoldActor(writer) ||
-		(writer.CallerProject != "" && writer.CallerProject != step.Project) {
+		!writer.CallerProject.Allows(step.Project) {
 		return statusAuthorization{}, statusWriteRefusal(refusal)
 	}
 	scope, err := readChildStatusScope(ctx, q, step.Key, step.ParentBefore, nil, writer.Credential.Session, true)
diff --git a/packages/envoy/internal/dispatch/api/core/issue_parent.go b/packages/envoy/internal/dispatch/api/core/issue_parent.go
index 4e6f9996706..2164915f688 100644
--- a/packages/envoy/internal/dispatch/api/core/issue_parent.go
+++ b/packages/envoy/internal/dispatch/api/core/issue_parent.go
@@ -125,7 +125,7 @@ func LockDeploymentIssueDependencies(ctx context.Context, tx pgx.Tx) error {
 	return nil
 }
 
-func LockIssueDependencyWrite(ctx context.Context, tx pgx.Tx, project, caller string, waits IssueWaitsInput, parent string) error {
+func LockIssueDependencyWrite(ctx context.Context, tx pgx.Tx, project string, caller ProjectTie, waits IssueWaitsInput, parent string) error {
 	foreign, err := foreignDependencyTargets(ctx, tx, project, caller, waits, parent)
 	if err != nil {
 		return err
@@ -147,7 +147,7 @@ func LockIssueDependencyWrite(ctx context.Context, tx pgx.Tx, project, caller st
 	return LockDeploymentIssueDependencies(ctx, tx)
 }
 
-func foreignDependencyTargets(ctx context.Context, q Queryer, project, caller string, waits IssueWaitsInput, parent string) ([]dependencyKey, error) {
+func foreignDependencyTargets(ctx context.Context, q Queryer, project string, caller ProjectTie, waits IssueWaitsInput, parent string) ([]dependencyKey, error) {
 	keys := waits.targets
 	if parent != "" {
 		keys = append([]string{parent}, waits.targets...)
@@ -159,7 +159,7 @@ func foreignDependencyTargets(ctx context.Context, q Queryer, project, caller st
 	seen := ReferenceSeen(ctx)
 	credential := ListedCredential(ctx, caller)
 	unseen := func(dependency dependencyKey) bool {
-		if caller != "" && (dependency.project == "" ||
+		if caller.Tied() && (dependency.project == "" ||
 			!access.CredentialCovers(credential, dependency.project, dependency.private)) {
 			return true
 		}
@@ -336,7 +336,7 @@ func sameProjectAncestorsTerm(parent, project string) string {
 		select coalesce(array_agg(key order by depth), '{}') from chain)`
 }
 
-func validateIssueParent(ctx context.Context, q Queryer, key, caller, parent string) error {
+func validateIssueParent(ctx context.Context, q Queryer, key string, caller ProjectTie, parent string) error {
 	if parent == key {
 		return Errorf(apicode.ParentInput, "an issue cannot be its own parent")
 	}
@@ -344,7 +344,7 @@ func validateIssueParent(ctx context.Context, q Queryer, key, caller, parent str
 	if err != nil {
 		return err
 	}
-	if parentProject == "" || (caller != "" && !access.CredentialCovers(ListedCredential(ctx, caller), parentProject, parentPrivate)) {
+	if parentProject == "" || (caller.Tied() && !access.CredentialCovers(ListedCredential(ctx, caller), parentProject, parentPrivate)) {
 		return parentNotFound(parent)
 	}
 	above, err := refs.IssueAncestors(ctx, q, parent)
@@ -437,7 +437,7 @@ func (e openForeignChildrenError) body(code string) ForeignChildOpenError {
 // refuseOpenForeignChildren refuses the acceptance write of key, to retro or done, while a child of
 // another project is open: a close to done waits for each such child to be done, and a sign-off to
 // retro for each to be done or in icebox. The refusal lists the children the caller may see.
-func refuseOpenForeignChildren(ctx context.Context, q Queryer, key, project, caller, status string) error {
+func refuseOpenForeignChildren(ctx context.Context, q Queryer, key, project string, caller ProjectTie, status string) error {
 	closed := []string{"done"}
 	if status != "done" {
 		closed = append(closed, "icebox")
@@ -466,7 +466,7 @@ func refuseOpenForeignChildren(ctx context.Context, q Queryer, key, project, cal
 	return openForeignChildrenError{issue: key, children: seenForeignChildren(ctx, children, caller)}
 }
 
-func seenForeignChildren(ctx context.Context, children []foreignChildOpen, caller string) []foreignChildOpen {
+func seenForeignChildren(ctx context.Context, children []foreignChildOpen, caller ProjectTie) []foreignChildOpen {
 	projectOf := func(child foreignChildOpen) (string, bool) { return child.Project, child.private }
 	return seenByViewer(ctx, seenBy(ctx, caller, children, projectOf), projectOf)
 }
@@ -482,7 +482,7 @@ func assertParentLeavesNoDependencyCycle(ctx context.Context, tx pgx.Tx, child,
 	}, workflowstore.DependencyNode{Issue: child, Milestone: workflowstore.IssueStart})
 }
 
-func writeBlockedBy(ctx context.Context, tx pgx.Tx, issue, project, caller string, waits IssueWaitsInput) error {
+func writeBlockedBy(ctx context.Context, tx pgx.Tx, issue, project string, caller ProjectTie, waits IssueWaitsInput) error {
 	targets := waits.targets
 	if err := refuseBlockedByTargets(ctx, tx, issue, project, caller, waits); err != nil {
 		return err
@@ -509,7 +509,7 @@ func writeBlockedBy(ctx context.Context, tx pgx.Tx, issue, project, caller strin
 }
 
 // refuseBlockedByTargets refuses waits' targets, keys a write links issue to, where one is issue
-func refuseBlockedByTargets(ctx context.Context, q Queryer, issue, project, caller string, waits IssueWaitsInput) error {
+func refuseBlockedByTargets(ctx context.Context, q Queryer, issue, project string, caller ProjectTie, waits IssueWaitsInput) error {
 	targets := waits.targets
 	if slices.Contains(targets, issue) {
 		return waits.selfRefused(issue)
@@ -522,7 +522,7 @@ func refuseBlockedByTargets(ctx context.Context, q Queryer, issue, project, call
 		if targetProject == "" {
 			return waits.notFound(target)
 		}
-		if targetProject != project && caller != "" &&
+		if targetProject != project && caller.Tied() &&
 			!access.CredentialCovers(ListedCredential(ctx, caller), targetProject, targetPrivate) {
 			return waits.notFound(target)
 		}
@@ -566,7 +566,7 @@ func mergeNeeds(held, adds, removes []string) (issueNeedsChange, error) {
 }
 
 // the keys adds names alone (refuseBlockedByTargets), not the links the issue already holds: such
-func writeNeedsChange(ctx context.Context, tx pgx.Tx, issue, project, caller string, adds []string, change issueNeedsChange) error {
+func writeNeedsChange(ctx context.Context, tx pgx.Tx, issue, project string, caller ProjectTie, adds []string, change issueNeedsChange) error {
 	if err := refuseBlockedByTargets(ctx, tx, issue, project, caller, needsAddWaits(adds)); err != nil {
 		return err
 	}
diff --git a/packages/envoy/internal/dispatch/api/core/issue_patch.go b/packages/envoy/internal/dispatch/api/core/issue_patch.go
index 91cc04a303b..ebfaa296731 100644
--- a/packages/envoy/internal/dispatch/api/core/issue_patch.go
+++ b/packages/envoy/internal/dispatch/api/core/issue_patch.go
@@ -409,8 +409,8 @@ func ReadIssueWrite(ctx context.Context, q Queryer, call IssueWriteCall) (issueW
 		read.targets = needsAddWaits(read.blockerAdds)
 	}
 	callerProject := call.Writer.CallerProject
-	if (callerProject != "" || ViewerHidesRows(ctx)) && (read.parentKey != "" || len(read.targets.targets) > 0) {
-		if _, err := foreignDependencyTargets(ctx, q, callerProject, callerProject, read.targets, read.parentKey); err != nil {
+	if (callerProject.Tied() || ViewerHidesRows(ctx)) && (read.parentKey != "" || len(read.targets.targets) > 0) {
+		if _, err := foreignDependencyTargets(ctx, q, callerProject.Key(), callerProject, read.targets, read.parentKey); err != nil {
 			return issueWriteRead{}, err
 		}
 	}
diff --git a/packages/envoy/internal/dispatch/api/core/issue_role_holders.go b/packages/envoy/internal/dispatch/api/core/issue_role_holders.go
index d0799e932cc..532e342ee9f 100644
--- a/packages/envoy/internal/dispatch/api/core/issue_role_holders.go
+++ b/packages/envoy/internal/dispatch/api/core/issue_role_holders.go
@@ -90,8 +90,8 @@ func (s *Server) isIssueDaemon(r *http.Request, actor model.Actor, key string) b
 	if err != nil {
 		return false
 	}
-	named, ok, err := s.CallerProject(r)
-	return err == nil && proved && session == actor.ID && ok && named == project && s.CallerHoldsScope(r, model.ScopeLegionStatus)
+	named, err := s.CallerProject(r)
+	return err == nil && proved && session == actor.ID && named.Tied() && named.Is(project) && s.CallerHoldsScope(r, model.ScopeLegionStatus)
 }
 
 func OwnDaemonCaller(caller model.Actor, daemon string) bool {
diff --git a/packages/envoy/internal/dispatch/api/core/issue_status_rights.go b/packages/envoy/internal/dispatch/api/core/issue_status_rights.go
index eab1c0e2058..e173e923be5 100644
--- a/packages/envoy/internal/dispatch/api/core/issue_status_rights.go
+++ b/packages/envoy/internal/dispatch/api/core/issue_status_rights.go
@@ -118,7 +118,7 @@ func readChildStatusScope(ctx context.Context, q Queryer, key string, parent *st
 
 func provesManagingCloseSession(writer IssueWriter, project string) bool {
 	return writer.Actor.Proven && CredentialProvesSession(writer.Actor) && writer.Credential != nil &&
-		writer.Credential.Session == writer.Actor.ID && (writer.CallerProject == "" || writer.CallerProject == project)
+		writer.Credential.Session == writer.Actor.ID && writer.CallerProject.Allows(project)
 }
 
 // closeGuardProvenSessions is the proven-sessions gate the close guard reads the scope with. The
@@ -188,7 +188,7 @@ func (s *Server) AuthorizeManagementWrite(ctx context.Context, q Queryer, writer
 	var session string
 	var err error
 	if proven || rootDisplay || step.ParentBefore != nil || parent != nil || status == "backlog" {
-		if writer.Credential != nil && (writer.CallerProject == "" || writer.CallerProject == step.Project) {
+		if writer.Credential != nil && writer.CallerProject.Allows(step.Project) {
 			session = writer.Credential.Session
 		}
 		before, err = readChildStatusScope(ctx, q, step.Key, step.ParentBefore, nil, session, provenSessions)
diff --git a/packages/envoy/internal/dispatch/api/core/p0_scope.go b/packages/envoy/internal/dispatch/api/core/p0_scope.go
index 3c90cd47b3d..9b7f12d14d9 100644
--- a/packages/envoy/internal/dispatch/api/core/p0_scope.go
+++ b/packages/envoy/internal/dispatch/api/core/p0_scope.go
@@ -391,7 +391,7 @@ func refuseNewChildP0WithoutScope(ctx context.Context, q Queryer, writer IssueWr
 	if err != nil || !found {
 		return "", err
 	}
-	if writer.CallerProject != "" && !access.CredentialCovers(ListedCredential(ctx, writer.CallerProject), standing.project, standing.private) {
+	if writer.CallerProject.Tied() && !access.CredentialCovers(ListedCredential(ctx, writer.CallerProject), standing.project, standing.private) {
 		return "", nil
 	}
 	if !isPriorityZero(standing.resolved) {
diff --git a/packages/envoy/internal/dispatch/api/core/parent_status_rule.go b/packages/envoy/internal/dispatch/api/core/parent_status_rule.go
index 462051b6903..dfd44a51bd0 100644
--- a/packages/envoy/internal/dispatch/api/core/parent_status_rule.go
+++ b/packages/envoy/internal/dispatch/api/core/parent_status_rule.go
@@ -57,7 +57,7 @@ type IssueWriter struct {
 	Actor         model.Actor       `json:"-" dispatch:"private"`
 	Credential    *model.Credential `json:"-" dispatch:"private"`
 	Caller        model.Actor       `json:"-" dispatch:"private"`
-	CallerProject string            `json:"-" dispatch:"private"`
+	CallerProject ProjectTie        `json:"-" dispatch:"private"`
 }
 
 func (s *Server) RequestWriter(r *http.Request, supplied *model.Actor) (IssueWriter, error) {
@@ -77,7 +77,7 @@ func (s *Server) ResolveRequestWriter(r *http.Request, supplied *model.Actor) (I
 	if err != nil {
 		return IssueWriter{}, "", err
 	}
-	callerProject, _, err := s.CallerProject(r)
+	callerProject, err := s.CallerProject(r)
 	if err != nil {
 		return IssueWriter{}, "", err
 	}
@@ -289,7 +289,7 @@ func OpenBelow(key string, children map[string][]*plannedIssue) []parentStatusCo
 	return found
 }
 
-func ParentStatusConflictOf(ctx context.Context, q Queryer, plan IssueWritePlan, holds func(string) bool, caller string) (*ParentStatusConflict, error) {
+func ParentStatusConflictOf(ctx context.Context, q Queryer, plan IssueWritePlan, holds func(string) bool, caller ProjectTie) (*ParentStatusConflict, error) {
 	if holds == nil {
 		return nil, nil
 	}
@@ -369,7 +369,7 @@ func ParentStatusConflictOf(ctx context.Context, q Queryer, plan IssueWritePlan,
 	return conflict, nil
 }
 
-func seenConflictIssues(ctx context.Context, issues []parentStatusConflictIssue, caller string) []parentStatusConflictIssue {
+func seenConflictIssues(ctx context.Context, issues []parentStatusConflictIssue, caller ProjectTie) []parentStatusConflictIssue {
 	projectOf := func(issue parentStatusConflictIssue) (string, bool) { return issue.project, issue.private }
 	return seenByViewer(ctx, seenBy(ctx, caller, issues, projectOf), projectOf)
 }
@@ -385,16 +385,16 @@ func seenByViewer[T any](ctx context.Context, items []T, projectOf func(T) (stri
 	})
 }
 
-func SeesAnswerProject(ctx context.Context, caller, project string, private bool) bool {
-	if caller != "" && !access.CredentialCovers(ListedCredential(ctx, caller), project, private) {
+func SeesAnswerProject(ctx context.Context, caller ProjectTie, project string, private bool) bool {
+	if caller.Tied() && !access.CredentialCovers(ListedCredential(ctx, caller), project, private) {
 		return false
 	}
 	viewer, held := ViewerFrom(ctx)
 	return !held || access.SeesEveryRow(viewer) || slices.Contains(viewer.Sees, project)
 }
 
-func seenBy[T any](ctx context.Context, caller string, items []T, projectOf func(T) (string, bool)) []T {
-	if caller == "" {
+func seenBy[T any](ctx context.Context, caller ProjectTie, items []T, projectOf func(T) (string, bool)) []T {
+	if !caller.Tied() {
 		return items
 	}
 	credential := ListedCredential(ctx, caller)
@@ -496,7 +496,7 @@ type reopenedIssue struct {
 
 type reopenedIssues []reopenedIssue
 
-func (moved reopenedIssues) AppendEntries(ctx context.Context, entries []StatusChangeEntry, caller string, seqOf func(string) int) []StatusChangeEntry {
+func (moved reopenedIssues) AppendEntries(ctx context.Context, entries []StatusChangeEntry, caller ProjectTie, seqOf func(string) int) []StatusChangeEntry {
 	for _, move := range moved {
 		issue := move.issue
 		if !SeesAnswerProject(ctx, caller, issue.Project, move.private) {
diff --git a/packages/envoy/internal/dispatch/api/core/plan_document_authority.go b/packages/envoy/internal/dispatch/api/core/plan_document_authority.go
index 5e0667788b4..72183d5756e 100644
--- a/packages/envoy/internal/dispatch/api/core/plan_document_authority.go
+++ b/packages/envoy/internal/dispatch/api/core/plan_document_authority.go
@@ -87,7 +87,7 @@ func (s *Server) RequirePlanDocumentWrite(r *http.Request, tx pgx.Tx, artifact m
 	if !ok {
 		return ErrNoAdmittedCaller
 	}
-	project, _, err := s.CallerProject(r)
+	project, err := s.CallerProject(r)
 	if err != nil {
 		return err
 	}
diff --git a/packages/envoy/internal/dispatch/api/core/project_controller.go b/packages/envoy/internal/dispatch/api/core/project_controller.go
index 7e709d49ea5..1b31f5a49ee 100644
--- a/packages/envoy/internal/dispatch/api/core/project_controller.go
+++ b/packages/envoy/internal/dispatch/api/core/project_controller.go
@@ -25,7 +25,7 @@ type ProjectControllerInput struct {
 
 func (writer IssueWriter) ProvesProjectDaemon(project string) bool {
 	return writer.Actor.Proven && CredentialProvesSession(writer.Actor) &&
-		writer.Actor.ID == LegionDaemonSessionPrefix+project && writer.CallerProject == project &&
+		writer.Actor.ID == LegionDaemonSessionPrefix+project && writer.CallerProject.Is(project) &&
 		writer.Credential.Holds(model.ScopeLegionStatus) && writer.Credential.Session == writer.Actor.ID &&
 		!writer.Credential.Holds(model.ScopePerson)
 }
@@ -57,7 +57,7 @@ func readProjectP0ControllerMatch(ctx context.Context, q Queryer, project, sessi
 
 func projectControllerMatches(ctx context.Context, q Queryer, writer IssueWriter, project, statement string) (bool, error) {
 	if !writer.Actor.Proven || !CredentialProvesSession(writer.Actor) ||
-		(writer.CallerProject != "" && writer.CallerProject != project) {
+		!writer.CallerProject.Allows(project) {
 		return false, nil
 	}
 	return queryProjectControllerMatch(ctx, q, statement, project, writer.Actor.ID)
diff --git a/packages/envoy/internal/dispatch/api/core/project_scope.go b/packages/envoy/internal/dispatch/api/core/project_scope.go
index 9f5b316b63b..97f27102317 100644
--- a/packages/envoy/internal/dispatch/api/core/project_scope.go
+++ b/packages/envoy/internal/dispatch/api/core/project_scope.go
@@ -30,15 +30,42 @@ func (s *Server) BrokerCredentialActor(r *http.Request) (model.Actor, bool, erro
 	return actor, true, nil
 }
 
-func (s *Server) CallerProject(r *http.Request) (string, bool, error) {
+// ProjectTie is the one project that a credential is bound to. The zero value binds it to none.
+type ProjectTie struct{ project string }
+
+// TiedTo binds a credential to project, and to none where project is empty.
+func TiedTo(project string) ProjectTie { return ProjectTie{project: project} }
+
+// Tied reports whether the credential is bound at all.
+func (tie ProjectTie) Tied() bool { return tie.project != "" }
+
+// Is reports whether the credential is bound to exactly this project. One that is bound to none
+// meets the empty project of a record that names none.
+func (tie ProjectTie) Is(project string) bool { return tie.project == project }
+
+// Allows reports whether the binding leaves this project open, as it does for a credential that is
+// bound to none.
+func (tie ProjectTie) Allows(project string) bool { return !tie.Tied() || tie.Is(project) }
+
+// Key is the bound project's key, empty where there is none to name.
+func (tie ProjectTie) Key() string { return tie.project }
+
+// Credential is what the binding covers, for a caller who is or is not held to it alone.
+func (tie ProjectTie) Credential(restricted bool) access.Credential {
+	return access.Credential{Listed: []string{tie.project}, Restricted: restricted}
+}
+
+// TieOf is the project that an admitted caller's credential is bound to.
+func TieOf(actor model.Actor) ProjectTie { return TiedTo(Deref(actor.Project)) }
+
+// CallerProject is the project that the request's broker token is bound to. Every other
+// credential is bound to none.
+func (s *Server) CallerProject(r *http.Request) (ProjectTie, error) {
 	actor, broker, err := s.BrokerCredentialActor(r)
-	if err != nil {
-		return "", false, err
-	}
-	if !broker || actor.Project == nil || *actor.Project == "" {
-		return "", false, nil
+	if err != nil || !broker {
+		return ProjectTie{}, err
 	}
-	return *actor.Project, true, nil
+	return TieOf(actor), nil
 }
 
 func (s *Server) CallerSession(r *http.Request) (string, bool, error) {
@@ -104,14 +131,14 @@ func isRowID(value string) bool {
 	return err == nil && stored
 }
 
-func CheckIssueProject(ctx context.Context, q Queryer, caller, checkIssue string) (string, bool, error) {
+func CheckIssueProject(ctx context.Context, q Queryer, caller ProjectTie, checkIssue string) (string, bool, error) {
 	project, private, err := IssueProject(ctx, q, checkIssue)
 	if err != nil {
 		return "", false, err
 	}
 	if project == "" {
 		return "", false, Errorf(apicode.ProjectScope,
-			"this request's credential names project %s, and the check's issue %s belongs to no project", caller, checkIssue)
+			"this request's credential names project %s, and the check's issue %s belongs to no project", caller.Key(), checkIssue)
 	}
 	return project, private, nil
 }
@@ -147,9 +174,9 @@ func Unaddressed(err error) bool {
 // name and an invented one would say something about what exists. withinProjectScope answers it
 // (refuseRetractionOfUncoveredCheck), and planStatusChangeOn answers it for a named issue
 // whose project turned private after withinProjectScope, so each answers as for a target that does
-func OutsideProjectScopeError(covers string) *apicode.Refused {
+func OutsideProjectScopeError(covers ProjectTie) *apicode.Refused {
 	return Errorf(apicode.ProjectScope,
-		"this request's credential names project %s, and this write resolves to no project", covers)
+		"this request's credential names project %s, and this write resolves to no project", covers.Key())
 }
 
 func AddressesOneSession(route ApiRoute) bool {
diff --git a/packages/envoy/internal/dispatch/api/core/results_merge.go b/packages/envoy/internal/dispatch/api/core/results_merge.go
index 214ca1bd67a..22108e5bcbe 100644
--- a/packages/envoy/internal/dispatch/api/core/results_merge.go
+++ b/packages/envoy/internal/dispatch/api/core/results_merge.go
@@ -207,7 +207,7 @@ func childContainingMerges(ctx context.Context, q Queryer, issue, repository str
 	if err != nil || project == "" {
 		return nil, err
 	}
-	return workflowstore.ChildContainingMerges(TaskDependencyContext(ctx, project), q, issue, repository)
+	return workflowstore.ChildContainingMerges(TaskDependencyContext(ctx, TiedTo(project)), q, issue, repository)
 }
 
 func (c *ComparisonReader) childContainingPulls(ctx context.Context, issue, repo string) ([]delivery.MergedPullRequest, bool) {
diff --git a/packages/envoy/internal/dispatch/api/core/route_callers.go b/packages/envoy/internal/dispatch/api/core/route_callers.go
index 2375d97e0dd..2a61df890e4 100644
--- a/packages/envoy/internal/dispatch/api/core/route_callers.go
+++ b/packages/envoy/internal/dispatch/api/core/route_callers.go
@@ -165,8 +165,8 @@ func CallerKindFactsOf(kind CallerKind) CallerKindFacts {
 		return CallerKindFacts{Name: "callerUnscoped", Auth: "any", code: apicode.ProjectScope,
 			Message: "a project-scoped credential cannot list Legion admission blocks",
 			Refuses: func(s *Server, r *http.Request, _ model.Actor, _ bool) bool {
-				_, scoped, err := s.CallerProject(r)
-				return err != nil || scoped
+				caller, err := s.CallerProject(r)
+				return err != nil || caller.Tied()
 			}}
 	case CallerProjectControllerForAPI:
 		return CallerKindFacts{Name: "callerProjectController", Auth: "any", code: apicode.RoleHolderForbidden, Path: "key",
@@ -299,7 +299,7 @@ func (s *Server) gateTaskCustodyWriter(route ApiRoute, next http.HandlerFunc) ht
 			s.WriteAuthenticationError(w, r, err)
 			return
 		}
-		project := writer.CallerProject
+		project := writer.CallerProject.Key()
 		if rule.Kind == CallerTaskReleaseForAPI {
 			project = LegionProjectOf(r.PathValue(CallerKindFactsOf(rule.Kind).Path))
 		}
diff --git a/packages/envoy/internal/dispatch/api/core/route_callers_late.go b/packages/envoy/internal/dispatch/api/core/route_callers_late.go
index 1db838aef68..9d3ffbaed20 100644
--- a/packages/envoy/internal/dispatch/api/core/route_callers_late.go
+++ b/packages/envoy/internal/dispatch/api/core/route_callers_late.go
@@ -257,7 +257,7 @@ func (s *Server) gateProjectDaemon(route ApiRoute, next http.HandlerFunc) http.H
 			}
 		}
 		switch covers := writer.CallerProject; {
-		case covers != "" && covers != key:
+		case !covers.Allows(key):
 			s.WriteHandlerError(w, r, OutsideProjectScopeError(covers))
 			return
 		case !provenDaemon:
@@ -340,7 +340,7 @@ const (
 // daemon of the project that executes the task work the request names (OutsideTeam). Every other
 // caller, including a proven session that is no daemon, stays refused before anything is read.
 func (s *Server) executesOutsideTask(r *http.Request, route ApiRoute, writer IssueWriter) (bool, error) {
-	ctx, issue, project := r.Context(), r.PathValue("key"), writer.CallerProject
+	ctx, issue, project := r.Context(), r.PathValue("key"), writer.CallerProject.Key()
 	if project == "" || !writer.ProvesProjectDaemon(project) || access.HidesIssue(ctx, issue) {
 		return false, nil
 	}
diff --git a/packages/envoy/internal/dispatch/api/core/rule_call.go b/packages/envoy/internal/dispatch/api/core/rule_call.go
index 2302e9c266e..f0207b3d42c 100644
--- a/packages/envoy/internal/dispatch/api/core/rule_call.go
+++ b/packages/envoy/internal/dispatch/api/core/rule_call.go
@@ -32,7 +32,7 @@ type RuleCaller struct {
 	Human      bool              `json:"-" dispatch:"private"`
 	Credential *model.Credential `json:"-" dispatch:"private"`
 	Broker     bool              `json:"-" dispatch:"private"`
-	Project    string            `json:"-" dispatch:"private"`
+	Project    ProjectTie        `json:"-" dispatch:"private"`
 	Session    string            `json:"-" dispatch:"private"`
 	Viewer     model.Viewer      `json:"-" dispatch:"private"`
 }
diff --git a/packages/envoy/internal/dispatch/api/core/sight.go b/packages/envoy/internal/dispatch/api/core/sight.go
index c0c57d777a6..29fb712234f 100644
--- a/packages/envoy/internal/dispatch/api/core/sight.go
+++ b/packages/envoy/internal/dispatch/api/core/sight.go
@@ -87,9 +87,9 @@ func HoldListed(lazy *LazyViewer, viewer model.Viewer, listed string) {
 	lazy.hold.Store(&viewer)
 }
 
-func ListedCredential(ctx context.Context, caller string) access.Credential {
+func ListedCredential(ctx context.Context, caller ProjectTie) access.Credential {
 	viewer, _ := ViewerFrom(ctx)
-	return access.Credential{Listed: []string{caller}, Restricted: viewer.Restricted}
+	return caller.Credential(viewer.Restricted)
 }
 
 func ViewerHidesRows(ctx context.Context) bool {
diff --git a/packages/envoy/internal/dispatch/api/core/task_take_authority.go b/packages/envoy/internal/dispatch/api/core/task_take_authority.go
index 768a1dd52bd..d2c38ffb52c 100644
--- a/packages/envoy/internal/dispatch/api/core/task_take_authority.go
+++ b/packages/envoy/internal/dispatch/api/core/task_take_authority.go
@@ -20,10 +20,10 @@ import (
 	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
 )
 
-func TaskDependencyContext(ctx context.Context, callerProject string) context.Context {
+func TaskDependencyContext(ctx context.Context, callerProject ProjectTie) context.Context {
 	seen := ReferenceSeen(ctx)
 	return workflowstore.WithDependencyVisibility(ctx, func(project string, private bool) bool {
-		return seen(project) && (!private || callerProject == "" || callerProject == project)
+		return seen(project) && (!private || callerProject.Allows(project))
 	})
 }
 
@@ -41,7 +41,7 @@ func TaskSourceScope(ctx context.Context, q Queryer, writer IssueWriter, issue s
 	if err != nil {
 		return err
 	}
-	if private && writer.CallerProject != "" && writer.CallerProject != project {
+	if private && !writer.CallerProject.Allows(project) {
 		return OutsideProjectScopeError(writer.CallerProject)
 	}
 	return nil
@@ -435,7 +435,7 @@ func RequireTaskPlanSelection(ctx context.Context, q Queryer, writer IssueWriter
 		return nil
 	}
 	if writer.Caller.ID == architect && writer.Caller.Proven && CredentialProvesSession(writer.Caller) &&
-		writer.Credential != nil && writer.Credential.Session == architect && writer.CallerProject == held.TeamProject {
+		writer.Credential != nil && writer.Credential.Session == architect && writer.CallerProject.Is(held.TeamProject) {
 		return nil
 	}
 	return Errorf(apicode.RunReportForbidden, "only the plan holder's current architect can write the plan")
diff --git a/packages/envoy/internal/dispatch/api/delegation_policy.go b/packages/envoy/internal/dispatch/api/delegation_policy.go
index 6412cd60066..756b26f5415 100644
--- a/packages/envoy/internal/dispatch/api/delegation_policy.go
+++ b/packages/envoy/internal/dispatch/api/delegation_policy.go
@@ -98,7 +98,7 @@ func (s *server) gateDelegatedWrite(route core.ApiRoute, decoder *v2Decoder, nex
 			next(w, r)
 			return
 		}
-		covers, _, err := s.CallerProject(r)
+		covers, err := s.CallerProject(r)
 		if err != nil {
 			s.WriteHandlerError(w, r, err)
 			return
@@ -116,7 +116,7 @@ func (s *server) gateDelegatedWrite(route core.ApiRoute, decoder *v2Decoder, nex
 				s.writeV2DecodeError(w, r, err)
 				return
 			}
-			decoded, found, decodeErr, err := s.delegatedWriteRefusal(r.Context(), s.Deps.Store.Pool, covers, actor.ID, &route, r, data)
+			decoded, found, decodeErr, err := s.delegatedWriteRefusal(r.Context(), s.Deps.Store.Pool, covers.Key(), actor.ID, &route, r, data)
 			if decodeErr != nil {
 				s.writeV2DecodeError(w, r, decodeErr)
 				return
@@ -132,7 +132,7 @@ func (s *server) gateDelegatedWrite(route core.ApiRoute, decoder *v2Decoder, nex
 				s.WriteHandlerError(w, r, err)
 				return
 			}
-			if delivery, err = s.delegatedTargetRefusal(r.Context(), s.Deps.Store.Pool, covers, actor.ID, &route, r, body); err != nil {
+			if delivery, err = s.delegatedTargetRefusal(r.Context(), s.Deps.Store.Pool, covers.Key(), actor.ID, &route, r, body); err != nil {
 				s.WriteHandlerError(w, r, err)
 				return
 			}
diff --git a/packages/envoy/internal/dispatch/api/going_routes.go b/packages/envoy/internal/dispatch/api/going_routes.go
index 4d0ddba2a01..8575b7b9e15 100644
--- a/packages/envoy/internal/dispatch/api/going_routes.go
+++ b/packages/envoy/internal/dispatch/api/going_routes.go
@@ -96,12 +96,12 @@ func (s *server) createGoingRequestFrom(w http.ResponseWriter, r *http.Request,
 		return
 	}
 	// scopeProjectInBody and withinProjectScope leaves the check here, as it leaves createIssueFrom's
-	covers, scoped, err := s.CallerProject(r)
+	covers, err := s.CallerProject(r)
 	if err != nil {
 		s.WriteHandlerError(w, r, err)
 		return
 	}
-	if scoped && project != "" {
+	if covers.Tied() && project != "" {
 		private, found, err := core.ProjectVisibility(r.Context(), s.Deps.Store.Pool, project)
 		if err != nil {
 			s.WriteHandlerError(w, r, err)
@@ -112,7 +112,7 @@ func (s *server) createGoingRequestFrom(w http.ResponseWriter, r *http.Request,
 			s.WriteHandlerError(w, r, err)
 			return
 		}
-		if !found || !access.CredentialCovers(access.Credential{Listed: []string{covers}, Restricted: viewer.Restricted}, project, private) {
+		if !found || !access.CredentialCovers(covers.Credential(viewer.Restricted), project, private) {
 			s.WriteHandlerError(w, r, core.ErrProjectNotFound())
 			return
 		}
diff --git a/packages/envoy/internal/dispatch/api/issue_state_v2.go b/packages/envoy/internal/dispatch/api/issue_state_v2.go
index 1503cb1594f..dfb96416c6d 100644
--- a/packages/envoy/internal/dispatch/api/issue_state_v2.go
+++ b/packages/envoy/internal/dispatch/api/issue_state_v2.go
@@ -289,7 +289,7 @@ func (run *issueStateRun) plan(
 	if err != nil {
 		return nil, nil, err
 	}
-	if run.writer.CallerProject != "" {
+	if run.writer.CallerProject.Tied() {
 		project, private, err := core.IssueProject(ctx, tx, run.key)
 		if err != nil {
 			return nil, nil, err
diff --git a/packages/envoy/internal/dispatch/api/parent_approval.go b/packages/envoy/internal/dispatch/api/parent_approval.go
index 6f50f2a43cc..b688e2c275b 100644
--- a/packages/envoy/internal/dispatch/api/parent_approval.go
+++ b/packages/envoy/internal/dispatch/api/parent_approval.go
@@ -133,7 +133,7 @@ func (s *server) recordParentApproval(w http.ResponseWriter, r *http.Request) {
 		s.WriteAuthenticationError(w, r, err)
 		return
 	}
-	answer, refusal, err := s.takeParentApproval(r.Context(), r.PathValue("key"), core.Deref(actor.Project), recorded, input)
+	answer, refusal, err := s.takeParentApproval(r.Context(), r.PathValue("key"), core.TieOf(actor), recorded, input)
 	if err != nil {
 		s.WriteHandlerError(w, r, err)
 		return
@@ -149,7 +149,7 @@ func (s *server) recordParentApproval(w http.ResponseWriter, r *http.Request) {
 	core.WriteJSON(w, status, answer)
 }
 
-func (s *server) takeParentApproval(ctx context.Context, key, project string, actor model.Actor, input parentApprovalInput) (parentApprovalResponse, string, error) {
+func (s *server) takeParentApproval(ctx context.Context, key string, project core.ProjectTie, actor model.Actor, input parentApprovalInput) (parentApprovalResponse, string, error) {
 	var response parentApprovalResponse
 	tx, err := s.Begin(ctx)
 	if err != nil {
@@ -292,7 +292,7 @@ func (s *server) takeParentApproval(ctx context.Context, key, project string, ac
 	return response, "", nil
 }
 
-func lockParentApprover(ctx context.Context, tx pgx.Tx, key, callerProject, session string) (string, error) {
+func lockParentApprover(ctx context.Context, tx pgx.Tx, key string, callerProject core.ProjectTie, session string) (string, error) {
 	forbidden := core.Errorf(apicode.ParentApproverRequired, "Only the session that holds the child's parent architect claim can approve it.")
 	var parent *string
 	if err := tx.QueryRow(ctx, `select parent_key from issues where key = $1`, key).Scan(&parent); err != nil {
@@ -320,7 +320,7 @@ func lockParentApprover(ctx context.Context, tx pgx.Tx, key, callerProject, sess
 	}
 	_, issue, agent, proved := legionclaim.CutClaimToken(claim)
 	if !stillParent || !proved || issue != *parent || agent != "architect" ||
-		callerProject != "" && !access.CredentialCovers(core.ListedCredential(ctx, callerProject), project, private) {
+		callerProject.Tied() && !access.CredentialCovers(core.ListedCredential(ctx, callerProject), project, private) {
 		return "", forbidden
 	}
 	if childProject != project {
diff --git a/packages/envoy/internal/dispatch/api/plan_dependencies.go b/packages/envoy/internal/dispatch/api/plan_dependencies.go
index e7cb8f98e3d..8b3335f1803 100644
--- a/packages/envoy/internal/dispatch/api/plan_dependencies.go
+++ b/packages/envoy/internal/dispatch/api/plan_dependencies.go
@@ -22,13 +22,13 @@ import (
 	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
 )
 
-func preparePlanDependencies(ctx context.Context, tx pgx.Tx, caller string, previous, candidate *workflowstore.Plan) error {
+func preparePlanDependencies(ctx context.Context, tx pgx.Tx, caller core.ProjectTie, previous, candidate *workflowstore.Plan) error {
 	plans := map[string]*workflowstore.Plan{candidate.Issue: candidate}
 	seen := core.ReferenceSeen(ctx)
 	credential := core.ListedCredential(ctx, caller)
 	visible := func(issue string) (bool, error) {
 		project, private, err := core.IssueProject(ctx, tx, issue)
-		return project != "" && seen(project) && (caller == "" || access.CredentialCovers(credential, project, private)), err
+		return project != "" && seen(project) && (!caller.Tied() || access.CredentialCovers(credential, project, private)), err
 	}
 	children := make(map[string]bool)
 	for i := range candidate.Tasks {
diff --git a/packages/envoy/internal/dispatch/api/project_scope.go b/packages/envoy/internal/dispatch/api/project_scope.go
index 45a2ef892d3..4388da2eb66 100644
--- a/packages/envoy/internal/dispatch/api/project_scope.go
+++ b/packages/envoy/internal/dispatch/api/project_scope.go
@@ -157,7 +157,8 @@ func (s *server) withinProjectScope(route core.ApiRoute, handler http.HandlerFun
 			s.WriteHandlerError(w, r, err)
 			return
 		}
-		if !broker || caller.Project == nil || *caller.Project == "" {
+		tie := core.TieOf(caller)
+		if !broker || !tie.Tied() {
 			handler(w, r)
 			return
 		}
@@ -166,7 +167,7 @@ func (s *server) withinProjectScope(route core.ApiRoute, handler http.HandlerFun
 			q = s.Deps.Store.Pool
 		}
 		viewed := r
-		if err := s.projectScopeRefusal(r.Context(), q, *caller.Project, caller.Credential, func(context.Context) (model.Viewer, error) {
+		if err := s.projectScopeRefusal(r.Context(), q, tie, caller.Credential, func(context.Context) (model.Viewer, error) {
 			viewed = core.RequestWithViewer(viewed, caller)
 			return s.RequestViewer(viewed.Context())
 		}, &mounted, r); err != nil {
@@ -180,13 +181,13 @@ func (s *server) withinProjectScope(route core.ApiRoute, handler http.HandlerFun
 func (s *server) projectScopeRefusal(
 	ctx context.Context,
 	q core.Queryer,
-	callerProject string,
+	callerProject core.ProjectTie,
 	token *model.Credential,
 	viewer func(context.Context) (model.Viewer, error),
 	route *core.ApiRoute,
 	path core.PathValues,
 ) error {
-	if callerProject == "" {
+	if !callerProject.Tied() {
 		return nil
 	}
 	switch route.Scope {
@@ -194,7 +195,7 @@ func (s *server) projectScopeRefusal(
 	case core.ScopeDeploymentForAPI:
 		return core.Errorf(apicode.ProjectScopeDeployment,
 			"this request's credential names project %s, and %s %s belongs to the deployment rather than to a project",
-			callerProject, route.Method, route.Pattern)
+			callerProject.Key(), route.Method, route.Pattern)
 	default:
 		return nil
 	}
@@ -207,7 +208,7 @@ func (s *server) projectScopeRefusal(
 	if err != nil {
 		return fmt.Errorf("read which projects the caller reads: %w", err)
 	}
-	credential := access.Credential{Listed: []string{callerProject}, Restricted: (token != nil && token.ResultsOnly) || reads.Restricted || delegatedWrite || route.OwnProjectOnly}
+	credential := callerProject.Credential((token != nil && token.ResultsOnly) || reads.Restricted || delegatedWrite || route.OwnProjectOnly)
 	belongsTo, private, err := resolve(ctx, q, path)
 	if err != nil {
 		return fmt.Errorf("read the project of the write's target: %w", err)
diff --git a/packages/envoy/internal/dispatch/api/results.go b/packages/envoy/internal/dispatch/api/results.go
index 451420db35b..4635a0891c6 100644
--- a/packages/envoy/internal/dispatch/api/results.go
+++ b/packages/envoy/internal/dispatch/api/results.go
@@ -74,7 +74,7 @@ type checkResultDryRun struct {
 type resultRequest struct {
 	issueKey       string
 	input          core.ResultWrite
-	callerProject  string
+	callerProject  core.ProjectTie
 	actor          model.Actor
 	check          resolvedCheck
 	repo           *string
@@ -246,7 +246,7 @@ func (s *server) readResultRequest(w http.ResponseWriter, r *http.Request, input
 		return refused(err)
 	}
 
-	callerProject, _, err := s.CallerProject(r)
+	callerProject, err := s.CallerProject(r)
 	if err != nil {
 		return refused(err)
 	}
@@ -304,8 +304,8 @@ func (s *server) resultCheckRepository(ctx context.Context, q core.Queryer, chec
 }
 
 // refuseUncoveredCheck asks, for a result on a check of the issue checkIssue, whether the
-func refuseUncoveredCheck(ctx context.Context, q core.Queryer, caller, checkIssue, check string) error {
-	if caller == "" {
+func refuseUncoveredCheck(ctx context.Context, q core.Queryer, caller core.ProjectTie, checkIssue, check string) error {
+	if !caller.Tied() {
 		return nil
 	}
 	project, private, err := core.CheckIssueProject(ctx, q, caller, checkIssue)
@@ -326,7 +326,7 @@ func freshResultViewer(ctx context.Context, q core.Queryer) (context.Context, er
 	return readCtx, err
 }
 
-func refuseHiddenResultProject(ctx context.Context, q core.Queryer, caller, project string, private bool, value string) error {
+func refuseHiddenResultProject(ctx context.Context, q core.Queryer, caller core.ProjectTie, project string, private bool, value string) error {
 	readCtx, err := freshResultViewer(ctx, q)
 	if err != nil {
 		return err
@@ -337,7 +337,7 @@ func refuseHiddenResultProject(ctx context.Context, q core.Queryer, caller, proj
 	return nil
 }
 
-func refuseHiddenResultCheck(ctx context.Context, q core.Queryer, caller, checkIssue, value string) error {
+func refuseHiddenResultCheck(ctx context.Context, q core.Queryer, caller core.ProjectTie, checkIssue, value string) error {
 	project, private, err := core.IssueProject(ctx, q, checkIssue)
 	if err != nil {
 		return err
@@ -460,7 +460,7 @@ func (s *server) refreshResultPin(ctx context.Context, request *resultRequest, p
 }
 
 func (s *server) recordResultUnderOwnerLocks(
-	ctx context.Context, issueKey, callerProject string, check checkBlockRef, resolved checkResolution,
+	ctx context.Context, issueKey string, callerProject core.ProjectTie, check checkBlockRef, resolved checkResolution,
 	input core.ResultWrite, actor model.Actor,
 ) (recordedCheckResult, error) {
 	tx, err := s.Begin(ctx)
diff --git a/packages/envoy/internal/dispatch/api/results_retract.go b/packages/envoy/internal/dispatch/api/results_retract.go
index 560e9b9c81b..06a90b048f1 100644
--- a/packages/envoy/internal/dispatch/api/results_retract.go
+++ b/packages/envoy/internal/dispatch/api/results_retract.go
@@ -62,7 +62,7 @@ func (s *server) retractCheckResultAs(
 	unchanged func(model.CheckResultRetracted) bool,
 ) (model.CheckResultRetraction, bool) {
 	person := s.CallerHoldsScope(r, model.ScopePerson)
-	callerProject, _, err := s.CallerProject(r)
+	callerProject, err := s.CallerProject(r)
 	if err != nil {
 		s.WriteHandlerError(w, r, err)
 		return model.CheckResultRetraction{}, false
@@ -228,8 +228,8 @@ func missingResultV1(string) error {
 
 // refuseRetractionOfUncoveredCheck asks again, in the transaction that appends a retraction to
 // does not name already (withinProjectScope, projectOfRetractedCheck), so this one refuses it
-func refuseRetractionOfUncoveredCheck(ctx context.Context, q core.Queryer, caller, checkIssue string) error {
-	if caller == "" {
+func refuseRetractionOfUncoveredCheck(ctx context.Context, q core.Queryer, caller core.ProjectTie, checkIssue string) error {
+	if !caller.Tied() {
 		return nil
 	}
 	project, private, err := core.CheckIssueProject(ctx, q, caller, checkIssue)
diff --git a/packages/envoy/internal/dispatch/api/results_settled_check.go b/packages/envoy/internal/dispatch/api/results_settled_check.go
index 4d105bca81b..c9ef63b399a 100644
--- a/packages/envoy/internal/dispatch/api/results_settled_check.go
+++ b/packages/envoy/internal/dispatch/api/results_settled_check.go
@@ -21,7 +21,7 @@ import (
 	"github.com/sjawhar/envoy/internal/dispatch/text"
 )
 
-func (s *server) resolveCheck(ctx context.Context, q core.Queryer, issueKey, caller, value string) (resolvedCheck, error) {
+func (s *server) resolveCheck(ctx context.Context, q core.Queryer, issueKey string, caller core.ProjectTie, value string) (resolvedCheck, error) {
 	check, err := s.resolveCheckRows(ctx, q, issueKey, caller, value)
 	if err != nil {
 		return resolvedCheck{}, err
@@ -35,7 +35,7 @@ func (s *server) resolveCheck(ctx context.Context, q core.Queryer, issueKey, cal
 	return check, nil
 }
 
-func (s *server) resolveCheckRows(ctx context.Context, q core.Queryer, issueKey, caller, value string) (resolvedCheck, error) {
+func (s *server) resolveCheckRows(ctx context.Context, q core.Queryer, issueKey string, caller core.ProjectTie, value string) (resolvedCheck, error) {
 	ancestors, err := refs.IssueAncestors(ctx, q, issueKey)
 	if err != nil {
 		return resolvedCheck{}, err
diff --git a/packages/envoy/internal/dispatch/api/results_supersession.go b/packages/envoy/internal/dispatch/api/results_supersession.go
index df2774c1736..06f8c4ff282 100644
--- a/packages/envoy/internal/dispatch/api/results_supersession.go
+++ b/packages/envoy/internal/dispatch/api/results_supersession.go
@@ -69,7 +69,7 @@ func (s *server) putResultSupersessionV2(w http.ResponseWriter, r *http.Request)
 		EarlierContext: earlierContext, LaterContext: laterContext,
 		LegacyBranchesAttested: input.AttestLegacyBranches,
 	}
-	callerProject, _, err := s.CallerProject(r)
+	callerProject, err := s.CallerProject(r)
 	if err != nil {
 		s.WriteHandlerError(w, r, err)
 		return
@@ -82,7 +82,7 @@ func (s *server) putResultSupersessionV2(w http.ResponseWriter, r *http.Request)
 	core.WriteJSON(w, http.StatusOK, annotation)
 }
 
-func (s *server) recordResultSupersession(ctx context.Context, id string, annotation displaymodel.CheckResultSupersession, callerProject string) (displaymodel.CheckResultSupersession, error) {
+func (s *server) recordResultSupersession(ctx context.Context, id string, annotation displaymodel.CheckResultSupersession, callerProject core.ProjectTie) (displaymodel.CheckResultSupersession, error) {
 	pool := s.Deps.Store.Pool
 	later, err := readSupersessionPair(ctx, pool, id, annotation, callerProject)
 	if err != nil {
@@ -145,7 +145,7 @@ func (s *server) recordResultSupersession(ctx context.Context, id string, annota
 	return annotation, nil
 }
 
-func readSupersessionPair(ctx context.Context, q core.Queryer, id string, annotation displaymodel.CheckResultSupersession, callerProject string) (displaymodel.CheckResult, error) {
+func readSupersessionPair(ctx context.Context, q core.Queryer, id string, annotation displaymodel.CheckResultSupersession, callerProject core.ProjectTie) (displaymodel.CheckResult, error) {
 	later, err := readCheckResult(ctx, q, id)
 	if err != nil {
 		return displaymodel.CheckResult{}, err
@@ -168,7 +168,7 @@ func readSupersessionPair(ctx context.Context, q core.Queryer, id string, annota
 	if err != nil {
 		return displaymodel.CheckResult{}, fmt.Errorf("read the earlier check result: %w", err)
 	}
-	if callerProject != "" {
+	if callerProject.Tied() {
 		project, private, err := core.IssueProject(ctx, q, earlier.IssueKey)
 		if err != nil {
 			return displaymodel.CheckResult{}, err
diff --git a/packages/envoy/internal/dispatch/api/route_api_v2_issues_{key}_runs_{run}_launches_{number}_execution+put.go b/packages/envoy/internal/dispatch/api/route_api_v2_issues_{key}_runs_{run}_launches_{number}_execution+put.go
index 152dbf04489..d25b9fa274f 100644
--- a/packages/envoy/internal/dispatch/api/route_api_v2_issues_{key}_runs_{run}_launches_{number}_execution+put.go
+++ b/packages/envoy/internal/dispatch/api/route_api_v2_issues_{key}_runs_{run}_launches_{number}_execution+put.go
@@ -53,7 +53,7 @@ func (s *server) putTaskLaunchExecution(w http.ResponseWriter, r *http.Request)
 			input.EndedAt = new(input.EndedAt.UTC().Truncate(time.Microsecond))
 		}
 		ctx := r.Context()
-		task, changed, err := workflowstore.RecordTaskLaunchExecution(ctx, write.tx, write.Issue, write.Run, number, write.writer.CallerProject, input)
+		task, changed, err := workflowstore.RecordTaskLaunchExecution(ctx, write.tx, write.Issue, write.Run, number, write.writer.CallerProject.Key(), input)
 		switch {
 		case errors.Is(err, pgx.ErrNoRows):
 			return nil, errReportMissing
diff --git a/packages/envoy/internal/dispatch/api/route_api_v2_issues_{key}_workflow_import+put.go b/packages/envoy/internal/dispatch/api/route_api_v2_issues_{key}_workflow_import+put.go
index 56224bce009..8f876e10feb 100644
--- a/packages/envoy/internal/dispatch/api/route_api_v2_issues_{key}_workflow_import+put.go
+++ b/packages/envoy/internal/dispatch/api/route_api_v2_issues_{key}_workflow_import+put.go
@@ -76,7 +76,7 @@ func (s *server) importTaskWorkflow(w http.ResponseWriter, r *http.Request) {
 	})
 }
 
-func checkImportedTaskPlanDependencies(ctx context.Context, tx pgx.Tx, caller string, workflow *workflowstore.TaskWorkflow) error {
+func checkImportedTaskPlanDependencies(ctx context.Context, tx pgx.Tx, caller core.ProjectTie, workflow *workflowstore.TaskWorkflow) error {
 	written, err := workflowstore.NewestPlan(ctx, tx, workflow.Issue)
 	if err != nil || written == nil {
 		return err
diff --git a/packages/envoy/internal/dispatch/api/route_api_v2_projects_{key}_delivery-rank+post.go b/packages/envoy/internal/dispatch/api/route_api_v2_projects_{key}_delivery-rank+post.go
index a770407192d..c9db98c03f8 100644
--- a/packages/envoy/internal/dispatch/api/route_api_v2_projects_{key}_delivery-rank+post.go
+++ b/packages/envoy/internal/dispatch/api/route_api_v2_projects_{key}_delivery-rank+post.go
@@ -70,7 +70,7 @@ func (s *server) postDeliveryRank(w http.ResponseWriter, r *http.Request) {
 		return
 	}
 	key := r.PathValue("key")
-	caller, scoped, err := s.CallerProject(r)
+	caller, err := s.CallerProject(r)
 	if err != nil {
 		s.WriteHandlerError(w, r, err)
 		return
@@ -103,7 +103,7 @@ func (s *server) postDeliveryRank(w http.ResponseWriter, r *http.Request) {
 	}
 	ctx := r.Context()
 	var named []string
-	if scoped && access.CredentialCovers(core.ListedCredential(ctx, caller), key, true) {
+	if caller.Tied() && access.CredentialCovers(core.ListedCredential(ctx, caller), key, true) {
 		named = []string{key}
 	}
 	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
diff --git a/packages/envoy/internal/dispatch/api/route_layers.go b/packages/envoy/internal/dispatch/api/route_layers.go
index ae37afa8b4b..3f81287fc67 100644
--- a/packages/envoy/internal/dispatch/api/route_layers.go
+++ b/packages/envoy/internal/dispatch/api/route_layers.go
@@ -143,7 +143,7 @@ func (s *server) judgeDelegatedWrite(ctx context.Context, q core.Queryer, caller
 	default:
 		return layerJudgement{}, nil
 	}
-	decoded, delivery, decodeErr, err := s.delegatedWriteRefusal(ctx, q, caller.Project, caller.Actor.ID, route, step.Path, body)
+	decoded, delivery, decodeErr, err := s.delegatedWriteRefusal(ctx, q, caller.Project.Key(), caller.Actor.ID, route, step.Path, body)
 	switch {
 	case decodeErr != nil:
 		return layerJudgement{inputRefusal: decodeErr}, nil
diff --git a/packages/envoy/internal/dispatch/api/rule_call.go b/packages/envoy/internal/dispatch/api/rule_call.go
index d55f57b62bc..d77e442d8e3 100644
--- a/packages/envoy/internal/dispatch/api/rule_call.go
+++ b/packages/envoy/internal/dispatch/api/rule_call.go
@@ -19,7 +19,7 @@ func (s *server) callerOf(r *http.Request) (core.RuleCaller, error) {
 	if _, caller.Broker, err = s.BrokerCredentialActor(r); err != nil {
 		return core.RuleCaller{}, err
 	}
-	if caller.Project, _, err = s.CallerProject(r); err != nil {
+	if caller.Project, err = s.CallerProject(r); err != nil {
 		return core.RuleCaller{}, err
 	}
 	if caller.Session, _, err = s.CallerSession(r); err != nil {
diff --git a/packages/envoy/internal/dispatch/api/sight.go b/packages/envoy/internal/dispatch/api/sight.go
index a2ee3226350..749dd3d9788 100644
--- a/packages/envoy/internal/dispatch/api/sight.go
+++ b/packages/envoy/internal/dispatch/api/sight.go
@@ -61,19 +61,19 @@ func (s *server) holdToSight(route core.ApiRoute, next http.HandlerFunc) http.Ha
 		return held
 	}
 	return func(w http.ResponseWriter, r *http.Request) {
-		listed, scoped, err := s.CallerProject(r)
+		listed, err := s.CallerProject(r)
 		if err != nil {
 			s.WriteHandlerError(w, r, err)
 			return
 		}
-		if scoped {
+		if listed.Tied() {
 			r, viewer, resolved, err := s.RequestViewerOf(r)
 			if err != nil {
 				s.WriteAuthenticationError(w, r, err)
 				return
 			}
 			if resolved {
-				holdListedProject(r.Context(), viewer, listed)
+				holdListedProject(r.Context(), viewer, listed.Key())
 			}
 			next(w, r)
 			return
diff --git a/packages/envoy/internal/dispatch/api/status_change.go b/packages/envoy/internal/dispatch/api/status_change.go
index 6be3da45472..2c43c6f9bd3 100644
--- a/packages/envoy/internal/dispatch/api/status_change.go
+++ b/packages/envoy/internal/dispatch/api/status_change.go
@@ -143,7 +143,7 @@ func (s *server) planStatusChangeOn(
 	// The route's pre-handler check (withinProjectScope) read the project of the issue the path
 	callerProject := writer.CallerProject
 	var credential access.Credential
-	if callerProject != "" {
+	if callerProject.Tied() {
 		credential = core.ListedCredential(ctx, callerProject)
 		project, private, err := core.IssueProject(ctx, q, key)
 		if err != nil {
@@ -200,7 +200,7 @@ func visibleStatusChangeSteps(
 	viewer, _ := core.ViewerFrom(ctx)
 	hides := core.ViewerHidesRows(ctx)
 	var keys []string
-	if callerProject != "" || hides {
+	if callerProject.Tied() || hides {
 		keys = read.Walked()
 	} else {
 		keys = make([]string, 0, len(steps))
@@ -213,10 +213,10 @@ func visibleStatusChangeSteps(
 		return nil, core.IssueWritePlan{}, err
 	}
 	var leftOut map[string]bool
-	if callerProject != "" || hides {
+	if callerProject.Tied() || hides {
 		leftOut = read.LeftOut(func(key string) bool {
 			row := rows[key]
-			return callerProject != "" && !access.CredentialCovers(credential, row.Project, row.Private) ||
+			return callerProject.Tied() && !access.CredentialCovers(credential, row.Project, row.Private) ||
 				hides && !slices.Contains(viewer.Sees, row.Project)
 		})
 	}
diff --git a/packages/envoy/internal/dispatch/api/task_pull_binding.go b/packages/envoy/internal/dispatch/api/task_pull_binding.go
index db853c4fa82..c8de6a1ad21 100644
--- a/packages/envoy/internal/dispatch/api/task_pull_binding.go
+++ b/packages/envoy/internal/dispatch/api/task_pull_binding.go
@@ -24,7 +24,7 @@ import (
 type taskPullReads struct {
 	observed      map[report.ResultPullRequest]*delivery.PullRequestHead
 	inherited     string
-	callerProject string
+	callerProject core.ProjectTie
 }
 
 func normalizeTaskPullRequests(ctx context.Context, q store.Queryer, issue string, tasks []workflowstore.PlanTask) (inherited string, until int, err error) {
@@ -54,7 +54,7 @@ func normalizeTaskPullRequests(ctx context.Context, q store.Queryer, issue strin
 	return inherited, len(tasks), nil
 }
 
-func (s *server) prepareTaskPullRequests(ctx context.Context, issue, callerProject string, tasks []workflowstore.PlanTask,
+func (s *server) prepareTaskPullRequests(ctx context.Context, issue string, callerProject core.ProjectTie, tasks []workflowstore.PlanTask,
 	prepareSlots func([]workflowstore.PlanTask),
 ) (taskPullReads, error) {
 	pool := s.Deps.Store.Pool
@@ -258,7 +258,7 @@ func (reads taskPullReads) checkTaskPullBinding(ctx context.Context, q store.Que
 		from issues i join projects p on p.key = i.project_key
 		left join workflow_task_slots slot on slot.issue_key = i.key and slot.task_key = $2
 		where i.key = $1`, boundIssue, boundTask).Scan(&project, &private, &taskID)
-	if err == nil && core.ReferenceSeen(ctx)(project) && (!private || reads.callerProject == "" || reads.callerProject == project) {
+	if err == nil && core.ReferenceSeen(ctx)(project) && (!private || reads.callerProject.Allows(project)) {
 		return core.Errorf(apicode.PlanInput, "pull request %s#%d is already bound to task %s in %s", task.Repository, task.PullRequest, taskID, boundIssue)
 	}
 	return core.Errorf(apicode.PlanInput, "pull request %s#%d is already bound to another task", task.Repository, task.PullRequest)
diff --git a/packages/envoy/internal/dispatch/api/task_take_authority.go b/packages/envoy/internal/dispatch/api/task_take_authority.go
index cddefce28ee..32b30d4a361 100644
--- a/packages/envoy/internal/dispatch/api/task_take_authority.go
+++ b/packages/envoy/internal/dispatch/api/task_take_authority.go
@@ -67,10 +67,10 @@ func authorizeTaskTake(ctx context.Context, tx pgx.Tx, writer core.IssueWriter,
 		}
 		return authority, nil
 	}
-	if !writer.ProvesProjectDaemon(writer.CallerProject) {
+	if !writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
 		return authority, errReportDaemon
 	}
-	attempt, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.CallerProject, requireArchitectSession)
+	attempt, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.CallerProject.Key(), requireArchitectSession)
 	if err != nil {
 		return authority, err
 	}
diff --git a/packages/envoy/internal/dispatch/api/v2_projects.go b/packages/envoy/internal/dispatch/api/v2_projects.go
index 3748b4334c3..1d70fe22804 100644
--- a/packages/envoy/internal/dispatch/api/v2_projects.go
+++ b/packages/envoy/internal/dispatch/api/v2_projects.go
@@ -145,15 +145,15 @@ func (s *server) patchProjectV2(w http.ResponseWriter, r *http.Request) {
 		return
 	}
 	body := core.V2Body[patchProjectV2Input](r)
-	covers, scoped, err := s.CallerProject(r)
+	covers, err := s.CallerProject(r)
 	if err != nil {
 		s.WriteHandlerError(w, r, err)
 		return
 	}
-	if scoped && len(body.DefaultRepository) > 0 {
+	if covers.Tied() && len(body.DefaultRepository) > 0 {
 		core.WriteError(w, r, apicode.ProjectScopeDeployment, fmt.Sprintf(
 			"this request's credential names project %s, and a project's default_repository belongs to the deployment rather than to a project",
-			covers))
+			covers.Key()))
 		return
 	}
 	repo, repoNamed, err := core.ParseIssueRepo(body.DefaultRepository, "default_repository", apicode.InvalidProject)
diff --git a/packages/envoy/internal/dispatch/api/workflow_reports.go b/packages/envoy/internal/dispatch/api/workflow_reports.go
index 94fe1422934..abfdcc97307 100644
--- a/packages/envoy/internal/dispatch/api/workflow_reports.go
+++ b/packages/envoy/internal/dispatch/api/workflow_reports.go
@@ -781,7 +781,7 @@ func (s *server) checkRunReportKeyCaller(r *http.Request, writer core.IssueWrite
 	if err != nil {
 		return err
 	}
-	if teamIssue != "" && writer.CallerProject != teamProject {
+	if teamIssue != "" && !writer.CallerProject.Is(teamProject) {
 		return core.ErrReportSession
 	}
 	if teamProject != "" {
@@ -996,7 +996,7 @@ func (s *server) acceptRunReport(write *runReportWrite) (any, error) {
 	if err != nil {
 		return nil, err
 	}
-	if write.teamIssue != "" && write.writer.CallerProject != write.teamProject {
+	if write.teamIssue != "" && !write.writer.CallerProject.Is(write.teamProject) {
 		return nil, core.ErrReportSession
 	}
 	author, err := reportSubmitter(r, write.writer, write.executingProject(), input, launch.Session)
@@ -1309,7 +1309,7 @@ func (s *server) readRunReport(w http.ResponseWriter, r *http.Request, point cor
 		s.WriteHandlerError(w, r, err)
 		return
 	}
-	if teamIssue != "" && writer.CallerProject != teamProject {
+	if teamIssue != "" && !writer.CallerProject.Is(teamProject) {
 		s.WriteHandlerError(w, r, core.ErrReportSession)
 		return
 	}
diff --git a/packages/envoy/internal/dispatch/api/workflow_tasks.go b/packages/envoy/internal/dispatch/api/workflow_tasks.go
index 4ccabc46835..d03b77a3168 100644
--- a/packages/envoy/internal/dispatch/api/workflow_tasks.go
+++ b/packages/envoy/internal/dispatch/api/workflow_tasks.go
@@ -53,7 +53,7 @@ func (s *server) getIssueWorkflow(w http.ResponseWriter, r *http.Request) {
 	if !ok {
 		return
 	}
-	project, _, err := s.CallerProject(r)
+	project, err := s.CallerProject(r)
 	if err != nil {
 		s.WriteHandlerError(w, r, err)
 		return
@@ -66,7 +66,7 @@ func (s *server) getIssueWorkflow(w http.ResponseWriter, r *http.Request) {
 	reader := core.IssueWriter{Actor: caller, Credential: caller.Credential, CallerProject: project}
 	seen := core.ReferenceSeen(r.Context())
 	visibleTeam := func(teamProject string) bool {
-		return teamProject == answer.TaskWorkflow.Project || teamProject == project || seen(teamProject)
+		return teamProject == answer.TaskWorkflow.Project || project.Is(teamProject) || seen(teamProject)
 	}
 	if err := answer.TaskWorkflow.ProjectNativeSteps(r.Context(), s.Deps.Store.Pool, nil, visibleTeam); err != nil {
 		s.WriteHandlerError(w, r, err)
@@ -203,7 +203,7 @@ func (s *server) mutateTaskGraph(w http.ResponseWriter, r *http.Request, teamIss
 		s.WriteAuthenticationError(w, r, err)
 		return
 	}
-	if !writer.ProvesProjectDaemon(writer.CallerProject) && !(personAllowed && writer.Credential.IsPerson()) {
+	if !writer.ProvesProjectDaemon(writer.CallerProject.Key()) && !(personAllowed && writer.Credential.IsPerson()) {
 		s.WriteHandlerError(w, r, errReportDaemon)
 		return
 	}
@@ -218,7 +218,7 @@ func (s *server) mutateTaskGraph(w http.ResponseWriter, r *http.Request, teamIss
 		return
 	}
 	defer tx.Rollback(ctx)
-	if teamIssue != "" && teamIssue != key && core.LegionProjectOf(teamIssue) != writer.CallerProject {
+	if teamIssue != "" && teamIssue != key && !writer.CallerProject.Is(core.LegionProjectOf(teamIssue)) {
 		s.WriteHandlerError(w, r, core.Errorf(apicode.RunReportForbidden, "the executing daemon must name its own team's issue"))
 		return
 	}
@@ -322,7 +322,7 @@ func (s *server) takeTask(w http.ResponseWriter, r *http.Request) {
 		if err != nil {
 			return nil, false, err
 		}
-		grant, changed, err := workflow.Take(ctx, tx, task, writer.CallerProject, input, authority, func() error {
+		grant, changed, err := workflow.Take(ctx, tx, task, writer.CallerProject.Key(), input, authority, func() error {
 			if !workflow.Open && held != nil && held.TeamIssue != "" && held.TeamIssue != workflow.Issue {
 				// A closed source can recover a saved outside grant on its executing issue.
 				if latest := held.LatestLaunch(); latest != nil {
@@ -355,13 +355,13 @@ func observeOutsideTaskGrant(ctx context.Context, tx pgx.Tx, writer core.IssueWr
 	if err != nil {
 		return workflowstore.TaskGrant{}, err
 	}
-	plan, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.CallerProject, requireArchitectSession)
+	plan, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.CallerProject.Key(), requireArchitectSession)
 	if err != nil {
 		return workflowstore.TaskGrant{}, err
 	}
 	attempt := workflow.Attempt(slot.Attempt)
 	if plan == "" || !workflow.Open || slot.Ready || slot.ClosedAt != nil || slot.Cancelled || attempt == nil || !attempt.Current || attempt.ID != id ||
-		attempt.TeamProject != writer.CallerProject || attempt.TeamIssue != input.TeamIssue || attempt.TeamRun != input.TeamRun ||
+		!writer.CallerProject.Is(attempt.TeamProject) || attempt.TeamIssue != input.TeamIssue || attempt.TeamRun != input.TeamRun ||
 		attempt.Authority.TeamPlanAttempt != plan {
 		return workflowstore.TaskGrant{}, workflowstore.ErrTaskStale
 	}
@@ -408,7 +408,7 @@ func (s *server) closeTask(w http.ResponseWriter, r *http.Request) {
 		input := core.V2Body[report.TaskCloseInput](r)
 		var release string
 		if input.ReleaseID != "" {
-			if !writer.ProvesProjectDaemon(writer.CallerProject) {
+			if !writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
 				return nil, false, errReportDaemon
 			}
 			var err error
@@ -603,7 +603,7 @@ func authorizeTaskLaunchSession(ctx context.Context, tx pgx.Tx, target core.RunR
 	session := headers.Get("X-Dispatch-Task-Session")
 	team := headers.Get("X-Dispatch-Task-Team")
 	binding := headers.Get("X-Dispatch-Task-Binding")
-	if attempt.TeamIssue != "" && writer.CallerProject != attempt.TeamProject {
+	if attempt.TeamIssue != "" && !writer.CallerProject.Is(attempt.TeamProject) {
 		return core.ErrReportSession
 	}
 	if session == "" && team == "" && binding == "" {
