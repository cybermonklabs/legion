package capabilitycensus

import "github.com/sjawhar/envoy/internal/lint/internal/report"

var depsReads = map[string]map[string]string{
	"api.Deps.ResolveWriteDestinations": {
		"api.closureBudget.Query":           "5f72903054c4bbce",
		"main.startupState.buildAppContext": "d2cd98e882d4d2f9",
		"outbox.SelectWriteDestinations":    "908931eb02ac4731",
		"outbox.loadCommentRecipients":      "ed4438c1e6862b74",
		"outbox.loadDocumentSessionAuthors": "3186512c62ec765d",
		"outbox.loadEventIntents":           "67cb8f13511088d6",
		"outbox.loadFollowers":              "96a5be1366697352",
		"outbox.loadKeyedSessions":          "c8cb64cfc1c41591",
		"outbox.loadLookups":                "25957b6017b210bf",
		"outbox.loadMentionDeliveries":      "9052418182ca7475",
		"outbox.loadMessageAuthors":         "5a8104764de5cbe2",
		"outbox.loadPrimaryDocumentAuthors": "3ca9ba0eb33f896f",
		"outbox.loadRootCommentAuthors":     "e9fca79933e3446f",
		"outbox.loadThreadLeaves":           "92aa9db1510e0b19",
		"outbox.loadThreadRecipients":       "9f05cbd950f5d496",
		"refs.taggedQueryer.Query":          "bdba6d34b54e5696",
		"store.Pool.Query":                  "bf94372cdd8be52e",
		"store.Pool.queryAtCut":             "a30d6559a9f63bd7",
		"store.cutTx.Query":                 "07acfd26b3b79588",
	},
	"api.Deps.ReferenceReadGate": {
		"access.RecordedViewer":              "64b0d89f84709b81",
		"api.WriteJSON":                      "998558016d113b90",
		"api.closureBudget.QueryRow":         "539ba26d35ed9ad4",
		"api.displayTreeReader.fill":         "556d588b46260757",
		"api.displayTreeReader.storedTrees":  "9697c0556ba28460",
		"api.namedPeopleFilter.names":        "4a6cba88f385df09",
		"api.projectNamedPeople":             "7dad55056562ab5e",
		"api.server.humanWriteRecipients":    "be984e806c061acd",
		"api.server.recordedWriteRecipients": "d0cff589539f8a3c",
		"api.server.visibleLostEdit":         "bd8967e5c113ff10",
		"api.server.writeHandlerError":       "fa805812d9226049",
		"api.server.writeRecipients":         "618112ca8faf22d7",
		"api.shapeBuilt":                     "fd0ed2b19b28d184",
		"api.writeAmbiguousID":               "f23ed7360e4920f1",
		"api.writeAmbiguousTarget":           "713cc4950c370605",
		"api.writeError":                     "bfc51e20bbd07a22",
		"api.writeErrorAt":                   "4b1ecf462e0fcd57",
		"api.writeRecipientWriter.writeJSON": "04952f15f2a5c9df",
		"api.writeVersionedError":            "39ea39fbb0042cda",
		"graphstore.ScopeOf":                 "1fdea350875993aa",
		"refs.taggedQueryer.QueryRow":        "0f12337883cf8f29",
		"routes.router.answerAPIV1Ended":     "d790d64ccd1a9aac",
		"routes.router.gateAPIV1Member":      "ad14bb14a9f36f08",
		"store.Pool.Query":                   "bf94372cdd8be52e",
		"store.Pool.QueryRow":                "9ee6db83bf0751f0",
		"store.Pool.queryAtCut":              "a30d6559a9f63bd7",
		"store.Pool.queryRowAtCut":           "97ef77374ac79820",
		"store.cutTx.Query":                  "07acfd26b3b79588",
		"store.cutTx.QueryRow":               "bacaab4f6bd3414e",
		"texttrees.Table.ReadKeys":           "a4551d4a013e2b48",
	},
}

var censusPackages = map[string]string{
	"ratelimit": report.ModulePath + "/internal/dispatch/githubapp/ratelimit",
	"routing":   report.ModulePath + "/internal/dispatch/platform/routing",
	"store":     report.ModulePath + "/internal/dispatch/store",
}

var depsFields = map[string]string{
	"agentloop.Endpoint.Token": "modelGroup.agentloopModel (cmd/dispatch/writing_settings.go) stores the stand-in token, an " +
		"embed.NewEntraTokenSource's Token or a literal rereading the anthropic group's key file; newDecider (cmd/dispatch/decision.go) " +
		"stores going.FileTokenSource.Token, which rereads the decision token file and errors if it is unreadable or empty. " +
		"agentloop's modelTransport.readToken fails the HTTP attempt on a token error; api.Decider.Reachable returns false on it, " +
		"and Decider.decide maps it to ErrDecisionModelUnreachable",
	"api.Deps.ResolveWriteDestinations": "startupState.buildAppContext (cmd/dispatch/startup_application.go) stores a closure over " +
		"startup.roleHolderDeps(database) that calls outbox.SelectWriteDestinations with the write's event ids; it reads stored events " +
		"and current routing without publishing. writeRecipients retains the returned items and sets answer.Known = false on its error, " +
		"without refusing the write (write_recipients.go)",
	"api.Deps.BeforeDeliveryCommit": "appContextOptions (cmd/dispatch/startup_services.go) stores beforeDeliveryCommit(boot.DeliveryCommit) " +
		"(boot_config_delivery.go): nil unless the test-only DISPATCH_TEST_DELIVERY_COMMIT, which needs DISPATCH_TEST_HOOKS=1 " +
		"(testHookDeliveryCommit), names hold, whose function logs a line, waits for the request's context to end and answers its error, or " +
		"rollback, whose function answers an error. register wraps it as server.beforeDeliveryCommit, which each delivery write calls in its " +
		"transaction before its commit and whose error it returns, so the write rolls back (delivery_intents.go, messages.go, broadcasts.go, " +
		"comment_create.go, comment_actions.go)",
	"api.DepsInput.ResultsGitHubTokenSource": "collectResultsGitHub (cmd/dispatch/github_read.go) stores the source brokertokens.NewRepositoryReader " +
		"answers, or nothing, and appContextOptions (cmd/dispatch/startup_services.go) copies it into routes.AppContextOptions, which " +
		"routes copies into DepsInput; NewDeps hands it to githubapp.NewRepositoryReader, whose client calls it in RepositoryToken. The source " +
		"answers the one comparison repository's installation token, which it asks the secrets broker for anew within 30 seconds of its expiry " +
		"(GitHubRepositoryGrant), and logs its use; it answers any other repository an error wrapping githubapp.ErrRepositoryUnreadable, and the " +
		"broker's or the context's error otherwise. RepositoryToken returns that error, refuses a token that is empty or not live with an error of " +
		"its own, and keeps a live one in the client's memory; repositoryRead wraps the error as delivery.ErrTokenMint, as it wraps an App " +
		"key's failed mint (branch.go)",
	"ciphertoken.Options.Address": "main sets it to auth.ForwardedAddress (cmd/dispatch/startup_auth.go, brokerTokenVerifier), which reads " +
		"the request's address, returns no error and refuses nothing",
	"identity.CookieIdentity.RecordRequest": "requestIdentityFor (cmd/dispatch/signin.go) stores the people store's RecordRequest only for a cookie " +
		"identity with no sign-in code flow (signIn nil, where Membership.Confirm does not run), and only where the store implements it: " +
		"peoplestore.PgPeopleStore.RecordRequest, an update of the signed-in person's people.last_request_at where it is null or more than an " +
		"hour old, on the pool, the caller resolution's own bookkeeping as Record's (Census.Resolution) is on the sign-in path. readSession runs " +
		"it once the session's generation matches, and returns its error, the update's pgx or pgconn error wrapped with %w, so the caller's " +
		"resolution fails for the request itself before any step, and no refusal of a step comes of it",
	"outbox.Deps.Listen": "startupState.startOutbox (cmd/dispatch/startup_outbox.go) stores database.Pool.Listener, which obtains a " +
		"hijacked connection from its separate LISTEN pool; outbox.listen passes it to pglisten.Listener, which logs dial failures and " +
		"redials after backoff without refusing an API write",
	"pglisten.Hub.Dial": "startupState.buildAppContext (cmd/dispatch/startup_application.go) stores a literal calling " +
		"database.Pool.Dedicated with docs.ListenerApplicationPrefix+startup.documentService.ProcessID() for the shared hub's named " +
		"LISTEN connection; pglisten.Listener logs dial failures and redials after backoff without refusing an API write",
	"api.Deps.LiveSocketAge": "neither main nor any other non-test file stores it (server.go:348-352): nil draws the socket's age " +
		"(randomLiveSocketAge, live_socket.go:145-150) and a test returns a fixed one; it answers a duration and no error, which no write " +
		"reads as a refusal",
	"api.Deps.ReferenceReadGate": "main stores nothing: the router stores its gateAPIV1Member as it mounts the API (routes/router.go:470), " +
		"which wraps each single read a read of several records runs (reference_reads.go:49-51) and refuses an /api/v1 member as that " +
		"read sent alone is refused (410 API_V1_ENDED once /api/v1 has ended, server.go:158-164); it wraps GET reads only, so no write " +
		"runs it",
}

var mainHashes = map[string]string{
	"agentloop.Endpoint.Token":               "bd828ca544440a4f",
	"api.Deps.ResolveWriteDestinations":      "2b1210b590c250e2",
	"api.Deps.BeforeDeliveryCommit":          "64fc583fa4003035",
	"api.DepsInput.ResultsGitHubTokenSource": "eb7227693b2cc5bf",
	"ciphertoken.Options.Address":            "cf500e4535981796",
	"identity.CookieIdentity.RecordRequest":  "4fb5c033195b9632",
	"outbox.Deps.Listen":                     "fc64b887017ea875",
	"pglisten.Hub.Dial":                      "2b1210b590c250e2",
	"api.Deps.LiveSocketAge":                 "",
	"api.Deps.ReferenceReadGate":             "",
}

var implementers = map[string][]string{
	"api.ServiceTokenVerifier":        {"oidc.VerifierSet"},
	"events.ownerClosedAtPayload":     nil,
	"events.ownerLastSeqPayload":      nil,
	"events.ownerRankRevisionPayload": nil,
	"graphstore.Attributes":           nil,
	"identity.Refresher":              {"oidc.CodeFlow"},
	"redact.Printable":                nil,
	"refs.Pending":                    nil,
	"events.HorizonConn":              nil,
}

var testSeams = map[string]string{
	"api.deliveryHub.backoff":                      "only test files of internal/dispatch/api set it",
	"api.deliveryHub.observe":                      "only test files of internal/dispatch/api set it",
	"api.eventStreamRelay.afterRead":               "only test files of internal/dispatch/api set it",
	"api.eventStreamRelay.aroundPage":              "only test files of internal/dispatch/api set it",
	"api.eventStreamRelay.aroundRead":              "only test files of internal/dispatch/api set it",
	"api.eventStreamRelay.dial":                    "only test files of internal/dispatch/api set it",
	"api.serverCommentsState.afterDeliveryCommit":  "only test files of internal/dispatch/api set it",
	"api.serverDeliveryState.beforeTreeStore":      "only test files of internal/dispatch/api set it",
	"api.serverLiveState.liveWriterBeforePick":     "only test files of internal/dispatch/api set it",
	"api.serverSearchState.adviceQueryHook":        "only test files of internal/dispatch/api set it",
	"api.serverSearchState.beforeCrossProjectRead": "only test files of internal/dispatch/api set it",
	"api.serverSearchState.beforeDuplicateRead":    "only test files of internal/dispatch/api set it",
	"api.serverSearchState.nearCopyRowID":          "only test files of internal/dispatch/api set it",
	"api.serverWriteState.afterControllerAdmitted": "only test files of internal/dispatch/api set it",
	"api.serverWriteState.afterIssueLoad":          "only test files of internal/dispatch/api set it",
	"api.serverWriteState.repeatFoundInFlight":     "only test files of internal/dispatch/api set it",
	"api.serverWriteState.statusChangeAfterStep":   "only test files of internal/dispatch/api set it",
	"architecture.Importer.afterCalledAt":          "only test files of internal/dispatch/architecture set it",
	"architecture.Importer.afterFailureSuperseded": "only test files of internal/dispatch/architecture set it",
	"architecture.Importer.afterFlightTaken":       "only test files of internal/dispatch/architecture set it",
	"architecture.Importer.afterSourcesLocked":     "only test files of internal/dispatch/architecture set it",
	"architecture.Importer.afterSyncRefusal":       "only test files of internal/dispatch/architecture set it",
	"bus.Client.afterInstall":                      "only test files of internal/bus set it",
	"bus.Client.beforeConfirmedPublish":            "only test files of internal/bus set it",
	"bus.Client.beforeSubjectsKept":                "only test files of internal/bus set it",
	"bus.Client.replyWaitBegins":                   "only test files of internal/bus set it",
	"bus.connLife.checkRead":                       "only test files of internal/bus set it",
	"bus.connLife.reportTaken":                     "only test files of internal/bus set it",
	"bus.connectOpts.afterCoreSendFlush":           "only test files of internal/bus set it",
	"bus.connectOpts.afterPublishTransport":        "only WithAfterPublishTransport sets it, and only tests call that",
	"bus.connectOpts.beforeCoreSendFlush":          "only test files of internal/bus set it",
	"bus.connectOpts.beforeRequestFlush":           "only test files of internal/bus set it",
	"bus.connectOpts.beforeRequestSend":            "only test files of internal/bus set it",
	"bus.connectOpts.beforeRequestWait":            "only test files of internal/bus set it",
	"bus.connectOpts.beforeStoredSend":             "only test files of internal/bus set it",
	"bus.connectOpts.closedHook":                   "only test files of internal/bus set it",
	"bus.connectOpts.connectedVersion":             "only withConnectedVersion sets it, and only internal/bus's tests call that",
	"bus.connectOpts.jetStreamWatchTaken":          "only test files of internal/bus set it",
	"bus.connectOpts.lifeEndGate":                  "only test files of internal/bus set it",
	"bus.connectOpts.reconnectErrClock":            "only WithReconnectErrClock sets it, and only tests call that",
	"bus.connectOpts.reconnectWaitTick":            "only test files of internal/bus set it",
	"bus.connectOpts.redialWait":                   "only WithRedialWait sets it; internal/bus's tests call that, and its one other caller, natscallout, is in no program the server links",
	"bus.connectOpts.signalledRecordRead":          "only test files of internal/bus set it",
	"bus.connectOpts.watchRead":                    "only test files of internal/bus set it",
	"bus.window.afterConnected":                    "only test files of internal/bus set it",
	"bus.window.pinCountRead":                      "only test files of internal/bus set it",
	"cipherclient.Config.After":                    "only tests set it, cipherclient's and internal/cipher/helper's; New reads nil as time.After",
	"cipherclient.SignInAuthority.now":             "only test files of internal/cipherclient set it",
	"ciphertoken.GoogleAccount.metadataToken":      "only test files of internal/ciphertoken set it; GoogleAccount.read reads nil as googleidentity.Token",
	"ciphertoken.Options.Now":                      "only tests set it; main leaves it nil, which New reads as time.Now",
	"ciphertoken.Options.WaitArm":                  "only tests set it; main leaves it nil",
	"docs.PgVersioned.afterAppendCommit":           "only test files of internal/dispatch/docs set it",
	"docs.PgVersioned.afterAppendRelease":          "only test files of internal/dispatch/docs set it",
	"docs.PgVersioned.beforeAppendRollback":        "only test files of internal/dispatch/docs set it",
	"docs.PgVersioned.beforeAppendUnlock":          "only test files of internal/dispatch/docs set it",
	"docs.PgVersioned.beforeFold":                  "only test files of internal/dispatch/docs set it",
	"docs.PgVersioned.storedHistoryHeld":           "only test files of internal/dispatch/docs set it",
	"docs.Service.admissionRendered":               "only test files of internal/dispatch/docs set it",
	"docs.Service.afterAnchorRefresh":              "only test files of internal/dispatch/docs set it",
	"docs.Service.afterCaptureAuthorsTake":         "only test files of internal/dispatch/docs set it",
	"docs.Service.afterCaptureFork":                "only test files of internal/dispatch/docs set it",
	"docs.Service.afterCreditUpdate":               "only test files of internal/dispatch/docs set it",
	"docs.Service.afterForkAuthorsTake":            "only test files of internal/dispatch/docs set it",
	"docs.Service.afterForkRead":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.afterGuardedRefusal":             "only test files of internal/dispatch/docs set it",
	"docs.Service.afterLiveCommit":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.afterLoadDeletesRead":            "only test files of internal/dispatch/docs set it",
	"docs.Service.afterLoadDeletesVerified":        "only test files of internal/dispatch/docs set it",
	"docs.Service.afterMarkMiss":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.afterPublishRefused":             "only test files of internal/dispatch/docs set it",
	"docs.Service.afterReadWarm":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.afterRetireLeft":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.afterRetireReserved":             "only test files of internal/dispatch/docs set it",
	"docs.Service.afterRoomClosePinned":            "only test files of internal/dispatch/docs set it",
	"docs.Service.afterRoomCloseReserved":          "only test files of internal/dispatch/docs set it",
	"docs.Service.afterRoomClosed":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleAuthorsTake":          "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleLock":                 "only AfterSettleLockForTest sets it, and only tests call that",
	"docs.Service.afterSettleRead":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleReconcile":            "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleTreeRead":             "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleVersionRead":          "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleVersionWrite":         "only AfterSettleVersionWriteForTest sets it, and only tests call that",
	"docs.Service.afterSettleWarm":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSocketAdmitted":             "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSocketIssueRead":            "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSocketPreload":              "only test files of internal/dispatch/docs set it",
	"docs.Service.afterStateLookup":                "only test files of internal/dispatch/docs set it",
	"docs.Service.awaitingCloseFrames":             "only test files of internal/dispatch/docs set it",
	"docs.Service.awaitingRetirement":              "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeAwarenessAnswerRecord":     "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeAwarenessResolve":          "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeCaptureMeasure":            "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeCloseBehindHeadLock":       "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeFailedEviction":            "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeFlushMeasure":              "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeObserveUpdate":             "only test files of internal/dispatch/docs set it",
	"docs.Service.beforePublish":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeRefusedAppendClose":        "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeSettleCommit":              "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeSettleStart":               "only BeforeSettleStartForTest sets it, and only tests call that",
	"docs.Service.beforeSettleVersionRender":       "only test files of internal/dispatch/docs set it",
	"docs.Service.betweenCloseSnapshotReads":       "only test files of internal/dispatch/docs set it",
	"docs.Service.bootstrapping":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.checkRendering":                  "only test files of internal/dispatch/docs set it",
	"docs.Service.inServiceTransaction":            "only test files of internal/dispatch/docs set it",
	"docs.Service.pageCheckJudged":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.retireEntered":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.settlementWoke":                  "only test files of internal/dispatch/docs set it",
	"docs.awarenessWindows.beforeRaise":            "only test files of internal/dispatch/docs set it",
	"docs.commitHooks.afterClassDelivered":         "only test files of internal/dispatch/docs set it",
	"docs.commitHooks.afterClassQueued":            "only OnClassQueuedForTest sets it, and only tests call that",
	"docs.commitHooks.afterCommitNote":             "only OnCommitNoteForTest sets it, and only tests call that",
	"docs.commitHooks.afterForkPointPosition":      "only OnForkPointPositionForTest sets it, and only tests call that",
	"docs.commitHooks.beforeReadPointDrain":        "only OnReadPointDrainForTest sets it, and only tests call that",
	"docs.commitHooks.beforeResidentBuildPublish":  "only OnResidentBuildForTest sets it, and only tests call that",
	"docs.commitHooks.beforeStoredTextCounts":      "only test files of internal/dispatch/docs set it",
	"docs.roomCatchUps.afterRead":                  "only test files of internal/dispatch/docs set it",
	"docs.roomCatchUps.decided":                    "only test files of internal/dispatch/docs set it",
	"docs.roomServer.awaitingCloseGate":            "only test files of internal/dispatch/docs set it",
	"docs.roomSync.listening":                      "only test files of internal/dispatch/docs set it",
	"events.Horizon.afterObservationBoundary":      "only test files of internal/dispatch/events set it",
	"events.Horizon.afterObservationParked":        "only test files of internal/dispatch/events set it",
	"modelpace.Config.Now":                         "only tests set it; main leaves it nil, which New reads as time.Now",
	"modelpace.Config.Sleep":                       "only tests set it; main leaves it nil, which New reads as the real clock's Sleep",
	"oidc.Keys.Now":                                "only test files of internal/oidc set it; keysWithArm leaves it nil, which Keys.now reads as time.Now",
	"pglisten.Hub.backoff":                         "only test files of internal/pglisten set it",
	"pglisten.Hub.disconnected":                    "only OnDisconnected sets it, and only tests call that",
	"pmdoc.blockIDGenerator.mint":                  "only SetBlockIDGenerator sets it, and only tests call that",
	"pmdoc.readBackObserver":                       "only test files of internal/dispatch/pmdoc set it",
	"refs.countStatementKey{}":                     "only WithCountStatement stores it, and only tests call that",
	"agentloop.Tool.Run": "no production code builds an agentloop.Tool: only test files and package goingtest, which only tests " +
		"import, store Run",
	"agentloop.CallRequest.OnText": "within the analyzed envoy module only agentloop tests set it; the server's going answerer sets " +
		"Request.OnText, a different field, and daemon's modelcall forwarding is outside this module",
	"agentloop.CallRequest.OnWait": "within the analyzed envoy module only agentloop tests set it; the server's going answerer sets " +
		"Request.OnWait, a different field, and daemon's modelcall forwarding is outside this module",
	"api.gitHubSnippetFiles.joined":                 "only test files of internal/dispatch/api set it",
	"api.gitHubSnippetFiles.lost":                   "only test files of internal/dispatch/api set it",
	"api.questionMapReadHooks.afterScope":           "only test files of internal/dispatch/api set it",
	"api.questionMapReadHooks.beforeCopy":           "only test files of internal/dispatch/api set it",
	"api.questionMapReadHooks.beforeCopySnapshot":   "only test files of internal/dispatch/api set it",
	"api.serverResultsState.ciReadHold":             "only test files of internal/dispatch/api set it",
	"api.serverResultsState.resultsClaimed":         "only test files of internal/dispatch/api set it",
	"api.serverResultsState.resultsClaiming":        "only test files of internal/dispatch/api set it",
	"api.serverResultsState.resultsClock":           "only test files of internal/dispatch/api set it",
	"api.serverResultsState.resultsPrefetched":      "only test files of internal/dispatch/api set it",
	"api.serverResultsState.resultsReadingThrough":  "only test files of internal/dispatch/api set it",
	"api.serverResultsState.resultsStored":          "only test files of internal/dispatch/api set it",
	"api.serverResultsState.storedHeadsReadContext": "only test files of internal/dispatch/api set it",
	"api.serverSearchState.beforeSearchAskStates":   "only test files of internal/dispatch/api set it",
	"api.serverSearchState.betweenPersonPageReads":  "only test files of internal/dispatch/api set it",
	"api.serverSearchState.searchScanned":           "only test files of internal/dispatch/api set it",
	"bus.heldStateReadBegins":                       "only test files of internal/bus set it",
	"delivery.intakeDelivery.afterHandBackAdmitted": "only test files of internal/dispatch/delivery set it",
	"delivery.intakeDelivery.beforeHandBackPublish": "only test files of internal/dispatch/delivery set it",
	"docs.Service.afterBackfillRead":                "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeParkedAppend":               "only test files of internal/dispatch/docs set it",
	"events.Horizon.afterObservationStarted":        "only test files of internal/dispatch/events set it",
	"events.Horizon.beforeOwnRunAwaited":            "only test files of internal/dispatch/events set it",
	"going.AnswererConfig.Loop": "only test files set it: cmd/dispatch/command_bar.go:24 sets Model and Pace, and NewAnswerer runs " +
		"agentloop.Run where Loop is nil (going/answerer.go:102-104)",
	"legion.Intake.callQueued": "only test files of internal/dispatch/legion set it",
}

var batchCallbacks = map[string]string{
	"store.cutStatement.fn": "bindBatch copies it from the queued query of the batch that SendBatch sends under a cut, so cutBatchResults.Close " +
		"runs the callbacks that batch's own queue calls stored (pgx.QueuedQuery.Fn: store.Queued.Exec's and Query's literals, store.QueueExec's) " +
		"and no other batch's",
}

var requestScoped = map[string]string{
	"docs.Ledger": "every Ledger is made for one transaction (queueWrites, Service.Join and joinAtOnce in ledger.go, and the own-transaction " +
		"writers of service.go and settlement.go) and committed or discarded with it; the two types that hold one, settlement and " +
		"blockWriteReads, are request-scoped too",
	"docs.settlement":      "Service.settleRoomWithin makes one for each settlement it runs (settlement.go) and drops it when that settlement ends",
	"docs.blockWriteReads": "readAheadOfBlockWrite makes one for the block write it reads ahead of (ask_roll_window.go), whose caller drops it with that write",
	"store.beforeRequestWriteCommitKey": "WithBeforeRequestWriteCommit chains its step onto the request's context under it (pool.go), and the census " +
		"holds each call of it to a route's request path and the context it answers to its run (scopedSetterFaults): withControllerAdmission " +
		"returns it as r.WithContext (controller_rule.go). A context.WithoutCancel copy that the request's own code keeps and commits under on its " +
		"own goroutine runs that request's own work, so the step it keeps is the request's own; a side effect that writes nothing of the " +
		"request's write takes it off itself (WithoutRequestWriteCommit, pool.go; ratelimit.Store.record). On the walk of each route whose own " +
		"path calls WithBeforeRequestWriteCommit (its handler, routeLayers, and the steps its callers install), work a go statement starts, and " +
		"work a runner can share with another request, takes the step off before it hands the context on, which package api's pass holds " +
		"(Census.RequestStrips), unless an entry of Census.UnsharedWork pins code that shows that work's results reach no other request. " +
		"Request-local holders such as store.cutRow.ctx and cutBatchResults.ctx keep the context only for the read they serve (pool_cut.go)",
}

var requestStrips = map[string]string{
	"store.WithoutBeforeCommit":       "store.beforeRequestWriteCommitKey",
	"store.WithoutRequestWriteCommit": "store.beforeRequestWriteCommitKey",
}

var unsharedWork = map[string]CarryEntry{
	"ciphertoken.Verifier.join": {Code: "cd7abdbaa7cbf7de", Reason: "the function value it hands v.flight.DoChan captures r, whose context " +
		"holds the request's steps, and introspects the broker token over HTTP for every caller that joins the flight's key; it opens no " +
		"transaction and calls no setter of the request-write step, so no step a request's context holds runs in it"},
	"oidc.discovery.join": {Code: "a2f6e3ad420d6ee5", Reason: "the function value it hands d.flight.DoChan captures ctx, whose values hold the " +
		"request's steps, and fetches the provider's discovery document for every caller that joins the \"discover\" key; it opens no " +
		"transaction and calls no setter of the request-write step, so no step a request's context holds runs in it"},
	"store.bindBatch": {Code: "20fa09950cae74f3", Reason: "the function value it stores, queued.Fn, is the callback of a queued query of the " +
		"batch it is handed (batch.QueuedQueries), which it keeps only in the []cutStatement it makes and returns to its caller. Its two callers, " +
		"Pool.sendBatchAtCut and cutTx.SendBatch (pool_cut.go), each put that slice in the cutBatchResults they make for that same batch and " +
		"return to their own caller, whose Close runs those callbacks (Census.BatchCallbacks: store.cutStatement.fn), so a callback runs only " +
		"in the results of the batch whose own queue call stored it"},
}

var unfollowedCalls = map[string]CarryEntry{
	"api.referenceReadsMux": {Code: "83681b8ead5d5c51", Reason: "the handler it hands withMountedRoute is s.routeLayers(route): the route " +
		"table's handler of the named route (apiRoute.Handler) inside the layers of routeLayerTable that apply to it; withMountedRoute puts " +
		"the route on the request and calls that handler, and every walk enters each route's handler and each layer's wrap from the route table"},
	"api.server.getIssue": {Code: "b5a2ade08039984d", Reason: "option.apply holds one of the three literals of getIssue's own option table " +
		"(issue_queries.go), each of which sets a field of the local parts; every walk enters those literals from getIssue itself"},
	"api.server.routeHandler": {Code: "0ba7fb23b15b195c", Reason: "handler is s.routeLayers(route), the route's own handler (apiRoute.Handler, " +
		"a field of the route table's row) inside the layers of routeLayerTable that apply to it, and then the literals decideBrokerToken, " +
		"decideServiceToken and addChangedToRefusals return, each of which calls the handler it is handed; routeContext, addChangedToRefusals " +
		"and compressAnswers each wrap it in a literal that calls it with the request, and every walk enters each route's handler, each " +
		"layer's wrap and each of those literals from the function that declares it"},
	"api.server.writeMarksIn": {Code: "9da03e068dafd55c", Reason: "step is each markStep its caller collected from planMarkWrite " +
		"(v2_me.go): a literal planMarkWrite declares itself, or one that planThreadMark or planAskMark declares and planMarkWrite " +
		"returns (planMessageMark returns none), and every walk enters each from the function that declares it, which planMarkWrite calls"},
	"inbox.scanPage": {Code: "332671d20111bed1", Reason: "part.into is a literal the local ofAsk or ofReply returns, or ofIndex returns " +
		"(read.go): each looks the record's key up in a map of the page and hands the record to a literal scanPage declares, which sets a field " +
		"of a row of the page; each is passed to the local each, and every walk enters those literals from the function that declares them"},
	"inbox.template.bound": {Code: "b76f233cc5c4446e", Reason: "arg is each argument binder.bind stored in the template's args " +
		"(statement.go): a literal of the statement's builder that answers a field of the Request it is handed, a fixed value (fixed), " +
		"or what pmdoc.DisplayTreeVersionNow, refs.VisibilityArg or intervalOf answer, or the named waitingOf, which answers a field of the " +
		"Request; every walk enters each literal from that builder, and waitingOf from the builder that hands it to bind"},
	"legion.fetchWhole": {Code: "5a8ce7b83989e530", Reason: "options is Intake.stateOptions, which only tests set (none in a program), " +
		"with the literal WithBearer returns where the setting names a token; that literal only sets the client's bearer, and every walk " +
		"enters it from WithBearer"},
}

var renderings = map[string]CarryEntry{
	"docs.ErrBlockNotFound.Unwrap": {Code: "b004a0f36a64af26", Reason: "it returns pmdoc.ErrTargetNotFound, the sentinel the error " +
		"wraps, so errors.Is and the writers' mappings read that code through it; it makes no refusal of its own"},
	"docs.ErrQuoteNotFound.Unwrap": {Code: "06c30ce64f5a296b", Reason: "it returns pmdoc.ErrTargetNotFound, the sentinel the error " +
		"wraps, so errors.Is and the writers' mappings read that code through it; it makes no refusal of its own"},
	"docs.ErrQuoteSpansBlocks.Unwrap": {Code: "4e1caa5ac44c0022", Reason: "it returns pmdoc.ErrTargetSpansBlocks, the sentinel the error " +
		"wraps, so errors.Is and the writers' mappings read that code through it; it makes no refusal of its own"},
	"docs.NewerContentError.Error": {Code: "1029ca0793e3e153", Reason: "it renders ErrDocNewerContent's text and its cause's; it returns " +
		"a string and makes no refusal"},
	"docs.OutsideSchemaError.Error": {Code: "369dabcb1ac632d1", Reason: "it renders ErrDocSchema's text, its cause's and the repair " +
		"advice; it returns a string and makes no refusal"},
	"graphstore.InvalidAttributeValueError.Unwrap": {Code: "5400c16cb98d7c2f", Reason: "it returns ErrInvalidAttributeValue, the sentinel " +
		"the error wraps, so errors.Is and the writers' mappings read that code through it; it makes no refusal of its own"},
	"graphstore.InvalidPointerError.Unwrap": {Code: "69a795a9658c06d6", Reason: "it returns ErrInvalidPointer, the sentinel the error " +
		"wraps, so errors.Is and the writers' mappings read that code through it; it makes no refusal of its own"},
	"graphstore.PointerAlreadyAssertedError.Unwrap": {Code: "05d7a172ae035887", Reason: "it returns ErrPointerAlreadyAsserted, the " +
		"sentinel the error wraps, so errors.Is and the writers' mappings read that code through it; it makes no refusal of its own"},
	"graphstore.SupertagNotHeldError.Unwrap": {Code: "9fb9c663bdcc586b", Reason: "it returns ErrSupertagNotHeld, the sentinel the error " +
		"wraps, so errors.Is and the writers' mappings read that code through it; it makes no refusal of its own"},
	"graphstore.VisibilityNotAdmittedError.Unwrap": {Code: "9e201fa4e31f9686", Reason: "it returns ErrVisibilityNotAdmitted, the sentinel " +
		"the error wraps, so errors.Is and the writers' mappings read that code through it; it makes no refusal of its own"},
	"pmdoc.ErrHeadingNotFound.Unwrap": {Code: "41bd52299e3632d8", Reason: "it returns ErrTargetNotFound, the sentinel the error wraps, so " +
		"errors.Is and the writers' mappings read that code through it; it makes no refusal of its own"},
	"pmdoc.ErrQuoteNotFound.Error": {Code: "2f459b9c5dfc5fa6", Reason: "it renders ErrTargetNotFound's text and the nearest blocks " +
		"(QuoteBlocks); it returns a string and makes no refusal"},
	"pmdoc.ErrQuoteNotFound.Unwrap": {Code: "610075a1909bc02e", Reason: "it returns ErrTargetNotFound, the sentinel the error wraps, so " +
		"errors.Is and the writers' mappings read that code through it; it makes no refusal of its own"},
}

var admission = Admission{
	Reason: "withControllerAdmission installs the recheck step (store.WithBeforeRequestWriteCommit) only for a non-nil admission, and answers " +
		"the request unchanged for nil. Its callers are the literals gateControllerRule and gateV2Authorities return. gateControllerRule returns " +
		"the handler unwrapped unless the route's OAuthAlternative is controllerRule, and only its literal calls controllerScopeRefusal. " +
		"gateV2Authorities hands withControllerAdmission what authorityRefusal answers, which is nil unless controllerAdmissionFor admits the " +
		"caller under an authority whose Alternative is controllerRule. The route a gate is handed carries its declaration's alternatives, which " +
		"the census reads: v1Route copies a routeDecl's OAuthAlternative into the routeRow it mounts, and mountRow mounts a routeRow whole. So no " +
		"layer installs the step on a route that names controllerRule nowhere",
	Code: map[string]string{
		"api.server.gateControllerRule":      "5b57f86ffa90a507",
		"api.server.controllerScopeRefusal":  "33fa4d9b2ea3805f",
		"api.server.gateV2Authorities":       "1257be0bdc2659e7",
		"api.server.authorityRefusal":        "b575f08de2f05000",
		"api.server.withControllerAdmission": "32ac92b6c0b0fa06",
		"api.v1Route":                        "dc471f8c905abaf5",
		"api.mountRow":                       "da10b5f755de9fdb",
	},
}

var undeletedTables = map[string][]string{
	"asks": {"route PATCH /api/v2/issues/{key} api.artifactMetadata", "route PUT /api/v2/asks/{id}/state docs.Service.SettleCopiesOf",
		"route PUT /api/v2/asks/{id}/state docs.Ledger.CommitReading", "route POST /api/v2/artifacts/{id}/approval-requests docs.Ledger.CommitReading",
		"route PATCH /api/v2/issues/{key} api.specFormRestoreReason",
		"route PATCH /api/v2/issues/{key} docs.Service.FollowClosedIssueVersions", "state api.server.loadAskOwnerAndScope"},
	"comments": {"state api.scanComment"},
	"events":   {"route PATCH /api/v2/issues/{key} docs.Service.FollowClosedIssueVersions"},
	"issues": {"route PATCH /api/v2/issues/{key} docs.Service.ClosedIssueVersions", "route POST /api/v2/issues/{key}/lenses api.lockIssueOwner",
		"route PUT /api/v2/asks/{id}/state docs.Service.SettleCopiesOf",
		"state POST /api/v2/issues/{key}/comments the function literal #1 in api.pooledOwnerRead",
		"state api.readStatusChange", "state api.scanIssueRow"},
	"messages": {"state api.scanMessage"},
}

var unreadDeletes = map[string]UnreadDelete{
	"refs.ItemIndexing.queueBlockRefs": {Reason: "its table is the refs table of an item kind's tables (ItemKind.tables: comment_block_refs, " +
		"message_block_refs or ask_block_refs), which planItemBlocks gives the indexing",
		Code: map[string]string{
			"refs.ItemIndexing.queueBlockRefs": "7708703f4afaf46f",
			"refs.ItemKind.tables":             "30e3f613ae5d6ac1",
			"refs.planItemBlocks":              "8850e51e3a58a6bf",
		}},
	"refs.OwedQueue.settleOwedStatement": {Reason: "its table is an owed queue's (OwedQueue.table, unexported), which only the queues package refs " +
		"declares name: the *_owed tables of the grammar and the forms rebuilds",
		Code: map[string]string{
			"refs.OwedQueue.settleOwedStatement": "57f355315e84f569",
			"refs.BlockGrammarOwed":              "ae30d64887f26653",
			"refs.RefsGrammarOwed":               "8e8f2e06c08b350c",
			"refs.RefsFormsOwed":                 "aaec976b9c043c8a",
			"refs.RefsStoreFormsOwed":            "e71d6ba455ae7a54",
			"refs.RefsResultFormsOwed":           "e360b98617915c36",
			"refs.RefsDecisionsFormsOwed":        "8ffc5ddee091fdd3",
			"refs.RefsDecisionsFormsSeedOwed":    "60f970c63b67ac14",
		}},
	"legionbench.resetConsumers": {Reason: "it truncates the tables of consumerTables the database holds (existingTables), the Legion facts " +
		"consumer's: issue_facts, issue_filings, issue_facts_cursor, issue_facts_computed and delivery_changes_pending",
		Code: map[string]string{
			"legionbench.resetConsumers": "e8926ed93c73a370",
			"legionbench.consumerTables": "21828c5f29249c17",
			"legionbench.existingTables": "1841077f5f03f61a",
		}},
}

var resolutionWrites = []ResolutionWrite{
	{Site: SiteKey{Function: "api.server.lookUpPersonalToken", Form: "Exec", Ordinal: 1}, Table: "agent_read_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "api.server.lookUpPersonalToken", Form: "Exec", Ordinal: 1}, Table: "agent_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "access.TieSession", Form: "QueryRow", Ordinal: 1}, Table: "session_owners", Columns: []string{"login", "session_id"},
		Takes: []string{"pg_advisory_xact_lock_shared", "pg_notify"}},
	{Site: SiteKey{Function: "dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed", Form: "QueryRow", Ordinal: 1}, Table: "dpop_proofs",
		Columns: []string{"expires_at", "htu", "jti"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Record", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"email", "last_request_at"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Confirm", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.ConfirmSubject", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.End", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgSessionStore.RevokeSessions", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Begin", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "QueryRow", Ordinal: 1}, Takes: []string{"for update"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Exec", Ordinal: 2}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Commit", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Rollback", Ordinal: 1}},
}

var resolutionTriggers = map[string]Trigger{
	"trigger people.people_signin_epoch_advance": {Code: "60fd6a2d660cc10c",
		Reason: "it fires before an update that writes signed_in_at or signin_epoch, which no entry of resolutionWrites writes (Record's update of " +
			"its stale CTE writes last_request_at alone), and only sets NEW.signin_epoch, a column of the row the update writes, to one past " +
			"OLD.signin_epoch (20261208222018_browser_principals.up.sql)"},
}

var outboundReads = map[string]string{
	"ciphertoken.Verifier.introspect": "it reads Dispatch's own projected account token (Options.Account, ciphertoken.AccountToken, a file read; " +
		"cmd/dispatch/startup_auth.go) and POSTs the presented token to the secrets broker's introspection endpoint (introspect.go), which answers " +
		"the token's state and changes nothing",
	"oidc.Keys.read": "it GETs the issuer's JSON Web Key Set at the Keys' jwksURI with its HTTPClient, a plain &http.Client{} (keysWithArm, keys.go; " +
		"no caller replaces it), and parses the set it answers into the keys Key selects from, changing nothing",
}

var resolutionCalls = map[string]string{
	"oidc.CodeFlow.Refresh": "the browser sign-in's renewal: identity.Membership.refresh redeems the person's refresh token at the identity " +
		"provider for new tokens (codeflow.go), which the resolution of every request's caller may do and no judge does",
}

var atCut = map[string]string{
	cutEnd: "it rolls back the read-only transaction store.Pool opens of its own for a statement at a cut (BeginTx(ctx, readAtCut), " +
		"pool_cut.go:73, :96, :109, :128), which Query, QueryRow, Exec and SendBatch open only where asof.CutFrom finds a cut on the " +
		"context (pool.go:1111, :1167, :1178, :1239). No cut reaches the capability route's context: asof.WithCut's one non-test caller " +
		"is pastAnswer.serve (as_of_answer.go:80), which only serveAtCut runs, and asOfGate calls serveAtCut (server.go:2432, :2492) only " +
		"for a row whose Read.AsOf is asOfAnswers (server.go:2426); for any other it puts no cut there. The capability route's row sets " +
		"no Read (asOfUnset)",
}

var builtReads = map[SiteKey]BuiltRead{
	{Function: "refs.readItemState", Form: "QueryRow", Ordinal: 1}: {Code: "983d0723d617b1be",
		Reason: "it reads the item's state row: a select over the item's table and its block state table (itemStateStatement), whose names the fields of " +
			"itemTables give, which ItemKind.tables sets from constants alone (item_blocks.go)"},
	{Function: "refs.storedItemBlocks", Form: "Query", Ordinal: 1}: {Code: "fe0fa0969e11de31",
		Reason: "it reads every block the item held: a select over the item's blocks table (storedItemBlocksStatement), named by itemTables.blocks and " +
			"itemTables.item, constants of ItemKind.tables (item_blocks.go)"},
	{Function: "refs.heldItemBlockLinks", Form: "Query", Ordinal: 1}: {Code: "a9dee6cf4945b353",
		Reason: "it reads the mentions the item's blocks hold: a select over its refs table (heldItemBlockLinksQuery), named by itemTables.refs and " +
			"itemTables.item, constants of ItemKind.tables, and for an ask a select of ask_block_refs and refs (item_blocks.go)"},
	{Function: "api.server.loadIssueWithProgress", Form: "QueryRow", Ordinal: 1}: {Code: "b26987d98874647d",
		Reason: "it reads one issue with its progress: the select issueRowSelect writes over the issue, its advances, components, repository and " +
			"priority terms (issue_queries.go), through issueRowSelectForViewer, whose viewer branch, which issueRowSelect never takes (it hands no " +
			"viewer parameter), wraps the parent and priority-source keys in visibleIssueKeyColumn's case expression over issueKeyHiddenSQL's " +
			"exists subselects (issue_visibility.go, sight.go), a column of the same select. asof.sqlList uses strings.ReplaceAll to double every single " +
			"quote before enclosing each value in quotes and joining its literal list; inboxsql.DocumentRolePredicate adds a dot to its alias, a " +
			"constant each caller hands it (inboxsql.AliasedVerificationRole and aliasedPlanRole hand \"a\"), so these leaves cannot add SQL outside a read",
		Leaves: []string{sqlListLeaf, sqlListReplaceLeaf, sqlListValueLeaf, documentRoleAliasLeaf}},
	{Function: "events.OpenedEventIDs", Form: "Query", Ordinal: 1}: {Code: "61f3caf1150716eb",
		Reason: openedEventIDsRead, Leaves: []string{sqlListLeaf, sqlListReplaceLeaf, sqlListValueLeaf, cutLiteralLeaf}},
	{Function: "events.QueueOpenedEventIDs", Form: "Queue", Ordinal: 1}: {Code: "f26a849f0b20fe1b",
		Reason: openedEventIDsRead, Leaves: []string{sqlListLeaf, sqlListReplaceLeaf, sqlListValueLeaf, cutLiteralLeaf}},
	{Function: "api.queueApprovalFacts", Form: "Queue", Ordinal: 2}: {Code: "68eebbbbc895798d",
		Reason: "at a cut, it reads the open approval requests of the documents: the select inboxsql.OpenApprovalAsksAtCutFor writes, which " +
			"openApprovalAsksAtCutStatement holds (reviews.go), or inboxsql.GateOpenAsksAtCut, that select after GateArtifactsTerms (gates.go), " +
			"whose latest reviews docs.CurrentReviewAuthoritySQL, a constant, filters. " +
			"asof.sqlList doubles single quotes with strings.ReplaceAll before enclosing each event type in quotes and joining its literal list; " +
			"inboxsql.DocumentRolePredicate adds a dot to its callers' constant alias, so these leaves cannot add SQL outside a read",
		Leaves: []string{sqlListLeaf, sqlListReplaceLeaf, sqlListValueLeaf, documentRoleAliasLeaf}},
	{Function: "api.queueApprovalFacts", Form: "Queue", Ordinal: 3}: {Code: "25fdc533c9be1935",
		Reason: "it reads the open approval requests of the documents: the select inboxsql.OpenApprovalAsksFor writes, which " +
			"openApprovalAsksStatement holds (reviews.go), or inboxsql.GateOpenAsks, that select after GateArtifactsTerms (gates.go), whose " +
			"latest reviews docs.CurrentReviewAuthoritySQL, a constant, filters. " +
			"inboxsql.DocumentRolePredicate adds a dot to its alias, a constant each caller hands it, so the text is a select whatever that leaf holds",
		Leaves: []string{documentRoleAliasLeaf}},
	{Function: "api.queryAskReads", Form: "Query", Ordinal: 1}: {Code: "fd8d55aefd3df02d",
		Reason: "it reads the asks of an issue, a document or a thread page: the select of inboxsql.AskReadColumns from inboxsql.AskReadFrom " +
			"(inbox/inboxsql/asks.go) each readerIssueAsksQuery and readerArtifactAsksQuery variable (asks.go), the open and answered ones with " +
			"asks.NodeStateOf's state, documentIssueAsksQuery's select of the issue's asks of one document, filtered by asks.NodeStateOf's state " +
			"(asks.go), and askThreadRowsQuery (thread_pages.go) hold. Their reader-scope column is refs.ScopeColumn's select expression. " +
			"ScopeColumn's local closure supplies VisibleKind alone to scopeVisibility.of and scopeVisibility.and, with literal kinds and row " +
			"expressions (`ask`, `artifact`, `comment`, `message` and `k.id::text`, `s.ref_key`, `own.ref_key`, `cs.ref_key`, `c.id::text`) and the " +
			"bound credential placeholder `$2`/`$6`. VisibleKind transitively builds visibleWhere's scalar select over graph_nodes, comparison.authorIs " +
			"through graphstore's author SQL helpers, and notStaleOfLiteralKind's true or StaleSQL's exists over standingWalkSQL's recursive select " +
			"and CurrentFarEndSQL. StoredKindOf returns either the registered literal storedKind (`block`, set only by storedAsBlock) or its kind " +
			"input, and storedKindSQL wraps a kind expression in a CASE over registrySQL.storedRewrites, which deriveRegistryLists builds from " +
			"`when '<kind>' then '<stored>'` arms. That leaf remains read-only for every registered kind without a single quote; its stored kind " +
			"is the fixed `block` literal. Every SQL use of standingKinds, assigned only by init, passes through store.QuoteLiterals, which " +
			"doubles single quotes, so any standing kind remains a literal in an IN list. commentStepTests supplies only these predicates to " +
			"commentScopeWalk's select columns and where clauses. " +
			"The explicit suppliers pin the concrete returned SQL construction behind the callback and multi-result leaves. " +
			"asks.answerKindsList quotes each answer kind AnswerKinds names, a list of constants. The registry-field leaf is justified by " +
			"these literal-kind constraints, not by a pin of every registry entry",
		Functions: []string{
			dispatchPath + "/refs.scopeVisibility.and",
			dispatchPath + "/refs.scopeVisibility.of",
			dispatchPath + "/refs.commentStepTests",
			dispatchPath + "/refs.VisibleKind",
			dispatchPath + "/refs.deriveRegistryLists",
		},
		Leaves: []string{
			"parameter 0 of " + dispatchPath + "/refs.VisibleKind, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 1 of " + dispatchPath + "/refs.VisibleKind, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 2 of " + dispatchPath + "/refs.VisibleKind, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 0 of " + dispatchPath + "/refs.scopeVisibility.and, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 1 of " + dispatchPath + "/refs.scopeVisibility.and, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 0 of " + dispatchPath + "/refs.scopeVisibility.of, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 1 of " + dispatchPath + "/refs.scopeVisibility.of, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"strings.Join of a slice that is no literal in " + dispatchPath + "/asks.answerKindsList",
			quoteLiteralsLeaf,
			quoteLiteralReplaceLeaf,
			quoteLiteralsValueLeaf,
			"the call visible in " + dispatchPath + "/refs.scopeVisibility.and",
			"the call visible in " + dispatchPath + "/refs.scopeVisibility.of",
			"the field " + dispatchPath + "/refs.nodeVisibility.storedKind, which a function of the module stores into in " + dispatchPath + "/refs.StoredKindOf",
			"the field registrySQL.storedRewrites in " + dispatchPath + "/refs.storedKindSQL",
			"the local commentVisible, which a result of a call gives in " + dispatchPath + "/refs.commentScopeWalk",
			"the local specVisible, which a result of a call gives in " + dispatchPath + "/refs.commentScopeWalk",
		}},
	{Function: "refs.QueueAskBacklinkCounts", Form: "Queue", Ordinal: 1}: {Code: "51f029052f25a3af",
		Reason: "it counts the edges into each asked ask: a select of the count backlink_counts stores for each ask whose row is exact, and, behind a " +
			"filter on the stored rows, the live count backlinkCountStatement builds for every other (keptAskCountStatementWith, kept_counts.go), a " +
			"select of to_id, count(*) over the union of the arms backlinkTargetArms builds (backlinkCountSQL), each a select backlinkArm.sql, " +
			"mentionBacklinkArms or backlinkTarget.readOnce writes (backlink_counts.go). A test's rewrite, which WithCountStatement alone puts in a " +
			"context, may replace the live statement, and no non-test file calls it. The readOnce callback parameter is supplied only by the closures " +
			"in backlinkArm.tupleSQL, backlinkArm.storedSQL, heldMentionsArm and carriedTupleArm, each a select over graph_tuples (currentRelations / " +
			"currentRelationsFrom) or refs (heldByABlock); backlinkTarget.read, currentBlockOfItem and addressed supply only the counted column " +
			"expression, fixed ItemKind.tables join and `$1` equality/ANY predicate behind the multi-result leaves, and backlinkTarget.blocks/kind " +
			"hold only declared backlinkArms keys and ItemKind.tables/ItemKind.BlockKind constants. The arm where, kept and held locals append only " +
			"declared arm predicates, rowNamesNoNode, projectionCarries, blockRefCarries, liveVisibleNode and item block_refs selects; mentionBacklinkArms' " +
			"local arm closure builds selects over block_refs and itemBlockLinks; authorOnlyGate's admitted local is QuoteLiterals(graphstore.AuthorOnlyKinds()) " +
			"from storeAdmitsAuthor's OnceValues. Every SQL use of standingKinds, assigned only by init, passes through store.QuoteLiterals, " +
			"so any standing kind remains a literal and cannot add a write, lock or statement. registrySQL.credentialCompared is read-only for " +
			"any registered kind because store.QuoteLiterals " +
			"escapes it; registrySQL.storedRewrites remains read-only for any registered kind without a single quote, because deriveRegistryLists " +
			"puts that kind and its fixed `block` storage kind into CASE arms without escaping the kind. The stored select's where clause joins " +
			"the checks keptAskCountStatementWith appends with and: its own predicates, " +
			"the definition's sha256 hex digest in quotes (keptAskCountDefinition) and the storage identity keptCountStorage's package initializer builds " +
			"through store.StorageIdentity.SQL and keptCountTriggers. keptCountedRelations contains table names of this build without a single " +
			"quote; keptCountStorage places them in to_regclass's quoted literals without escaping them. Its other lists pass through " +
			"store.QuoteLiterals. Its select list adds keptReaderCount's parts, each a coalesce of the row's delta at " +
			"a key's position (part); for several asks strings.ReplaceAll puts a sub-select of the missing asks where the live statement binds any($1); " +
			"and the pending rows' expansion (keptPendingReach, kept_counts_worker.go) joins with union all the selects it lists and those it builds from " +
			"each item kind's tables, constants of ItemKind.tables. Opaque IIFE, OnceValue, registry, arm-field and item-kind inputs are justified " +
			"by these SELECT/literal/hex construction constraints, not by a proof of their initialization stores. " +
			"Around it, store.QueueStatementTimeout queues the batch's transaction-local statement_timeout bound and its restore (Census.ParamSent)",
		Functions: []string{
			dispatchPath + "/refs.heldByABlock",
			dispatchPath + "/refs.itemBlockLinks",
			dispatchPath + "/refs.ItemKind.tables",
			dispatchPath + "/refs.rowNamesNoNode",
			dispatchPath + "/refs.projectionCarries",
			dispatchPath + "/refs.deriveRegistryLists",
			dispatchPath + "/refs.keptCountTriggers",
			dispatchPath + "/store.StorageIdentity.SQL",
			dispatchPath + "/graphstore.BoundCredentialKeySQL",
		},
		Leaves: []string{
			"parameter 0 of " + dispatchPath + "/refs.heldByABlock, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 0 of " + dispatchPath + "/refs.projectionCarries, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 1 of " + dispatchPath + "/refs.projectionCarries, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 2 of " + dispatchPath + "/refs.projectionCarries, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 0 of " + dispatchPath + "/refs.rowNamesNoNode, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"parameter 0 of " + dispatchPath + "/graphstore.BoundCredentialKeySQL, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give",
			"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.backlinkCountSQL",
			"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.heldByABlock",
			"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.keptAskCountStatementWith",
			"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.keptPendingReach",
			quoteLiteralsLeaf,
			quoteLiteralsValueLeaf,
			"strings.Join of a slice that is no literal in " + dispatchPath + "/store.StorageIdentity.SQL",
			"the call (func() string literal) in " + dispatchPath + "/refs.keptCountStorage",
			"the call arm in " + dispatchPath + "/refs.mentionBacklinkArms",
			"the call keptAskCountDefinition in " + dispatchPath + "/refs.keptAskCountStatementWith",
			"the call len in " + dispatchPath + "/store.StorageIdentity.SQL",
			"the call part in " + dispatchPath + "/refs.keptReaderCount",
			"the call rewrite in " + dispatchPath + "/refs.backlinkCountStatement",
			"the call rewrite, which may change the local string collection excludeKinds in " + dispatchPath + "/refs.backlinkCountStatement",
			"the call rows in " + dispatchPath + "/refs.backlinkTarget.readOnce",
			"the call strings.ReplaceAll in " + dispatchPath + "/refs.keptAskCountStatementWith",
			quoteLiteralReplaceLeaf,
			"the field " + dispatchPath + "/refs.backlinkTarget.blocks, which a composite literal of the module sets to a value built at run time in " + dispatchPath + "/refs.backlinkTarget.readOnce",
			"the field " + dispatchPath + "/refs.backlinkTarget.kind, which a composite literal of the module sets to a value built at run time in " + dispatchPath + "/refs.carriedInOnePass",
			"the field " + dispatchPath + "/refs.nodeVisibility.storedKind, which a function of the module stores into in " + dispatchPath + "/refs.StoredKindOf",
			"the field registrySQL.credentialCompared in " + dispatchPath + "/refs.authorIsOfRow",
			"the field registrySQL.storedRewrites in " + dispatchPath + "/refs.storedKindSQL",
			"the field s.Parts in " + dispatchPath + "/store.StorageIdentity.SQL",
			"the local admitted, which a result of a call gives in " + dispatchPath + "/refs.authorOnlyGate",
			"the local held, which the body assigns as the census cannot follow in " + dispatchPath + "/refs.heldIssueMentionsArm",
			"the local item, which the body assigns as the census cannot follow in " + dispatchPath + "/refs.heldByABlock",
			"the local join, which a result of a call gives in " + dispatchPath + "/refs.backlinkArm.sql",
			"the local kept, which the body assigns as the census cannot follow in " + dispatchPath + "/refs.carriedTupleArm",
			"the local keyed, which a result of a call gives in " + dispatchPath + "/refs.backlinkArm.sql",
			"the local keyed, which a result of a call gives in " + dispatchPath + "/refs.backlinkTarget.readOnce",
			"the local where, which the body assigns as the census cannot follow in " + dispatchPath + "/refs.backlinkArm.sql",
			"the local where, which the body assigns as the census cannot follow in " + dispatchPath + "/refs.backlinkArm.tupleSQL",
			"the variable counted in " + dispatchPath + "/refs.backlinkTarget.currentBlockOfItem",
			"the variable counted in " + dispatchPath + "/refs.backlinkTarget.read",
			"the variable kind in " + dispatchPath + "/refs.ItemKind.BlockKind",
		},
		Uncalled: []string{dispatchPath + "/refs.WithCountStatement"}},
	{Function: "store.argumentReleaser.TraceRelease", Form: "Exec", Ordinal: 1}: {Code: "ab08b7549859ae36",
		Reason: "pgxpool runs the pool's release tracer at each release of a connection, the check's own among them: on a connection a statement " +
			"with large arguments marked, it sends the select overwriteArguments writes into a strings.Builder, of the cardinality of an array of " +
			"as many int parameters as the mark counts, each NULL, from constants and strconv.Itoa of each parameter's number (large_arguments.go), " +
			"so the text is a select whatever the count",
		Leaves: []string{"the call sql.String in " + dispatchPath + "/store.overwriteArguments"}},
}

var paramSent = map[string]ParamSent{
	"store.QueueStatementTimeout": {Code: "8e04cc11e8d8619e",
		Reason: "it queues on its batch, through the literal it hands queueAround (statement_timeout.go), three statements: " +
			"SaveStatementTimeout, select set_config('dispatch.statement_timeout_before', current_setting('statement_timeout'), true); " +
			"StatementTimeoutConfig's select set_config('statement_timeout', '<ms>', true), the milliseconds a number strconv.FormatInt writes " +
			"of StatementTimeout(d); and, where the caller calls the restore queueAround answers, RestoreStatementTimeout, select " +
			"set_config('statement_timeout', current_setting('dispatch.statement_timeout_before'), true). Each is a transaction-local set_config " +
			"(is_local true) of statement_timeout or of the dispatch.* placeholder on the batch's own transaction, the check's where the capability " +
			"route queues it (refs.QueueAskBacklinkCounts): the setting ends with that transaction, so it changes nothing another transaction reads, " +
			"and none writes a row",
		Functions: []string{dispatchPath + "/store.queueAround", dispatchPath + "/store.StatementTimeoutConfig", dispatchPath + "/store.StatementTimeout",
			dispatchPath + "/store.SaveStatementTimeout", dispatchPath + "/store.RestoreStatementTimeout", dispatchPath + "/store.statementTimeoutBefore"}},
}

const (
	dispatchPath            = "github.com/sjawhar/envoy/internal/dispatch"
	sqlListLeaf             = "strings.Join of a slice that is no literal in " + dispatchPath + "/asof.sqlList"
	sqlListReplaceLeaf      = "the call strings.ReplaceAll in " + dispatchPath + "/asof.sqlList"
	sqlListValueLeaf        = "the local value, which the body assigns as the census cannot follow in " + dispatchPath + "/asof.sqlList"
	quoteLiteralsLeaf       = "strings.Join of a slice that is no literal in " + dispatchPath + "/store.QuoteLiterals"
	quoteLiteralReplaceLeaf = "the call strings.ReplaceAll in " + dispatchPath + "/store.QuoteLiteral"
	quoteLiteralsValueLeaf  = "the local value, which the body assigns as the census cannot follow in " + dispatchPath + "/store.QuoteLiterals"
	documentRoleAliasLeaf   = "the parameter alias, which the body assigns in " + dispatchPath + "/inbox/inboxsql.DocumentRolePredicate"
	cutLiteralLeaf          = "the call c.t.Format in " + dispatchPath + "/asof.Cut.String"
	openedEventIDsRead      = "it reads the lowest event id of each ask's opening events at the cut: a select over asof.AskEventsAtCut (identity.go). " +
		"Cut.Literal formats a time as a quoted timestamp (asof.go), and asof.sqlList doubles single quotes with strings.ReplaceAll before " +
		"enclosing each event type in quotes and joining its literal list, so neither leaf can add SQL outside a read"
)

const parentStatusRuleMethod = "ParentStatusRule is a struct of package api (parent_status_rule.go), so the call runs its own method"

const identityCacheMethod = "IdentityCache is a *identity.Cache, a struct, which main builds on the real clock (identity.NewCache(clock.Real()), " +
	"cmd/dispatch/startup_services.go) and NewDeps keeps, so the call runs its own method"

var depsCalls = map[SiteKey]Call{
	{Function: "api.server.signInLogin", Form: "Login", Ordinal: 1}: {
		Followed: []string{"identity.CookieIdentity.Login", "identity.HeaderIdentity.Login", "identity.IAPIdentity.Login", "identity.NoBrowserIdentity.Login"},
		Reason: "main wires the identity requestIdentityFor builds (cmd/dispatch/signin.go), one of identity's CookieIdentity, HeaderIdentity, " +
			"IAPIdentity and NoBrowserIdentity, each a value whose Login the walk judges",
	},
	{Function: "api.server.personalTokenActor", Form: "Token", Ordinal: 1}: {
		Followed: []string{"identity.Cache.Token"}, Reason: identityCacheMethod,
	},
	{Function: "api.server.personalTokenActor", Form: "JoinToken", Ordinal: 1}: {
		Followed: []string{"identity.Cache.JoinToken"}, Reason: identityCacheMethod,
	},
	{Function: "api.server.personalTokenActor", Form: "Reached", Ordinal: 1}: {
		Followed: []string{"identity.Cache.Reached"}, Reason: identityCacheMethod,
	},
	{Function: "api.server.lookUpPersonalToken", Form: "KeepToken", Ordinal: 1}: {
		Followed: []string{"identity.Cache.KeepToken"}, Reason: identityCacheMethod,
	},
	{Function: "api.server.brokerTokenActor", Form: "VerifyHeld", Ordinal: 1}: {
		Followed: []string{"ciphertoken.Verifier.VerifyHeld"},
		Reason:   "BrokerTokens is a *ciphertoken.Verifier, a struct, which main wires in (cmd/dispatch/startup_services.go), so the call runs its VerifyHeld",
	},
	{Function: "api.server.brokerTokenActor", Form: "Recheck", Ordinal: 1}: {
		Followed: []string{"ciphertoken.Verifier.Recheck"},
		Reason:   "BrokerTokens is a *ciphertoken.Verifier, a struct, which main wires in (cmd/dispatch/startup_services.go), so the call runs its Recheck",
	},
	{Function: "api.server.brokerTokenRefusal", Form: "RetryAfter", Ordinal: 1}: {
		Read:   true,
		Reason: "ciphertoken.Verifier.RetryAfter answers the interval of its address limit (ratelimit.Keyed.Every), read under an in-process lock",
	},
	{Function: "api.server.judgeApprovalRequest", Form: "refuseSpecForm", Ordinal: 1}: {
		Followed: []string{"api.SpecForm.refuseSpecForm"},
		Reason:   "SpecForm is a struct of package api (spec_form.go), so the call runs its own method",
	},
	{Function: "api.server.judgeAskAnswer", Form: "approvalDocuments", Ordinal: 1}: {
		Followed: []string{"api.SpecForm.approvalDocuments"},
		Reason:   "SpecForm is a struct of package api (spec_form.go), so the call runs its own method",
	},
	{Function: "api.server.judgeIssueWrite", Form: "On", Ordinal: 1}: {
		Followed: []string{"api.ParentStatusRule.On"}, Reason: parentStatusRuleMethod,
	},
	{Function: "api.server.judgeIssueWrite", Form: "decidePatchReopen", Ordinal: 1}: {
		Followed: []string{"api.ParentStatusRule.decidePatchReopen"}, Reason: parentStatusRuleMethod,
	},
	{Function: "api.server.judgeIssueWrite", Form: "reach", Ordinal: 1}: {
		Followed: []string{"api.ParentStatusRule.reach"}, Reason: parentStatusRuleMethod,
	},
	{Function: "api.server.authorizeChildStatus", Form: "holds", Ordinal: 1}: {
		Followed: []string{"api.ParentStatusRule.holds"}, Reason: parentStatusRuleMethod,
	},
	{Function: "api.server.patchStatusRights", Form: "holds", Ordinal: 1}: {
		Followed: []string{"api.ParentStatusRule.holds"}, Reason: parentStatusRuleMethod,
	},
	{Function: "api.server.judgeDeploy", Form: "refusal", Ordinal: 1}: {
		Followed: []string{"api.DeployRecorderRows.refusal"},
		Reason:   "DeployRecorderRows is a map type of package api (results_deploys.go), so the call runs its own refusal method",
	},
	{Function: "api.server.lookUpResultCommit", Form: "HeadsAttributedTo", Ordinal: 1}: {
		Followed: []string{"delivery.Attributor.HeadsAttributedTo"}, Reason: attributorHeadsReason + "headsAttributedWriterRead)",
	},
	{Function: "api.server.resultCISubject", Form: "HeadsAttributedTo", Ordinal: 1}: {
		Followed: []string{"delivery.Attributor.HeadsAttributedTo"}, Reason: attributorHeadsReason + "headsAttributedWriterRead)",
	},
	{Function: "api.server.readCloseCheckBasis", Form: "HeadsAttributedTo", Ordinal: 1}: {
		Followed: []string{"delivery.Attributor.HeadsAttributedTo"}, Reason: attributorHeadsReason + "headsAttributedWriterRead, as no answers are passed)",
	},
	{Function: "api.server.proposedCloseBasis", Form: "HeadsAttributedTo", Ordinal: 1}: {
		Followed: []string{"delivery.Attributor.HeadsAttributedTo"}, Reason: attributorHeadsReason + "headsAttributedAfterRead, as a proposed basis is passed)",
	},
	{Function: "api.server.prepareResultCarry", Form: "SharedPullRequestHeadRepo", Ordinal: 1}: {
		Followed: []string{"delivery.Attributor.SharedPullRequestHeadRepo"},
		Reason: "Attributor is a *delivery.Attributor, built by NewDeps, so the call runs its stored-head pair read through HeadsAttributedTo " +
			"on the queryer it is handed; it neither fetches a pull request nor records attribution",
	},
}

const attributorHeadsReason = "Attributor is a *delivery.Attributor, a struct, which NewDeps alone builds (delivery.NewAttributor().WithMergeWindow, server.go; " +
	"main's own attributor goes to its background passes, startup.attributor), so the call runs its own HeadsAttributedTo, a read of the issue's " +
	"pull request heads on the queryer it is handed ("

var atCalls = map[SiteKey][]string{
	{Function: "api.server.judgeAskReword", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.SetAskBlockText", "docs.Ledger.Commit",
		"docs.Ledger.CommitReading"}, specFormCarry...),
	{Function: "api.blockStateAtCall", Form: atCallForm, Ordinal: 1}:            {"docs.Service.KeepAskBlockInStep", "docs.Ledger.Commit", "docs.Ledger.CommitReading"},
	{Function: "api.server.judgeAskSetterAtCall", Form: atCallForm, Ordinal: 1}: {"api.askStateRefusal"},
	{Function: "api.askOwnerAtCall", Form: atCallForm, Ordinal: 1}:              {"api.refuseClosed"},
	{Function: "api.askOwnerAtCall", Form: atCallForm, Ordinal: 2}:              {"api.artifactDeletedError"},
	{Function: "api.server.judgeCommentDelete", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.RejectDeletedCommentSuggestion",
		"docs.Service.SettleVersion", "docs.Ledger.Commit", "graphstore.QueueCaused"}, specFormCarry...),
	{Function: "api.server.judgeCommentState", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.AcceptSuggestion", "docs.Service.NamedVersion",
		"graphstore.QueueCaused", "docs.Ledger.Commit", "docs.Ledger.CommitReading", "docs.Service.SuggestionKind"}, specFormCarry...),
	{Function: "api.server.judgeCommentState", Form: atCallForm, Ordinal: 2}: {"docs.Service.RejectSuggestion", "docs.Ledger.Commit", "docs.Ledger.CommitReading", "docs.Service.SuggestionKind"},
	{Function: "api.projectMarkAtCall", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.ProjectMark", "docs.Ledger.Commit",
		"docs.Ledger.CommitReading", "docs.Service.SuggestionKind"}, specFormCarry...),
	{Function: "api.anchorDocumentAtCall", Form: atCallForm, Ordinal: 1}: {"api.commentAnchorDocument"},
	{Function: "api.server.anchorAtCall", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.MarkQuote", "docs.Service.SnapshotVersion",
		"docs.Ledger.Commit", "docs.Ledger.CommitReading", "graphstore.QueueCaused", "docs.Service.SuggestionKind"}, specFormCarry...),
	{Function: "api.server.anchorAtCall", Form: atCallForm, Ordinal: 2}: {"api.suggestionMarkRefusal", "graphstore.QueueCaused", "docs.Service.SuggestionKind"},
	{Function: "api.server.anchorAtCall", Form: atCallForm, Ordinal: 3}: append([]string{"docs.Service.VerifyMark", "docs.Service.JoinWrite",
		"docs.Service.SnapshotVersion", "docs.Ledger.Commit", "docs.Ledger.CommitReading", "graphstore.QueueCaused", "docs.Service.SuggestionKind"},
		specFormCarry...),
	{Function: "api.server.judgeDocumentEdit", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.ApplyOps",
		"docs.Service.NamedVersion", "docs.Service.SnapshotVersion", "docs.Ledger.Commit", "docs.Ledger.CommitReading", "graphstore.QueueCaused"}, specFormCarry...),
	{Function: "api.server.judgeDocumentEdit", Form: atCallForm, Ordinal: 2}: append([]string{"docs.Service.ApplyOps",
		"docs.Service.NamedVersion", "docs.Service.SnapshotVersion", "docs.Ledger.Commit", "docs.Ledger.CommitReading", "graphstore.QueueCaused"}, specFormCarry...),
	{Function: "api.parentWaitPathAtCall", Form: atCallForm, Ordinal: 1}: {"api.assertNoWaitPath"},
	{Function: "api.closeMoveAtCall", Form: atCallForm, Ordinal: 1}:      {"api.refuseBoardRank"},
	{Function: "api.issueAskStatesAtCall", Form: atCallForm, Ordinal: 1}: {"docs.Service.WriteIssueAskStates", "docs.Ledger.Commit", "docs.Ledger.CommitReading",
		"api.specFormResult.refusal", "api.specFormRefusal.heldFrom"},
	{Function: "api.server.closeChecksAtCall", Form: atCallForm, Ordinal: 1}: {"api.closeChecksRefusal", "api.server.confirmCloseCheckRead",
		"api.storedCheckVersionTree", "cievents.Serving", "api.server.readLineWordsAndCIServing", "docs.Service.Text", "docs.Service.TextWithBlocks", "docs.ReadStoredVersion",
		"pmdoc.ParseRendering", "pmdoc.RenderWithBlockOffsets"},
	{Function: "api.server.closeChecksAtCall", Form: atCallForm, Ordinal: 2}: {"api.closeChecksRefusal", "api.server.confirmCloseCheckRead",
		"api.storedCheckVersionTree", "cievents.Serving", "api.server.readLineWordsAndCIServing", "docs.Service.Text", "docs.Service.TextWithBlocks", "docs.ReadStoredVersion",
		"pmdoc.ParseRendering", "pmdoc.RenderWithBlockOffsets", "versions.Text", "versions.Stored.Tree"},
	{Function: "api.laterStepConflictAtCall", Form: atCallForm, Ordinal: 1}: {"api.parentStatusConflictOf"},
	{Function: "api.server.judgeIssueCreate", Form: atCallForm, Ordinal: 1}: {"api.nearCopyRefusal"},
	{Function: "api.server.judgeIssueCreateWrite", Form: atCallForm, Ordinal: 1}: append([]string{"docs.WriteDocumentText", "docs.Ledger.Commit",
		"docs.Ledger.CommitReading", "graphstore.QueueCaused"}, specFormCarry...),
	{Function: "api.server.judgeIssueCreateWrite", Form: atCallForm, Ordinal: 2}: {"api.assertNoWaitPath"},
	{Function: "api.claimAtCall", Form: atCallForm, Ordinal: 1}:                  {"api.claimBlockedBy"},
	{Function: "api.server.judgeMessageReply", Form: atCallForm, Ordinal: 1}:     {"api.replierRefusal"},
	{Function: "api.server.judgeResultRetraction", Form: atCallForm, Ordinal: 1}: {"api.resultRetractionRefusal"},
	{Function: "api.server.judgeResultRecord", Form: atCallForm, Ordinal: 1}: {"api.refuseCheckProvedByCI",
		"docs.Service.Text", "docs.Service.TextWithBlocks", "pmdoc.ParseRendering",
		"api.server.resultCISubject", "api.server.requireEventCIAbsence", "api.server.requireListenerCIAbsence", "api.refuseSupersededCIResult",
		"api.server.refuseUnknownCommit", "api.issuesOpenForResult", "api.server.recordResultUnderOwnerLocks",
		"api.refuseMissingNegativeControl", "api.server.refuseResultScreenshots", "api.insertCheckResult"},
	{Function: "api.server.judgeResultRecord", Form: atCallForm, Ordinal: 2}: {"api.server.requireListenerCIAbsence", "api.server.requireEventCIAbsence",
		"api.refuseSupersededCIResult", "api.refuseCheckProvedByCI",
		"api.issuesOpenForResult", "api.server.recordResultUnderOwnerLocks",
		"api.refuseMissingNegativeControl", "api.server.refuseResultScreenshots", "api.insertCheckResult"},
	{Function: "api.server.judgeResultRecord", Form: atCallForm, Ordinal: 3}: {"api.server.refuseUnknownCommit",
		"api.issuesOpenForResult", "api.server.recordResultUnderOwnerLocks",
		"api.refuseMissingNegativeControl", "api.server.refuseResultScreenshots", "api.insertCheckResult"},
	{Function: "api.server.judgeResultCarry", Form: atCallForm, Ordinal: 1}: {"api.server.prepareResultCarry",
		"docs.Service.Text", "docs.Service.TextWithBlocks", "pmdoc.ParseRendering",
		"api.issuesOpenForResult", "api.server.recordResultUnderOwnerLocks",
		"api.refuseResultOnClosedIssue", "api.refuseMissingNegativeControl", "api.server.refuseResultScreenshots", "api.insertCheckResult"},
	{Function: "api.server.judgeDeploy", Form: atCallForm, Ordinal: 1}:         {"api.server.recordNewDeploy"},
	{Function: "api.server.judgeProjectCreate", Form: atCallForm, Ordinal: 1}:  {"api.heldProjectKeyRefusal"},
	{Function: "api.server.judgeLensInvocation", Form: atCallForm, Ordinal: 1}: {"api.findWrittenNode"},
	{Function: "api.server.judgeLensInvocation", Form: atCallForm, Ordinal: 2}: {"api.lensKindNamed"},
	{Function: "api.server.judgeLensInvocation", Form: atCallForm, Ordinal: 3}: {"graphstore.Write", "graphstore.InvalidPointerError.NamedAt"},
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 1}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 2}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 3}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 4}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.blankUploadAtCall", Form: atCallForm, Ordinal: 1}:          {"api.blankUploadRefusal"},
	{Function: "api.blankUploadAtCall", Form: atCallForm, Ordinal: 2}:          {"api.blankUploadRefusal"},
	{Function: "api.blankUploadAtCall", Form: atCallForm, Ordinal: 3}:          {"api.blankUploadRefusal"},
	{Function: "api.server.judgeDelegatedWrite", Form: atCallForm, Ordinal: 1}: {"api.delegatedReplierRefusal"},

	{Function: "api.server.closeSettlesAtCall", Form: atCallForm, Ordinal: 1}: {"api.issueSequenceRefusal"},
	{Function: "api.statusChangeSettlesAtCall", Form: atCallForm, Ordinal: 1}: {"api.issueWriteFence.refuseForeignEvents"},
}

var specFormCarry = []string{"api.SpecForm.approvedSpecTexts", "api.specFormMarkdown", "api.specFormResult.refusal", "api.specFormRefusal.heldFrom",
	"specform.ExtractStoredDocument", "refs.IssueDescendants", "docs.ScanArtifact"}

var afterUploadText = append([]string{"docs.Ledger.CommitReading", "graphstore.QueueCaused", "docs.MoveApprovalAsk", "docs.CarryUploadedApproval"},
	specFormCarry...)

var atCallReasons = map[string]string{
	"api.issueSequenceRefusal": "a close whose checks refuse nothing saves the issue's pending document edits (settleIssueBeforeClose) before " +
		"writeIssueAttempt compares expected_sequence with the issue's last event, and each version it saves is such an event; an edit " +
		"reaches its row only after its room appends it, so no read of the check shows that nothing is pending",
	"api.issueWriteFence.refuseForeignEvents": "a status change to done saves the pending document edits of each issue it closes " +
		"(settleClosingChecks) before its first step reads the named issue's events after expected_sequence, and each version it saves of " +
		"that issue is such an event, which only the call itself writes",

	"api.SpecForm.approvedSpecTexts": "it reads the approved spec texts of the issue's tree (refs.IssueDescendants, approvedSpecTextsQuery) in the " +
		"write's own transaction, after the document write that transaction queued, which only the call makes",
	"api.artifactDeletedError": "it refuses the ask's document where the row the owner write locks is deleted; the setter's repeat is a no-op " +
		"only where it sends the reason the ask holds, which the step leaves out, so only the call decides whether the write reaches it",
	"api.askStateRefusal": "it refuses by the ask's state as the write reads it under the ask's lock (readTransitionAsk), and the setter's " +
		"repeat is a no-op only where it sends the reason the ask holds, which the step leaves out",
	"api.assertNoWaitPath": "the write checks the wait path of the parent link it writes, and of its blockers through that link, which " +
		"only the write itself reads",
	"api.blankUploadRefusal": "an upload with no content is refused where its name lands, and the check does not send the content",
	"api.claimBlockedBy": "a session holds the claim, and only its liveness, which the Envoy listener answers at the call, decides whether " +
		"it keeps it",
	"api.closeChecksRefusal": "it refuses a close by its check results, 409 ISSUE_CHECKS_NOT_PASSING, or 503 ISSUE_CHECKS_UNREADABLE where " +
		"every check that does not pass could not be read, and those results read GitHub-derived state (the issue's deploys, its repositories' " +
		"default branches, its commits' attribution and its CI discovery) on the call's own pool (readCloseChecks, readIssueChecks), which a " +
		"read-only check does not reach",
	"api.commentAnchorDocument": "it reads the anchored document's name, project and slug as the write's transaction holds them when it " +
		"projects the comment, which only the call reads",
	"api.delegatedReplierRefusal": "the delivery names another session, and only the Envoy listener says at the call whether this subject " +
		"holds the message's role or replaced that session",
	"api.findWrittenNode":       "on names the node the lens is invoked on, which the check leaves out",
	"api.heldProjectKeyRefusal": "key names the project, which the check leaves out",
	"api.insertCheckResult": "its insert refuses only on the result row the write itself inserts under the owner locks the call takes, " +
		"which no step inserts",
	"api.issuesOpenForResult": "it reads whether the recording issue and the check's issue are open under the owner locks the call " +
		"takes (lockIssueOwners), which no step takes",
	"api.lensKindNamed":   "kind names the lens's kind, which the check leaves out, and only the call reads the lens_kind node it names",
	"api.nearCopyRefusal": "the near-copy gate searches the project in a read of its own, which the call alone makes",
	"api.parentStatusConflictOf": "each step of a status change checks the parent-status rule on what the steps before it wrote, which " +
		"only the call writes",
	"api.refuseBoardRank": "a close plans its move on the board only after statements the check cannot read, so only the call decides " +
		"whether the plan refuses the move",
	"api.refuseCheckProvedByCI": "the call rechecks CI eligibility and supersession under its owner locks; an unpinned check no approved " +
		"Verification holds supplies its live ci_check only at the call, and the listener's record or a custom CI reader's absence decision precedes the recheck",
	"api.server.prepareResultCarry": "the ci_check and subject of an unpinned check that no approved Verification version holds are live attributes " +
		"read through the document service only at the call, and decide whether a CI or live-system check may be carried",
	"api.refuseResultOnClosedIssue": "a carry whose live check attributes the judge cannot read reaches its closed-issue check after " +
		"prepareResultCarry, which only the call decides for that unpinned check",
	"api.refuseClosed": "it refuses a closed owner as the write's own lock of the owner reads it (ownerStatus), and the setter's repeat is " +
		"a no-op only where it sends the reason the ask holds, which the step leaves out",
	"api.refuseMissingNegativeControl": "the judge reaches this input predicate after its earlier live-check, outside CI or GitHub " +
		"decision; a carry also copies its negative control only after prepareResultCarry, whose live-check rules only the call reads for an unpinned check",
	"api.replierRefusal": "the attempt names another session, and only the Envoy listener says at the call whether this one holds the " +
		"message's role or replaced that session",
	"api.resultRetractionRefusal": "the caller retracted this result, and only the reason the call names says whether it repeats that " +
		"retraction",
	"api.server.confirmCloseCheckRead": "once the call has read the close's check results on its own pool, it reads the close's basis, " +
		"inputs, deploys, default branches and commit answers again after the issue's documents settle (in writeIssueAttempt's transaction, " +
		"or on the status change's pool before its steps), and refuses 409 ISSUE_CLOSE_BASIS_CHANGED " +
		"where the basis moved between the call's two reads, which only the call compares (a basis the close itself proposes is refused " +
		"before, by startCloseCheckRead, which the judge reaches); a read that changed makes the call read the checks again, and the write " +
		"answers 503 ISSUE_CHECKS_CHANGED (closeCheckInputsChanged) once its attempts are spent; after its own writes writeIssueAttempt reads the " +
		"inputs once more (recheckCloseBasis), whose one refusal of the same code the site stop of writeIssueAttempt holds",
	"api.server.recordNewDeploy": "GitHub answers whether the repository holds the commit, which only the call asks, before the recorder " +
		"takes the deploy-program lock and compares the newest deploy under that lock; the judge shares the earlier input and recorder-grant predicates",
	"api.server.recordResultUnderOwnerLocks": "it records the result under the owner locks of the recording issue and the check's issue and " +
		"refuses by what it reads under them, which only the call takes",
	"api.server.refuseResultScreenshots": "it reads the image documents the screenshots name as the write's transaction holds them, which " +
		"only the call reads",
	"api.server.resultCISubject": "an unpinned check no approved Verification holds supplies its ci_check and ci_repo through the live document " +
		"service only at the call; those attributes decide whether and in which repository the call selects a CI subject",
	"api.server.requireEventCIAbsence": "an unpinned check no approved Verification holds supplies its live ci_check and ci_repo only at the call; " +
		"for a pinned or approved check, only a genuinely custom CI reader's record is read outside the capability transaction, while a " +
		"StoreReader's record and the CI map are read on that transaction",
	"api.server.requireListenerCIAbsence": "an unpinned check no approved Verification holds supplies its live ci_check and ci_repo only at the call; " +
		"for a pinned or approved check, the judge shares ciRecordReadInput's no-bucket, invalid-repository and no-pull-request preconditions. " +
		"Only the call reads the listener's CI record, on which the remaining CI map and selection decisions depend",
	"api.refuseSupersededCIResult": "the call checks stored supersession after the unpinned live-check, listener-record or custom-reader " +
		"decision at which that step stopped; a pinned or approved check's database-only path shares this predicate on its transaction",
	"api.server.refuseUnknownCommit": "GitHub answers whether a repository holds the result's commit, which only the call asks",
	"api.specFormMarkdown": "it reads the markdown of the version the write itself queued (docs.QueuedVersionMarkdown), or stored, which " +
		"only the call's transaction holds",
	"api.specFormRefusal.heldFrom": "it narrows the spec-form refusal to what the reader may see, of the findings the write's own documents " +
		"give, which only the call writes",
	"api.specFormResult.refusal": "it refuses by the spec form's findings over the documents as the write leaves them, which only the call " +
		"writes",
	"api.suggestionMarkRefusal": "the anchor's mark is found in the live document, which only the call itself reads",
	"api.storedCheckVersionTree": "it reads the stored Verification version a check result was recorded against, as the close's read of " +
		"its check results reaches it on the call's own pool (readIssueChecks), which only the call reads",
	"cievents.Serving": "it reads which CI lane serves the close's check results (ci_lane_serving), as the close's read of its checks' CI " +
		"evidence reaches it on the call's own pool, which only the call reads",
	"api.server.readLineWordsAndCIServing": "it reads the project keys and CI serving selection as the close's check results read GitHub-derived " +
		"state on the call's own pool after closeChecksAtCall; its SELECT's FROM is ci_lane_serving, a view that selects one scalar coalesce with " +
		"no outer FROM (20261223055238_ci_lane_controls.up.sql), so no input or stored control state makes it answer no row",
	"versions.Text": "the close with no approved Verification reads the live document service before stored result annotations read the " +
		"selected plan's version; the approved branch reads that version on the capability transaction before its outside-state boundary",
	"versions.Stored.Tree": "the close with no approved Verification reads the live document service before stored result annotations parse " +
		"the selected plan; the approved branch parses that plan on the capability transaction before its outside-state boundary",
	"docs.CarryUploadedApproval": "it carries the newest approval onto the version the upload itself queues, read in the write's " +
		"transaction, which only the call writes",
	"docs.Ledger.Commit": "it runs the writes the write's own transaction queued and their after-write checks, which only the call queues",
	"docs.Ledger.CommitReading": "it runs the writes the write's own transaction queued, their after-write checks and the read it is " +
		"handed after them, which only the call queues",
	"docs.MoveApprovalAsk": "it moves the open approval ask onto the version the write itself makes, which only the call writes",
	"docs.ScanArtifact":    "it decodes the document row the write's own statement answers, which only the call reads",
	"docs.ReadStoredVersion": "it parses the stored Verification version a check result was recorded against, which only the call's read " +
		"of the close's check results reads",
	"docs.Service.AcceptSuggestion": "the suggestion's replacement is applied to the live document, which only the call itself writes",
	"docs.Service.ApplyOps": "the document service holds the precondition to the live document's tokens and finds each op's anchor in " +
		"it, which only the call itself reads",
	"docs.Service.JoinWrite": "it joins the document's live write, which refuses while the service shuts the document down, and only the " +
		"call joins it",
	"docs.Service.KeepAskBlockInStep": "a block ask's state is written into its :::ask block in the live document, which only the call " +
		"itself writes",
	"docs.Service.MarkQuote": "the anchor's quote is marked in the live document, which only the call itself writes",
	"docs.Service.NamedVersion": "it names the version of the live text under the owner's lock, and refuses a closed or retired owner as " +
		"that lock reads it, which only the call takes",
	"docs.Service.ProjectMark": "the thread's margin record is projected into the live document, which only the call itself writes",
	"docs.Service.RejectDeletedCommentSuggestion": "the pending suggestion is rejected out of the live document, which only the call itself " +
		"writes",
	"docs.Service.RejectSuggestion": "the suggestion's mark is taken out of the live document, which only the call itself writes",
	"docs.Service.SetAskBlockText": "a block ask's wording is written into its :::ask block by the document service, which only the call " +
		"itself writes",
	"docs.Service.SettleVersion": "it settles a version of the live text and its authors as the write leaves them, which only the call " +
		"writes",
	"docs.Service.SnapshotVersion": "it snapshots a version of the live text as the write leaves it, which only the call writes",
	"docs.Service.SuggestionKind": "it reads the suggestion mark's kind from the live document as the write holds it, which only the call " +
		"reads",
	"docs.Service.Text": "it reads the check document's live text through the document service, which only the call reads",
	"docs.Service.TextWithBlocks": "it reads the check document's live text and blocks through the document service, which only the call " +
		"reads",
	"docs.Service.VerifyMark": "the anchor's mark is found in the live document, which only the call itself reads",
	"docs.Service.WriteIssueAskStates": "a close or a reopen writes the state of the issue's asks into its documents, which only the write " +
		"loads",
	"docs.WriteDocumentText": "the document service writes the spec or the upload's text, which the check does not send, into the live " +
		"document, which only the call itself writes",
	"graphstore.InvalidPointerError.NamedAt": "the node the lens stands on is reserved for its author, and the store's write refuses a " +
		"lens wider than it, which only the call writes",
	"graphstore.QueueCaused": "it queues the write's graph tuples and checks their pointers against the nodes the write itself queues, " +
		"which only the call writes",
	"graphstore.Write": "the node the lens stands on is reserved for its author, and the store's write refuses a lens wider than it, which " +
		"only the call writes",
	"pmdoc.ParseRendering": "it parses the check document's live text, which only the call reads through the document service",
	"pmdoc.RenderWithBlockOffsets": "it renders the Verification tree the close's read of its check results compares, which only the call " +
		"reads",
	"refs.IssueDescendants": "it reads the issue tree under the root in the write's own transaction, after the write's own changes, which " +
		"only the call reads",
	"specform.ExtractStoredDocument": "it extracts the spec form from the version text the write itself stores, which only the call reads",
}
