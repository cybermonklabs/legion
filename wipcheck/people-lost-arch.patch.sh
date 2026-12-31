diff --git a/packages/envoy/internal/dispatch/api/core/issue_status_rights.go b/packages/envoy/internal/dispatch/api/core/issue_status_rights.go
index e173e923be5..26bb74a4457 100644
--- a/packages/envoy/internal/dispatch/api/core/issue_status_rights.go
+++ b/packages/envoy/internal/dispatch/api/core/issue_status_rights.go
@@ -161,10 +161,25 @@ func authorizeRootDisplayStatus(ctx context.Context, q Queryer, writer IssueWrit
 	return statusWriteRefusal(fmt.Sprintf("%s stays %s: only the issue architect's proven session can move it to %s.", step.Key, step.StatusBefore, status))
 }
 
+// AuthorizeManagementWrite decides whether writer may change the status or the parent of an issue. A
+// session whose token lost the issue's project keeps the refusals that its role brings and none of the
+// role's rights: its write has to be open to the role's holder, and to a session that holds no role.
 func (s *Server) AuthorizeManagementWrite(ctx context.Context, q Queryer, writer IssueWriter, step IssueWriteStep, provenSessions bool, labels *[]string, attribute bool) (statusAuthorization, error) {
 	if step.fold {
 		return authorizeChildFold(ctx, q, writer, step)
 	}
+	var session string
+	if writer.Credential != nil {
+		session = writer.Credential.Session
+	}
+	authorization, err := s.authorizeManagementWriteAs(ctx, q, session, writer, step, provenSessions, labels, attribute)
+	if err != nil || writer.CallerProject.Allows(step.Project) {
+		return authorization, err
+	}
+	return s.authorizeManagementWriteAs(ctx, q, "", writer, step, provenSessions, labels, attribute)
+}
+
+func (s *Server) authorizeManagementWriteAs(ctx context.Context, q Queryer, session string, writer IssueWriter, step IssueWriteStep, provenSessions bool, labels *[]string, attribute bool) (statusAuthorization, error) {
 	changesStatus, changesParent := step.ChangesStatus(), step.ChangesParent()
 	rootDisplay := changesStatus && (*step.StatusAfter == "testing" || *step.StatusAfter == "needs_review") &&
 		(step.ParentBefore == nil || changesParent && step.ParentAfter == nil)
@@ -185,12 +200,8 @@ func (s *Server) AuthorizeManagementWrite(ctx context.Context, q Queryer, writer
 		parent = step.ParentAfter
 	}
 	var before, after childStatusScope
-	var session string
 	var err error
 	if proven || rootDisplay || step.ParentBefore != nil || parent != nil || status == "backlog" {
-		if writer.Credential != nil && writer.CallerProject.Allows(step.Project) {
-			session = writer.Credential.Session
-		}
 		before, err = readChildStatusScope(ctx, q, step.Key, step.ParentBefore, nil, session, provenSessions)
 		if err != nil {
 			return authorization, err
