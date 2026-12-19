"""Writes modules.tsv: each var-block name of codes.go and conditions.go with its module and, for a
judgment call, the reason. Refuses a name assigned twice, a name no block declares and a declared
name left unassigned."""
import re
import sys

# (file, module) -> names; "J" maps a name to the reason of a judgment call.
A = {}
J = {}


def put(file, module, names, why=None):
    for n in names.split():
        key = (file, n)
        if key in A:
            sys.exit(f"{file} {n} assigned twice")
        A[key] = module
        if why:
            J[key] = why


C, K = "codes.go", "conditions.go"

# codes.go, block 1 (both)
put(C, "posts", """AcceptAlreadyAccepted AcceptFailed AcceptForbidden AcceptNotAsideOrSteer AcceptNotDirect
    AcceptNotRequestedByAuthor AcceptNotRequestedByPerson AcceptNotWrittenByPerson AcceptStale AcceptSuperseded
    AcceptWrittenByAgent AlreadyActioned CommentIDInput CommentNotFound DeleteContended InvalidComment
    InvalidMessage InvalidSuggestion MentionInput MessageIDInput MessageInput MessageNotFound MessageTargetChanged
    NotAnIssueMessage PostDeleted QueuedOnBus ReplyForbidden RouteChanged ThreadForbidden ThreadIDInput
    TurnRequiresAsk""")
put(C, "posts", "DecisionBlockInBody",
    "a post's body holding a decision block (comment and message writes, v2_threads.go); its v2 condition is BodyHoldsDecisionBlock, posts' too (scout: documents)")
put(C, "posts", "SessionRequired",
    "a direct conversation read with no session named (messages.go; DirectThreadWithoutSession), not a credential rule (scout: identity)")
put(C, "identity", """ActorKind ActorSessionMismatch AgentSecretsAccountTokenUnreadable AgentSecretsUnavailable
    AgentTokenInput BrokerTokenKeyMismatch BrokerTokenNotASession BrokerTokenNotActive BrokerTokenProofInvalid
    BrokerTokenRateLimited BrokerUnavailable OAuthScopeRequired OIDCIssuerUnavailable OIDCTokenInvalid
    BrowserSignInRequired ResultsOnlyToken SessionScope TokenIDInput TokenRevoked TokenScopesInput Unauthorized""")
put(C, "identity", "ApproverMeOnly",
    "a credential request's approver (credential_requests.go only), not an ask's (scout: asks)")
put(C, "identity", "InvalidDecision",
    "the secrets broker's INVALID_DECISION on a credential request's decision (credential_requests.go, v2_credentials.go; codes.go's broker block names it), not a document decision (scout: documents)")
put(C, "issues", """AdvancesInput AdvancesRevision AmbiguousIssueRef AssigneeNotAllowed BlockedByInput ClaimContended
    DueDateInput ExternalLinkTaken ExternalProjectMismatch ForeignChildOpen InvalidAdvances InvalidClosedBefore
    InvalidClosedSince InvalidClosedWindow InvalidIssue InvalidIssueRef InvalidRouteStatus InvalidStatus
    IssueChanged IssueClaimed IssueClosed IssueNotFound IssueCreateScopeRequired LabelsInput NearCopyCheckIDInput
    NearCopyCheckNotFound NeedsInput ParentContended ParentStatusConflict StatusChangeInput StatusWriteInput
    PossibleDuplicate WriteIDTaken RankContended RankInput RouteInvalid""")
put(C, "issues", "InvalidPriority",
    "an issue's own priority value on issue create and list (issue_create.go, issue_queries.go); its v2 condition PriorityInvalid is an issue write's (scout: priorities)")
put(C, "issues", "InvalidURL",
    "an issue's external link URL (issue_refs.go, PATCH /issues/{key}) and no other route (scout: platform)")
put(C, "agents", """AgentHistoryNoAnswer AgentNoAnswer FrameInput InterruptInput InvalidSessionID SessionIDInput
    StreamUnavailable""")
put(C, "agents", "EnvoyUnsubscribeFailed NotRemovable SubscriberNotFound",
    "an owner's subscribers (subscribers.go): agent sessions whose Envoy interests hold an issue's or a document's topics (scout: posts, NotRemovable documents)")
put(C, "documents", """AnchorMissing AnchorOrphaned ArtifactAgentOwned ArtifactDeleted ArtifactInput
    ArtifactKindMismatch ArtifactLinked ArtifactNameTaken ArtifactNotFound ArtifactNotUntouched ArtifactPrimary
    ArtifactProjectDocument ArtifactReferenceAmbiguous ArtifactRoleName DecisionsAreNodes DocNewerContent
    DocServiceUnavailable DocumentLive DocumentLoads DocumentRetired DocumentUnloadable EditLostToConcurrentChange
    EditQueueFull FindCrossesSpan InsertDoesNotFit InvalidAnchor InvalidArtifact InvalidMarkdown InvalidOp
    InvalidPrecondition InvalidReview InvalidVersion NotDocument NotPlanDocument NotSpecDocument
    NoVerificationDocument NoVersion PlanApprovedByReview ReplaceFields RestoreNotAvailable ReviewVersionMoved
    SpecForm SummaryInput TableWidth TargetAmbiguous TargetNotFound TargetSpansBlocks VersionNotFound""")
put(C, "documents", "ApprovalWaitsOnHuman",
    "POST /artifacts/{id}/approval-requests (reviews.go), a document route; its v2 condition ApprovalWaitsOnPerson is documents' (scout: asks)")
put(C, "documents", "ReasonRequired",
    "a document review's request for changes with no reason (reviews.go); its v2 condition ReasonMissing is documents' (scout: asks)")
put(C, "documents", "DurationInput PauseArmed PauseNotArmed PausePointInput TestHookFailed TestHooksOff WaitInput",
    "the document service's test hooks (document_test_hooks.go) alone answer them (scout: platform, delivery, agents)")
put(C, "asks", """AnsweredAskKept AskAnswerChanged AskAnswered AskApprovalReview AskBlockText AskEdited AskIDInput
    AskKindFixed AskKindInput AskNotDeclinable AskNotOpen AskResolved AskRevisionRequired AskStateInvalid
    FollowerForbidden FollowerInput FollowerNotFound InvalidAnswer InvalidAsk InvalidAskBlock InvalidAskState
    InvalidAskThread InvalidResolution NotAnswerer""")
put(C, "asks", "AuthorSessionOrProjectConflict AuthorSessionOrProjectRequired",
    "the open-ask list's author_session/project scope (asks.go, listOpenAsks) (scout: graph)")
put(C, "asks", "SnoozeInput",
    "an ask's snooze (ask_snooze.go, the ask mark of /me/marks) (scout: issues)")
put(C, "graph", "InvalidReference ReferencesTimeout")
put(C, "graph", "BlockIndexOwed",
    "the reference, lens and node-address reads (ReferencedBlockIndexOwed) answer it (scout: documents)")
put(C, "graph", "DecisionChanged InvalidKeep",
    "the keep of a decision, PUT /issues/{key}/decisions/{block_id}/state (decisions.go, model.DecisionKeep, decisionread is graph's) (scout: documents)")
put(C, "broadcast", "BroadcastEmpty BroadcastInput BroadcastNotFound",
    "dispatch-broadcast.md claims api/broadcasts.go, their handler (scout: posts)")
put(C, "checks", """CheckAmbiguous CheckContended CheckProvedByCI InvalidCheckBranches InvalidCICheck
    NegativeControlRequired ResultCommitUnknown ResultContradicts ResultIDInput ResultInput ResultNotFound
    ResultRetracted RetractionForbidden RetractionInput UnknownCheck""")
put(C, "architecture", "SourceAccess SourceInput SourceNotFound")
put(C, "architecture", "ComponentsInput",
    "an issue's architecture components (issue_components.go); the component ids are the architecture tree's (scout: architecture [J issues])")
put(C, "platform", """DatabaseUnavailable EnvoyRefilling EnvoyUnavailable FeatureOff InternalError InvalidBody
    InvalidJSON InvalidKind InvalidLimit InvalidOffset InvalidQuery InvalidSince InvalidState InvalidUTF8
    JSONContentType NotFound NULCharacter RequestBodyUnreadable RequestTooLarge ShuttingDown SlowWriteCutOff
    WebBuildRequired""")
put(C, "platform", "FileMissing",
    "file bytes the file store does not hold (artifact_files.go; FileBytesMissing), with the file store's other codes (scout: documents)")
put(C, "platform", "InvalidUpdatedSince",
    "serves several modules: the issue list (issue_queries.go) and search (search_request.go) (scout: search)")
put(C, "platform", "NotAuthor",
    "serves several modules: a correction of a comment or a message (posts) and an ask's reword, resolve or retraction (asks) (scout: posts)")
put(C, "platform", "OwnerInvalid",
    "serves several modules: the owner query of anchors, asks, comments, events and logs ('exactly one issue or artifact') (scout: projects)")
put(C, "platform", "PreconditionFailed",
    "serves several modules: a document write's precondition (documents) and a comment body's If-Match (posts) (scout: documents)")
put(C, "platform", "StateStale",
    "serves several modules: /me/state and the marks of /me/marks, whose kinds are issue, agent, document, thread, message and ask (scout: platform)")
put(C, "deploys", "DeployCommitUnknown DeployInput DeployNotNewest RunIDInput")
put(C, "delivery", "DeliveryNotConfigured DeliverySettingsAccess DeliverySettingsInput")
put(C, "delivery", "SessionGroupIDInput SessionGroupInput SessionGroupNameIsSessionTitle SessionGroupNameTaken SessionInGroup",
    "the Delivery page's session groups, stored by package delivery (delivery/groups.go) (scout: agents)")
put(C, "github", "GitHubAppUnconfigured GitHubUnreadable InvalidRepository")
put(C, "github", "NothingToAge",
    "the GitHub test hook (github_test_hooks.go) alone answers it (scout: platform)")
put(C, "going", "GoingAskerNamesNobody GoingInput GoingRequestNotFound")
put(C, "legion", """HandoffForbidden HandoffIDInput HandoffInput HandoffNotFound InvalidRoleHolder LegionNotConfigured
    LegionSettingInput RoleHolderForbidden RoleHolderNotProven""")
put(C, "priorities", "PriorityChanged PriorityExists PriorityInput PriorityNotFound")
put(C, "projects", "InvalidProject ProjectExists ProjectNotFound ProjectScope ProjectScopeDeployment")
put(C, "search", """ExcludeIssueInput InvalidKeywordsOnly InvalidNumberProject SearchCoverageFoldBehind
    SearchCoverageNotFilled SearchCoverageTimeout SearchBusy SearchItemsNotFilled SearchTimeout""")
put(C, "search", "InvalidAuthor",
    "the search author filter (search_request.go; SearchAuthorInvalid) (scout: identity)")

# codes.go, block 2
put(C, "search", "SearchRecordNotFound SearchRecordNotYours OpenedHitNotAtRank SearchRecordsWindowOver24Hours")
put(C, "graph", """AuthorNamesNobody InvalidAttributeValue InvalidPointer PointerAlreadyAsserted SupertagNotHeld
    VisibilityNotAdmitted VisibilityWiderThanParent""")
# codes.go, block 3
put(C, "platform", "KeyReused KeyInFlight KeyCommitted KeyInvalid IDAmbiguous AsOfNotServed AnswerNotKept")
put(C, "identity", "SignInRequired LoginChanged ReadOnlyToken ApproveOnlyToken AsOfTokenNotServed")
put(C, "legion", "StepInput StepWriter StepOtherIssue PlanInput PlanOtherIssue")
put(C, "legion", "CheckStatesUnsettled",
    "a refusal of the test handoff (recordHandoff), legion's route; no route declares it (scout: checks)")
# codes.go, blocks 4-6, 8, 11 hold one module each
put(C, "identity", "NoIdentity SigninUnavailable IdentityError")
put(C, "platform", "OriginRefused HostMismatch ForwardedForInvalid")
put(C, "api", "RewriteNoModel DefineNoModel DefinitionInput DefinitionNotFound DefinitionAnswerLate ReaderWordsForbidden TestModelRefused",
    "Rewrite and Define: package reviewer, which dispatch-api.md claims")
put(C, "platform", "QueryKeyUnknown StateInvalid")
# codes.go, block 7
put(C, "platform", "CapExceeded CapExceededTooLarge FileStoreUnavailable FileStoreUnconfigured")
put(C, "documents", "DocSchema DocSchemaInternal BlockNotFound")
put(C, "issues", "ParentInput ParentCycle ParentTooDeep DependencyCycle")
put(C, "delivery", "SessionGroupNotFound", "a session group: package delivery's (scout: agents)")
put(C, "deploys", "DeployRunNotFound")
put(C, "asks", "AskClosed")
# codes.go, block 9
put(C, "issues", "MapTooLarge")
put(C, "legion", "StepNotFound")
put(C, "checks", "ServiceCallerRequired",
    "GET /covered-repositories (covered_repositories.go): the repositories whose CI evidence the intake keeps, read by the CI reconcile (cireconcile, checks') (scout: github/projects)")
# codes.go, block 10
put(C, "platform", "NoRoute PositionInvalid SourceMapNotFound SourceMapsBusy")
put(C, "platform", "PreconditionRequired",
    "a write's If-Match naming no ETag, written as a header rule; PUT /comments/{id}/body is its one route today (scout: platform [J posts])")
put(C, "projects", "ProjectRepositoryReaderRequired")
put(C, "asks", "AskNotFound")
put(C, "identity", "AgentTokenNotFound CredentialRequestNotFound CredentialGrantNotFound MachineLoginNotFound SigninNotFound")
put(C, "posts", "DeliveryNotFound ThreadNotFound")
# codes.go, block 11
put(C, "identity", """AgentSecretsRefusalUndeclared ApproverAccountInput ApproverIsGroup ApproverReplaced
    ApproverRequired CodeMismatch CodeRequired CredentialIDInput DecideOnBrokerPage DispatchSigninOff GrantIDInput
    GrantMoving InvalidDismissal InvalidLookup InvalidRevoke JudgeDecides KeyBindsReadToken KeyHoldsLiveCredential
    MemberKindUncheckable NoSuchCode NotApprover PersonRequired ProjectAccessUnavailable RecordIDInput
    RecordPending RecordTerminal RequestEnded ScopeNotAsked ScopeNotConsentable ScopesOnDenial ScopesRequired
    ServiceLogsInWithToken SigninIDInput StateInput AccountLacksPower AccountNotListed AccountTokenExpired
    AccountTokenInvalid AccountTokenTooLongLived AccountTokensOff IssuerUnavailable RateLimited""")
# codes.go, block 12
put(C, "platform", "APIV1Ended InvalidAsOf")
put(C, "search", "AsOfSearchNotFilled")
put(C, "documents", "ArtifactTextNotFound")
put(C, "checks", """ResultsScopeRequired CommitNotTheRuns RepositoryNotTheProjects CheckRunNotTheRuns
    CheckRunNotShown SpecFilesRefused CheckNotInFiles CheckNotThisJobs WorkflowNotShown CheckRunUnreadable
    FilesUnreadable WorkflowUnreadable""")
put(C, "checks", """RunNotThePairs CallNotMains CallerShapeRefused ArtifactMissing ArtifactNotTheRuns ArtifactExpired
    ArtifactNotItsDigest ArtifactShapeRefused""",
    "only package delivery's CI-results read (delivery/ci_results.go) uses them, but each is the refusal it records on a spec check run read (specresults.RefuseRead), kin of the results route's codes above them")
put(C, "posts", "AskThread ThreadRootless")
put(C, "graph", """AskHoldsState ConstraintInput FindingInput LensInput LensKindRequired NodeGone NodeNotProposed
    NodeStateNotWritable PointerInput RiskInput SettleNotPermitted StateNotPermitted""")
put(C, "asks", "AnswerNotFound AnswerNotCurrent")

# conditions.go, block 1
put(K, "issues", "IssueMissing NearCopyCheckMissing")
put(K, "projects", "ProjectMissing")
put(K, "documents", "DocumentMissing BlockMissing VersionMissing")
put(K, "asks", "AskMissing")
put(K, "posts", "CommentMissing MessageMissing DeliveryMissing ThreadMissing")
put(K, "legion", "HandoffMissing StepMissing")
put(K, "broadcast", "BroadcastMissing", "a broadcast, whose handler dispatch-broadcast.md claims (scout: posts)")
put(K, "priorities", "PriorityMissing")
put(K, "checks", "ResultMissing")
put(K, "identity", "AgentTokenMissing CredentialRequestMissing CredentialGrantMissing MachineLoginMissing SigninMissing")
put(K, "delivery", "SessionGroupMissing", "a session group: package delivery's (scout: agents)")
put(K, "going", "GoingRequestMissing")
put(K, "architecture", "ArchitectureSourceMissing")
put(K, "deploys", "DeployRunMissing")
put(K, "search", "SearchRecordMissing")
put(K, "platform", "SourceMapMissing")
# conditions.go, block 2
put(K, "deploys", "RunIDMalformed")
put(K, "agents", "SessionIDMalformed SessionIDBlank InterruptSessionNotUUID InterruptTurnInvalid InterruptUnanswered InterruptUnavailable")
# conditions.go, blocks 3, 4
put(K, "platform", "IfMatchMissing",
    "a header rule, as PreconditionRequired is (scout: platform [J posts])")
put(K, "agents", "HistorySessionNotUUID HistoryCursorInvalid HistoryUnanswered HistoryUnavailable")
# conditions.go, block 5
put(K, "documents", "DocumentOfIssue DocumentOfConversation DeletedNotDocument SpecRenamed RenamedNotDocument NotTheSpec NotThePlan")
put(K, "posts", "CommentInAskThread ThreadWithoutRoot")
# conditions.go, block 6
put(K, "issues", "MapWalkTooLarge OwnerIssueClosed")
put(K, "posts", "PostWithdrawn")
put(K, "documents", """DocumentDeleted ArtifactTouched ProjectDocumentRemoved RestoreWithheld NoSettledVersion
    VerificationDocumentMissing ApprovalOfPlan ApprovalWaitsOnPerson SpecFormBroken DocumentOpenInRoom
    DocumentHistoryLoads ReviewedVersionMoved""")
put(K, "agents", "SessionNotSubscribed TopicNotRemovable UnsubscribeOfAnotherSession",
    "an owner's subscribers (subscribers.go), as SubscriberNotFound (scout: posts)")
# conditions.go, block 7
put(K, "platform", "ValuePastBound")
put(K, "platform", "MarkKindUnknown MarkStateInvalid",
    "serves several modules: the marks of /me/marks, whose kinds are issue, agent, document, thread, message and ask (scout: posts)")
put(K, "issues", "DeliveryRankBodyInvalid")
put(K, "posts", """BodyHoldsDecisionBlock CommentInvalid MentionInvalid AskIDShort TurnWithoutAsk
    SuggestionActionInvalid MessageInvalid MessageInputRefused""")
put(K, "documents", """AnchorInvalid UploadInvalid UploadInputRefused UploadKindMismatch RoleDocumentName
    ArtifactNameInvalid ArtifactNameHeld SummaryBlank ReviewInvalid ReasonMissing VersionSummaryBlank EditOpInvalid
    ReplaceFieldsInvalid PreconditionMalformed""")
put(K, "asks", "AskKindRefused AskInvalid")
put(K, "asks", "SnoozeInvalid", "an ask mark's snoozed_until, as SnoozeInput (scout: posts [J asks])")
put(K, "broadcast", "BroadcastInputInvalid", "a broadcast's body, whose handler dispatch-broadcast.md claims (scout: posts)")
put(K, "legion", "HandoffInputInvalid RoleHoldersInvalid")
put(K, "identity", "AgentTokenNameBlank TokenScopesInvalid")
# conditions.go, block 8
put(K, "identity", "ActingSessionMismatch")
put(K, "posts", "ReplyNotTheRecipient AcceptNotTheRecipient DirectThreadWithoutSession DirectThreadOfAnotherSession")
put(K, "legion", "HandoffFromCookie RoleHolderNotTheDaemon ControllerClearNotTheDaemonOrAPerson RoleHolderSessionUnproven")
put(K, "issues", "IssueCreateWithoutScope PriorityZeroWithoutP0Scope")
put(K, "agents", "AgentArtifactListWithoutPersonScope",
    "GET /agents/{session_id}/artifacts, an agent conversation's file list, an agents route (scout: documents)")
put(K, "deploys", "DeployInputInvalid DeployCommitAbsent DeployOlderThanCurrent")
# conditions.go, block 9
put(K, "posts", """AcceptOfIndirectMessage AcceptOfMessageNoPersonWrote AcceptOfAgentWrittenMessage AcceptOfOtherMode
    AcceptOfOlderAttempt AcceptAfterAccept AcceptOfAttemptNoPersonAsked AcceptOfAttemptAnotherAsked
    AcceptOfFailedAttempt AcceptOfStaleAttempt""")
# conditions.go, block 10
put(K, "documents", "DocumentPreconditionUnmet EditLost QuoteAmbiguous")
put(K, "posts", "RouteMoved MessageTargetMoved DeleteRacedSend SuggestionDecided CommentBodyMoved")
put(K, "platform", "MarkStateMoved", "serves several modules: the marks of /me/marks, as StateStale (scout: posts)")
# conditions.go, block 11
put(K, "posts", "CorrectionOfDirectMessage SuggestionMarkGone")
put(K, "broadcast", "BroadcastReachesNobody", "a broadcast, whose handler dispatch-broadcast.md claims (scout: posts)")
put(K, "graph", "ReferenceNodeMissing ReferencedBlockIndexOwed")
put(K, "platform", "RefPrefixAmbiguous",
    "an id written short (id_prefix.go), answered IDAmbiguous, platform's, on any item's id (scout: graph)")
put(K, "asks", "QuestionSourceWithoutDocument",
    "GET /api/v2/asks, the ask list's source (scout: graph)")
put(K, "checks", "CheckMissing CheckRefAmbiguous ResultCommitUnheld")
put(K, "issues", "IssueRefAmbiguous")
put(K, "github", "GitHubReadFailed")
put(K, "asks", "SessionNotFollowing AskBlockMissing")
put(K, "documents", "TargetMissing AnchorMarkMissing AnchorDocumentMissing")
# conditions.go, block 12
put(K, "documents", """MarkdownRefused DocumentPastSizeBound QuoteSpansBlocks TableRowsTooWide FindCrossesMarkedSpan
    InsertParentCannotHold EditPreconditionMalformed ConditionalEditsQueued""")
put(K, "asks", "AskBlockRefused AskBlockUnrepresentable")
put(K, "checks", "CICheckRuleBroken CheckBranchesInvalid")
put(K, "posts", "AcceptRefused",
    "a suggestion's accept, PUT /comments/{id}/state, as the other Suggestion* conditions (scout: documents)")
# conditions.go, block 13
put(K, "issues", """AssigneeNotSignedIn BlockedByInvalid NeedsInvalid DueDateInvalid IssueInputInvalid LabelsInvalid
    ParentInvalid ParentChainTooDeep IssueRefInvalid ExternalOfAnotherProject TitleNearCopy IssueProjectOutOfReach
    ExternalLinkHeld IssueStatusInvalid ExternalURLInvalid IssueSequenceMoved ParentLockContended
    ParentStatusRuleBroken StatusChangeOptionsInvalid StatusWriteInputInvalid WriteIDCarried RankInvalid
    RankPlacementContended IssueRouteInvalid ClosedWindowInverted ClaimHolderMoved IssueHeldByAnother
    ForceWithoutPersonScope""")
put(K, "issues", "AdvancesInvalid AdvancesRevisionMoved AdvancesFilterInvalid",
    "an issue's `advances` field and filter (issue_advances.go, v2_issues.go), as the codes AdvancesInput, AdvancesRevision and InvalidAdvances (scout: priorities [J issues])")
put(K, "issues", "PriorityInvalid", "an issue's own priority value, as InvalidPriority")
put(K, "architecture", "ComponentsInvalid", "as ComponentsInput (scout: issues)")
put(K, "going", "GoingProjectOutOfReach")
put(K, "graph", "DecisionTextMoved KeepWithoutDigest", "the keep of a decision, as DecisionChanged and InvalidKeep (scout: graph/documents)")
put(K, "graph", "ReferencesBudgetSpent")
# conditions.go, block 14
put(K, "checks", """ResultInputInvalid ResultCountsContradict ResultOfCICheck ResultPassWithoutNegativeControl
    CheckReworded ResultRetractedBefore RetractionByOther RetractionReasonBlank""")
put(K, "legion", "StepInputInvalid StepOfAnotherIssue StepWriterNotTheDaemon PlanInputInvalid PlanOfAnotherIssue")
# conditions.go, block 15
put(K, "asks", """AskNotOpenToEdit AskKindChange AskAnsweredBefore AnsweredFirstByAnother AskResolvedBefore
    AnswerMoved ApprovalAnsweredBefore QuestionEditedSinceRead ApprovalDeclined RevisionMissing AnswerInvalid
    ResolutionInvalid NotTheAnswerer FollowerSessionBlank FollowOfAnotherSession""")
# conditions.go, block 16
put(K, "search", """SearchAuthorInvalid NumberProjectMalformed SearchCoverageTimedOut SearchCoverageCountsUnfilled
    SearchCoverageCountsBehind SearchCoverageOutOfReach SearchAtCapacity SearchItemsUnfilled SearchTimedOut
    ExcludeIssueInvalid OpenedHitNotAtItsRank SearchRecordsWindowOverADay""")
put(K, "going", "CredentialNamesNobody GoingWordsBlank BodyProjectMalformed")
# conditions.go, block 17
put(K, "delivery", "SessionGroupInvalid SessionAlreadyGrouped SessionGroupNameHeld SessionGroupNameTitled",
    "a session group: package delivery's (scout: agents)")
put(K, "projects", "ProjectInputInvalid ProjectKeyHeld")
put(K, "architecture", "ProjectHasNoSource SourceInputInvalid SourceUnreadable")
put(K, "priorities", "PriorityInputInvalid PriorityIDHeld PriorityWrittenSinceRead")
# conditions.go, block 18
put(K, "github", "RepositoryPathInvalid GitHubAppKeyMissing")
put(K, "delivery", "ForwardMergeQueryInvalid")
put(K, "checks", "CIVerificationQueryInvalid CIVerificationNotFound")
put(K, "identity", "BrokerUnreachable ServiceAccountTokenUnreadable BrokerRefusalUndeclared")
# conditions.go, blocks 19, 20
put(K, "identity", "BrowserPrincipalMissing",
    "a credential that names no verified browser principal, answered BrowserSignInRequired (identity's), on the linked GitHub account's routes (scout: github [J identity])")
put(K, "identity", """BrokerAccountLacksPower BrokerAccountNotListed BrokerAccountTokenExpired BrokerAccountTokenInvalid
    BrokerAccountTokenTooLongLived BrokerAccountTokensOff BrokerApproverAccountInput BrokerApproverIsGroup
    BrokerApproverReplaced BrokerApproverRequired BrokerBrowserSignInRequired BrokerCodeMismatch BrokerCodeRequired
    BrokerCredentialIDInput BrokerDecideOnBrokerPage BrokerDispatchSigninOff BrokerGrantIDInput BrokerGrantMoving
    BrokerInternal BrokerInvalidDecision BrokerInvalidDismissal BrokerInvalidLookup BrokerInvalidRevoke
    BrokerIssuerUnavailable BrokerJudgeDecides BrokerKeyBindsReadToken BrokerKeyHoldsLiveCredential
    BrokerMemberKindUncheckable BrokerNoSuchCode BrokerNotApprover BrokerPersonRequired
    BrokerProjectAccessUnavailable BrokerRateLimited BrokerRecordIDInput BrokerRecordPending BrokerRecordTerminal
    BrokerRequestEnded BrokerRequestTooLarge BrokerScopeNotAsked BrokerScopeNotConsentable BrokerScopesOnDenial
    BrokerScopesRequired BrokerServiceLogsInWithToken BrokerSigninIDInput BrokerStateInput""")
# conditions.go, block 21
put(K, "platform", "EnvoyUnreachable EnvoyListRefilling FileStoreDown FileBytesMissing FileStoreNotConfigured SourceMapReadsAtCapacity")
put(K, "agents", "EnvoyUnsubscribeRefused", "an owner's subscribers, as EnvoyUnsubscribeFailed (scout: posts)")
put(K, "documents", "DocumentServiceDown DocumentHistoryUnloadable DocumentNewerContent DocumentOutsideSchema")
# conditions.go, block 22
put(K, "platform", "PathUnknown QueryKeyUndeclared LimitOutOfBounds OffsetOutOfBounds PositionMalformed")
put(K, "issues", "ParentLoop DependencyLoop OpenForeignChild")
# conditions.go, block 23
put(K, "documents", "QueryVersionMissing QueryVersionStoresFile ArtifactNotDocument")
put(K, "projects", "QueryProjectMalformed",
    "a project key, answered InvalidProject (projects'), on the routes of several modules (scout: platform)")
put(K, "graph", "ReferenceQueryInvalid")
put(K, "platform", "ReferenceReadsUnnamed",
    "GET /reference-reads, a read of the single reads of any route (scout: app/platform)")
put(K, "delivery", "MergeBotDayInvalid")
put(K, "legion", "DesignGateChangesDayInvalid")
# conditions.go, block 24
put(K, "projects", "DeploymentMemberScoped",
    "PATCH /projects/{key}'s default_repository, answered ProjectScopeDeployment (projects') (scout: platform)")
put(K, "checks", "CallerProvesNoService", "as ServiceCallerRequired")
put(K, "projects", "CallerReadsNoProjectRepositories")
put(K, "legion", "AdmissionBlocksScoped",
    "GET /legion/admission-blocks, a Legion route (scout: platform [J legion])")
# conditions.go, block 25
put(K, "platform", "NotTheAuthor", "serves several modules, as NotAuthor (scout: posts)")
put(K, "search", "SearchRecordOfAnotherCaller")
# conditions.go, block 26
put(K, "graph", "VisibilityNotAdmittedForKind AuthorProvedByNobody")
# conditions.go, block 27
put(K, "identity", "BrokerUnconfigured")
put(K, "delivery", "DeliveryUnconfigured MergeBotUnconfigured MergeBotRepositoryUnserved")
put(K, "api", "RewriteModelUnconfigured DefineModelUnconfigured TestModelUnserved",
    "Rewrite and Define: package reviewer, which dispatch-api.md claims")
# conditions.go, blocks 28, 29
put(K, "api", "DefinitionInvalid DefinitionMissing DefinedAskMissing DefinedDocumentMissing ReaderUnnamed ReaderWordsOfAnotherPerson",
    "Rewrite and Define: package reviewer, which dispatch-api.md claims")
put(K, "graph", """LensInputInvalid LensKindMissing LensPointerInvalid LensPointerAlreadyHeld LensTargetGone
    LensVisibilityWider LensVisibilityInvalid LensReadSelectorInvalid""")

# Check against the declared names, in file order.
out = []
seen = set()
for file, dump in ((C, "codes.dump"), (K, "conditions.dump")):
    block = 0
    for line in open(dump):
        m = re.match(r"BLOCK (\d+)", line)
        if m:
            block = int(m.group(1))
            continue
        m = re.match(r"  (\d+) ([A-Za-z0-9_,]+) = ", line)
        if not m:
            continue
        for n in m.group(2).split(","):
            key = (file, n)
            if key not in A:
                sys.exit(f"{file} {n} (block {block}) has no module")
            seen.add(key)
            out.append(f"{file}\t{block}\t{n}\t{A[key]}\t{J.get(key, '')}")
extra = set(A) - seen
if extra:
    sys.exit(f"assigned but not declared: {sorted(extra)}")
with open("modules.tsv", "w") as f:
    f.write("file\tblock_at_main\tname\tmodule\tjudgment\n")
    f.write("\n".join(out) + "\n")
print(len(out), "names;", sum(1 for k in A if k in J), "judgment calls")
