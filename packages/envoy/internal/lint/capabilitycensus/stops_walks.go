package capabilitycensus

// The census's tables of what its walks pass in the server's closure: what main wires in
// (DepsFields, MainHashes, Implementers), the test seams, the batch callbacks and the
// request-scoped types, the tables no statement deletes from and the deletes of a table named at
// run time, what the walk of the capability route's writes passes (Resolution, OutboundReads,
// ResolutionCalls, AtCut, BuiltReads, Calls), and the rules each at-call names (AtCalls).

// depsFields are the func-typed fields whose functions main wires in (Census.DepsFields), each
// with what the write does with its error and its results, as main's implementation reads.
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
	"outbox.Deps.Listen": "startupState.startOutbox (cmd/dispatch/startup_outbox.go) stores database.Pool.Listener, which obtains a " +
		"hijacked connection from its separate LISTEN pool; outbox.listen passes it to pglisten.Listener, which logs dial failures and " +
		"redials after backoff without refusing an API write",
	"pglisten.Hub.Dial": "startupState.buildAppContext (cmd/dispatch/startup_application.go) stores a literal calling " +
		"database.Pool.Dedicated with docs.ListenerApplicationPrefix+startup.documentService.ProcessID() for the shared hub's named " +
		"LISTEN connection; pglisten.Listener logs dial failures and redials after backoff without refusing an API write",
}

// Pin the startup writers so a changed callback cannot retain an unchecked depsFields reason.
var mainHashes = map[string]string{
	"agentloop.Endpoint.Token":               "28c029a555e67594",
	"api.Deps.ResolveWriteDestinations":      "ef75a7a20d1dcffa",
	"api.Deps.BeforeDeliveryCommit":          "657d79afa72cff47",
	"api.DepsInput.ResultsGitHubTokenSource": "9192c9a2f3f32385",
	"ciphertoken.Options.Address":            "eecc7d8556da72d2",
	"outbox.Deps.Listen":                     "7af09510f0611c41",
	"pglisten.Hub.Dial":                      "ef75a7a20d1dcffa",
}

// implementers lists, for each interface of the module whose values an assertion of any or of
// error makes, or only main makes, the types whose method of it runs something a rule reads
// (Census.Implementers), which the pass of cmd/dispatch checks over the server's whole program:
// none, for each interface an assertion makes values of; for identity.Refresher, the
// *oidc.CodeFlow main hands identity.Membership as its SignIn (requestIdentityFor,
// cmd/dispatch/signin.go), whose Refresh is the resolution's own renewal (Census.ResolutionCalls).
var implementers = map[string][]string{
	"events.ownerClosedAtPayload":     nil,
	"events.ownerLastSeqPayload":      nil,
	"events.ownerRankRevisionPayload": nil,
	"graphstore.Attributes":           nil,
	"identity.Refresher":              {"oidc.CodeFlow"},
	"redact.Printable":                nil,
	"refs.Pending":                    nil,
}

// testSeams are the server closure's test seams (Census.Seams): each func-typed variable or field
// that only test code sets, its package's test files or a setter only tests call, directly or
// through the field a constructor copies it from. The census checks each entry at every head: one
// that a non-test file of the closure stores, or that a function its program calls sets, is
// reported.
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
	"docs.Service.awaitingRetirement":              "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeAwarenessAnswerRecord":     "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeAwarenessResolve":          "only test files of internal/dispatch/docs set it",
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
	"oidc.lazyOptions.arm":                         "only WithWaitArm sets it, and no package of api's non-test import closure calls that: tests, the helpers ciphertest and identitytest and the broker's identity/kubernetes do; the fields copied from it are read through their writes",
	"pglisten.Hub.backoff":                         "only test files of internal/pglisten set it",
	"pglisten.Hub.disconnected":                    "only OnDisconnected sets it, and only tests call that",
	"pmdoc.blockIDGenerator.mint":                  "only SetBlockIDGenerator sets it, and only tests call that",
	"pmdoc.readBackObserver":                       "only test files of internal/dispatch/pmdoc set it",
	"refs.countStatementKey{}":                     "only WithCountStatement stores it, and only tests call that",
}

// batchCallbacks are the fields that hold a batch's statement callbacks (Census.BatchCallbacks).
var batchCallbacks = map[string]string{
	"store.cutStatement.fn": "bindBatch copies it from the queued query of the batch that SendBatch sends under a cut, so cutBatchResults.Close " +
		"runs the callbacks that batch's own queue calls stored (pgx.QueuedQuery.Fn: store.Queued.Exec's and Query's literals, store.QueueExec's) " +
		"and no other batch's",
}

// requestScoped are the types whose values only the run that makes one holds
// (Census.RequestScoped).
var requestScoped = map[string]string{
	"docs.Ledger": "every Ledger is made for one transaction (queueWrites, Service.Join and joinAtOnce in ledger.go, and the own-transaction " +
		"writers of service.go and settlement.go) and committed or discarded with it; the two types that hold one, settlement and " +
		"blockWriteReads, are request-scoped too",
	"docs.settlement":      "Service.settleRoomWithin makes one for each settlement it runs (settlement.go) and drops it when that settlement ends",
	"docs.blockWriteReads": "readAheadOfBlockWrite makes one for the block write it reads ahead of (ask_roll_window.go), whose caller drops it with that write",
}

// undeletedTables are the tables no statement of the module deletes a row of, with the stops and
// the verdict-matrix states that lean on it (Census.Undeleted).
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

// unreadDeletes are the functions of the module that delete or truncate rows of a table they name
// at run time (Census.UnreadDeletes).
var unreadDeletes = map[string]UnreadDelete{
	"refs.ItemIndexing.queueBlockRefs": {Reason: "its table is the refs table of an item kind's tables (ItemKind.tables: comment_block_refs, " +
		"message_block_refs or ask_block_refs), which planItemBlocks gives the indexing",
		Code: map[string]string{
			"refs.ItemIndexing.queueBlockRefs": "7708703f4afaf46f",
			"refs.ItemKind.tables":             "2a3019e2d8f7b363",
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

// resolutionWrites are the caller resolution's writes (Census.Resolution), as the trace test of
// package api lists them (callerResolutionWrites, capability_check_test.go): a token's use, a
// broker caller's spent proof and its session's tie to its person (access.TieSession, whose one
// statement takes the person's shared owner lock and announces a tie it writes), a signed-in
// person's own row, and the end of a lapsed sign-in, whose transaction
// (PgPeopleStore.EndSubject) locks the person's row, advances its sessions' generation and forgets
// its confirmation.
var resolutionWrites = []ResolutionWrite{
	{Site: SiteKey{Function: "api.server.lookUpPersonalToken", Form: "Exec", Ordinal: 1}, Table: "agent_read_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "api.server.lookUpPersonalToken", Form: "Exec", Ordinal: 1}, Table: "agent_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "access.TieSession", Form: "QueryRow", Ordinal: 1}, Table: "session_owners", Columns: []string{"login", "session_id"}},
	{Site: SiteKey{Function: "dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed", Form: "QueryRow", Ordinal: 1}, Table: "dpop_proofs",
		Columns: []string{"expires_at", "htu", "jti"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Record", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"email"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Confirm", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.ConfirmSubject", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.End", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgSessionStore.RevokeSessions", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Begin", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "QueryRow", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Exec", Ordinal: 2}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Commit", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Rollback", Ordinal: 1}},
}

// resolutionTriggers name the triggers, the rules and the child tables the migrations leave that
// run where a write of resolutionWrites runs (Census.Triggers).
var resolutionTriggers = map[string]Trigger{
	"trigger people.people_signin_epoch_advance": {Code: "9240371e4dcd8cac",
		Reason: "it fires before an update that writes signed_in_at or signin_epoch, which no entry of resolutionWrites writes, and only sets NEW.signin_epoch, " +
			"a column of the row the update writes, to one past OLD.signin_epoch (20261208222018_browser_principals.up.sql)"},
}

// outboundReads are the outbound calls the walk of the capability route's writes passes, each with
// why it changes nothing where it goes (Census.OutboundReads).
var outboundReads = map[string]string{
	"ciphertoken.Verifier.introspect": "it reads Dispatch's own projected account token (Options.Account, ciphertoken.AccountToken, a file read; " +
		"cmd/dispatch/startup_auth.go) and POSTs the presented token to the secrets broker's introspection endpoint (introspect.go), which answers " +
		"the token's state and changes nothing",
	"oidc.Keys.read": "it GETs the issuer's JSON Web Key Set at the Keys' jwksURI with its HTTPClient, a plain &http.Client{} (keysWithArm, keys.go; " +
		"no caller replaces it), and parses the set it answers into the keys Key selects from, changing nothing",
}

// resolutionCalls are the caller resolution's own calls the walk passes on the walk from the
// capability route's handler alone (Census.ResolutionCalls).
var resolutionCalls = map[string]string{
	"oidc.CodeFlow.Refresh": "the browser sign-in's renewal: identity.Membership.refresh redeems the person's refresh token at the identity " +
		"provider for new tokens (codeflow.go), which the resolution of every request's caller may do and no judge does",
}

// atCut are the functions only a context that carries a cut runs, which the walk of the capability
// route's writes passes (Census.AtCut).
var atCut = map[string]string{
	cutEnd: "it rolls back the read-only transaction store.Pool opens of its own for a statement at a cut (BeginTx(ctx, readAtCut), " +
		"pool_cut.go:73, :96, :109, :128), which Query, QueryRow, Exec and SendBatch open only where asof.CutFrom finds a cut on the " +
		"context (pool.go:1111, :1167, :1178, :1239). No cut reaches the capability route's context: asof.WithCut's one non-test caller " +
		"is pastAnswer.serve (as_of_answer.go:80), which only serveAtCut runs, and asOfGate calls serveAtCut (server.go:2432, :2492) only " +
		"for a row whose Read.AsOf is asOfAnswers (server.go:2426); for any other it puts no cut there. The capability route's row sets " +
		"no Read (asOfUnset)",
}

// builtReads are the statements the walk of the capability route's writes reaches whose SQL is
// built at run time, each with why every text it builds only reads (Census.BuiltReads).
var builtReads = map[SiteKey]BuiltRead{
	{Function: "api.documentRefKey", Form: "QueryRow", Ordinal: 1}: {Code: "",
		Reason: "it reads the ref_key of one document: a select of artifacts by id, and for a viewer that is not the server's that select narrowed by " +
			"access.DocumentClause over the row (items.go), which ProjectClause, PartyClause, SessionClause and SessionContentClause write from constants " +
			"and the viewer parameter's name (access.go)"},
	{Function: "refs.readItemState", Form: "QueryRow", Ordinal: 1}: {Code: "983d0723d617b1be",
		Reason: "it reads the item's state row: a select over the item's table and its block state table (itemStateStatement), whose names the fields of " +
			"itemTables give, which ItemKind.tables sets from constants alone (item_blocks.go)"},
	{Function: "refs.storedItemBlocks", Form: "Query", Ordinal: 1}: {Code: "fe0fa0969e11de31",
		Reason: "it reads every block the item held: a select over the item's blocks table (storedItemBlocksStatement), named by itemTables.blocks and " +
			"itemTables.item, constants of ItemKind.tables (item_blocks.go)"},
	{Function: "refs.heldItemBlockLinks", Form: "Query", Ordinal: 1}: {Code: "a9dee6cf4945b353",
		Reason: "it reads the mentions the item's blocks hold: a select over its refs table (heldItemBlockLinksQuery), named by itemTables.refs and " +
			"itemTables.item, constants of ItemKind.tables, and for an ask a select of ask_block_refs and refs (item_blocks.go)"},
	{Function: "api.server.loadIssueWithProgress", Form: "QueryRow", Ordinal: 1}: {Code: "f5e7b9b38554b4f1",
		Reason: "it reads one issue with its progress: the select issueRowSelect writes over the issue, its advances, components, repository and " +
			"priority terms (issue_queries.go). asof.sqlList quotes each event type of a package-level slice of constants as a string literal, and " +
			"inboxsql.DocumentRolePredicate adds a dot to its alias, a constant each caller hands it (inboxsql.AliasedVerificationRole and " +
			"aliasedPlanRole hand \"a\"), so the text is a select whatever those two leaves hold",
		Leaves: []string{sqlListLeaf, documentRoleAliasLeaf}},
	{Function: "events.OpenedEventIDs", Form: "Query", Ordinal: 1}: {Code: "24d7946552e859bb",
		Reason: openedEventIDsRead, Leaves: []string{sqlListLeaf, cutLiteralLeaf}},
	{Function: "events.QueueOpenedEventIDs", Form: "Queue", Ordinal: 1}: {Code: "09a596e2130056b4",
		Reason: openedEventIDsRead, Leaves: []string{sqlListLeaf, cutLiteralLeaf}},
	{Function: "api.queueApprovalFacts", Form: "Queue", Ordinal: 2}: {Code: "33347dd1b5363ab5",
		Reason: "at a cut, it reads the open approval requests of the documents: the select inboxsql.OpenApprovalAsksAtCutFor writes, which " +
			"openApprovalAsksAtCutStatement holds (reviews.go), or inboxsql.GateOpenAsksAtCut, that select after GateArtifactsTerms (gates.go). " +
			"asof.sqlList quotes the event types of a slice of constants, and inboxsql.DocumentRolePredicate adds a dot to its alias, a constant " +
			"each caller hands it, so the text is a select whatever those leaves hold",
		Leaves: []string{sqlListLeaf, documentRoleAliasLeaf}},
	{Function: "api.queueApprovalFacts", Form: "Queue", Ordinal: 3}: {Code: "0293c15eaa57a7b0",
		Reason: "it reads the open approval requests of the documents: the select inboxsql.OpenApprovalAsksFor writes, which " +
			"openApprovalAsksStatement holds (reviews.go), or inboxsql.GateOpenAsks, that select after GateArtifactsTerms (gates.go). " +
			"inboxsql.DocumentRolePredicate adds a dot to its alias, a constant each caller hands it, so the text is a select whatever that leaf holds",
		Leaves: []string{documentRoleAliasLeaf}},
	{Function: "api.queryAskReads", Form: "Query", Ordinal: 1}: {Code: "da1a7a127d7e846e",
		Reason: "it reads the asks of an issue, a document or a thread page: the select of inboxsql.AskReadColumns from inboxsql.AskReadFrom " +
			"(inbox/inboxsql/asks.go) each listIssueAsksQuery and listArtifactAsksQuery variable (asks.go), the open and answered ones with " +
			"asks.NodeStateOf's state, and askThreadRowsQuery (thread_pages.go) hold. asks.answerKindsList quotes each answer kind AnswerKinds " +
			"names, a list of constants, so the text is a select whatever that leaf holds",
		Leaves: []string{"strings.Join of a slice that is no literal in " + dispatchPath + "/asks.answerKindsList"}},
	{Function: "refs.QueueAskBacklinkCounts", Form: "Queue", Ordinal: 1}: {Code: "b6300b375a908a09",
		Reason: "it counts the edges into each asked ask: a select of the count backlink_counts stores for each ask whose row is exact, and, behind a " +
			"filter on the stored rows, the live count backlinkCountStatement builds for every other (keptAskCountStatementWith, kept_counts.go), a " +
			"select of to_id, count(*) over the union of the arms backlinkTargetArms builds (backlinkCountSQL), each a select backlinkArm.sql or " +
			"backlinkTarget.readOnce writes, whose code the entry pins (backlink_counts.go). A test's rewrite, which WithCountStatement alone puts in a " +
			"context, may replace the live statement, and no non-test file calls it. The stored select's where clause joins the checks " +
			"keptAskCountStatementWith appends with and: its own predicates, the definition's hex digest in quotes (keptAskCountDefinition) and " +
			"the storage identity keptCountStorage selects; its select list adds keptReaderCount's parts, each a coalesce of the row's delta at a " +
			"key's position (part); for several asks strings.ReplaceAll puts a sub-select of the missing asks where the live statement binds " +
			"any($1); and the pending rows' expansion (keptPendingReach, kept_counts_worker.go) joins with union all the selects it lists and " +
			"those it builds from each item kind's tables, constants of ItemKind.tables. So the text is a select whatever those leaves hold",
		Functions: []string{dispatchPath + "/refs.backlinkArm.sql", dispatchPath + "/refs.backlinkTarget.readOnce"},
		Leaves: []string{"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.backlinkCountSQL",
			"the call rewrite in " + dispatchPath + "/refs.backlinkCountStatement",
			"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.keptAskCountStatementWith",
			"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.keptPendingReach",
			"the call part in " + dispatchPath + "/refs.keptReaderCount",
			"the call strings.ReplaceAll in " + dispatchPath + "/refs.keptAskCountStatementWith"},
		Uncalled: []string{dispatchPath + "/refs.WithCountStatement"}},
	{Function: "store.argumentReleaser.TraceRelease", Form: "Exec", Ordinal: 1}: {Code: "2183aad5b08b490b",
		Reason: "pgxpool runs the pool's release tracer at each release of a connection, the check's own among them: on a connection a statement " +
			"with large arguments marked, it sends the select overwriteArguments writes into a strings.Builder, of the cardinality of an array of " +
			"as many int parameters as the mark counts, each NULL, from constants and strconv.Itoa of each parameter's number (large_arguments.go), " +
			"so the text is a select whatever the count",
		Leaves: []string{"the call sql.String in " + dispatchPath + "/store.overwriteArguments"}},
}

// The leaves builtReads' entries name, as the census words them, and the reason the two reads of
// an ask's opening events share.
const (
	dispatchPath          = "github.com/sjawhar/envoy/internal/dispatch"
	sqlListLeaf           = "strings.Join of a slice that is no literal in " + dispatchPath + "/asof.sqlList"
	documentRoleAliasLeaf = "the parameter alias, which the body assigns in " + dispatchPath + "/inbox/inboxsql.DocumentRolePredicate"
	cutLiteralLeaf        = "the call c.t.Format in " + dispatchPath + "/asof.Cut.String"
	openedEventIDsRead    = "it reads the lowest event id of each ask's opening events at the cut: a select over asof.AskEventsAtCut (identity.go). " +
		"Cut.Literal formats a time as a quoted timestamp (asof.go), and asof.sqlList quotes the event types of a slice of constants, so the " +
		"text is a select whatever the cut"
)

// parentStatusRuleMethod is why the walk follows a call of a method of ParentStatusRule into it.
const parentStatusRuleMethod = "ParentStatusRule is a struct of package api (parent_status_rule.go), so the call runs its own method"

// identityCacheMethod is why the walk follows a call of a method of Deps.IdentityCache into it.
const identityCacheMethod = "IdentityCache is a *identity.Cache, a struct, which main builds on the real clock (identity.NewCache(clock.Real()), " +
	"cmd/dispatch/startup_services.go) and NewDeps keeps, so the call runs its own method"

// depsCalls are the calls of a Deps field the walk of the capability route's writes passes, each
// a read or followed into the implementations main wires in (Census.Calls).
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
	{Function: "api.server.brokerTokenActor", Form: "Verify", Ordinal: 1}: {
		Followed: []string{"ciphertoken.Verifier.Verify"},
		Reason:   "BrokerTokens is a *ciphertoken.Verifier, a struct, which main wires in (cmd/dispatch/startup_services.go), so the call runs its Verify",
	},
	{Function: "api.server.brokerTokenActor", Form: "RetryAfter", Ordinal: 1}: {
		Read:   true,
		Reason: "ciphertoken.Verifier.RetryAfter answers the interval of its address limit (ratelimit.Keyed.Every), read under an in-process lock",
	},
	{Function: "api.server.serviceTokenActor", Form: "Verify", Ordinal: 1}: {
		Followed: []string{"oidc.VerifierSet.Verify"},
		Reason: "main wires the *oidc.VerifierSet serviceTokenVerifier builds (cmd/dispatch/startup_auth.go), or none, so the call runs " +
			"oidc.VerifierSet.Verify",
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
	{Function: "api.server.judgeIssueStatusChange", Form: "reach", Ordinal: 1}: {
		Followed: []string{"api.ParentStatusRule.reach"}, Reason: parentStatusRuleMethod,
	},
	{Function: "api.server.judgeIssueStatusChange", Form: "On", Ordinal: 1}: {
		Followed: []string{"api.ParentStatusRule.On"}, Reason: parentStatusRuleMethod,
	},
	{Function: "api.server.authorizeChildStatus", Form: "holds", Ordinal: 1}: {
		Followed: []string{"api.ParentStatusRule.holds"}, Reason: parentStatusRuleMethod,
	},
	{Function: "api.server.patchStatusRights", Form: "holds", Ordinal: 1}: {
		Followed: []string{"api.ParentStatusRule.holds"}, Reason: parentStatusRuleMethod,
	},
}

// atCalls are the rules each ruleAtCallOf call of package api names at-call (Census.AtCalls).
var atCalls = map[SiteKey][]string{
	// A block ask's reword commits its block's text, and that version's carry (specFormCarry).
	{Function: "api.server.judgeAskReword", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.SetAskBlockText", "docs.Ledger.Commit",
		"docs.Ledger.CommitReading"}, specFormCarry...),
	// A transition commits a block ask's block, whose version's carry runs beneath KeepAskBlockInStep.
	{Function: "api.blockStateAtCall", Form: atCallForm, Ordinal: 1}:            {"docs.Service.KeepAskBlockInStep", "docs.Ledger.Commit", "docs.Ledger.CommitReading"},
	{Function: "api.server.judgeAskSetterAtCall", Form: atCallForm, Ordinal: 1}: {"api.askStateRefusal"},
	{Function: "api.askOwnerAtCall", Form: atCallForm, Ordinal: 1}:              {"api.refuseClosed"},
	{Function: "api.askOwnerAtCall", Form: atCallForm, Ordinal: 2}:              {"api.artifactDeletedError"},
	// The version a delete writes once its reject took a pending insert's words out, that version's
	// carry (specFormCarry), its commit and its block index (commitArtifactVersionEvent).
	{Function: "api.server.judgeCommentDelete", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.RejectDeletedCommentSuggestion",
		"docs.Service.SettleVersion", "docs.Ledger.Commit", "graphstore.QueueCaused"}, specFormCarry...),
	// The accepted suggestion's named version, its carry (specFormCarry), its block index
	// (commitArtifactVersionEvent) and its commit; an accept and a reject read the suggestion's kind
	// from the live document.
	{Function: "api.server.judgeCommentState", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.AcceptSuggestion", "docs.Service.NamedVersion",
		"graphstore.QueueCaused", "docs.Ledger.Commit", "docs.Service.SuggestionKind"}, specFormCarry...),
	{Function: "api.server.judgeCommentState", Form: atCallForm, Ordinal: 2}: {"docs.Service.RejectSuggestion", "docs.Ledger.Commit", "docs.Service.SuggestionKind"},
	// The margin record's commit, its version's carry (specFormCarry), and its read of the
	// suggestion's kind (projectThreadMark).
	{Function: "api.projectMarkAtCall", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.ProjectMark", "docs.Ledger.Commit",
		"docs.Ledger.CommitReading", "docs.Service.SuggestionKind"}, specFormCarry...),
	{Function: "api.anchorDocumentAtCall", Form: atCallForm, Ordinal: 1}: {"api.commentAnchorDocument"},
	// An anchor's snapshot follows its quote's mark, and the join of its write and its snapshot
	// follow the mark it names (resolveAnchor), each with the snapshot's carry (specFormCarry), commit
	// and block index (commitArtifactVersionEvent); a new comment reads its suggestion's kind past
	// either, and a suggestion's at-call (suggestionMarkRefusal) is met before that read and the block
	// index.
	{Function: "api.server.anchorAtCall", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.MarkQuote", "docs.Service.SnapshotVersion",
		"docs.Ledger.Commit", "docs.Ledger.CommitReading", "graphstore.QueueCaused", "docs.Service.SuggestionKind"}, specFormCarry...),
	{Function: "api.server.anchorAtCall", Form: atCallForm, Ordinal: 2}: {"api.suggestionMarkRefusal", "graphstore.QueueCaused", "docs.Service.SuggestionKind"},
	{Function: "api.server.anchorAtCall", Form: atCallForm, Ordinal: 3}: append([]string{"docs.Service.VerifyMark", "docs.Service.JoinWrite",
		"docs.Service.SnapshotVersion", "docs.Ledger.Commit", "docs.Ledger.CommitReading", "graphstore.QueueCaused", "docs.Service.SuggestionKind"},
		specFormCarry...),
	// The edit's named version, its carry (specFormCarry), its snapshot, the commit of its document
	// writes and the version's block index under its event.
	{Function: "api.server.judgeDocumentEdit", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.ApplyOps",
		"docs.Service.NamedVersion", "docs.Service.SnapshotVersion", "docs.Ledger.Commit", "graphstore.QueueCaused"}, specFormCarry...),
	{Function: "api.server.judgeDocumentEdit", Form: atCallForm, Ordinal: 2}: append([]string{"docs.Service.ApplyOps",
		"docs.Service.NamedVersion", "docs.Service.SnapshotVersion", "docs.Ledger.Commit", "graphstore.QueueCaused"}, specFormCarry...),
	{Function: "api.parentWaitPathAtCall", Form: atCallForm, Ordinal: 1}: {"api.assertNoWaitPath"},
	{Function: "api.closeMoveAtCall", Form: atCallForm, Ordinal: 1}:      {"api.refuseBoardRank"},
	// A close's and a reopen's ask-state writes, their commit, and the form of The Spec their
	// version's carry judges that version by (specFormCarry; the rest of it is held on PATCH
	// /api/v2/issues/{key} by issuePatchStops).
	{Function: "api.issueAskStatesAtCall", Form: atCallForm, Ordinal: 1}: {"docs.Service.WriteIssueAskStates", "docs.Ledger.Commit",
		"api.specFormResult.refusal", "api.specFormRefusal.heldFrom"},
	{Function: "api.server.judgeIssueStatusChange", Form: atCallForm, Ordinal: 1}: {"api.parentStatusConflictOf"},
	{Function: "api.server.judgeIssueCreate", Form: atCallForm, Ordinal: 1}:       {"api.nearCopyRefusal"},
	// The spec's whole-text write (its seed, version, task count and references), its commit, its
	// block index and the form of The Spec the write's carry judges its version by (specFormCarry).
	{Function: "api.server.judgeIssueCreateWrite", Form: atCallForm, Ordinal: 1}: append([]string{"docs.WriteDocumentText", "docs.Ledger.Commit",
		"graphstore.QueueCaused"}, specFormCarry...),
	{Function: "api.server.judgeIssueCreateWrite", Form: atCallForm, Ordinal: 2}: {"api.assertNoWaitPath"},
	{Function: "api.claimAtCall", Form: atCallForm, Ordinal: 1}:                  {"api.claimBlockedBy"},
	{Function: "api.server.judgeMessageReply", Form: atCallForm, Ordinal: 1}:     {"api.replierRefusal"},
	{Function: "api.server.judgeResultRetraction", Form: atCallForm, Ordinal: 1}: {"api.resultRetractionRefusal"},
	// The live read of the check block's attributes the proof judges (checkBlockAttributes, through
	// the document service's read of the text and its parse), the record's rules, which its
	// handler runs only after refuseCheckProvedByCI, the negative control's, which it judges under
	// its locks (recordResultUnderOwnerLocks), and the row's insert.
	{Function: "api.server.judgeResultRecord", Form: atCallForm, Ordinal: 1}: {"api.refuseCheckProvedByCI",
		"docs.Service.Text", "docs.Service.TextWithBlocks", "pmdoc.ParseRendering",
		"api.server.refuseUnknownCommit", "api.issuesOpenForResult", "api.indexedCheckBlock", "api.server.recordResultUnderOwnerLocks",
		"api.refuseMissingNegativeControl", "api.server.refuseResultScreenshots", "api.insertCheckResult"},
	{Function: "api.server.judgeDeploy", Form: atCallForm, Ordinal: 1}:         {"api.server.recordDeploy"},
	{Function: "api.server.judgeProjectCreate", Form: atCallForm, Ordinal: 1}:  {"api.heldProjectKeyRefusal"},
	{Function: "api.server.judgeLensInvocation", Form: atCallForm, Ordinal: 1}: {"api.findWrittenNode"},
	{Function: "api.server.judgeLensInvocation", Form: atCallForm, Ordinal: 2}: {"api.lensKindNamed"},
	// The store's write refuses a lens triggered by one not invoked before it, which only the write
	// decides, and the handler names both lenses at their addresses (refusalNamed): NamedAt's copy is
	// the refusal graphstore.Write made, which the write meets after it.
	{Function: "api.server.judgeLensInvocation", Form: atCallForm, Ordinal: 3}: {"graphstore.Write", "graphstore.InvalidPointerError.NamedAt"},
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 1}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 2}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 3}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 4}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.blankUploadAtCall", Form: atCallForm, Ordinal: 1}:          {"api.blankUploadRefusal"},
	{Function: "api.blankUploadAtCall", Form: atCallForm, Ordinal: 2}:          {"api.blankUploadRefusal"},
	{Function: "api.blankUploadAtCall", Form: atCallForm, Ordinal: 3}:          {"api.blankUploadRefusal"},
	{Function: "api.server.judgeDelegatedWrite", Form: atCallForm, Ordinal: 1}: {"api.delegatedReplierRefusal"},
}

// specFormCarry are the work of the carry of a standing approval that a version write makes
// (docs.writeCarriedReview): its form gate (SpecForm.carryBreaksForm) judges that version, the one
// the write itself queues, by the form of The Spec, reading the approved texts and the issues under
// its root (whose read answers one row, issueDescendantsRow) and each document's row (readSpecForm's
// artifactMetadata). No read before the write holds that version, so only the write decides them,
// at-call.
var specFormCarry = []string{"api.SpecForm.approvedSpecTexts", "api.specFormMarkdown", "api.specFormResult.refusal", "api.specFormRefusal.heldFrom",
	"specform.ExtractStoredDocument", "refs.IssueDescendants", "docs.ScanArtifact"}

// afterUploadText are a document's work, which an upload reaches only after docs.WriteDocumentText:
// the commit of the text and its block index, the move and the carry of a replaced document's
// approval, the form of The Spec it is judged by (specFormCarry), with the read of the issues under
// its root, and the read of the written document's row its answer makes on the commit's
// transaction (loadArtifactRowByID).
var afterUploadText = append([]string{"docs.Ledger.CommitReading", "graphstore.QueueCaused", "docs.MoveApprovalAsk", "docs.CarryUploadedApproval"},
	specFormCarry...)
