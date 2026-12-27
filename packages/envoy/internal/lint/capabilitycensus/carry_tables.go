package capabilitycensus

var carryHelpers = map[string]CarryEntry{
	"api.server.judgeStep.refused": {Reason: "it answers an error of 500 or more as it stands, and any other as the step's denial with the code and message the call answers (deniedStep)",
		Code: "d190dfb5883dffcb"},
	"api.askOwnerAtCall": {Reason: "it names a closed issue's refusal or a deleted document's at-call with its own code, and answers any other error as it stands",
		Code: "4bf2f09801a52ea0"},
	"api.heldUnlessNotFound": {Reason: "it answers a read's 404 as a row no one holds, which readStepTargets answers at-call TARGET_NOT_READABLE, and any other error as " +
		"it stands", Code: "2425d33f3255b4b7"},
	"api.missingRowAtCall": {Reason: "it answers a read's pgx.ErrNoRows as the at-call it is handed, since the call reads the row again on its own transaction, and " +
		"any other error as it stands", Code: "ab6c2631768b76c6"},
	"api.missingTargetUnreadable": {Reason: "it answers a read's pgx.ErrNoRows as errStepTargetUnreadable, which judgeStep answers at-call TARGET_NOT_READABLE, and " +
		"any other error as it stands", Code: "dcd3f86658102fe5"},
	"api.refuseMissingArtifact": {Reason: "it answers a read's pgx.ErrNoRows as the write's ARTIFACT_NOT_FOUND (a clause Translations names), and any other error as " +
		"it stands", Code: "9ed24235a1744c7e"},
	"api.refuseBoardRank": {Reason: "it answers each boardrank error as the write's RANK_INPUT or RANK_CONTENDED refusal (clauses Translations names), and any other " +
		"error as it stands", Code: "a77497ae18e3d9c4"},
	"api.carriedBlocksRefusal": {Reason: "it answers itemblocks' carried-blocks error as the write's INVALID_COMMENT (a clause Translations names), and any other " +
		"error as it stands", Code: "46e0ff5bf7c60c86"},
	"api.claimAtCall": {Reason: "it names the claim at-call where a session holds it and only its liveness decides, and answers any other error as it stands",
		Code: "3768413192ac5793"},
	"api.server.judgeIssueWrite.atCall": {Reason: "it answers the document work's pending at-call where one is held, which comes first in the write's order, and " +
		"otherwise the at-call it is handed", Code: "95ceee1bf6ae4cb5"},
}

var carryTranslations = map[SiteKey]Translation{
	{Function: "api.server.judgeStep", Form: "errors.Is(err, errStepTargetUnreadable)", Ordinal: 1}: {Reason: "a layer that cannot read the step's target answers it at-call " +
		"TARGET_NOT_READABLE (unreadableTargetStep), as the call answers such a target before any rule of its route", Code: "626fe5a1daec873f"},
	{Function: "api.server.judgeStep", Form: "errors.Is(err, errStepTargetUnreadable)", Ordinal: 2}: {Reason: "a judge that cannot read the step's target answers it at-call " +
		"TARGET_NOT_READABLE (unreadableTargetStep), as the call answers such a target before any rule it would refuse with", Code: "626fe5a1daec873f"},
	{Function: "api.server.judgeStep", Form: "atCall != nil && err != nil", Ordinal: 1}: {Reason: "a judge that answers both a rule at call and an error is the check's own " +
		"failure, which answers the error wrapped (%w), never allowed", Code: "626fe5a1daec873f"},
	{Function: "api.server.judgeStep", Form: "unread", Ordinal: 1}: {Reason: "a target the call reads only inside its handler answers at-call TARGET_NOT_READABLE once the " +
		"judge refuses nothing before it, whatever rule the judge names at-call after it", Code: "626fe5a1daec873f"},
	{Function: "api.server.judgeStep", Form: "atCall != nil", Ordinal: 1}: {Reason: "a judge's at-call is the step's at-call RULE_AT_CALL with the rule's own code (atCallStep)", Code: "626fe5a1daec873f"},
	{Function: "api.server.judgeSight", Form: "api.sightRowRefusal", Ordinal: 1}: {Reason: "the gate's not-found refusal of a row the caller does not see, " +
		"or that no row holds, answers the step at-call TARGET_NOT_READABLE (layerJudgement.unreadable), as the call answers such a row before any rule " +
		"of its route; the read's error is returned with it", Code: "ce08ea7974d32c4a"},
	{Function: "api.missingTargetUnreadable", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}: {Reason: "a read's pgx.ErrNoRows is a target the call cannot " +
		"find, which judgeStep answers at-call TARGET_NOT_READABLE, as readStepTargets answers one", Code: "dcd3f86658102fe5"},
	{Function: "the function literal #1 in api.server.judgeIssueWrite", Form: "documents != nil", Ordinal: 1}: {Reason: "the " +
		"document work's pending at-call comes first in the write's order, so it is the step's at-call where it is held, before any found later", Code: "95ceee1bf6ae4cb5"},
	{Function: "api.server.judgeIssueWrite", Form: "api.issueAskStatesAtCall", Ordinal: 1}: {Reason: "the document work's at-call is held until the rules after it in the " +
		"write's order are judged, and every later return answers it, an earlier refusal, or another at-call through atCall, which answers it first", Code: "8947118587307304"},
	{Function: "api.server.judgeIssueWrite", Form: "api.reopenAboveAskStatesAtCall", Ordinal: 1}: {Reason: "the document work's at-call of the issues the rule " +
		"reopens above, read only where the issue's own document work holds none, is held as that one is, until the rules after it in the write's order are " +
		"judged, and every later return answers it, an earlier refusal, or another at-call through atCall, which answers it first", Code: "8947118587307304"},
	{Function: "api.patchLabelsOf", Form: "api.labelsMergeRefusal", Ordinal: 1}: {Reason: "the cap only decides here whether the merge is written; the judge " +
		"calls patchLabelsMergeRefusal right after patchLabelsOf, on the check's one read-only snapshot, and returns its refusal where the write refuses " +
		"the merge, after the rules writeIssueAttempt runs before it, as the write does; patchLabelsMergeRefusal answers nil to a PATCH with no labels_add, " +
		"which the write does not ask, and sends no statement, so no row the write writes between the two changes its answer (laterAtCall). That the " +
		"write asks it of the same call, read and before rests on the census's matching of calls by the variables their arguments name, and on no " +
		"function the write hands, between the two, a value that can share memory with call, read or before writing through it, which Holds pins: a " +
		"value whose type can hold a reference into a type theirs can, or a func value or an interface, values readIssueWrite copied from call's fields " +
		"among them; a string, a number, a context.Context and a database handle hold no reference a callee can write through, a database handle's " +
		"writes being laterAtCall's to read. No pinned function stores such a value where an unpinned one can reach it (a package variable, a field of " +
		"a value that outlives the request, a channel, an escaping closure, context.WithValue), and only a pinned function can add such a store, so that " +
		"edit fails the entry",
		Later: "api.patchLabelsMergeRefusal", Code: "6581e1c05ed826f4", Holds: map[string]string{
			"access.CredentialCovers":                                 "4fcd8cde17c93cb1",
			"api.ParentStatusRule.On":                                 "cdc1fa42307decc6",
			"api.ParentStatusRule.holds":                              "49e457f5fa444a28",
			"api.ParentStatusRule.reach":                              "b0e20b74eeed606b",
			"api.carriesLegion":                                       "9ad4d58550d6a550",
			"api.checkLegionLabelRemoval":                             "b97145297af8a361",
			"api.childrenOf":                                          "ea0ad6ef543c39f5",
			"api.closedUnderTheRule":                                  "d029d6f72938d411",
			"api.closureBudget.Query":                                 "5f72903054c4bbce",
			"api.closureBudget.QueryRow":                              "539ba26d35ed9ad4",
			"api.closureBudget.spend":                                 "7128463373402055",
			"api.conflictIssueProject":                                "5584d420a42da51c",
			"api.credentialProvesSession":                             "c8f5f9f6f193f003",
			"api.foreignChildProject":                                 "9dd0fab8a7798aa8",
			"api.issueWritePlanOfPatch":                               "5421dd0f2ca4c461",
			"api.issueWriteStep.changesParent":                        "d2295fe2f4b1064d",
			"api.issueWriteStep.changesStatus":                        "cff37935fc35c21b",
			"api.issueWriter.provesProjectDaemon":                     "971eb1f02d220541",
			"api.openBelow":                                           "57976a7429315bbf",
			"api.ownAdvances":                                         "fbeae844011ad5df",
			"api.parentStatusConflictOf":                              "15a877b511a51fcc",
			"api.personOrStatusRepair":                                "4503f8ec4d1939e7",
			"api.plannedIssue.open":                                   "81b04c91479b932f",
			"api.projectControllerMatches":                            "af146a8e3df78b67",
			"api.projectStatusControllerMatches":                      "5082a3fb1df1025e",
			"api.queryer.Query":                                       "364fb355531118cb",
			"api.queryer.QueryRow":                                    "a57d1fb1ffed7c51",
			"api.readChildStatusScope":                                "508075cab9d62b44",
			"api.readRuleSubtrees":                                    "bf0a52149007c437",
			"api.readStatusController":                                "ffcebf62407e6340",
			"api.refuseAdvancesRevision":                              "c8cc81d39341a2da",
			"api.refusedRow.Scan":                                     "b506e80239cf61e3",
			"api.seenBy":                                              "78cc3cafad1c3800",
			"api.seenByViewer":                                        "cc458832e7d472cb",
			"api.seenConflictIssues":                                  "b2799377d3559771",
			"api.server.authorizeChildStatus":                         "c1d9493fe4a17ff5",
			"api.server.judgeIssueWrite":                              "8947118587307304",
			"api.server.patchStatusRights":                            "03779f6207fd3af4",
			"api.server.writeIssueAttempt":                            "142194bc6c98a856",
			"api.stringPointersEqual":                                 "472c0f4284304a57",
			"api.unreadTargetQueryer.Query":                           "a60c9b1019b3125d",
			"api.unreadTargetQueryer.QueryRow":                        "86c9225a9389683b",
			"api.viewerSeesEveryRow":                                  "2e1fd5ae3d957693",
			"api.writeRowProject":                                     "c29f658b877091d4",
			"asof.Bind":                                               "4fc79d4865d1e764",
			"asof.CutFrom":                                            "c3018bcd21e8e227",
			"asof.artifactRetirementsShadow":                          "7355cb3f4a1a03b0",
			"asof.artifactsShadow":                                    "076bf7e66f00daed",
			"asof.documentRetiredOnOwner":                             "7b34918bec0ca6b2",
			"asof.refuse":                                             "bf9587727c99119e",
			"asof.shadowList":                                         "61079a35d7bbd227",
			"boardrank.Allocate":                                      "94664b0ea3913922",
			"boardrank.PlanMove":                                      "d981d00aea3a7ace",
			"boardrank.adjacent":                                      "f614de60f75058f6",
			"boardrank.neighbour":                                     "b6e4550d0008e814",
			"boardrank.placeRun":                                      "e8f92f77f9d0d229",
			"boardrank.readRank":                                      "8af3430d160cfdaa",
			"boardrank.readRun":                                       "d24082fa1d3c50c1",
			"boardrank.scanPosition":                                  "b2f5a4bf51656a3b",
			"bus.consumerReplyWitness.Value":                          "da0b5ac055f3ebef",
			"clock.Clock.Now":                                         "e7fa9d6ca59be659",
			"inbox.Record.Scan":                                       "0b8685037a107dd2",
			"model.Credential.Holds":                                  "91622e30a80d6670",
			"model.Credential.IsPerson":                               "598b772f0d6685f1",
			"poolguard.Check":                                         "4991905434ae0223",
			"poolguard.Hold":                                          "d91f19b0448e6988",
			"poolguard.HoldsPooledConnection":                         "79b0a47d8b7b88f8",
			"poolguard.Tracked":                                       "58dfd9c4097f772c",
			"refs.taggedQueryer.Query":                                "bdba6d34b54e5696",
			"refs.taggedQueryer.QueryRow":                             "0f12337883cf8f29",
			"store.Pool.Query":                                        "bf94372cdd8be52e",
			"store.Pool.QueryRow":                                     "9ee6db83bf0751f0",
			"store.Pool.guard":                                        "aa08372df9a253f7",
			"store.Pool.pgxFor":                                       "174a568bec5106d9",
			"store.Pool.queryAtCut":                                   "a30d6559a9f63bd7",
			"store.Pool.queryRowAtCut":                                "97ef77374ac79820",
			"store.Queued.failed":                                     "25b10e3f017b7b03",
			"store.batchRow.Scan":                                     "540fd974dfc331fc",
			"store.cutRow.Scan":                                       "64f1f043b9550cdb",
			"store.cutTx.Query":                                       "07acfd26b3b79588",
			"store.cutTx.QueryRow":                                    "bacaab4f6bd3414e",
			"store.endRead":                                           "a823d22409a189b5",
			"store.errRow.Scan":                                       "eda900af872c4971",
			"store.logRefusal":                                        "63014fd5d7b5f651",
			"store.timedSpan.Value":                                   "9c7e424291c4068e",
			"store.trackedRows.Close":                                 "dcd74a106ecb6a5c",
			"store.trackedRows.Next":                                  "899beb94ee5ce237",
			"store.trackedRows.Scan":                                  "1cad441b5f09b0f6",
			"store.trackedTx.Rollback":                                "1bbfaddc7890add1",
			"store.trackedTx.end":                                     "9344d7a8b771add0",
			"the function literal #1 in api.closedUnderTheRule":       "42029463c0c8cd31",
			"the function literal #1 in api.openBelow":                "a7431b9ee51bee39",
			"the function literal #1 in api.seenByViewer":             "3722eda2cbdc0575",
			"the function literal #1 in api.server.writeIssueAttempt": "93a4d293bc1bc1e4",
			"the function literal #1 in boardrank.readRun":            "bd8563e005a4303f",
			"the function literal #1 in store.Pool.queryAtCut":        "0403150d542d70a2",
		}},
	{Function: "api.probeEqualMove", Form: "err != nil || !plan.Equal", Ordinal: 1}: {Reason: "a plan the probe cannot make leaves its answer to planBoardMove, " +
		"which answers that error (refuseBoardRank). The write plans after statements the census cannot read " +
		"(laterAtCall names them), so the judge holds no answer of the plan's: right after the probe it calls closeMoveAtCall, which answers the plan " +
		"at-call wherever the write plans a move, a close whose call moves the issue, as Holds pins its code, and returns that at-call where the write " +
		"plans, after a close's p0 and close-rights refusals, as writeIssueAttempt plans after refuseP0BeforeSettlement and " +
		"refuseUnauthorizedCloseBeforeSettlement; a close that moves nothing plans nothing. " +
		"That the write plans the move the probe read rests on the census's matching of calls by the variables their arguments name, and on no function " +
		"the write hands, between the two, a value that can share memory with call writing through it, which Holds pins: a value whose type can hold a " +
		"reference into a type call's can, or a func value or an interface; a string, a number, ctx and tx hold no reference a callee can write " +
		"through, tx's writes being laterAtCall's to read. No pinned function stores such a value where an unpinned one can reach it (a package " +
		"variable, a field of a value that outlives the request, a channel, an escaping closure, context.WithValue), and only a pinned function can add " +
		"such a store, so that edit fails the entry. A move that is not between equal neighbours has no rollout refusal",
		Later: "api.planBoardMove", Code: "7d2910a5befbc4d5", Holds: map[string]string{
			"api.ParentStatusRule.On":                            "cdc1fa42307decc6",
			"api.ParentStatusRule.holds":                         "49e457f5fa444a28",
			"api.carriesLegion":                                  "9ad4d58550d6a550",
			"api.checkLegionLabelRemoval":                        "b97145297af8a361",
			"api.closeChecksRights":                              "f05020c8a7f93910",
			"api.closeMoveAtCall":                                "4a57cebbfeabd133",
			"api.controllerRole":                                 "af1237f6d0d2d8d8",
			"api.credentialProvesSession":                        "c8f5f9f6f193f003",
			"api.decidePatchP0":                                  "a2ea6c0d9c4ed5e1",
			"api.discardLedger":                                  "297d01dfe4fedb85",
			"api.intPointersEqual":                               "fc410608b62c04cd",
			"api.isPriorityZero":                                 "4d85c0a6ff9945d7",
			"api.goingRouteMutation.prepareIssueWrite":           "8494affb22572199",
			"api.issueStatus":                                    "db21828706a88d1d",
			"api.issueWriteStep.changesParent":                   "d2295fe2f4b1064d",
			"api.issueWriteStep.changesStatus":                   "cff37935fc35c21b",
			"api.issueWriter.provesProjectDaemon":                "971eb1f02d220541",
			"api.makesP0WithoutScope":                            "c34185e61ee35e5f",
			"api.newCloseBasisEdit":                              "1a88c848fdc4046e",
			"api.p0Write.movesOrClears":                          "75626b95576a8743",
			"api.passedDownPriority":                             "6af0b154244edb34",
			"api.patchP0Refusal":                                 "5f47fba2c1eba3b6",
			"api.personOrStatusRepair":                           "4503f8ec4d1939e7",
			"api.priorityMove.makesP0":                           "2720e4bf41e3199f",
			"api.projectControllerMatches":                       "af146a8e3df78b67",
			"api.projectP0ControllerMatches":                     "c9f3c4ff06ac0b8e",
			"api.projectStatusControllerMatches":                 "5082a3fb1df1025e",
			"api.queryer.QueryRow":                               "a57d1fb1ffed7c51",
			"api.readChildStatusScope":                           "508075cab9d62b44",
			"api.readPriorityMove":                               "a5e63ca20b6a2491",
			"api.readStatusController":                           "ffcebf62407e6340",
			"api.refuseP0BeforeSettlement":                       "8330df29a72709bd",
			"api.refusedRow.Scan":                                "b506e80239cf61e3",
			"api.server.authorizeChildStatus":                    "c1d9493fe4a17ff5",
			"api.server.judgeIssueWrite":                         "8947118587307304",
			"api.server.readyPool":                               "0e4b43bdedfb4bc9",
			"api.server.refuseUnauthorizedCloseBeforeSettlement": "0eb185fdeaa47093",
			"api.server.settleIssueBeforeClose":                  "efd31b477a69d1c0",
			"api.server.unauthorizedCloseRefusal":                "8d745be634a3d557",
			"api.server.writeIssueAttempt":                       "142194bc6c98a856",
			"api.stringPointersEqual":                            "472c0f4284304a57",
			"api.unreadTargetQueryer.QueryRow":                   "86c9225a9389683b",
			"asof.Bind":                                          "4fc79d4865d1e764",
			"asof.CutFrom":                                       "c3018bcd21e8e227",
			"asof.artifactRetirementsShadow":                     "7355cb3f4a1a03b0",
			"asof.artifactsShadow":                               "076bf7e66f00daed",
			"asof.documentRetiredOnOwner":                        "7b34918bec0ca6b2",
			"asof.refuse":                                        "bf9587727c99119e",
			"asof.shadowList":                                    "61079a35d7bbd227",
			"bus.consumerReplyWitness.Value":                     "da0b5ac055f3ebef",
			"docs.API.Join":                                      "4e4ee03eafa55e35",
			"docs.API.SettleIssueDocuments":                      "6ba819712bf2372f",
			"docs.Ledger.Discard":                                "aacb4d7cb0d2c53e",
			"docs.LoggedError":                                   "3d5b2b6bbcbefaa2",
			"docs.Service.Join":                                  "8668e9e132cb631c",
			"docs.withLedger":                                    "00cf7c921499231b",
			"inbox.Record.Scan":                                  "0b8685037a107dd2",
			"model.Credential.Holds":                             "91622e30a80d6670",
			"model.Credential.IsPerson":                          "598b772f0d6685f1",
			"poolguard.Check":                                    "4991905434ae0223",
			"poolguard.HoldsPooledConnection":                    "79b0a47d8b7b88f8",
			"store.Pool.QueryRow":                                "9ee6db83bf0751f0",
			"store.Pool.guard":                                   "aa08372df9a253f7",
			"store.Pool.pgxFor":                                  "174a568bec5106d9",
			"store.Pool.queryRowAtCut":                           "97ef77374ac79820",
			"store.Queued.failed":                                "25b10e3f017b7b03",
			"store.batchRow.Scan":                                "540fd974dfc331fc",
			"store.cutRow.Scan":                                  "64f1f043b9550cdb",
			"store.cutTx.QueryRow":                               "bacaab4f6bd3414e",
			"store.endRead":                                      "a823d22409a189b5",
			"store.errRow.Scan":                                  "eda900af872c4971",
			"store.logRefusal":                                   "63014fd5d7b5f651",
			"store.timedSpan.Value":                              "9c7e424291c4068e",
			"store.trackedRows.Close":                            "dcd74a106ecb6a5c",
			"store.trackedRows.Next":                             "899beb94ee5ce237",
			"store.trackedRows.Scan":                             "1cad441b5f09b0f6",
			"store.trackedTx.Rollback":                           "1bbfaddc7890add1",
			"store.trackedTx.end":                                "9344d7a8b771add0",
			"the function literal #1 in api.pooledOwnerRead":     "be7c9f323adfec9d",
			"the function literal #1 in store.Pool.queryAtCut":   "0403150d542d70a2",
		},
		Handed: map[string]HandOff{
			"api.server.readCloseChecks": {Reason: "readCloseChecks reads the close checks of the issue the write closes. Between the probe and the " +
				"plan the write hands it ctx, the issue's key, a string, and the close basis edit that newCloseBasisEdit makes, which copies repo and " +
				"parent and builds its own list of URLs, so it holds no memory of call's; its receiver is s, which planBoardMove is not handed. Handed " +
				"nothing of call's, it can neither write into what planBoardMove reads nor store a reference to it where a function beneath could",
				Builders: map[string]string{"api.newCloseBasisEdit": "1a88c848fdc4046e"}},
		}},
	{Function: "api.server.planStatusChangeOn", Form: "api.parentStatusConflictOf", Ordinal: 1}: {Reason: "the conflict is returned as the plan's conflict " +
		"(statusChangePlan.conflict), which judgeIssueStatusChange returns after the plan's error and the close checks' at-call, and " +
		"changeIssueStatusFrom answers after the close checks and before any step writes; its error is returned (if err != nil); where the named " +
		"issue's reopen after it is refused (requireChildReopenAuthority) or a read fails, that refusal or error is returned in its place, for the " +
		"write as for the judge, which both plan through this same function", Code: "f0283489ba640c44"},
	{Function: "api.readCreateParent", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                            {Reason: "a missing parent is the write's own refusal (parentNotFound), which the write answers through this same function", Code: "8ae369bf7e6ebf41"},
	{Function: "api.readRetractedResult", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                         {Reason: "a missing result is the write's own refusal (retractedResultMissing), which the write answers through this same function", Code: "11ee7a5668e14e4a"},
	{Function: "api.requireIssueForAdvances", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                     {Reason: "a missing advances issue is the write's own ADVANCES_INPUT refusal, which the write answers through this same function", Code: "607372e03aa48e94"},
	{Function: "api.scanArtifactOrNotFound", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                      {Reason: "a missing artifact row is the write's own 404 (artifactNotFound), which the write answers through this same function", Code: "bdf7a25d2842fc32"},
	{Function: "api.server.describeAsk", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                          {Reason: "an ask missing from this owner is the write's own INVALID_COMMENT refusal; any other read error is returned", Code: "09e5aa88bcbe90a8"},
	{Function: "api.server.loadOwnedComment", Form: "errors.Is(err, pgx.ErrNoRows) || (err == nil && !commentHasOwner(comment, owner))", Ordinal: 1}: {Reason: "a missing reply_to comment, or one on another owner, is the write's own INVALID_COMMENT refusal, which the write answers through this same function", Code: "29bdd901ae7a1497"},
	{Function: "api.heldOwnRepoLabel", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                            {Reason: "an issue with no own repo label answers \"\", which its callers decide on; the write reads it through this same function", Code: "9367627e63d2de75"},
	{Function: "api.newestFileVersion", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                           {Reason: "a document with no file version answers the zero version, which its callers decide on; the write reads it through this same function", Code: "a211d9c856b461a1"},
	{Function: "api.projectVisibility", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                           {Reason: "a project with no row answers found false, which its callers refuse as not found; the write reads it through this same function", Code: "3c35f087a8ecd67b"},
	{Function: "api.queryProjectControllerMatch", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                 {Reason: "a project whose controller binding names no such session answers false, which its callers decide on; the write reads it through this same function", Code: "f4db08d9e677ec3e"},
	{Function: "api.server.unauthorizedCloseRefusal", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                             {Reason: "an issue no row holds refuses nothing here and is left to the lock step's own answer; the write runs this same function", Code: "8d745be634a3d557"},
	{Function: "api.readIssuePriorityStanding", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                   {Reason: "an issue with no priority row answers found false, which its callers decide on; the write reads it through this same function", Code: "815ddea903da4672"},
	{Function: "api.refuseDeletedStandingDocument", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                               {Reason: "a standing document with no row is no deleted one, so the rule refuses nothing; the write runs this same function", Code: "96287ee65b150d06"},
	{Function: "api.server.verificationDocument", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                 {Reason: "a result with no verification document answers found false, which its callers decide on; the write reads it through this same function", Code: "1ee0cab62890de1a"},
	{Function: "api.storedGone", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                                  {Reason: "a node with no stored row answers gone false, which its callers decide on; the write reads it through this same function", Code: "4dfdacc38c4a573a"},
	{Function: "prioritystore.Read", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                              {Reason: "a node with no priority row answers found false, which its callers decide on; the write reads it through this same function", Code: "9cbb5ec4ad443e2a"},
	{Function: "refs.CurrentItemBlock", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                           {Reason: "an item with no block row answers found false, which its callers decide on; the write reads it through this same function", Code: "25126ef0cb2fcea8"},
	{Function: "refs.CurrentItemBlockText", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                       {Reason: "an item with no block row answers \"\", which its callers decide on; the write reads it through this same function", Code: "e7bf36aefafd057e"},
	{Function: "refs.interactionFrames", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                          {Reason: "a run excluded by the node's state, source or visibility predicate answers no frames; any other read error is wrapped with %w and returned", Code: "c6d679bbfb5880b1"},
	{Function: "api.carriedBlocksRefusal", Form: "errors.As(err, &carriedErr)", Ordinal: 1}:                                                          {Reason: "itemblocks' carried-blocks error is the write's own INVALID_COMMENT refusal, mapped by this same helper", Code: "46e0ff5bf7c60c86"},
	{Function: "api.refuseBoardRank", Form: "errors.Is(err, boardrank.ErrMissingNeighbour)", Ordinal: 1}:                                             {Reason: "boardrank's missing-neighbour error is the write's own RANK_INPUT refusal, mapped by this same helper", Code: "a77497ae18e3d9c4"},
	{Function: "api.refuseBoardRank", Form: "errors.Is(err, boardrank.ErrOlderRelease)", Ordinal: 1}:                                                 {Reason: "boardrank's older-release error is the write's own RANK_CONTENDED refusal, mapped by this same helper", Code: "a77497ae18e3d9c4"},
	{Function: "api.refuseBoardRank", Form: "errors.Is(err, boardrank.ErrSelfNeighbour)", Ordinal: 1}:                                                {Reason: "boardrank's self-neighbour error is the write's own RANK_INPUT refusal, mapped by this same helper", Code: "a77497ae18e3d9c4"},
	{Function: "api.refuseBoardRank", Form: "errors.Is(err, boardrank.ErrUnordered)", Ordinal: 1}:                                                    {Reason: "boardrank's unordered-neighbours error is the write's own RANK_INPUT refusal, mapped by this same helper", Code: "a77497ae18e3d9c4"},
	{Function: "api.refuseMissingArtifact", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                       {Reason: "a missing artifact row is the write's own ARTIFACT_NOT_FOUND, which the write maps through this same helper", Code: "9ed24235a1744c7e"},
	{Function: "api.editCommentRefusal", Form: "itemblocks.Check", Ordinal: 1}:                                                                       {Reason: "blockBoundError answers the decision-block check's error as DECISION_BLOCK_IN_BODY or CAP_EXCEEDED, as the write does through the same function", Code: "cce8717276ab848c"},
	{Function: "api.loadLiveArtifactRowByID", Form: "api.loadArtifactRowByID", Ordinal: 1}:                                                           {Reason: "liveArtifact answers a deleted document as artifactDeletedError, the write's own refusal, and any read error as it stands; the write runs this same read", Code: "ee08824731ee89ad"},
	{Function: "api.messageBody", Form: "itemblocks.Check", Ordinal: 1}:                                                                              {Reason: "blockBoundError answers the decision-block check's error as DECISION_BLOCK_IN_BODY or CAP_EXCEEDED, as the write does through the same function", Code: "486b8b1e49b47999"},
	{Function: "api.server.judgeComment", Form: "itemblocks.Check", Ordinal: 1}:                                                                      {Reason: "blockBoundError answers the decision-block check's error as DECISION_BLOCK_IN_BODY or CAP_EXCEEDED, as the write does through the same function", Code: "bcf44423a54ead7b"},
	{Function: "api.server.loadAnchorArtifact", Form: "api.server.readAnchorArtifact", Ordinal: 1}:                                                   {Reason: "liveArtifact answers a deleted document as artifactDeletedError, the write's own refusal, and any read error as it stands; the write runs this same read", Code: "86f540815b06e374"},
	{Function: "api.server.loadDocumentOfStep", Form: "api.server.loadDocumentOfPath", Ordinal: 1}:                                                   {Reason: "liveArtifact answers a deleted document as artifactDeletedError, the write's own refusal, and any read error as it stands; the write runs this same read", Code: "b521f9a65974cbec"},
	{Function: "api.heldUnlessNotFound", Form: "errors.As(err, &refusal) && refusal.code.Status() == http.StatusNotFound", Ordinal: 1}: {Reason: "a read's 404 is a row no one " +
		"holds, which readStepTargets answers at-call TARGET_NOT_READABLE, as the call answers a target it cannot find", Code: "2425d33f3255b4b7"},
	{Function: "api.parseSourceRepo", Form: "err != nil", Ordinal: 1}:                                                                 {Reason: "the repository's parse error is answered as the write's own 400 SOURCE_INPUT for the same text", Code: "df9334602c0e44ec"},
	{Function: "api.parseIssueRepo", Form: "err != nil", Ordinal: 2}:                                                                  {Reason: "the repository's parse error is answered as the field's own 400 with its code, for the same text", Code: "2fb122a518d2e9de"},
	{Function: "api.server.refuseUploadBeforeItsObject", Form: "api.lookupArtifactByNameOrSlug", Ordinal: 1}:                          {Reason: "a name no document holds is the upload's create path, which the function goes on to judge (newArtifactNameRefusal and after); any other error is returned (case !errors.Is(err, pgx.ErrNoRows))", Code: "5a7c5fd96f287d8c"},
	{Function: "api.server.refuseUploadBeforeItsObject", Form: "api.server.nextArtifactSlug", Ordinal: 1}:                             {Reason: "its error is returned (if err != nil); err is the local lookupArtifactByNameOrSlug's call binds, whose site is named", Code: "5a7c5fd96f287d8c"},
	{Function: "api.server.uploadDestinationOf", Form: "api.server.findArtifactByNameOrSlug", Ordinal: 1}:                             {Reason: "a name no document holds is the upload's create path, which the function goes on to judge (newArtifactNameRefusal and after); any other error is returned (case err != nil)", Code: "f588ba92e3f989cd"},
	{Function: "api.server.stepTargetsReadable", Form: "err == nil && read != targetsRead", Ordinal: 1}:                               {Reason: "a read that reaches not every target answers errStepTargetUnreadable, which judgeStep answers at-call TARGET_NOT_READABLE; the read's error is returned after it", Code: "03b0ec9da6e8eb7a"},
	{Function: "api.server.judgeAskSetterAtCall", Form: "api.askStateRefusal", Ordinal: 1}:                                            {Reason: "a resolved ask's refusal is answered at-call ASK_RESOLVED naming askStateRefusal; any other refusal is returned", Code: "303e539466287092"},
	{Function: "api.server.judgeAskFollower", Form: "api.sessionActorOf", Ordinal: 1}:                                                 {Reason: "a caller with the person scope uses stepActingPerson and actSessionOf only when sessionActorOf fails or names another follower session (askFollowerActsAsPerson); otherwise followerRefusal returns the session error unchanged", Code: "005f69444bc97608"},
	{Function: "api.server.judgeMessageReply", Form: "api.server.planReplyBlock", Ordinal: 1}:                                         {Reason: "its error is handed to deferredRefusal, which splits it into the reply's refusal, held in planned and returned only where the reply would be posted after the message's other rules, and any other failure, returned at once", Code: "91681ffce812df6f"},
	{Function: "api.server.judgeMessageReply", Form: "api.deferredRefusal", Ordinal: 1}:                                               {Reason: "planned is the reply block's refusal, returned only where the reply would be posted after the message's other rules; a failure is returned at once, and a follow-up or error report does not post this planned reply", Code: "91681ffce812df6f"},
	{Function: "api.server.judgeResultRetraction", Form: "err != nil && setter", Ordinal: 1}:                                          {Reason: "where the caller set the standing retraction and sends no reason, the refusal is answered at-call 409 RESULT_RETRACTED naming resultRetractionRefusal; any other error is returned", Code: "f4f56f8cc511a556"},
	{Function: "api.server.judgeUpload", Form: "api.blankUploadRefusal", Ordinal: 1}:                                                  {Reason: "a blank upload's refusal is answered at-call where the call sends no content (blankUploadAtCall) and returned where it sends a blank one; content that is not blank makes no blank upload", Code: "67626bb9ec40a1b2"},
	{Function: "api.server.resolveStepPrefixes", Form: "api.server.resolveShortIDs", Ordinal: 1}:                                      {Reason: "missing is the 404 of a prefix with no candidate visible to caller.viewer, answered as readable false, which judgeIDPrefixes answers in layerJudgement.unreadable; the resolution's error is returned", Code: "755103d5758bd272"},
	{Function: "api.server.readIssueCreate", Form: "api.resolveIssueRef", Ordinal: 1}:                                                 {Reason: "an external link no issue holds is a new import, which the function goes on to judge; any other error is returned (if !errors.Is(err, pgx.ErrNoRows))", Code: "c88a36d68e6b3ce5"},
	{Function: "api.server.startCloseCheckRead", Form: "api.server.readCloseCheckInputs", Ordinal: 1}:                                 {Reason: "the inputs read's error is returned unchanged before any input is used; only a successful read is kept in closeCheckRead.inputs", Code: "34acb1fcf41957a4"},
	{Function: "api.server.startCloseCheckRead", Form: "api.server.proposedCloseBasis", Ordinal: 1}:                                   {Reason: "the proposed basis read's error is returned unchanged, except for the parent-depth case in the next entry; readCloseChecks and both judges call this same startCloseCheckRead, so each gets the same error or refusal", Code: "34acb1fcf41957a4"},
	{Function: "api.server.startCloseCheckRead", Form: "api.refuseParentTooDeep", Ordinal: 1}:                                         {Reason: "after the proposed repository read returns refs.ErrIssueRepoTooDeep for a named parent, PARENT_TOO_DEEP is kept in closeCheckRead.refusal and returned with the read; any other parent error is returned unchanged, and nil leaves the original repository error; readCloseChecks and both judges call this same startCloseCheckRead", Code: "34acb1fcf41957a4"},
	{Function: "api.refuseIssueCreateWithoutScope", Form: "api.missingScopeError", Ordinal: 1}:                                        {Reason: "the scope refusal is returned with issue create's own code, ISSUE_CREATE_SCOPE_REQUIRED, set on it first", Code: "4030e39a70d2e1bf"},
	{Function: "api.resolveIssueWaits", Form: "api.issueWaitsInput.code", Ordinal: 1}:                                                 {Reason: "the field's refusal code, which boundedIssueKeys gives the refusal of a list past its bound", Code: "742038f885eed301"},
	{Function: "api.issueWaitsInput.notFound", Form: "api.issueWaitsInput.code", Ordinal: 1}:                                          {Reason: "the field's refusal code, which the function's own refusal takes (errorf)", Code: "37c4f8178124d049"},
	{Function: "api.issueWaitsInput.selfRefused", Form: "api.issueWaitsInput.code", Ordinal: 1}:                                       {Reason: "the field's refusal code, which the function's own refusal takes (errorf)", Code: "0e6535e07de5eda1"},
	{Function: "api.issueWaitsInput.selfRefused", Form: "api.issueWaitsInput.code", Ordinal: 2}:                                       {Reason: "the field's refusal code, which the function's own refusal takes (errorf)", Code: "0e6535e07de5eda1"},
	{Function: "api.server.deliveredMessage", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                      {Reason: "only a read that finds no message is answered as the reply's own 404 MESSAGE_NOT_FOUND; any other error is returned", Code: "4d3bd137ae5a1f99"},
	{Function: "api.deliveryAttemptOf", Form: "api.errorf", Ordinal: 1}:                                                               {Reason: "missing is the function's own 404 MESSAGE_NOT_FOUND, answered for an attempt number outside the integer column's range or a read that finds no attempt; any other read error is returned", Code: "205cb209e9e5a6b2"},
	{Function: "api.deliveryAttemptOf", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                            {Reason: "only a read that finds no attempt is answered as the function's own 404 (missing); any other error is returned", Code: "205cb209e9e5a6b2"},
	{Function: "api.validateMessageRouting", Form: "err != nil", Ordinal: 1}:                                                          {Reason: "the target's or the delivery's error is answered as 400 MESSAGE_INPUT with its text", Code: "d4bddc05f9659bfd"},
	{Function: "api.loadMessageReplyParent", Form: "api.errorf", Ordinal: 1}:                                                          {Reason: "invalid is the reply's own 400 MESSAGE_INPUT for an issue's message, answered for a blank or unparseable id and a parent the read does not find", Code: "465f13d11abd9595"},
	{Function: "api.loadMessageReplyParent", Form: "api.errorf", Ordinal: 2}:                                                          {Reason: "invalid is the reply's own 400 MESSAGE_INPUT for a conversation's message, answered for a blank or unparseable id, a missing target and a parent the read does not find", Code: "465f13d11abd9595"},
	{Function: "api.loadMessageReplyParent", Form: "pgx.Row.Scan", Ordinal: 1}:                                                        {Reason: "each branch makes the function's one read; its error is tested after both (if err != nil): a parent not found is answered as invalid, and any other error is returned", Code: "465f13d11abd9595"},
	{Function: "api.loadMessageReplyParent", Form: "pgx.Row.Scan", Ordinal: 2}:                                                        {Reason: "each branch makes the function's one read; its error is tested after both (if err != nil): a parent not found is answered as invalid, and any other error is returned", Code: "465f13d11abd9595"},
	{Function: "api.blockIndexOwed", Form: "api.errorf", Ordinal: 1}:                                                                  {Reason: "the refusal is returned with its Retry-After set on it first", Code: "bccc9bd377ed009d"},
	{Function: "api.findWrittenNode", Form: "api.findEndUnderIssue", Ordinal: 1}:                                                      {Reason: "its error is returned as it stands unless it is a 404 refusal; that 404 is returned again, or answered as the node's own gone refusal (nodeGone) where the read finds the node gone under the issue", Code: "f11b45e0d238e761"},
	{Function: "api.server.loadProject", Form: "pgx.Row.Scan", Ordinal: 1}:                                                            {Reason: "a key no project holds is answered 404 PROJECT_NOT_FOUND; any other error is returned", Code: "90f23ddb9b7cd767"},
	{Function: "api.scanProjectKey", Form: "pgx.Row.Scan", Ordinal: 1}:                                                                {Reason: "a target no row holds, or an id Postgres will not read (unaddressed), resolves to no project, which withinProjectScope refuses to a project-scoped caller; any other error is returned", Code: "2edd606bf42d075d"},
	{Function: "api.namedBlock.setQuote", Form: "pmdoc.Parse", Ordinal: 1}:                                                            {Reason: "its error is wrapped with %w and returned; err is reused by FindPlain's call after it", Code: "22574b0b12ade1fd"},
	{Function: "api.namedBlock.setQuote", Form: "pmdoc.QuoteFinder.FindPlain", Ordinal: 1}:                                            {Reason: "a quote with several matches, or none, is the reply's own 409 TARGET_AMBIGUOUS or 404 TARGET_NOT_FOUND; any other error is wrapped with %w and returned", Code: "22574b0b12ade1fd"},
	{Function: "api.server.judgeDelegatedWrite", Form: "decodeErr != nil", Ordinal: 1}:                                                {Reason: "the body's decode refusal is the layer's input refusal (layerJudgement.inputRefusal), which judgeStep answers at-call INPUT_REFUSED", Code: "390cc6321c31b89e"},
	{Function: "api.specFormJudge.read", Form: "api.specFormMarkdown", Ordinal: 1}:                                                    {Reason: "its error is returned (if err != nil); err is reused by ExtractStoredDocument's call after it", Code: "c2c43a06f5390303"},
	{Function: "api.specFormJudge.read", Form: "specform.ExtractStoredDocument", Ordinal: 1}:                                          {Reason: "a version the parser refuses, or whose declared schema version this build does not read (specform.UnreadableError), is kept as its document's unreadable finding, which the judgment refuses; any other error is returned", Code: "c2c43a06f5390303"},
	{Function: "api.SpecForm.approvedSpecTexts", Form: "specform.ExtractStoredDocument", Ordinal: 1}:                                  {Reason: "a version the parser refuses, or whose declared schema version this build does not read (specform.UnreadableError), is kept in approved.unread, which the list answers (Unread); any other error is returned", Code: "338f2a585370258e"},
	{Function: "api.definitionJoins", Form: "specform.ExtractStoredDocument", Ordinal: 1}:                                             {Reason: "a version the parser refuses, or whose declared schema version this build does not read (specform.UnreadableError), is kept in unread as an unread approved version; any other error is wrapped with %w and returned", Code: "e771c09b833b45e2"},
	{Function: "docs.openApprovalAskAmong", Form: "docs.ScanAsk", Ordinal: 1}:                                                         {Reason: "no open approval ask is answered nil; any other error is wrapped with %w and returned", Code: "1cd33314e72ca893"},
	{Function: "docs.newestReview", Form: "err == nil", Ordinal: 1}:                                                                   {Reason: "a review the read finds is answered, none is answered nil (no review), and any other error is wrapped with %w and returned", Code: "4024fc2bff0f8c23"},
	{Function: "itemblocks.ReadCarried", Form: "err != nil", Ordinal: 1}:                                                              {Reason: "an offset the body cannot give is the edit's own CarriedError, naming the span's field, with the error's text", Code: "c7e186c74d6bd613"},
	{Function: "itemblocks.split", Form: "pmdoc.ParseWithSourceStarts", Ordinal: 1}:                                                   {Reason: "a body the parser cannot read is split at blank lines instead (byBlankLines), so the split answers no error", Code: "65c83a0a10b18e83"},
	{Function: "refs.scanItemState", Form: "pgx.Row.Scan", Ordinal: 1}:                                                                {Reason: "each branch makes the function's one read; its error is tested after both: no row is an item with no state yet, and any other error is wrapped with %w and returned", Code: "87137a1c8e98dd64"},
	{Function: "refs.scanItemState", Form: "pgx.Row.Scan", Ordinal: 2}:                                                                {Reason: "each branch makes the function's one read; its error is tested after both: no row is an item with no state yet, and any other error is wrapped with %w and returned", Code: "87137a1c8e98dd64"},
	{Function: "refs.ParseItemBlockNode", Form: "err != nil", Ordinal: 1}:                                                             {Reason: "a kind with no tables is no item kind, so the id names no item block (false)", Code: "7a1167ab493292c0"},
	{Function: "refs.issueOfSQL", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                           {Reason: "item is one of itemKinds, each of which tables knows, so it answers no error", Code: "1a9de572f3e39087"},
	{Function: "refs.pinnedParentSQL", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                      {Reason: "item is one of itemKinds, each of which tables knows, so it answers no error", Code: "80e3ead51f62a5c7"},
	{Function: "refs.revisedItemKinds", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                     {Reason: "item is one of itemKinds, each of which tables knows, so it answers no error", Code: "57b95de8e2b0e4c7"},
	{Function: "refs.Reader.Mentions", Form: "mentions.Mentions", Ordinal: 1}:                                                         {Reason: "r answers every failure as nothing resolved, so Mentions answers none; where one comes, the text is indexed as the grammar alone reads it (text.ExtractAt)", Code: "35cbd8c8545cec04"},
	{Function: "store.endRead", Form: "pgx.Tx.Rollback", Ordinal: 1}:                                                                  {Reason: "the rollback ends a read-only transaction: a rollback that fails closes its connection (pgx), and what the statement read stands", Code: "a823d22409a189b5"},
	{Function: "store.cutBatchResults.Close", Form: "store.cutBatchResults.Exec", Ordinal: 1}:                                         {Reason: "as pgx's own BatchResults.Close does, a statement queued with no callback is run and its result dropped", Code: "bd6f9003da11bae3"},
	{Function: "store.Pool.queryAtCut", Form: "asof.Bind", Ordinal: 1}:                                                                {Reason: "Bind's refusal is returned before the transaction begins; err is reused by BeginTx's call after it", Code: "a30d6559a9f63bd7"},
	{Function: "store.batchRow.Scan", Form: "err != nil", Ordinal: 2}:                                                                 {Reason: "Queued.failed wraps the scan's error with %w under the statement's name, or answers it as it stands", Code: "540fd974dfc331fc"},
	{Function: "store.trackedRows.Scan", Form: "pgx.Rows.Scan", Ordinal: 1}:                                                           {Reason: "the scan's error is returned as it stands, after the rows' hold on the pool is released", Code: "1cad441b5f09b0f6"},
	{Function: "api.server.approveOnlyAskAnswerRefusal", Form: "errors.Is(err, pgx.ErrNoRows) && route.Version == apiV2", Ordinal: 1}: {Reason: "after readSightRow admits the ask, an askKind read that finds no row is the /api/v2 route's own 404 (askNotFoundV2); on /api/v1 that error is returned, and any other read error is returned", Code: "aad4f073e39afb0c"},
	{Function: "api.server.closedOwnerRefusal", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                    {Reason: "an issue no row holds is answered readable false, as an issue of a project the caller does not read is, which the caller answers as a target it cannot read; any other error is returned", Code: "89a71cae4104722b"},
	{Function: "api.server.delegatedCommentRefusal", Form: "api.server.readAnchorArtifact", Ordinal: 1}:                               {Reason: "an anchor that does not resolve (unaddressed, or 400 INVALID_ANCHOR) is the delegation's own refusal (delegationRefusal); any other error is returned (if err != nil)", Code: "887911bd82834b66"},
	{Function: "api.server.delegatedReplyRefusal", Form: "unaddressed(err)", Ordinal: 1}:                                              {Reason: "a message no row holds, or an id Postgres will not read, is the delegation's own refusal (delegationRefusal); any other error is returned", Code: "4eef82960534cdaa"},
	{Function: "api.server.delegatedReplyRefusal", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                 {Reason: "a delivery no row holds is the delegation's own refusal (delegationRefusal); any other error is returned", Code: "4eef82960534cdaa"},
	{Function: "api.server.wholeID", Form: "err == nil", Ordinal: 1}:                                                                  {Reason: "a candidate the prefix names answers its id; the other clauses answer a prefix no candidate carries and return any other error", Code: "84d8a2a26ecacbac"},
	{Function: "api.server.documentOfPath", Form: "bySlug", Ordinal: 1}:                                                               {Reason: "a slug no document of target holds (ARTIFACT_NOT_FOUND) goes on to the filename match (resolveDocumentReferenceMatch), which answers its own refusals; any other answer of the read, the document or an error, is returned as it stands", Code: "5025994c5239fbdf"},
	{Function: "api.server.wholeID", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                               {Reason: "a prefix no candidate carries answers \"\", which its caller answers as the item not found; any other error is returned after the switch", Code: "84d8a2a26ecacbac"},
	{Function: "api.server.approveOnlyAskAnswerRefusal", Form: "err == nil", Ordinal: 1}:                                              {Reason: "after readSightRow admits the ask and askKind succeeds, its kind decides approveOnlyAnswerRefusal; any other error is returned after the switch", Code: "aad4f073e39afb0c"},
	{Function: "api.server.resolveShortIDs", Form: "api.server.resolvePathValue", Ordinal: 1}:                                         {Reason: "missing, the route's 404 of an item prefix with no visible candidate, and the resolution's error are both returned (if err != nil || missing != nil); a block prefix is read only within documentRefKey's visible document", Code: "321e539f45e5fbac"},
	{Function: "api.askKind", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                      {Reason: "no ask by that id returns pgx.ErrNoRows as it stands, which approveOnlyAskAnswerRefusal answers as the /api/v2 route's 404; any other error is wrapped with %w and returned", Code: "393565a0d48e030c"},
	{Function: "api.server.loadDocumentReferences", Form: "api.queryer.Query", Ordinal: 1}:                                            {Reason: "each branch makes the function's one query; its error is tested after both (if err != nil) and returned", Code: "3250470d23e0eb40"},
	{Function: "api.server.loadDocumentReferences", Form: "api.queryer.Query", Ordinal: 2}:                                            {Reason: "each branch makes the function's one query; its error is tested after both (if err != nil) and returned", Code: "3250470d23e0eb40"},
	{Function: "api.queueAskDetails", Form: "api.queueAskCountsAndParts", Ordinal: 1}:                                                 {Reason: "the count's refusal is held in countsErr and answered first by the apply the function returns, once the batch is closed", Code: "3c78a2c37154a671"},
	{Function: "api.documentRefKey", Form: "pgx.Row.Scan", Ordinal: 1}:                                                                {Reason: "a missing document, or one access.DocumentClause excludes for reads, answers \"\", so no block prefix is resolved within it; an invalid uuid also names none, and any other read error is wrapped with %w and returned", Code: "e1a3384633f4b947"},
	{Function: "api.issueRefKeys", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                 {Reason: "an issue key no issue holds answers no keys, as a reference that names none does; any other error is returned", Code: "8e4e08514d5e00cb"},
	{Function: "api.findWrittenNode", Form: "errors.Is(readErr, pgx.ErrNoRows)", Ordinal: 1}:                                          {Reason: "a node the gone read does not find under the issue answers err, FindNodeUnderIssue's own 404, again", Code: "f11b45e0d238e761"},
	{Function: "api.resultIsRetracted", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                            {Reason: "no retraction row answers false, a result not retracted; any other error is wrapped with %w and returned", Code: "27502a5fcf106caf"},
	{Function: "api.specFormMarkdown", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                             {Reason: "a version no row holds is the function's own 404 VERSION_NOT_FOUND; any other error is wrapped with %w and returned", Code: "8e4129fe0099ef6d"},
	{Function: "boardrank.neighbour", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                              {Reason: "a neighbour no issue holds, or one the writer may not see, is ErrMissingNeighbour, which refuseBoardRank answers as the move's RANK_INPUT; any other error is returned", Code: "e82ace95e58dc4b9"},
	{Function: "boardrank.adjacent", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                               {Reason: "no issue next to from answers nil, an end of the order; any other error is wrapped with %w and returned", Code: "aedac31d1e6c0751"},
	{Function: "docs.newestReview", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                {Reason: "no review the query selects answers nil; any other error is wrapped with %w and returned", Code: "4024fc2bff0f8c23"},
	{Function: "itemblocks.Check", Form: "pmdoc.Parse", Ordinal: 1}:                                                                   {Reason: "a body the parser refuses is read for the decision card without a tree (decisionCard with a nil document), as the browser reader draws the card whether the server could parse the body or not", Code: "037f733220067e38"},
	{Function: "pmdoc.FindDecisionCard", Form: "err != nil", Ordinal: 1}:                                                              {Reason: "the read's one error is a panic in it, this package's bug and no shape of the body, so the body keeps the verdict its own parse gave it: no card", Code: "64ce2726b744085f"},
	{Function: "pmdoc.renderedMarkdownQuote", Form: "err != nil", Ordinal: 1}:                                                         {Reason: "a quote that does not parse as markdown, or makes more elements than a write may, reads as no markdown (false)", Code: "e68dbe48310c1efe"},
	{Function: "pmdoc.QuoteFinder.choose", Form: "pmdoc.quoteNotFound", Ordinal: 2}:                                                   {Reason: "the miss is returned with the count of matches set on it first", Code: "6d720c8557e37fb5"},
	{Function: "pmdoc.QuoteFinder.prepare", Form: "pmdoc.Node.Validate", Ordinal: 1}:                                                  {Reason: "the validation's error is kept in f.err, which prepare returns on this call and on every later one", Code: "9bf6c7a0cfcaa230"},
	{Function: "pmdoc.validateTypedBlock", Form: "err != nil", Ordinal: 3}:                                                            {Reason: "the attribute's error is wrapped with ErrSchema and returned (fmt.Errorf with a %w for each)", Code: "3703017c80b7a18f"},
	{Function: "pmdoc.parseMarkdown", Form: "pmdoc.parseMarkdownSource", Ordinal: 2}:                                                  {Reason: "a parse that succeeds is answered; where the legacy read refuses the source too, the function returns this first parse's error (return nil, err)", Code: "9ce399aadd415cb2"},
	{Function: "pmdoc.parseMarkdown", Form: "pmdoc.parseMarkdownSource", Ordinal: 3}:                                                  {Reason: "the legacy read is a second try: its success is answered, and its error gives way to the first parse's, which the function returns", Code: "9ce399aadd415cb2"},
	{Function: "pmdoc.parseMarkdownSource", Form: "pmdoc.markdownReader.parse", Ordinal: 1}:                                           {Reason: "a nesting error is returned with its line moved to the source's; any other error is returned (if err != nil); err is reused by convert's call after it", Code: "5b8cdff34c92c402"},
	{Function: "pmdoc.parseMarkdownSource", Form: "pmdoc.convert", Ordinal: 1}:                                                        {Reason: "its error is returned (if err != nil); err is the named result the deferred literal sets where the parse panics", Code: "5b8cdff34c92c402"},
	{Function: "pmdoc.newLineMachine", Form: "ast.Walk", Ordinal: 1}:                                                                  {Reason: "every return of the function the walk is given answers a nil error, so ast.Walk answers none", Code: "903381b6daf1ff2c"},
	{Function: "refs.OwedBlockNode", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                               {Reason: "a document whose block index is not owed answers owed false, with nothing else; any other error is wrapped with %w and returned", Code: "43f0dc4b4a8795b7"},
	{Function: "refs.blockPrefixCandidates", Form: "store.Queryer.Query", Ordinal: 1}:                                                 {Reason: "the pinned-version branch queries only blocks visible to who in a document of the viewer's projects; either branch's query error is tested after both, wrapped with %w and returned", Code: "092ca79879ed26e3"},
	{Function: "refs.blockPrefixCandidates", Form: "store.Queryer.Query", Ordinal: 2}:                                                 {Reason: "the current-version branch queries only blocks visible to who in a document of the viewer's projects; either branch's query error is tested after both, wrapped with %w and returned", Code: "092ca79879ed26e3"},
	{Function: "refs.Reader.Issues", Form: "refs.resolveIssueTargets", Ordinal: 1}:                                                    {Reason: "a read that fails is logged and the text indexed as it is written (Reader.failed); a query that fails inside the write's own transaction aborts it, so the write fails at its next statement (the Reader's doc)", Code: "be1e7cd046d4e870"},
	{Function: "refs.Reader.Questions", Form: "refs.Reader.scope", Ordinal: 1}:                                                        {Reason: "a read that fails is logged and the text indexed as it is written (Reader.failed); a query that fails inside the write's own transaction aborts it, so the write fails at its next statement (the Reader's doc)", Code: "4982ecf1ac583e7d"},
	{Function: "refs.Reader.Questions", Form: "refs.questionMap", Ordinal: 1}:                                                         {Reason: "a read that fails is logged and the text indexed as it is written (Reader.failed); a query that fails inside the write's own transaction aborts it, so the write fails at its next statement (the Reader's doc)", Code: "4982ecf1ac583e7d"},
	{Function: "refs.Reader.Items", Form: "refs.Reader.resolveItem", Ordinal: 1}:                                                      {Reason: "a read that fails is logged and the text indexed as it is written (Reader.failed); a query that fails inside the write's own transaction aborts it, so the write fails at its next statement (the Reader's doc)", Code: "0302fc1292b8ecb2"},
	{Function: "store.cutBatchResults.Exec", Form: "store.cutBatchResults.statement", Ordinal: 1}:                                     {Reason: "its error is returned (if err != nil); err is reused by the statement's Exec after it", Code: "53097c5a59765894"},
	{Function: "pmdoc.parseTypedDirectiveOpenAt", Form: "err != nil", Ordinal: 1}:                                                     {Reason: "an opening line whose attributes do not parse is no typed directive opener (false)", Code: "c4183e69256a6e5f"},
	{Function: "pmdoc.nestingRefusal", Form: "pmdoc.inlineNesting", Ordinal: 1}:                                                       {Reason: "found says whether inlineNesting's refusal holds: it is returned where one does, and the function answers none otherwise", Code: "ee77cd0809c3825c"},
	{Function: "pmdoc.unescapeTablePipes", Form: "ast.Walk", Ordinal: 1}:                                                              {Reason: "every return of the function the walk is given answers a nil error, so ast.Walk answers none", Code: "9de3a860a930ba2a"},
	{Function: "the function literal #1 in pmdoc.unescapeTablePipes", Form: "ast.Walk", Ordinal: 1}:                                   {Reason: "every return of the function the walk is given answers a nil error, so ast.Walk answers none", Code: "2e424dd5d09bd016"},
	{Function: "refs.scopeOf", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                     {Reason: "a source the read finds no row of has no scope (the zero ScopeMeta); any other error is wrapped with %w and returned", Code: "bb9f289b9cd76148"},
	{Function: "refs.commentScope", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                {Reason: "a source the read finds no row of has no scope (the zero ScopeMeta); any other error is wrapped with %w and returned", Code: "ab488311f70e3957"},
	{Function: "refs.PendingDocument.Scope", Form: "refs.pendingScope", Ordinal: 1}:                                                   {Reason: "the read's document and error are kept in d and answered on this call and on every later one (the method's doc)", Code: "e6b8fafefdaa7145"},
	{Function: "pmdoc.inlineNesting", Form: "ast.Walk", Ordinal: 1}:                                                                   {Reason: "every return of the function the walk is given answers a nil error; the nesting refusal it finds is kept in refusal, which the function returns with found", Code: "4583dd67ee8a8783"},
	{Function: "refs.backlinkCountSQL", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                     {Reason: "item is one of itemKinds (slices.Contains tests it first), each of which tables knows, so it answers no error", Code: "8469486da92a28de"},
	{Function: "refs.heldByABlock", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                         {Reason: "item ranges over itemKinds, each of which tables knows, so it answers no error", Code: "6a6765b5498f55d6"},
	{Function: "refs.heldIssueMentionsArm", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                 {Reason: "item ranges over itemKinds, each of which tables knows, so it answers no error", Code: "640232f74c865355"},
	{Function: "refs.itemBlockLinks", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                       {Reason: "each caller passes a kind of itemKinds (ItemAsk, one ranged over itemKinds, or itemRead's, which it checks against them), each of which tables knows, so it answers no error", Code: "d88f63b121bfafa7"},
	{Function: "refs.scopeRow", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                    {Reason: "a source the read finds no row of has no scope (\"\"); any other error is wrapped with %w and returned", Code: "cc4d1596e9c8973e"},
	{Function: "pmdoc.parseTypedAttributeValue", Form: "err != nil", Ordinal: 5}:                                                      {Reason: "the pointer value's parse error is wrapped with ErrBlockPointer and returned (fmt.Errorf with a %w for each)", Code: "f1af1aff37c1e523"},
	{Function: "pmdoc.parseTypedAttributeValue", Form: "err != nil", Ordinal: 6}:                                                      {Reason: "the parent count's refusal is wrapped with ErrBlockPointer and returned (fmt.Errorf with a %w for each)", Code: "f1af1aff37c1e523"},
	{Function: "api.server.lensBodyTargetsHeld", Form: "api.findWrittenNode", Ordinal: 1}:                                             {Reason: "its error is handed to bodyNodeHeld, which answers a 404 refusal as a node the step does not read (held false), any other refusal as one it reads, which the judge answers elsewhere (the function's doc), and any other error as the read's failure, which the function returns", Code: "e4b7284b9ff9b818"},
	{Function: "api.server.lensBodyTargetsHeld", Form: "api.findEndUnderIssue", Ordinal: 1}:                                           {Reason: "its error is handed to bodyNodeHeld, which answers a 404 refusal as a node the step does not read (held false), any other refusal as one it reads, which the judge answers elsewhere (the function's doc), and any other error as the read's failure, which the function returns", Code: "e4b7284b9ff9b818"},
	{Function: "api.SpecForm.refuseSpecForm", Form: "api.SpecForm.specFormUnder", Ordinal: 1}:                                         {Reason: "its result and error are handed to refusedSpecForm with the same context and queryer; that helper returns an existing error unchanged, otherwise returns the audience-filtered form refusal or the filtering read's error, and returns the result with no error when no refusal exists", Code: "952a25d12b977d15"},
	{Function: "api.refusedSpecForm", Form: "api.specFormResult.refusal", Ordinal: 1}:                                                 {Reason: "a form refusal is passed to heldTo and heldFrom, which return its audience-filtered copy without changing why the form refuses; a filtering read's error is returned unchanged instead, and the filtered refusal is returned where the reads succeed", Code: "3d79fbb827d70913"},
	{Function: "store.cutBatchResults.Close", Form: "fn", Ordinal: 1}:                                                                 {Reason: "a callback's error is kept in b.err, which ends the loop and which Close returns", Code: "bd6f9003da11bae3"},
	{Function: "the function literal #1 in api.queueStatusChangeStep", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:             {Reason: "no row is a key another request took over, the function's own errRequestKeyTakenOver; any other error is returned", Code: "58b20f7355b446ad"},
	{Function: "the function literal #1 in docs.Service.sendEditNotice", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:           {Reason: "no row is a notice the claim no longer holds, errEditNoticeUnclaimed, the function's own answer that nothing is sent; any other error is wrapped with %w and returned", Code: "70aecb05932e355b"},
	{Function: "the function literal #5 in graphstore.queueNodes", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                 {Reason: "no row is a node no other project holds, so nothing is refused; a row is the write's own ErrProjectMoved, and any other error is returned", Code: "8a07f7814a8957af"},
	{Function: "the function literal #1 in refs.BlockIndexing.queueStand", Form: "pgx.Row.Scan", Ordinal: 1}:                          {Reason: "any error but no row is returned; no row is the revision fence's refusal, which the callback answers as its own error", Code: "d69ab3fdc41e0b73"},
	{Function: "the function literal #1 in store.Queued.Exec", Form: "err != nil", Ordinal: 1}:                                        {Reason: "Queued.failed wraps the statement's error with %w under its name, or answers it as it stands", Code: "c09315e95f8fa684"},
	{Function: "the function literal #1 in store.Queued.Query", Form: "err != nil", Ordinal: 1}:                                       {Reason: "Queued.failed wraps the statement's error with %w under its name, or answers it as it stands", Code: "458ffb8af3576bac"},
	{Function: "api.server.resolveCheckRows", Form: "api.approvedCheckResolution", Ordinal: 1}: {Reason: "the judge calls resolveCheckRows itself, the function the " +
		"write's resolveCheck calls, on the same issue, caller project and check name; it drops an unreadable approved snapshot (unreadableCheckVersion) only " +
		"of a match no reference names (artifactFilter empty) whose check the live index does not hold (version 0), as the write does, since such a snapshot " +
		"is no evidence of a second match, and returns every other error of the read as it is", Code: "ded5a0e274c732c8"},
	{Function: "api.blockTextContent", Form: "err != nil || len(tree.Children) != 1 || !pmdoc.IsTypedBlock(tree.Children[0].Type)", Ordinal: 1}: {Reason: "blockTextContent " +
		"has no error result: where ParseRendering refuses the text, or the text is not one typed block, it answers the whole text as it is, so the " +
		"refusal never leaves it, for the write and the judge alike", Code: "3d56d8eeeee38cad"},
	{Function: "docs.ReadStoredVersion", Form: "errors.Is(err, pmdoc.ErrUnknownElement)", Ordinal: 1}: {Reason: "a stored text that declares a schema " +
		"version above this build's (versions.Stored.Admit, pmdoc.AdmitDeclared) or holds an element this build does not know answers DOC_NEWER_CONTENT " +
		"through newerContent, which wraps the parse's error; any other error it returns as it is, so the write and the judge, which reach it through the same " +
		"reads, answer the same", Code: "7e5db08fc59f5c4b"},
	{Function: "api.checkWordsMemo.recordedCheckText", Form: "api.storedCheckVersionTree", Ordinal: 1}: {Reason: "the judge and write reach the same " +
		"fallback for a result's recorded text: an unreadableCheckVersion supplies no tree and no recovered evidence; any other read error is returned " +
		"unchanged, and a tree that renders supplies text only where its digest equals the recorded digest", Code: "bd5c5bea154450d2"},
	{Function: "api.checkWordsMemo.recordedCheckText", Form: "pmdoc.RenderWithBlockOffsets", Ordinal: 1}: {Reason: "a render that fails supplies no recovered " +
		"check text; the judge and write both keep no evidence from it, and accept recovered text only where its digest equals the recorded digest", Code: "bd5c5bea154450d2"},
	{Function: "api.server.resolveResultCheckForStep", Form: "api.server.resolveCheckRows", Ordinal: 2}: {Reason: "for a listed project the caller cannot " +
		"read, the caller-view error is mapped by handlerRefusalOf; a 5xx result is returned unchanged, while a client or document refusal is " +
		"kept for comparison with the write-view resolution", Code: "f922b84c4ba98f67"},
	{Function: "api.server.resolveResultCheckForStep", Form: "api.server.resolveCheckRows", Ordinal: 3}: {Reason: "for a listed project the caller cannot " +
		"read, a write-view resolution is returned only where the caller-view resolution names the same check; a 5xx write-view error propagates, " +
		"identical mapped refusals return the caller-view error, and every other mismatch answers errStepTargetUnreadable", Code: "f922b84c4ba98f67"},
}

var carryResults = map[SiteKey]ResultCarry{
	{Function: "api.server.startCloseCheckRead", Form: "api.pooledOwnerRead", Ordinal: 1}: {Reason: "ownerRead is a func whose error is the issue row's read; " +
		"issueStatus calls it and returns that error, which startCloseCheckRead returns (if err != nil)", Code: "34acb1fcf41957a4"},
	{Function: "api.server.closedOwnerRefusal", Form: "api.pooledOwnerRead", Ordinal: 1}:                  {Reason: "ownerRead is a func whose error is the owner row's read; ownerStatus calls it and answers that error through refuseMissingArtifact, a carry helper", Code: "89a71cae4104722b"},
	{Function: "api.server.correctedComment", Form: "api.pooledOwnerRead", Ordinal: 1}:                    {Reason: "ownerRead is a func whose error is the owner row's read; ownerStatus calls it and answers that error through refuseMissingArtifact, a carry helper", Code: "cf660a55fac776cb"},
	{Function: "api.server.judgeCommentState", Form: "api.pooledOwnerRead", Ordinal: 1}:                   {Reason: "ownerRead is a func whose error is the owner row's read; ownerStatus calls it and answers that error through refuseMissingArtifact, a carry helper", Code: "a938d34add9213c8"},
	{Function: "api.server.judgeDocumentRemoval", Form: "api.pooledOwnerRead", Ordinal: 1}:                {Reason: "ownerRead is a func whose error is the owner row's read; ownerStatus calls it and answers that error through refuseMissingArtifact, a carry helper", Code: "6e199200351bf282"},
	{Function: "api.openOwnerRefusal", Form: "api.pooledOwnerRead", Ordinal: 1}:                           {Reason: "ownerRead is a func whose error is the owner row's read; ownerStatus calls it and answers that error through refuseMissingArtifact, a carry helper", Code: "5e2803868880a943"},
	{Function: "api.server.projectScopeRefusal", Form: "api.server.resolverOf", Ordinal: 1}:               {Reason: "projectResolver is a func whose error is the read of the row's project; the function calls it and returns its error before any other use of the result", Code: "f4f4b59f834e96c2"},
	{Function: "api.server.projectScopeRefusal", Form: "api.server.secondProjectResolverFor", Ordinal: 1}: {Reason: "projectResolver is a func whose error is the read of the row's project; the function calls it and returns its error before any other use of the result", Code: "f4f4b59f834e96c2"},
	{Function: "api.server.controllerAdmissionFor", Form: "api.server.resolverOf", Ordinal: 1}: {Reason: "the projectResolver is called only after the addressed and " +
		"caller-proof checks; its error is returned before controllerRole is read, and only the project's string is kept in the admission", Code: "35cb6827ac28a7ef"},
	{Function: "api.server.judgeAskCreate", Form: "api.askOwnerProject", Ordinal: 1}: {Reason: "the closure answers the path's owner's project, or \"\" " +
		"where ctx marks the path's target hidden, and graphstore.ScopeOf's read error; the judge hands it to allowedProjectLogin alone, which calls it " +
		"only for a restricted member and returns its error at once, and the judge returns allowedProjectLogin's error", Code: "ac7891d4e094fa94"},
	{Function: "store.Pool.Query", Form: "store.Pool.pgxFor", Ordinal: 1}: {Reason: "the selected pool is used only to call Query; that call's error is returned at once, " +
		"and its rows are returned as they stand or inside trackedRows, whose Scan and Values return their errors", Code: "bf94372cdd8be52e"},
	{Function: "store.Pool.QueryRow", Form: "store.Pool.pgxFor", Ordinal: 1}: {Reason: "the selected pool is used only to call QueryRow, whose row is returned as it " +
		"stands and answers the read's error through Scan", Code: "9ee6db83bf0751f0"},
	{Function: "store.Pool.SendBatch", Form: "store.Pool.pgxFor", Ordinal: 1}: {Reason: "the selected pool is used only to call SendBatch, whose batch results " +
		"are returned as they stand and answer each queued statement's error through their reads and Close", Code: "69e012ebdcd01bed"},
	{Function: "refs.planAskParts", Form: "refs.askPartsSource", Ordinal: 1}:     {Reason: "the block source is handed to planItemBlocks, whose error the function returns, after the source's own error", Code: "715451e6b429a23c"},
	{Function: "refs.PlanItemIndex", Form: "refs.itemBodySource", Ordinal: 1}:    {Reason: "the block source is handed to planItemBlocks, whose error and plan the function returns as they stand", Code: "72ec592fc0abd56b"},
	{Function: "refs.PlanNewItemIndex", Form: "refs.itemBodySource", Ordinal: 1}: {Reason: "the block source is handed to planItemBlocks, whose error and plan the function returns as they stand", Code: "0fcfe68eca794ff3"},
	{Function: "api.server.judgeIssueStatusChange", Form: "api.server.planStatusChangeOn", Ordinal: 1}: {Reason: "statusChangePlan's conflict is the parent-status " +
		"rule's refusal of the whole plan, which the judge returns (if plan.conflict != nil) after the plan's error and the close checks' at-call " +
		"(closeChecksAtCall), as changeIssueStatusFrom answers it after the close checks (readClosingChecks) and before any step writes", Code: "d21408bfd812cdcf"},
	{Function: "api.server.closeChecksAtCall", Form: "api.server.startCloseCheckRead", Ordinal: 1}: {Reason: "startCloseCheckRead alone " +
		"sets closeCheckRead.refusal to a changed close basis, or to refuseParentTooDeep's PARENT_TOO_DEEP after the proposed repository read returns " +
		"refs.ErrIssueRepoTooDeep for a named parent. The judge returns that refusal after the read's own error, as readClosingChecks returns it " +
		"and writeIssueAttempt answers it through validateIssueParent or confirmCloseCheckRead; " +
		"the read's inputs, and then the approved Verification version they name, decide the at-call", Code: "cfe05ef19637ce87"},

	{Function: "api.server.closeSettlesAtCall", Form: "api.server.startCloseCheckRead", Ordinal: 1}: {Reason: "the judge asks of the read only " +
		"whether a refusal rules settlement out: a changed-basis or parent-depth refusal does, and closeChecksAtCall reads the same issue and " +
		"edit again and returns it. Without one, only the call decides: readCloseChecks can add a check refusal, and issue_patch skips settlement " +
		"when it does. judgeIssueWrite calls closeChecksAtCall after this call. Between them judgeIssueWrite only refuses: its two " +
		"allowed returns are a status change's step that leaves its issue and a reopen already kept, and an update that closes at an " +
		"expected_sequence is neither", Code: "3d780ae72316618c"},

	{Function: "api.server.judgeStep", Form: "layer.judge", Ordinal: 1}: {Reason: "judgeStep tests the layer's error first; then it answers layerJudgement's refusal through " +
		"refused (a carry helper), its inputRefusal at-call INPUT_REFUSED through inputRefused, and its atCall through atCallStep, each in its own case", Code: "626fe5a1daec873f"},
	{Function: "api.unaddressed", Form: "store.ReadSQLState", Ordinal: 1}:                                                     {Reason: "the state's Postgres error is err's own, which the function only tests for SQLSTATE 22P02 (InvalidTextRepresentation); it answers a bool", Code: "08074cc776a786a2"},
	{Function: "store.Pool.sendBatchAtCut", Form: "store.bindBatch", Ordinal: 1}:                                              {Reason: "each bound statement keeps its queued callback (fn), which cutBatchResults runs as the batch is read and answers through its reads and Close; Bind's refusal is the batch's error (errBatchResults)", Code: "90874bce8181afe9"},
	{Function: "store.cutTx.SendBatch", Form: "store.bindBatch", Ordinal: 1}:                                                  {Reason: "each bound statement keeps its queued callback (fn), which cutBatchResults runs as the batch is read and answers through its reads and Close; Bind's refusal is the batch's error (errBatchResults)", Code: "8a96088399e3ea9c"},
	{Function: "api.sendAskDetails", Form: "queue", Ordinal: 1}:                                                               {Reason: "the apply queue answers is called once the batch is sent and closed, and its error returned", Code: "30f3a6beb0fee93b"},
	{Function: "api.queueAskReadDetails", Form: "api.queueAskDetails", Ordinal: 1}:                                            {Reason: "the apply it answers is answered as it stands at a cut, and otherwise called first by the apply this function answers, which returns its error", Code: "64730125ccad0779"},
	{Function: "docs.QueuedVersionMarkdown", Form: "docs.queueFor", Ordinal: 1}:                                               {Reason: "the ledger is read only for a queued version's markdown (PendingVersionMarkdown), which answers a string and whether it holds one; nothing of an error the ledger holds is answered", Code: "fb1b411a67e14bc2"},
	{Function: "store.cutBatchResults.Exec", Form: "store.cutBatchResults.statement", Ordinal: 1}:                             {Reason: "Exec reads the statement's SQL and arguments alone; the statement's callback (fn) is what reads its result, and Close runs it and answers its error (b.err)", Code: "53097c5a59765894"},
	{Function: "docs.queueFor", Form: "docs.ledgerFrom", Ordinal: 1}:                                                          {Reason: "the ledger is answered as it stands, or nil where it queues no write of tx, and QueuedVersionMarkdown, its caller on a judge's walk, reads only a queued version's markdown of it", Code: "332c4949eb55b872"},
	{Function: "pmdoc.defaultAttributes", Form: "pmdoc.writtenDefault", Ordinal: 1}:                                           {Reason: "the value is the attribute's declared default in the schema, stored in the block's values; it holds no error", Code: "6c2894487e44b152"},
	{Function: "pmdoc.parseStoredTypedAttributeValue", Form: "pmdoc.parseTypedAttributeValue", Ordinal: 1}:                    {Reason: "the parsed attribute value is returned as it stands with the parse's error, for typedDirectiveRefusal, which stores the value in the block's values and wraps the error with ErrSchema", Code: "f05f8d0ac6faf999"},
	{Function: "the function literal #1 in events.Broker.QueueAppendWithLogins", Form: "events.withThreadLogins", Ordinal: 1}: {Reason: "the payload with its thread logins set becomes the event's payload; withThreadLogins answers the payload's own type, which holds no error, and its error is returned", Code: "24bf6a8822c7dda0"},
	{Function: "refs.VersionTexts.parse", Form: "singleflight.Group.Do", Ordinal: 1}: {Reason: "Do answers what the function it runs answers, shared by " +
		"every caller of the same key: that function answers the version's block texts, a map[string]string from the cache (get) or parsed " +
		"(versionTextsOf), and a nil error, so result 0 holds no error, and parse asserts it to map[string]string", Code: "b2e705988e3cf7dd"},
	{Function: "pmdoc.renderWithBlockOffsets", Form: "pmdoc.renderDocument", Ordinal: 1}: {Reason: "renderDocument answers its renderer only where its " +
		"error is nil: where the renderer's err is set it answers nil and that error (render.go), and a recovered panic sets the error; the function " +
		"returns that error before it reads the renderer's text and block offsets", Code: "fcb916be95ae4e8a"},
	{Function: "pmdoc.renderDocument", Form: "pmdoc.renderBlocks", Ordinal: 1}: {Reason: "the renderer's err decides the second render and is returned " +
		"(if r.err != nil, return nil, r.err) before the renderer is answered, so result 0 is answered only with no refusal in it", Code: "28181fa0b0b0df56"},
	{Function: "pmdoc.renderDocument", Form: "pmdoc.renderBlocks", Ordinal: 2}: {Reason: "the second render replaces the first only where the first " +
		"holds no err, and its own err is returned (if r.err != nil, return nil, r.err) before the renderer is answered, so result 0 is answered " +
		"only with no refusal in it", Code: "28181fa0b0b0df56"},
	{Function: "api.server.judgeResultRecord", Form: "api.prepareHeadCIRecords", Ordinal: 1}: {Reason: "prepareHeadCIRecords calls no CI reader: it returns " +
		"a bucket with a problem for an invalid repository, a nil reader or no pull requests, and otherwise an empty settled bucket. The judge " +
		"returns refuseLegacyCIAbsence's error for a bucket with a problem before the external-reader at-call; headCIRecords.job preserves that " +
		"problem, and no other part of the prepared bucket is read before the at-call", Code: "30f078099a504409"},
}

var carryRewrites = map[SiteKey]CarryEntry{
	{Function: "pmdoc.parseMarkdownSource", Form: "(func() literal)", Ordinal: 1}: {Reason: "the deferred literal sets the results only where the parse panicked, " +
		"to the zero document and the ErrPanic error panicked returns (pmdoc/panic.go), so it changes no answer a return statement gives", Code: "5b8cdff34c92c402"},
	{Function: "pmdoc.findDecisionCard", Form: "(func() literal)", Ordinal: 1}: {Reason: "the deferred literal sets the results only where the read panicked, to " +
		"the zero card and the ErrPanic error panicked returns (pmdoc/panic.go), so it changes no answer a return statement gives", Code: "f395bfed40cfee77"},
	{Function: "pmdoc.renderDocument", Form: "(func() literal)", Ordinal: 1}: {Reason: "the deferred literal sets the results only where the render " +
		"panicked, to a nil renderer and the ErrPanic error panicked returns (pmdoc/panic.go), which writeHandlerError maps to no code (500), and " +
		"the judge reaches the same render through the same functions, so a panic answers both alike; it changes no answer a return statement " +
		"gives", Code: "28181fa0b0b0df56"},
}

var carryContexts = map[string]CarryEntry{
	"api.withHidden": {Reason: "the value it derives the context with is hiddenNames, the ids and the issue keys a request names that its caller " +
		"does not see: two lists of strings, which hold no error, no code and no at-call", Code: "66c6d2ed5aa3e442"},
	"api.withReadViewer": {Reason: "the value it derives the context with is the *lazyViewer it is handed, which it marks read, so requestViewer " +
		"resolves nothing more for it and answers its viewer and its error as its caller built them: snapshotViewerOf and withHeldViewer build it " +
		"with a viewer and no error, and withRequestViewer, for a caller other than the one the context carries, with errViewerCallerMismatch, an " +
		"errors.New text writeHandlerError maps to none of its codes; so it holds no code, no at-call and no error a writer maps", Code: "cb31de0703fd8fa5"},
}
