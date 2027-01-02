package redeliver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

const validatorKey = "validator"

const (
	// validatorBytes bounds what the kept answers charge: memorybudget.Ceiling, 1 GiB, the most
	// main's Dispatch kept of its conditional reads (main's githubapp.conditionalReadsBound,
	// memorybudget.Share(limit, 64 MiB, Ceiling), 256 MiB for a 4 GiB task), a bound main's listing
	// pages shared with every other conditional read of its process.
	validatorBytes = memorybudget.Ceiling
	// validatorEntryBytes is what each kept answer charges beside its read key and its bytes, as
	// main's conditionalEntrySize charged each answer it kept (main's conditionalEntryBytes).
	validatorEntryBytes = 256
	// validatorPages bounds the pages kept. Main charged each page it kept its whole answer plus
	// its key and conditionalEntryBytes (main's conditionalEntrySize) and counted no pages; the
	// index charges each page the same (githubapp.DurableCharge), within validatorBytes, main's
	// largest budget, and keeps at most validatorPages pages as well. Where a Save would keep more
	// pages than this, it evicts, of the pages it keeps, the page used least recently that its Save
	// marked evictable (evictable, place): the listing's last page, whose answer names no next
	// page, a partly filled page, whose answer holds fewer than validatorFullPage deliveries, and an
	// answer the validator cannot read as one. The page the Save saves is one of the pages it keeps,
	// the one used most recently: where it is evictable, the count evicts it only where no other page
	// kept is evictable, and then deletes its keys at once, so each later read of it in a process
	// that holds its answer in memory is answered 304 and saves it again, which evicts it again, NATS
	// reads and writes alone (a Save's, then an eviction's), and its next read in a process started
	// since is a full GET. So the count evicts no full page that names a next page while an evictable
	// page is kept, whatever the pages charge. Named limit: the count can evict an evictable page that
	// main's cache would still have held: past 65,536 kept pages, at most 1 charged full GET per
	// evicted last or partly filled page at its next read, on the listing's App JWT
	// (TestAPartlyFilledLastPageEvictedAtThePageCeilingIsReadInFull,
	// TestTheCountEvictsAPartlyFilledPageBeforeAFullOneUsedLessRecently,
	// TestTheCountKeepsAFullPageThatChargesUnderTheShareOfAPage,
	// TestTheCountEvictsThePageSavedWhereNoOtherPageIsEvictable). Named limit: where the pages kept
	// number more than 65,536, none of them evictable, within validatorBytes, the count evicts the
	// page used least recently of them all: at most 1 charged full GET per page so evicted at its
	// next read, on the listing's App JWT
	// (TestTheCountEvictsThePageUsedLeastRecentlyWhereNoneIsEvictable,
	// TestAPageTheCountEvictsWhereNoneIsEvictableIsReadInFullOnce). More than 65,536 pages within
	// validatorBytes charge 16 KiB a page or less on average. Main shares this event only where those
	// pages' charge, with the other conditional reads of main's Dispatch, passed main's byte bound,
	// memorybudget.Share(limit, 64 MiB, Ceiling), min(max(limit/16, 64 MiB), 1 GiB), 256 MiB for a
	// Dispatch of 4 GiB: main's byte LRU then evicted its least recently used answers too, and each
	// such page's next read was a full GET on main as well. Main does not share it where its bound
	// held them all: main counted no pages.
	validatorPages = 1 << 16
	// validatorFullPage is the count of deliveries a full page of the listing holds: the per_page
	// each read of it asks for (githubapp's deliveriesPerPage).
	validatorFullPage = 100
	// validatorPartBytes bounds the share of a value one key holds, well within the NATS server's
	// max payload, 1 MiB by default; the bucket sets no max value size of its own.
	validatorPartBytes = 256 << 10
	// validatorParts bounds the keys one kept answer takes: 2 MiB in all, past any answer the
	// client's conditional reads keep (a body of at most 1 MiB, with its headers), packed.
	validatorParts = 8
	// validatorIndexEntryBytes is the size of a page's entry in the index: its ID, its charge, the
	// revision of its first key, the minute of its last Save and whether the count may evict it.
	validatorIndexEntryBytes = 8 + 4 + 8 + 4 + 1
	// validatorIndexParts bounds the keys of the index, which names at most validatorPages pages.
	validatorIndexParts = (1 + validatorPages*validatorIndexEntryBytes + validatorPartBytes - 1) / validatorPartBytes
	// validatorIndexVersion is 5 since an entry says whether the count may evict its page; an index
	// of an earlier version reads as none, which the next Save replaces.
	validatorIndexVersion = 5
	// validatorIndexTries bounds the writes of the index one Save makes to place its page: its
	// first and at most 3 more, each after another writer's index write won the compare-and-set,
	// over the index read again.
	validatorIndexTries = 1 + 3
	// validatorRefreshAge is how old a kept answer may be at a Load before the Load saves it again,
	// the same answer with fresh keys, so that a page GitHub keeps answering 304, which saves
	// nothing, is not removed by the bucket's TTL, 72 hours (topology/topology.go). The age runs
	// from the time the NATS server stored the page's first key, on the server's clock, the clock
	// that runs the TTL, to the loading process's clock; the saving process's clock plays no part.
	// Named limit: a page no Load saves again in the 71 hours between validatorRefreshAge and that
	// TTL after its last Save loses its answer to the TTL, so the listener sends at most 1 charged
	// full GET per page after 71 h without a read, where main's memory kept the answer for the life
	// of its process. A refresh that fails counts as a failed save (limit C, ListingValidator's
	// named limits) and is logged: a page whose every refresh fails in those 71 hours loses its
	// answer 72 hours after its last Save however often it is read, at most 1 charged full GET at
	// its next read (TestAFailedRefreshIsLoggedAndItsAnswerLoaded). A loading process whose clock
	// runs d behind the NATS server's refreshes a page d late, so the 71 hours are 71 h - d; one
	// whose clock runs d ahead refreshes d early, and, where d is an hour or more, at every Load, at
	// most 1 refresh a Load (TestARefreshAgeRunsFromTheBucketsTime,
	// TestAPageNoListenerReadsFor71HoursIsReadInFullOnce).
	validatorRefreshAge = time.Hour
	// validatorUsedEvery bounds how long after a Load notes its page as used the process's timed write
	// of the pages it noted since its last Save to validator.used is sent: the write starts
	// validatorUsedEvery less githubapp.DurableReadTimeout after the first page it noted since its
	// last write, and its end is validatorUsedEvery after that page was noted (flushDelay, flushUsed).
	// The NATS client sends the write only where that end has not passed when it checks it, right
	// before it publishes, and waits for the reply until the end. The end does not bound when the
	// server stores a write already sent: a write whose reply misses the end is logged as failed and
	// may still be stored later. Writes start at least validatorUsedEvery less
	// githubapp.DurableReadTimeout apart, 8 seconds, while Loads find answers.
	validatorUsedEvery = 10 * time.Second
	// validatorUsedPages bounds the pages validator.used names: as many 8-byte IDs as one key holds
	// after its version byte, the newest.
	validatorUsedPages = (validatorPartBytes - 1) / 8
	// validatorUsedVersion is the version byte of validator.used.
	validatorUsedVersion = 1
)

var errValidatorTooLarge = errors.New("the value is larger than the bucket keeps")

// ListingValidator keeps the answer GitHub gave each page of the App webhook's delivery listing
// that a sweep reads, with its ETag, in the bucket open opens, for the client's conditional reads
// (githubapp.ConditionalReads.KeepDurably). A listener started later then sends each such page with
// the kept ETag, and GitHub answers an unchanged page with a 304, which does not count against the
// App's rate limit, as main's Dispatch, which ran the sweep, kept every page's answer in memory.
//
// Each page's answer is kept under hook's key validator.<page>, where page is the hex of the first
// 8 bytes of the SHA-256 of the page's read key, the key the client names for the answer, and,
// past validatorPartBytes, under validator.<page>.<gen>.<part>, at most validatorParts keys a page,
// where gen is the hex of the answer's generation, 8 random bytes each Save draws. The first key
// holds the read key, the count of keys, the generation and the SHA-256 of the whole answer, so a
// page another read key shares an ID with, or an answer whose later keys a newer Save deleted
// between a Load's reads, loads as no answer. The index, under hook's key validator and, past
// validatorPartBytes, validator.index.<gen>.<part>, names each page kept with its charge, what
// main charged the answer it kept (githubapp.DurableCharge: the capacity main gave the encoded
// answer, its key and validatorEntryBytes; a value the client did not pack charges its own length
// in place of the answer's), the revision of its first key, the minute of its last Save and
// whether the count may evict it (evictable); the pages are named most recently used first. A Save
// puts the pages loaded since the last Save first, the newest first, and the page it saves before
// them, then keeps the longest run of pages from the front within validatorBytes charged, as main's
// byte LRU kept, and, past validatorPages pages, evicts of those the evictable page used least
// recently (place, validatorPages), and deletes the keys of the pages it evicts: so it evicts a page
// the last sweep read only where the pages used since charge past validatorBytes, past what main's
// cache kept, or past the count. It drops from the index, with no delete, each page last saved more
// than 72 hours ago, whose keys the bucket's TTL has removed (topology/topology.go).
//
// Compare-and-set: a Save is made over last, the revision of the page's first key its caller last
// loaded or saved, 0 for none (githubapp.DurableRead). It writes the later keys of its own
// generation first, then the first key, created where last is 0 and otherwise updated only at
// revision last; only where that write wins does it delete the later keys of the answer it
// replaced, and only then does it write the index, naming the page at the revision its first
// key's write answered. Where the first key is no longer at last, because another process saved
// the page since, the bucket answers a conflict, and the Save keeps nothing and writes no index: it
// deletes the later keys it wrote and answers an error that wraps githubapp.ErrDurableSaveStale.
// So an answer saved from a read older than another process's Save never replaces any key of the
// newer answer, and, since the client adopts only an answer of a revision newer than the one it
// last loaded or saved, neither the store nor a process's memory goes back to the older answer. A
// later key's write that fails deletes the later keys the Save wrote, which no first key names. A
// first key's write that answers another error, whose outcome is unknown, is read back: where the
// key holds the Save's generation the write landed and the Save goes on; otherwise the Save
// deletes nothing, since the write may yet land and name its later keys, and answers the error. A
// Load takes an answer only where every key it names holds it whole: a later key missing, or one
// short, or a value whose SHA-256 is not the first key's, loads as no answer, and is logged.
//
// The index is written the same way, over the revision the Save read, and names a page only at
// the revision the bucket holds: after each read of the index, and before its write, the Save
// reads the page's first key again and places the page only while that key is still at the
// revision its own write answered; where it is not, another Save replaced or withdrew the answer
// since, and the Save writes no index and answers an error that wraps
// githubapp.ErrDurableSaveStale. Where another writer's index write wins first, the Save reads the
// index and the page's first key again, at most validatorIndexTries writes. A Save whose index
// write fails deletes the first key it wrote, by compare-and-set over the revision it wrote, and
// its later keys (withdraw), so that no page lives that the index does not name; where those
// deletes are made, it then writes the index once, by compare-and-set over the revision it read
// (dropFromIndex): without the page where the index names it at that revision or an earlier one,
// whose keys are gone, the answer the Save replaced among them, and otherwise as it read it. So a
// Save that read the index before that write, and the page's first key before the withdraw, loses
// its compare-and-set, reads both again and finds the page gone. An eviction reads the evicted
// page's first key and deletes the page's keys only where that key is still at the revision the
// index names, by compare-and-set over it, so a page another process saved since the index was read
// keeps its keys. So the index names each page's live answer, at the revision it holds, and the
// pages it names are the pages the bucket keeps, but for the keys and entries a failure leaves (the
// named limits).
//
// Recency: a Load that finds an answer notes its page as used, in memory (use). validatorUsedEvery
// less githubapp.DurableReadTimeout after the first page it noted since its last write, the process
// writes the pages it noted since its last Save and has not written, the oldest first, to hook's
// key validator.used (flushUsed), by compare-and-set over the revision it read, after the pages
// that key names that it did not note, which another process, stopped since perhaps, wrote, where
// no Save wrote the index after the key's last write (writeUsed); at most validatorUsedPages, the
// newest. That write is sent only before its end, validatorUsedEvery after the first page was noted
// (validatorUsedEvery states what the end does not bound); one that fails is logged and set to run
// again while pages stay noted. The listener's sweep writes them once more, within about
// githubapp.DurableReadTimeout (FlushListingValidator states the wait before it), before it lets
// another process take the hook's lease: at the end of each pass, before it marks the lease idle,
// and at a stop, before it releases the lease (FlushListingValidator, Sweeper.BeforeLeaseYield,
// TestThePagesUsedAreWrittenBeforeTheLeasePasses). Only the listener's sweep saves pages, and it
// sends a listing request only while it holds the hook's lease (limitHeld), so where that write
// succeeds, and the process held its lease until then, no other process's Save runs between its
// last Load and the write. A write that succeeds drops from the pages noted those it named, but a
// page a Load noted again since the write took them (dropWritten): the key names them, and the next
// Save, this process's too, places them from the key, in the order the key's writes gave them, so a
// process that takes the lease back places no page it wrote after a page another process read later
// and wrote, where its Save reads the key
// (TestAHolderThatTakesTheLeaseBackPlacesThePagesInTheOrderTheyWereRead,
// TestAPageLoadedAgainWhileItsWriteRunsStaysNoted). So a write where no page was noted since the
// last write that succeeded writes nothing. The process keeps, until its next Save, the pages each
// such write took, those encodeUsed left out of the key included, with the revision of the key the
// write answered (publish), and that Save places first those a write took whose revision is later
// than the index's, as the Save reads the index: no Save wrote the index since that write, so none
// placed them (unplaced). So where that Save's read of the key fails, it still places the pages its
// process wrote, as main's LRU placed each read
// (TestASaveThatCannotReadThePagesUsedPlacesThePagesItsProcessWrote); where the key left some of
// them out for want of room, it places those too
// (TestASaveKeepsThePagesAWriteOfThePagesUsedLeftOut); a page the key names takes the place the key
// gives it; and a page another process's Save placed since is not placed again, ahead of a page
// that process read later (TestASaveThatCannotReadThePagesUsedLeavesThePagesAnotherSavePlaced). A
// Save reads that key, as each write of it does, from the leader of the bucket's stream
// (getFromLeader), not with a direct get, which a copy of the stream a write behind may answer
// (bus.KeyValue.Get), so that it finds each write of the key that succeeded
// (TestTheReadsOfThePagesUsedGoToTheStreamsLeader); it puts the key's pages first in the index,
// where the key's revision is later than the index's, then those its process noted and has not
// written, and, once the index is written, deletes the key by compare-and-set over the revision it
// read; a read of the key that fails is logged, and that Save places those its process noted and
// has not written, and those unplaced answers, alone. A key older than the index is one a Save
// wrote the index after and did not delete: that Save placed the key's pages and then failed to
// delete it, or failed to read it and placed of its pages those its own process wrote alone
// (unplaced). So a Save places none of such a key's pages, which would go first again, ahead of the
// pages saved since, where main's LRU, which noted each read as it was made, put none of them
// (recentPages.at; TestASaveAfterAFailedReadOfThePagesUsedPlacesNoneOfThemLate,
// TestAPageAnotherProcessWroteBeforeAFailedReadOfThePagesUsedIsNotPlacedLate); and a write of the
// key keeps none of them: it keeps the pages the key names only where the key is later than the
// index, as its process last wrote the index, or read its first key from the stream's leader, since
// it started or last let the lease pass, and otherwise as it then reads that key from the leader
// (writeUsed, latestIndex; TestAWriteOfThePagesUsedLeavesOutThePagesOfAKeyOlderThanTheIndex). A
// Save that fails keeps its process's pages noted, and those its writes took; where its clean-up
// writes the index (dropFromIndex), which leaves the key and those writes older than the index, it
// notes again the pages it would have placed first, the key's included, so that its process writes
// them again and its next Save places them
// (TestAFailedSaveWhoseCleanUpWritesTheIndexNotesItsPagesAgain). A process writes the key only
// while none of its Saves runs (usedMu), so the key names no page a Save placed once that Save
// deleted it. So a page read since the last Save keeps its place across a restart, as main's LRU,
// which outlived the listener, kept it, but for the named limits.
//
// Bounds: at most validatorPages pages and validatorBytes charged, in at most validatorIndexParts+
// validatorPages+validatorBytes/validatorPartBytes+1 live keys (69,640) between Saves, each value
// at most validatorPartBytes plus its head. Each Load reads the page's keys: at most validatorParts
// reads, 1 for an answer of one key, and no other. Each Save reads the page's first key; writes the
// page's keys, at most validatorParts, and reads the first key back where its write's outcome is
// unknown; deletes the later keys of the answer it replaced, or, where it loses, those it wrote,
// each key at most once after its write; reads validator.used, from the stream's leader; reads the
// index, at most validatorIndexParts reads (1 for at most 10,485 pages), and the page's first key,
// and writes the index, at most validatorIndexParts writes, at most validatorIndexTries times, or,
// where that fails, deletes the page's keys and reads and writes the index once more, without the
// page; deletes validator.used where it held pages; and reads the first key of each page evicted
// and deletes its keys, at most validatorParts each. Each write of validator.used is 1 read, from
// the stream's leader, and 1 write, and none where no page was noted since the last write that
// succeeded; where the key names pages the write did not note and its process has not written the
// index, or read its first key from the stream's leader, since it started or last let the lease
// pass, it first reads that key from the leader, 1 read more (latestIndex), at most 1 that lands
// per pass, since FlushListingValidator ends each; timed writes start at least validatorUsedEvery
// less githubapp.DurableReadTimeout, 8 seconds, apart while Loads find answers, and the listener's
// sweep makes 1 more at the end of each pass, before it marks the lease idle, and 1 at a stop,
// before it releases the lease. For pages of one key, at most 10,485 of them, with no other writer,
// a Load is 1 read and a Save 4 reads and 2 writes, so a sweep that reads P pages, saves S of them
// and lasts D makes P+4*S reads and 2*S writes of these keys, and at most
// D/(validatorUsedEvery-githubapp.DurableReadTimeout)+2 reads and as many writes of validator.used,
// one of them at the pass's end or the stop, 1 more of each at a stop after a pass whose last write
// failed, and at most as many deletes of it, and one more for a key an earlier process left, and at
// most as many reads of the index's first key from the stream's leader, of which at most 1 lands.
// Each read of validator.used is one NATS request, a STREAM.MSG.GET the stream's leader answers, as
// many as a direct get, and no GitHub request. A Save makes that read within the
// githubapp.DurableReadTimeout, 2 seconds, its caller gives it (githubapp's saveDurable), before
// its reads and writes of the index, as it made the direct get that read replaces; the time the
// read adds to a Save over a direct get, which a copy nearer than the leader may answer, is
// unknown: it was not measured. The leader answers each write the Save makes before and after that
// read too, so a leader that does not answer fails the Save with or without it; a Save its end cuts
// off is a failed Save (Limit C). A process keeps in memory the IDs of the pages loaded since its
// last Save and not written, at most validatorPages, with the generation of each one's last note
// (notedGen), and of the pages its writes took since that Save, at most validatorPages, 16 bytes
// each, with the revision of each one's last write (published), and the revision of the index it
// last read or wrote, 8 bytes, with whether it is the latest (indexSeen, indexKnown); a Save places
// those with no request more (unplaced), and a Save that fails notes its pages again with none
// (recentPages.at).
//
// Refresh: a Load that finds a page's answer stored validatorRefreshAge ago or more saves it again,
// over the revision it read, the same answer under fresh keys, before the client sends the page's
// conditional read, so that an answer GitHub keeps confirming with 304s, which save nothing
// (githubapp.KeepDurably), outlives the bucket's TTL as main's memory did. It sends GitHub nothing.
// A refresh is a Save of the first key the Load read: typically 3 reads and 2 writes, at most the
// Save bounds above; it happens at most once per page per validatorRefreshAge, so a sweep that
// reads P pages makes at most P refreshes, and a page read every sweep at most one an hour. A
// refresh that fails leaves the answer loaded and is logged, at WARN but where another process
// saved the page since; the next Load tries again.
//
// Named limits. A page no Load saves again in the 71 hours between validatorRefreshAge and the
// bucket's 72-hour TTL after its last Save loses its answer to the TTL, and its next read is
// answered in full: at most 1 charged full GET per page after 71 h without a read; a refresh that
// fails counts as a failed save (validatorRefreshAge, which states what the clocks change). Limit
// C: a failed validator load or save gives at most 1 charged full GET per page per failed load, and
// per failed save at most 1 at a later load of that page plus, when its index clean-up also fails,
// at most 1 for one page the stale entry displaces; on the listing's App JWT. A Load that fails is
// logged by the client, a Load that finds keys it cannot read whole and a refresh that fails here,
// one line each (TestAFailedValidatorLoadCostsOneChargedFullGetThenNone,
// TestAnUnreadableKeptPageIsLogged, TestAFailedRefreshIsLoggedAndItsAnswerLoaded). A stale entry is
// left only where a Save's index write fails and then the clean-up's one index write fails too or
// loses its compare-and-set to another writer of the index
// (TestASaveCannotNameAPageWithdrawnBeforeItsIndexWrite); it is logged, and the index names the
// page, whose keys are gone, until a Save of the page replaces the entry, the byte bound or the
// count evicts it or 72 hours pass, holding one place and its charge, at most what main charged one
// answer. Named limit, the stale entry's bound in bytes: at the count it displaces one page; at the
// byte bound it displaces, at a Save, pages that, but the first of them, charge less in all than it
// does, so that in a 64 KiB bound a stale entry of 32 KiB ahead of four pages of 8 KiB displaces
// three of them at a Save of 24 KiB, where none is displaced without it
// (TestAStaleIndexEntryDisplacesPagesWithinItsCharge); at most 1 charged full GET per page it
// displaces, each page at most once, since a page read again is placed ahead of the entry, on the
// listing's App JWT (TestAPageAStaleEntryDisplacesIsReadInFullOnce). Main shares no such event:
// main kept its answers in the memory of its Dispatch, with no store whose write could fail, so no
// entry there named an answer main did not hold. Named limit, recency: a page loaded less than
// validatorUsedEvery, 10 seconds, before its listener stops or stalls without a write of it before
// the hook's lease passes on (a kill; a write that fails; or a stall of the process past its lease,
// LeaseFor, in which another process takes the lease and saves first), and not loaded since, and,
// of more than validatorUsedPages, 32,767, pages loaded since the last Save, each but the newest
// validatorUsedPages where another process's Save writes the index, or their process stops, before
// their process's next Save (unplaced), keep the places the last Save gave them: at most 1 charged
// full GET per such page at its next read, only where the byte bound or the count evicts it before
// that read, on the listing's App JWT (TestAPageReadBeforeARestartKeepsItsPlaceAtTheByteBound,
// TestAPageWhoseRecencyAStopLosesIsReadInFullOnce). Main shares neither case while its Dispatch,
// which ran the sweep, runs on: main's Dispatch kept its memory, and each place in it, across a
// stop of the listener, and main's LRU noted each read as it was made, any number of them. A stop
// of main's Dispatch lost every answer main kept, so each page's next read after it was a full GET
// on main; the bucket keeps the answers and their places across a stop of Dispatch. So main shares
// a stop of the listener only where its Dispatch stopped too, and there main lost more: the answer
// of every page, not these places alone.
//
// Named limit, recency, failed writes: where this process's writes of validator.used fail (a read
// or compare-and-set of the key, or a read of the index's first key from the stream's leader
// (latestIndex), fails, another writer's write overtakes it, or the write's end passes before it is
// sent or before its reply comes: validatorUsedEvery after the Load that set a timed write,
// githubapp.DurableReadTimeout after the start of the write before the lease passes on; a write
// whose reply came late may still be stored), or a Save's read of that key fails, the pages this
// process loaded since its last Save and has not written, and the pages that key names, keep the
// places the last Save gave them until a write of the key lands or a Save places them: this
// process's next Save places those it has not written, and those it wrote that no Save placed since
// (unplaced), and the next Save whose read of the key lands places the key's, where no Save wrote
// the index after the key's last write (recentPages.at). So a Save whose read of the key fails
// leaves the pages the key names that this process did not write, another process's, in the places
// the last Save gave them: no later Save places them, since a later place would put them ahead of
// the pages saved since; and a write of the key by a process whose lease lapsed that lands between
// a Save's read of the key and its write of the index leaves the pages it adds in those places too.
// Where this process's write before it lets the lease pass fails, it holds the pages it noted by
// then apart (heldGen), read before another process could take the lease, and its next write or
// Save puts them before the pages the key names where a writer changed the key since that write
// read it (heldRev), and after them otherwise, so that no page another process read after the lease
// passed goes behind them (TestAFailedWriteBeforeTheLeasePassesKeepsTheOrderOfReads); a held page
// a writer since read again keeps that writer's later place in the key (readAgain); and where
// another process's Save wrote the index after that write read the key, as an index later than
// heldIndex shows, its next write or Save places none of them, so that no page that Save placed
// goes behind them (TestAHeldPageDoesNotGoAheadOfAnotherProcesssSave). Named limit, held pages:
// the pages the key named when that write read it go behind them too where a writer changed the
// key since, though read before them; where its read failed, any change is taken as one; where
// this process's Save fails and its clean-up writes no index, it notes them again as read after
// the lease passed, or, where its index write may have landed, keeps them for its next Save, which
// places them first where the index is unchanged; after more than one such failed write before a
// write or Save takes them, the last one's read orders all of them; where another process's Save
// wrote the index since, they keep the places the last Save before them gave them, behind the
// pages that Save placed that were read before them; and where that write could not read the
// index, this process had not seen its latest revision, and the key was not later than it or could
// not be read, they keep those places too, though no Save wrote the index since. At most 1 charged
// full GET per page so put behind, at its next read, only where the byte bound or the count evicts
// it before that read, on the listing's App JWT. A stop of this process before then leaves them in
// those places. Each failure is logged at WARN, and a failed timed write runs again
// validatorUsedEvery less githubapp.DurableReadTimeout later while pages stay noted. At most
// 1 charged full GET per such page at its next read, only where the byte bound or the count evicts
// it before that read, on the listing's App JWT. Named limit, lapsed holder: a Save of a process
// whose lease lapsed that writes the index after indexSeen, the revision of the index the holder
// last wrote or read, and leaves validator.used at a revision later than indexSeen (its read of the
// key failed, or its delete of it failed or found a later write), leaves the holder taking
// indexSeen as the index's revision until it next lets the lease pass (latestIndex): the holder's
// next write of the key keeps that key's pages, and its next Save places them first, ahead of the
// pages saved since. The lapsed process logs a failed read of the key at WARN; a failed delete of
// it is not logged. At most 1 charged full GET per page that late placement pushes out, at its next
// read, only where the byte bound or the count evicts it before that read, on the listing's App
// JWT, which githubapp's DeliveryPage signs each listing read with. Each page it pushes out is one
// of the pages the bounds below evict in the hour of that eviction: the late placement changes
// which pages are evicted, not how many; the lapsed process's Saves, at most 22 a lapse, count in S
// in the hour it makes them. Main shares no such event: main's LRU noted each read in the memory of
// its Dispatch, with no write that could fail; a stop of main's Dispatch lost every answer main
// kept, not these places alone. Per hour, while the writes keep failing: at most 1 charged full GET
// per page the byte bound or the count evicts in that hour. The bounds evict at most 461,558 pages
// of a hook's index in an hour in which the lease passes to no other listener process and no
// process whose lease lapsed before the hour sends a listing request or makes a Save, and over H
// such hours at most 65,536 plus 396,022 for each hour; each time the lease passes to another
// listener process adds at most 22, and 44 where it passes because the holder's lease lapsed; and
// each process whose lease lapsed before the hour, and that in it sends the request it checked
// before the lapse or makes the Saves of a request it sent before the hour, adds at most 22. No
// code bounds how often the lease passes in an hour: a listener releases it at each stop
// (Sweeper.Run), and the operator's command at the end of each run (RunUntilComplete), and no code
// bounds how often listeners stop or the command runs. The lease passes by lapsing at most once per
// LeaseFor, 13 times an hour, where the processes' clocks agree, since each take or renewal of it
// sets its end LeaseFor ahead (acquireLease). So an hour in which the lease passes K times, L of
// them by lapsing, and in which S processes whose lease lapsed before the hour send the request
// they checked before the lapse or make the Saves of a request they sent before the hour, evicts at
// most 461,558 + 22*K + 22*L + 22*S pages. K has no bound in the code, nor has S, so no finite
// hourly maximum holds unconditionally: the figure is per handover, at most 22 pages for each time
// the lease passes and 22 more for each lapse, in whichever hour the old holder sends its request
// or makes its Saves. The derivation: only the holder of the hook's lease sweeps (Sweeper.Holder,
// LeaseFor); its sweep sends a listing request at most once per ListingPace, 200 ms, within a pass
// (sweepRun.read), and waits at least twice leaseRetry, 10 s, after each pass (Sweeper.Run), and
// the listener sets no MaxListingPages, so no count of pages ends a pass: at most 18,001 listing
// requests an hour from one process. Its sweep reads the lease right before each request
// (limitHeld), so each time the lease passes, the new holder's first request may follow the last
// request of the one before by less than ListingPace, 1 request more; where it passed because the
// old holder's lease lapsed, as only a holder that stalled past LeaseFor less leaseRenewAfter
// between that read and its request lets it, the old holder may still send that request, 1 more,
// when it resumes, which no code bounds: in the hour of the lapse or a later one, where it is S. A
// holder that stalls past its lease after a request's call ends and before that request's Saves
// (readListPage, between the call and saveDurableStep) makes them when it resumes, each within a
// DurableReadTimeout of its own, with no end of the call's and no read of the lease
// (saveDurableStep, saveDurable), and reads the lease only before its next request (limitHeld): the
// Saves of 1 request more, in the hour of the lapse or a later one, where it is S. After a lapse
// the old holder sends that 1 request or makes those Saves, not both, since it reads the lease
// after a request's Saves and before the next request. A request follows at most 10 redirects,
// net/http's default, since the client sets no CheckRedirect: at most 11 trips, each a page of its
// own. A request loads each trip's page at most once, that Load saves it again at most once (a
// refresh), and the request saves each page's answer at most once (durableStep): at most 22 Saves a
// request, 396,022 an hour from one process. A Save adds at most 1 page to the index, since place
// drops the saved page's own entry, and each eviction removes a page the index names: one of at
// most validatorPages, 65,536, at the start of the hour, or one a Save added in it. Where GitHub
// redirects no listing request: at most 36,002 Saves and 101,538 evictions in such an hour. One
// Save evicts at most 1 page by the count, and by the byte bound pages that, but the first of them,
// charge less in all than the page saved, so one Save of a large page can evict many small ones;
// the totals above still hold.
//
// Keys a writer could not delete, because it stopped mid-Save or the delete failed, and the later
// keys of a first key's write whose outcome was unknown and that did not land, stay until the TTL.
// The handle open answers is kept until a read or write of it fails.
func ListingValidator(open func(context.Context) (bus.KeyValue, error), hook string) githubapp.DurableRead {
	return &listingValidator{open: open, key: (&Sweeper{Hook: hook}).key(validatorKey), maxPages: validatorPages, maxBytes: validatorBytes,
		refreshAge: validatorRefreshAge, usedEvery: validatorUsedEvery, usedPages: validatorUsedPages, now: time.Now}
}

type listingValidator struct {
	open     func(context.Context) (bus.KeyValue, error)
	key      string
	maxPages int
	maxBytes int64
	// refreshAge is validatorRefreshAge, and now the clock the age of a kept answer and a save's
	// minute are read from.
	refreshAge time.Duration
	now        func() time.Time
	// usedEvery is validatorUsedEvery; where it is 0 the pages loaded since the last Save are noted
	// in memory alone.
	usedEvery time.Duration
	// usedPages is the most pages a write of validator.used names, the newest: validatorUsedPages,
	// which a test lowers, and validatorUsedPages where it is 0 or less (encodeUsed).
	usedPages int
	// log is where the validator logs, slog.Default where nil.
	log *slog.Logger

	// usedMu keeps this process's writes of validator.used (writeNoted) and its Saves from running
	// at once.
	usedMu sync.Mutex

	mu     sync.Mutex
	kv     bus.KeyValue
	opened bool
	// used names the pages loaded since the last Save and not written since they were last noted,
	// oldest first (use), which that Save moves to the front of the index so that a page read
	// unchanged keeps its place; flush is the pending write of them to validator.used, nil where none
	// is pending, and flushBy that write's end, usedEvery after it was set (armFlush), after which it
	// is not sent and its reply not awaited. usedGen counts the notes of pages (use, restoreUsed), and
	// notedGen holds usedGen as each page used names was last noted (markNoted), so that a write that
	// succeeded drops from used the pages it took and no Load noted again since (dropWritten).
	used     []uint64
	notedGen map[uint64]uint64
	flush    *time.Timer
	flushBy  time.Time
	usedGen  uint64

	// published names the pages this process's writes of validator.used that succeeded took since
	// its last Save, those encodeUsed left out of the key included, the oldest write first, each
	// with the revision of the key its last such write answered (publish), at most maxPages, the
	// newest; a Save places first those no Save placed since (unplaced).
	published []publishedPage

	// indexSeen is the latest revision of the index's first key this process read or wrote, and
	// indexKnown reports whether, since the process started or last let the hook's lease pass
	// (FlushListingValidator), it wrote the index or read that key from the stream's leader, so that
	// indexSeen is the index's revision, but for a write of a process whose lease lapsed
	// (latestIndex). usedMu guards both.
	indexSeen  uint64
	indexKnown bool

	// heldGen is usedGen as this process's last write of validator.used before it let the hook's
	// lease pass (FlushListingValidator) failed, 0 where a write or Save took the pages since: a page
	// last noted at or before it is held, read before another process could take the lease
	// (splitHeld). heldRev is the revision of validator.used that write read, unreadRevision where
	// its read failed, and heldKey the pages the key named then (readAgain). heldIndex is the later of
	// the index's revision as the process knew it then (latestIndex, or indexSeen where that read
	// failed) and heldRev, where read: a write to the bucket after that write read the key answers a
	// later revision, so an index later than heldIndex is one another process's Save wrote since
	// (writeUsed, recentPages.at). usedMu guards all four.
	heldGen   uint64
	heldRev   uint64
	heldKey   []uint64
	heldIndex uint64
}

// unreadRevision stands for the revision of validator.used a failed read did not learn (heldRev).
const unreadRevision = ^uint64(0)

// validatorEntry is a page the index names: its ID (readID), its charge, the revision of its first
// key, as the Save that wrote it answered, the minute of its last Save, and whether the count may
// evict it (evictable).
type validatorEntry struct {
	page      uint64
	charge    uint32
	revision  uint64
	savedAt   uint32
	evictable bool
}

// publishedPage is a page a write of validator.used that succeeded took (publish), and the
// revision of the key that write answered.
type publishedPage struct {
	page     uint64
	revision uint64
}

func readID(read string) uint64 {
	sum := sha256.Sum256([]byte(read))
	return binary.BigEndian.Uint64(sum[:8])
}

func minuteOf(at time.Time) uint32 { return uint32(at.Unix() / 60) }

// newGeneration draws the generation of the value a Save writes, which names its later keys, so
// that no two Saves write one later key.
func newGeneration() (uint64, error) {
	var drawn [8]byte
	if _, err := rand.Read(drawn[:]); err != nil {
		return 0, fmt.Errorf("draw the generation of the listing's validator: %w", err)
	}
	return binary.BigEndian.Uint64(drawn[:]), nil
}

// partKeys names the keys of a kept value: its first key at part 0, whatever its generation, and
// each later key under its generation.
type partKeys func(gen uint64, part int) string

func generationText(gen uint64) string {
	return hex.EncodeToString(binary.BigEndian.AppendUint64(nil, gen))
}

func (v *listingValidator) pageKeys(page uint64) partKeys {
	base := v.key + "." + hex.EncodeToString(binary.BigEndian.AppendUint64(nil, page))
	return func(gen uint64, part int) string {
		if part == 0 {
			return base
		}
		return base + "." + generationText(gen) + "." + strconv.Itoa(part)
	}
}

func (v *listingValidator) indexKeys(gen uint64, part int) string {
	if part == 0 {
		return v.key
	}
	return v.key + ".index." + generationText(gen) + "." + strconv.Itoa(part)
}

// usedKey is validator.used, which names the pages loaded since the last Save (flushUsed).
func (v *listingValidator) usedKey() string { return v.key + ".used" }

func (v *listingValidator) logger() *slog.Logger {
	if v.log != nil {
		return v.log
	}
	return slog.Default()
}

func (v *listingValidator) bucket(ctx context.Context) (bus.KeyValue, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.opened {
		return v.kv, nil
	}
	kv, err := v.open(ctx)
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open the webhook redelivery bucket for the listing's validators: %w", err)
	}
	v.kv, v.opened = kv, true
	return kv, nil
}

func (v *listingValidator) forget() {
	v.mu.Lock()
	v.kv, v.opened = bus.KeyValue{}, false
	v.mu.Unlock()
}

// use notes page as loaded since the last Save and sets a write of the pages noted (armFlush).
func (v *listingValidator) use(page uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.used = slices.DeleteFunc(v.used, func(used uint64) bool { return used == page })
	if len(v.used) >= v.maxPages {
		v.dropOldest(len(v.used) - v.maxPages + 1)
	}
	v.used = append(v.used, page)
	v.usedGen++
	v.markNoted(page)
	v.armFlush()
}

// markNoted records page as noted at usedGen (notedGen). The caller holds v.mu.
func (v *listingValidator) markNoted(page uint64) {
	if v.notedGen == nil {
		v.notedGen = make(map[uint64]uint64)
	}
	v.notedGen[page] = v.usedGen
}

// dropOldest drops the count oldest pages used names, with their notes. The caller holds v.mu.
func (v *listingValidator) dropOldest(count int) {
	for _, page := range v.used[:count] {
		delete(v.notedGen, page)
	}
	v.used = slices.Delete(v.used, 0, count)
}

// armFlush sets flushUsed to run flushDelay from now, and to end by flushBy, usedEvery from now,
// where usedEvery is set and no write is pending. The caller holds v.mu.
func (v *listingValidator) armFlush() {
	if v.usedEvery > 0 && v.flush == nil {
		v.flushBy = time.Now().Add(v.usedEvery)
		v.flush = time.AfterFunc(v.flushDelay(), v.flushUsed)
	}
}

// flushDelay is how long after a page is noted, where no write is pending, the write of the pages
// noted starts: usedEvery less githubapp.DurableReadTimeout, none where usedEvery is shorter, so
// the write has DurableReadTimeout, as each Load and Save has, to be sent and answered by its end,
// usedEvery after the page was noted (validatorUsedEvery).
func (v *listingValidator) flushDelay() time.Duration {
	return max(v.usedEvery-githubapp.DurableReadTimeout, 0)
}

// takeUsed takes, for a Save, the pages noted (used), those held apart (splitHeld) and those the
// writes that succeeded took since the last Save (published), and clears them.
func (v *listingValidator) takeUsed() (own, held []uint64, published []publishedPage) {
	v.mu.Lock()
	defer v.mu.Unlock()
	own, held = v.splitHeld(v.used)
	published = v.published
	v.used, v.notedGen, v.published, v.heldGen = nil, nil, nil, 0
	return own, held, published
}

// splitHeld splits pages, pages noted, the oldest first, into those last noted after heldGen and
// those last noted at or before it, held: read before another process could take the lease after
// this process's write of validator.used failed, and so before any page another process read since.
// The caller holds mu and usedMu.
func (v *listingValidator) splitHeld(pages []uint64) (own, held []uint64) {
	for _, page := range pages {
		if v.heldGen > 0 && v.notedGen[page] <= v.heldGen {
			held = append(held, page)
		} else {
			own = append(own, page)
		}
	}
	return own, held
}

// restoreUsed notes pages again, the oldest first, each at its last place in pages, before the
// pages noted since they were taken, where the Save that took them placed none of them, and sets a
// write of them (armFlush).
func (v *listingValidator) restoreUsed(pages []uint64) {
	if len(pages) == 0 {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	since := make(map[uint64]bool, len(v.used))
	for _, page := range v.used {
		since[page] = true
	}
	restored := make([]uint64, 0, len(pages))
	for i := len(pages) - 1; i >= 0; i-- {
		if !since[pages[i]] {
			since[pages[i]] = true
			restored = append(restored, pages[i])
		}
	}
	slices.Reverse(restored)
	v.usedGen++
	for _, page := range restored {
		v.markNoted(page)
	}
	v.used = append(restored, v.used...)
	if over := len(v.used) - max(v.maxPages, 1); over > 0 {
		v.dropOldest(over)
	}
	v.armFlush()
}

// restorePublished keeps published again, the pages a Save took (takeUsed) and placed none of: the
// Save held usedMu since it took them, so no write took a page since.
func (v *listingValidator) restorePublished(published []publishedPage) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.published = published
}

// flushUsed is the write armFlush sets: it writes the pages noted (writeNoted) within a deadline of
// flushBy, so that the write is sent only before usedEvery after the Load that set it, however long
// the timer or a Save of this process held it back (validatorUsedEvery states what that end does
// not bound); a write that fails is set to run again while pages stay noted.
func (v *listingValidator) flushUsed() {
	v.mu.Lock()
	ctx, cancel := context.WithDeadline(context.Background(), v.flushBy)
	v.mu.Unlock()
	defer cancel()
	v.writeNoted(ctx, true)
}

// FlushListingValidator writes to validator.used, once, the pages store, a ListingValidator, loaded
// since its last Save and has not written, as its pending write would (flushUsed), and drops that
// pending write; it does nothing for any other store. The listener's sweep calls it before it lets
// another process take the hook's lease (Sweeper.BeforeLeaseYield): at the end of each pass, before
// it marks the lease idle, and at a stop, before it releases the lease, so that a page the sweep
// read less than validatorUsedEvery before keeps its place for the sweeper that takes the lease
// next. Its reads and write end within githubapp.DurableReadTimeout of the call. Before them it
// waits, with no bound of its own, for usedMu and mu, which a Load, a Save or a timed write of this
// process holds while it runs, each until its own context ends at the latest. The listener's sweep
// calls it from the goroutine that makes its Loads and Saves, so none of those runs then, and a
// timed write's end is at most DurableReadTimeout after it starts (flushUsed), so the call ends
// within about DurableReadTimeout, the wait included, where each read and write ends when its
// context does. It costs 1 read, from the stream's leader, and 1 write of validator.used where a
// page was noted since the last write that succeeded, none otherwise, and, before that write, 1
// read of the index's first key from the stream's leader where the key names pages the process did
// not note and it has not written the index, or read it so, since it started or last ran
// FlushListingValidator (latestIndex), and sends GitHub nothing; a write that fails is logged. Then
// it takes the index as unknown (indexKnown): once the lease passes, another process may write it.
func FlushListingValidator(ctx context.Context, store githubapp.DurableRead) {
	v, ok := store.(*listingValidator)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, githubapp.DurableReadTimeout)
	defer cancel()
	v.writeNoted(ctx, false)
	v.usedMu.Lock()
	v.indexKnown = false
	v.usedMu.Unlock()
}

// writeNoted writes to validator.used the pages this process loaded since its last Save and has not
// written, after the pages the key names that it did not load where no Save wrote the index after
// the key's last write, by compare-and-set over the revision it read from the stream's leader
// (writeUsed), within ctx, so that a process started later puts them first in the index at its next
// Save, as this one would (save); it drops the pending write (flush). It writes nothing where it
// noted no such page. Once the write succeeds it drops them from the pages noted, but a page a Load
// noted again since it took them (dropWritten): the key names them, and the next Save, this
// process's too, places them from it, in the order the key's writes gave them; it keeps them, those
// encodeUsed left out of the key included, with the revision the write answered (publish), for this
// process's next Save, which places first those no Save placed since (unplaced). A write that
// fails, or that another writer's overtakes, keeps them noted, is logged and, where again is set,
// set to run again while pages stay noted (armFlush), before usedMu is released; where again is not
// set, a write before the lease passes, it holds the pages noted by then apart (heldGen, heldRev),
// so that this process's next write or Save keeps them before the pages another process reads after
// the lease passes.
func (v *listingValidator) writeNoted(ctx context.Context, again bool) {
	v.usedMu.Lock()
	defer v.usedMu.Unlock()
	v.mu.Lock()
	if v.flush != nil {
		v.flush.Stop()
		v.flush = nil
	}
	noted, gen := slices.Clone(v.used), v.usedGen
	rest, held := v.splitHeld(noted)
	v.mu.Unlock()
	if len(noted) == 0 {
		return
	}
	revision, read, key, passed, err := v.writeUsed(ctx, held, rest)
	if err == nil {
		if passed {
			noted = rest
		}
		v.mu.Lock()
		v.dropWritten(gen)
		v.publish(noted, revision)
		v.mu.Unlock()
		v.heldGen = 0
		return
	}
	v.logger().Warn("listing validator: the pages loaded since the last save were not written to the bucket; a listener started before the next save places them where the last save did",
		"key", v.usedKey(), "pages", len(noted), "error", err)
	if !again {
		index := v.indexSeen
		if kv, err := v.bucket(ctx); err == nil {
			if latest, err := v.latestIndex(ctx, kv); err == nil {
				index = latest
			}
		}
		if read != unreadRevision {
			index = max(index, read)
		}
		v.heldIndex = index
		v.mu.Lock()
		v.heldGen, v.heldRev, v.heldKey = v.usedGen, read, key
		v.mu.Unlock()
		return
	}
	v.mu.Lock()
	if len(v.used) > 0 {
		v.armFlush()
	}
	v.mu.Unlock()
}

// dropWritten drops from the pages noted those a write of validator.used that succeeded took, at
// usedGen gen, and no Load noted again since (notedGen). The caller holds v.mu.
func (v *listingValidator) dropWritten(gen uint64) {
	v.used = slices.DeleteFunc(v.used, func(page uint64) bool { return v.notedGen[page] <= gen })
	maps.DeleteFunc(v.notedGen, func(_, noted uint64) bool { return noted <= gen })
}

// publish keeps pages, which a write of validator.used that succeeded at revision took, the oldest
// first, after those earlier writes took, each in place of an earlier entry of its page, at most
// maxPages, the newest (published). The caller holds v.mu.
func (v *listingValidator) publish(pages []uint64, revision uint64) {
	taken := make(map[uint64]bool, len(pages))
	for _, page := range pages {
		taken[page] = true
	}
	v.published = slices.DeleteFunc(v.published, func(kept publishedPage) bool { return taken[kept.page] })
	for _, page := range pages {
		v.published = append(v.published, publishedPage{page: page, revision: revision})
	}
	if over := len(v.published) - max(v.maxPages, 1); over > 0 {
		v.published = slices.Delete(v.published, 0, over)
	}
}

// unplaced answers the pages of published, the oldest write first, whose write answered a revision
// later than index, the revision of the index a Save read: a revision grows with each write to the
// bucket, so no Save, of any process, wrote the index after that write, and none placed them. The
// Save places them first (recentPages.at), so that where its read of validator.used fails, or the
// key left them out (encodeUsed), they still take the places their reads gave them, and a page
// another process's Save placed since is not placed again, ahead of a page that process read later.
func unplaced(published []publishedPage, index uint64) []uint64 {
	var pages []uint64
	for _, kept := range published {
		if kept.revision > index {
			pages = append(pages, kept.page)
		}
	}
	return pages
}

// recentPages is what a Save places first (placeIndex): the pages its process's writes of
// validator.used took since its last Save (published); the pages that key names, the oldest first,
// and its revision, as the Save read them (readUsed), none and 0 where the read failed or the key
// holds none; and the pages its process noted and has not written: those held, noted before a
// failed write before the lease passed (splitHeld), which go before the key's pages where heldFirst
// is set, the key having changed since that write read it (heldRev), and after them otherwise, and
// not at all where the index is later than heldIndex, and the rest (own).
type recentPages struct {
	published []publishedPage
	named     []uint64
	revision  uint64
	held      []uint64
	heldFirst bool
	heldIndex uint64
	own       []uint64
}

// at answers the pages a Save that read the index at revision index places first, the oldest first:
// those of published no Save placed since their write (unplaced), then held where heldFirst is set,
// then those validator.used names, only where its revision is later than index, then held where
// heldFirst is not set, then own (TestAFailedWriteBeforeTheLeasePassesKeepsTheOrderOfReads). It
// places no held page where index is later than heldIndex: another process's Save wrote the index
// after the failed write that held them read the key, and placed pages read after them, which
// would otherwise go behind them; they keep the places the last Save before them gave them
// (TestAHeldPageDoesNotGoAheadOfAnotherProcesssSave). A key older than the index is one a Save
// wrote the index after and did not delete: that Save placed the
// key's pages and then failed to delete it, or failed to read it and placed of its pages those its
// own process wrote alone (unplaced), leaving the rest in the places the last Save gave them.
// Either way no page of it goes first again, ahead of the pages saved since, where main's LRU,
// which noted each read as it was made, put none of them
// (TestASaveAfterAFailedReadOfThePagesUsedPlacesNoneOfThemLate,
// TestAPageAnotherProcessWroteBeforeAFailedReadOfThePagesUsedIsNotPlacedLate).
func (r recentPages) at(index uint64) []uint64 {
	held := r.held
	if index > r.heldIndex {
		held = nil
	}
	pages := unplaced(r.published, index)
	if r.heldFirst {
		pages = append(pages, held...)
	}
	if r.revision > index {
		pages = append(pages, r.named...)
	}
	if !r.heldFirst {
		pages = append(pages, held...)
	}
	return append(pages, r.own...)
}

// seeIndex keeps revision, of the index's first key, as indexSeen where it is later, and sets
// indexKnown where latest is set: revision is that of a write of the index, or of a read of it from
// the stream's leader. The caller holds usedMu.
func (v *listingValidator) seeIndex(revision uint64, latest bool) {
	v.indexSeen = max(v.indexSeen, revision)
	v.indexKnown = v.indexKnown || latest
}

// latestIndex answers the revision of the index's first key: indexSeen where indexKnown is set,
// which an index write that answers an error clears, since it may have landed (placeIndex,
// dropFromIndex, TestAnIndexWriteWhoseReplyIsLostLeavesTheIndexUnknown), since only the holder of
// the hook's lease saves, so no process but one whose lease lapsed wrote the index since; otherwise
// the revision it reads from the stream's leader (getFromLeader), 1 NATS request more, which sets
// indexKnown. The caller holds usedMu.
func (v *listingValidator) latestIndex(ctx context.Context, kv bus.KeyValue) (uint64, error) {
	if v.indexKnown {
		return v.indexSeen, nil
	}
	_, revision, err := v.getFromLeader(ctx, kv, v.indexKeys(0, 0))
	if err != nil {
		return 0, err
	}
	v.seeIndex(revision, true)
	return v.indexSeen, nil
}

// writeUsed writes held and noted to validator.used after the pages the key names that neither
// does, held going before those pages where the key's revision is not heldRev, a writer having
// changed the key since the failed write that held them read it, so that a page another process
// read after the lease passed stays after them, by compare-and-set over the revision it read from
// the stream's leader (getFromLeader), so that it neither drops nor fails on a write another
// process made just before, which a copy of the stream a write behind may not yet hold. It keeps
// those pages only where the key's revision is later than the index's (latestIndex): a key older
// than the index names pages a Save placed, or whose read of the key failed and left them where the
// last Save put them (recentPages.at), which, kept in a write, would go first again at the next
// Save, ahead of the pages saved since. It answers the revision its write answered and the key's
// revision it read, unreadRevision where that read failed, the pages the key named then, and
// whether it left out held (passed). A held page a writer read again since (readAgain) keeps that
// writer's place in the key, later than this process's read of it, as main's LRU kept the later
// read, where the write keeps the key's pages.
// It writes no held page where the index's revision (latestIndex) is later than heldIndex: another
// process's Save wrote the index since the failed write that held them read the key, and placed
// pages read after them, which a held page in the key would go ahead of at the next Save; they keep
// the places the last Save before them gave them (recentPages.at).
func (v *listingValidator) writeUsed(ctx context.Context, held, noted []uint64) (uint64, uint64, []uint64, bool, error) {
	kv, err := v.bucket(ctx)
	if err != nil {
		return 0, unreadRevision, nil, false, err
	}
	value, revision, err := v.getFromLeader(ctx, kv, v.usedKey())
	if err != nil {
		return 0, unreadRevision, nil, false, err
	}
	key := decodeUsed(value)
	passed := false
	if len(held) > 0 {
		index, err := v.latestIndex(ctx, kv)
		if err != nil {
			return 0, revision, key, false, err
		}
		if index > v.heldIndex {
			held, passed = nil, true
		}
	}
	again := v.readAgain(key, revision)
	ours := make(map[uint64]bool, len(held)+len(noted))
	for _, page := range held {
		ours[page] = !again[page]
	}
	for _, page := range noted {
		ours[page] = true
	}
	pages := slices.DeleteFunc(slices.Clone(key), func(page uint64) bool { return ours[page] })
	if len(pages) > 0 {
		index, err := v.latestIndex(ctx, kv)
		if err != nil {
			return 0, revision, key, false, err
		}
		if revision < index {
			pages, again = nil, nil
		}
	}
	held = slices.DeleteFunc(slices.Clone(held), func(page uint64) bool { return again[page] })
	if revision != v.heldRev {
		pages = slices.Concat(held, pages)
	} else {
		pages = append(pages, held...)
	}
	written, err := v.swap(ctx, kv, v.usedKey(), encodeUsed(append(pages, noted...), v.usedPages), revision)
	return written, revision, key, passed, err
}

// readAgain answers the pages key, validator.used at revision, names after its longest first run
// of pages that heldKey names in heldKey's order: a write keeps the key's pages it did not read in
// their order and puts the pages it read after them, so each such page was read, first or again,
// after the failed write that held pages read the key, and so after this process's held read of
// it. None where revision is heldRev, the key unchanged, or where that read failed
// (unreadRevision). The caller holds usedMu.
func (v *listingValidator) readAgain(key []uint64, revision uint64) map[uint64]bool {
	if revision == v.heldRev || v.heldRev == unreadRevision {
		return nil
	}
	at := 0
	for i, page := range key {
		for at < len(v.heldKey) && v.heldKey[at] != page {
			at++
		}
		if at == len(v.heldKey) {
			again := make(map[uint64]bool, len(key)-i)
			for _, page := range key[i:] {
				again[page] = true
			}
			return again
		}
		at++
	}
	return nil
}

// readUsed answers the pages validator.used names, read from the stream's leader (getFromLeader),
// and, where it holds a value, its revision, over which a Save deletes it once the index names
// those pages; none and 0 where it holds no value or the read fails. A read that fails is logged:
// the Save places the pages its process noted and has not written, and those it wrote that no Save
// placed since (unplaced), alone, and the index it writes leaves the key older than the index, so
// no later Save places the key's pages (recentPages.at).
func (v *listingValidator) readUsed(ctx context.Context, kv bus.KeyValue) ([]uint64, uint64) {
	value, revision, err := v.getFromLeader(ctx, kv, v.usedKey())
	if err != nil {
		v.logger().Warn("listing validator: the pages loaded since the last save could not be read from the bucket; this save places only pages this process read since the last save, and the key's other pages keep their places",
			"key", v.usedKey(), "error", err)
		return nil, 0
	}
	if value == nil {
		return nil, 0
	}
	return decodeUsed(value), revision
}

// encodeUsed encodes the pages validator.used names, the oldest first: validatorUsedVersion, then
// each page's 8-byte ID, at most limit, the newest, and at most validatorUsedPages, which one key
// holds; validatorUsedPages where limit is 0 or less.
func encodeUsed(pages []uint64, limit int) []byte {
	if limit <= 0 || limit > validatorUsedPages {
		limit = validatorUsedPages
	}
	pages = pages[max(0, len(pages)-limit):]
	out := make([]byte, 1, 1+8*len(pages))
	out[0] = validatorUsedVersion
	for _, page := range pages {
		out = binary.BigEndian.AppendUint64(out, page)
	}
	return out
}

// decodeUsed answers the pages validator.used names, none for a value it cannot read.
func decodeUsed(data []byte) []uint64 {
	if len(data) == 0 || data[0] != validatorUsedVersion || (len(data)-1)%8 != 0 {
		return nil
	}
	pages := make([]uint64, 0, (len(data)-1)/8)
	for rest := data[1:]; len(rest) > 0; rest = rest[8:] {
		pages = append(pages, binary.BigEndian.Uint64(rest))
	}
	return pages
}

// get reads key: its value, nil where the bucket holds none; its revision, 0 where the bucket holds
// nothing under it; and when the NATS server stored that revision, from which the bucket's TTL
// runs, zero where it holds nothing.
func (v *listingValidator) get(ctx context.Context, kv bus.KeyValue, key string) ([]byte, uint64, time.Time, error) {
	entry, err := kv.GetWithin(ctx, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, 0, time.Time{}, nil
	}
	if err != nil {
		v.forget()
		return nil, 0, time.Time{}, fmt.Errorf("read the listing's validator %s: %w", key, bucketErr(err))
	}
	if entry.Operation() != nats.KeyValuePut {
		return nil, entry.Revision(), entry.Created(), nil
	}
	return entry.Value(), entry.Revision(), entry.Created(), nil
}

// getFromLeader reads key, as get does, but from the leader of the bucket's stream, not with a
// direct get, which on a bucket of several copies a copy a write behind may answer
// (bus.KeyValue.Get): so a Save or a write of validator.used finds each write of it that succeeded.
// It answers the value, nil where the bucket holds none, and the revision, 0 where the bucket holds
// nothing under the key. It is one NATS request, a STREAM.MSG.GET the leader answers, as the
// lease's reads are (readLeaderState), in place of one direct get, and sends GitHub nothing.
func (v *listingValidator) getFromLeader(ctx context.Context, kv bus.KeyValue, key string) ([]byte, uint64, error) {
	entry, err := kv.NewestFromLeader(ctx, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		v.forget()
		return nil, 0, fmt.Errorf("read the listing's validator %s from its stream's leader: %w", key, bucketErr(err))
	}
	if entry.Operation() != nats.KeyValuePut {
		return nil, entry.Revision(), nil
	}
	return entry.Value(), entry.Revision(), nil
}

func (v *listingValidator) put(ctx context.Context, kv bus.KeyValue, key string, value []byte) (uint64, error) {
	revision, err := kv.PutWithin(ctx, key, value)
	if err != nil {
		v.forget()
		return 0, fmt.Errorf("write the listing's validator %s: %w", key, bucketErr(err))
	}
	return revision, nil
}

// swap writes value under key by compare-and-set over last: it creates key where last is 0 and
// otherwise writes it only while the bucket holds revision last of it. Where the bucket holds
// another revision it answers an error that wraps githubapp.ErrDurableSaveStale.
func (v *listingValidator) swap(ctx context.Context, kv bus.KeyValue, key string, value []byte, last uint64) (uint64, error) {
	var revision uint64
	var err error
	if last == 0 {
		revision, err = kv.CreateWithin(ctx, key, value)
	} else {
		revision, err = kv.UpdateWithin(ctx, key, value, last)
	}
	switch {
	case bus.IsCASConflict(err):
		return 0, fmt.Errorf("%w: the listing's validator %s is no longer at revision %d", githubapp.ErrDurableSaveStale, key, last)
	case err != nil:
		v.forget()
		return 0, fmt.Errorf("write the listing's validator %s: %w", key, bucketErr(err))
	}
	return revision, nil
}

func (v *listingValidator) remove(ctx context.Context, kv bus.KeyValue, key string) error {
	if err := kv.DeleteWithin(ctx, key); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		v.forget()
		return fmt.Errorf("delete the listing's validator %s: %w", key, bucketErr(err))
	}
	return nil
}

// removeAt deletes key where the bucket still holds revision of it, and reports whether it did.
func (v *listingValidator) removeAt(ctx context.Context, kv bus.KeyValue, key string, revision uint64) (bool, error) {
	err := kv.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
	switch {
	case err == nil:
		return true, nil
	case bus.IsCASConflict(err), errors.Is(err, nats.ErrKeyNotFound):
		return false, nil
	}
	v.forget()
	return false, fmt.Errorf("delete the listing's validator %s at revision %d: %w", key, revision, bucketErr(err))
}

// splitParts splits value into the values of at most limit keys: the first holds read, the count
// of keys, gen and the SHA-256 of value, then value's first validatorPartBytes; each later key
// holds value's next validatorPartBytes.
func splitParts(read string, value []byte, limit int, gen uint64) ([][]byte, error) {
	count := max(1, (len(value)+validatorPartBytes-1)/validatorPartBytes)
	if count > limit {
		return nil, fmt.Errorf("%w: %d bytes, past %d keys of %d", errValidatorTooLarge, len(value), limit, validatorPartBytes)
	}
	digest := sha256.Sum256(value)
	head := binary.AppendUvarint(nil, uint64(len(read)))
	head = append(head, read...)
	head = binary.AppendUvarint(head, uint64(count))
	head = binary.BigEndian.AppendUint64(head, gen)
	head = append(head, digest[:]...)
	parts := make([][]byte, count)
	for i := range count {
		part := value[min(i*validatorPartBytes, len(value)):min((i+1)*validatorPartBytes, len(value))]
		if i == 0 {
			part = append(head, part...)
		}
		parts[i] = part
	}
	return parts, nil
}

// cutHead reads a first key's value: the read it keeps, its count of keys, the generation of its
// later keys, the SHA-256 of the whole value and the first key's share of it.
func cutHead(head []byte, limit int) (read string, count int, gen uint64, digest [sha256.Size]byte, data []byte, ok bool) {
	length, n := binary.Uvarint(head)
	if n <= 0 || length > uint64(len(head)-n) {
		return "", 0, 0, digest, nil, false
	}
	read, head = string(head[n:n+int(length)]), head[n+int(length):]
	parts, n := binary.Uvarint(head)
	if n <= 0 || parts < 1 || parts > uint64(limit) || len(head)-n < 8+sha256.Size {
		return "", 0, 0, digest, nil, false
	}
	gen, head = binary.BigEndian.Uint64(head[n:]), head[n+8:]
	copy(digest[:], head[:sha256.Size])
	return read, int(parts), gen, digest, slices.Clone(head[sha256.Size:]), true
}

// keptValue is what readParts read of a value's keys: the value, nil where the first key holds
// none, holds another read's, or the keys do not hold it whole; the first key's revision, 0 where
// the bucket holds nothing under it, and when the NATS server stored it (savedAt), from which the
// bucket's TTL runs; and, where the first key holds a head cutHead reads, the count of keys it
// names and the generation of its later keys.
type keptValue struct {
	value    []byte
	revision uint64
	savedAt  time.Time
	count    int
	gen      uint64
}

// readParts reads the value keys keeps for read; with whole false it reads the first key alone,
// and answers no value. With whole true, a value it reads as none though the first key holds one,
// whose head it cannot read, that holds another read's value, whose later key is missing or short,
// or whose keys do not hold the value the first key's SHA-256 names, is logged (missed).
func (v *listingValidator) readParts(ctx context.Context, kv bus.KeyValue, keys partKeys, read string, limit int, whole bool) (keptValue, error) {
	head, revision, savedAt, err := v.get(ctx, kv, keys(0, 0))
	if err != nil {
		return keptValue{}, err
	}
	kept := keptValue{revision: revision, savedAt: savedAt}
	if head == nil {
		return kept, nil
	}
	owner, count, gen, digest, value, ok := cutHead(head, limit)
	if !ok {
		if whole {
			v.missed(keys(0, 0), "its first key holds no head the validator can read")
		}
		return kept, nil
	}
	kept.count, kept.gen = count, gen
	if !whole {
		return kept, nil
	}
	if owner != read {
		v.missed(keys(0, 0), "its first key holds the answer of another read whose key has the same ID")
		return kept, nil
	}
	for part := 1; part < count; part++ {
		data, _, _, err := v.get(ctx, kv, keys(gen, part))
		if err != nil {
			return kept, err
		}
		// A later key missing, or a key before it short of validatorPartBytes, is no answer.
		switch {
		case data == nil:
			v.missed(keys(0, 0), fmt.Sprintf("its key %d of %d is missing", part+1, count))
			return kept, nil
		case len(value) != part*validatorPartBytes:
			v.missed(keys(0, 0), fmt.Sprintf("a key before its key %d of %d is short", part+1, count))
			return kept, nil
		}
		value = append(value, data...)
	}
	if sha256.Sum256(value) != digest {
		v.missed(keys(0, 0), "its keys do not hold the value its first key's SHA-256 names")
		return kept, nil
	}
	kept.value = value
	return kept, nil
}

// missed logs a kept value that reads as none though its first key, key, holds one: one WARN line
// a miss, naming the key and why.
func (v *listingValidator) missed(key, reason string) {
	v.logger().Warn("listing validator: a kept value could not be read whole and is taken as none: a page's read goes out without its validator, or the next Save writes the index anew",
		"key", key, "reason", reason)
}

// writeValue writes parts, a value of generation gen, under keys: the later keys first, then the
// first key by compare-and-set over last (swap). Where that write wins it deletes the later keys
// of old, the value it replaced, and answers the first key's revision. Where a later key's write
// fails, it deletes the later keys it wrote, which no first key names yet, and answers the error.
// Where the first key's write loses, a conflict the bucket answered, it deletes the later keys it
// wrote and answers swap's error. Where the first key's write answers another error, whose outcome
// is unknown, it reads the first key back (landed): where the key holds gen the write landed, and it
// goes on as for a win; otherwise it deletes none of its keys, since the write may yet land and
// name them, and answers the error. A delete that fails leaves its key, and the later keys after
// it, to the bucket's TTL.
func (v *listingValidator) writeValue(ctx context.Context, kv bus.KeyValue, keys partKeys, gen uint64, parts [][]byte, last uint64, old keptValue) (uint64, error) {
	for part := len(parts) - 1; part > 0; part-- {
		if _, err := v.put(ctx, kv, keys(gen, part), parts[part]); err != nil {
			v.removeParts(ctx, kv, keys, gen, part, len(parts))
			return 0, err
		}
	}
	revision, err := v.swap(ctx, kv, keys(gen, 0), parts[0], last)
	switch {
	case errors.Is(err, githubapp.ErrDurableSaveStale):
		v.removeParts(ctx, kv, keys, gen, 1, len(parts))
		return 0, err
	case err != nil:
		landed, ok := v.landed(ctx, kv, keys, gen, len(parts))
		if !ok {
			return 0, err
		}
		revision = landed
	}
	v.removeParts(ctx, kv, keys, old.gen, 1, old.count)
	return revision, nil
}

// removeParts deletes the later keys from, from+1, … below to of generation gen, and stops at the
// first delete that fails.
func (v *listingValidator) removeParts(ctx context.Context, kv bus.KeyValue, keys partKeys, gen uint64, from, to int) {
	for part := from; part < to; part++ {
		if v.remove(ctx, kv, keys(gen, part)) != nil {
			return
		}
	}
}

// landed reads the first key of keys back after a write of it, a value of count keys of
// generation gen, whose outcome is unknown, and answers its revision and true where it holds that
// value's head.
func (v *listingValidator) landed(ctx context.Context, kv bus.KeyValue, keys partKeys, gen uint64, count int) (uint64, bool) {
	head, err := v.readParts(ctx, kv, keys, "", count, false)
	if err != nil || head.count != count || head.gen != gen {
		return 0, false
	}
	return head.revision, true
}

func encodeIndex(entries []validatorEntry) []byte {
	out := make([]byte, 1, 1+len(entries)*validatorIndexEntryBytes)
	out[0] = validatorIndexVersion
	for _, entry := range entries {
		out = binary.BigEndian.AppendUint64(out, entry.page)
		out = binary.BigEndian.AppendUint32(out, entry.charge)
		out = binary.BigEndian.AppendUint64(out, entry.revision)
		out = binary.BigEndian.AppendUint32(out, entry.savedAt)
		var evictable byte
		if entry.evictable {
			evictable = 1
		}
		out = append(out, evictable)
	}
	return out
}

// decodeIndex answers the pages an index names, leaving out an entry whose page an earlier entry
// names, and false for an index of another version or size, which names none and which the next
// Save replaces. No index, an empty value, names none.
func decodeIndex(data []byte) ([]validatorEntry, bool) {
	if len(data) == 0 {
		return nil, true
	}
	if data[0] != validatorIndexVersion || (len(data)-1)%validatorIndexEntryBytes != 0 {
		return nil, false
	}
	var entries []validatorEntry
	seen := map[uint64]bool{}
	for rest := data[1:]; len(rest) > 0 && len(entries) < validatorPages; rest = rest[validatorIndexEntryBytes:] {
		entry := validatorEntry{page: binary.BigEndian.Uint64(rest), charge: binary.BigEndian.Uint32(rest[8:]),
			revision: binary.BigEndian.Uint64(rest[12:]), savedAt: binary.BigEndian.Uint32(rest[20:]), evictable: rest[24] != 0}
		if seen[entry.page] {
			continue
		}
		seen[entry.page] = true
		entries = append(entries, entry)
	}
	return entries, true
}

// readIndex reads the index: what readParts read of its keys, and the pages it names, none for an
// index it cannot read, which is logged (missed) and which the next Save replaces.
func (v *listingValidator) readIndex(ctx context.Context, kv bus.KeyValue) (keptValue, []validatorEntry, error) {
	index, err := v.readParts(ctx, kv, v.indexKeys, "", validatorIndexParts, true)
	if err != nil {
		return keptValue{}, nil, err
	}
	entries, ok := decodeIndex(index.value)
	if !ok {
		v.missed(v.indexKeys(0, 0), "the index is not of version "+strconv.Itoa(validatorIndexVersion)+" or not of whole entries")
	}
	return index, entries, nil
}

// evictable reports whether the count may evict the page whose answer value holds (validatorPages):
// where the answer's Link names no rel="next", the listing's last page; where its body holds fewer
// than validatorFullPage deliveries, a partly filled page; and where value holds no answer the
// client saved (githubapp.DurableAnswer) or a body that is no JSON array.
func evictable(value []byte) bool {
	header, body, ok := githubapp.DurableAnswer(value)
	if !ok || !namesNextPage(header) {
		return true
	}
	var deliveries []json.RawMessage
	if err := json.Unmarshal(body, &deliveries); err != nil {
		return true
	}
	return len(deliveries) < validatorFullPage
}

// namesNextPage reports whether header's Link names a page with rel="next", as the client reads the
// next page's link (githubapp's checkPageRelation).
func namesNextPage(header http.Header) bool {
	for _, field := range header.Values("Link") {
		for part := range strings.SplitSeq(field, ",") {
			_, params, _ := strings.Cut(part, ";")
			for param := range strings.SplitSeq(params, ";") {
				if strings.TrimSpace(param) == `rel="next"` {
					return true
				}
			}
		}
	}
	return false
}

// place answers the index to write once saved is saved, and the pages it evicts: saved first, then
// the pages used since the last Save, the most recent first, then the rest in their order, less
// each page saved before cutoff and any other entry of saved's page, which names an earlier
// revision, since placeIndex places saved only while its page's first key is at saved's revision.
// It cuts that to the longest run from the front within v.maxBytes charged, as main's byte LRU
// kept. Then, while the run names more than v.maxPages pages, it evicts of them the evictable page
// used least recently, saved, the page used most recently, only where no other is evictable, or,
// where none is evictable, the page used least recently, never saved (validatorPages).
func (v *listingValidator) place(entries []validatorEntry, saved validatorEntry, used []uint64, cutoff uint32) (kept, evicted []validatorEntry) {
	fresh := slices.DeleteFunc(slices.Clone(entries), func(entry validatorEntry) bool {
		return entry.page == saved.page || entry.savedAt < cutoff
	})
	for _, page := range used {
		if at := slices.IndexFunc(fresh, func(entry validatorEntry) bool { return entry.page == page }); at > 0 {
			moved := fresh[at]
			fresh = slices.Insert(slices.Delete(fresh, at, at+1), 0, moved)
		}
	}
	kept = append([]validatorEntry{saved}, fresh...)
	var charged int64
	for i, entry := range kept {
		charged += int64(entry.charge)
		if i > 0 && charged > v.maxBytes {
			kept, evicted = kept[:i], slices.Clone(kept[i:])
			break
		}
	}
	pages := max(v.maxPages, 1)
	for len(kept) > pages {
		at := len(kept) - 1
		for i := len(kept) - 1; i >= 0; i-- {
			if kept[i].evictable {
				at = i
				break
			}
		}
		evicted = append(evicted, kept[at])
		kept = slices.Delete(kept, at, at+1)
	}
	return kept, evicted
}

// placeIndex writes the index with saved placed in it (place), after the pages used since the last
// Save that recent names, as each read of the index shows (recentPages.at); by compare-and-set over
// the revision it read, while the page's first key, under keys, is at saved's revision: it reads
// that key after each read of the index and before each write, and, where the key holds another
// revision, another Save's or a withdraw's, it writes nothing and answers an error that wraps
// githubapp.ErrDurableSaveStale. Where another writer's index write wins first, it reads the index
// and the page's first key again, at most validatorIndexTries writes in all. It answers the pages
// the index it wrote evicts. racing, where set, runs once, after the first reads of the index and
// of the page's first key and before the index's write, as another writer that writes between them
// does (a test's). It keeps the revision of each index it reads, and of the one it writes
// (seeIndex), and takes the index as unknown (indexKnown) after an index write that answers an
// error, which may have landed (writeValue). Where its last index write answers an error other than
// a compare-and-set lost to another writer, it answers, as tried, the revision of the index that
// write was set over: the write may have landed, placing the pages recent names (save); 0
// otherwise.
func (v *listingValidator) placeIndex(ctx context.Context, kv bus.KeyValue, keys partKeys, saved validatorEntry, recent recentPages, now time.Time, racing func()) ([]validatorEntry, uint64, error) {
	cutoff := minuteOf(now.Add(-retention))
	for try := 1; ; try++ {
		index, entries, err := v.readIndex(ctx, kv)
		if err != nil {
			return nil, 0, err
		}
		v.seeIndex(index.revision, false)
		head, err := v.readParts(ctx, kv, keys, "", validatorParts, false)
		if err != nil {
			return nil, 0, err
		}
		if head.revision != saved.revision {
			return nil, 0, fmt.Errorf("%w: the listing's validator %s is at revision %d, not %d, which its Save wrote and the index would name",
				githubapp.ErrDurableSaveStale, keys(0, 0), head.revision, saved.revision)
		}
		kept, evicted := v.place(entries, saved, recent.at(index.revision), cutoff)
		gen, err := newGeneration()
		if err != nil {
			return nil, 0, err
		}
		parts, err := splitParts("", encodeIndex(kept), validatorIndexParts, gen)
		if err != nil {
			return nil, 0, err
		}
		if racing != nil {
			racing()
			racing = nil
		}
		written, err := v.writeValue(ctx, kv, v.indexKeys, gen, parts, index.revision, index)
		if err == nil {
			v.seeIndex(written, true)
			return evicted, 0, nil
		}
		v.indexKnown = false
		if !errors.Is(err, githubapp.ErrDurableSaveStale) {
			return nil, index.revision, err
		}
		if try >= validatorIndexTries {
			return nil, 0, err
		}
	}
}

// evict deletes the keys of gone, a page the index no longer names, where its first key is still
// at the revision the index named: the first key by compare-and-set over that revision, then the
// later keys. A page saved again since keeps its keys.
func (v *listingValidator) evict(ctx context.Context, kv bus.KeyValue, gone validatorEntry) error {
	keys := v.pageKeys(gone.page)
	head, err := v.readParts(ctx, kv, keys, "", validatorParts, false)
	if err != nil || head.count == 0 || head.revision != gone.revision {
		return err
	}
	removed, err := v.removeAt(ctx, kv, keys(0, 0), gone.revision)
	if err != nil || !removed {
		return err
	}
	for part := 1; part < head.count; part++ {
		if err := v.remove(ctx, kv, keys(head.gen, part)); err != nil {
			return err
		}
	}
	return nil
}

func (v *listingValidator) Load(ctx context.Context, read string) ([]byte, uint64, error) {
	kv, err := v.bucket(ctx)
	if err != nil {
		return nil, 0, err
	}
	page := readID(read)
	kept, err := v.readParts(ctx, kv, v.pageKeys(page), read, validatorParts, true)
	if err != nil {
		return nil, 0, err
	}
	if kept.value == nil {
		return nil, kept.revision, nil
	}
	v.use(page)
	if v.refreshAge > 0 && v.now().Sub(kept.savedAt) >= v.refreshAge {
		revision, err := v.save(ctx, read, kept.value, kept.revision, &kept, nil)
		if err == nil {
			return kept.value, revision, nil
		}
		v.refreshFailed(v.pageKeys(page)(0, 0), kept.savedAt, err)
	}
	return kept.value, kept.revision, nil
}

// refreshFailed logs a refresh that did not save a kept answer again (Load): at Info where another
// process wrote the page since; otherwise at WARN, a failed save (the named limits), since the
// bucket's TTL removes the answer 72 hours after savedAt unless a later Load saves it again.
func (v *listingValidator) refreshFailed(key string, savedAt time.Time, err error) {
	if errors.Is(err, githubapp.ErrDurableSaveStale) {
		v.logger().Info("listing validator: a kept answer past its refresh age was not saved again: another process wrote the page since",
			"key", key, "error", err)
		return
	}
	v.logger().Warn("listing validator: a kept answer past its refresh age was not saved again; it is loaded as it is, and the bucket's TTL removes it 72 hours after its last save unless a later load saves it again",
		"key", key, "stored_at", savedAt.UTC().Format(time.RFC3339), "error", err)
}

func (v *listingValidator) Save(ctx context.Context, read string, value []byte, last uint64) (uint64, error) {
	return v.save(ctx, read, value, last, nil, nil)
}

// save keeps value for read over revision last of the page's first key (Save). current, where set,
// is what the caller just read of the page's keys, at revision last, in place of save's own read
// of the first key; racing, where set, runs as placeIndex runs it.
func (v *listingValidator) save(ctx context.Context, read string, value []byte, last uint64, current *keptValue, racing func()) (uint64, error) {
	now := v.now()
	gen, err := newGeneration()
	if err != nil {
		return 0, err
	}
	parts, err := splitParts(read, value, validatorParts, gen)
	if err != nil {
		return 0, err
	}
	kv, err := v.bucket(ctx)
	if err != nil {
		return 0, err
	}
	page := readID(read)
	keys := v.pageKeys(page)
	if current == nil {
		head, err := v.readParts(ctx, kv, keys, read, validatorParts, false)
		if err != nil {
			return 0, err
		}
		current = &head
	}
	if current.revision != last {
		return 0, fmt.Errorf("%w: the listing's validator %s is at revision %d, not %d", githubapp.ErrDurableSaveStale, keys(0, 0), current.revision, last)
	}
	// The page's keys hold the answer before the index names it, at the revision its first key's
	// write answered, and a Save that loses writes no index; the index drops an evicted page before
	// its keys go. So the index names no answer the bucket does not keep, at the revision it keeps.
	revision, err := v.writeValue(ctx, kv, keys, gen, parts, last, *current)
	if err != nil {
		return 0, err
	}
	charge, packed := githubapp.DurableCharge(read, value)
	if !packed {
		charge = int64(len(read) + len(value) + validatorEntryBytes)
	}
	saved := validatorEntry{page: page, charge: uint32(charge), revision: revision, savedAt: minuteOf(now), evictable: evictable(value)}
	// The pages used since the last Save go first in the index (recentPages.at): those this process
	// wrote to validator.used since its last Save that no Save placed since (unplaced), then those the
	// key names, which another process, stopped since perhaps, or this one wrote (flushUsed), read
	// from the stream's leader (readUsed), where no Save wrote the index after the key's last write,
	// then those this process noted and has not written; a page named twice takes the later place. No
	// write of validator.used by this process runs until this Save has deleted the key, so none takes
	// a page between this Save's take and its end. A Save that fails and whose clean-up writes the
	// index (dropFromIndex) notes again the pages it would have placed first, which that write leaves
	// older than the index; one whose clean-up writes no index keeps them as they were, but where its
	// index write answered an error and may have landed (tried): it keeps the pages it noted and held
	// with published, at a revision just after the index that write was set over, so that the next
	// Save places them first only where the index is still at that revision, the write not landed,
	// and no write of the key puts them back ahead of the pages saved since
	// (TestALandedIndexWriteWhoseReplyIsLostDoesNotPlaceItsPagesAgain).
	v.usedMu.Lock()
	defer v.usedMu.Unlock()
	own, held, published := v.takeUsed()
	noted, usedRevision := v.readUsed(ctx, kv)
	recent := recentPages{published: published, named: noted, revision: usedRevision, own: own}
	recent.held, recent.heldFirst = held, usedRevision != v.heldRev
	recent.heldIndex = v.heldIndex
	evicted, tried, err := v.placeIndex(ctx, kv, keys, saved, recent, now, racing)
	if err != nil {
		if v.withdraw(ctx, kv, keys, revision, gen, len(parts)) {
			if replaced, dropErr := v.dropFromIndex(ctx, kv, page, revision); dropErr == nil {
				v.restoreUsed(recent.at(replaced))
				return 0, err
			}
		}
		if tried > 0 {
			for _, page := range slices.Concat(held, own) {
				published = append(published, publishedPage{page: page, revision: tried + 1})
			}
			v.restorePublished(published)
			return 0, err
		}
		v.restoreUsed(slices.Concat(held, own))
		v.restorePublished(published)
		return 0, err
	}
	if usedRevision > 0 {
		_, _ = v.removeAt(ctx, kv, v.usedKey(), usedRevision)
	}
	// An eviction that fails leaves the evicted page's keys to the bucket's TTL (the named limits);
	// the answer saved is kept and named, or, where the count evicts it as the one evictable page
	// kept (place), evicted like any other, and the Save stands.
	for _, gone := range evicted {
		if v.evict(ctx, kv, gone) != nil {
			break
		}
	}
	return revision, nil
}

// withdraw deletes the answer a Save wrote, whose first key it wrote at revision, a value of count
// keys of generation gen, where the Save could not name it in the index: the first key by
// compare-and-set over revision, then, where that delete was made, the later keys. It reports
// whether the first key's delete was made. A page saved again since keeps its keys, and a delete
// that fails leaves them to the bucket's TTL.
func (v *listingValidator) withdraw(ctx context.Context, kv bus.KeyValue, keys partKeys, revision, gen uint64, count int) bool {
	removed, err := v.removeAt(ctx, kv, keys(0, 0), revision)
	if err != nil || !removed {
		return false
	}
	v.removeParts(ctx, kv, keys, gen, 1, count)
	return true
}

// dropFromIndex writes the index once, by compare-and-set over the revision of the index it read,
// once withdraw deleted page's first key at revision: without page's entry where that entry names
// revision or an earlier one, since the page's keys hold none of those revisions, neither the
// answer withdrawn nor the one its Save replaced, and otherwise as it read it. It writes the index
// also where it names no such entry, so that a Save that read the index before this write, and the
// page's first key before the withdraw, loses its compare-and-set and reads the page again
// (placeIndex). It makes no other attempt: a read or write that fails, or a write another writer's
// overtakes, is logged, and the index may then name the page, whose keys are gone (the named
// limits). Once its write lands it answers the revision of the index it replaced: its write leaves
// validator.used, and the writes of it whose pages this process keeps (published), older than the
// index, so the Save notes again the pages it would have placed first over that revision (save,
// recentPages.at). It keeps the revision of the index it reads, and of the one it writes
// (seeIndex), and takes the index as unknown (indexKnown) after a write that answers an error.
func (v *listingValidator) dropFromIndex(ctx context.Context, kv bus.KeyValue, page, revision uint64) (replaced uint64, err error) {
	defer func() {
		if err != nil {
			v.logger().Warn("listing validator: the index was not written after a page was withdrawn; it may name the page, whose keys are gone, until a Save of the page replaces the entry, an eviction drops it or 72 hours pass",
				"key", v.pageKeys(page)(0, 0), "revision", revision, "error", err)
		}
	}()
	index, entries, err := v.readIndex(ctx, kv)
	if err != nil {
		return 0, err
	}
	v.seeIndex(index.revision, false)
	at := slices.IndexFunc(entries, func(entry validatorEntry) bool { return entry.page == page })
	if at >= 0 && entries[at].revision <= revision {
		entries = slices.Delete(entries, at, at+1)
	}
	gen, err := newGeneration()
	if err != nil {
		return 0, err
	}
	parts, err := splitParts("", encodeIndex(entries), validatorIndexParts, gen)
	if err != nil {
		return 0, err
	}
	written, err := v.writeValue(ctx, kv, v.indexKeys, gen, parts, index.revision, index)
	if err != nil {
		v.indexKnown = false
		return 0, err
	}
	v.seeIndex(written, true)
	return index.revision, nil
}
