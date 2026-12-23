package textcheck

//ci:reads packages/envoy/**/*.go TestEveryMovedWaitsTransactionIsInTheServerProgramWithItsWayAndBound runs go list -deps ./cmd/dispatch from packages/envoy (../..) and parses each non-test Go file of every package of this module it lists

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// acquiredBegin is the way of a transaction opened on a connection taken from a pool: a
// store.Pool.RunHolding's, after the waits it holds outside, and one on the merge window's lease.
const acquiredBegin = "Begin on a connection held from Pool.Acquire"

// publicationReceiptBound is the bound of the window's writes of a publication's attempt, which a
// lost session's receipt of the same attempt can hold.
var publicationReceiptBound = transactionBound{text: "none",
	why: "one or two writes by key on the lease connection; the only other writer of the attempt's row is a lost session's receipt (mergewindow.(publicationJournal).publicationReceipt), " +
		"one update by key under duty.LeaseCall's deadline, whose plan reads the attempts through their primary key's index and scans nothing sequentially, " +
		"which keeps it one probe of one row at any size of the table (TestALostCreatesRecoveryAnswersAtOnceBesideAHeldAttempt asserts that plan): that holder bounds the wait; no statement_timeout"}

// movedWaitTransactions is the inventory of the transactions whose waits for another process's lock
// are held before BEGIN or made tries, of the window's writes that a lost receipt bounds, of the
// bm25 compaction's, which refuse each such wait at their lock_timeout, and of the sign-in, whose
// new row waits for nothing, keyed as transactionSources keys a function. The CI reconcile's write
// under a head's lock (cireconcile.(*Reconciler).writeUnderHeadLock) opens none: it holds the lock
// at session level and reads on that connection outside any transaction.
var movedWaitTransactions = map[string]inventoriedTransaction{
	"internal/dispatch/mergebot/mergebotstore.(*Store).runStaging": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "StartStaging, transition, RecordStagingRefsDeleted, ConsumeStagingHalf, IntendMerge, FailLanding, FinishLanding, DiscardStaging and SettleStageEraHalves: the repository's StagingKey, and the staging's row, the repository's in-flight row or the splits a settle consumes, " +
			"are taken at once or NOWAIT in its first round trip, a row an earlier build's writer holds waited for on the held connection outside it before it begins again, and RecordLandingDeparture holds the key alone; inside it reads and writes one repository's staging rows by key, " +
			"IntendMerge's journal insert and RecordLandingDeparture's departure insert each a try (store.TryRow, store.TryWrite, lock_timeout 1 ms), and makes no network call; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).tryMergeWrite": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "PostedSuccess, RecordStackMerge and RefuseMerge: one update of one landing journal row by key, a try (store.TryWrite, lock_timeout 1 ms); a busy row is waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).updateMerge": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "ConfirmMerge and PostedFailure: the locked read of one landing journal row by key is a try (store.TryWriteRows, lock_timeout 1 ms), a busy row waited for in rolled-back tries outside it; then one update of that row by key; no statement_timeout"}},
	"internal/dispatch/store.fillVersionCountsBatch": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the boot's fill of artifact_version_counts, before the server listens: one insert of at most VersionCountFillBatch counts by artifact id, a try (store.TryWrite, lock_timeout 1 ms), so a count row a version write holds, " +
			"or an artifact row a removal holds, is waited for in rolled-back tries outside it and the batch run again; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).RetireStagingHalf": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the members' head link read locks, read in key order on the pool first (headLinkReadsInKeyOrder), then StagingKey, each member's head row and the parent's row " +
			"are taken at once or NOWAIT in its first round trip, a held row waited for outside it before it begins again; it reads the members' head versions and writes the parent's row; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).ClaimStagingStep": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "stagingClaimKey is held before BEGIN; its one upsert of the repository's claim row is a try (store.TryWrite, lock_timeout 1 ms), a busy row waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).saveHalfCursor": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "stagingClaimKey is held before BEGIN; its one upsert of the repository's claim row is a try (store.TryWrite, lock_timeout 1 ms), a busy row waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/api.(*MergeBotTeller).Tell": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the departure's issue's owner lock, where it names an issue, then the repository's StagingKey are held before BEGIN, and the departure's row and the staging's row " +
			"are taken NOWAIT in its first round trip, a held row waited for outside it before it begins again (mergebotstore.TellHold); " +
			"inside it inserts the tell, whose trigger marks the departure and the staging told, and queues one issue comment; no statement_timeout"}},
	"internal/dispatch/store.(*Store).drainSearchItemsQueue": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "the search items lock is held before BEGIN; a batch reads at most SearchItemsQueueBatch queue rows, 64 at a time, and writes the items whose text fits SearchItemsBatchBytes, " +
			"past its first item, which it writes whatever its size; with the bm25 indexes' compaction manual, a batch at that budget stayed under 1.5 s with every page it read charged at 0.687 ms, " +
			"and one document of the largest size under 2.5 s; no statement_timeout"}},
	"internal/dispatch/mergewindow.(publicationJournal).recoverLostCreates": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "on the lease connection; each write is a try (store.TryWrite, lock_timeout 1 ms), so a row another transaction holds, a lost session's receipt (publicationReceipt) among them, " +
			"ends it with an error and the pass leaves the head unread for the next; no statement_timeout"}},
	"internal/dispatch/mergewindow.(publicationJournal).holdLostCreate": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "on the lease connection; its one update of the attempt by key is a try (store.TryWrite, lock_timeout 1 ms), so a held row ends it with an error and leaves the hold beginPublication set; no statement_timeout"}},
	"internal/dispatch/mergewindow.(publicationJournal).beginPublication":   {way: acquiredBegin, bound: publicationReceiptBound},
	"internal/dispatch/mergewindow.(publicationJournal).refusePublication":  {way: acquiredBegin, bound: publicationReceiptBound},
	"internal/dispatch/mergewindow.(publicationJournal).confirmPublication": {way: acquiredBegin, bound: publicationReceiptBound},
	"internal/dispatch/store.(*Store).inBM25Pass": {way: "Pool.Begin", bound: transactionBound{function: "internal/dispatch/store.(*Store).inBM25Pass", text: "bounds.setting()",
		why: "each read of a bm25 index's levels, each bm25_compact_step and each read or write of the rebuilds' record (search_index_rebuilds) of the bm25 compaction (api.RunBM25Compaction) is one statement in a transaction of its own, " +
			"after set local statement_timeout and lock_timeout (store.BM25Bounds: api's bm25CompactionBounds, 2 s and 100 ms): Postgres ends the statement at 2 s, " +
			"and a pass it ends publishes nothing, and refuses each wait for another session's lock, the index's maintenance lock among them, at 100 ms; " +
			"the transaction is its BEGIN, the settings, the one statement and its COMMIT"}},
	"internal/dispatch/api.(*checkStatesSettler).publishHeld": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "the issue's owner lock is held before BEGIN; inside it reads the issue's stored states and writes them and the marks it read, all by the issue's key, and appends no event; " +
			"no network call; no statement_timeout"}},
	"internal/dispatch/api.(*checkStatesSettler).recordCIExpiry": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "one update of a pull request's head rows by key, a try (store.TryWriteRows, lock_timeout 1 ms); a held row is waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/api.(*server).writeIssueAttempt": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "its first locks (patchHold) are held before BEGIN, the board rank key of a move whose plan, read on the pool first (holdPlanOfMove), is ordinary and the owners that plan adds among them; " +
			"a move between equal neighbours only tries its rank keys after its owners (boardrank.TryRankKeys), and a held key rolls it back to wait for that key outside it (boardrank.WaitKey); " +
			"a plan read again inside that adds an owner the hold lacks is refused before it waits (store.ErrHoldIncomplete), and one that turned ordinary with no rank key held before any lock (boardrank.ErrPlanChanged); " +
			"inside it writes the issue, its links and its events by key, a move between equal neighbours the ranks of its run, at most one issue of each project (each project's ranks are written under its own rank key), in one statement, " +
			"and last the merge window's owed link reads of the links it changed, a try (store.WriteBatch.QueueTry, lock_timeout 1 ms): " +
			"an owed row the window's transaction holds rolls it back, and the write waits for that row outside it (store.Pool.WaitForRefusedTry) and writes again; no statement_timeout"}},
	"internal/dispatch/boardrank.WaitKey": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "a board move's wait for a rank key its try met held (boardrank.Contended), after its attempt rolled back: the key is held before BEGIN, in tries of store.SessionLockTry, each its own implicit transaction, " +
			"taken at once at transaction level in its first round trip and given back by its rollback; it runs no statement of its own; no statement_timeout"}},
	"internal/dispatch/api.(*server).removeArtifactOnce": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "the issue's owner lock and then the document's room, for at most artifactRemovalLockWait, are held before BEGIN (removalRoomHold); inside it reads what the untouched document holds and what cites it, each read a try (store.TryRow, lock_timeout 1 ms) and each table read through an index " +
			"(artifactPointsQuery, refs.DocumentIsCited: on their tests' fixtures, with their values and under the generic plan alike, 18 and 14 pages, 12 ms and 10 ms at 0.687 ms a page read cold, where a scan of the whole of refs at the census's 991,424 rows reads about 16,259 pages, 11 s), " +
			"and each delete of what the document leaves is a try that names its row (store.WriteBatch.QueueTry, the rows no key ties to it and its reference rows as one run of tries under one bound, and store.TryWrite, lock_timeout 1 ms), its artifact row among them with its versions, stored updates, snapshots and checkpoint and the cascades and foreign key checks that delete runs (removeArtifactRow): " +
			"a row another transaction holds, or a table it holds in access exclusive mode, rolls it back, and the removal waits for that row or table outside it (store.Pool.WaitForRefusedTry) and removes again, within artifactRemovalLockWait all told; " +
			"then its node, its lenses and its event under the owner lock; no statement_timeout"}},
	"internal/dispatch/api.(*server).writeAnswerAgreement": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "the ask's owner lock is held before BEGIN (beginAnswerAgreement: the owner read on the pool and read again on the held connection, one that moved held again); " +
			"inside it reads the ask's row and its answer events by the ask's id, and inserts, updates or deletes the caller's one mark by key, a row only a mark of the same ask writes, under the same owner lock; " +
			"the mark's statement reads the name of its personal token from agent_tokens through a cast of its id, so it reads that table whole: one row per token a person minted (POST /api/v1/me/agent-tokens, no cap, none deleted), " +
			"about 35 rows a page, so at 0.687 ms a page read cold it reaches 5 s only past about 250,000 tokens; " +
			"an earlier build's owner row is tried and waited for outside it (the route's held rounds); no network call; no statement_timeout"}},
	"internal/dispatch/api.(*server).writeRunRewritePrepared": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "a Rewrite's first rewrite and its refine alike: the ask's owner lock is held before BEGIN (beginAskHolding: the owner read on the pool, then held); " +
			"inside it reads the ask, whether its documents are deleted and the run's ask_rewrites row, by key, and writes the ask's edit, a decision block's document version among them, through the document's prepared write " +
			"(docs.Service.WithPrepared: a preparation another write made stale rolls it back, and it prepares and writes again), and the run's row by key in the commit's batch; " +
			"no network call; no statement_timeout"}},
	"internal/dispatch/api.writeHolding": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "each transaction of the delivery relay that writes an attempt: a mention's claim, resolution, undo and settle (writeHoldingCommentOwners) and a message's claim, prepare, re-check, undo and settle (writeHoldingMessageAttempt). " +
			"The post's owner, where it has one, is held before BEGIN, and the attempt's row and, for a mention, its list's watermark row are taken NOWAIT in its first round trip, " +
			"a row another writer holds rolling it back to wait for that row on the held connection outside it before it begins again (store.Pool.RunHolding); inside it locks the owner and the attempt row it holds, reads and writes that row and its delivery intent by key, " +
			"and a settle appends the attempt's receipt and its reached node under the owner; its listener calls run before it; no statement_timeout"}},
	"internal/dispatch/outbox.(*Outbox).renewFreeCommentLists": {way: "Pool.Begin", bound: transactionBound{text: "none",
		why: "the claim renewal's transaction of the comment lists nobody writes now: it reads the lists of the due mention intents, tries each list's owner (store.TryLockOwners), takes their watermark rows, " +
			"the due intents and their attempt rows skip locked, and renews those it took by key; it waits for no lock, and a list or row held now is left to a later tick or to renewHeldCommentList; no statement_timeout"}},
	"internal/dispatch/outbox.(*Outbox).renewHeldCommentList": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the claim renewal of one comment list another transaction held: the list's owner is held before BEGIN and its watermark row taken NOWAIT in its first round trip, made and waited for outside it where missing or held (store.Pool.RunHolding), " +
			"all within one tick of the renewal; inside it takes the due intents and their attempt rows skip locked and renews those it took by key; no statement_timeout"}},
	"internal/dispatch/outbox.(*Outbox).adoptAttempt": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the adoption of a mention an earlier build left: the comment list's owner is held before BEGIN and its watermark row taken NOWAIT in its first round trip, made and waited for outside it where missing or held (store.Pool.RunHolding); " +
			"inside it takes the attempt row skip locked and, in the same statement, claims it and inserts its intent by key; a message's adoption is that statement alone; no statement_timeout"}},
	"internal/dispatch/api.(*server).writeUnheld": {way: "Pool.Begin", bound: transactionBound{text: "none",
		why: "the delivery relay's writes of an intent alone - a settle that writes no attempt, deferHeldIntent, recordIntentRetry: one update of the intent by key, then the publisher hold's row for share NOWAIT as its last statement (model.Fence); " +
			"a row one of duty's statements holds rolls it back, and the relay waits for that row outside it (outbox.waitForPublisherHoldRow) and writes again (fenced); no statement_timeout"}},
	"internal/dispatch/docs.(*PgVersioned).moveLandedBatch": {way: acquiredBegin, bound: transactionBound{function: "internal/dispatch/docs.landedBatch", text: "guardMoveRows",
		why: "one batch of a landing's move of its guarded rows (moveLandedGuards), after the landing's own transaction committed with its markers as they stood: the room's lock is held before BEGIN (withRoomLock: the room's in-process lock, then the advisory lock in tries of store.SessionLockTry, each its own implicit transaction), " +
			"and before BEGIN, each a statement of its own, it reads the row that holds the landed bytes, lists the markers past the last batch's (at most guardMoveMarkers), reads the batch's rows in one statement and cuts them; inside it rewrites those rows by key, at most guardMoveRows within guardMoveBytes past its first, " +
			"and drops or trims their markers by key, in one round trip, then commits. Measured cold (shared buffers emptied, wall time plus 0.687 ms a block read), a whole batch with its reads before BEGIN came to 0.36 s at 256 one-character rows each on a heap page of its own, 0.35 s at 6 KB rows, 0.36 s for one fold row of over a megabyte; no statement_timeout"}},
	"internal/dispatch/docs.(*PgVersioned).refuseClients": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "a refusal's record of the clients it refuses (RefuseGuarded): the room's lock is held before BEGIN (refusalRoomLock, tries of store.SessionLockTry), and the clients recorded already, with whether a marker past each one's clock stands, are read before it; " +
			"inside it takes the room's lock in its transaction spelling, which the session's hold grants at once, and inserts one doc_refused_clients row per client by key, reading none of the document's history; no statement_timeout"}},
	"internal/dispatch/docs.refusalBatch": {way: acquiredBegin, bound: transactionBound{function: "internal/dispatch/docs.listRefusalBlobs", text: "guardMoveRows",
		why: "one batch of a refusal's rewrite of the document's blobs (RefuseGuarded), after its clients' record committed: the room's lock is held before BEGIN (refusalRoomLock, tries of store.SessionLockTry), and before BEGIN it lists the batch's blobs by size, at most guardMoveRows within guardMoveBytes past its first, " +
			"reading none of their bytes, then reads each in a statement of its own and cuts it; inside it rewrites the blobs a cut changed by key and drops or trims, among the markers whose versions fall in the batch's window of rows, the refused clients' markers past their clocks, in one round trip, then commits; " +
			"the same batch bound as a landing's move (moveLandedBatch); no statement_timeout"}},
	"internal/dispatch/delivery.upsertPullRequestHeadOnce": {way: "Pool.BeginTx", bound: transactionBound{text: "none",
		why: "the delivery's claim, then the pull request's head link read lock and the locked read of its head row's issue, each a try (refs.TryPullRequestHeadLock; store.TryWriteRows, lock_timeout 1 ms); " +
			"a drop of a row stored under a second spelling tries both rows (dropRowsTry) and the owners of its move (store.TryOwnerLocks), and the copy of the head row's issue to the delivery row, its last statement, is a try of that row (store.WriteBatch.QueueTry, its bound sent with the batch of its events and owed link read where no other write comes between): " +
			"a held lock or row rolls it back and is waited for outside it (passHeld for the lock, store.Pool.WaitForRefusedTry for the row), as the owners of an attribution move are; then its writes of the row, its lifetime, its former heads, its events and its owed link read, by key; no statement_timeout"}},
	"internal/dispatch/delivery.writeStoredSlice": {way: "Pool.BeginTx", bound: transactionBound{function: "internal/dispatch/delivery.(*Attributor).AttributePullRequests",
		text: "min(attributionSlice, limit-len(judgedRepos))",
		why: "one slice of the walk of the stored pull requests, judged before BEGIN: at most attributionSlice rows, whose pull requests' head link read locks it tries (pg_try_advisory_xact_lock), whose head rows and written delivery rows it takes skip locked, " +
			"and whose moves' owners it tries (store.TryOwnerLocks); a pull request any of whose locks is held writes nothing and a later pass judges it; then at most two events and one head row a moved pull request, and the slice's rows in one statement; no statement_timeout"}},
	"internal/dispatch/delivery.(*Attributor).storeCompletedPullRequestOnce": {way: "Pool.BeginTx", bound: transactionBound{text: "none",
		why: "the pull request's head link read lock, a try (refs.TryPullRequestHeadLock) whose refusal rolls it back to wait outside it (passHeld), then the delivery's claim, a try waited for the same way (waitForClaim); " +
			"inside it reads the head row the delivery row follows, the candidates of the completion's inputs (the head write's own read of them) and upserts the delivery row by key; no statement_timeout"}},
	"internal/dispatch/delivery.(*Intake).endGitHubAuthority": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the delivery's claim, then each write of store.EndGitHubAuthority a try (store.TryWrite, lock_timeout 1 ms): a generation, connection or proof row another transaction holds is waited for in rolled-back tries outside it; " +
			"its update of every repository's generation row, for an event that names every repository, reads the table whole; its github_repository.invalidated is an ownerless event, which takes no owner lock and locks no row; no statement_timeout"}},
	"internal/dispatch/delivery.RecordMergedHeadCI": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "the head's lock (mergedHeadKey), which the build before this one takes inside its transaction, is held before BEGIN and taken at once in its first round trip; " +
			"inside it reads whether pull_request_heads holds the pull request merged at the head, the head's kept runs, one row a check name, and upserts the changed ones in one statement, " +
			"rows only a write under the same lock writes; no network call; no statement_timeout"}},
	"internal/dispatch/delivery.(*WindowReconcile).keepChecksFailure": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the repository's shared window key and the pull request's key, then the head's checks row and the pull request's facts row, are waited for before BEGIN (windowChecksHold) and taken NOWAIT in its first round trip; " +
			"inside it reads the checks row's version or whether one exists, marks the checks row unread and writes the facts row's checks reason, each by key; no network call; no statement_timeout"}},
	"internal/dispatch/delivery.(*WindowReconcile).markHeadApart": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the repository's shared window key and the pull request's key, then its facts row, are waited for before BEGIN (windowPullHold) and taken NOWAIT in its first round trip; " +
			"inside it marks the facts row's state unread in one statement by key that reads the pull request's open head rows; no network call; no statement_timeout"}},
	"internal/dispatch/delivery.(*WindowReconcile).answerState": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the repository's shared window key and the pull request's key, then its facts row, are waited for before BEGIN (windowPullHold) and taken NOWAIT in its first round trip; " +
			"inside it takes the state and its reason from unread in one update by key; no network call; no statement_timeout"}},
	"internal/dispatch/cireconcile.(*Reconciler).stampGivenUp": {way: "Pool.Begin", bound: transactionBound{text: "none",
		why: "its update of the head row by key is a try (store.TryWrite, lock_timeout 1 ms), and a held row rolls the stamp and its mark back for the next pass to give the head up again (givenUp); the mark inserts rows no other writer locks; no statement_timeout"}},
	"internal/dispatch/architecture.(*Importer).markDue": {way: "Pool.Begin", bound: transactionBound{text: "none",
		why: "one update of a repository branch's enabled sources, a try (store.TryWrite, lock_timeout 1 ms): a source row an import's write holds rolls it back, and readAtNextPass waits for that row outside it (store.Pool.WaitForRefusedTry) and writes again; no statement_timeout"}},
	"internal/dispatch/store.(*Pool).TryExec": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "one statement under a lock_timeout of 1 ms set in its transaction's first round trip, before the statement is parsed (store.BeginTry): the CI reconcile's head row writes (stampRead, keepExpiry, clearExpiry, advanceExpiry, leaveUnread, markDueWithoutBucket, which skips held rows), " +
			"the CI record watch's write of a put (writeRecord), and delivery's head row writes that take no head link read lock (MarkPullRequestHeadChecked, stampRefusedWindowHead, LeaveLinkedHeadsUnread, tryOweWindowReads, LeaveClosedHeadsUnread) " +
			"refuse a held row at once and leave it for the next pass, the pull request's next event or, the watch's, the settle its mark starts; no statement_timeout"}},
	"internal/dispatch/store.(*Pool).TryQueryRow": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "TryExec of one statement that answers a row: the reconcile's leaveExpired, which leaves a held row for the next pass, and the snippet cache hit's mark of a file (GitHubSnippets.File), " +
			"which reads the file unmarked beside a publication that holds its row; no statement_timeout"}},
	"internal/dispatch/store.(GitHubSnippets).Publish": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the cache's lock (GitHubSnippetCacheKey) where it writes files is held before BEGIN, and its claim's row, the repository's generation row and a reader's connection row are taken NOWAIT in its first round trip, a held one waited for outside it; " +
			"its proof and file writes are tries (store.TryWrite, lock_timeout 1 ms), a held row waited for in rolled-back tries outside it; its prune reads the cache's rows, at most 32 MiB charged; no network call; no statement_timeout"}},
	"internal/dispatch/store.(GitHubSnippets).Claim": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "two inserts by key, each a try (store.TryWrite, lock_timeout 1 ms); a claim row or an uncommitted generation row another transaction holds is waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/store.(GitHubSnippets).Release": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "one delete of the claim's row by key, a try (store.TryWrite, lock_timeout 1 ms); a held row is waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/store.(*GitHubConnections).StartLink":        {way: acquiredBegin, bound: githubAccountTry},
	"internal/dispatch/store.(*GitHubConnections).ClaimLink":        {way: acquiredBegin, bound: githubAccountTry},
	"internal/dispatch/store.(*GitHubConnections).CompleteLink":     {way: acquiredBegin, bound: githubAccountTry},
	"internal/dispatch/store.(*GitHubConnections).Unlink":           {way: acquiredBegin, bound: githubAccountTry},
	"internal/dispatch/store.(*GitHubConnections).Refresh":          {way: acquiredBegin, bound: githubAccountTry},
	"internal/dispatch/store.(*GitHubConnections).writeRefresh":     {way: acquiredBegin, bound: githubAccountTry},
	"internal/dispatch/store.(*GitHubConnections).endRefresh":       {way: acquiredBegin, bound: githubAccountTry},
	"internal/dispatch/store.(*GitHubConnections).releaseRefresh":   {way: acquiredBegin, bound: githubAccountTry},
	"internal/dispatch/store.(*GitHubConnections).completionStands": {way: acquiredBegin, bound: githubOutcomeRead},
	"internal/dispatch/store.(*GitHubConnections).refreshStands":    {way: acquiredBegin, bound: githubOutcomeRead},
	"internal/dispatch/store/peoplestore.(*PgPeopleStore).signIn": {way: "Pool.Begin", bound: transactionBound{text: "none",
		why: "its browser_principals row, which main's principal sign-in added, is written only by a sign-in of the same address, which holds that address's people row first, so its FOR UPDATE waits for nothing; " +
			"the people row's own wait is the build before's; no statement_timeout"}},
	"internal/dispatch/startup.(*Announcer).announce": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/startup.(*Announcer).announce", text: "statementTimeout",
		why: "the announcing pass's context ends at statementTimeout (3 s); its delivery-rank cutover (api.DeliveryRankCutover) reads whether the cutover is made and takes the table lock of project_rank_orders, each a try (store.TryRow, store.TryWrite, lock_timeout 1 ms), " +
			"and tries every project's owner lock (store.TryOwnerLocks), so a lock another transaction holds rolls the pass back and is waited for outside it (Announcer.waitOutside) before the next attempt: " +
			"the table's by reading pg_locks until no other backend holds it, which queues no request for the table"}},
	"internal/dispatch/api.(*deliveryRankCutoverHeld).WaitOutside": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the delivery-rank cutover's wait for the project owner locks it found held: they are held before BEGIN (store.HoldOwners) and the transaction is empty; no statement_timeout"}},
	"internal/dispatch/api.(*server).createProjectFrom": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "POST /api/v1/projects and POST /api/v2/projects: one insert of the project, which waits only for another create of the same key, itself these few statements; " +
			"the project's row of project_rank_orders, a try (store.TryWrite, lock_timeout 1 ms), so the delivery-rank cutover's lock of the table rolls it back and is waited for in rolled-back tries of that insert alone (store.Pool.RunHolding); " +
			"and one project.created; no statement_timeout"}},
	"internal/dispatch/access.TieSession": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "the person's SessionOwnerLock is held shared before BEGIN (sessionOwnerSharedKey), waited for in tries outside it while a change that takes a project from that person holds it exclusive (accessrule.RecordReachedProjects), and taken at once inside; " +
			"then one insert of the session's session_owners row, which no unique index makes wait for another insert, and its announcement on events.SessionAccessChannel; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).ApplyRunnerEvent":        {way: "Pool.BeginHolding", bound: runnerPositionHeld},
	"internal/dispatch/mergebot/mergebotstore.(*Store).ParkRunnerEvent":         {way: "Pool.BeginHolding", bound: runnerPositionHeld},
	"internal/dispatch/mergebot/mergebotstore.(*Store).ReplayParkedRunnerEvent": {way: "Pool.BeginHolding", bound: runnerPositionHeld},
}

// runnerPositionHeld is the bound of a merge bot runner event's apply, park or replay: each holds
// the durable's position key before BEGIN.
var runnerPositionHeld = transactionBound{text: "none",
	why: "the durable's position key (mergebotstore.runnerPositionKey) is held before BEGIN, waited for in tries outside it, and taken at once inside; " +
		"inside it locks the position row, which no other taker locks without the key, writes the message's identity or parked row by key and runs the message's handler; " +
		"the server program starts no consumer that calls it (mergebot.NewRunnerConsumer); no statement_timeout"}

// githubAccountTry is the bound of a write of a GitHub account link's rows or of its connection:
// each statement is a try, so none waits inside the transaction.
var githubAccountTry = transactionBound{text: "none",
	why: "its writes of one principal's pending link and connection rows, by key, are tries (store.TryWrite, lock_timeout 1 ms): a row the principal's other link, refresh or unlink, an authority event or a snippet publication holds " +
		"is waited for in rolled-back tries outside it; no network call; no statement_timeout"}

// githubOutcomeRead is the bound of the read that settles a lost COMMIT of a link's completion or
// of a refresh's write.
var githubOutcomeRead = transactionBound{text: "none",
	why: "the row the write held is waited for outside it, in tries of a lock_timeout of store.SessionLockTry each, until the write's transaction has ended; then it reads one row by key; no statement_timeout"}

// Each transaction of movedWaitTransactions is a function of the server program, opens a way
// transactionWays lists, and states its whole-transaction bound, or none with why (boundFault).
func TestEveryMovedWaitsTransactionIsInTheServerProgramWithItsWayAndBound(t *testing.T) {
	t.Parallel()
	program := readServerProgram(t)
	var faults []string
	for function, transaction := range movedWaitTransactions {
		if _, ok := program.functions[function]; !ok {
			faults = append(faults, fmt.Sprintf("transaction %s: no function of the server program has that name", function))
		}
		if _, ok := transactionWays[transaction.way]; !ok {
			faults = append(faults, fmt.Sprintf("transaction %s opens by %q, which transactionWays does not list", function, transaction.way))
		}
		if fault := boundFault(program, transaction.bound); fault != "" {
			faults = append(faults, fmt.Sprintf("transaction %s: %s", function, fault))
		}
	}
	if len(faults) > 0 {
		slices.Sort(faults)
		t.Fatalf("%d faults in the inventory of the moved waits' transactions:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}
