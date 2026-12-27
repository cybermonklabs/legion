//go:build !race

package api

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"golang.org/x/tools/go/cfg"
)

var attemptReworkReasons = map[guardSite]string{
	{"api", "server.checkSourceAccess"}:             "Checks repository rights, takes an installation token, and reads the branch; none changes the repository before the source is saved.",
	{"api", "server.putUploadedFile"}:               "Put is keyed by the SHA-256 of the same uploaded bytes. It keeps the existing object without writing it again.",
	{"api", "server.resolveBroadcastSessions"}:      "Reads the named listener sessions and their current state before writing the broadcast.",
	{"api", "server.sendResolvedDelivery"}:          "A persisted delivery is sent after its message or comment has committed, using its stable delivery key at the listener.",
	{"api", "server.publishForRole"}:                "Publishes a persisted delivery on its role's topic, the branch of sendResolvedDelivery for a role kept for its holder: it runs after the message or comment has committed, under the delivery's stable idempotency key at the listener.",
	{"api", "server.sendSystemFrame"}:               "Sends the definition's side question only after its transaction committed, using the definition's stable frame key; the commit prevents another attempt.",
	{"api", "server.sideQuestionSession"}:           "Reads the listener's current session record and capabilities to decide whether it accepts a side question; the read changes no state.",
	{"api", "server.approveCredentialRecord"}:       "Dispatch relays the broker's only mutation. There is no subsequent Dispatch transaction that could restart the request.",
	{"api", "server.denyCredentialRecord"}:          "The broker alone decides the identified record and Dispatch only relays its answer; it runs no later transaction.",
	{"api", "server.lookupMachineCredential"}:       "Looks up a machine login by code without deciding it or granting credentials.",
	{"api", "server.dismissCredentialRecord"}:       "Dismisses one expired broker record and relays the answer without a subsequent Dispatch transaction.",
	{"api", "server.revokeCredentialGrant"}:         "The broker ends a grant by its ID. Dispatch relays the answer with no subsequent transaction.",
	{"api", "server.revokeMachineLogin"}:            "The broker ends a machine login by ID. Dispatch relays the answer with no subsequent transaction.",
	{"api", "server.revokeSignIn"}:                  "The broker ends one sign-in by ID. Dispatch relays the answer with no subsequent transaction.",
	{"api", "server.resolveDeliveryTarget"}:         "Reads the listener's role holder or session record; a later attempt needs the current target.",
	{"api", "server.fetchHolderLiveness"}:           "Reads current holder liveness before the claim transaction; it does not change the listener's record.",
	{"api", "server.lookUpRoleHolderReply"}:         "Reads a role holder and its successors; it does not send the reply.",
	{"api", "server.keptRoleHolder"}:                "Reads the session holding the role before the reply's transaction opens; the read changes nothing at the listener, and a later attempt needs the current holder.",
	{"api", "server.createSessionMove"}:             "Reads the listener's registry over HTTP before the write transaction begins; a repeat changes nothing there.",
	{"api", "server.sessionMoveRegistryOwner"}:      "Reads the listener's registry over HTTP before the write transaction begins; a repeat changes nothing there.",
	{"api", "server.embedQueryBounded"}:             "Computes a query vector; repeating the read does not write any Dispatch or model-service record.",
	{"api", "server.putDeliverySettings"}:           "Reads GitHub installation access before the settings write; it does not change the installation.",
	{"api", "server.unsubscribeSession"}:            "Reads current topics before the write, and removes the exact topics only after committing the pending-removal event.",
	{"api", "server.revokeCredentialGrantV2"}:       "The broker alone ends the identified grant. The v2 response shaping runs no later transaction.",
	{"api", "server.putCredentialRequestStateV2"}:   "The broker alone decides the identified credential record. Dispatch shapes its answer without a subsequent transaction.",
	{"api", "dismissCredentialRequestV2"}:           "The broker dismisses the identified expired record. Dispatch shapes its answer without a subsequent transaction.",
	{"api", "lookupMachineRecord"}:                  "Reads the machine login so the broker can check the approver's code; lookup does not decide it.",
	{"api", "server.lookupMachineLoginV2"}:          "Looks up a machine login by code without deciding it or granting credentials.",
	{"api", "server.revokeMachineLoginV2"}:          "The broker alone ends the identified machine login, and the handler runs no transaction after the answer.",
	{"api", "server.revokeSignInV2"}:                "The broker alone ends the identified sign-in, and the handler runs no transaction after the answer.",
	{"api", "server.publishQueuedMessage"}:          "Publishes the already committed message using its stable event deduplication key.",
	{"api", "server.writeNearCopyCheckApart"}:       "A row whose COMMIT got no answer may have landed, so it records the attempt durable and no new attempt follows it with a create under another row id; a write that failed before its COMMIT landed nothing, so the next attempt runs the gate again. A landed refusal answers its 409, and a created issue's row follows the create's commit, which made the attempt durable. A conflict of the row's own transaction is not the attempt's and starts no new attempt.",
	{"api", "server.logAgentStop"}:                  "Reads the session's plugin and version for the stop's log line; the read changes nothing at the listener, and the stop request's launch is recorded before it.",
	{"api", "server.settleIssueBeforeClose"}:        "Settles the issue's documents aside from the attempt before the close's transaction; a second attempt settles only what is still owed, and a room the settlement failed holds the next attempt until it has recovered.",
	{"api", "server.persistSuggestions"}:            "Runs after the source ask or issue write and any Going landing have committed, so prior durability already prevents a new attempt; detaches only ancillary write_suggestions storage off the gate connection while preserving the originating attempt's pre-send durability accounting.",
	{"api", "detachedFrom"}:                         "Derives the context of work the request hands off, and each caller records that work's launch on the attempt before the work starts (detached.Go, goReadWorker, the agent stop request), so no second attempt starts it.",
	{"agentstream", "NATS.requestControl"}:          "Sends a session's stop request only after waitForAgentStop recorded it as a launch on the attempt, so no later attempt sends it again.",
	{"architecture", "Importer.syncOnce"}:           "Reads the configured GitHub ref, tree and file bytes; it starts only in the recorded sync flight.",
	{"architecture", "Importer.resolve"}:            "Reads the repository installation and gets its short-lived read token for the recorded sync flight.",
	{"architecture", "Importer.mapAuthority"}:       "Reads the map repository's default branch from GitHub and keeps the answer per repository; it runs only in the recorded sync flight.",
	{"architecture", "Importer.readCIChecksMap"}:    "Reads the CI checks map's file bytes at the synced commit; it runs only in the recorded sync flight.",
	{"delivery", "repositoryRead"}:                  "Gets a read token for the repository whose commit will be checked; it does not mutate the repository.",
	{"delivery", "RepositoryHoldsCommit"}:           "Checks that a commit exists on GitHub before storing the Dispatch record that refers to it.",
	{"delivery", "readGitHubPage"}:                  "Reads a page of repository data; it neither changes the repository nor starts delivery.",
	{"delivery", "fetchAttributionFacts"}:           "Gets a token to read attribution facts from GitHub; it does not change the repository.",
	{"delivery", "fetchCommitMessages"}:             "Gets a token to read commit messages; the call does not write GitHub state.",
	{"delivery", "fetchCommitList"}:                 "Reads a pull request's commits from GitHub a page at a time; the read changes nothing at GitHub, and a later attempt reads them again.",
	{"delivery", "CommitMessageReads.compare"}:      "Reads the commits between two commits from GitHub and keeps the answer in memory for the other pull requests of the same read; it changes nothing at GitHub, and a later attempt reads them again.",
	{"delivery", "fetchCommitPullPayloads"}:         "Lists the pull requests that hold a commit; the read changes nothing at GitHub, and a later attempt reads the list again.",
	{"delivery", "installedForEvents"}:              "Reads whether the App is installed on the repository (GET /repos/{owner}/{repo}/installation with the App's JWT); the read changes nothing at GitHub, and the results routes run it only after their write committed.",
	{"delivery", "readThroughRowKey"}:               "Gets a repository installation token to read attribution facts before the close write; it does not mutate the repository.",
	{"delivery", "Attributor.readOwnRepository"}:    "Gets a repository installation token and reads the pull request before the close write; it does not mutate the repository.",
	{"delivery", "notifyDeployFanOut"}:              "Postgres sends this only when the transaction that recorded the deploy commits, which makes the attempt durable; a rollback sends none, and the fan-out worker reads the owed deploys from their rows.",
	{"embed", "EntraTokenSource.exchange"}:          "Exchanges the deployment's federated assertion for an Entra access token, a client-credentials grant that changes no Dispatch or Azure record; the source keeps the token until shortly before it expires, so asking again mostly reads that cache.",
	{"docs", "roomQueries.askRead"}:                 "Sends the query askMembers asks: peers flush only their still-pending updates or answer a read. A fresh query ID separates replies, and a peer that already flushed cannot append those updates again.",
	{"githuboauth", "Client.do"}:                    "Each call is an OAuth step of a person's GitHub link that a new attempt cannot repeat with effect: the completion exchanges its code and reads the account only after it took its pending flow in a committed transaction, and the unlink revokes only after its commit, each of which makes the attempt durable; a refresh is claimed at the connection's generations and its outcome written whatever the attempt does, so a later attempt reads the moved connection and refreshes nothing.",
	{"api", "testHookFanout.call"}:                  "The attempt records the fanout before sending a call; no second attempt can repeat a hook whose peers may have started it.",
	{"docs", "AnnounceDocumentRemoved"}:             "Postgres sends this only when the transaction that deleted the document commits; the deletion already makes the attempt durable.",
	{"docs", "Service.releaseConditionalEdit"}:      "Once-wrapped independent conditional-edit queue cleanup after edit or cancellation; detaches under its own bound to write this process's current queued count or delete its empty row, and a later attempt acquires and releases its own fresh slot.",
	{"legion", "settingWritten"}:                    "The notification is part of the transaction that deletes or changes the setting. A rollback sends none.",
	{"goingrun", "Create"}:                          "The notification is part of the attempt's transaction that records the queued run. Postgres delivers it only when that transaction commits, which makes the attempt durable; a rollback sends none.",
	{"goingrun", "endRun"}:                          "The notification is part of the attempt's transaction that appends the run's end frame. Postgres delivers it only when that transaction commits, which makes the attempt durable; a rollback sends none.",
	{"goingrun", "ResumePlan"}:                      "Updates the run state and clears its lease before sending NOTIFY on the caller's writing transaction. Postgres delivers it only when that transaction commits, which makes the attempt durable; a rollback sends none.",
	{"workflowstore", "PutPlan"}:                    "Postgres sends only after committing the newly appended plan facts; the append prevents a retry.",
	{"workflowstore", "putStep"}:                    "Postgres sends only after committing the newly appended run facts; the append prevents a retry.",
	{"routes", "router.apiGithubRest"}:              "The proxy sends only GET requests to GitHub and dispatches no write there.",
	{"routes", "router.forwardRUM"}:                 "Sends one browser RUM batch to the configured intake and opens no transaction, so no conflict starts a second attempt that would send it again.",
	{"specresults", "Repository.installationToken"}: "Gets the repository token for reading CI evidence, without changing the check or commit.",
	{"specresults", "Reads.CheckRun"}:               "Reads the check run's immutable identity and latest state before recording its result.",
	{"specresults", "Reads.FilesAt"}:                "Reads the tree and files of the same commit to verify the result's evidence.",
	{"specresults", "Reads.workflowAt"}:             "Reads a workflow file at the recorded commit; it neither starts nor changes a workflow.",
	{"store", "AnnounceAccessChange"}:               "The notification is part of the transaction that changes what someone sees. Postgres delivers it only when that transaction commits, which makes the attempt durable; a rollback sends none.",
	{"store", "Store.InsertWritingCheckEvent"}:      "The audit insert is not the request's own write and must not make its attempt durable. rewriteAsk skips this attempt's own conflicts; every attempt that records a Rewrite request ends the request, so whether the row's COMMIT answered or not, no other attempt repeats its audit row.",
	{"store", "ExecLockWaitTag"}:                    "Sends on the caller's transaction the timeout save and lift, one lock-only statement and the restore; all of it ends with that transaction, and a new attempt takes the lock again in its own.",
	{guardModule + "agentloop", "run.ask"}:          "A Define's or a Rewrite's run calls it only after the request's transaction committed and its detached launch was recorded on the attempt, so no new attempt starts that run again.",
	{"api", "server.readCloseChecks"}:               "Reads the issue's checks for the close gate outside the attempt; what that read records caches what its GitHub reads found, stamped with each read's time, or asks once for a head's whole CI read, and a repeat reads GitHub again and records the later read, as any later read does. The GitHub App lookup under it is shared by the process and can outlast this read's own deadline; a repeat joins it or reads what it kept, and it stores nothing of the request, only a rate limit that GitHub answered.",
	{"api", "server.readCIRunPages"}:                "Gets the repository's read token and reads a head's check runs from GitHub before the write transaction begins; a repeat changes nothing at GitHub.",
	{"delivery", "readRepository"}:                  "Reads GitHub for the close gate before the write transaction begins; a repeat changes nothing on GitHub.",
	{"delivery", "askGitHubCommitOnBranch"}:         "Reads GitHub for the close gate before the write transaction begins; a repeat changes nothing on GitHub.",
	{"delivery", "Branches.commitHolds"}:            "Reads GitHub for the close gate before the write transaction begins; a repeat changes nothing on GitHub.",
	{"delivery", "Attributor.readPullRequestHead"}:  "Reads GitHub for the close gate before the write transaction begins; a repeat changes nothing on GitHub.",
	{"delivery", "recordBranchComparison"}:          "Records outside the attempt what its GitHub read found, stamped with that read's time (branch_commits on (repo, branch, sha)); a repeat reads GitHub again and records the later read, as any later read does.",
	{"delivery", "execDiscoveryWrite"}:              "Records outside the attempt what a GitHub read found, stamped with that read's time (commit_pull_reads on (repo, sha), commit_holds on (repo, commit_sha, merge_sha), pull_request_heads' checked_at, pull_request_link_reads on (repo, number)); a repeat reads GitHub again and records the later read, as any later read does. leaveHeadsUnread reads nothing: it sets checked_at to null, and a repeat sets the same null. A repeat advances a link read's generation as a later refused read does, and wakes the readers again; they read what is stored.",
	{"delivery", "Attributor.freshPullRequestHead"}: "Records outside the attempt what its GitHub read of the pull request found, stamped with that read's time (pull_request_heads on (repo, number)); a repeat reads GitHub again and records the later read, as any later read does. It records and publishes issue.pull_request_attribution_changed only where the row's stored issue differs under the row's lock, so a repeat records no second event.",
	{"delivery", "StoreCommitPulls"}:                "Records outside the attempt the pull requests its GitHub read of a commit found, stamped with that read's time (pull_request_heads on (repo, number)); a repeat reads GitHub again and records the later read, as any later read does. It records and publishes issue.pull_request_attribution_changed only where the row's stored issue differs under the row's lock, so a repeat records no second event.",
}

var attemptReadBoundaries = map[guardSite]string{
	{"api", "server.optionalActor"}:                               "The route middleware resolves and caches the writer's identity before attempts, including the broker's proof check and upstream discovery.",
	{"routes", "router.browserPrincipal"}:                         "The GitHub link writes resolve and cache the browser principal before attempts (resolveWriteMountPrincipal), including the issuer refresh and discovery that Login can make.",
	{guardModule + "internal/bus", "Client.DirectSendReceivedAt"}: "A stale accept reads the direct Send's origin and handled records and the stream's id over NATS after rolling back its transaction, under its own bound; the read writes nothing, so an attempt that reads them again changes nothing, and a connection it opens is the client's, not the attempt's.",
	{guardModule + "internal/cistore", "ClientReader.Head"}:       "Binds a reader to the client's current connection and reads the head's CI records from the leader, as Reader.Head does; a repeat reads the current records again and writes nothing to NATS, Dispatch or CI. The bound reader, the connection's own watches and the late cleanup of a read's reply inbox belong to the client's connection, not to the attempt: they can outlast the read and the request's deadline, and they send no application message. This guard follows no call out of the method; TestSettlerReaderNeedsNoConsumerPermissionAndKeepsRevisionOrder refuses a read that creates a consumer.",
	{guardModule + "internal/cistore", "Reader.Head"}:             "Reads the head's CI records from the leader, listing the stored keys first for a settler's lookup; a repeat reads the current records again and writes nothing to NATS, Dispatch or CI. The bucket's MaxAge it keeps after the first read, the connection's own watches and the late cleanup of a read's reply inbox belong to the reader's connection, not to the attempt: they can outlast the read and the request's deadline, and they send no application message. This guard follows no call out of the method; TestSettlerReaderNeedsNoConsumerPermissionAndKeepsRevisionOrder refuses a read that creates a consumer.",
}

const goHandoff = "go statement"

var attemptHandoffs = map[guardSite]struct{ reason, exempt string }{
	{"api", "server.goReadWorker"}:                 {reason: "Records the launch because the request can stop waiting at its deadline while the read worker is still running."},
	{"api", "server.ensureSearchTermStats"}:        {reason: "Records the launch before handing the refresh to singleflight on the server's lifetime."},
	{"docs", "Service.failRoomLocked"}:             {reason: "The eviction registers a wait on this failed room's recovery; the attempt runner waits for it outside the failed transaction before retrying."},
	{"docs", "Service.scheduleSettleAfterLocked"}:  {"Replaces the room's timer and settles the current room state, never the aborted transaction's fork.", "AfterFunc"},
	{"docs", "Service.coldReadAt"}:                 {"Readers share a fold keyed by the stored document stamp; it reads committed history and caches the rendering under the stamp it loaded.", "DoChan"},
	{"docs", "Service.closeRefusedAppend"}:         {"Fails delivery to a room instance whose append was refused, then closes and evicts the room, for a closed issue, a deleted document or lost project access that the attempt found, never for a change the attempt made. With an instance, refusedAppendClose's compare-and-swap lets at most one close start; with none, each refusal for a deleted document, or for a closed issue whose room holds state, closes the room by name again, from the state that close reads then. A new attempt reaches the room loaded again from the store.", goHandoff},
	{guardModule + "internal/bus", "startBounded"}: {"Starts the one NATS call that Bounded and its kin wait on, so that their caller can stop waiting at its deadline; it starts no Dispatch transaction, and each caller says why a call that still lands is safe.", goHandoff},
	{guardModule + "internal/bus", "readWithin"}:   {"Reads the connection's state so that its caller can stop waiting at its deadline; the read writes nothing, and an answer that comes late is dropped.", goHandoff},
	{"store", "sessionLockScope.operationContext"}: {"Cancellation-only handoff: the callback repeats an idempotent CancelFunc on the child operation context with no database or transport work, and operation cleanup stops and cancels before releaseOp.", "AfterFunc"},
	{"store", "Pool.WithSessionLock"}:              {"Retirement watcher closes the transport immediately on cancellation and never finalizes before finish; finish stops the watcher and joins an already-started watcher before marking the scope finished and finalizing it, while retained operations still own their deferred pgx cleanup.", "AfterFunc"},
}

func exemptHandoff(fn *lockFunction, kind string) bool {
	site := attemptHandoffs[fn.guardSite()]
	return site.exempt == kind && strings.TrimSpace(site.reason) != ""
}

func TestEveryPlaceANewAttemptDoesAgainHasItsReason(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	s.report(t, s.attemptRework(writeRouteRoots(t, s), attemptReworkReasons))
	s.refuseUndeclared(t, "attemptReworkReasons", maps.Keys(attemptReworkReasons))
	s.refuseUndeclared(t, "attemptReadBoundaries", maps.Keys(attemptReadBoundaries))
	s.refuseUndeclared(t, "attemptHandoffs", maps.Keys(attemptHandoffs))
}

func TestTheReworkCheckSeesWhatItGuards(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	got := s.attemptRework([]*lockFunction{
		s.named["writeguards.ReworkHandler"], s.named["writeguards.JoinedWorker"], s.named["writeguards.SometimesJoinedWorker"],
		s.named["writeguards.StreamTextInTransaction"], s.named["writeguards.detachedWorker.UnrecordedDetached"],
		s.named["writeguards.RecordedWritingNotify"], s.named["writeguards.ReadOnlyNotify"],
		s.named["writeguards.BookkeepingNotify"], s.named["writeguards.RawWritingNotify"],
	}, nil)
	assertGuardFinds(t, got,
		"writeguards.ReworkHandler: missing retry reason for HTTP client net/http.Get",
		"writeguards.ReworkHandler: go statement neither records a launch nor is joined",
		"writeguards.StreamTextInTransaction: missing retry reason for model client github.com/grafana/ai-sdk.StreamText",
		"writeguards.SometimesJoinedWorker: (*golang.org/x/sync/errgroup.Group).Go neither records a launch nor is joined",
		"writeguards.detachedWorker.UnrecordedDetached: (*github.com/sjawhar/envoy/internal/dispatch/duty.Work).Go neither records a launch nor is joined",
		"writeguards.ReadOnlyNotify: missing retry reason for NOTIFY to another process",
		"writeguards.BookkeepingNotify: missing retry reason for NOTIFY to another process",
		"writeguards.RawWritingNotify: missing retry reason for NOTIFY to another process")
	for _, d := range got {
		if d.fn.site == "writeguards.JoinedWorker" {
			t.Errorf("joined worker was refused: %s", d.why)
		}
		if d.fn.site == "writeguards.RecordedWritingNotify" {
			t.Errorf("a recorded writing statement was refused: %s", d.why)
		}
	}

	outside := []*lockFunction{s.named["writeguards.OutsideAttemptHandler"]}
	assertGuardFinds(t, s.attemptRework(outside, nil),
		"writeguards.OutsideAttemptHandler: missing retry reason for work outside the attempt (store.WithoutAttempt)",
		"writeguards.OutsideAttemptHandler: missing retry reason for work outside the attempt (store.AsideFromAttempt)")
	reasoned := map[guardSite]string{{"api/testdata/writeguards", "OutsideAttemptHandler"}: "The fixture's reason."}
	for _, d := range s.attemptRework(outside, reasoned) {
		if d.fn.site == "writeguards.OutsideAttemptHandler" {
			t.Errorf("work outside the attempt with its reason was refused: %s", d.why)
		}
	}

	gone := guardSite{"api/testdata/writeguards", "RenamedHandler"}
	reasoned[gone] = "The fixture's reason."
	if got := s.undeclared(maps.Keys(reasoned)); !slices.Equal(got, []guardSite{gone}) {
		t.Errorf("reasons that name no function = %v, want %v alone", got, gone)
	}
	holdsFunction, holdsNone, noField := guardSite{"docs", "schemaAdmission.canWrite"}, guardSite{"docs", "schemaAdmission.key"}, guardSite{"docs", "schemaAdmission.renamed"}
	if got := s.undeclared(slices.Values([]guardSite{holdsFunction, holdsNone, noField})); !slices.Equal(got, []guardSite{holdsNone, noField}) {
		t.Errorf("reasons that name no field holding a function = %v, want %v and %v", got, holdsNone, noField)
	}
}

var postgresNotify = regexp.MustCompile(`(?i)\bpg_notify\s*\(|^\s*notify\s`)

func unnamedTransactionCallback(call *ast.CallExpr) bool {
	if len(call.Args) == 0 {
		return false
	}
	literal, ok := ast.Unparen(call.Args[len(call.Args)-1]).(*ast.FuncLit)
	return ok && literal.Type.Params != nil && len(literal.Type.Params.List) == 1 && len(literal.Type.Params.List[0].Names) == 0
}

func (s *writeGuardGraph) attemptRework(roots []*lockFunction, reasons map[guardSite]string) []guardDiagnostic {
	var out []guardDiagnostic
	judge := guardJudge{outside: func(pos token.Pos) bool { return !s.linked[s.packageAt(pos)] }}
	parent := map[*lockFunction]*lockFunction{}
	for _, fn := range roots {
		parent[fn] = nil
	}
	goSites := map[*ast.CallExpr]*ast.GoStmt{}
	for _, fn := range s.functions {
		ast.Inspect(fn.body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.GoStmt:
				goSites[n.Call] = n
			}
			return true
		})
	}
	edges := func(fn *lockFunction, call *ast.CallExpr) []*lockFunction {
		if len(s.outboundAt(call)) != 0 || s.roomNotify(call) || strings.TrimSpace(attemptReadBoundaries[fn.guardSite()]) != "" {
			return nil
		}
		return s.callees(call)
	}
	reached := s.walk(roots, func(fn *lockFunction, call *ast.CallExpr) []*lockFunction {
		next := edges(fn, call)
		for _, child := range next {
			if _, known := parent[child]; !known {
				parent[child] = fn
			}
		}
		return next
	})
	needsLaunch := s.walk(roots, func(fn *lockFunction, call *ast.CallExpr) []*lockFunction {
		if launch := goSites[call]; launch != nil && (s.launchBefore(fn, launch) || exemptHandoff(fn, goHandoff)) {
			return nil
		}
		if handoff := s.handoffCall(call); handoff != nil {
			if s.launchBefore(fn, call) || exemptHandoff(fn, handoff.Name()) {
				return nil
			}
			var passed []*lockFunction
			for _, arg := range call.Args {
				passed = append(passed, s.bodies(arg)...)
			}
			return passed
		}
		f := s.called(call.Fun)
		if guardMethod(f, guardDispatch+"api.server", "goReadWorker") {
			return s.direct(call)
		}
		return edges(fn, call)
	})
	for fn := range reached {
		path := func() string {
			var sites []string
			for prev := parent[fn]; prev != nil; prev = parent[prev] {
				sites = append(sites, prev.site)
			}
			slices.Reverse(sites)
			if len(sites) == 0 {
				return ""
			}
			return " (reached from " + strings.Join(sites, " -> ") + ")"
		}
		why := func(at ast.Node, effect string) {
			if strings.TrimSpace(reasons[fn.guardSite()]) == "" {
				out = append(out, guardDiagnostic{fn, at, "missing retry reason for " + effect + path()})
			}
		}
		for _, call := range s.calls[fn] {
			if !exemptStore(fn.path) {
				for _, f := range s.symbols(call.Fun) {
					receiver, begin, callback := s.beginCall(call, f)
					if !begin || s.readOnlyOptions(call) || callback && unnamedTransactionCallback(call) {
						continue
					}
					if origin, _ := s.rawOrigin(receiver, judge.trace()); origin != nil {
						out = append(out, guardDiagnostic{fn, call, "a write handler begins a raw transaction: " + f.FullName() + path()})
					}
				}
			}
			for _, effect := range s.outboundAt(call) {
				why(call, effect)
			}
			if s.roomNotify(call) {
				why(call, "room-sync NOTIFY to another process")
			}
			if outside := s.outsideAttempt(call); outside != "" {
				why(call, "work outside the attempt ("+outside+")")
			}
			if op, ok := s.registrySQLCall(call, guardJudge{}); ok && op.unclassified && !s.registryFormalSend(fn, call) {
				out = append(out, guardDiagnostic{fn, call, "unclassified sender-taking registry operation " + op.method + path()})
			}
			if op, ok := s.sqlCallBy(call, guardJudge{assignmentsOnly: exemptStore(fn.path)}); ok && !s.registryFormalSend(fn, call) {
				if op.raw && op.method == "CopyFrom" {
					why(call, "CopyFrom on a separate pool")
				}
				recordedPool := !op.raw && s.onlyClassedPoolStatements(call)
				for _, sql := range op.texts {
					s.checkSQL(guardCall{fn, call}, sql, nil, func(at guardCall, text string, known bool) {
						if !reached[at.fn] {
							return
						}
						if op.raw && (!known || sqlWrites(text) && !s.selfContainedRead(op)) {
							why(call, "write on a separate pool: "+displaySQL(text, known))
						}
						class := store.ClassOf(text)
						recordedBareWrite := recordedPool && known && (class == store.Write || class == store.Copy)
						if postgresNotify.MatchString(text) && (!op.tx || !sqlWrites(text)) && !recordedBareWrite {
							why(call, "NOTIFY to another process")
						}
					})
				}
			}
			if handoff := s.handoffCall(call); needsLaunch[fn] && handoff != nil && !exemptHandoff(fn, handoff.Name()) &&
				!s.launchBefore(fn, call) && !s.joined(fn, call, s.variable(s.receiver(call.Fun))) {
				out = append(out, guardDiagnostic{fn, call, handoff.FullName() + " neither records a launch nor is joined before returning" + path()})
			}
		}
		ast.Inspect(fn.body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.GoStmt:
				if needsLaunch[fn] && !s.launchBefore(fn, n) && !s.joined(fn, n, s.doneGroup(n.Call)) &&
					!s.recoveryWaitBefore(fn, n) && !exemptHandoff(fn, goHandoff) {
					out = append(out, guardDiagnostic{fn, n, "go statement neither records a launch nor is joined before returning" + path()})
				}
			}
			return true
		})
	}
	return out
}

func (s *writeGuardGraph) onlyClassedPoolStatements(call *ast.CallExpr) bool {
	targets := s.symbols(call.Fun)
	if len(targets) == 0 {
		return false
	}
	for _, target := range targets {
		if guardReceiver(target) != sharedPool {
			return false
		}
		if _, pointer := types.Unalias(target.Signature().Recv().Type()).(*types.Pointer); !pointer {
			return false
		}
		switch target.Name() {
		case "Exec", "Query", "QueryRow":
		default:
			return false
		}
	}
	return true
}

func (s *writeGuardGraph) outsideAttempt(call *ast.CallExpr) string {
	f := s.called(call.Fun)
	if guardPackage(f) != guardStore || guardReceiver(f) != "" || (f.Name() != "WithoutAttempt" && f.Name() != "AsideFromAttempt") {
		return ""
	}
	return "store." + f.Name()
}

func (s *writeGuardGraph) roomNotify(call *ast.CallExpr) bool {
	return guardMethod(s.called(call.Fun), guardDispatch+"docs.roomSyncSender", "Notify")
}

func (s *writeGuardGraph) handoffCall(call *ast.CallExpr) *types.Func {
	for _, f := range s.symbols(call.Fun) {
		pkg, recv, name := guardPackage(f), guardReceiver(f), f.Name()
		switch {
		case (recv == "sync.WaitGroup" || recv == "golang.org/x/sync/errgroup.Group" || recv == guardDispatch+"duty.Work") && (name == "Go" || name == "TryGo"):
			return f
		case recv == "golang.org/x/sync/singleflight.Group" && name == "DoChan":
			return f
		case name == "AfterFunc" && (pkg == "time" || pkg == "context" || pkg == guardModule+"clock"):
			return f
		}
	}
	return nil
}

func (s *writeGuardGraph) recordsLaunch(call *ast.CallExpr) bool {
	return guardMethod(s.called(call.Fun), guardStore+".Attempt", "RecordLaunch")
}

func (s *writeGuardGraph) launchBefore(fn *lockFunction, target ast.Node) bool {
	return s.callBefore(fn, target, s.recordsLaunch)
}

func (s *writeGuardGraph) recoveryWaitBefore(fn *lockFunction, target ast.Node) bool {
	if fn.guardSite() != (guardSite{"docs", "Service.failRoomLocked"}) || strings.TrimSpace(attemptHandoffs[fn.guardSite()].reason) == "" {
		return false
	}
	return s.callBefore(fn, target, func(call *ast.CallExpr) bool {
		if !guardMethod(s.called(call.Fun), guardDispatch+"docs.Service", "recordFailedRoomWait") {
			return false
		}
		for _, target := range s.direct(call) {
			for _, nested := range s.calls[target] {
				if guardMethod(s.called(nested.Fun), guardStore+".Attempt", "AddRoomWait") {
					return true
				}
			}
		}
		return false
	})
}

func (s *writeGuardGraph) callBefore(fn *lockFunction, target ast.Node, protects func(*ast.CallExpr) bool) bool {
	var found bool
	for _, b := range s.flow(fn).Blocks {
		for _, n := range b.Nodes {
			if n.Pos() <= target.Pos() && target.End() <= n.End() {
				found = true
			}
		}
	}
	if !found {
		return false
	}
	seen := map[*cfg.Block]bool{}
	var unrecorded func(*cfg.Block) bool
	unrecorded = func(block *cfg.Block) bool {
		if seen[block] {
			return false
		}
		seen[block] = true
		for _, n := range block.Nodes {
			var recorded, hit bool
			guardDescend(n, func(call *ast.CallExpr) {
				if call.Pos() >= target.Pos() && call.End() <= target.End() {
					hit = true
				}
				if !hit && call.End() <= target.Pos() && protects(call) {
					recorded = true
				}
			})
			if recorded {
				return false
			}
			if hit || n == target {
				return true
			}
		}
		for _, next := range block.Succs {
			if unrecorded(next) {
				return true
			}
		}
		return false
	}
	return !unrecorded(s.flow(fn).Blocks[0])
}

func (s *writeGuardGraph) doneGroup(call *ast.CallExpr) *types.Var {
	for _, fn := range s.direct(call) {
		for _, statement := range fn.body.List {
			if deferDone, ok := statement.(*ast.DeferStmt); ok && guardMethod(s.called(deferDone.Call.Fun), "sync.WaitGroup", "Done") {
				return s.variable(s.receiver(deferDone.Call.Fun))
			}
		}
	}
	return nil
}

func (s *writeGuardGraph) joined(fn *lockFunction, start ast.Node, group *types.Var) bool {
	if group == nil {
		return false
	}
	flow := s.flow(fn)
	var startBlock *cfg.Block
	var index int
	for _, block := range flow.Blocks {
		for i, n := range block.Nodes {
			if n.Pos() <= start.Pos() && start.End() <= n.End() {
				startBlock, index = block, i
			}
		}
	}
	if startBlock == nil {
		return false
	}
	type position struct {
		block *cfg.Block
		index int
	}
	seen := map[position]bool{}
	var canReturn func(*cfg.Block, int) bool
	canReturn = func(block *cfg.Block, from int) bool {
		key := position{block, from}
		if seen[key] {
			return false
		}
		seen[key] = true
		for _, n := range block.Nodes[from:] {
			var waited bool
			guardDescend(n, func(call *ast.CallExpr) {
				if f := s.called(call.Fun); f != nil && f.Name() == "Wait" && s.variable(s.receiver(call.Fun)) == group {
					waited = true
				}
			})
			if waited {
				return false
			}
			if _, returns := n.(*ast.ReturnStmt); returns {
				return true
			}
		}
		for _, next := range block.Succs {
			if canReturn(next, 0) {
				return true
			}
		}
		return false
	}
	return !canReturn(startBlock, index+1)
}
