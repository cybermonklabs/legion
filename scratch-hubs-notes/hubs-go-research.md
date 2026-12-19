# Go hub files: per-module split research (INFRA-7486 R14, step 1)

Workspace read: /legion/workspaces/cybermonklabs/legion/infra-7486.hubs (main b53a7a8dc628). D/ = packages/envoy/internal/dispatch/, C/ = packages/envoy/cmd/dispatch/.
Module = note name of .dispatch/architecture/dispatch-<id>.md. Package D/model is claimed by `model`, D/api by `api`, D/api/apicode by `platform` (dispatch-platform.md:20), C/ by `app` (dispatch-app.md:6).
Module assignment below is by name + doc comment + spot-checked importers; it was NOT computed per name with `git grep` (this agent had no shell). Entries marked [J] are judgment calls the plan should confirm.

## 0. File sizes / structure at this head
- D/model/model.go: 5,237 lines (spec says 5,196 at faa4b347). Imports text, contracts, oauthwire, fold. Other files in package: write_recipients.go, kept_delivery.go + 12 tests.
- D/api/apicode/codes.go: 1,009 lines, conditions.go: 928 lines, codes_test.go. BUILD srcs = [codes.go, conditions.go].
- D/api/search.go: ~3,975 lines (last decl searchHref ends at EOF).
- D/api/server.go: 3,224 lines (Deps 104-428, DepsInput 434-595, NewDeps 599-728, server 733-788, register 1146-1264).
- C/boot_config.go: 467 lines (bootConfig 20-444, resolveBootConfig 457-467).
- D/api/server_test.go: 3,009 lines.

## 1. D/model/model.go — top-level declarations in file order

Format: lines | decl | module. (Line = keyword line .. closing line; doc comment sits just above.)

### Run A: identity (23-304)
23-46 const (ScopePerson, ScopeApprove, ScopeP0, ScopeIssueCreate) | identity
65 const ScopeLegionStatus | identity
72 var Scopes | identity
81 const ScopeRead | identity
84 var ReadTokenScopes | identity
101-107 type ActorAct | identity
113-115 func (*ActorAct) Holds | identity
121-213 type Credential | identity
217-219 func (*Credential) Holds | identity
224 var browserCredential | identity
230-232 func BrowserActor | identity
244-278 type Actor | identity (shared kernel: every module uses model.Actor) [J: may stay in a model-owned file]
293-297 func (Actor) Recorded | identity
301-304 func (Actor) Reader | identity
### break: issues
310 var DeliveryRankCutoverActor | issues (deliveryrank is issues' path) [J]
### Run B: identity / projects (315-443)
315 type MemberKind | identity
317-321 const (MemberNone, MemberFull, MemberRestricted) | identity
324 var MemberKinds | identity
336-344 type Viewer | projects (access.Resolve, D/access is projects') [J identity]
348 var ServerViewer | projects [J]
352 var ServerReader | projects [J]
364-372 func (Actor) SameAs | identity
390-392 func (Actor) SameCredential | identity
396-401 func sameActorName | identity
406-408 func sameLogin | identity
411-413 func sameName | identity
419-421 func CanonicalLogin | identity
424-431 type ActorOrigin | identity
435-443 type AgentToken | identity
### Run C: documents/posts (446-536)
446-453 type Anchor | documents (used by docs, asks, posts, seed) [J]
469-495 func DecodeAnchor | documents
512-525 func DeletedPostMark | posts
528-536 type AnchorInput | documents
### Run D: projects (539-746)
539-570 type Project; 573-576 (Project) WithRankRevision; 581-584 const (ProjectPublic, ProjectPrivate); 587 var ProjectVisibilities; 593-616 ProjectAccess; 620-627 AccessGroup; 631 const MaxGroupsPerOwner; 636-639 AccessGroupPage; 646-662 AccessAnswer; 667-671 PrivateProjectChannels; 679-686 PersonAnswer; 690-694 const (MemberAnswerFull/Restricted/None); 706-712 ProjectAccessEventPayload; 715-718 WithRankRevision; 721-730 const Access*Changed; 735-739 AccessGroupEventPayload; 742-746 const AccessGroupCreated/Updated/Deleted | projects
### github
751 const GitHubRepositoryInvalidatedEvent; 763-766 GitHubRepositoryInvalidatedEventPayload | github (written by D/delivery/github_authority.go:107-115) [J github vs delivery]
### projects
773-776 const (GatedStepCriteria, GatedStepSpec); 778 var GatedStepsKnown | projects (Project.GatedSteps) [J legion: design gate]
### Run E: priorities (791-868)
791-798 PriorityAct; 813-819 PriorityWork; 826-830 WorkUnderNoPriority; 837-841 PriorityWorkParked; 857-868 PriorityIssue | priorities
### architecture
880-897 ArchitectureSource | architecture
### Run F: issues (900-1171)
900-903 ExternalLink | issues
913-919 IssueComponents | architecture [J: issue field, component attachment]
925-928 IssueClaim; 937-946 IssueClaimEventPayload; 950-953 ProgressCount; 964-967 IssueProgress; 975-978 IssueAdvance; 981-1042 Issue; 1045-1060 const Route*; 1063-1070 const RouteReason*; 1078-1082 IssueRouteReach; 1088 const ClaimHolderUnknown; 1102-1106 IssueClaimLiveness; 1109-1152 IssueSummary; 1165-1171 IssueSummaryPage | issues
### Run G: search (1176-1280)
1176-1187 SearchOwner; 1190-1193 SearchArtifact; 1196-1200 SearchIssue; 1211-1214 SearchQueryReading; 1220-1225 SearchFilters; 1235-1242 SearchCoverage; 1248-1254 SearchCoverageKinds; 1263-1266 SearchCoverageNotIndexed; 1274-1280 SearchCoverageCounts | search
### platform
1287-1296 DispatchLimits | platform (GET /api/v1/limits)
### Run H: related-item check + near-copy gate (1299-1476)
1299-1306 DuplicateCandidate; 1311-1319 WriteSuggestion; 1321-1323 RelatedAsk; 1350-1361 Suggestions; 1382-1397 RelatedChecksReport; 1403-1409 RelatedCheckTiming | search [J: api/suggestions.go uses scanSearchRows]
1436-1456 NearCopyCheck; 1460-1464 NearCopyCheckCandidate; 1470-1476 NearCopyChecksPage | issues (near-copy gate of issue create) [J search]
### issues
1483-1493 IssueChild | issues
### Run I: architecture (1505-1599)
1505-1512 ArchitectureTree; 1516-1522 ...Source; 1527-1534 ...Totals; 1539-1553 ...Component; 1560-1573 ...Issue; 1576-1580 ...IssueRef; 1584-1590 ...None; 1594-1599 ...Retired | architecture
### Run J: documents (1604-1837)
1604-1641 Artifact; 1645-1648 const ArtifactRole*; 1651 var ArtifactRoles; 1658-1682 func ArtifactSlug; 1689-1692 var RoleDocumentSlugs; 1696-1703 func RoleOfDocumentSlug; 1710-1735 ArtifactReview; 1751-1780 ArtifactApproval | documents
1784-1788 ReferencesPublishedEventPayload | graph [J documents]
1795-1806 ArtifactReviewEventPayload; 1810 const DocumentRetiredEventType; 1817-1825 DocumentRetiredEventPayload; 1831-1837 SupersededApproval | documents
### Run K: checks (1843-2307)
1843-1847 const CheckBasis*; 1855-1858 const BasisLearned*; 1867-1876 const Reason*; 1880-1884 const Commit*; 1890-1893 const Currency*; 1897-1901 const PassStands*; 1923-1932 CheckBasis; 1937-1940 BasisLearnedAt; 1956-1964 PassStandsSubject; 1975-1984 const PassStandsReason*/PassSubjectReason*; 1996-2001 ResultCommitStands; 2006-2010 CheckResultRetracted; 2015 const SpecCheckResultKindRun; 2023-2028 SpecCheckResult; 2032-2037 SpecCheckAttestation; 2042-2045 AttestationSubject; 2052-2064 SpecCheckPredicate; 2068-2072 SpecCheckTest; 2076-2085 SpecCheckRun; 2096-2100 SpecCheckRecorder; 2105-2109 SpecCheckRead; 2118-2127 SpecCheckRunRead; 2133-2140 CheckResultRetraction; 2143-2146 CheckBranch; 2149 CheckBranchSet; 2152-2161 (CheckBranchSet) Matches; 2168-2173 const CIState*; 2203-2212 CheckCI; 2217-2228 CheckResultEventPayload; 2234-2241 CheckResultRetractedEventPayload; 2246 const CheckStateChangedEventType; 2251 var CheckStatesActor; 2260-2291 CheckStateChangedEventPayload; 2295-2307 MarshalJSON | checks
### outbox / posts
2315 const RoleUndeliveredEventType | outbox [J agents/posts]
2322-2326 type SystemMessage | posts (api.Background.PostSystemMessage; C/startup_outbox.go:52) [J]
2329-2336 const RoleUndelivered*; 2339 var RoleUndeliveredReasons; 2345-2353 RoleUndeliveredEventPayload | outbox [J]
### Run L: documents (2361-2649)
2361-2369 ArtifactHumanEditedEventPayload; 2377-2388 ArtifactBlock | documents
2405-2414 TextAsk | documents (D/docs/ask_text.go builds it) [J asks]
2423-2432 BlockAttributeValue; 2436-2440 blockAttributeWire; 2445-2451 MarshalJSON; 2456-2473 UnmarshalJSON; 2478-2494 JSONSchemaBytes; 2500-2502 BlockTable; 2507-2511 BlockTableRow; 2517-2523 BlockTableCell; 2527-2530 BlockReferences; 2536-2541 BlockPath; 2546-2550 BlockPathEntry; 2558-2564 TablePosition; 2570-2578 AnchorPosition; 2581-2607 Version; 2613-2615 FileVersionToken; 2622-2632 StateFileTokens; 2638 const VersionSize; 2649 const KeptVersionCount | documents
### Run M: asks (2652-2942)
2652-2720 Ask; 2723-2728 AskAnchorArtifact; 2731-2735 AskBlockArtifact; 2753-2760 AskApproval; 2763-2768 AskApprovalDocument; 2774-2785 (AskApproval) MarshalJSON; 2788-2795 (*AskApproval) Document; 2800-2805 AskApprovalApproved; 2808-2813 AskEditPrevious; 2817-2819 NewAskEditPrevious; 2823-2827 AskEdit; 2832-2835 AskFollower; 2840-2846 AskFollowerEventPayload | asks
2852-2856 ThreadFollowerEventPayload | posts (comment thread followers)
2861-2864 AskLastReply; 2873-2901 AskEventPayload | asks
2904-2910 func NewReferenceChangesPayload | graph
2915-2921 NewAskEventPayload; 2938-2942 AskAnsweredEventPayload | asks
### Run N: issues (2969-3052)
2969-2989 IssueEventPayload; 2993 const IssueEventCauseRank; 2997-3000 IssueEventCause; 3006-3008 ForcedCreate; 3012-3017 NormalizeIssueDependencies; 3021-3027 NewIssueEventPayload; 3033-3036 WithOwnerLastSeq; 3040-3043 WithRankRevision; 3049-3052 WithOwnerClosedAt | issues
### Run O: asks (3056-3172)
3056-3085 AskEditEventPayload; 3088 const RewriteByPerson; 3097-3104 AskRewriteEdit; 3107-3114 const Rewrite*; 3117 var RewriteStates; 3126-3132 TextRewrite; 3136-3141 TextWording; 3147-3154 AskRewriteEventPayload; 3158-3172 NewAskEditEventPayload | asks
### documents
3175-3179 BlockRepairedEventPayload; 3185-3191 BlockInvalidEventPayload | documents
### Run P: asks (3198-3336)
3198-3202 AskOption; 3211-3218 AskAnswer; 3223-3237 (*AskAnswer) UnmarshalJSON; 3240-3243 OpenAskOwner; 3246-3249 OpenAskIssue; 3252-3256 OpenAskDocument; 3263-3267 MyAnswerToken; 3274-3286 MyAgreementRow; 3291-3294 MyAgreementToken; 3299-3303 MyAgreementChange; 3306-3311 MyAgreementsResponse; 3314-3319 MyReviewDocument; 3322-3328 MyReviewRow; 3331-3336 MyReviewsResponse | asks (spec v27: /me/agreements and /me/reviews go to asks)
### posts / documents
3342-3350 MyReplyReply; 3355-3358 MyReplySession | posts (Replies page; displaymodel/my_replies.go) [J]
3363-3367 ApprovalGateLine | documents [J asks]
### Run Q: agents (3373-3491)
3373-3378 const SessionAnswerKind*; 3385-3397 const SessionAnswerRelation*; 3401-3404 SessionAnswerAsk; 3407 type SessionAnswerCommandOutcome; 3409-3414 const SessionAnswerCommand*; 3418-3420 Terminal; 3423-3425 IsCommandLine; 3428 const JavaScriptWhitespaceSQL; 3433-3436 CommandHeadSQL; 3450-3482 SessionAnswer; 3486-3491 SessionAnswersResponse | agents (sessionanswers)
### Run R: asks (3496-3535)
3496-3502 AskResolution; 3510 const AskResolutionDeclined; 3518 const AskResolutionWithdrawn; 3528 const AskResolutionDocumentDeleted; 3532-3535 const DeclineDispatchWords | asks
### Run S: posts (3542-4169)
3542-3546 Mention; 3562-3564 CommentMentionIdempotencyKey; 3573 const DeliveryClaimLapse; 3576 const DeliveryClaimLapseSetting; 3585-3587 var DeliveryClaimLapseInterval; 3600-3605 const DeliveryState*; 3608 var DeliveryStates; 3613 const DeliveryTakenStatesSQL; 3617-3619 DeliveryTaken | posts
3632 const PersonWordsEventTypesSQL | agents [J posts]
3640 const MentionSweepWindow; 3644 var MentionSweepWindowInterval; 3672 var DeliveryClaimFreeSQL; 3687-3689 DeliveryClaimSinceSQL; 3694-3696 DeliveryClaimLiveSQL; 3700-3704 mentionLaterAttemptSQL; 3721-3723 MentionAttemptStandsSQL; 3731-3733 MentionAttemptDeliveredLaterSQL; 3740-3742 MentionAttemptIsTheMentionsSQL; 3746-3748 deliveryClaimFreeSQL; 3754-3757 mentionAttemptPastClaimLapseSQL; 3764-3766 OwedMentionAttemptSQL; 3781-3784 MentionResumedSQL; 3802-3804 MentionAbandonedSQL; 3815-3817 MentionLiveSQL | posts
3829-3832 const (OwedTopicFamily, OwedAnySession) | outbox [J posts]
3889 const MentionCopyHolderSQL; 3921 const MentionCopyRolesSQL; 3941 const MentionCopyRuleSQL; 3950-3953 MentionCopyHolder; 3961 const MentionCopyHeldWarnAfter; 3969-3977 MentionSession; 3982-3984 MentionSessionSQL; 3987-4012 CommentDelivery; 4015-4035 CommentDeliveryEventPayload; 4037-4078 Comment; 4107-4118 ReplyBlock; 4128-4133 ItemBlocks; 4143-4153 ItemBlock | posts
4159-4163 const (BlockEmbedded, BlockEmbeddingPending, BlockNotEmbedded) | search [J posts]
4166-4169 Suggestion | posts (a comment's suggestion) [J documents]
### Run T: graph (4175-4237)
4175-4178 ReferenceChanges; 4181-4183 Truncated; 4190-4194 const References*Key; 4199 const ReferencedByCountKey; 4203-4207 ReferenceChangesPayload; 4211-4219 NameReferenceChanges; 4231-4237 ChangedReference | graph (embedded in every module's event payload) [J model-owned file]
### Run U: posts (4253-4583, with breaks)
4253-4265 func EventBody | posts [J model-owned: used by docs, seed]
4270-4365 CommentEventPayload; 4370-4374 RenamedVersion; 4377-4403 Message; 4406-4445 MessageDelivery; 4451 const connectedOnlyMark; 4454 var ConnectedOnlyMarks; 4458 const ConnectedOnlySQL; 4462-4467 ConnectedOnlyColumn; 4474-4499 MessageEventPayload | posts
4505-4508 UserAgentStateEventPayload | agents
4517-4521 PriorityEventPayload; 4525-4529 const Priority* | priorities
4539-4542 UserThreadStateEventPayload | posts [J asks]
4545-4561 MessageDeliveryEventPayload; 4567-4573 MessageAcceptedEventPayload; 4577-4583 MessageWithdrawnEventPayload | posts
### Run V: legion (4598-4814)
4598-4607 HandoffSummary; 4611-4614 Handoff; 4618-4622 HandoffRecordedEventPayload; 4652-4680 StepRecord; 4684-4687 StepAnswer; 4698-4703 StepTask; 4713-4717 PlannedStep; 4726-4729 IssueSteps; 4737-4741 PlanTask; 4749-4757 PlanRecord; 4762-4767 PlanRating; 4779-4793 FinishedIssue; 4799-4803 SetModelSteps; 4809-4814 ProjectPlans | legion
### Run W: graph (4817-5099)
4817-4824 ReferencedBy; 4827-4830 ReferenceVia; 4842-4848 ReferenceMember; 4853-4862 IssueReferences; 4868-4873 ReferenceLink; 4876-4880 OutgoingReference; 4883-4886 ArtifactReferences; 4939-4969 GraphNode | graph
4974-4978 GraphFrame | going (a run's stream frames, contracts.GoingEvent*) [J graph]
4983-4987 NodeParent; 4993-4999 BlockPin; 5003-5006 GraphExcerpt; 5015-5016 var GraphEdgeKinds; 5024-5032 GraphEdge; 5037-5041 GraphReferences; 5046-5052 BlockLink; 5056-5060 BlockLinks; 5068-5077 DecisionKeep; 5089-5099 DecisionLink | graph (decisionread is graph's path)
### documents
5102-5106 DocumentRead | documents
### model core
5109-5127 type Event | model (event-log record, every module) — stays in model.go
### documents
5131-5134 EditPrecondition; 5137-5140 EditBlockPrecondition; 5144-5149 EditPreconditionMismatch; 5152-5171 EditOp | documents
### Run X: issues (5174-5237)
5174-5177 Route; 5182 const IssueStatusTriage; 5185-5195 var IssueStatuses; 5204-5207 var (IssueStatusesInFlight, IssueStatusesParked); 5209-5215 var issueStatusSet; 5218-5221 IsIssueStatus; 5223-5226 var (roleRoutePattern, sessionRoutePattern); 5229-5237 ParseRoute | issues

### model.go: mixed const/var blocks
None found. Every multi-name block names one concept of one module: 23-46 (scopes), 317-321, 581-584, 690-694, 721-730, 742-746, 773-776, 1045-1060, 1063-1070, 1645-1648, 1843-1847, 1855-1858, 1867-1876, 1880-1884, 1890-1893, 1897-1901, 1975-1984, 2168-2173, 2329-2336, 3107-3114, 3373-3378, 3385-3397, 3409-3414, 3600-3605, 3829-3832, 4159-4163, 4190-4194, 4525-4529, 5204-5207 (both issues), 5223-5226 (both issues).
So model.go needs no grouping edit if the splitter assigns whole top-level declarations; it needs one only if it cuts contiguous ranges (then: identity is broken by 310 and 336-352; documents appears in 8 separate runs; asks in 5; issues in 6; posts in 4).

### model.go proposed files (same package D/model)
identity.go (A, B minus Viewer), projects.go (D, Viewer/ServerViewer/ServerReader, GatedStep*), github.go (751-766), priorities.go (E, 4517-4529), architecture.go (880-897, 913-919, I), issues.go (310, F, 1436-1493, N, X), search.go (G, H-related, 4159-4163), platform.go (DispatchLimits), documents.go (C minus DeletedPostMark, J, L, 3175-3191, 3363-3367, 5102-5106, 5131-5171), checks.go (K), outbox.go (2315, 2329-2353, 3829-3832) [or fold into posts], posts.go (512-525, 2322-2326, 2852-2856, 3342-3358, S, U parts), asks.go (M, O, P, R), agents.go (Q, 3632, 4505-4508), legion.go (V), graph.go (1784-1788, 2904-2910, T, W), going.go (GraphFrame) [or graph], model.go keeps package doc, imports, Event (+ Actor/ReferenceChanges if the plan keeps a shared kernel).
Module notes then claim files inside D/model (dispatch-broadcast.md already claims a single file, api/broadcasts.go).

## 2. D/api/apicode/codes.go

Mechanism: `var all []Code` (80); `declare(c)` appends (85-88); constructors both/renamed/v2Only/v1Only/statusFromCall (91-113) call declare; `All()` (83) returns a clone in declaration order.
Readers of All(): openapi.go:1120 writeCodeList builds a map (`codes := map[string]any{}`), so the x-refusal-codes bytes do not depend on order; api_codes_test.go:123,139 (v1CodeMismatches, map-based); openapi_test.go:1015 (map); v2_round_trips_test.go:31 (map); apicode/codes_test.go v2NameClashes (order only decides which code a clash message calls "earlier").
Go initializes package vars across files in the order the files are given to the compiler (sorted by name), so a split changes All()'s order but no answer or document byte. Splitting the var blocks across files works; no registration mechanism is needed.

Blocks (all `var (...)`):
- 116-513 both(): ~380 codes, MIXED (every module). By module [name-judged]:
  - posts: AcceptAlreadyAccepted..AcceptWrittenByAgent (117-127), BroadcastEmpty/Input/NotFound, CommentIDInput, CommentNotFound, DeleteContended, InvalidComment, InvalidMessage, InvalidSuggestion, MentionInput, MessageIDInput, MessageInput, MessageNotFound, MessageTargetChanged, NotAnIssueMessage, NotAuthor, PostDeleted, QueuedOnBus, ReplyForbidden, SubscriberNotFound, ThreadForbidden, ThreadIDInput, TurnRequiresAsk, AlreadyActioned [J], EnvoyUnsubscribeFailed [J]
  - agents: AgentHistoryNoAnswer, AgentNoAnswer, FrameInput, InterruptInput, InvalidSessionID, SessionGroupIDInput, SessionGroupInput, SessionGroupNameIsSessionTitle, SessionGroupNameTaken, SessionIDInput, SessionInGroup, StreamUnavailable, WaitInput [J]
  - identity: ActorKind, ActorSessionMismatch, AgentSecretsAccountTokenUnreadable, AgentSecretsUnavailable, AgentTokenInput, BrokerTokenKeyMismatch/NotASession/NotActive/ProofInvalid/RateLimited, BrokerUnavailable, BrowserSignInRequired, OAuthScopeRequired, OIDCIssuerUnavailable, OIDCTokenInvalid, ResultsOnlyToken, SessionRequired, SessionScope, TokenIDInput, TokenRevoked, TokenScopesInput, Unauthorized, InvalidAuthor [J]
  - issues: AdvancesInput, AdvancesRevision, AmbiguousIssueRef, AssigneeNotAllowed, BlockedByInput, ClaimContended, DueDateInput, ExternalLinkTaken, ExternalProjectMismatch, ForeignChildOpen, InvalidAdvances, InvalidClosedBefore/Since/Window, InvalidIssue, InvalidIssueRef, InvalidRouteStatus, InvalidStatus, IssueChanged, IssueClaimed, IssueClosed, IssueNotFound, IssueCreateScopeRequired, LabelsInput, NeedsInput, NearCopyCheckIDInput, NearCopyCheckNotFound, ParentContended, ParentStatusConflict, PossibleDuplicate, RankContended, RankInput, RouteChanged, RouteInvalid, StatusChangeInput, StatusWriteInput, WriteIDTaken, SnoozeInput [J asks]
  - asks: AnsweredAskKept, ApprovalWaitsOnHuman, ApproverMeOnly, AskAnswerChanged, AskAnswered, AskApprovalReview, AskBlockText, AskEdited, AskIDInput, AskKindFixed, AskKindInput, AskNotDeclinable, AskNotOpen, AskResolved, AskRevisionRequired, AskStateInvalid, FollowerForbidden, FollowerInput, FollowerNotFound, InvalidAnswer, InvalidAsk, InvalidAskBlock, InvalidAskState, InvalidAskThread, InvalidResolution, NotAnswerer, ReasonRequired [J]
  - documents: AnchorMissing, AnchorOrphaned, ArtifactAgentOwned, ArtifactDeleted, ArtifactInput, ArtifactKindMismatch, ArtifactLinked, ArtifactNameTaken, ArtifactNotFound, ArtifactNotUntouched, ArtifactPrimary, ArtifactProjectDocument, ArtifactReferenceAmbiguous, ArtifactRoleName, BlockIndexOwed, DecisionBlockInBody, DecisionChanged, DecisionsAreNodes, DocNewerContent, DocServiceUnavailable, DocumentLive, DocumentLoads, DocumentRetired, DocumentUnloadable, EditLostToConcurrentChange, EditQueueFull, FileMissing, FindCrossesSpan, InsertDoesNotFit, InvalidAnchor, InvalidArtifact, InvalidDecision, InvalidKeep, InvalidMarkdown, InvalidOp, InvalidPrecondition, InvalidReview, InvalidVersion, NotDocument, NotPlanDocument, NotRemovable, NotSpecDocument, NoVerificationDocument, NoVersion, PlanApprovedByReview, PreconditionFailed, ReplaceFields, RestoreNotAvailable, ReviewVersionMoved, SpecForm, SummaryInput, TableWidth, TargetAmbiguous, TargetNotFound, TargetSpansBlocks, VersionNotFound
  - checks: CheckAmbiguous, CheckContended, CheckProvedByCI, InvalidCICheck, InvalidCheckBranches, NegativeControlRequired, ResultCommitUnknown, ResultContradicts, ResultIDInput, ResultInput, ResultNotFound, ResultRetracted, RetractionForbidden, RetractionInput, UnknownCheck
  - deploys: DeployCommitUnknown, DeployInput, DeployNotNewest, RunIDInput
  - delivery: DeliveryNotConfigured, DeliverySettingsAccess, DeliverySettingsInput, PauseArmed, PauseNotArmed, PausePointInput
  - projects: InvalidProject, OwnerInvalid, ProjectExists, ProjectNotFound, ProjectScope, ProjectScopeDeployment
  - priorities: InvalidPriority, PriorityChanged, PriorityExists, PriorityInput, PriorityNotFound
  - architecture: ComponentsInput [J issues], SourceAccess, SourceInput, SourceNotFound
  - legion: HandoffForbidden, HandoffIDInput, HandoffInput, HandoffNotFound, InvalidRoleHolder, LegionNotConfigured, LegionSettingInput, RoleHolderForbidden, RoleHolderNotProven
  - github: GitHubAppUnconfigured, GitHubUnreadable, InvalidRepository [J]
  - going: GoingAskerNamesNobody, GoingInput, GoingRequestNotFound
  - search: ExcludeIssueInput, InvalidKeywordsOnly, InvalidNumberProject, InvalidUpdatedSince, SearchBusy, SearchCoverageFoldBehind, SearchCoverageNotFilled, SearchCoverageTimeout, SearchItemsNotFilled, SearchTimeout
  - graph: AuthorSessionOrProjectConflict, AuthorSessionOrProjectRequired, InvalidReference, ReferencesTimeout [J]
  - platform: DatabaseUnavailable, DurationInput, EnvoyRefilling, EnvoyUnavailable, FeatureOff, InternalError, InvalidBody, InvalidJSON, InvalidKind, InvalidLimit, InvalidOffset, InvalidQuery, InvalidSince, InvalidState, InvalidURL, InvalidUTF8, JSONContentType, NotFound, NothingToAge, NULCharacter, RequestBodyUnreadable, RequestTooLarge, ShuttingDown, SlowWriteCutOff, StateStale, TestHookFailed, TestHooksOff, WebBuildRequired
- 518-546 MIXED: search (SearchRecordNotFound, SearchRecordNotYours, OpenedHitNotAtRank, SearchRecordsWindowOver24Hours) + graph/graphstore write checks (AuthorNamesNobody, InvalidAttributeValue, InvalidPointer, PointerAlreadyAsserted, SupertagNotHeld, VisibilityNotAdmitted, VisibilityWiderThanParent)
- 550-594 contracts-named, MIXED: platform (KeyReused, KeyInFlight, KeyCommitted, KeyInvalid, IDAmbiguous, AsOfNotServed, AnswerNotKept), identity (SignInRequired, LoginChanged, ReadOnlyToken, ApproveOnlyToken, AsOfTokenNotServed), checks (CheckStatesUnsettled), legion (StepInput, StepWriter, StepOtherIssue, PlanInput, PlanOtherIssue)
- 599-603 identity only (NoIdentity, SigninUnavailable, IdentityError)
- 606-617 platform only (OriginRefused, HostMismatch, ForwardedForInvalid)
- 622-642 one feature, Rewrite/Define/test model (RewriteNoModel, DefineNoModel, DefinitionInput, DefinitionNotFound, DefinitionAnswerLate, ReaderWordsForbidden, TestModelRefused) | [J: asks or documents; no "writing" module note exists]
- 646-704 renamed, MIXED: platform (CapExceeded, CapExceededTooLarge, FileStoreUnavailable, FileStoreUnconfigured), documents (DocSchema, DocSchemaInternal, BlockNotFound), issues (ParentInput, ParentCycle, ParentTooDeep, DependencyCycle), agents (SessionGroupNotFound), deploys (DeployRunNotFound), asks (AskClosed)
- 711-717 platform only (QueryKeyUnknown, StateInvalid)
- 723-735 MIXED: issues (MapTooLarge), legion (StepNotFound), github/projects (ServiceCallerRequired, covered repositories) [J]
- 738-774 v2Only, MIXED: platform (NoRoute, PositionInvalid, PreconditionRequired, SourceMapNotFound, SourceMapsBusy), projects (ProjectRepositoryReaderRequired), asks (AskNotFound), identity (AgentTokenNotFound, CredentialRequestNotFound, CredentialGrantNotFound, MachineLoginNotFound, SigninNotFound), posts (DeliveryNotFound, ThreadNotFound)
- 781-878 v2Only broker refusals: identity only (AgentSecretsRefusalUndeclared, ApproverAccountInput..StateInput, AccountLacksPower..RateLimited)
- 881-1009 v1Only (+ a few both/renamed), MIXED: platform (APIV1Ended, InvalidAsOf), search (AsOfSearchNotFilled), documents (ArtifactTextNotFound), checks (ResultsScopeRequired, CommitNotTheRuns, RepositoryNotTheProjects, CheckRunNotTheRuns, CheckRunNotShown, SpecFilesRefused, CheckNotInFiles, CheckNotThisJobs, WorkflowNotShown, CheckRunUnreadable, FilesUnreadable, WorkflowUnreadable, RunNotThePairs, CallNotMains, CallerShapeRefused, ArtifactMissing, ArtifactNotTheRuns, ArtifactExpired, ArtifactNotItsDigest, ArtifactShapeRefused), posts (AskThread, ThreadRootless), graph (AskHoldsState, ConstraintInput, FindingInput, LensInput, LensKindRequired, NodeGone, NodeNotProposed, NodeStateNotWritable, PointerInput, RiskInput, SettleNotPermitted, StateNotPermitted), asks (AnswerNotFound, AnswerNotCurrent)
Mixed blocks: 7 of 12 (116-513, 518-546, 550-594, 646-704, 723-735, 738-774, 881-1009). Each needs a hand edit that cuts it into one block per module (keeping each code's constructor, so no name, status or version changes).
Keep in codes.go: package doc, imports, Code type and methods (23-78), all/All/declare and the five constructors (80-113), plus platform's codes if platform keeps the base file.

## 3. D/api/apicode/conditions.go

Relation to codes: none in this file. `type Condition struct{ name string }` (9-11), `String()` (14), `type Refusal struct{ Condition; Code }` (17-20). Conditions are plain values; no map, no switch, no registry, no init-order dependency. A route pairs them with codes in its own declaration (route.Refusals, e.g. openapi_test.go:260, v2_broker_refusals_test.go:89). Splitting var blocks across files needs nothing else.

Blocks (29 `var (...)`), grouped by kind of condition, not by module:
- 26-71 objects missing, MIXED: issues (IssueMissing, NearCopyCheckMissing), projects (ProjectMissing), documents (DocumentMissing, BlockMissing, VersionMissing), asks (AskMissing), posts (CommentMissing, MessageMissing, BroadcastMissing, DeliveryMissing, ThreadMissing), legion (HandoffMissing, StepMissing), priorities (PriorityMissing), checks (ResultMissing), identity (AgentTokenMissing, CredentialRequestMissing, CredentialGrantMissing, MachineLoginMissing, SigninMissing), agents (SessionGroupMissing), going (GoingRequestMissing), architecture (ArchitectureSourceMissing), deploys (DeployRunMissing), search (SearchRecordMissing), platform (SourceMapMissing)
- 74-87 path malformed, MIXED: deploys (RunIDMalformed), agents (SessionIDMalformed, SessionIDBlank, InterruptSessionNotUUID, InterruptTurnInvalid, InterruptUnanswered, InterruptUnavailable)
- 90-94 platform (IfMatchMissing) [J posts: comment body]
- 97-102 agents only (History*)
- 105-132 object kind, MIXED: documents (DocumentOfIssue, DocumentOfConversation, DeletedNotDocument, SpecRenamed, RenamedNotDocument, NotTheSpec, NotThePlan), posts (CommentInAskThread, ThreadWithoutRoot)
- 135-181 object state, MIXED: issues (MapWalkTooLarge, OwnerIssueClosed), posts (PostWithdrawn, SessionNotSubscribed, TopicNotRemovable, UnsubscribeOfAnotherSession), documents (DocumentDeleted, ArtifactTouched, ProjectDocumentRemoved, RestoreWithheld, NoSettledVersion, VerificationDocumentMissing, ApprovalOfPlan, ApprovalWaitsOnPerson, SpecFormBroken, DocumentOpenInRoom, DocumentHistoryLoads, ReviewedVersionMoved)
- 184-271 body members, MIXED: platform (ValuePastBound), issues (DeliveryRankBodyInvalid), posts (BodyHoldsDecisionBlock, CommentInvalid, MentionInvalid, AskIDShort, TurnWithoutAsk, SuggestionActionInvalid, MessageInvalid, MessageInputRefused, BroadcastInputInvalid, MarkKindUnknown, MarkStateInvalid, SnoozeInvalid [J asks]), documents (AnchorInvalid, UploadInvalid, UploadInputRefused, UploadKindMismatch, RoleDocumentName, ArtifactNameInvalid, ArtifactNameHeld, SummaryBlank, ReviewInvalid, ReasonMissing, VersionSummaryBlank, EditOpInvalid, ReplaceFieldsInvalid, PreconditionMalformed), asks (AskKindRefused, AskInvalid), legion (HandoffInputInvalid, RoleHoldersInvalid), identity (AgentTokenNameBlank, TokenScopesInvalid)
- 274-319 caller, MIXED: identity (ActingSessionMismatch), posts (ReplyNotTheRecipient, AcceptNotTheRecipient, DirectThreadWithoutSession, DirectThreadOfAnotherSession), legion (HandoffFromCookie, RoleHolderNotTheDaemon, ControllerClearNotTheDaemonOrAPerson, RoleHolderSessionUnproven), issues (IssueCreateWithoutScope, PriorityZeroWithoutP0Scope), documents (AgentArtifactListWithoutPersonScope), deploys (DeployInputInvalid, DeployCommitAbsent, DeployOlderThanCurrent)
- 323-334 posts only (Accept*)
- 337-362 ground moved, MIXED: documents (DocumentPreconditionUnmet, EditLost, QuoteAmbiguous), posts (RouteMoved, MessageTargetMoved, DeleteRacedSend, SuggestionDecided, MarkStateMoved, CommentBodyMoved)
- 365-409 names nothing, MIXED: posts (CorrectionOfDirectMessage, BroadcastReachesNobody, SuggestionMarkGone), graph (ReferenceNodeMissing, ReferencedBlockIndexOwed, RefPrefixAmbiguous, QuestionSourceWithoutDocument), checks (CheckMissing, CheckRefAmbiguous, ResultCommitUnheld), issues (IssueRefAmbiguous), github (GitHubReadFailed), asks (SessionNotFollowing, AskBlockMissing), documents (TargetMissing, AnchorMarkMissing, AnchorDocumentMissing)
- 412-455 document writes, MIXED: documents (MarkdownRefused, DocumentPastSizeBound, QuoteSpansBlocks, TableRowsTooWide, FindCrossesMarkedSpan, InsertParentCannotHold, EditPreconditionMalformed, ConditionalEditsQueued, AcceptRefused), asks (AskBlockRefused, AskBlockUnrepresentable), checks (CICheckRuleBroken, CheckBranchesInvalid)
- 458-525 issue writes, MIXED: issues (most), priorities (AdvancesInvalid, AdvancesRevisionMoved, AdvancesFilterInvalid [J issues]), going (GoingProjectOutOfReach), graph/documents (DecisionTextMoved, KeepWithoutDigest), graph (ReferencesBudgetSpent)
- 528-544 MIXED: checks (Result*, CheckReworded, Retraction*), legion (Step*, Plan*)
- 548-566 asks only
- 569-613 MIXED: search (Search*, NumberProjectMalformed, ExcludeIssueInvalid, OpenedHitNotAtItsRank), going (CredentialNamesNobody, GoingWordsBlank, BodyProjectMalformed)
- 617-650 MIXED: agents (SessionGroup*, SessionAlreadyGrouped), projects (ProjectInputInvalid, ProjectKeyHeld), architecture (ProjectHasNoSource, SourceInputInvalid, SourceUnreadable), priorities (Priority*)
- 653-674 MIXED: github (RepositoryPathInvalid, GitHubAppKeyMissing), delivery (ForwardMergeQueryInvalid), checks (CIVerificationQueryInvalid, CIVerificationNotFound), identity (BrokerUnreachable, ServiceAccountTokenUnreadable, BrokerRefusalUndeclared)
- 678-683 github only (BrowserPrincipalMissing) [J identity]
- 688-734 identity only (Broker* relays, 45 names)
- 737-768 MIXED: platform (EnvoyUnreachable, EnvoyListRefilling, FileStoreDown, FileBytesMissing, FileStoreNotConfigured, SourceMapReadsAtCapacity), posts (EnvoyUnsubscribeRefused), documents (DocumentServiceDown, DocumentHistoryUnloadable, DocumentNewerContent, DocumentOutsideSchema)
- 771-789 MIXED: platform (PathUnknown, QueryKeyUndeclared, LimitOutOfBounds, OffsetOutOfBounds, PositionMalformed), issues (ParentLoop, DependencyLoop, OpenForeignChild)
- 792-820 MIXED: documents (QueryVersionMissing, QueryVersionStoresFile, ArtifactNotDocument), platform (QueryProjectMalformed), graph (ReferenceQueryInvalid), app/platform (ReferenceReadsUnnamed), delivery (MergeBotDayInvalid), legion (DesignGateChangesDayInvalid)
- 823-841 MIXED: platform (DeploymentMemberScoped, AdmissionBlocksScoped [J legion]), github/projects (CallerProvesNoService), projects (CallerReadsNoProjectRepositories)
- 844-858 MIXED: posts (NotTheAuthor), search (SearchRecordOfAnotherCaller)
- 861-870 graph only (VisibilityNotAdmittedForKind, AuthorProvedByNobody)
- 873-894 MIXED: identity (BrokerUnconfigured), delivery (DeliveryUnconfigured, MergeBotUnconfigured, MergeBotRepositoryUnserved), Rewrite/Define (RewriteModelUnconfigured, DefineModelUnconfigured, TestModelUnserved)
- 897-916 Rewrite/Define only (Definition*, Defined*, Reader*)
- 919-928 graph only (Lens*)
Mixed: 19 of 29 blocks.

Proposed apicode files: codes.go (Code machinery + platform codes), conditions.go (Condition, Refusal + platform conditions), and per module `<module>_codes.go` + `<module>_conditions.go` (or one `<module>.go` holding both): identity, projects, issues, asks, posts, agents, documents, checks, deploys, delivery, priorities, architecture, legion, github, going, search, graph, + one for Rewrite/Define. Note apicode is claimed by `platform` (dispatch-platform.md:20); the module notes must claim the new files.

## 4. D/api/search.go

All of its ~200 declarations are search's (keyword legs 45-403, fused/tail 405-667, q-opener and access tests 669-813, kinds 815-1105, bounds/scans 1135-1475, meaning arms 1477-2410, shapes 2411-2438, handler `(*server).search` 2485, searchAnswer 2632, readSearchDisplay 2699, runSearch 2764, hedged meaning 2950-3135, stampSearchPostMarks 3141, keyword runs 3200-3320, runMeaningSearch 3323, meaning statement choice 3446-3560, scanSearchRows 3609, embedQuery/queryEmbedding 3739-3898, firstTerm/markSnippet 3902-3908, issueDocumentHref 3912, projectDocumentHref 3920, searchHref 3937-EOF).
Outside callers inside package api: suggestions.go:924 (related-item check, scanSearchRows), search_request.go:240/314 (firstTerm). issueDocumentHref/projectDocumentHref/markSnippet are called only inside search.go.
Conclusion: no declaration of another module; the head shows search.go needs no grouping edit (spec's INFRA-7165 wait then does not apply to a grouping edit). A per-module split yields one file (search's); a finer split must be by concern within search (keyword, meaning, bounds, run, scan, href).

## 5. D/api/server.go

### Deps (104-428), 63 fields, in order, with owner
Store platform(store) | Identity identity | AgentTokens identity | CIStamps checks | NewIssueLabel issues | NewIssueSession issues | SpecForm documents | Origins platform | Docs documents | WhoamiOrigins identity [J platform] | ReferenceReadGate platform/app | Embedder search | Answerer going | RewriteDefine Rewrite/Define [J asks] | TestModels Rewrite/Define | Envoy platform (listener client; posts/agents/issues use it) | Events platform(events) | ResolveWriteDestinations platform/outbox [J posts] | GitHub github | GitHubConnections github | GitHubOAuth github | Architecture architecture | Attributor delivery | MergeWindowRepos delivery | MergeWindowQueueCaps delivery | MergeBot delivery | ConflictWorker delivery | OIDC identity | BrokerTokens identity | AgentStream agents | AgentPublisher posts [J agents] | AgentSecrets identity | IssueCreateScope issues | ProjectRepositoryReaders projects | SearchHedgeAfter search | SearchItemsWorkerRuns search | Files platform (D/files) | TestHooksEnabled platform | StreamHeartbeat platform | RouteRosterTTL issues [J agents] | ListenerTakeoverWindow posts [J platform] | DefineBound Rewrite/Define | HorizonStallAfter platform | HorizonWarnEvery platform | LiveSocketAge platform | LiveSocketClock platform | LiveSocketPingClock platform | GoingStreamPollClock going | BodyDrainClock platform | PollClock platform | ListenerRosterUncached issues [J agents] | OutboxPublishes posts | CIRecords checks | CheckStatesCurrentHeadExpiry checks | Metrics platform | AnswersLatency agents | DashboardEntry platform | BuildCommit platform | QuestionMapETagKeys graph [J asks] | DashboardAssets platform | Clock platform | ParentStatusRule issues | Logger platform

### DepsInput (434-595), 62 fields
Same owners for shared names. Fields only in DepsInput: ServerURL, ServedOrigins, FormerOrigins (platform); EnvoyURL, EnvoyToken, EnvoyAccountTokenFile, EnvoyGoogleAudience, EnvoyTimeout (platform: listener client); App, GitHubAPIBase, GitHubTokenKeys, GitHubRate (github); AgentSecretsURL, AgentSecretsTokenFile (identity). SpecForm is *SpecForm here.
Deps-only (no DepsInput field; built or set after NewDeps): Origins, Envoy, GitHub, GitHubConnections, Architecture, Attributor, MergeBot, AgentSecrets, ReferenceReadGate, LiveSocketAge, LiveSocketClock, LiveSocketPingClock, GoingStreamPollClock, BodyDrainClock, PollClock.

### NewDeps (599-728) body, in order
1. issues: newIssueSettingsFrom(label, session) and its two refusals (600-606).
2. documents: refuse nil Docs (607-609).
3. platform/documents: origins = text.ServerOrigins(...); SpecForm built by NewSpecForm when nil (613-622).
4. platform: default Events broker (623-625).
5. platform: envoy client options and envoy.New (626-643).
6. github: githubapp options (rate counter, limits) and githubapp.New (647-653); GitHubConnections (654-657).
7. identity: cipher.New agent-secrets client (658-661).
8. platform: heartbeat default (662-665).
9. one keyed `deps := Deps{...}` literal (666-723): 57 keyed fields, two constructed inline: Architecture: architecture.NewImporter(...) (architecture), Attributor: delivery.NewAttributor().WithMergeWindow(...) (delivery).
10. delivery: MergeBot = mergebotstore.New(pool) when Store set (724-726).

### server struct (733-788)
Direct fields: deps Deps; searchItemsFilled, searchIndexesBuilt atomic.Bool (search); lifetime (platform); broadcastResolveBudget (posts/broadcast); rosters rosterCache (issues/agents); listAnswers *listAnswerCache (posts: comment list + activity feed); githubSnippets (github); commentLists *commentListCache (posts).
Embedded per-concern states, each already in its own file (server_*_state.go): serverRouteState (platform), serverSearchState (search), serverSourceMapsState (platform), serverDeliveryState (delivery/posts), serverCommentsState (posts), serverEventState (platform), serverLiveState (platform), serverWriteState (issues), serverPrioritiesState (priorities), serverResultsState (checks), serverQuestionsState (graph), serverIssueMapsState (issues). The struct comment (730-732) already says new fields go to the state file of their concern.
register (1146-1264) sets the per-concern fields from deps (issueMapWalkLimit, questionMapSeal, searchLogKey, searchPipeline, liveKinds, eventRelay, mentions, metrics registrations, deliveryHub, testHooks, refusals, going catalogues, routeIndex, openAPI, referenceReads).

### Composite literals of api.Deps (embedding moves a field out of literal reach)
Package api (unqualified `Deps{`): 88 literals in 54 files, 10 empty (`Deps{}`): server.go 5 (NewDeps returns), server_background_test.go 2, issue_route_status_cache_test.go 1, references_test.go 1, suggestions_test.go 1. Non-empty: 78 (one is NewDeps's full literal, server.go:666).
Per file (non-empty unless noted): agent_interrupts_test 2; agents_test 3; artifacts_test 1; ask_close_authority_test 1; author_only_node_test 1; cli_metadata_test 1; comment_delivery_resolution_test 1; comment_mention_logger_test 1; decode_v2_test 2; envoy_account_token_printed_test 1; event_stream_relay_test 1; going_catalogue_test 1; id_prefix_test 1; issue_assignee_test 1; issue_list_equality_test 2; issue_p0_scope_test 1; issue_resolved_priority_test 1; issue_route_status_cache_test 1 (empty); issue_route_status_test 1; keyed_bookkeeping_test 2; keyed_detached_test 1; legion_board_read_path_test 1; live_socket_test 1; merge_bot_tell_test 1; no_reach_base_test 1; no_reach_test 2; node_address_test 1; openapi_document.go 1 (non-test); openapi_serve_test 3; openapi_test 1; priority_list_equality_test 6; priority_read_merge_base_test 1; project_scope_test 2; publisher_shutdown_test 1; read_only_token_test 2; read_shape_test 1; references_test 1 (empty); results_ci_each_head_test 1; role_holder_clock_test 1; routes_shapes_test 2; routes_table_test 4; routes_v2_tour_index_test 2; routes_v2_tour_test 1; routes_versions_test 1; search_no_replica_test 1; send_resolved_delivery_test 6; server.go 6 (5 empty + NewDeps); server_background_test 2 (empty); subscribers_forms_test 1; subscribers_subject_test 1; subscribers_test 1; suggestions_test 1 (empty); v2_broker_refusals_test 3; v2_every_create_stores_its_node_test 1.
Outside package api (`api.Deps{`, Dispatch's api only; cipher's api.Deps excluded): 17 literals, 7 empty. C/: issue_ask_repair_test 2 (Store, Docs, Events), merge_bot_broker_test 3 (empty), merge_bot_retry_test 3 (2 empty, 1 Store), merge_bot_stacks_test 1 (empty), merge_bot_test 1 (Store), merge_window_every_test 1 (Store), settings_projects_test 2 (1 empty, 1 Store), startup_application.go:35 (Store, Docs, Events), startup_http.go:50 (Store, Events). D/mergebot/tells_issue_test.go:32 (Store, Docs, Events). D/startup/delivery_rank_cutover_test.go:72 (Store, Events).
Fields those literals set (count of literals): TestHooksEnabled 32 (every `(&server{deps: Deps{TestHooksEnabled: true}}).routes()` walk and Register with hooks); Store 32 (22 api + 10 outside); Envoy 16; Clock 8; AgentTokens 8; Events 7; Identity 6; Docs 5; AgentStream 2 (agent_interrupts_test.go:489,1495); AgentPublisher 1 (publisher_shutdown_test.go:57); OutboxPublishes 1 (comment_mention_logger_test.go:51); PollClock 1 (event_stream_relay_test.go:1223); LiveSocketAge 1 (live_socket_test.go:1179); plus NewDeps's 57.
So: if Store, Docs, Events, Envoy, Clock, PollClock, TestHooksEnabled, LiveSocketAge, Identity and AgentTokens stay direct fields of Deps (platform/shared), embedding module structs breaks only NewDeps's literal (server.go:666) and 4 test literals (AgentStream ×2, AgentPublisher, OutboxPublishes). Moving Identity/AgentTokens into an identity struct adds 12 literals (agents_test 3, artifacts_test 1, author_only_node_test 1, issue_assignee_test 1, issue_p0_scope_test 1, issue_resolved_priority_test 1, read_only_token_test 1, routes_table_test 2, search_no_replica_test 1).
Assignments `deps.X = ...` and reads `s.deps.X` keep working through promotion (e.g. server_test.go:690-701 sets LiveSocketAge, SearchItemsWorkerRuns, LiveSocketClock, LiveSocketPingClock, GoingStreamPollClock, BodyDrainClock, MergeBot).
DepsInput literals: 43 (package api 34 incl. server_test.go 4, files_test 3, events_identity_test 3, new_issue_settings_test 3, spec_form_test 2; outside 9: cmd/listener 2, C/settings_test.go:991 1, D/deliveryaudit 1, D/deliveryrank 1, D/graphcensus 1, D/outbox 2, D/routes/router.go:358 1). Unaffected unless DepsInput is embedded too (R14 names Deps only).

### Proposed server.go split
deps_<module>.go per module holding `type <module>Deps struct{...}` (embedded in Deps) and that module's part of NewDeps as a function of DepsInput: issues (NewIssue*, IssueCreateScope, ParentStatusRule, RouteRosterTTL, ListenerRosterUncached), identity (OIDC, BrokerTokens, AgentSecrets [+ Identity, AgentTokens, WhoamiOrigins if moved]), github (GitHub, GitHubConnections, GitHubOAuth), delivery (Attributor, MergeWindow*, MergeBot, ConflictWorker), checks (CIStamps, CIRecords, CheckStatesCurrentHeadExpiry), search (Embedder, SearchHedgeAfter, SearchItemsWorkerRuns), going (Answerer, GoingStreamPollClock), agents (AgentStream, AnswersLatency), posts (AgentPublisher, OutboxPublishes, ListenerTakeoverWindow), architecture (Architecture), projects (ProjectRepositoryReaders), documents (SpecForm; Docs stays shared), graph (QuestionMapETagKeys), Rewrite/Define (RewriteDefine, TestModels, DefineBound); platform/shared fields stay in server.go's Deps.

## 6. C/boot_config.go

Structure: one struct `bootConfig` (20-444), ~115 fields, and resolveBootConfig (457-467) = resolveBootCore (boot_config_core.go:30, keyed literal at 35-56) → resolveBootTestSettings (boot_config_testing.go:19, a table of {name, target}) → resolveBootFeatures (boot_config_features.go:28). Writing has its own resolver (writing_settings.go:256).
Settings rows are already per feature: settings.go holds `setting`, `settingGroup`, `declareSettingGroup(group)` (69; Order must be unique) and the table machinery; each feature file declares `var _ = declareSettingGroup(settingGroup{Order: N, Settings: []setting{...}})`. Non-test settings files at this head: 19 + settings.go: answerer(110), auth(90), broker(55), embedder(100), envoy(60), github(80), identity(20), issue_create(92), legion(95), local(120), meaning_vectors(94), merge_window(50), nats(40), projects(70), search(91), server(30), storage(10), text_trees(93), writing(115). (Spec v27 counted 18.)
What "each module's boot settings in its own file" moves: the bootConfig fields (and their resolver code in boot_config_core.go/_features.go/_testing.go) into per-module structs embedded in bootConfig, beside the settings_<feature>.go rows. Field owners:
- platform: DatabaseURL, NATSDisabled, NATSReplicas, TestHooksEnabled, ListenAddr, ListenSocket, PprofAddr, WebDist, RUM, APIV1End, TrustedProxyRanges, ConversationFrameOrigins, ServedOrigins, FormerOrigins, FileStoreBucket, PoolBudget, PoolIdle, ProcessHeartbeat, MaintenanceSweepInterval, HTTPDrain, ShutdownProbe, HorizonStallAfter, HorizonWarnEvery, EnvoyURL, EnvoyToken, EnvoyAccountTokenFile, EnvoyGoogleAudience, ListenerTakeoverWindow, RoleHolderWindows
- identity: AgentTokens, IdentityHeader, IAPAudience, IAPKeySetURL, SignInIssuer, SignInClientID, SignInClientSecret, SignInGroup, SignInDomain, OIDCIssuers, OIDCAudience, OIDCDiscoveryRetry, AgentSecretsURL, AgentSecretsTokenFile, ProofOrigins, SigningKey, InsecureCookie, DevSignIn, DevSignInSharedKey
- projects: ProjectOwnerFallback, ProjectRepositoryReaders
- issues: ParentStatusRule, NewIssueLabel, NewIssueSession, IssueCreateScope, RouteRosterTTL, ListenerRosterUncached
- documents: SpecRoots, SettleDelay, MarkWait, UnrecordedMarkTTL, EditNoticeQuiet, MaxLiveRooms, MaxDocConnections, CreateStaged, HoldDecisionsStep, DecisionsStepInterval, TextTreeFillOff
- github: GitHubAPIBase, GitHubLink, RedeliveryHook, RedeliveryInterval, RateReadingBeforeReset
- checks: VerdictAppID, CIReconcileInterval, CIReconcileAtStart, CIReconcilePassDeadline
- delivery: ClosePullRequests, MergeWindowRepos, MergeWindowWorkerURL, MergeWindowQueueCaps, MergeBotModes, MergeBotGroupSizes, MergeBotStacks, MergeBotRetryRecord, MergeBotBroker, MergeWindowApprovalCheck, MergeGroupCancels, CancelApp, DeliveryReconcileInterval, ReconcileAtStart, MergeBotFast
- search: SearchFillReadTimeout, CoverageFillTimeout, CoverageFillBackoff, CoverageStatementTimeout, CoverageFillFailures, SearchFillLockTimeout, SearchFillStandbyRetry, SearchIndexBackground, SearchIndexRetry, SearchFillReleaseTimeout, SearchFillOff, SearchHedgeAfter, MeaningVectorsFillPacing, Embedder, EmbedderOff, HNSWFreezeThreshold, HNSWFreezeInterval
- legion: LegionStateTokenDir, LegionStateTokenURLs
- architecture: ArchitectureImportAtStart
- going: Answerer
- Rewrite/Define: Writing, DefineBound
bootConfig keyed literals that set fields (break when those fields move into embedded structs): 13 — boot_config_core.go:35 (non-test, 21 fields across platform/identity/projects/issues/documents/github/legion), subcommands.go:866 (DevSignIn), merge_bot_broker_test.go:40,258,299,558, merge_bot_test.go:34, merge_window_every_test.go:39, service_token_log_test.go:28,36,42, settings_test.go:947,982. `bootConfig{}` empties are unaffected.

## 7. D/api/server_test.go fixtures
- 83 const apiTestParallelism; 93 TestMain (platform)
- 104 sharedAgentTokens (identity); 118 withDocumentService (documents)
- 145-436 type testServerOptions: ~85 fields. Owners: issues (newIssueLabel, newIssueSession, issueMapWalkLimit, claimWalkStatement, claimWalkBound, afterIssueLoad, issueCreateScope, parentStatusRule, duplicateBound, takeover? no), documents (specRoots, settle, deferBlockIndexBlocks, documentClock, persistence, documentSocket, documentLogger, browserPeers, files [platform]), search (searchItemsWorkerRuns, embedder, searchHedgeAfter, slotWait, cutStatementBound, relatedBound), delivery (mergeWindowRepos, mergeWindowQueueCaps, noMergeBot, conflictWorker, pageWaits), github (app, githubAPIBase, githubOAuth), identity (oidc, brokerTokens, agentSecretsURL, identity), platform (store, testHooks, servedOrigins, formerOrigins, logger, lifetime, clock, streamHeartbeat, tracer, liveSocketAge, liveSocketClock, liveSocketPingClock, bodyDrainClock, liveKinds, dashboardEntry, buildCommit, dashboardAssets, metrics), posts/platform listener (envoyURL, envoyTimeout, takeoverWindow, mentionLookupBound, outboxPublishes, agentPublisher, noAgentPublisher, listenerRosterUncached, inboxStatementBound), agents (agentStream), going (answerer, goingStreamPollClock), checks (ciStamps, ciRecords, checkStatesCurrentHeadExpiry, processLiveWindow), projects (projectRepositoryReaders), graph (referencesBound, questionMapETagKeys, questionBlocksCache, questionMapHooks, graphExcerptLogs), Rewrite/Define (rewriteDefine, testModels, defineBound)
- 444 testTakeoverWindow, 453 testReferencesClosureBound, 457 testServerURL, 462 testOrigins, 465 testSigningKey (platform/identity)
- 468 headerIdentity, 473 seedPeople (identity)
- 482 newTestHandler, 488 newTestHandlerWithStore, 494 newTestHandlerWithTestHooks, 502 testEnvoyAccountTokenFile, 518 newTestServer, 526 newRegisteredTestServer, 531 cleanupsOf, 544 newStoppableTestServer, 569-751 buildTestServer (maps options → docs.Deps, DepsInput literal 635-687, post-NewDeps deps.X assignments 690-701, register, served.X assignments 704-721)
- 753 waitBackgroundOf, 773 directServer, 780 awaitArmedAt, 791 awaitArmedCountAt (platform)
- 811 writeSessionRecord, 823 writeSessionRecordAt (agents/listener)
- 851 waitForDatabaseLocks, 858 awaitResponse, 863 dispatchRequest, 873 newDispatchRequest, 909 multipartRequest, 929 databaseFingerprint, 960 assertUnchanged, 974 awaitBackgroundWrites, 996 assertRefusal, 1008 decodeBody, 1019 overCapCases, 1035 assertCapExceeded, 1047 assertBlockCapExceeded, 1057 assertBlockCountExceeded, 1065 assertRefusalMessage (platform test kit)
- tests 1077-2776: issues (create, external issue ×6, route/version events, list events, user issue state, status patches, external links, resolve), documents (artifact versions, slugs ×2, uploads, document text unavailable + failingLoadStore 1268-1286, edit op, upload indexes references, quiesce hook), posts (message mutation), identity (actor rules, bearer reads, revoked cookie, document socket cookie: newCookieServer 2562, newCookieServerOn 2570, cookieRequest 2557), platform (JSON content type, large body, event notify rules)
- 2795-3009 quiet wait: awaitSettledDocuments, awaitQuietDatabase, quietRead, awaitQuiet, quietBusy, quietProjects, workRunning, (*mentionSender).idle, quietServer, quietServers, registerQuietServer(Until), quietServersOn (platform)
testServerOptions literals are everywhere: ≥43 files among `a*_test.go` alone use keyed `testServerOptions{...}` (not counted for the whole package). Embedding per-module option structs into testServerOptions would break every keyed literal that names a moved field, so the per-module test split is better done by moving fields' wiring (buildTestServer's per-module parts) and per-module tests into module test files while the option names stay addressable — a design choice for the plan.

## 8. git share (item 5) — NOT RUN
This agent has no shell, so it ran no git command. Figures from the spec (dispatch://INFRA-7486/spec@v27 "The hub files", read at faa4b347, 2026-12-04..2026-12-18, 524 server commits): server.go 55 (10%), model.go 51 (10%), conditions.go 40 (8%), codes.go 34 (6%), search.go 30 (6%), boot_config.go 30 (6%), server_test.go 28 (5%).
Commands for the main agent (one at a time):
  for f in packages/envoy/internal/dispatch/model/model.go packages/envoy/internal/dispatch/api/apicode/codes.go packages/envoy/internal/dispatch/api/apicode/conditions.go packages/envoy/internal/dispatch/api/search.go packages/envoy/internal/dispatch/api/server.go packages/envoy/cmd/dispatch/boot_config.go packages/envoy/internal/dispatch/api/server_test.go; do printf '%s ' "$f"; git log --first-parent main --since=2026-12-04 --format=%H -- "$f" | wc -l; done
  git log --first-parent main --since=2026-12-04 -p -U0 --format=%H -- <file> | grep '^@@' | sed 's/.*@@ //' | sort | uniq -c | sort -rn | head -40
