package errortext

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

// OwnErrorSite identifies a Dispatch-authored message by its containing file,
// function and refusal code. File is relative to internal/dispatch.
// A legacy rich body has the key body:<type> until it names its code at WriteBody.
type OwnErrorSite struct{ File, Function, Code string }

// AllowedOwnErrors lists the local errors that can retain their detail. It
// does not exempt logging at these sites or text from an upstream system.
var AllowedOwnErrors = map[OwnErrorSite]string{
	{"api/artifact_rebuild.go", "rebuildDocument", "DocumentLive"}:                                 "Dispatch rejected a rebuild while a live editor owns the document",
	{"api/artifact_rebuild.go", "rebuildDocument", "DocumentLoads"}:                                "Dispatch can load the document without rebuilding it",
	{"api/artifacts.go", "multipartArtifactUpload", "ArtifactInput"}:                               "the caller's multipart request cannot be parsed",
	{"api/artifacts.go", "writeUploadDocumentError", "body:editPreconditionError"}:                 "Dispatch's upload precondition lists the caller's mismatches",
	{"api/artifacts.go", "writeUploadDocumentError", "PreconditionFailed"}:                         "Dispatch's upload precondition lists the caller's mismatches",
	{"api/comment_actions.go", "editCommentAs", "InvalidComment"}:                                  "Dispatch rejected the caller's comment block",
	{"api/decode_v2.go", "readQuery", "InvalidQuery"}:                                              "the caller's query string cannot be parsed",
	{"api/decode_v2.go", "readBounded", "RequestBodyUnreadable"}:                                   "Dispatch could not read the caller's request body",
	{"api/decode_v2.go", "readUpload", "InvalidBody"}:                                              "the caller's body cannot be parsed as declared",
	{"api/decode_v2.go", "writeV2DecodeError", "QueryKeyUnknown"}:                                  "the caller named an undeclared query key",
	{"api/decode_v2.go", "writeV2DecodeError", "body:queryKeyUnknownBody"}:                         "the caller named an undeclared query key",
	{"api/delivery.go", "getDeliveryTimeline", "InvalidQuery"}:                                     "the caller's delivery query cannot be parsed",
	{"api/delivery_measures.go", "getDeliveryMeasures", "InvalidQuery"}:                            "the caller's delivery-measures query cannot be parsed",
	{"api/delivery_pipeline.go", "getDeliveryPipeline", "InvalidQuery"}:                            "the caller's delivery-pipeline query cannot be parsed",
	{"api/delivery_session_groups.go", "writeSessionGroupError", "SessionGroupNotFound"}:           "Dispatch could not find the named group",
	{"api/delivery_session_groups.go", "writeSessionGroupError", "SessionGroupInput"}:              "the caller's group has no sessions",
	{"api/delivery_session_groups.go", "writeSessionGroupError", "SessionInGroup"}:                 "Dispatch already assigned this session to a group",
	{"api/delivery_session_groups.go", "writeSessionGroupError", "SessionGroupNameTaken"}:          "Dispatch already assigned this group name",
	{"api/delivery_session_groups.go", "writeSessionGroupError", "SessionGroupNameIsSessionTitle"}: "the proposed group name is the title of a session",
	{"api/document_test_hooks.go", "writeDocumentTestHookError", "TestHooksOff"}:                   "Dispatch's test hooks are disabled",
	{"api/document_test_hooks.go", "writeDocumentTestHookError", "PausePointInput"}:                "the caller named an invalid pause point",
	{"api/document_test_hooks.go", "writeDocumentTestHookError", "PauseArmed"}:                     "the requested pause is already armed",
	{"api/document_test_hooks.go", "writeDocumentTestHookError", "PauseNotArmed"}:                  "the requested pause is not armed",
	{"api/github_app_installation.go", "getAppInstallation", "GitHubAppUnconfigured"}:              "the handler checks Dispatch's own missing-App-key sentinel",
	{"api/handler_errors.go", "writeHandlerError", "body:foreignChildOpenError"}:                   "Dispatch names the open children the caller can see",
	{"api/handler_errors.go", "writeHandlerError", "ForeignChildOpen"}:                             "Dispatch names the open children the caller can see",
	{"api/handler_errors.go", "writeHandlerError", "body:parentStatusConflictBody"}:                "Dispatch names the issues that the proposed status would leave inconsistent",
	{"api/handler_errors.go", "writeHandlerError", "ParentStatusConflict"}:                         "Dispatch names the issues that the proposed status would leave inconsistent",
	{"api/handler_errors.go", "writeHandlerError", "documentCode"}:                                 "Dispatch's document history classifies its local service, load and newer-content errors",
	{"api/handler_errors.go", "writeHandlerError", "DocServiceUnavailable"}:                        "Dispatch's document history is unavailable",
	{"api/handler_errors.go", "writeHandlerError", "DocumentUnloadable"}:                           "Dispatch cannot load this document version",
	{"api/handler_errors.go", "writeHandlerError", "DocNewerContent"}:                              "Dispatch found new document content since the read",
	{"api/handler_errors.go", "writeHandlerError", "body:editPreconditionError"}:                   "Dispatch's edit precondition lists the caller's mismatches",
	{"api/handler_errors.go", "writeHandlerError", "PreconditionFailed"}:                           "Dispatch's edit precondition lists the caller's mismatches",
	{"api/handler_errors.go", "writeHandlerError", "body:editLostError"}:                           "Dispatch found that the caller's live edit lost",
	{"api/handler_errors.go", "writeHandlerError", "EditLostToConcurrentChange"}:                   "Dispatch found that the caller's live edit lost",
	{"api/handler_errors.go", "writeHandlerError", "InvalidPrecondition"}:                          "the caller supplied an invalid precondition",
	{"api/handler_errors.go", "writeHandlerError", "EditQueueFull"}:                                "Dispatch has too many edits queued to check the precondition",
	{"api/handler_errors.go", "writeHandlerError", "InvalidAskBlock"}:                              "Dispatch could not represent the caller's ask block",
	{"api/handler_errors.go", "writeHandlerError", "InvalidCICheck"}:                               "Dispatch rejected a check in the caller's document",
	{"api/handler_errors.go", "writeHandlerError", "AskBlockText"}:                                 "the caller's ask text does not fit the block format",
	{"api/handler_errors.go", "writeHandlerError", "InvalidOp"}:                                    "Dispatch rejected the caller's edit operation",
	{"api/handler_errors.go", "writeHandlerError", "TargetSpansBlocks"}:                            "the edit target spans Dispatch blocks",
	{"api/handler_errors.go", "writeHandlerError", "TableWidth"}:                                   "the caller's edit makes an invalid Dispatch table",
	{"api/handler_errors.go", "writeHandlerError", "AnchorMissing"}:                                "Dispatch could not find the caller's anchor",
	{"api/handler_errors.go", "writeHandlerError", "AnchorOrphaned"}:                               "Dispatch found an anchor without its target",
	{"api/handler_errors.go", "writeHandlerError", "TargetNotFound"}:                               "Dispatch could not find the caller's edit target",
	{"api/handler_errors.go", "writeHandlerError", "TargetAmbiguous"}:                              "the caller's target matches several positions in the document",
	{"api/handler_errors.go", "writeHandlerError", "InvalidMarkdown"}:                              "Dispatch rejected the caller's Markdown or block pointer",
	{"api/handler_errors.go", "writeHandlerError", "CapExceededTooLarge"}:                          "Dispatch's document size check explains its limit",
	{"api/handler_errors.go", "writeHandlerError", "DocSchema"}:                                    "Dispatch's schema check reports which element is outside the schema",
	{"api/handler_errors.go", "writeHandlerError", "DocSchemaInternal"}:                            "Dispatch's schema check rejected a tree that the write produced",
	{"api/handler_errors.go", "writeHandlerError", "IssueClosed"}:                                  "Dispatch rejected the write to a closed issue",
	{"api/id_prefix.go", "writeAmbiguousID", "body:map"}:                                           "Dispatch's ID prefix matched more than one item",
	{"api/id_prefix.go", "writeAmbiguousID", "IDAmbiguous"}:                                        "Dispatch's ID prefix matched more than one item",
	{"api/issue_claim.go", "writeClaimError", "body:issueClaimedError"}:                            "Dispatch's claim conflict names the existing claim",
	{"api/issue_claim.go", "writeClaimError", "IssueClaimed"}:                                      "Dispatch's claim conflict names the existing claim",
	{"api/messages.go", "validateCreateMessage", "MessageInput"}:                                   "Dispatch could not parse the caller's message target",
	{"api/near_copy_checks.go", "getNearCopyChecks", "InvalidQuery"}:                               "the caller's near-copy query cannot be parsed",
	{"api/plans.go", "putIssuePlanFrom", "PlanInput"}:                                              "Dispatch rejected the caller's plan",
	{"api/plans.go", "putIssuePlanFrom", "PlanOtherIssue"}:                                         "Dispatch found the plan already belongs to another issue",
	{"api/plans.go", "listProjectPlans", "InvalidQuery"}:                                           "the caller's plan query cannot be parsed",
	{"api/post_history.go", "writePostHistory", "InvalidQuery"}:                                    "the caller's post-history query cannot be parsed",
	{"api/priorities.go", "refusePriorityWrite", "RankInput"}:                                      "Dispatch rejected the requested rank neighbor",
	{"api/related_routes.go", "getRelatedChecks", "InvalidQuery"}:                                  "the caller's related-routes query cannot be parsed",
	{"api/request_keys.go", "keyedWrites", "RequestBodyUnreadable"}:                                "the caller's keyed request body cannot be read",
	{"api/results_deploys.go", "createDeploy", "DeployInput"}:                                      "the caller's deployment request cannot be decoded",
	{"api/results_deploys.go", "recordDeploy", "DeployNotNewest"}:                                  "Dispatch found a newer recorded deployment",
	{"api/search_coverage.go", "searchCoverage", "SearchCoverageNotFilled"}:                        "Dispatch has not yet filled its coverage counts",
	{"api/search_coverage.go", "searchCoverage", "SearchCoverageFoldBehind"}:                       "Dispatch's pending coverage deltas exceed its read bound",
	{"api/server.go", "asOfGate", "InvalidAsOf"}:                                                   "the caller's as-of time cannot be parsed",
	{"api/server.go", "blockBoundError", "DecisionBlockInBody"}:                                    "Dispatch rejected a decision block in the caller's text",
	{"api/server.go", "blockBoundError", "CapExceeded"}:                                            "Dispatch's size check explains its limit",
	{"api/server.go", "readJSONBodyAllowingNUL", "InvalidJSON"}:                                    "the caller's request is not valid JSON",
	{"api/state.go", "putUserState", "body:userStateStaleError"}:                                   "Dispatch's stale write error accompanies the current state",
	{"api/state.go", "putUserState", "StateStale"}:                                                 "Dispatch's stale write error accompanies the current state",
	{"api/steps.go", "writeIssueStep", "unmade"}:                                                   "Dispatch has not created the named step",
	{"api/steps.go", "writeIssueStep", "StepInput"}:                                                "Dispatch rejected the caller's step",
	{"api/steps.go", "writeIssueStep", "StepOtherIssue"}:                                           "Dispatch found the step belongs to another issue",
	{"api/v2_me.go", "markItemWrite", "InvalidJSON"}:                                               "the caller's mark cannot be decoded",
	{"api/v2_me.go", "writeMarks", "body:markStaleV2"}:                                             "Dispatch's stale write error accompanies the current mark",
	{"api/v2_me.go", "writeMarks", "StateStale"}:                                                   "Dispatch's stale write error accompanies the current mark",
	{"routes/router.go", "authCallback", "codeAuthParamsInvalid"}:                                  "the callback parameters cannot be parsed after the issuer error is excluded",
	{"routes/router.go", "authCallback", "AuthParamsInvalid"}:                                      "the callback parameters cannot be parsed after the issuer error is excluded",
}

func allowed(pass *analysis.Pass, s site) bool {
	if s.sink.kind == logSink {
		return false
	}
	code := siteCode(pass, s)
	pkg, _ := strings.CutPrefix(pass.Pkg.Path(), dispatchPrefix)
	file := pkg + "/" + s.file
	if file == "routes/router.go" && s.owner == "authCallback" &&
		(code == "codeAuthParamsInvalid" || code == "AuthParamsInvalid") && !localCallbackError(pass, s) {
		return false
	}
	return AllowedOwnErrors[OwnErrorSite{file, s.owner, code}] != ""
}

// ParseCallback can return an issuer's text. A negative errors.As guard, or
// an early return in its positive branch, separates the local parse error.
func localCallbackError(pass *analysis.Pass, s site) bool {
	message, _ := ast.Unparen(s.call.Args[s.sink.message]).(*ast.CallExpr)
	if message == nil {
		return false
	}
	selection, _ := ast.Unparen(message.Fun).(*ast.SelectorExpr)
	if selection == nil || selection.Sel.Name != "Error" {
		return false
	}
	errID, ok := ast.Unparen(selection.X).(*ast.Ident)
	if !ok {
		return false
	}
	sameAs := func(expr ast.Expr) bool {
		call, ok := ast.Unparen(expr).(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return false
		}
		callee := typeutil.StaticCallee(pass.TypesInfo, call)
		if callee == nil || callee.Pkg() == nil || callee.Pkg().Path() != "errors" || callee.Name() != "As" {
			return false
		}
		id, ok := ast.Unparen(call.Args[0]).(*ast.Ident)
		if !ok || pass.TypesInfo.ObjectOf(id) != pass.TypesInfo.ObjectOf(errID) {
			return false
		}
		ptr, ok := ast.Unparen(call.Args[1]).(*ast.UnaryExpr)
		if !ok || ptr.Op != token.AND {
			return false
		}
		path, name := namedType(pass.TypesInfo.TypeOf(ptr.X))
		return path == dispatchPrefix+"auth" && name == "CallbackError"
	}
	for _, group := range s.groups {
		block, ok := group.(*ast.BlockStmt)
		if !ok {
			continue
		}
		for _, stmt := range block.List {
			br, ok := stmt.(*ast.IfStmt)
			if !ok || br.Pos() >= s.call.Pos() {
				continue
			}
			if br.Body.Pos() < s.call.Pos() && s.call.End() <= br.Body.End() {
				if not, ok := ast.Unparen(br.Cond).(*ast.UnaryExpr); ok && not.Op == token.NOT && sameAs(not.X) {
					return true
				}
			}
			if sameAs(br.Cond) {
				if br.Else != nil && br.Else.Pos() < s.call.Pos() && s.call.End() <= br.Else.End() {
					return true
				}
				if br.End() < s.call.Pos() && len(br.Body.List) > 0 {
					if _, ok := br.Body.List[len(br.Body.List)-1].(*ast.ReturnStmt); ok {
						return true
					}
				}
			}
		}
	}
	return false
}

func siteCode(pass *analysis.Pass, s site) string {
	if s.sink.kind == legacyBodySink {
		t := pass.TypesInfo.TypeOf(s.call.Args[s.sink.message])
		if _, ok := t.Underlying().(*types.Map); ok {
			return "body:map"
		}
		_, name := namedType(t)
		return "body:" + name
	}
	if s.sink.code < 0 || s.sink.code >= len(s.call.Args) {
		return ""
	}
	switch expr := ast.Unparen(s.call.Args[s.sink.code]).(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		return expr.Sel.Name
	case *ast.BasicLit:
		if value := pass.TypesInfo.Types[expr].Value; value != nil && value.Kind() == constant.String {
			return constant.StringVal(value)
		}
	}
	return ""
}
