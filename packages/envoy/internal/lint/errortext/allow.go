package errortext

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ssa"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// ownErrorSite identifies a Dispatch-authored message by its containing file,
// function and refusal code. file is relative to internal/dispatch.
// A wrapper writer (refusalWriterFact) is a site of its own: the call, in its caller's function,
// with the code the wrapper writes.
type ownErrorSite struct{ file, function, code string }

// allowedOwnErrors lists the local errors that can retain their detail. It
// does not exempt logging at these sites or text from an upstream system. An entry that lets no
// refusal carry error text is reported at its file's package clause (reportStale).
var allowedOwnErrors = map[ownErrorSite]string{
	{"api/artifact_rebuild.go", "rebuildDocument", "DocumentLive"}:                                 "Dispatch rejected a rebuild while a live editor owns the document",
	{"api/artifact_rebuild.go", "rebuildDocument", "DocumentLoads"}:                                "Dispatch can load the document without rebuilding it",
	{"api/artifacts.go", "multipartArtifactUpload", "ArtifactInput"}:                               "the caller's multipart request cannot be parsed",
	{"api/artifacts.go", "writeUploadDocumentError", "PreconditionFailed"}:                         "Dispatch's upload precondition lists the caller's mismatches",
	{"api/artifacts.go", "writeOutsideSchemaText", "DocSchema"}:                                    "Dispatch's schema check reports which element is outside the schema",
	{"api/comment_actions.go", "editCommentAs", "InvalidComment"}:                                  "Dispatch rejected the caller's comment block",
	{"api/decode_v2.go", "readQuery", "InvalidQuery"}:                                              "the caller's query string cannot be parsed",
	{"api/decode_v2.go", "readBounded", "RequestBodyUnreadable"}:                                   "Dispatch could not read the caller's request body",
	{"api/decode_v2.go", "readUpload", "InvalidBody"}:                                              "the caller's body cannot be parsed as declared",
	{"api/decode_v2.go", "writeV2DecodeError", "QueryKeyUnknown"}:                                  "the caller named an undeclared query key",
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
	{"api/handler_errors.go", "writeHandlerError", "ForeignChildOpen"}:                             "Dispatch names the open children the caller can see",
	{"api/handler_errors.go", "writeHandlerError", "ParentStatusConflict"}:                         "Dispatch names the issues that the proposed status would leave inconsistent",
	{"api/handler_errors.go", "writeHandlerError", "documentCode"}:                                 "Dispatch's document history classifies its local service, load and newer-content errors",
	{"api/handler_errors.go", "writeHandlerError", "PreconditionFailed"}:                           "Dispatch's edit precondition lists the caller's mismatches",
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
	{"api/id_prefix.go", "writeAmbiguousID", "IDAmbiguous"}:                                        "Dispatch's ID prefix matched more than one item",
	{"api/issue_claim.go", "writeClaimError", "IssueClaimed"}:                                      "Dispatch's claim conflict names the existing claim",
	{"api/members.go", "putMember", "MemberInput"}:                                                 "Dispatch rejected the caller's member kind or email",
	{"api/members.go", "putMember", "MemberNotFound"}:                                              "Dispatch names the email nobody has signed in with",
	{"api/messages.go", "validateCreateMessage", "MessageInput"}:                                   "Dispatch could not parse the caller's message target",
	{"api/near_copy_checks.go", "getNearCopyChecks", "InvalidQuery"}:                               "the caller's near-copy query cannot be parsed",
	{"api/plans.go", "putIssuePlanFrom", "PlanInput"}:                                              "Dispatch rejected the caller's plan",
	{"api/plans.go", "putIssuePlanFrom", "PlanOtherIssue"}:                                         "Dispatch found the plan already belongs to another issue",
	{"api/plans.go", "listProjectPlans", "InvalidQuery"}:                                           "the caller's plan query cannot be parsed",
	{"api/post_history.go", "writePostHistory", "InvalidQuery"}:                                    "the caller's post-history query cannot be parsed",
	{"api/priorities.go", "refusePriorityWrite", "RankInput"}:                                      "Dispatch rejected the requested rank neighbor",
	{"api/project_access.go", "writeAccessError", "ProjectNotFound"}:                               "Dispatch's access store says no project has the caller's key",
	{"api/project_access.go", "writeAccessError", "OwnerNotAllowed"}:                               "Dispatch's access store says who may own a project",
	{"api/project_access.go", "writeAccessError", "ProjectAccessInput"}:                            "Dispatch's access store says how a principal or a visibility is named",
	{"api/project_access.go", "writeAccessError", "AccessListFull"}:                                "Dispatch's access store names the access list's limit",
	{"api/project_access.go", "writeAccessError", "MachineLoginApprovalInFlight"}:                  "Dispatch's store says another holder has the person's machine-login approval lock",
	{"api/project_delivery.go", "getProjectDelivery", "InvalidQuery"}:                              "the caller's project delivery window cannot be parsed",
	{"api/project_pipeline.go", "getProjectPipeline", "InvalidQuery"}:                              "the caller's project pipeline time cannot be parsed",
	{"api/related_routes.go", "getRelatedChecks", "InvalidQuery"}:                                  "the caller's related-routes query cannot be parsed",
	{"api/request_keys.go", "keyedWrites", "RequestBodyUnreadable"}:                                "the caller's keyed request body cannot be read",
	{"api/results_deploys.go", "createDeploy", "DeployInput"}:                                      "the caller's deployment request cannot be decoded",
	{"api/results_deploys.go", "recordDeploy", "DeployNotNewest"}:                                  "Dispatch found a newer recorded deployment",
	{"api/search_coverage.go", "searchCoverage", "SearchCoverageNotFilled"}:                        "Dispatch has not yet filled its coverage counts",
	{"api/search_coverage.go", "searchCoverage", "SearchCoverageFoldBehind"}:                       "Dispatch's pending coverage deltas exceed its read bound",
	{"api/session_moves.go", "createSessionMove", "SessionMoveNonPerson"}:                          "Dispatch's own sentinel for a registration that names a service principal",
	{"api/session_moves.go", "createSessionMove", "NotAuthor"}:                                     "Dispatch's own sentinel for a registration of an unsupported principal type",
	{"api/session_moves.go", "createSessionMove", "EnvoyUnavailable"}:                              "Dispatch's own sentinel for a registration owner it cannot confirm",
	{"api/session_moves.go", "consumeSessionMove", "NotAuthor"}:                                    "Dispatch's own sentinels for a move that does not match its reservation or owner",
	{"api/session_moves.go", "consumeSessionMove", "AlreadyActioned"}:                              "Dispatch's own sentinel for a move a newer assignment supersedes",
	{"api/session_moves.go", "assignSessionMove", "EnvoyUnavailable"}:                              "Dispatch's own sentinel for a registration owner it cannot confirm",
	{"api/session_moves.go", "assignSessionMove", "SessionMoveNonPerson"}:                          "Dispatch's own sentinel for a registration that names a service principal",
	{"api/session_moves.go", "assignSessionMove", "NotAuthor"}:                                     "Dispatch's own sentinels for an owner conflict or an unsupported principal type",
	{"api/session_moves.go", "assignSessionMove", "AlreadyActioned"}:                               "Dispatch's own sentinel for a move a newer assignment supersedes",
	{"api/server.go", "asOfGate", "InvalidAsOf"}:                                                   "the caller's as-of time cannot be parsed",
	{"api/server.go", "blockBoundError", "DecisionBlockInBody"}:                                    "Dispatch rejected a decision block in the caller's text",
	{"api/server.go", "blockBoundError", "CapExceeded"}:                                            "Dispatch's size check explains its limit",
	{"api/state.go", "putUserState", "StateStale"}:                                                 "Dispatch's stale write error accompanies the current state",
	{"api/steps.go", "writeIssueStep", "unmade"}:                                                   "Dispatch has not created the named step",
	{"api/steps.go", "writeIssueStep", "StepInput"}:                                                "Dispatch rejected the caller's step",
	{"api/steps.go", "writeIssueStep", "StepOtherIssue"}:                                           "Dispatch found the step belongs to another issue",
	{"api/v2_me.go", "markItemWrite", "InvalidJSON"}:                                               "the caller's mark cannot be decoded",
	{"api/v2_me.go", "writeMarks", "StateStale"}:                                                   "Dispatch's stale write error accompanies the current mark",
	{"routes/router.go", "authCallback", "AuthParamsInvalid"}:                                      "the callback parameters cannot be parsed after the issuer error is excluded",
	{"routes/github_link.go", "authGitHubCallback", "GitHubLinkParamsInvalid"}:                     "the GitHub link callback's parameters cannot be parsed after GitHub's error is excluded",
	{"api/attestations.go", "recordIssueAttestation", "StepInput"}:                                 "Dispatch rejected the caller's attestation",
	{"api/block_cut_hook.go", "seedBlockCut", "BlockNotFound"}:                                     "the test hook names a block Dispatch has not indexed",
	{"api/block_cut_hook.go", "seedBlockCut", "InvalidBody"}:                                       "the test hook names a block Dispatch recorded no text of",
	{"api/handler_errors.go", "writeHandlerError", "AnsweredAskKept"}:                              "Dispatch names the answered ask an upload kept",
	{"api/handler_errors.go", "writeHandlerError", "InvalidCheckBranches"}:                         "Dispatch rejected the caller's check branches",
	{"api/handler_errors.go", "writeHandlerError", "AuthorNamesNobody"}:                            "Dispatch's own sentinel for an author it cannot prove",
	{"api/handler_errors.go", "writeHandlerError", "NotFound"}:                                     "Dispatch's own sentinel for a pointer the node does not hold",
	{"api/handler_errors.go", "writeHandlerError", "FindCrossesSpan"}:                              "Dispatch names the span the caller's find crosses",
	{"api/handler_errors.go", "writeHandlerError", "InsertDoesNotFit"}:                             "Dispatch names where the caller's insert can be placed",
	{"api/handler_errors.go", "writeHandlerError", "ArtifactDeleted"}:                              "Dispatch names who deleted the document and when",
	{"api/legion_observations.go", "readLegionObservationsQuery", "InvalidQuery"}:                  "the caller's query string cannot be parsed",
	{"api/premortem_convert.go", "convertPremortemRoute", "ArtifactInput"}:                         "Dispatch rejected the caller's pre-mortem entries",
	{"api/premortem_convert.go", "convertPremortemRoute", "InvalidPointer"}:                        "Dispatch names the caller's pointer it cannot write",
	{"api/premortem_convert.go", "convertPremortemRoute", "ArtifactNotFound"}:                      "Dispatch names the document the caller's pre-mortem lacks",
	{"api/premortem_convert.go", "convertPremortemRoute", "BlockIndexOwed"}:                        "Dispatch rejected the caller's pre-mortem entries while it owes the block index",
	{"api/server.go", "invalidJSONBody", "InvalidJSON"}:                                            "the caller's request is not valid JSON",
	{"api/steps.go", "writeIssueStep", "StepWriter"}:                                               "Dispatch names the writer the step belongs to",
	{"api/stored_version_hook.go", "seedStoredVersion", "InvalidBody"}:                             "the test hook's seed breaks Dispatch's own seed rules",
	{"api/stored_version_hook.go", "seedStoredVersion", "PreconditionFailed"}:                      "the test hook's seed holds more than its content",
}

// callbackSites are the entries of the allow list whose message is the text of the error
// auth.ParseCallback returned, which holds the issuer's own words where it is a CallbackError:
// the list allows them only where those are ruled out (localCallbackError).
var callbackSites = map[ownErrorSite]bool{
	{"routes/router.go", "authCallback", "AuthParamsInvalid"}:                  true,
	{"routes/github_link.go", "authGitHubCallback", "GitHubLinkParamsInvalid"}: true,
}

// allowed is the entry of the allow list that lets the refusal at s, whose sink counts args in
// block, carry error text, and false where none does: a log beside a refusal never may.
func allowed(pass *analysis.Pass, s site, args []ssa.Value, block *ssa.BasicBlock) (ownErrorSite, bool) {
	if s.sink.kind == logSink {
		return ownErrorSite{}, false
	}
	pkg, _ := strings.CutPrefix(pass.Pkg.Path(), report.DispatchPrefix)
	entry := ownErrorSite{pkg + "/" + s.file, s.owner, siteCode(pass, s)}
	if callbackSites[entry] && !localCallbackError(args, block, s) {
		return ownErrorSite{}, false
	}
	return entry, allowedOwnErrors[entry] != ""
}

// reportStale reports, at its file's package clause, each entry of the allow list for a file of
// the pass's package that let no refusal carry error text (used): its site is gone, or writes no
// error text any longer.
func reportStale(pass *analysis.Pass, used map[ownErrorSite]bool) {
	pkg, _ := strings.CutPrefix(pass.Pkg.Path(), report.DispatchPrefix)
	clauses := make(map[string]token.Pos, len(pass.Files))
	for _, file := range pass.Files {
		clauses[pkg+"/"+filepath.Base(pass.Fset.File(file.Pos()).Name())] = file.Package
	}
	var stale []ownErrorSite
	for entry := range allowedOwnErrors {
		if _, ok := clauses[entry.file]; ok && !used[entry] {
			stale = append(stale, entry)
		}
	}
	slices.SortFunc(stale, func(a, b ownErrorSite) int {
		return cmp.Or(strings.Compare(a.file, b.file), strings.Compare(a.function, b.function), strings.Compare(a.code, b.code))
	})
	for _, entry := range stale {
		report.Reportf(pass, clauses[entry.file], "the allow list names %s's refusal of code %s in %s, and no refusal there carries error text: remove the entry", entry.function, entry.code, entry.file)
	}
}

// localCallbackError reports whether the message of the refusal at s, whose sink counts args in
// block, is the text of the error auth.ParseCallback returned, alone or after a constant, on a
// path where errors.As found no *auth.CallbackError in it: ParseCallback answers the issuer's
// words as a CallbackError, and writes each other error itself.
func localCallbackError(args []ssa.Value, block *ssa.BasicBlock, s site) bool {
	if s.sink.message < 0 || s.sink.message >= len(args) {
		return false
	}
	text := args[s.sink.message]
	if sum, ok := text.(*ssa.BinOp); ok && sum.Op == token.ADD {
		if _, prefix := sum.X.(*ssa.Const); !prefix {
			return false
		}
		text = sum.Y
	}
	message, ok := text.(*ssa.Call)
	if !ok || !message.Call.IsInvoke() || message.Call.Method.Name() != "Error" {
		return false
	}
	err := message.Call.Value
	if !parsedCallback(err) {
		return false
	}
	for _, use := range *err.Referrers() {
		as, ok := use.(*ssa.Call)
		if !ok || !isFunc(as.Call.StaticCallee(), "errors", "As") || len(as.Call.Args) != 2 || as.Call.Args[0] != err || !callbackTarget(as.Call.Args[1]) {
			continue
		}
		for _, guard := range *as.Referrers() {
			branch, ok := guard.(*ssa.If)
			if !ok {
				continue
			}
			// The block errors.As's false edge leads to, entered by no other edge, comes before
			// every path to the refusal.
			notFound := branch.Block().Succs[1]
			if len(notFound.Preds) == 1 && notFound.Dominates(block) {
				return true
			}
		}
	}
	return false
}

// parsedCallback reports whether err is the error result of a call of auth.ParseCallback.
func parsedCallback(err ssa.Value) bool {
	result, ok := err.(*ssa.Extract)
	if !ok {
		return false
	}
	call, ok := result.Tuple.(*ssa.Call)
	return ok && isFunc(call.Call.StaticCallee(), report.DispatchPrefix+"auth", "ParseCallback") &&
		result.Index == call.Call.Signature().Results().Len()-1
}

// callbackTarget reports whether target, the target errors.As fills, points at a
// *auth.CallbackError.
func callbackTarget(target ssa.Value) bool {
	boxed, ok := target.(*ssa.MakeInterface)
	if !ok {
		return false
	}
	pointer, ok := boxed.X.Type().Underlying().(*types.Pointer)
	if !ok {
		return false
	}
	pkg, name := namedType(pointer.Elem())
	return pkg == report.DispatchPrefix+"auth" && name == "CallbackError"
}

// isFunc reports whether fn is the function name of the package at pkg.
func isFunc(fn *ssa.Function, pkg, name string) bool {
	if fn == nil {
		return false
	}
	obj, ok := fn.Object().(*types.Func)
	return ok && obj.Pkg() != nil && obj.Pkg().Path() == pkg && obj.Name() == name
}

func siteCode(pass *analysis.Pass, s site) string {
	if s.code == nil {
		return s.sink.fixed
	}
	switch expr := ast.Unparen(s.code).(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		return expr.Sel.Name
	case *ast.BasicLit:
		if value, ok := astread.StringValue(pass, expr); ok {
			return value
		}
	}
	return ""
}
