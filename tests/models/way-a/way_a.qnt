// -*- mode: Bluespec; -*-
// Way A's smallest form. Module wayA: points 2 to 4 and 10 to 12, with fan-out's newest copy numbers. Module wayAPaths:
// behind sessions and successors (point 3, "A session can be behind"; point 6, "A successor follows the direct name").
// Module wayAMarks: fan-out's answers to a suspended session's mark. README.md says what each module covers.

module wayA {
  import waFault.* from "./way_a_fault"

  pure val REPLICAS = Set("r1", "r2")
  pure val SESSIONS = Set("s1", "s2")
  // Topic A's messages belong to project P, which can turn private. Topic B's belong to a project that stays public.
  pure val TOPICS = Set("A", "B")

  // One step of time is 5 seconds of the store's clock, the one clock of the model: the parts of the 480 s margin need
  // that unit.
  pure val MIN = 12      // one minute.
  pure val LIFE = 120    // 600 s, natsgrant.MailLoginLife: the hub ends each connection of fan-out and the read service.
  pure val MAXAGE = 51840   // 72 hours: the log removes a message by its age.
  pure val AGE71 = 51120    // 71 hours: the takeover's look counts a missing message as ended by age from this age on.
  pure val HOUR = 720       // an hour: an owner that has read everything writes its place again this often.
  // The log's stored time, in SUB parts of a step: an entry takes the step's first free part, so no two entries have
  // the same stored time and each says which message it was. The leader with a clock that is behind, which gives one
  // time twice, is not modelled. No profile writes SUB entries to the log in one step.
  pure val SUB = 16
  pure val LEADER = 4    // 20 s: a leader without a quorum still shows the old list to a read less than 20 s after
                         // the closing.
  // The 480 s margin, part by part, on fan-out's path and on the read service's send path alike:
  pure val STALL = 48    // 240 s: the machine of a hub server stands still, and the server passes on what it holds.
  pure val HANG = 31     // 155 s: a hub server hangs until its health check stops it, and passes on what it holds.
  pure val CLOCK = 12    // 60 s: the hub server's clock steps back while a program signs in, so its connection ends late.
  pure val CLOSING = 5   // 25 s: the last writes of a connection that is closing, rounding, late timers.
  pure val HOLD = STALL + HANG
  pure val MARGIN = STALL + HANG + CLOCK + CLOSING
  pure val FRESH = 12    // 60 s: a list that was not read again within this is unknown.
  // The second hop, store to session, of NATS's live push: the mailbox stream's leader holds the republished text up to
  // STALL + HANG, the session's server holds it up to STALL + HANG, and then queues it for a session that reads slowly
  // up to QUEUE (the model's wait follows this one constant).
  pure val QUEUE = 32    // 160 s.
  // The latest store of a late copy (600 + 480 + 20 s), and the latest landing at a session (that, two holds and
  // QUEUE: 2,050 s with QUEUE at 160 s).
  pure val STORE_WAIT = LIFE + MARGIN + LEADER
  pure val FULL_WAIT = STORE_WAIT + HOLD + HOLD + QUEUE
  // The model's wait is the latest landing, not the decided one, so that nothing is spare. Fault W9 waits 5 s less than
  // the store's sum; fault W11 waits the store's sum (1,100 s); fault W10 waits 5 s less than the landing's sum.
  pure val WAIT =
    if (FAULT == "no-wait") 0 else if (FAULT == "wait-without-margin") LIFE + LEADER
    else if (FAULT == "margin-short") STORE_WAIT - 1 else if (FAULT == "wait-1100") STORE_WAIT
    else if (FAULT == "live-short") FULL_WAIT - 1 else FULL_WAIT
  // The tail follower after a takeover runs the former owner's login life plus the hub margin.
  pure val FOLLOW = if (FAULT == "short-follow") 1 else LIFE + MARGIN
  pure val NOEND = 1000000
  pure val DIRECT = -2  // "the one directly before me": a later copy of a batch.
  pure val MAX_REFUSED = 4
  // How fan-out writes its two stores. "batch": two waiting copies of a session in one batch (point 3), and the rows of
  // the sessions it touched, the slice's "right up to" m and its place in one batch on the owner key. "single" and
  // "single-own" are single writes in both stores: each copy is one write on the session's copy before, and each row, m
  // and the place are one write each, in steps of their own. "single-own": a row on the condition of its own key's last
  // revision; it is the base. "single": a row on the owner condition. The model has no session that is behind, so no
  // mark.
  pure val MODE = "single-own"

  pure val BUDGET_KEYS = Set(
    "publish", "follow", "rewrite", "rights", "lose", "close", "pause", "takeover", "lost", "noquorum", "noend",
    "qstart", "logRestore", "backup", "mboxRestore", "damage", "noindex", "expire", "age", "full", "lag", "unreadable",
    "cut", "ageLog", "tick", "startLoss", "bucketLoss", "heartbeat", "rowBack", "landNoNum", "sread",
  )
  pure val PROFILES = Set(
    "twoOwners", "rights", "lateCopy", "noQuorum", "readPause", "replicaStarts", "staleLeader", "logRestore",
    "mboxRestore", "unloadable", "agedOut", "behindList", "takeoverClose", "allMeet", "leaderLag", "listEnds", "badEntry",
    "logCut",
  )
  // The profiles in which the read service runs.
  pure val READER_PROFILES = Set("readPause", "staleLeader")

  // A log entry is a message on a topic, or a session's record of its follows and rights (point 10: one record). `fw`:
  // the number of the record's first writing, which only the read service's repeat of a record (the same topics and
  // rights) keeps; `ro`: the number of the session's record on which it rests, 0 for none (point 1). `fwr`: the record
  // carries `first_write` or `Envoy-List-Write-Before`: it was written before, as the list that the read service writes
  // back is.
  type Entry = {
    uid: int, kind: str, topic: str, sess: str, topics: Set[str], gen: int, sees: Set[str], fw: int, ro: int, fwr: bool,
  }
  // `ents` keeps every sequence of the current identity from 1; only first..last is in the log. `high` is the highest
  // sequence that the last restore kept, which the restore reports.
  type Log = { id: int, first: int, last: int, ents: int -> Entry, high: int }
  // A copy on `<sess>.<gen>`: its message's log identity and sequence, and the number of the copy before it. `st` is
  // its store time. Copies below `first` have ended by age; the stream keeps them here for the properties. A gap entry
  // (`gapTo` > 0) lies on the same subject like a copy and names no message: `logId`, `seq` and `uid` are 0. Its own
  // fields hold the log identity, the last number that ended unread (`gapTo`), and the first number that the session
  // missed (`gapFrom`), which stands for "since when mail may be missing".
  type Copy = {
    at: int, sess: str, gen: int, logId: int, seq: int, uid: int, prev: int, st: int, gapLog: int, gapFrom: int,
    gapTo: int, topic: str,
  }
  // `damaged`: copies whose body cannot be read, which the index still knows. `noIndex`: (session, k) for a damaged
  // block of the index that holds the session's copies up to stream sequence k. While the session's newest copy lies
  // in that block, upstream NATS answers as if the subject were empty (filestore.go 9946-9963) and the hub's build an
  // error; a copy stored later lands in a block that loads. `full`: the stream has no room, and
  // refuses every append whose condition holds until room returns. `lead`: the last sequence that the stream's leader
  // has applied; after a change of leader it can lag behind confirmed copies for a moment.
  type Mbox = {
    id: int, first: int, last: int, copies: Set[Copy], damaged: Set[int], noIndex: Set[(str, int)], full: bool,
    lead: int,
  }
  // A session's key in envoy_fanout: the newest copy's number and the message that it came from, and `e`, the newest
  // entry of the session's list that fan-out had passed when it wrote the row (the entry's `uid` stands for its own
  // number), 0 for none.
  type Key = { num: int, mlog: int, mseq: int, e: int }
  // envoy_fanout: the owner key, each session's key, and the slice's key: "right up to mailbox sequence m", and the
  // slice's place in the log; `plog` 0 says that the bucket holds no place (it came back empty, or under fault R1G the
  // slice has not started). `krev`: each session key's revision, which a row of "single-own" names in its condition.
  // `sign`: the sign that the log has lost its end or its start, which the slice notes here; then no slice copies
  // anything more or writes a place. `hi`: m's record, written in the same write as m. `pw`: the time of the place's
  // last write if that write said that nothing was left to read (the place was the log's last number), else -1. `bid`:
  // the bucket's identity; each recovery that brings it back empty gives it a new one. `gone`: the sessions whose row a
  // fall-back took, for the search's steps only; no rule reads it: a row that is absent reads as ZERO, as one never
  // written does. `began`: the log identity and the number of the first place written under this bucket, (0, 0) while
  // it holds no place; a slice with no place writes it with the place it starts from.
  type Bucket = {
    rev: int, owner: str, keys: str -> Key, krev: str -> int, m: int, plog: int, pseq: int, pw: int, sign: bool,
    hi: MRec, bid: int, gone: Set[str], began: (int, int),
  }
  // m's record: the highest log number that a copy at or below m names, under which log identity, and the stored time
  // of that message.
  type MRec = { logId: int, seq: int, t: int }
  type Backup = { taken: bool, mbox: Mbox, keys: str -> Key, m: int, plog: int, pseq: int, pw: int, hi: MRec }
  // One copy of a write, or a gap entry (`gapTo` > 0), with the fields of a Copy.
  type Item = { logId: int, seq: int, uid: int, gapLog: int, gapFrom: int, gapTo: int, topic: str }
  // A write of one copy, or of a batch of two, for one session. `stage`: in the client, at a hub server, or taken by a
  // stream that has no quorum.
  type Write = {
    wid: int, rep: str, conn: int, sess: str, gen: int, items: List[Item], cond: int, prev: int, sentAt: int,
    stage: str,
  }
  // A write in progress for one session; `cend` is the end of the connection that carried it. After a refusal, `named`
  // is the number that it named and `since` the time from which the copy read by number was "not there yet". `mfl`: the
  // highest number that the owner knew when it first sent the write, which bounds m until the write is settled.
  type Pend = {
    st: str, wid: int, items: List[Item], cond: int, prev: int, gen: int, cend: int, named: int, since: int, mfl: int,
  }
  // `end`: the connection's end by its login life; `late`: how much later the hub ends it, by a clock that stepped back
  // at the sign-in (0 or CLOCK). `krev`: the revision of each session key that the replica last read or wrote.
  // `rowNum`: each session's row as the owner last wrote or read it. `gto`: for each session, the last number of the
  // gap entry that the list rule at the owner's start owes it (0: none). `cmp`: the sessions whose row a new owner has
  // still to compare with the mailbox's newest number before its first write for them (rule B). `owe`: the sessions
  // that are owed the missing-row gap before any copy and before the row. `readE`, `readPlace` and `readBegan`: what
  // the new owner read at its takeover, from which its rule decides at its first write for a session: each row's list
  // entry, the place and `began`; each is cleared to 0 once no session in `cmp` needs it.
  type Rep = {
    role: str, paused: bool, conn: int, end: int, late: int, up: bool, idRead: bool, rev: int, knownLog: int,
    knownMbox: int, lk: bool, lpriv: bool, lat: int,
    sc: str -> int, lst: str -> Entry, key: str -> Key, krev: str -> int, pend: str -> Pend, dirty: Set[str], mseen: int,
    fpos: int, funtil: int, rowNum: str -> int, gto: str -> int, cmp: Set[str], owe: Set[str],
    readE: str -> int, readPlace: int, readBegan: (int, int),
  }
  type Answer = { sess: str, uid: int, conn: int, sgen: int }
  // A text on its way to a session's connection, which a hub server holds until it passes it on: the read service's
  // answer (`src` "read") or NATS's live push of a stored copy to the session's live name (`src` "live"). `stage`: the
  // first server ("first": the read service's server, or the mailbox stream's leader that republishes the copy), the
  // session's server ("server"), and its queue for a session that reads slowly ("queue"). A read service's text goes
  // from its first server to the session; a live push passes all three.
  type Text = { sess: str, uid: int, sgen: int, sentAt: int, src: str, stage: str }
  // `texts`: every text that hub servers hold on its way to a session, from the read service or from NATS.
  // `hbGap`: the open gap that the read service notes in each session's record (the last number that it reaches, 0:
  // none); it stays until the host has shown it, which the model never does. `hbAns`: the answer to a heartbeat that
  // the service holds in memory, the gap that it names (0: none; -1: no answer held). `bidRec`: the identity of fan-out's
  // bucket that each session's record holds (0: none noted yet); `tgap`: the open gap with a time and no number that the
  // record holds (its time; -1: none), which stays like `hbGap`.
  type Reader = {
    on: bool, paused: bool, conn: int, end: int, late: int, up: bool, lk: bool, lpriv: bool, lat: int,
    answers: Set[Answer], texts: Set[Text], hbGap: str -> int, hbAns: str -> int, bidRec: str -> int, tgap: str -> int,
  }
  // A session's token, and `place`: the mailbox number of the last entry that its program has read (`LossTold`).
  type Tok = { gen: int, sees: Set[str], place: int }
  type Priv = { closedAt: int, counted: bool }
  // `leaks`: texts of P that reached a connection without P after P counted as private. `lateStores`: copies of P's
  // messages for a session without P stored after P counted as private, which the wait itself rules out. `cut`: the
  // messages that the log lost from its end with no server saying so; `lookFrom`: the place from which the last
  // takeover after such a loss started (-1: none yet). `cutLogs`: the log identities under which the log lost entries
  // from its end or its start. `unread`: (log identity, number) of each message that the log removed by its age before
  // the slice's stored place had passed it. `young`: (session, log identity) of each gap entry sent while the message
  // at the slice's place, below the log's first number, was less than 71 hours old. `pwt`: the time of the slice's last
  // place write that said that nothing was left to read (-1: none), as it happened, whatever a fault lets the bucket
  // keep of it. `lost`: the sessions each of whose lists a loss of the log's start took; they still follow their
  // topics. `unanswered`: those of them, and each session with a list when fan-out's bucket came back empty, that have
  // had no answer from the read service since, by a heartbeat that the service read after it; `asked`: the sessions
  // whose answer held in memory was decided while they were unanswered. `told`: (session, log identity, last number) of
  // each gap that the read service named in an answer; `timeTold`: (session, log identity, time) of each gap with a
  // time and no number that it named. `noted`: (session, gap) of each gap that the service noted for the session after
  // a loss, the last number it reaches or -1 for a gap with a time; `pageMiss`: the sessions an answer or a page to
  // which lacked, when the service decided it, a gap of `noted`. `lostUnread`: the messages of `unread` when fan-out's
  // bucket came back empty, and those that end while the bucket holds no place, which fan-out no longer knows.
  // `rowsHeld`: the values that each session's row in fan-out's bucket has held, noted only while a fall-back of a row
  // may still come (`rowBack`); `rowBackAt`: the mailbox's last number at the first fall-back (-1: none). `silent`:
  // (session, number) of each copy that ended unread and that the session's program read past with no notice: no gap
  // entry came next, and the next copy's "copy before" was its place (`LossTold`).
  type Ghost = {
    due: int -> Set[str], topic: int -> str, firstSeen: (str, int) -> List[int], repeats: Set[(str, int, int)],
    leaks: Set[(str, int)], lateStores: Set[(str, int)], refused: (str, str) -> int, alerts: int, takeoverAt: int,
    gaps: Set[(str, int, int)], cut: Set[int], lookFrom: int, cutLogs: Set[int], signLog: int,
    unread: Set[(int, int)], young: Set[(str, int)], pwt: int, lost: Set[str], unanswered: Set[str],
    told: Set[(str, int, int)], asked: Set[str], timeTold: Set[(str, int, int)], noted: Set[(str, int)],
    pageMiss: Set[str], lostUnread: Set[(int, int)], rowsHeld: str -> Set[Key], rowBackAt: int,
    silent: Set[(str, int)],
  }
  // `bad`: the log's messages that a server cannot load for now (a disk error), which come back.
  // `stored`: the time at which the log stored each entry (in SUB parts of a step), which each copy of a message and
  // m's record carry with the message (the model keeps it by the message, since it is the same in each).
  type Env = {
    profile: str, budget: str -> int, now: int, wid: int, uid: int, bad: Set[int], stored: int -> int,
  }

  var env: Env
  var log: Log
  var mbox: Mbox
  var bkt: Bucket
  var backup: Backup
  var nodes: str -> Rep
  var rd: Reader
  var wire: Set[Write]
  var ses: str -> Tok
  var priv: Priv
  // Ghost state, read by the properties and by no program.
  var ghost: Ghost

  pure def maxOf(s: Set[int]): int = s.fold(0, (a, b) => if (b > a) b else a)
  pure def min2(a: int, b: int): int = if (a < b) a else b
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def has(l: List[int], u: int): bool = l.indices().exists(i => l[i] == u)
  pure val NOLIST: Entry = {
    uid: 0, kind: "none", topic: "", sess: "", topics: Set(), gen: 0, sees: Set(), fw: 0, ro: 0, fwr: false,
  }
  pure def msgEntry(u: int, t: str): Entry = { ...NOLIST, uid: u, kind: "msg", topic: t }
  pure def listEntry(u: int, s: str, ts: Set[str], g: int, sv: Set[str], fw: int, ro: int): Entry =
    { uid: u, kind: "list", topic: "", sess: s, topics: ts, gen: g, sees: sv, fw: fw, ro: ro, fwr: false }
  pure val ZERO: Key = { num: 0, mlog: 0, mseq: 0, e: 0 }
  pure val IDLE: Pend = {
    st: "idle", wid: 0, items: [], cond: 0, prev: 0, gen: 0, cend: 0, named: 0, since: -1, mfl: NOEND,
  }
  pure val NOCOPY: Copy = {
    at: 0, sess: "", gen: 0, logId: 0, seq: 0, uid: 0, prev: 0, st: 0, gapLog: 0, gapFrom: 0, gapTo: 0, topic: "",
  }
  pure val NOREC: MRec = { logId: 0, seq: 0, t: 0 }
  // The place in the log that a copy or an item marks: its message, or the last number that an entry tells ended
  // unread.
  pure def cLog(c: Copy): int = if (c.gapTo > 0) c.gapLog else c.logId
  pure def cSeq(c: Copy): int = if (c.gapTo > 0) c.gapTo else c.seq
  pure def itLog(it: Item): int = if (it.gapTo > 0) it.gapLog else it.logId
  pure def itSeq(it: Item): int = if (it.gapTo > 0) it.gapTo else it.seq
  // A session's key after a copy or an entry at number `num` that marks (mlog, mseq). Fault GA4 leaves the mark where
  // it was at an entry: the row does not take the gap. A gap entry that names no log identity (the missing-row gap)
  // keeps the key's message mark.
  pure def markKey(k: Key, num: int, gap: bool, mlog: int, mseq: int): Key =
    if (gap and (FAULT == "gap-not-in-row" or mlog == 0)) { ...k, num: num } else { ...k, num: num, mlog: mlog, mseq: mseq }
  pure def pick(cs: Set[Copy]): Copy = cs.fold(NOCOPY, (a, c) => c)
  // A text of topic A is visible to a session whose token sees P, or while P is not private in the judge's list.
  pure def visibleTo(topic: str, sv: Set[str], privP: bool): bool = topic != "A" or not(privP) or sv.contains("P")
  // The record that counts at sequence p: the newest record of s before p that the log still holds.
  pure def listIn(l: Log, s: str, p: int): Entry =
    if (p <= l.first) NOLIST
    else range(l.first, p).foldl(NOLIST, (acc, q) =>
      if (q <= l.last and l.ents.get(q).kind == "list" and l.ents.get(q).sess == s) l.ents.get(q) else acc)

  pure def budgetsOf(p: str): str -> int =
    val m =
      if (p == "twoOwners") Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1)
      else if (p == "rights") Map("publish" -> 3, "rights" -> 1, "pause" -> 1, "takeover" -> 1, "close" -> 1)
      else if (p == "lateCopy") Map("publish" -> 2, "close" -> 1, "pause" -> 1)
      else if (p == "noQuorum") Map("publish" -> 2, "close" -> 1, "pause" -> 1, "noquorum" -> 1)
      else if (p == "readPause") Map("publish" -> 2, "close" -> 1, "pause" -> 1, "noend" -> 1)
      else if (p == "replicaStarts") Map("publish" -> 2, "close" -> 1, "qstart" -> 1)
      else if (p == "staleLeader") Map("publish" -> 2, "close" -> 1, "lose" -> 1)
      else if (p == "logRestore") Map("publish" -> 3, "logRestore" -> 1, "pause" -> 1, "takeover" -> 1, "lost" -> 1)
      else if (p == "mboxRestore") Map("publish" -> 3, "backup" -> 1, "mboxRestore" -> 1, "pause" -> 1)
      else if (p == "unloadable") Map("publish" -> 3, "damage" -> 1, "noindex" -> 1, "pause" -> 1, "takeover" -> 1, "lost" -> 1)
      else if (p == "agedOut") Map("publish" -> 2, "rewrite" -> 2, "expire" -> 4, "age" -> 2)
      else if (p == "behindList") Map("publish" -> 2, "rewrite" -> 1, "expire" -> 2, "pause" -> 1, "takeover" -> 1)
      else if (p == "takeoverClose") Map("publish" -> 3, "close" -> 1, "pause" -> 1, "takeover" -> 1)
      // Two owners (a pause and a takeover), a full mailbox stream and a restore of it meet.
      else if (p == "allMeet")
        Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1, "full" -> 1, "backup" -> 1, "mboxRestore" -> 1)
      // Two owners, with the mailbox stream's leader lagging behind confirmed copies after a change of leader.
      else if (p == "leaderLag") Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1, "lag" -> 2)
      // s2 went away: its last list is not written again and ends by its age while the slice is behind, then a
      // takeover (T5).
      else if (p == "listEnds") Map("publish" -> 3, "rewrite" -> 1, "expire" -> 3, "pause" -> 1, "takeover" -> 1)
      // A message in the log that cannot be read for a while.
      else if (p == "badEntry") Map("publish" -> 3, "unreadable" -> 1, "pause" -> 1, "takeover" -> 1)
      // Two owners, and the log loses its end with no server saying so, or its start; lists written again, so that
      // entries can leave by age.
      else if (p == "logCut")
        Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1, "cut" -> 1, "ageLog" -> 3, "startLoss" -> 1,
          "rewrite" -> 2)
      // Scripted runs only (no simulation picks them): two takeovers, a lost answer, and a restore of the log
      // ("singleCases"), a loss of its end with no server saying so, or a restore ("cutCases"), or messages that ended
      // by age before the slice read them, or a loss of the log's start ("gapCases").
      else if (p == "singleCases")
        Map("publish" -> 4, "pause" -> 2, "takeover" -> 2, "lost" -> 1, "logRestore" -> 1)
      else if (p == "cutCases")
        Map("publish" -> 4, "pause" -> 2, "takeover" -> 2, "lost" -> 1, "cut" -> 1, "ageLog" -> 3, "logRestore" -> 1,
          "rewrite" -> 2)
      else if (p == "gapCases")
        Map("publish" -> 4, "rewrite" -> 2, "pause" -> 2, "takeover" -> 2, "lost" -> 1, "ageLog" -> 4, "startLoss" -> 1)
      // The smallest profile for TLC to the end (`wayATinyTlc`, with one session in SESSIONS): the log starts with s1's
      // list alone; two messages, a list written again, one takeover, two entries leaving the log by age, and one step
      // of time (the 72 hours, or a shorter one). "tinyLoss" adds a loss of the log's start and the read service's
      // heartbeat, "tinyLost" a loss of fan-out's bucket and the heartbeat. "tinyQuiet" starts with an empty log, has
      // s1 sign in (its first list) instead of a renewal, and lets the 72 hours pass only while the slice has read
      // everything: the quiet log. "heartbeat" is no budget: the profile has the step.
      else if (p == "tiny")
        Map("publish" -> 2, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1)
      else if (p == "tinyRow")
        Map("publish" -> 2, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1, "rowBack" -> 2)
      else if (p == "tinyNoNum")
        Map("publish" -> 2, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1, "landNoNum" -> 2)
      else if (p == "tinyLoss")
        Map("publish" -> 2, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1, "startLoss" -> 1, "heartbeat" -> 1)
      else if (p == "tinyLost")
        Map("publish" -> 2, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1, "bucketLoss" -> 1, "heartbeat" -> 1)
      else if (p == "tinyQuiet")
        Map("publish" -> 2, "follow" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1, "startLoss" -> 1)
      // `initRowLoss`: a row falls back once, a takeover, the log's first entries and the session's copies end by age,
      // one more message, and the session's program reads its mailbox. "rowLossZero" lets the row fall back only to
      // "gone".
      else if (p == "rowLoss" or p == "rowLossZero")
        Map("publish" -> 1, "takeover" -> 1, "ageLog" -> 4, "tick" -> 1, "rowBack" -> 1, "age" -> 3, "sread" -> 3)
      // The start an hour after its stores, with fan-out's copy of 4 (`initRowLoss`): the list written again, a
      // takeover, the 72 hours, the log's first entries and the copies end, one more message, the session's reads.
      else if (p == "rowRenew")
        Map("publish" -> 1, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 4, "tick" -> 1, "rowBack" -> 1, "age" -> 3,
          "sread" -> 3)
      // The aged starts (`initRowLoss`): a takeover, the next entry and copy end, one step of time (with no "tick"
      // budget, time is not bounded), two reads.
      else if (p == "rowAged" or p == "rowAgedZero")
        Map("takeover" -> 1, "ageLog" -> 1, "age" -> 1, "tick" -> 1, "sread" -> 2)
      // Rule A's aged start (`initRowLoss`): one more message as well, so that a search reaches its end.
      else if (p == "rowAgedPub")
        Map("takeover" -> 1, "publish" -> 1, "ageLog" -> 1, "tick" -> 1, "sread" -> 2)
      // The starts of `initBegan` (untimed): a takeover, one more message, the session's reads.
      else if (p == "rowBegan" or p == "rowRestored") Map("takeover" -> 1, "publish" -> 1, "sread" -> 2)
      else if (p == "rowBeganLost") Map("takeover" -> 1, "sread" -> 3)
      else if (p == "rowRestoredNew") Map("takeover" -> 1, "publish" -> 1, "sread" -> 3)
      // A session's first list, two copies, a loss of fan-out's bucket, a takeover, the 72 hours (the log keeps stored
      // times, as "ageLog" is above 0), the two copies end, one more message, one read.
      else if (p == "rowFirstLost")
        Map("publish" -> 3, "takeover" -> 1, "bucketLoss" -> 1, "ageLog" -> 1, "tick" -> 1, "age" -> 2, "sread" -> 1)
      else Map()
    BUDGET_KEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)

  // ---------------- Reading the state ----------------

  def allowed(k: str): bool = env.budget.get(k) > 0
  def spend(k: str): Env = { ...env, budget: env.budget.set(k, env.budget.get(k) - 1) }
  def ent(p: int): Entry = log.ents.get(p)
  def listAt(s: str, p: int): Entry = listIn(log, s, p)
  // The number of the session's newest record of the current log identity before p, also below the log's first number.
  def newestBefore(s: str, p: int): int =
    1.to(p - 1).fold(0, (a, q) => if (q > a and q <= log.last and ent(q).kind == "list" and ent(q).sess == s) q else a)
  // The list that a session follows at sequence p: the one that counts there, or, for a session each of whose lists a
  // loss of the log's start took, its newest list, which it still follows until a list of it stands again.
  def followsAt(s: str, p: int): Entry =
    if (listAt(s, p) != NOLIST or not(ghost.lost.contains(s)) or newestBefore(s, p) == 0) listAt(s, p)
    else ent(newestBefore(s, p))
  // The number of the record that listAt gives, 0 for none.
  def listNum(s: str, p: int): int =
    if (p <= log.first) 0
    else range(log.first, p).foldl(0, (acc, q) => if (q <= log.last and ent(q).kind == "list" and ent(q).sess == s) q else acc)
  def closed: bool = priv.closedAt >= 0
  def copiesOf(s: str): Set[Copy] = mbox.copies.filter(c => c.sess == s)
  def copyAt(a: int): Copy = pick(mbox.copies.filter(c => c.at == a))
  // The number that NATS has for <s>.*: copies that ended by age are gone. Upstream nats-server answers as if the
  // subject were empty while the session's newest copy lies in a block whose index cannot be loaded; the hub's build
  // answers an error there, never 0. Fault U1 is upstream's answer (variant G0 takes it too).
  def hidden(c: Copy): bool = mbox.noIndex.exists(d => d._1 == c.sess and c.at <= d._2)
  pure val UPSTREAM = FAULT == "upstream-zero" or FAULT == "noindex-readable"
  def indexLost(s: str): bool =
    val cs = copiesOf(s).filter(c => c.at >= mbox.first)
    cs != Set() and hidden(copyAt(maxOf(cs.map(c => c.at))))
  def natsLast(s: str): int = maxOf(copiesOf(s).filter(c => c.at >= mbox.first and not(hidden(c))).map(c => c.at))
  // Fault 2 names the copy's exact subject.
  def natsLastExact(s: str, g: int): int =
    maxOf(copiesOf(s).filter(c => c.at >= mbox.first and c.gen == g and not(hidden(c))).map(c => c.at))
  // What a leader that has applied the stream up to `lead` names for <s>.* (or for the exact subject, fault 2).
  def leaderLast(s: str, g: int): int =
    maxOf(copiesOf(s).filter(c => c.at >= mbox.first and c.at <= mbox.lead and not(hidden(c))
      and (FAULT != "exact-subject" or c.gen == g)).map(c => c.at))
  // A read of one copy by its number at the leader. It finds nothing for a copy that ended by age, one the leader has
  // not applied yet, a damaged body, or a copy in a block whose index cannot be loaded: the read by number loads the
  // same block (`LoadLastSeq` and the read by sequence both load it). Variant G0 reads through the unloadable index.
  def readAt(x: int): Copy =
    val c = copyAt(x)
    if (x < mbox.first or x > mbox.lead or mbox.damaged.contains(x) or (hidden(c) and FAULT != "noindex-readable")) NOCOPY
    else c
  def newestAt(s: str): int = maxOf(copiesOf(s).map(c => c.at))
  // The hub keeps a connection until its end, later by the clock step of its sign-in.
  def alive(me: Rep): bool = me.up and env.now < me.end + me.late
  // A write reaches a hub server on its connection until the closing connection's last writes are in.
  def canSend(me: Rep): bool = me.up and env.now <= me.end + me.late + CLOSING
  // Once the sign that the log has lost its end stands, no slice copies, writes or takes over.
  def active(me: Rep): bool = not(me.paused) and alive(me) and me.idRead and not(bkt.sign)
  def fresh(lk: bool, lat: int): bool = lk and (FAULT == "stale-list-ok" or env.now - lat <= FRESH)
  // What a read of envoy_private_projects returns: within LEADER after the closing, a leader without a quorum can
  // still show the old list to a read less than 20 s after the closing. Variant V3 lets it show the old list up to
  // and including the 20th second.
  def listRead(stale: bool): bool =
    closed and not(stale and (env.now < priv.closedAt + LEADER or (FAULT == "stale-inclusive" and env.now == priv.closedAt + LEADER)))
  def toGet(s: str, u: int): bool =
    ghost.due.get(u).contains(s) and visibleTo(ghost.topic.get(u), ses.get(s).sees, closed)
  def held(s: str, u: int): bool = copiesOf(s).exists(c => c.uid == u)

  // ---------------- Initial states ----------------

  // The slice's first start wrote its place, 0, at time 0 with the word that nothing was left to read, before the read
  // service took any list. Fault R1G lets the read service take s1's list before the slice has a place: there the
  // bucket starts empty, and the first start is a takeover.
  action initWith(p: str, readerOn: bool): bool =
    val ents =
      if (Set("tiny", "tinyRow", "tinyNoNum", "tinyLoss", "tinyLost", "rowFirstLost").contains(p))
        Map(1 -> listEntry(1, "s1", Set("A", "B"), 1, Set("P"), 1, 0))
      else if (p == "tinyQuiet") Map()
      else Map(
        1 -> listEntry(1, "s1", Set("A", "B"), 1, Set("P"), 1, 0),
        2 -> listEntry(2, "s2", Set("A", "B"), 1, Set(), 2, 0),
      )
    val unstarted = FAULT == "list-before-place"
    val plog0 = if (unstarted) 0 else 1
    val pw0 = if (unstarted) -1 else 0
    val m0 = { id: 1, first: 1, last: 0, copies: Set(), damaged: Set(), noIndex: Set(), full: false, lead: 0 }
    val rep0: Rep = {
      role: "standby", paused: false, conn: 1, end: LIFE, late: 0, up: true, idRead: true, rev: 1, knownLog: 1,
      knownMbox: 1, lk: true, lpriv: false, lat: 0,
      sc: SESSIONS.mapBy(s => 1), lst: SESSIONS.mapBy(s => NOLIST), key: SESSIONS.mapBy(s => ZERO), krev: SESSIONS.mapBy(s => 0),
      pend: SESSIONS.mapBy(s => IDLE), dirty: Set(), mseen: 0, fpos: 0, funtil: -1, rowNum: SESSIONS.mapBy(s => 0),
      gto: SESSIONS.mapBy(s => 0), cmp: Set(), owe: Set(), readE: SESSIONS.mapBy(s => 0), readPlace: 0, readBegan: (0, 0),
    }
    all {
      env' = {
        profile: p, budget: budgetsOf(p), now: 0, wid: 0, uid: 2, bad: Set(),
        stored: if (budgetsOf(p).get("ageLog") > 0) ents.keys().mapBy(q => q - 1) else Map(),
      },
      log' = { id: 1, first: 1, last: ents.keys().size(), ents: ents, high: ents.keys().size() },
      mbox' = m0,
      bkt' = {
        rev: 1, owner: if (unstarted) "" else "r1", keys: SESSIONS.mapBy(s => ZERO), krev: SESSIONS.mapBy(s => 0), m: 0,
        plog: plog0, pseq: 0, pw: pw0, sign: false, hi: NOREC, bid: 1, gone: Set(), began: (plog0, 0),
      },
      backup' = { taken: false, mbox: m0, keys: SESSIONS.mapBy(s => ZERO), m: 0, plog: plog0, pseq: 0, pw: pw0, hi: NOREC },
      nodes' = Map("r1" -> (if (unstarted) rep0 else { ...rep0, role: "owner" }), "r2" -> rep0),
      rd' = {
        on: readerOn, paused: false, conn: 1, end: if (readerOn) LIFE else 0, late: 0, up: readerOn, lk: readerOn,
        lpriv: false, lat: 0, answers: Set(), texts: Set(), hbGap: SESSIONS.mapBy(s => 0), hbAns: SESSIONS.mapBy(s => -1),
        bidRec: SESSIONS.mapBy(s => if (FAULT == "bid-after-list") 0 else 1), tgap: SESSIONS.mapBy(s => -1),
      },
      wire' = Set(),
      ses' = Map("s1" -> { gen: 1, sees: Set("P"), place: 0 }, "s2" -> { gen: 1, sees: Set(), place: 0 }),
      priv' = { closedAt: -1, counted: false },
      ghost' = {
        due: Map(), topic: Map(), firstSeen: SESSIONS.map(s => (s, 1)).mapBy(k => []), repeats: Set(), leaks: Set(),
        lateStores: Set(), gaps: Set(), cut: Set(), lookFrom: -1, cutLogs: Set(), signLog: 0, unread: Set(), young: Set(),
        pwt: pw0, lost: Set(), unanswered: Set(), told: Set(), asked: Set(), timeTold: Set(), noted: Set(), pageMiss: Set(),
        lostUnread: Set(), rowsHeld: SESSIONS.mapBy(s => Set()), rowBackAt: -1, silent: Set(),
        refused: tuples(REPLICAS, SESSIONS).mapBy(k => 0), alerts: 0, takeoverAt: -1,
      },
    }

  action initProfile(p: str): bool = initWith(p, READER_PROFILES.contains(p))
  // The start of profiles "rowLoss" and "rowLossZero": s1's first list at 1, messages at 2, 3 and 4, and the list
  // written again at 5, all stored 72 hours ago. Fan-out's owner r1 has copied 2 and 3 (copies 1 and 2), written s1's
  // row (2, after 1, naming list 1) and the slice's place (3), and has 4 still to copy. s1's program has read nothing
  // yet. Both replicas are connected; the read service does not run. The aged starts are that state after the first
  // steps of the scripted traces, so that a breadth-first search reaches the rest: in "rowAged", s1's program reads
  // copy 1 and the row falls back to 1; in "rowAgedZero", the row is gone; in both, entries 1 to 3 and copies 1 and 2
  // then end by age, and r1, still the owner, knows nothing of it. "rowRenew" is an hour after the stores, and r1 has
  // also copied 4 (copy 3) and written the row (3) and the place (4), with m = 3; list 5 is still to pass. "rowAgedPub"
  // is rule A's start, aged, with one message to come: s1's program has read copy 1, the row fell back to 1, r1 has
  // copied 4 (copy 3) and not yet written the row (3), and entries 1 to 4 and copies 1 to 3 have ended by age.
  action initRowLoss(p: str): bool =
    val aged = p == "rowAged" or p == "rowAgedZero"
    val renew = p == "rowRenew"
    val pub = p == "rowAgedPub"
    val lst1 = listEntry(1, "s1", Set("A", "B"), 1, Set("P"), 1, 0)
    val ents = Map(1 -> lst1, 2 -> msgEntry(2, "A"), 3 -> msgEntry(3, "B"), 4 -> msgEntry(4, "A"),
      5 -> listEntry(5, "s1", Set("A", "B"), 1, Set("P"), 1, 0))
    val c1 = { ...NOCOPY, at: 1, sess: "s1", gen: 1, logId: 1, seq: 2, uid: 2, prev: 0, topic: "A" }
    val c2 = { ...NOCOPY, at: 2, sess: "s1", gen: 1, logId: 1, seq: 3, uid: 3, prev: 1, topic: "B" }
    val c3 = { ...NOCOPY, at: 3, sess: "s1", gen: 1, logId: 1, seq: 4, uid: 4, prev: 2, topic: "A" }
    val k1 = { num: 1, mlog: 1, mseq: 2, e: 1 }
    val k2 = { num: 2, mlog: 1, mseq: 3, e: 1 }
    val k3 = { num: 3, mlog: 1, mseq: 4, e: 1 }
    val kr = if (renew) k3 else k2
    val row = if (p == "rowAged" or pub) k1 else if (p == "rowAgedZero") ZERO else kr
    val n = if (renew) 3 else 2
    val m1 = {
      id: 1, first: 1, last: if (pub) 3 else n, copies: if (renew or pub) Set(c1, c2, c3) else Set(c1, c2),
      damaged: Set(), noIndex: Set(), full: false, lead: if (pub) 3 else n,
    }
    val rep: Rep = {
      role: "standby", paused: false, conn: 1, end: MAXAGE + LIFE, late: 0, up: true, idRead: true, rev: 1, knownLog: 1,
      knownMbox: 1, lk: true, lpriv: false, lat: MAXAGE,
      sc: SESSIONS.mapBy(s => if (renew) 5 else 4), lst: SESSIONS.mapBy(s => if (s == "s1") lst1 else NOLIST),
      key: SESSIONS.mapBy(s => if (s == "s1") kr else ZERO), krev: SESSIONS.mapBy(s => if (s == "s1") n else 0),
      pend: SESSIONS.mapBy(s => IDLE), dirty: Set(), mseen: n, fpos: n, funtil: -1,
      rowNum: SESSIONS.mapBy(s => if (s == "s1") n else 0), gto: SESSIONS.mapBy(s => 0), cmp: Set(), owe: Set(),
      readE: SESSIONS.mapBy(s => 0), readPlace: 0, readBegan: (0, 0),
    }
    val r1 = if (pub) {
      ...rep, role: "owner", sc: SESSIONS.mapBy(s => 5), key: SESSIONS.mapBy(s => if (s == "s1") k3 else ZERO),
      dirty: Set("s1"), mseen: 3, fpos: 3,
    } else { ...rep, role: "owner" }
    all {
      env' = {
        profile: p, budget: budgetsOf(p), now: if (renew) HOUR else MAXAGE, wid: 0, uid: 5, bad: Set(),
        stored: Map(1 -> 0, 2 -> 1, 3 -> 2, 4 -> 3, 5 -> 4),
      },
      log' = { id: 1, first: if (aged) 4 else if (pub) 5 else 1, last: 5, ents: ents, high: 5 },
      mbox' = { ...m1, first: if (aged) 3 else if (pub) 4 else 1 },
      bkt' = {
        rev: 1, owner: "r1", keys: SESSIONS.mapBy(s => if (s == "s1") row else ZERO),
        krev: SESSIONS.mapBy(s => if (s == "s1") (if (aged or pub) 3 else n) else 0), m: n, plog: 1, pseq: n + 1, pw: -1,
        sign: false, hi: { logId: 1, seq: n + 1, t: n }, bid: 1, gone: if (p == "rowAgedZero") Set("s1") else Set(),
        began: (1, 0),
      },
      backup' = { taken: false, mbox: m1, keys: SESSIONS.mapBy(s => ZERO), m: 0, plog: 1, pseq: 0, pw: -1, hi: NOREC },
      nodes' = Map("r1" -> r1, "r2" -> rep),
      rd' = {
        on: false, paused: false, conn: 1, end: 0, late: 0, up: false, lk: false, lpriv: false, lat: 0, answers: Set(),
        texts: Set(), hbGap: SESSIONS.mapBy(s => 0), hbAns: SESSIONS.mapBy(s => -1), bidRec: SESSIONS.mapBy(s => 1),
        tgap: SESSIONS.mapBy(s => -1),
      },
      wire' = Set(),
      ses' = Map("s1" -> { gen: 1, sees: Set("P"), place: if (p == "rowAged" or pub) 1 else 0 },
        "s2" -> { gen: 1, sees: Set(), place: 0 }),
      priv' = { closedAt: -1, counted: false },
      ghost' = {
        due: Map(2 -> Set("s1"), 3 -> Set("s1"), 4 -> Set("s1")), topic: Map(2 -> "A", 3 -> "B", 4 -> "A"),
        firstSeen: SESSIONS.map(s => (s, 1)).mapBy(k => if (k._1 == "s1") (if (renew or pub) [2, 3, 4] else [2, 3]) else []),
        repeats: Set(), leaks: Set(),
        lateStores: Set(), gaps: Set(), cut: Set(), lookFrom: -1, cutLogs: Set(), signLog: 0, young: Set(),
        unread: if (pub) Set((1, 4)) else Set(),
        pwt: -1, lost: Set(), unanswered: Set(), told: Set(), asked: Set(), timeTold: Set(), noted: Set(), pageMiss: Set(),
        lostUnread: Set(), rowsHeld: SESSIONS.mapBy(s => if (s == "s1") (if (renew) Set(k1, k2, k3) else Set(k1, k2)) else Set()),
        rowBackAt: if (aged or pub) 2 else -1,
        silent: Set(), refused: tuples(REPLICAS, SESSIONS).mapBy(k => 0), alerts: 0, takeoverAt: -1,
      },
    }

  // The starts of a row that is missing; no stored times, so a copy ends once its message has left the log. "rowBegan":
  // the bucket's first place was written at 2 (`began`); s1's list 1 (A) rests on none, B and A come at 2 and 3, and
  // s1's list 4 (A and B) rests on 1. Owner r1 has copied 3 (copy 1), written s1's row naming list 4 and its place (4);
  // then s1's row went, entries 1 to 3 and copy 1 ended, and s1's program has read nothing. "rowBeganLost": fan-out's
  // bucket has just come back empty, with no owner; s1's list 1 (A and B) rests on none, A, B and A come at 2 to 4, and
  // the list is written again at 5, keeping its first number; entries 1 to 3 have ended, and copies 1 and 2 (of 2 and
  // 3) stand unread. "rowRestored": the log came back under identity 2 with no entry kept, and the read service wrote
  // s1's list back (A and B) at 1 (`fwr`); the bucket's place and `began` name identity 1, s1's row is gone, and the
  // copy of s1's message 2 under identity 1 ended unread. "rowRestoredNew": the log came back so, and fan-out's bucket
  // came back empty, with no owner; copies 1 and 2 (of 2 and 3 under identity 1) stand unread.
  action initBegan(p: str): bool =
    val began = p == "rowBegan"
    val lost = p == "rowBeganLost"
    val fresh = p == "rowRestoredNew"
    val empty = lost or fresh
    val newLog = p == "rowRestored" or fresh
    val l1 = listEntry(1, "s1", if (began) Set("A") else Set("A", "B"), 1, Set("P"), 1, 0)
    val ents =
      if (began)
        Map(1 -> l1, 2 -> msgEntry(2, "B"), 3 -> msgEntry(3, "A"), 4 -> listEntry(4, "s1", Set("A", "B"), 1, Set("P"), 4, 1))
      else if (lost)
        Map(1 -> l1, 2 -> msgEntry(2, "A"), 3 -> msgEntry(3, "B"), 4 -> msgEntry(4, "A"),
          5 -> listEntry(5, "s1", Set("A", "B"), 1, Set("P"), 1, 0))
      else Map(1 -> { ...listEntry(if (fresh) 4 else 3, "s1", Set("A", "B"), 1, Set("P"), 1, 0), fwr: true })
    val c1 = { ...NOCOPY, at: 1, sess: "s1", gen: 1, logId: 1, seq: if (began) 3 else 2, uid: if (began) 3 else 2,
      prev: 0, topic: "A" }
    val c2 = { ...NOCOPY, at: 2, sess: "s1", gen: 1, logId: 1, seq: 3, uid: 3, prev: 1, topic: "B" }
    val k4 = { num: 1, mlog: 1, mseq: 3, e: 4 }
    val m1 = {
      id: 1, first: if (empty) 1 else 2, last: if (empty) 2 else 1, copies: if (empty) Set(c1, c2) else Set(c1),
      damaged: Set(), noIndex: Set(), full: false, lead: if (empty) 2 else 1,
    }
    val rep: Rep = {
      role: "standby", paused: false, conn: 1, end: LIFE, late: 0, up: true, idRead: true, rev: if (empty) 2 else 1,
      knownLog: if (newLog) 2 else 1, knownMbox: 1, lk: true, lpriv: false, lat: 0,
      sc: SESSIONS.mapBy(s => 1), lst: SESSIONS.mapBy(s => NOLIST), key: SESSIONS.mapBy(s => ZERO),
      krev: SESSIONS.mapBy(s => 0), pend: SESSIONS.mapBy(s => IDLE), dirty: Set(), mseen: 0, fpos: 0, funtil: -1,
      rowNum: SESSIONS.mapBy(s => 0), gto: SESSIONS.mapBy(s => 0), cmp: Set(), owe: Set(),
      readE: SESSIONS.mapBy(s => 0), readPlace: 0, readBegan: (0, 0),
    }
    val r1 = if (began) {
      ...rep, role: "owner", sc: SESSIONS.mapBy(s => 5), lst: SESSIONS.mapBy(s => if (s == "s1") ents.get(4) else NOLIST),
      key: SESSIONS.mapBy(s => if (s == "s1") k4 else ZERO), krev: SESSIONS.mapBy(s => if (s == "s1") 1 else 0),
      rowNum: SESSIONS.mapBy(s => if (s == "s1") 1 else 0), mseen: 1, fpos: 1,
    } else if (empty) rep else { ...rep, role: "owner", knownLog: 1 }
    all {
      env' = {
        profile: p, budget: budgetsOf(p), now: 0, wid: 0, uid: if (lost) 5 else if (began or fresh) 4 else 3, bad: Set(),
        stored: Map(),
      },
      log' = {
        id: if (newLog) 2 else 1, first: if (began or lost) 4 else 1, last: ents.keys().size(), ents: ents,
        high: if (newLog) 0 else ents.keys().size(),
      },
      mbox' = m1,
      bkt' = {
        rev: if (empty) 2 else 1, owner: if (empty) "" else "r1", keys: SESSIONS.mapBy(s => ZERO),
        krev: SESSIONS.mapBy(s => if (s == "s1") 2 else 0), m: if (empty) 0 else 1, plog: if (empty) 0 else 1,
        pseq: if (began) 4 else if (empty) 0 else 3, pw: -1, sign: false,
        hi: if (empty) NOREC else { logId: 1, seq: c1.seq, t: c1.seq }, bid: if (empty) 2 else 1,
        gone: if (empty) Set() else Set("s1"), began: if (began) (1, 2) else if (empty) (0, 0) else (1, 0),
      },
      backup' = { taken: false, mbox: m1, keys: SESSIONS.mapBy(s => ZERO), m: 0, plog: 1, pseq: 0, pw: -1, hi: NOREC },
      nodes' = Map("r1" -> r1, "r2" -> rep),
      rd' = {
        on: false, paused: false, conn: 1, end: 0, late: 0, up: false, lk: false, lpriv: false, lat: 0, answers: Set(),
        texts: Set(), hbGap: SESSIONS.mapBy(s => 0), hbAns: SESSIONS.mapBy(s => -1), bidRec: SESSIONS.mapBy(s => 1),
        tgap: SESSIONS.mapBy(s => -1),
      },
      wire' = Set(),
      ses' = Map("s1" -> { gen: 1, sees: Set("P"), place: 0 }, "s2" -> { gen: 1, sees: Set(), place: 0 }),
      priv' = { closedAt: -1, counted: false },
      ghost' = {
        due: if (began) Map(2 -> Set(), 3 -> Set("s1")) else if (lost) Map(2 -> Set("s1"), 3 -> Set("s1"), 4 -> Set("s1"))
          else if (fresh) Map(2 -> Set("s1"), 3 -> Set("s1")) else Map(2 -> Set("s1")),
        topic: if (began) Map(2 -> "B", 3 -> "A") else if (lost) Map(2 -> "A", 3 -> "B", 4 -> "A")
          else if (fresh) Map(2 -> "A", 3 -> "B") else Map(2 -> "A"),
        firstSeen: SESSIONS.map(s => (s, 1)).mapBy(k => if (k._1 == "s1") (if (empty) [2, 3] else [c1.uid]) else []),
        repeats: Set(), leaks: Set(),
        lateStores: Set(), gaps: Set(), cut: Set(), lookFrom: -1, cutLogs: Set(), signLog: 0, unread: Set(), young: Set(),
        pwt: -1, lost: Set(), unanswered: Set(), told: Set(), asked: Set(), timeTold: Set(), noted: Set(), pageMiss: Set(),
        lostUnread: Set(), rowsHeld: SESSIONS.mapBy(s => if (s == "s1" and began) Set(k4) else Set()), rowBackAt: -1,
        silent: Set(), refused: tuples(REPLICAS, SESSIONS).mapBy(k => 0), alerts: 0, takeoverAt: -1,
      },
    }

  action keepRest: bool = all { backup' = backup, rd' = rd, ses' = ses, priv' = priv }

  // ---------------- The environment ----------------

  // A leader that lags catches up within a second or two (1.4 s seen), so never across a step of time. Profile "tiny"
  // bounds the steps of time ("tick"), so that TLC can reach every state.
  def clocked: Env = if (budgetsOf(env.profile).get("tick") > 0) spend("tick") else env
  // An owner that has read everything writes its place again once an hour with the word that nothing was left to read.
  // A step of an hour or more carries those writes of the owner that holds the owner key and is not paused; no entry
  // comes into the log during the step, so the place stays the log's last number. Fault R1H counts none of them.
  def ownerRuns: bool =
    bkt.owner != "" and bkt.plog == log.id and bkt.pseq == log.last and not(bkt.sign)
      and not(nodes.get(bkt.owner).paused) and nodes.get(bkt.owner).role == "owner" and nodes.get(bkt.owner).rev == bkt.rev
  def renewed(d: int): Bucket =
    if (FAULT != "time-at-first-start" and d >= HOUR and bkt.pw >= 0 and ownerRuns) { ...bkt, pw: env.now + d } else bkt
  action tick(d: int): bool = all {
    mbox.lead == mbox.last,
    budgetsOf(env.profile).get("tick") == 0 or allowed("tick"),
    env' = { ...clocked, now: env.now + d },
    // A hub server passes on what it holds within the stall and the hang, or never; on both paths.
    wire' = wire.filter(w => w.stage != "hub" or env.now + d <= w.sentAt + HOLD),
    rd' = { ...rd, texts: rd.texts.filter(x => env.now + d <= x.sentAt + (if (x.stage == "queue") QUEUE else HOLD)) },
    log' = log, mbox' = mbox, bkt' = renewed(d), nodes' = nodes,
    ghost' = if (d >= HOUR and ghost.pwt >= 0 and ownerRuns) { ...ghost, pwt: env.now + d } else ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }

  // The profiles in which the log removes a message by its age (`ageLog`), and keeps each entry's stored time.
  // Elsewhere a message leaves the log by `expire`, which stands for its age with no time; there a message below the
  // log's first number counts as ended by age, and the entry's `uid`, distinct for each entry as a stored time is,
  // stands for its stored time.
  def timed: bool = budgetsOf(env.profile).get("ageLog") > 0
  // The stored time of the next entry of the log: the first free part of the step.
  def nextStored: int =
    val mx = env.stored.keys().fold(-1, (a, k) => max2(a, env.stored.get(k)))
    if (mx >= env.now * SUB) mx + 1 else env.now * SUB
  def stamp: int -> int = if (timed) env.stored.put(env.uid + 1, nextStored) else env.stored
  def utime(u: int): int = if (timed) env.stored.get(u) else u
  // The time that a copy names for its message. A gap entry names none; under fault GA1 it names its store time.
  def stime(c: Copy): int = if (c.gapTo > 0) c.st * SUB else utime(c.uid)

  action publish(t: str): bool =
    val u = env.uid + 1
    val q = log.last + 1
    all {
      allowed("publish"),
      log' = { ...log, last: q, ents: log.ents.put(q, msgEntry(u, t)) },
      ghost' = {
        ...ghost,
        due: ghost.due.put(u, SESSIONS.filter(s => followsAt(s, q).topics.contains(t))),
        topic: ghost.topic.put(u, t),
      },
      env' = { ...spend("publish"), uid: u, stored: stamp },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, keepRest,
    }

  // The log removes its first entry once it is 72 hours old: its first number rises, and nothing else changes. A
  // session's newest list stays, since it is written again every 6 hours while the session is present or marked ("What
  // stays"), so a list leaves only once a newer one of its session stands. The ghost notes a message that goes before
  // the slice's stored place has passed it, and also as one that fan-out no longer knows (`lostUnread`) if fan-out's
  // bucket holds no place then (the read service tells it).
  action ageLog: bool = all {
    allowed("ageLog"), log.first <= log.last, env.now >= env.stored.get(ent(log.first).uid) / SUB + MAXAGE,
    ent(log.first).kind != "list"
      or (log.first + 1).to(log.last).exists(q => ent(q).kind == "list" and ent(q).sess == ent(log.first).sess),
    log' = { ...log, first: log.first + 1 },
    env' = spend("ageLog"),
    ghost' =
      if (ent(log.first).kind == "msg" and not(bkt.plog == log.id and bkt.pseq >= log.first)) {
        ...ghost, unread: ghost.unread.union(Set((log.id, log.first))),
        lostUnread: if (bkt.plog == 0) ghost.lostUnread.union(Set((log.id, log.first))) else ghost.lostUnread,
      }
      else ghost,
    mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, keepRest,
  }

  // A session's record of follows and rights, written again: a change of topics, the renewal every 6 hours, a new hash.
  // A change rests on the session's newest record in the log; where the log holds none, it is a whole list that rests
  // on none. The renewal (`rewrite`) is the read service's repeat of that record, written on the condition of its
  // number, so it writes nothing where no list of the session stands: word for word, with the same topics, rights and
  // record it rests on, and the number of its first writing; every other record has its own number. Fault R2H gives the
  // repeat its own number.
  action addRecord(k: str, s: str, ts: Set[str], tok: Tok): bool =
    val u = env.uid + 1
    val q = log.last + 1
    val b = listNum(s, q)
    val be = if (b > 0) ent(b) else NOLIST
    val repeat = k == "rewrite" and b > 0 and be.topics == ts and be.gen == tok.gen and be.sees == tok.sees
    val fw = if (repeat and FAULT != "renewal-no-first") be.fw else q
    all {
      allowed(k),
      log' = { ...log, last: q, ents: log.ents.put(q, listEntry(u, s, ts, tok.gen, tok.sees, fw, if (repeat) be.ro else b)) },
      ses' = ses.set(s, tok),
      env' = { ...spend(k), uid: u, stored: stamp },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
      backup' = backup, rd' = rd, priv' = priv,
    }

  action follow(s: str, ts: Set[str]): bool = all { ts != listAt(s, log.last + 1).topics, addRecord("follow", s, ts, ses.get(s)) }
  action rewrite(s: str): bool =
    all { listAt(s, log.last + 1) != NOLIST, addRecord("rewrite", s, listAt(s, log.last + 1).topics, ses.get(s)) }
  // A change of the scope word: a new hash, the same projects. The sign-in comes only after the last connection ended.
  action rehash(s: str): bool =
    addRecord("rights", s, listAt(s, log.last + 1).topics, { ...ses.get(s), gen: ses.get(s).gen + 1 })
  // Point 10: Dispatch takes P away from s1. Its old token stops at once; it signs in again without P.
  action loseP: bool = all {
    ses.get("s1").sees.contains("P"),
    addRecord("lose", "s1", listAt("s1", log.last + 1).topics, { ...ses.get("s1"), gen: ses.get("s1").gen + 1, sees: Set() }),
  }

  // Point 11: at the closing, P's key stands in envoy_private_projects, with the store's time of the write.
  action close: bool = all {
    allowed("close"), not(closed),
    priv' = { ...priv, closedAt: env.now },
    env' = spend("close"),
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, rd' = rd, ses' = ses,
  }

  // The age limit removes the log's first entry. The slice is never 72 hours behind: a message goes only once the
  // slice's place has passed it. A session's newest record stays while it is present or marked, since it is written
  // again every 6 hours; an older one stays beside it while the slice has not passed the newer one ("What stays").
  // Fault L1 drops that last rule. In profile listEnds, s2 is away: its last record ends by its age once the slice's
  // stored place has passed it.
  action expire: bool =
    val e = ent(log.first)
    val newer = (log.first + 1).to(log.last).filter(q => ent(q).kind == "list" and ent(q).sess == e.sess)
    all {
      allowed("expire"), log.first <= log.last, bkt.plog == log.id,
      if (e.kind == "msg") log.first <= bkt.pseq
      else (newer != Set() and (FAULT == "list-not-kept" or newer.exists(q => q <= bkt.pseq)))
        or (env.profile == "listEnds" and e.sess == "s2" and log.first <= bkt.pseq),
      log' = { ...log, first: log.first + 1 },
      env' = spend("expire"),
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }

  // A restore of the log keeps entries up to k under a new identity and reports k. It runs while all writers are held,
  // so every connection ends and no write in flight lands after it. Fault X1 lets the writes that hub servers hold or a
  // stream took land after it.
  action logRestore(k: int): bool = all {
    allowed("logRestore"), log.first - 1 <= k, k <= log.last,
    log' = { id: log.id + 1, first: log.first, last: k, ents: log.ents.keys().filter(q => q <= k).mapBy(q => log.ents.get(q)), high: k },
    nodes' = REPLICAS.mapBy(r => { ...nodes.get(r), up: false }),
    env' = spend("logRestore"),
    mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
    wire' = if (FAULT == "log-restore-passes-writes") wire.filter(w => w.stage != "client") else Set(),
  }

  // The log loses its entries above k under the same identity, and no server says so; new messages take the lost
  // numbers. Nobody knows it but by a sign.
  action logCut(k: int): bool = all {
    allowed("cut"), log.first - 1 <= k, k < log.last,
    log' = { ...log, last: k, ents: log.ents.keys().filter(q => q <= k).mapBy(q => log.ents.get(q)) },
    ghost' = {
      ...ghost, cut: ghost.cut.union((k + 1).to(log.last).map(q => ent(q).uid)), cutLogs: ghost.cutLogs.union(Set(log.id)),
    },
    env' = spend("cut"),
    mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, keepRest,
  }

  // A server that lost its files leads: by NATS 2.15.4 it begins after its last number, so the log's first number rises
  // to one above its last, under the same identity and with no time, as if the entries had ended by age. `ents` keeps
  // them, as after age.
  action loseStart: bool =
    val gone = SESSIONS.filter(s => log.first.to(log.last).exists(q => ent(q).kind == "list" and ent(q).sess == s))
    all {
      allowed("startLoss"), log.first <= log.last,
      log' = { ...log, first: log.last + 1 },
      ghost' = {
        ...ghost, cutLogs: ghost.cutLogs.union(Set(log.id)), lost: ghost.lost.union(gone),
        unanswered: ghost.unanswered.union(gone),
      },
      env' = spend("startLoss"),
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, keepRest,
    }

  // Fan-out's bucket is lost and comes back empty, with a new identity: no owner key, no place, no rows, no m. Each
  // write of a former owner is refused on the owner key. No session with a list has had an answer from the read service
  // since.
  action bucketLoss: bool = all {
    allowed("bucketLoss"),
    bkt' = {
      rev: bkt.rev + 1, owner: "", keys: SESSIONS.mapBy(s => ZERO), krev: SESSIONS.mapBy(s => bkt.krev.get(s) + 1),
      m: 0, plog: 0, pseq: 0, pw: -1, sign: false, hi: NOREC, bid: bkt.bid + 1, gone: Set(), began: (0, 0),
    },
    env' = spend("bucketLoss"),
    log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
    ghost' = {
      ...ghost, pwt: -1, lostUnread: ghost.unread,
      unanswered: ghost.unanswered.union(SESSIONS.filter(s => newestBefore(s, log.last + 1) > 0)),
    },
  }
  // A session's row in fan-out's bucket falls back to an earlier value of its own, or is gone (a new revision of the
  // key either way). repaired check refuses a first write over a row that it cannot read; it rules out neither a row
  // that is gone nor an older one that reads well. Only the profiles with "rowBack" have the step; "rowLossZero" lets
  // the row go only. The rows there change only by fan-out's writes (`rowsHeld`) and by this step.
  action rowBack(s: str, k: Key): bool = all {
    allowed("rowBack"), k == ZERO or ghost.rowsHeld.get(s).contains(k), env.profile != "rowLossZero" or k == ZERO,
    if (k == ZERO) not(bkt.gone.contains(s)) else k != bkt.keys.get(s),
    bkt' = {
      ...bkt, keys: bkt.keys.set(s, k), krev: bkt.krev.set(s, bkt.krev.get(s) + 1),
      gone: if (k == ZERO) bkt.gone.union(Set(s)) else bkt.gone.exclude(Set(s)),
    },
    env' = spend("rowBack"),
    ghost' = { ...ghost, rowBackAt: if (ghost.rowBackAt < 0) mbox.last else ghost.rowBackAt },
    log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
  }

  // A copy ends by its age. Where the log keeps stored times, that is 72 hours, which the mailbox stream may reach up
  // to an hour before the log does; elsewhere a copy ends only once its message left the log, as it is never older than
  // its message.
  action expireCopy: bool =
    val c = copyAt(mbox.first)
    all {
      allowed("age"), mbox.first <= mbox.last,
      c == NOCOPY or (if (timed) env.now + HOUR >= c.st + MAXAGE else c.logId != log.id or c.seq < log.first),
      mbox' = { ...mbox, first: mbox.first + 1 },
      env' = spend("age"),
      log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }

  // The session's program reads its mailbox in order (profiles with "sread"): the next entry that stands above its
  // place. A gap entry tells it of a loss, and so does a copy whose "copy before" is not its place (a later copy of a
  // batch names the one directly before it). The ghost notes each copy that ended unread and was read past with
  // neither.
  action sessRead(s: str): bool =
    val p = ses.get(s).place
    val ahead = copiesOf(s).filter(c => c.at > p and c.at >= mbox.first and not(hidden(c)))
    val a = ahead.fold(mbox.last + 1, (x, c) => min2(x, c.at))
    val c = copyAt(a)
    val before = if (c.prev == DIRECT) a - 1 else c.prev
    val skipped = copiesOf(s).filter(x => x.at > p and x.at < a and x.at < mbox.first)
    all {
      allowed("sread"), ahead != Set(),
      ses' = ses.set(s, { ...ses.get(s), place: a }),
      ghost' = if (skipped != Set() and c.gapTo == 0 and before == p)
        { ...ghost, silent: ghost.silent.union(skipped.map(x => (s, x.at))) } else ghost,
      env' = spend("sread"),
      log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, backup' = backup, rd' = rd, priv' = priv,
    }

  // A copy whose body cannot be read while the index still knows it, or an index that cannot be loaded.
  action damage(s: str): bool = all {
    allowed("damage"), natsLast(s) > 0,
    mbox' = { ...mbox, damaged: mbox.damaged.union(Set(natsLast(s))) },
    env' = spend("damage"),
    log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action loseIndex(s: str): bool = all {
    allowed("noindex"), natsLast(s) > 0,
    mbox' = { ...mbox, noIndex: mbox.noIndex.union(Set((s, mbox.last))) },
    env' = spend("noindex"),
    log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action repair: bool = all {
    mbox.damaged != Set() or mbox.noIndex != Set(),
    mbox' = { ...mbox, damaged: Set(), noIndex: Set() },
    env' = env, log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  // ENVOY_MAILBOXES reaches its limit, and later has room again.
  action fill: bool = all {
    allowed("full"), not(mbox.full),
    mbox' = { ...mbox, full: true },
    env' = spend("full"),
    log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action room: bool = all {
    mbox.full,
    mbox' = { ...mbox, full: false },
    env' = env, log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  // The mailbox stream's leader changes to a server that has not applied the newest copy yet: a read by number does not
  // find it, and the leader names its own view in a refusal, until it catches up.
  action leaderLag: bool = all {
    allowed("lag"), mbox.lead == mbox.last, mbox.last >= mbox.first,
    mbox' = { ...mbox, lead: mbox.last - 1 },
    env' = spend("lag"),
    log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action catchUp: bool = all {
    mbox.lead < mbox.last,
    mbox' = { ...mbox, lead: mbox.last },
    env' = env, log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  // A message of the log that a server cannot load for a while, and loads again.
  action unreadable(q: int): bool = all {
    allowed("unreadable"), q >= log.first, q <= log.last, ent(q).kind == "msg",
    env' = { ...spend("unreadable"), bad: env.bad.union(Set(q)) },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action readable: bool = all {
    env.bad != Set(),
    env' = { ...env, bad: Set() },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }

  // The bucket is copied before the mailbox, so a restored m is never ahead of the restored mailbox; here both at once.
  action takeBackup: bool = all {
    allowed("backup"),
    backup' = { taken: true, mbox: mbox, keys: bkt.keys, m: bkt.m, plog: bkt.plog, pseq: bkt.pseq, pw: bkt.pw, hi: bkt.hi },
    env' = spend("backup"),
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    rd' = rd, ses' = ses, priv' = priv,
  }

  // The copies of a restored stream in their stored order, as a traversal of the new identity first sees them.
  def restoredOrder(s: str): List[int] =
    range(1, backup.mbox.last + 1).foldl([], (l, a) =>
      backup.mbox.copies.filter(c => c.sess == s and c.at == a and not(has(l, c.uid))).fold(l, (l2, c) => l2.append(c.uid)))

  // ENVOY_MAILBOXES goes back to the backup under a new identity, with the bucket's keys, each written again (a new
  // revision). The restore ends every connection first, and no write in flight reaches the restored stream. The owner
  // key is not rolled back. A return after a lost quorum with fewer copies (T2) is a recovery that can lose confirmed
  // writes, so it too gives a new identity; the model takes it as this restore, from the surviving server's state.
  // Fault T2 keeps the identity.
  action mboxRestore: bool =
    val nid = if (FAULT == "same-identity") mbox.id else mbox.id + 1
    all {
      allowed("mboxRestore"), backup.taken,
      mbox' = { ...backup.mbox, id: nid, lead: backup.mbox.last },
      bkt' = { ...bkt, keys: backup.keys, krev: SESSIONS.mapBy(s => bkt.krev.get(s) + 1), m: backup.m, plog: backup.plog,
        pseq: backup.pseq, pw: backup.pw, hi: backup.hi },
      nodes' = REPLICAS.mapBy(r => { ...nodes.get(r), up: false }),
      wire' = Set(),
      ghost' = {
        ...ghost, firstSeen: SESSIONS.fold(ghost.firstSeen, (f, s) => f.put((s, nid), restoredOrder(s))), pwt: backup.pw,
      },
      env' = spend("mboxRestore"),
      log' = log, keepRest,
    }

  // ---------------- Fan-out's replicas ----------------

  action setNode(r: str, me: Rep): bool = all {
    nodes' = nodes.set(r, me),
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, wire' = wire, ghost' = ghost, keepRest,
  }

  action pause(r: str): bool = all {
    allowed("pause"), not(nodes.get(r).paused),
    nodes' = nodes.set(r, { ...nodes.get(r), paused: true }),
    env' = spend("pause"),
    log' = log, mbox' = mbox, bkt' = bkt, wire' = wire, ghost' = ghost, keepRest,
  }
  action resume(r: str): bool = all { nodes.get(r).paused, setNode(r, { ...nodes.get(r), paused: false }) }

  // Point 12: the connection ends for good; the next one starts with nothing in memory that was judged or read on the
  // old one. A write whose answer did not come is a lost answer, which the owner resolves before it goes on (`resolve`).
  // `late` is CLOCK when the hub server's clock stepped back at this sign-in. Fault W6 lets the client send its
  // buffered writes again on the new connection; fault N7 forgets the lost answer; fault W7 keeps the list it read.
  action reconnectAt(r: str, late: int): bool =
    val me = nodes.get(r)
    all {
      not(me.paused), not(alive(me)),
      nodes' = nodes.set(r, {
        ...me, conn: me.conn + 1, end: env.now + LIFE, late: late, up: true, idRead: false,
        lk: FAULT == "new-conn-keeps-list" and me.lk,
        pend:
          if (FAULT == "client-resend") me.pend
          else SESSIONS.mapBy(s =>
            if ((me.pend.get(s).st == "out" or me.pend.get(s).st == "lost") and FAULT != "resend-only") { ...me.pend.get(s), st: "lost" } else IDLE),
      }),
      wire' = if (FAULT == "client-resend") wire else wire.filter(w => not(w.rep == r and w.stage == "client")),
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
    }
  action reconnect(r: str): bool = reconnectAt(r, 0)

  // A session's key after its entry at number n (design line 115): the number comes from that entry, and the mark
  // from the newest entry at or below it that names a log number (a copy, or a gap entry with a number), among those
  // that stand and can be read. A gap entry that names no log number (the missing-row gap) is no floor; where no
  // entry below it names one, the mark stays. The tail read, the follower, rule B, the missing-row gap and the
  // refusal (`check`) all take the mark so. Fault "gap-hides-copy" takes the mark from the entry at n alone.
  def markAt(k: Key, s: str, n: int): Key =
    val c = copyAt(n)
    val named = copiesOf(s).filter(d => d.at <= n and d.at >= mbox.first and not(hidden(d)) and cLog(d) > 0)
    val d = copyAt(maxOf(named.map(x => x.at)))
    if (FAULT == "gap-hides-copy" or not(c.gapTo > 0 and c.gapLog == 0)) markKey(k, n, c.gapTo > 0, cLog(c), cSeq(c))
    else if (named == Set()) { ...k, num: n }
    else markKey(k, n, d.gapTo > 0, cLog(d), cSeq(d))
  // Reading the headers of the mailbox stream above `from`: each number and each message mark below what is found is
  // raised. `read` false leaves the numbers as they are; `mark` false raises the number alone.
  def headerRaise(ks: str -> Key, from: int, read: bool, mark: bool): str -> Key =
    SESSIONS.mapBy(s =>
      val cs = copiesOf(s).filter(c => c.at > from and not(hidden(c)))
      if (cs == Set() or not(read)) ks.get(s)
      else
        val c = copyAt(maxOf(cs.map(x => x.at)))
        if (c.at <= ks.get(s).num) ks.get(s)
        else if (not(mark)) { ...ks.get(s), num: c.at }
        else markAt(ks.get(s), s, c.at))

  // The slice's place as a new owner starts from it: under another log identity, no higher than the restored log.
  def placeStart: int = if (bkt.plog == log.id) bkt.pseq else min2(bkt.pseq, log.high)

  // A new owner, or an owner that goes back to a restored mailbox: it reads the bucket and reads the mailbox from m +
  // 1. Fault N1 leaves the tail read out, and rule B (`ownerRule`) too, which reads the same newest copy at the new
  // owner's first handle of each session and alone covers what the tail read finds; fault N6 keeps no message mark.
  def tailRaise(ks: str -> Key, from: int): str -> Key =
    headerRaise(ks, from, FAULT != "no-tail-read", FAULT != "tail-no-mark")

  // A slice with no place (its bucket came back empty, or under fault R1G it never started) reads the log's last
  // number, then looks for any session's record in the log under its present identity: with none it is the first start,
  // at the last number; with one the place was lost, and it begins just below the log's first number, skipping for each
  // session what its mailbox holds by the tail read, from m = 0 (each session's newest copy's source number, or the
  // last number that its newest gap entry tells). Fault R1J always takes the last number.
  def lostPlace: bool = FAULT != "no-place-last" and log.first.to(log.last).exists(q => ent(q).kind == "list")
  def startAt: int = if (bkt.plog != 0) placeStart else if (lostPlace) log.first - 1 else log.last

  // The one look for a session at place n: the newest record of the session at or below n that the log holds counts.
  // With none, only the session's oldest record above n decides, a repeat as if it stood at the number of its first
  // writing: first written at or below n, its list counts from n on (after a gap of the log the session gets that gap);
  // first written above n and resting on none, the session is new there and is owed nothing before it; first written
  // above n and resting on another record, the session gets one gap entry up to the number before it and goes on from
  // there. The result: the list, and the last number of that gap entry (0: none). Fault R2M counts a repeat at its own
  // number; so does fault L1, since this rule alone covers the older list that L1 drops.
  def listRule(s: str, n: int): (Entry, int) =
    val at = listNum(s, n + 1)
    val above = (n + 1).to(log.last).filter(q => q >= log.first and ent(q).kind == "list" and ent(q).sess == s)
    val e = above.fold(log.last + 1, (a, q) => min2(a, q))
    val f = if (FAULT == "repeat-own-number" or FAULT == "list-not-kept") e else ent(e).fw
    if (at > 0) (ent(at), 0)
    else if (above == Set()) (NOLIST, 0)
    else if (f <= n) (ent(e), 0)
    else if (ent(e).ro == 0) (NOLIST, 0)
    else (ent(e), e - 1)

  // The rule for a session whose row names no list entry (absent or never written; it reads as ZERO) and whose list is
  // not new. The entry that decides is the session's newest list at or below the place, which the Envoy-List-Before of
  // the first list above the place names: Envoy writes the row at each list that it passes, so its first write stands
  // there, while the model's owner may pass more lists before its first write of the row. Entries that ended by age
  // still count. The row was lost where that entry lies at or after `began`, or where `began` names another log
  // identity or none (not known). Where no such entry exists, the row was lost only where `began` names another log
  // identity or none: under the log's present identity nothing was passed under this bucket, and the first row takes
  // the mailbox's newest number. A session with no list needs no row. The numbers in rests_on and first_seq never
  // decide; fault began-by-rests-on decides by the entry that the deciding one rests on. `pl` and `began`: the place
  // and `began` as the owner read them at its takeover.
  def rowLost(me: Rep, s: str, pl: int, began: (int, int)): bool =
    val q = newestBefore(s, pl + 1)
    val d = if (FAULT == "began-by-rests-on" and q > 0 and ent(q).ro > 0) ent(q).ro else q
    val otherBegan = began._1 != log.id
    if (q > 0) otherBegan or d >= began._2 else me.lst.get(s) != NOLIST and otherBegan
  // A list is new for a session without a row, which gets its first row without a gap: it carries neither
  // Envoy-List-Write-Before, first_seq nor first_write (`fwr`; its first writing is its own number), rests on none, and
  // the owner stands at it; and the mailbox holds nothing of the session. Fault written-back-as-new takes a list that
  // the read service wrote back as new.
  def isFirstList(e: Entry): bool = e.ro == 0 and 1 <= e.fw and e.fw <= log.last and log.ents.get(e.fw).uid == e.uid
  def isNew(s: str, e: Entry, p: int): bool =
    isFirstList(e) and p <= e.fw + 1 and (not(e.fwr) or FAULT == "written-back-as-new") and natsLast(s) == 0
  // An owner's start runs the one look at its place, or just below the log's first number where the place lies lower
  // (`handle` runs it there again with the log's gap). Fault R2F runs the look only after a gap: the start takes the
  // newest list before its place. The owner reads the place and the rows once, here, and its rule at each first write
  // decides from that read (`readE`, `readPlace`, `readBegan`), with `began` as its takeover writes it where the slice
  // had no place.
  def owning(me: Rep, rev: int, follow: bool): Rep =
    val start = startAt
    val rule = SESSIONS.mapBy(s => listRule(s, max2(start, log.first - 1)))
    val ks = tailRaise(bkt.keys, bkt.m)
    val lsts = SESSIONS.mapBy(s => if (FAULT == "rule-at-gap-only") listAt(s, start + 1) else rule.get(s)._1)
    {
      ...me, role: "owner", rev: rev, knownLog: log.id, knownMbox: mbox.id,
      sc: SESSIONS.mapBy(s => start + 1),
      lst: lsts,
      gto: SESSIONS.mapBy(s => if (FAULT == "rule-at-gap-only") 0 else rule.get(s)._2),
      key: ks, krev: bkt.krev,
      pend: SESSIONS.mapBy(s => IDLE),
      dirty: SESSIONS.filter(s => ks.get(s).num != bkt.keys.get(s).num),
      rowNum: SESSIONS.mapBy(s => bkt.keys.get(s).num),
      mseen: max2(bkt.m, if (FAULT == "no-tail-read") bkt.m else mbox.last),
      fpos: mbox.last,
      funtil: if (follow) env.now + FOLLOW else -1,
      cmp: SESSIONS,
      owe: Set(),
      readE: SESSIONS.mapBy(s => bkt.keys.get(s).e),
      readPlace: start,
      readBegan: if (bkt.plog == 0) (log.id, start) else bkt.began,
    }

  // On each new connection the replica reads both identities and the owner key. An owner whose mailbox identity changed
  // goes back to the restored keys; one whose log identity changed goes on from the highest restored sequence, and
  // takes each session's list there by the takeover's one look (`listRule`): a list written again counts from its first
  // writing, as a list of the earlier log counts through its ancestry (design line 171). Fault 5 goes on from what it
  // knew before the restore of the mailbox.
  action readIds(r: str): bool =
    val me = nodes.get(r)
    val seen = { ...me, idRead: true, knownLog: log.id, knownMbox: mbox.id }
    val stillOwner = me.role == "owner" and bkt.owner == r and bkt.rev == me.rev
    val mboxChanged = mbox.id != me.knownMbox and FAULT != "restore-keeps-memory"
    val logChanged = log.id != me.knownLog
    val nxt =
      if (me.role == "owner" and not(stillOwner)) { ...seen, role: "standby" }
      else if (not(stillOwner)) seen
      else if (mboxChanged) owning(seen, me.rev, false)
      else if (logChanged) {
        ...seen,
        sc: SESSIONS.mapBy(s => min2(me.sc.get(s), log.high + 1)),
        lst: SESSIONS.mapBy(s => listRule(s, min2(me.sc.get(s), log.high + 1) - 1)._1),
        gto: SESSIONS.mapBy(s => listRule(s, min2(me.sc.get(s), log.high + 1) - 1)._2),
      }
      else seen
    all { not(me.paused), alive(me), not(me.idRead), setNode(r, nxt) }

  // Point 12: each running program reads envoy_private_projects again; a new connection reads it first.
  action readList(r: str, stale: bool): bool =
    val me = nodes.get(r)
    all { not(me.paused), alive(me), setNode(r, { ...me, lk: true, lpriv: listRead(stale), lat: env.now }) }

  // The takeover's look: the new owner reads the log once, at the highest number h of m's record and of the copies of
  // the tail read (above m), each with the stored time that it names. A sign: h above the log's last number; at h a
  // message with another stored time; or h below the log's first number and the message less than 71 hours old. No sign
  // once it is 71 hours old or older. (The log keeps first..last without a hole, so the row "none, not below the first
  // number" does not arise.) A gap entry names no log number, so the look passes over it. The look, the comparison of
  // two copies and the slice's place count only numbers of the log's present identity. Fault LE1 leaves the look out;
  // fault LE3 signs at every h below the first number, without the time; fault LI1 counts numbers of an earlier
  // identity too.
  def present(l: int): bool = l == log.id or FAULT == "old-identity-counts"
  def endLost(cs: Set[Copy], rec: MRec): bool =
    val named = cs.filter(c => c.seq > 0 and present(c.logId)).map(c => (c.seq, stime(c)))
      .union(if (present(rec.logId) and rec.seq > 0) Set((rec.seq, rec.t)) else Set())
    val h = maxOf(named.map(x => x._1))
    val atH = named.filter(x => x._1 == h).map(x => x._2)
    FAULT != "no-end-look" and named != Set() and (
      h > log.last
      or (h >= log.first and atH.exists(t => t != utime(ent(h).uid)))
      or (h < log.first and (FAULT == "age-without-time" or atH.exists(t => timed and env.now < t / SUB + AGE71))))

  // A standby takes the slice by a write conditional on the owner key, at any time (the lease is not modelled); where
  // the bucket holds no owner key (it came back empty, or under fault R1G no slice has started) that write is the
  // slice's start, outside the takeover budget. A slice with no place writes the one that it starts from: at the first
  // start, with its time and the word that nothing was left to read; where the place was lost, with an alert. A session
  // that has a key (its first list was taken in) but no record in the log at or above the place gets a gap; a session
  // with a record above the place is the list rule's case. Fault T5 tells no gap.
  action takeover(r: str): bool =
    val me = nodes.get(r)
    val start = startAt
    val noPlace = bkt.plog == 0
    val noList = SESSIONS.filter(s => listAt(s, start + 1) == NOLIST
      and not((start + 1).to(log.last).exists(q => q >= log.first and ent(q).kind == "list" and ent(q).sess == s))
      and 1.to(start).exists(q => q <= log.last and ent(q).kind == "list" and ent(q).sess == s))
    val tailRead = if (FAULT == "no-tail-read") Set() else mbox.copies.filter(c => c.at > bkt.m and not(hidden(c)))
    val sign = endLost(tailRead, bkt.hi)
    all {
      allowed("takeover") or bkt.owner == "", me.role != "owner", active(me),
      bkt' = {
        ...bkt, rev: bkt.rev + 1, owner: r, sign: sign,
        plog: if (noPlace) log.id else bkt.plog, pseq: if (noPlace) start else bkt.pseq,
        pw: if (noPlace) (if (lostPlace) -1 else env.now) else bkt.pw, began: if (noPlace) (log.id, start) else bkt.began,
      },
      nodes' = nodes.set(r, owning(me, bkt.rev + 1, true)),
      ghost' = {
        ...ghost, takeoverAt: env.now,
        gaps: if (FAULT == "no-gap") ghost.gaps else ghost.gaps.union(noList.map(s => (s, log.id, start + 1))),
        lookFrom: if (ghost.cut != Set() and bkt.plog == log.id) start else ghost.lookFrom,
        signLog: if (sign) log.id else ghost.signLog,
        alerts: if (noPlace and lostPlace) ghost.alerts + 1 else ghost.alerts,
        pwt: if (noPlace) (if (lostPlace) -1 else env.now) else ghost.pwt,
      },
      env' = if (bkt.owner == "") env else spend("takeover"),
      log' = log, mbox' = mbox, wire' = wire, keepRest,
    }

  // The tail follower: after a takeover it reads each copy stored up to its end, and raises numbers and marks.
  action followTail(r: str): bool =
    val me = nodes.get(r)
    val seen = mbox.copies.filter(c => c.at > me.fpos and c.st <= me.funtil and not(hidden(c)))
    val ks = SESSIONS.mapBy(s =>
      val cs = seen.filter(c => c.sess == s)
      if (cs == Set()) me.key.get(s)
      else
        val c = copyAt(maxOf(cs.map(x => x.at)))
        if (c.at <= me.key.get(s).num) me.key.get(s) else markAt(me.key.get(s), s, c.at))
    all {
      not(me.paused), me.role == "owner", seen != Set(),
      setNode(r, {
        ...me, key: ks, fpos: maxOf(seen.map(c => c.at)), mseen: max2(me.mseen, maxOf(seen.map(c => c.at))),
        dirty: me.dirty.union(SESSIONS.filter(s => ks.get(s) != me.key.get(s))),
      }),
    }

  def followerDone(me: Rep): bool =
    env.now > me.funtil and not(mbox.copies.exists(c => c.at > me.fpos and c.st <= me.funtil and not(hidden(c))))

  def judgeable(me: Rep, t: str): bool = t != "A" or fresh(me.lk, me.lat)
  def skipped(me: Rep, s: str, q: int): bool = me.key.get(s).mlog == log.id and q <= me.key.get(s).mseq
  def wants(me: Rep, s: str, q: int): bool =
    q <= log.last and q >= log.first and ent(q).kind == "msg" and not(skipped(me, s, q))
      and me.lst.get(s).topics.contains(ent(q).topic) and judgeable(me, ent(q).topic)
      and visibleTo(ent(q).topic, me.lst.get(s).sees, me.lpriv)
  def itemAt(q: int): Item = { logId: log.id, seq: q, uid: ent(q).uid, gapLog: 0, gapFrom: 0, gapTo: 0, topic: ent(q).topic }

  // The owner handles the entry at session s's place: one copy, or a batch of two (point 3), for one session at a time;
  // sessions in any interleaving. It holds a copy of topic A while its list is unknown. It stops at a message that it
  // cannot read, until it can (the design, "A hole in the log": fan-out stops there); fault E1 passes it. A place below
  // the log's first number in the profiles where the log removes messages by their time means that messages ended by
  // age before the slice read them, or that the log lost its start; under `expire` it means that the stored place has
  // passed them. First the slice looks for the sign (`placeYoung`). Only without it does the first number tell a gap.
  // Before the gap's entries are written, the one look (`listRule`) runs for each session that the owner knows no list
  // of: the gap of the log goes to each session that it knew and each that the look finds with a list first written at
  // or below the end of the gap, whose list then counts from the first number on; where the look owes a session a gap
  // up to its oldest record, one entry names the higher number. A session whose row has reached the gap's last number
  // gets none. The entry is written like a copy on its condition; the place passes those numbers once it is answered. A
  // gap that the look owed at the owner's start (`gto`) is written the same way. Fault R2L runs the look only at a
  // start; fault R2N gives the gap only to the sessions that the owner knew before the look. Fault GA1 lets the entry
  // name that number as a copy names its message; GA2 moves the place when the entry is sent; GA3 writes the entry also
  // where the row has reached the number; GA5 lets the first number alone decide. The sign, from the slice's stored
  // place q: the time of the place's last write, when that write said that nothing was left to read, under 71 hours
  // old, with the log's first number more than one above q: whatever stood between was stored after that write and has
  // not ended by age. Or the look's table at the message at q: below the first number and less than 71 hours old, by
  // its stored time, which `ents` keeps after age. A place under an earlier log identity counts for nothing. Fault R1F
  // has only the table.
  def placeYoung: bool =
    val q = bkt.pseq
    val fromWrite = FAULT != "start-without-time" and bkt.pw >= 0 and log.first > q + 1 and env.now < bkt.pw + AGE71
    val fromTable = 0 < q and q < log.first and env.now < utime(ent(q).uid) / SUB + AGE71
    timed and present(bkt.plog) and (fromWrite or fromTable)
  // The same sign as it stands, whatever a fault lets the slice see of it: the place write's time as it happened.
  def trueYoung: bool =
    val q = bkt.pseq
    timed and bkt.plog == log.id and (
      (ghost.pwt >= 0 and log.first > q + 1 and env.now < ghost.pwt + AGE71)
      or (0 < q and q < log.first and env.now < utime(ent(q).uid) / SUB + AGE71))
  action handle(r: str, s: str, batch: bool): bool =
    val me0 = nodes.get(r)
    val me = compared(me0, s)
    val p = me.sc.get(s)
    val e = ent(p)
    val k0 = me.key.get(s)
    val atZero = FAULT == "first-list-starts-at-zero" and bkt.keys.get(s) == ZERO and isFirstList(e)
    val below = p < log.first
    val known = me.lst.get(s) != NOLIST
    val look = below and not(known) and FAULT != "look-only-at-start"
    val rule = listRule(s, log.first - 1)
    val owed = not(below) and p <= me.gto.get(s)
    val gapTo = if (look) max2(log.first - 1, rule._2) else if (below) log.first - 1 else me.gto.get(s)
    val found = look and rule._1 != NOLIST and FAULT != "gap-known-only"
    val placeSign = timed and below and placeYoung and FAULT != "first-number-decides"
    val gap = ((timed and below and (known or found)) or owed)
      and (FAULT == "gap-all-again" or not(k0.mlog == log.id and k0.mseq >= gapTo))
    val named = FAULT == "gap-names-message"
    val gi = {
      logId: if (named) log.id else 0, seq: if (named) gapTo else 0, uid: 0,
      gapLog: log.id, gapFrom: if (k0.mlog == log.id) max2(p, k0.mseq + 1) else p, gapTo: gapTo, topic: "",
    }
    val two = not(gap) and MODE == "batch" and batch and wants(me, s, p + 1) and not(env.bad.contains(p + 1))
    val items = if (gap) [gi] else if (two) [itemAt(p), itemAt(p + 1)] else [itemAt(p)]
    val w = {
      wid: env.wid + 1, rep: r, conn: me.conn, sess: s, items: items,
      gen: if (gap and not(known)) rule._1.gen else me.lst.get(s).gen,
      cond: k0.num, prev: k0.num, sentAt: -1, stage: "client",
    }
    val pd = {
      st: "out", wid: env.wid + 1, items: items, cond: w.cond, prev: w.prev, gen: w.gen, cend: me.end, named: 0,
      since: -1, mfl: me.mseen,
    }
    all {
      active(me), me.role == "owner", me.pend.get(s).st == "idle", p <= log.last,
      not(me.owe.contains(s)),
      not(env.bad.contains(p)) or FAULT == "pass-unreadable",
      below or owed or env.bad.contains(p) or e.kind != "msg" or skipped(me, s, p)
        or not(me.lst.get(s).topics.contains(e.topic)) or judgeable(me, e.topic),
      if (placeSign) all {
        bkt' = { ...bkt, sign: true }, ghost' = { ...ghost, signLog: log.id },
        env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
      }
      else if (gap) all {
        nodes' = nodes.set(r, {
          ...me, pend: me.pend.set(s, pd), sc: if (FAULT == "gap-place-first") me.sc.set(s, gapTo + 1) else me.sc,
          lst: if (look) me.lst.set(s, rule._1) else me.lst,
        }),
        wire' = wire.union(Set(w)),
        env' = { ...env, wid: env.wid + 1 },
        log' = log, mbox' = mbox, bkt' = bkt, keepRest,
        ghost' = if (below and trueYoung) { ...ghost, young: ghost.young.union(Set((s, log.id))) } else ghost,
      }
      else if (below) setNode(r, { ...me0, lst: if (look) me0.lst.set(s, rule._1) else me0.lst, sc: me0.sc.set(s, log.first) })
      else if (env.bad.contains(p)) setNode(r, { ...me0, sc: me0.sc.set(s, p + 1) })
      // Passing an entry of the session's list renews the row, which then names it; the place waits for that write.
      // Fault first-list-starts-at-zero: at a never-renewed first list of a session without a row, the row's number
      // starts at 0, with no read of the mailbox (rule B is not applied); the message mark stays.
      else if (e.kind == "list" and e.sess == s)
        val renewed = {
          ...me0, lst: me0.lst.set(s, e), sc: me0.sc.set(s, p + 1), dirty: me0.dirty.union(Set(s)),
          key: me0.key.set(s, { ...me0.key.get(s), num: if (atZero) 0 else me0.key.get(s).num, e: e.uid }),
        }
        setNode(r, if (atZero) leaveCmp(renewed, s) else renewed)
      else if (e.kind == "list" or not(me0.lst.get(s).topics.contains(e.topic))
        or (FAULT == "copied-judged-before-b" and skipped(me0, s, p)))
        setNode(r, { ...me0, sc: me0.sc.set(s, p + 1) })
      else if (not(visibleTo(e.topic, me0.lst.get(s).sees, me0.lpriv))) setNode(r, { ...me0, sc: me0.sc.set(s, p + 1) })
      // A message is judged copied by the key after rule B: where B raised the number and mark over it, the owner passes
      // it, the raised key stands and the row follows it, and B counts as used. Fault copied-judged-before-b judges by
      // the key before B and copies the message again.
      else if (FAULT != "copied-judged-before-b" and skipped(me, s, p)) setNode(r, { ...me, sc: me.sc.set(s, p + 1) })
      else all {
        nodes' = nodes.set(r, { ...me, pend: me.pend.set(s, pd) }),
        wire' = wire.union(Set(w)),
        env' = { ...env, wid: env.wid + 1 },
        log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
      },
    }

  // The client sends a write to a hub server on the connection on which it was judged, up to the closing connection's
  // last writes. Fault W6: on the next one too.
  action push(w: Write): bool =
    val me = nodes.get(w.rep)
    all {
      w.stage == "client", not(me.paused), canSend(me), w.conn == me.conn or FAULT == "client-resend",
      wire' = wire.exclude(Set(w)).union(Set({ ...w, conn: me.conn, stage: "hub", sentAt: env.now })),
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, ghost' = ghost, keepRest,
    }

  // Point 3 asks for the write again: the owner sends it on the same connection, unless its message mark has passed
  // the write's last message meanwhile (the follower found the copy), which counts the write as stored. Fault N7 also
  // sends it again when no answer came, with nothing read first.
  action resend(r: str, s: str): bool =
    val me = nodes.get(r)
    val pd = me.pend.get(s)
    val lastIt = pd.items[pd.items.length() - 1]
    val covered = me.key.get(s).mlog == itLog(lastIt) and me.key.get(s).mseq >= itSeq(lastIt)
    val w = {
      wid: env.wid + 1, rep: r, conn: me.conn, sess: s, gen: pd.gen, items: pd.items, cond: pd.cond, prev: pd.prev,
      sentAt: -1, stage: "client",
    }
    all {
      active(me), me.role == "owner",
      pd.st == "retry" or (FAULT == "resend-only" and pd.st == "out" and not(wire.exists(x => x.wid == pd.wid))),
      if (covered and pd.st == "retry")
        setNode(r, { ...me, pend: me.pend.set(s, IDLE), sc: if (itLog(lastIt) == log.id) me.sc.set(s, itSeq(lastIt) + 1) else me.sc })
      else all {
        nodes' = nodes.set(r, { ...me, pend: me.pend.set(s, { ...pd, st: "out", wid: env.wid + 1, cend: me.end }) }),
        wire' = wire.union(Set(w)),
        env' = { ...env, wid: env.wid + 1 },
        log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
      },
    }

  // A lost answer is resolved before the owner goes on: it reads the headers of the mailbox stream from what it has
  // seen up to the stream's last sequence, read now, and raises each number and mark. Its write counts as stored if
  // the session's newest copy is from that message or a later one of the same log; else it is sent again on the same
  // connection, or, after a new connection, judged again from the session's place. Its follower then keeps reading
  // the stream until the connection that carried the write has ended and the 480 s margin has passed, so a write that
  // a hub server held still raises the number. Fault N9 stops at the header read.
  action resolve(r: str, s: str): bool =
    val me = nodes.get(r)
    val pd = me.pend.get(s)
    val ks = headerRaise(me.key, me.mseen, true, true)
    val lastItem = pd.items[pd.items.length() - 1]
    val done = ks.get(s).mlog == itLog(lastItem) and ks.get(s).mseq >= itSeq(lastItem)
    val follow = FAULT != "follower-stops-at-read" and pd.cend + MARGIN > me.funtil
    all {
      FAULT != "resend-only", active(me), me.role == "owner",
      pd.st == "lost" or (pd.st == "out" and not(wire.exists(x => x.wid == pd.wid and x.stage == "client"))),
      setNode(r, {
        ...me, key: ks, mseen: max2(me.mseen, mbox.last),
        dirty: me.dirty.union(SESSIONS.filter(x => ks.get(x) != me.key.get(x))),
        sc: if (done and itLog(lastItem) == log.id) me.sc.set(s, itSeq(lastItem) + 1) else me.sc,
        pend: me.pend.set(s,
          if (done or pd.st == "lost") IDLE
          else { ...pd, st: "retry", cond: ks.get(s).num, prev: ks.get(s).num }),
        fpos: if (follow) max2(me.fpos, mbox.last) else me.fpos,
        funtil: if (follow) pd.cend + MARGIN else me.funtil,
      }),
    }

  // m's record as m moves to n, from the record and the copies above the stored m up to n, which the owner knows by m's
  // three bounds. A record under an earlier log identity counts for nothing, and only copies under the present one
  // count (fault LI1 counts the others too). Fault LE2 keeps the record as it was; fault LE4 takes the newest copy at
  // the highest number, also where the record names that number with another stored time.
  def passed(n: int): Set[Copy] = mbox.copies.filter(c => c.at > bkt.m and c.at <= n and c.seq > 0 and present(c.logId))
  def recBase: MRec = if (present(bkt.hi.logId)) bkt.hi else NOREC
  def hiAfter(n: int): MRec =
    val cs = passed(n)
    val h = maxOf(cs.map(c => c.seq))
    val newest = copyAt(maxOf(cs.filter(c => c.seq == h).map(c => c.at)))
    if (FAULT == "end-mark-stale") bkt.hi
    else if (cs == Set() or h < recBase.seq or (h == recBase.seq and FAULT != "end-mark-keeps-one")) recBase
    else { logId: log.id, seq: h, t: stime(newest) }
  // At a write of m: a copy that m would pass and that names the record's number with another stored time, or two such
  // copies with one number and two stored times, raise the sign at once, and m does not move. Fault LE4 leaves this
  // out.
  def twoIds(n: int): bool =
    val cs = passed(n)
    FAULT != "end-mark-keeps-one" and cs.exists(c =>
      (recBase.seq > 0 and c.seq == recBase.seq and stime(c) != recBase.t)
        or cs.exists(d => d.seq == c.seq and stime(d) != stime(c)))
  // The owner notes that sign instead of its write.
  action signAtM: bool = all { bkt' = { ...bkt, sign: true }, nodes' = nodes, ghost' = { ...ghost, signLog: log.id } }

  // The time that a write of place `pos` records with the word that nothing was left to read: now, where the place is
  // the log's last number; else none. Fault R1H keeps only the first start's time, while the place stays where that
  // start put it.
  def placeWord(pos: int): int =
    if (FAULT == "time-at-first-start") (if (pos == bkt.pseq and bkt.plog == log.id) bkt.pw else -1)
    else if (pos == log.last) env.now else -1

  // The owner writes the keys of the sessions it touched and the slice's key in one batch, conditional on the owner
  // key. On a refusal it reads the owner key and stops if another holds it.
  action writeKeys(r: str): bool =
    val me = nodes.get(r)
    val pos = SESSIONS.fold(log.last + 1, (m, s) => min2(m, me.sc.get(s))) - 1
    all {
      MODE == "batch", active(me), me.role == "owner",
      me.dirty != Set() or pos != bkt.pseq or me.mseen != bkt.m,
      if (bkt.rev != me.rev and FAULT != "keys-without-owner-key") all { refusedOnOwner(r, me), ghost' = ghost }
      else if (twoIds(me.mseen)) signAtM
      else all {
        bkt' = {
          ...bkt, keys: SESSIONS.mapBy(s => if (me.dirty.contains(s)) me.key.get(s) else bkt.keys.get(s)), m: me.mseen,
          hi: hiAfter(me.mseen), plog: log.id, pseq: pos, pw: placeWord(pos), gone: bkt.gone.exclude(me.dirty),
        },
        nodes' = nodes.set(r, { ...me, dirty: Set(), rowNum: SESSIONS.mapBy(s => if (me.dirty.contains(s)) me.key.get(s).num else me.rowNum.get(s)) }),
        ghost' = {
          ...ghost, pwt: if (pos == log.last) env.now else -1,
          rowsHeld: if (allowed("rowBack")) SESSIONS.mapBy(s =>
            if (me.dirty.contains(s)) ghost.rowsHeld.get(s).union(Set(me.key.get(s))) else ghost.rowsHeld.get(s))
            else ghost.rowsHeld,
        },
      },
      env' = env, log' = log, mbox' = mbox, wire' = wire, keepRest,
    }
  // A write refused on the owner key: the writer reads the owner key and stops if another holds it.
  action refusedOnOwner(r: str, me: Rep): bool = all {
    bkt' = bkt,
    nodes' = nodes.set(r, if (bkt.owner != r) { ...me, role: "standby", pend: SESSIONS.mapBy(s => IDLE) } else me),
  }

  // The modes "single" and "single-own": one session's row. On the owner condition ("single"), a refusal ends as for
  // the batch. On its own key's revision ("single-own"), a refusal reads that key at the leader (rule A): where the
  // slice is no longer its own (another owner, or the bucket came back with none), the replica stops as on the owner
  // condition, with no gap and no row. Else the owner keeps the higher number of the two and never takes an older
  // stored value; from a higher stored number it takes the number and the mark alone, and its own list entry stays. The
  // row stays to be written while the stored one is behind the kept one in its number or its list entry, and the owner
  // then writes its whole row again on the revision that it read: a row that went back or vanished after the takeover's
  // read is so restored, and nothing is told. (A higher stored number with an older list entry needs a session that is
  // behind, whose row names a newer list while a message before it is still owed; module wayA has no such session, so
  // this module cannot reach that order.) A running owner writes no missing-row gap there; only a new owner's rule
  // (`ownerRule`) owes it, before its first write. A new owner applies that rule first, without rule B under faults
  // "renew-without-compare" and N1. Fault SW2 writes with no condition; fault "adopt-older-row" takes the stored value
  // after a refusal; fault "running-owner-tells" owes the missing-row gap after a refusal that finds the row gone, by
  // the bucket as it is then; fault "refusal-clears-by-number" stops writing once the stored number has reached its
  // own, whatever list entry the stored row names.
  action writeRow(r: str, s: str): bool =
    val me = ownerRule(nodes.get(r), s, FAULT != "renew-without-compare" and FAULT != "no-tail-read")
    val own = MODE == "single-own"
    val ok = FAULT == "row-no-condition" or (if (own) bkt.krev.get(s) == me.krev.get(s) else bkt.rev == me.rev)
    val k = bkt.keys.get(s)
    val nrev = bkt.krev.get(s) + 1
    val adopt = FAULT == "adopt-older-row"
    val kept = if (adopt) k else if (k.num > me.key.get(s).num) { ...k, e: me.key.get(s).e } else me.key.get(s)
    val current = if (FAULT == "refusal-clears-by-number") k.num >= me.key.get(s).num
      else k.num >= kept.num and k.e == kept.e
    all {
      MODE != "batch", active(me), me.role == "owner", me.dirty.contains(s), not(me.owe.contains(s)),
      if (ok) all {
        bkt' = {
          ...bkt, keys: bkt.keys.set(s, me.key.get(s)), krev: if (own) bkt.krev.set(s, nrev) else bkt.krev,
          gone: bkt.gone.exclude(Set(s)),
        },
        nodes' = nodes.set(r, {
          ...me, dirty: me.dirty.exclude(Set(s)), krev: if (own) me.krev.set(s, nrev) else me.krev,
          rowNum: me.rowNum.set(s, me.key.get(s).num),
        }),
      } else if (own and bkt.owner == r) all {
        bkt' = bkt,
        nodes' = nodes.set(r, {
          ...me, key: me.key.set(s, kept), krev: me.krev.set(s, bkt.krev.get(s)), rowNum: me.rowNum.set(s, k.num),
          dirty: if (current or adopt) me.dirty.exclude(Set(s)) else me.dirty,
          owe: if (FAULT == "running-owner-tells" and k.e == 0 and not(isNew(s, me.lst.get(s), me.sc.get(s)))
            and rowLost(me, s, placeStart, bkt.began)) me.owe.union(Set(s)) else me.owe,
        }),
      } else refusedOnOwner(r, me),
      env' = env, log' = log, mbox' = mbox, wire' = wire, keepRest,
      ghost' = if (ok and allowed("rowBack"))
        { ...ghost, rowsHeld: ghost.rowsHeld.set(s, ghost.rowsHeld.get(s).union(Set(me.key.get(s)))) } else ghost,
    }
  // A new owner's rule for each row, once, at its first write for the session, whatever causes it (a copy, a gap entry,
  // the row). It decides from the row, the place and `began` as the owner read them at its takeover (`owning`), never
  // from a later read of the bucket. A row that names no list entry follows `rowLost`: the session is owed the
  // missing-row gap (`row_lost`) first where the row was lost (`rowLost`) and its list is not new; fault
  // "zero-row-no-gap" never owes it. A row that names an entry E: where E is 71 hours old or more, a copy that the row
  // does not know may have ended, so the gap comes first; the test is E's age alone, and a change of log identity is
  // none; fault "older-row-no-age-check" leaves it out. Else nothing has ended that the row does not know, and the
  // owner reads the session's newest number in the mailbox and, where it is higher than its own, raises its number and
  // mark to it, so the row follows (rule B; also the rebuild of a missing row). `withB` false leaves out rule B.
  pure def leaveCmp(me: Rep, s: str): Rep =
    val rest = me.cmp.exclude(Set(s))
    {
      ...me, cmp: rest, readE: me.readE.set(s, 0), readPlace: if (rest == Set()) 0 else me.readPlace,
      readBegan: if (rest == Set()) (0, 0) else me.readBegan,
    }
  def ownerRule(me: Rep, s: str, withB: bool): Rep =
    val ev = me.readE.get(s)
    val lost =
      if (ev == 0) FAULT != "zero-row-no-gap" and not(isNew(s, me.lst.get(s), me.sc.get(s)))
        and rowLost(me, s, me.readPlace, me.readBegan)
      else FAULT != "older-row-no-age-check" and env.now >= utime(ev) / SUB + AGE71
    val n = natsLast(s)
    val c = readAt(n)
    if (not(me.cmp.contains(s))) me
    else if (lost) leaveCmp({ ...me, owe: me.owe.union(Set(s)) }, s)
    else if (withB and n > me.key.get(s).num and c != NOCOPY) leaveCmp({
      ...me, dirty: me.dirty.union(Set(s)), key: me.key.set(s, markAt(me.key.get(s), s, n)),
    }, s)
    else leaveCmp(me, s)
  def compared(me: Rep, s: str): Rep = ownerRule(me, s, FAULT != "no-tail-read")
  // The missing-row gap: where the session's row is gone, the owner first writes the session a gap entry on the
  // condition of the mailbox's newest copy, which the entry names as the copy before, before any copy and before the
  // row. A gap with no log number is no floor, and the copy below it supplies one (design line 630): so the owner first
  // raises its mark as rule B does (`markAt`; where no entry that names a log number stands, the mark stays). The entry
  // names no log identity, so the place does not move. The read of the newest number and the append are one step here:
  // a write between them would make the condition fail, and the owner would read again. Fault "row-lost-keeps-mark"
  // leaves the mark where it was.
  action missingRowGap(r: str, s: str): bool =
    val me = compared(nodes.get(r), s)
    val n = natsLast(s)
    val c = readAt(n)
    val k0 = me.key.get(s)
    val k = if (FAULT != "row-lost-keeps-mark" and n > k0.num and c != NOCOPY)
      markAt(k0, s, n) else k0
    val a = mbox.last + 1
    val g = { ...NOCOPY, at: a, sess: s, gen: ses.get(s).gen, prev: n, st: env.now, gapTo: 1 }
    all {
      active(me), me.role == "owner", me.owe.contains(s), me.pend.get(s).st == "idle",
      not(mbox.full), mbox.lead == mbox.last, not(indexLost(s)),
      mbox' = { ...mbox, last: a, copies: mbox.copies.union(Set(g)), lead: a },
      nodes' = nodes.set(r, {
        ...me, owe: me.owe.exclude(Set(s)), key: me.key.set(s, { ...k, num: a, e: me.lst.get(s).uid }),
        dirty: me.dirty.union(Set(s)), mseen: max2(me.mseen, a),
      }),
      env' = env, log' = log, bkt' = bkt, wire' = wire, ghost' = ghost, keepRest,
    }
  // A deposed leader answers "wrong last sequence" with no number to a write that the new leader stores. A row so
  // answered stands in the bucket under a new revision; the owner keeps it to be written, and its next write, on the
  // same revision, is refused and reads the row (`writeRow`). Only profile "tinyNoNum" has such answers, at most two in
  // a run. A place so answered is the model's stored place: the owner keeps no memory of a place write, and its next
  // one, on the same owner condition, holds.
  action rowLandsNoNumber(r: str, s: str): bool =
    val me = nodes.get(r)
    all {
      allowed("landNoNum"), MODE == "single-own", active(me), me.role == "owner", me.dirty.contains(s),
      bkt.krev.get(s) == me.krev.get(s),
      bkt' = { ...bkt, keys: bkt.keys.set(s, me.key.get(s)), krev: bkt.krev.set(s, bkt.krev.get(s) + 1), gone: bkt.gone.exclude(Set(s)) },
      env' = spend("landNoNum"),
      ghost' = if (allowed("rowBack"))
        { ...ghost, rowsHeld: ghost.rowsHeld.set(s, ghost.rowsHeld.get(s).union(Set(me.key.get(s)))) } else ghost,
      log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
    }
  // The slice's "right up to" m, on the owner condition: the last copy that the owner knows, and never above any of
  // three bounds. (a) Just below the lowest copy whose row is not stored yet: of the copies that the owner knows, those
  // above the session's row as it last wrote or read it. (b) For each write sent and not yet answered or settled, the
  // highest number that the owner knew when it sent it. (c) While its tail follower runs after a takeover, the number
  // up to which it has read. The owner never moves m back. Faults SW4, SW5 and SW6 each leave one bound out.
  def mPos(me: Rep): int =
    val a = if (FAULT == "m-before-row") NOEND else me.dirty.fold(NOEND, (acc, s) => mbox.copies.fold(acc, (x, c) =>
      if (c.sess == s and c.at > me.rowNum.get(s) and c.at <= me.key.get(s).num) min2(x, c.at - 1) else x))
    val b = if (FAULT == "m-past-unanswered") NOEND else SESSIONS.fold(NOEND, (acc, s) =>
      if (me.pend.get(s).st != "idle") min2(acc, me.pend.get(s).mfl) else acc)
    val c = if (FAULT == "m-past-tail-read" or followerDone(me)) NOEND else me.fpos
    min2(me.mseen, min2(a, min2(b, c)))
  action writeM(r: str): bool =
    val me = nodes.get(r)
    val pos = mPos(me)
    all {
      MODE != "batch", active(me), me.role == "owner", pos > bkt.m,
      if (bkt.rev != me.rev) all { refusedOnOwner(r, me), ghost' = ghost }
      else if (twoIds(pos)) signAtM
      else all { bkt' = { ...bkt, m: pos, hi: hiAfter(pos) }, nodes' = nodes, ghost' = ghost },
      env' = env, log' = log, mbox' = mbox, wire' = wire, keepRest,
    }
  // The slice's place, on the owner condition: the copy, then the session's row, then the place. A session whose row
  // is not stored yet keeps the place where it is. Fault SW1 moves the place as the batch did, past unstored rows;
  // fault SW3 writes it with no owner condition.
  def placePos(me: Rep): int = SESSIONS.fold(log.last + 1, (m, s) =>
    min2(m, if (me.dirty.contains(s) and FAULT != "place-before-row") placeStart + 1 else me.sc.get(s))) - 1
  action writePlace(r: str): bool =
    val me = nodes.get(r)
    val pos = placePos(me)
    all {
      MODE != "batch", active(me), me.role == "owner", pos != bkt.pseq or bkt.plog != log.id,
      if (bkt.rev == me.rev or FAULT == "place-no-owner") all {
        bkt' = { ...bkt, plog: log.id, pseq: pos, pw: placeWord(pos) }, nodes' = nodes,
        ghost' = { ...ghost, pwt: if (pos == log.last) env.now else -1 },
      }
      else all { refusedOnOwner(r, me), ghost' = ghost },
      env' = env, log' = log, mbox' = mbox, wire' = wire, keepRest,
    }
  // A session's end, in its smallest form: it deletes the session's row, a new revision of that key. The owner stores
  // the row all the same, since a successor may read the mailbox by its number; on its own key's revision
  // ("single-own") that write is refused once, reads the delete and writes on it. Module wayA has no successor and
  // nothing else that an end changes, and only scripted runs take this step.
  action sessionEnds(s: str): bool = all {
    bkt' = { ...bkt, keys: bkt.keys.set(s, ZERO), krev: bkt.krev.set(s, bkt.krev.get(s) + 1) },
    env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }

  // Point 11: after the wait from the closing's store time, the slice owner writes one empty message to the mailbox
  // stream; once NATS confirms it, P counts as private. A copy that a stream without quorum took is stored before it,
  // or never. A full stream refuses the empty message too, so P counts as private only once room returns. Fault W5
  // leaves the write out.
  action barrier(r: str): bool =
    val me = nodes.get(r)
    all {
      active(me), me.role == "owner", closed, not(priv.counted), env.now >= priv.closedAt + WAIT,
      FAULT == "no-barrier" or not(wire.exists(w => w.stage == "taken")),
      FAULT == "no-barrier" or not(mbox.full),
      mbox' = if (FAULT == "no-barrier") mbox else { ...mbox, last: mbox.last + 1, lead: mbox.last + 1 },
      priv' = { ...priv, counted: true },
      env' = env, log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
      backup' = backup, rd' = rd, ses' = ses,
    }

  // ---------------- The mailbox stream ----------------

  // A stream that has lost its quorum takes a write and stores it later, or never.
  action take(w: Write): bool = all {
    allowed("noquorum"), w.stage == "hub",
    wire' = wire.exclude(Set(w)).union(Set({ ...w, stage: "taken" })),
    env' = spend("noquorum"),
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, ghost' = ghost, keepRest,
  }
  action dropTaken(w: Write): bool = all {
    w.stage == "taken",
    wire' = wire.exclude(Set(w)),
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, ghost' = ghost, keepRest,
  }

  pure def retried(me: Rep, s: str, items: List[Item], cond: int, prev: int, gen: int, k: Key): Rep =
    { ...me, key: me.key.set(s, k),
      pend: me.pend.set(s, { ...me.pend.get(s), st: "retry", wid: 0, items: items, cond: cond, prev: prev, gen: gen, named: 0, since: -1 }) }
  // Fault N4' takes 0 as the condition where the refusal named a number.
  pure def condFrom(l: int): int = if (FAULT == "zero-on-named") 0 else l

  // Point 3: a refusal names the number `last`; the owner reads a copy by its number before it decides (`check`).
  // Fault 3 counts the refusal as done.
  def onRefusal(me: Rep, w: Write, last: int): Rep =
    val s = w.sess
    if (FAULT == "refusal-done") { ...me, sc: me.sc.set(s, itSeq(w.items[w.items.length() - 1]) + 1), pend: me.pend.set(s, IDLE) }
    else { ...me, pend: me.pend.set(s, { ...me.pend.get(s), st: "check", named: last, since: -1 }) }

  // At or above its own number the owner reads the copy that the refusal named; below it, it reads its own newest copy,
  // whose message it knows, at the leader. A copy that does not come is decided by its number: below the mailbox's
  // first sequence it ended by age; above the leader's last it is not there yet and is asked again, and after a minute
  // the store has lost confirmed writes; between the two it is damaged (20 tries, here one read: nothing in the model
  // brings a damaged copy back but a repair). Another session's copy, or a copy of another message, at the owner's
  // number means lost confirmed writes; the owner then appends nothing more for that session (`loss`). Each other row
  // ends in a retry: the copy is there already, a lag (its own number), or a copy that ended or is damaged (the
  // refusal's number, naming the copy before; an alert for damage below the writer's number). Fault G1 takes a "not
  // there" at or above the first copy at once for damage; fault N3 takes an empty mailbox for damage and waits.
  action check(r: str, s: str): bool =
    val me = nodes.get(r)
    val pd = me.pend.get(s)
    val last = pd.named
    val k0 = me.key.get(s)
    val own = k0.num
    val n = pd.items.length()
    val lastItem = pd.items[n - 1]
    val upper = last > own or (last == own and last > 0)
    val x = if (upper) last else own
    val c = readAt(x)
    val gone = c == NOCOPY and x < mbox.first
    val notYet = c == NOCOPY and not(gone) and x > mbox.lead and FAULT != "not-there-as-damage"
    val damaged = c == NOCOPY and not(gone) and not(notYet)
    val ownGap = c.gapTo > 0 and c.gapLog == 0
    val foreign = c != NOCOPY and (c.sess != s or (not(upper) and not(ownGap) and (cLog(c) != k0.mlog or cSeq(c) != k0.mseq)))
    val lost = foreign or (notYet and mbox.lead == mbox.last and pd.since >= 0 and env.now >= pd.since + MIN)
    val k = markAt(k0, s, last)
    val same = FAULT == "no-log-id" or cLog(c) == itLog(lastItem)
    val emptyAsDamage = FAULT == "empty-as-damage" and not(upper) and last == 0
    val nxt =
      if (lost) { ...me, pend: me.pend.set(s, { ...pd, st: "loss" }) }
      else if (notYet) { ...me, pend: me.pend.set(s, { ...pd, since: if (pd.since < 0) env.now else pd.since }) }
      else if (upper)
        if (gone or damaged) retried(me, s, pd.items, condFrom(last), last, pd.gen, { ...k0, num: last })
        else if (same and cSeq(c) >= itSeq(lastItem))
          { ...me, key: me.key.set(s, k), sc: me.sc.set(s, itSeq(lastItem) + 1), pend: me.pend.set(s, IDLE), dirty: me.dirty.union(Set(s)) }
        else if (n == 2 and same and cSeq(c) >= itSeq(pd.items[0])) retried(me, s, [lastItem], condFrom(last), last, pd.gen, k)
        else retried(me, s, pd.items, condFrom(last), last, pd.gen, k)
      else if (emptyAsDamage) retried(me, s, pd.items, pd.cond, pd.prev, pd.gen, k0)
      else if (gone or damaged) retried(me, s, pd.items, condFrom(last), own, pd.gen, k0)
      else retried(me, s, pd.items, own, own, pd.gen, k0)
    all {
      active(me), me.role == "owner", pd.st == "check", nxt != me,
      nodes' = nodes.set(r, nxt),
      ghost' =
        if (not(upper) and damaged and not(lost) and not(emptyAsDamage)) { ...ghost, alerts: ghost.alerts + 1 } else ghost,
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, wire' = wire, keepRest,
    }

  // A refusal with no number: a full stream refuses an append whose condition holds (`stream.go` checks the condition
  // before it stores), and the hub's build answers an error where the session's index cannot be loaded. The copy
  // waits in order, with the same condition, until room returns or the index is repaired; nothing is dropped. Fault F1
  // takes "full" as a refusal for good and passes the copy.
  def onNoNumber(me: Rep, w: Write, full: bool): Rep =
    val s = w.sess
    if (full and FAULT == "full-for-good") { ...me, sc: me.sc.set(s, itSeq(w.items[w.items.length() - 1]) + 1), pend: me.pend.set(s, IDLE) }
    else retried(me, s, w.items, w.cond, w.prev, w.gen, me.key.get(s))

  // The copies of one write, with consecutive numbers from base + 1: the first names `prev`, each later one "the one
  // directly before me" (fault N5: the copy before the batch).
  pure def copiesFrom(w: Write, items: List[Item], prev: int, base: int, now: int): Set[Copy] =
    items.indices().map(i => {
      at: base + 1 + i, sess: w.sess, gen: w.gen, logId: items[i].logId, seq: items[i].seq, uid: items[i].uid,
      prev: if (i == 0 or FAULT == "batch-names-before") prev else DIRECT, st: now,
      gapLog: items[i].gapLog, gapFrom: items[i].gapFrom, gapTo: items[i].gapTo, topic: items[i].topic,
    })
  // A copy of a message for s repeats one that s holds under the same log identity or a later one. A copy under a
  // later identity is none: after a restore of the log "some copies are stored twice, and the host's record hides the
  // second" (the parent, "What happens at a loss", row "The log").
  def repeated(s: str, it: Item): bool = copiesOf(s).exists(c => c.uid == it.uid and c.logId >= it.logId)
  // The ghost record of copies stored for session s under hash gen, in this order.
  def withCopies(g: Ghost, s: str, gen: int, items: List[Item]): Ghost =
    val its = items.select(it => it.gapTo == 0)
    val us = uids(items)
    val fs = g.firstSeen.get((s, mbox.id))
    val seeNot = not(ses.get(s).sees.contains("P"))
    {
      ...g,
      firstSeen: g.firstSeen.set((s, mbox.id), us.foldl(fs, (l, u) => if (has(l, u)) l else l.append(u))),
      repeats: g.repeats.union(its.indices().filter(i => repeated(s, its[i]) or us.indices().exists(j => j < i and us[j] == us[i]))
        .map(i => (s, mbox.id, us[i]))),
      lateStores: g.lateStores.union(us.indices().filter(i =>
        ses.get(s).gen == gen and g.topic.get(us[i]) == "A" and priv.counted and seeNot).map(i => (s, us[i]))),
    }
  // NATS pushes each stored copy once, live, to the session's live name `<sess>.<gen>`; a hub server holds the text
  // like any other (A2). A gap entry counts as no message and wakes nobody.
  def livePushes(w: Write, items: List[Item]): Set[Text] =
    items.indices().filter(i => items[i].gapTo == 0)
      .map(i => { sess: w.sess, uid: items[i].uid, sgen: w.gen, sentAt: env.now, src: "live", stage: "first" })
  pure def uids(items: List[Item]): List[int] = items.foldl([], (l, it) => if (it.gapTo > 0) l else l.append(it.uid))
  def batchInFlight: bool = wire.exists(x => x.stage == "rest")

  // The store answers a write: stored if the last copy on <sess>.* is the one it names, else refused with the number
  // NATS has. NATS pushes each stored copy once, live, to the connection that listens on its exact subject. A batch is
  // one entry: its copies take consecutive numbers. Its last copy carries the same condition as its first, so the
  // condition holds until the batch is stored. Fault N8 puts the condition on the first copy only: while the batch is
  // in flight, another write for the session is checked against the state after the batch's first copy, and lands after
  // the batch. The answer comes when the write is done, and can be lost. nats-server 2.15.4 can miss the condition
  // header when an earlier header value spells its name twice: `missed` is that path, which only a copy that carries
  // the sender's raw value (fault H1) can take. A leader that lags refuses a condition that does not match its own view
  // at once, naming its view; one that matches is applied after the leader's backlog, against the whole stream. `noNum`
  // (profile "tinyNoNum"): the write is stored, and its writer hears "refused, no number" from a deposed leader, so it
  // tries again with the same condition.
  action storeApply(w: Write, answered: bool, missed: bool, noNum: bool): bool =
    val s = w.sess
    val full = if (FAULT == "exact-subject") natsLastExact(s, w.gen) else natsLast(s)
    val view = leaderLast(s, w.gen)
    val idxErr = not(UPSTREAM) and indexLost(s)
    val early = mbox.lead < mbox.last and not(missed) and FAULT != "no-condition" and w.cond != view and not(idxErr)
    val last = if (early) view else full
    val ok = not(early) and not(idxErr) and (FAULT == "no-condition" or w.cond == full or missed)
    val stores = ok and not(mbox.full)
    val n = w.items.length()
    val base = mbox.last
    val interlope = batchInFlight and stores
    val split = stores and n > 1 and FAULT == "batch-condition-first-only"
    val stored = if (split) [w.items[0]] else w.items
    val news = copiesFrom(w, stored, w.prev, base, env.now)
    val completes = not(interlope) and not(split)
    val me = nodes.get(w.rep)
    val pd = me.pend.get(s)
    val hears = completes and answered and me.up and me.conn == w.conn and pd.st == "out" and pd.wid == w.wid
    val lastIt = w.items[n - 1]
    val rk = (w.rep, s)
    val g0 = if (stores and not(interlope)) withCopies(ghost, s, w.gen, stored) else ghost
    all {
      wire.contains(w), w.stage == "hub" or w.stage == "taken",
      not(batchInFlight) or (wire.exists(x => x.stage == "rest" and x.sess == s) and not(wire.exists(x => x.stage == "queued"))),
      answered or (completes and allowed("lost")),
      not(noNum) or (allowed("landNoNum") and stores and completes and answered),
      wire' =
        if (interlope) wire.exclude(Set(w)).union(Set({ ...w, stage: "queued" }))
        else if (split) wire.exclude(Set(w)).union(Set({ ...w, items: [lastIt], prev: base + 1, stage: "rest" }))
        else wire.exclude(Set(w)),
      mbox' =
        if (stores and not(interlope))
          { ...mbox, last: base + stored.length(), copies: mbox.copies.union(news), lead: base + stored.length() }
        else if (early) mbox
        else { ...mbox, lead: mbox.last },
      nodes' =
        if (not(hears)) nodes
        else if (stores and noNum) nodes.set(w.rep, onNoNumber(me, w, false))
        else if (stores) nodes.set(w.rep, {
          ...me,
          key: me.key.set(s, markKey(me.key.get(s), base + n, lastIt.gapTo > 0, itLog(lastIt), itSeq(lastIt))),
          sc: me.sc.set(s, itSeq(lastIt) + 1), pend: me.pend.set(s, IDLE), dirty: me.dirty.union(Set(s)),
          mseen: max2(me.mseen, base + n),
        })
        else if (ok or idxErr) nodes.set(w.rep, onNoNumber(me, w, ok))
        else nodes.set(w.rep, onRefusal(me, w, last)),
      // A refusal with no number is not counted: the session's mail waits until room returns or its index is repaired.
      ghost' = {
        ...g0,
        refused:
          if (not(hears) or (ok and not(stores)) or idxErr or noNum) ghost.refused
          else ghost.refused.set(rk, if (stores) 0 else ghost.refused.get(rk) + 1),
      },
      env' = if (noNum) spend("landNoNum") else if (answered) env else spend("lost"),
      log' = log, bkt' = bkt, backup' = backup, ses' = ses, priv' = priv,
      rd' = if (stores and not(interlope)) { ...rd, texts: rd.texts.union(livePushes(w, stored)) } else rd,
    }

  // Fault N8: the rest of the batch is stored, then the write that got in on the batch's first copy. The batch's
  // writer hears its answer; the other's answer is lost, and it resolves that.
  action storeRest(x: Write): bool =
    val s = x.sess
    val base = mbox.last
    val q = wire.filter(y => y.stage == "queued")
    val qw = q.fold(x, (a, y) => y)
    val mine = copiesFrom(x, x.items, DIRECT, base, env.now)
    val theirs = if (q == Set()) Set() else copiesFrom(qw, qw.items, qw.prev, base + 1, env.now)
    val me = nodes.get(x.rep)
    val pd = me.pend.get(s)
    val hears = me.up and me.conn == x.conn and pd.st == "out" and pd.wid == x.wid
    val it = x.items[0]
    val g1 = withCopies(ghost, s, x.gen, x.items)
    all {
      wire.contains(x), x.stage == "rest",
      wire' = wire.exclude(Set(x)).exclude(q),
      mbox' = { ...mbox, last: base + 1 + q.size(), copies: mbox.copies.union(mine).union(theirs), lead: base + 1 + q.size() },
      nodes' =
        if (not(hears)) nodes
        else nodes.set(x.rep, {
          ...me, key: me.key.set(s, { ...me.key.get(s), num: base + 1, mlog: it.logId, mseq: it.seq }), sc: me.sc.set(s, it.seq + 1),
          pend: me.pend.set(s, IDLE), dirty: me.dirty.union(Set(s)), mseen: max2(me.mseen, base + 1),
        }),
      ghost' = if (q == Set()) g1 else
        val fs = g1.firstSeen.get((s, mbox.id))
        val u = qw.items[0].uid
        { ...g1, repeats: if (has(fs, u)) g1.repeats.union(Set((s, mbox.id, u))) else g1.repeats,
          firstSeen: if (has(fs, u)) g1.firstSeen else g1.firstSeen.set((s, mbox.id), fs.append(u)) },
      env' = env, log' = log, bkt' = bkt, backup' = backup, ses' = ses, priv' = priv,
      rd' = { ...rd, texts: rd.texts.union(livePushes(x, x.items)).union(if (q == Set()) Set() else livePushes(qw, qw.items)) },
    }

  // ---------------- The read service ----------------

  def rdAlive: bool = rd.on and rd.up and env.now < rd.end + rd.late
  // Point 12: a new connection starts with no list in memory; `late` as for fan-out. A service refuses a connection
  // that has no end; fault W3 serves on it.
  action qConnectAt(noEnd: bool, late: int): bool = all {
    not(rd.paused), not(rdAlive), rd.on or allowed("qstart"),
    not(noEnd) or (allowed("noend") and FAULT == "endless-ok"),
    rd' = {
      ...rd, on: true, conn: rd.conn + 1, end: if (noEnd) NOEND else env.now + LIFE, late: late, up: true,
      lk: FAULT == "new-conn-keeps-list" and rd.lk,
    },
    env' = if (not(rd.on)) spend("qstart") else if (noEnd) spend("noend") else env,
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  action qConnect(noEnd: bool): bool = qConnectAt(noEnd, 0)
  action qRead(stale: bool): bool = all {
    not(rd.paused), rdAlive,
    rd' = { ...rd, lk: true, lpriv: listRead(stale), lat: env.now },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  action qPause: bool = all {
    allowed("pause"), not(rd.paused), rd.on,
    rd' = { ...rd, paused: true }, env' = spend("pause"),
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  action qResume: bool = all {
    rd.paused, rd' = { ...rd, paused: false },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  // A session asks for a copy; the replica judges it by its list and the asking token's rights.
  action qJudge(s: str, a: int): bool =
    val c = copyAt(a)
    val t = c.topic
    all {
      not(rd.paused), rdAlive, c != NOCOPY, c.gapTo == 0, c.sess == s, a >= mbox.first, not(mbox.damaged.contains(a)),
      t != "A" or fresh(rd.lk, rd.lat),
      visibleTo(t, ses.get(s).sees, rd.lpriv),
      rd' = { ...rd, answers: rd.answers.union(Set({ sess: s, uid: c.uid, conn: rd.conn, sgen: ses.get(s).gen })) },
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
      backup' = backup, ses' = ses, priv' = priv,
    }
  // Point 12: an answer goes out only on the connection on which it was judged, up to the closing connection's last
  // writes; a hub server then holds the text as it holds a copy. Fault W1 sends it on the next connection.
  action qSend(x: Answer): bool = all {
    not(rd.paused), rd.on, rd.up, env.now <= rd.end + rd.late + CLOSING,
    rd.answers.contains(x), x.conn == rd.conn or FAULT == "old-answer-new-conn",
    rd' = {
      ...rd, answers: rd.answers.exclude(Set(x)),
      texts: rd.texts.union(Set({ sess: x.sess, uid: x.uid, sgen: x.sgen, sentAt: env.now, src: "read", stage: "first" })),
    },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  // A live push moves on: from the stream's leader to the session's server, and from there into its queue.
  action qForward(x: Text): bool = all {
    rd.texts.contains(x), x.src == "live", x.stage != "queue",
    rd' = { ...rd, texts: rd.texts.exclude(Set(x)).union(Set({ ...x, stage: if (x.stage == "first") "server" else "queue", sentAt: env.now })) },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  // The text reaches the session's connection; it reaches only a connection of the same rights.
  action qDeliver(x: Text): bool =
    val delivered = ses.get(x.sess).gen == x.sgen
    val leak = delivered and ghost.topic.get(x.uid) == "A" and priv.counted and not(ses.get(x.sess).sees.contains("P"))
    all {
      rd.texts.contains(x), (x.src == "read" and x.stage == "first") or (x.src == "live" and x.stage == "queue"),
      rd' = { ...rd, texts: rd.texts.exclude(Set(x)) },
      ghost' = if (leak) { ...ghost, leaks: ghost.leaks.union(Set((x.sess, x.uid))) } else ghost,
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire,
      backup' = backup, ses' = ses, priv' = priv,
    }

  // ---------------- Steps ----------------

  action envStep: bool = any {
    nondet d = Set(1, 4, MIN, STALL, LIFE).oneOf() tick(d),
    nondet t = TOPICS.oneOf() publish(t),
    nondet s = SESSIONS.oneOf() any {
      nondet ts = TOPICS.powerset().oneOf() follow(s, ts),
      rewrite(s), rehash(s), damage(s), loseIndex(s), sessRead(s),
      nondet k = ghost.rowsHeld.get(s).union(Set(ZERO)).oneOf() rowBack(s, k),
    },
    loseP, close, expire, expireCopy, repair, takeBackup, mboxRestore, fill, room, leaderLag, catchUp, readable,
    // Profile "tinyQuiet" is the quiet log: the 72 hours pass only while the slice has read everything.
    ageLog, all {
      allowed("ageLog"), env.profile != "tinyQuiet" or (bkt.plog == log.id and bkt.pseq == log.last), tick(MAXAGE),
    },
    loseStart, bucketLoss,
    nondet k = (log.first - 1).to(log.last).oneOf() any { logRestore(k), unreadable(k), logCut(k) },
  }

  action replicaStep: bool = nondet r = REPLICAS.oneOf() any {
    pause(r), resume(r), readIds(r), takeover(r), followTail(r), writeKeys(r), writeM(r), writePlace(r), barrier(r),
    nondet s = SESSIONS.oneOf() writeRow(r, s),
    nondet s = SESSIONS.oneOf() rowLandsNoNumber(r, s),
    nondet late = Set(0, CLOCK).oneOf() reconnectAt(r, late),
    nondet stale = Set(false, true).oneOf() readList(r, stale),
    nondet s = SESSIONS.oneOf() any {
      nondet b = Set(false, true).oneOf() handle(r, s, b),
      resend(r, s), resolve(r, s), check(r, s), missingRowGap(r, s),
    },
  }

  action storeStep: bool = all {
    wire != Set(),
    nondet w = wire.oneOf()
    any {
      push(w), take(w), dropTaken(w), storeRest(w),
      nondet answered = Set(true, true, false).oneOf()
      nondet missed = Set(false, FAULT == "raw-header").oneOf()
      nondet noNum = Set(false, allowed("landNoNum")).oneOf()
      storeApply(w, answered, missed, noNum),
    },
  }

  action readerStep: bool = any {
    nondet e = Set(false, true).oneOf() nondet late = Set(0, CLOCK).oneOf() qConnectAt(e, late),
    nondet stale = Set(false, true).oneOf() qRead(stale),
    qPause, qResume,
    nondet s = SESSIONS.oneOf() nondet a = mbox.first.to(mbox.last).oneOf() qJudge(s, a),
    all { rd.answers != Set(), nondet x = rd.answers.oneOf() qSend(x) },
    all { rd.texts != Set(), nondet x = rd.texts.oneOf() any { qForward(x), qDeliver(x) } },
  }

  // ---------------- The read service's heartbeat ----------------

  // The whole list that the library sends again and the read service stores: it rests on none, counts from its own new
  // number, and carries `first_write` (`fwr`), so a session without a row is not new by it.
  def wbList(u: int, s: str, ts: Set[str], q: int): Entry =
    { ...listEntry(u, s, ts, ses.get(s).gen, ses.get(s).sees, q, 0), fwr: true }

  // At each heartbeat that asks for mail, the read service reads the session's list in the log at the leader. With
  // none, it notes the open gap in the session's record, stores the whole list that the library sends again (it rests
  // on none, and never calls the session new), and holds its answer; the gap reaches up to the number before that list,
  // and stays in the record, so each later answer names it. With a list there, the answer names the record's open gap,
  // if any. The service also compares the identity of fan-out's bucket that the record holds with the bucket's present
  // one: where they differ, it writes the open gap with a time and no number and the new identity in one write of the
  // record, and the answer names that gap too (fan-out's bucket is lost and comes back empty). Such a gap moves no row
  // and hides no stored copy. The record notes the bucket's identity before the session's first list is stored. Only
  // profiles with "heartbeat" have the step, and only for a session that has had a list. Faults: SV1 answers without a
  // gap; SV2's list sent again calls the session new, so the service notes and names no gap (in the model the same as
  // SV1); SV3 answers from memory, taking the list as standing; SV4 names the gap only in its answer; VB1 notes the new
  // identity of the bucket without the gap; VB2 notes the bucket's identity first after the session's first list
  // (`noteBid`).
  action heartbeat(s: str): bool =
    val q = log.last + 1
    val b = newestBefore(s, q)
    val u = env.uid + 1
    val noGap = FAULT == "answer-without-gap" or FAULT == "sent-again-new"
    val none = listAt(s, q) == NOLIST and FAULT != "answer-from-memory"
    val moved = rd.bidRec.get(s) != 0 and rd.bidRec.get(s) != bkt.bid
    val rd1 = {
      ...rd, bidRec: if (moved) rd.bidRec.set(s, bkt.bid) else rd.bidRec,
      tgap: if (moved and FAULT != "bid-without-gap") rd.tgap.set(s, env.now) else rd.tgap,
    }
    val ans = if (none and not(noGap)) q - 1 else rd.hbGap.get(s)
    val nd = ghost.noted.union(if (moved and FAULT != "bid-without-gap") Set((s, -1)) else Set())
      .union(if (none and not(noGap)) Set((s, q - 1)) else Set())
    all {
      budgetsOf(env.profile).get("heartbeat") > 0, b > 0, rd.hbAns.get(s) < 0,
      if (not(none)) all {
        rd' = { ...rd1, hbAns: rd.hbAns.set(s, ans) }, log' = log, env' = env,
      } else all {
        log' = { ...log, last: q, ents: log.ents.put(q, wbList(u, s, ent(b).topics, q)) },
        env' = { ...env, uid: u, stored: stamp },
        rd' = {
          ...rd1,
          hbGap: if (noGap or FAULT == "gap-only-in-answer") rd.hbGap else rd.hbGap.set(s, q - 1),
          hbAns: rd.hbAns.set(s, ans),
        },
      },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, backup' = backup, ses' = ses, priv' = priv,
      ghost' = {
        ...ghost, asked: if (ghost.unanswered.contains(s)) ghost.asked.union(Set(s)) else ghost.asked.exclude(Set(s)),
        noted: nd, pageMiss: if (missed(nd, s, ans, rd1.tgap.get(s))) ghost.pageMiss.union(Set(s)) else ghost.pageMiss,
      },
    }
  // Fault VB2: the record notes the bucket's identity only after the session's first list stands.
  action noteBid(s: str): bool = all {
    rd.bidRec.get(s) == 0, newestBefore(s, log.last + 1) > 0,
    rd' = { ...rd, bidRec: rd.bidRec.set(s, bkt.bid) },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, backup' = backup,
    ses' = ses, priv' = priv,
  }
  // An answer or a page lacks a gap that the service had noted for s when it decided it: a number gap below the noted
  // number, or no gap with a time where one was noted. An answer decided before a gap was noted may lack it (the design
  // sends an answer only to the connection that asked, and the gap stays in the record: RecordKeepsGap).
  pure def missed(n: Set[(str, int)], s: str, hb: int, t: int): bool =
    n.exists(g => g._1 == s and ((g._2 > 0 and hb < g._2) or (g._2 < 0 and t < 0)))
  // An answer decided before the loss and delivered after it does not end the exception of AtLeastOnce (`asked`).
  // The answer reaches the session.
  action hbAnswer(s: str): bool = all {
    rd.hbAns.get(s) >= 0,
    rd' = { ...rd, hbAns: rd.hbAns.set(s, -1) },
    ghost' = {
      ...ghost, unanswered: if (ghost.asked.contains(s)) ghost.unanswered.exclude(Set(s)) else ghost.unanswered,
      told: if (rd.hbAns.get(s) > 0) ghost.told.union(Set((s, log.id, rd.hbAns.get(s)))) else ghost.told,
      timeTold: if (rd.tgap.get(s) >= 0) ghost.timeTold.union(Set((s, log.id, rd.tgap.get(s)))) else ghost.timeTold,
    },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, backup' = backup, ses' = ses,
    priv' = priv,
  }
  // A sign-in: the service reads the session's list in the log and compares the identity of fan-out's bucket that the
  // record holds with the bucket's present one, each as at a heartbeat, and then hands out the session's first page at
  // once, the sign-in's answer: the record's open gaps before the copies. Faults SV1-SV4 and VB1 act here as at a
  // heartbeat; fault SV5 hands out the page before the comparison of the identity.
  action signIn(s: str): bool =
    val q = log.last + 1
    val b = newestBefore(s, q)
    val u = env.uid + 1
    val noGap = FAULT == "answer-without-gap" or FAULT == "sent-again-new"
    val none = listAt(s, q) == NOLIST and FAULT != "answer-from-memory"
    val moved = rd.bidRec.get(s) != 0 and rd.bidRec.get(s) != bkt.bid
    val noteT = moved and FAULT != "bid-without-gap"
    val tg = if (noteT) env.now else rd.tgap.get(s)
    val pt = if (FAULT == "page-before-bid") rd.tgap.get(s) else tg
    val hb = if (none and not(noGap)) q - 1 else rd.hbGap.get(s)
    val nd = ghost.noted.union(if (noteT) Set((s, -1)) else Set())
      .union(if (none and not(noGap)) Set((s, q - 1)) else Set())
    all {
      budgetsOf(env.profile).get("heartbeat") > 0, b > 0,
      log' = if (none) { ...log, last: q, ents: log.ents.put(q, wbList(u, s, ent(b).topics, q)) }
        else log,
      env' = if (none) { ...env, uid: u, stored: stamp } else env,
      rd' = {
        ...rd, bidRec: if (moved) rd.bidRec.set(s, bkt.bid) else rd.bidRec, tgap: rd.tgap.set(s, tg),
        hbGap: if (none and not(noGap or FAULT == "gap-only-in-answer")) rd.hbGap.set(s, q - 1) else rd.hbGap,
      },
      ghost' = {
        ...ghost, noted: nd, unanswered: ghost.unanswered.exclude(Set(s)),
        told: if (hb > 0) ghost.told.union(Set((s, log.id, hb))) else ghost.told,
        timeTold: if (pt >= 0) ghost.timeTold.union(Set((s, log.id, pt))) else ghost.timeTold,
        pageMiss: if (missed(nd, s, hb, pt)) ghost.pageMiss.union(Set(s)) else ghost.pageMiss,
      },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, backup' = backup, ses' = ses, priv' = priv,
    }
  // The service stops before its answer is out, or the answer is lost: what it held in memory is gone.
  action hbStop(s: str): bool = all {
    rd.hbAns.get(s) >= 0,
    rd' = { ...rd, hbAns: rd.hbAns.set(s, -1) },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, backup' = backup,
    ses' = ses, priv' = priv,
  }
  action serviceStep: bool = nondet s = SESSIONS.oneOf() any { heartbeat(s), hbAnswer(s), hbStop(s), noteBid(s), signIn(s) }

  action systemStep: bool = any { envStep, replicaStep, storeStep, readerStep, serviceStep }

  // ---------------- Properties ----------------

  // Each message that a session is to get, at or below the slice's place, has a copy in its mailbox under the current
  // mailbox identity (one that ended by age counts: P1's 72 hours ended), or a gap was told for that session from a
  // place at or before it, with no list of the session in between (T5's rule), or a gap entry of the session tells that
  // its number ended unread, or a gap that the read service named in an answer to that session reaches it: one with a
  // number up to it, or one with a time and no number, for a message that the log no longer holds. The one exception: a
  // session that lost its lists in a loss of the log's start, or had a list when fan-out's bucket came back empty
  // (`unanswered`), until the read service has answered it once since; before that it is only not told yet. The model
  // has no alarm for a slice that stands still; the observation `unansweredSeen` shows that runs reach that exception.
  def gapCovers(s: str, q: int): bool = ghost.gaps.exists(g => g._1 == s and g._2 == log.id and g._3 <= q
    and not(g._3.to(q - 1).exists(p => p >= log.first and p <= log.last and ent(p).kind == "list" and ent(p).sess == s)))
  def toldBefore(s: str, q: int, at: int): bool = copiesOf(s).exists(d =>
    d.gapTo > 0 and d.gapLog == log.id and d.gapFrom <= q and q <= d.gapTo and d.at < at)
  def serviceTold(s: str, q: int): bool = ghost.told.exists(g => g._1 == s and g._2 == log.id and q <= g._3)
  // A gap with a time and no number covers only a message that the log no longer holds, stored before that time:
  // what the log still holds is still owed.
  def timeTold(s: str, q: int): bool =
    q < log.first and ghost.timeTold.exists(g => g._1 == s and g._2 == log.id and utime(ent(q).uid) / SUB <= g._3)
  val AtLeastOnce: bool =
    bkt.plog != log.id or 1.to(bkt.pseq).forall(q =>
      q > log.last or ent(q).kind != "msg" or SESSIONS.forall(s =>
        toGet(s, ent(q).uid) implies (held(s, ent(q).uid) or gapCovers(s, q) or toldBefore(s, q, mbox.last + 1)
          or serviceTold(s, q) or timeTold(s, q) or ghost.unanswered.contains(s))))

  // Within one mailbox identity, the first copies of the messages that a session is to get rise in source order.
  val Order: bool = ghost.firstSeen.keys().forall(k =>
    val l = ghost.firstSeen.get(k).select(u => toGet(k._1, u))
    l.indices().forall(i => i == 0 or l[i - 1] < l[i]))

  // No gap entry tells a number that the log still holds.
  val NoGapForStoredMessage: bool = mbox.copies.forall(c => c.gapTo == 0 or c.gapLog != log.id or c.gapTo < log.first)

  // A gap entry that fan-out writes comes before any later copy of its session. A message that ended by age before the
  // slice's stored place passed it, and that a session was to get, is held by the session or told by one of its gap
  // entries before any copy of a later message. Left out: the messages that had so ended when fan-out's bucket came
  // back empty, or that so end while it holds no place, which fan-out no longer knows; the read service tells them
  // (ServiceGapFirst, AtLeastOnce). Left out too: a message of a session whose lists a loss of the log's start took,
  // where a gap of the read service reaches it. Fan-out does not know that session there, and the session "hears of a
  // gap at its next heartbeat or sign-in" (the parent, "A limit of this sign").
  val GapEntryFirst: bool = SESSIONS.forall(s => copiesOf(s).forall(c => c.gapTo > 0 or c.logId != log.id or
    ghost.unread.forall(a => a._1 != log.id or a._2 >= c.seq or not(toGet(s, ent(a._2).uid)) or ghost.lostUnread.contains(a)
      or (ghost.lost.contains(s) and serviceTold(s, a._2))
      or copiesOf(s).exists(d => d.uid == ent(a._2).uid and d.at < c.at) or toldBefore(s, a._2, c.at))))
  // A gap that the read service notes after a loss (of the log's start or of fan-out's bucket; the model loses no
  // session record) is told with the answer to the next heartbeat or sign-in, and from then on each answer and page
  // that the service decides names it before the copies.
  val ServiceGapFirst: bool = ghost.pageMiss == Set()
  // Once the service has noted a gap, the session's record keeps it until the session has been told of it (the model
  // never takes a gap out of the record).
  val RecordKeepsGap: bool = ghost.noted.forall(g => if (g._2 > 0)
    rd.hbGap.get(g._1) >= g._2 or ghost.told.exists(t => t._1 == g._1 and t._3 >= g._2)
    else rd.tgap.get(g._1) >= 0 or ghost.timeTold.exists(t => t._1 == g._1))

  // A gap entry tells a number that no earlier copy or entry of the session under that log identity has reached. So no
  // session is told twice, and none that was served past the number is told. A missing-row gap names no log number, so
  // this does not apply to it.
  val GapOnce: bool = SESSIONS.forall(s => copiesOf(s).forall(e => e.gapTo == 0 or e.gapLog == 0 or copiesOf(s).forall(c =>
    c.at >= e.at or cLog(c) != e.gapLog or cSeq(c) < e.gapTo)))

  // Each loss is told. A copy that ended unread is never read past with no notice: when the session's program reads on
  // past it, a gap entry comes next, or the next copy's "copy before" is not its place.
  val LossTold: bool = ghost.silent == Set()

  // No gap entry is sent while the slice's place shows the sign: the message at the place, below the log's first
  // number, is less than 71 hours old, or the place's last write that said that nothing was left to read is, with the
  // first number more than one above the place. Age removes nothing there, so the log lost it, and the sign stands
  // instead. (Where both are 71 hours old or older, a loss above the place is told as the gap: the design's table
  // cannot tell it from age there, and the property does not ask it to.)
  val GapNotForLoss: bool = ghost.young == Set()

  // Once P counts as private, no connection whose token does not see it receives its text: by the read service, or by
  // NATS's live push of a stored copy (judged when the hub server passes it on).
  val LiveSecrecy: bool = ghost.leaks == Set()
  // Point 11's claim for fan-out's path: no copy of P's message for a session that does not see P is stored after P
  // counts as private.
  val LateCopySecrecy: bool = ghost.lateStores == Set()

  // Point 4's claim: no two copies of one message for one session under one mailbox identity, but for a restore of the
  // log (`repeated`).
  val NoRepeat: bool = ghost.repeats == Set()

  // Whenever no takeover is under way, each session's number in envoy_fanout is at least its newest copy's, except for
  // the owner's batch in progress: a write of the session that it has not heard back from or not resolved yet, copies
  // whose keys it has not written yet, or a copy of a message that its place for the session has not passed yet, which
  // it meets again when it handles that message.
  def takeoverUnderWay: bool =
    bkt.owner == "" or (
      val o = nodes.get(bkt.owner)
      o.paused or not(alive(o)) or o.role != "owner" or not(o.idRead) or not(followerDone(o)))
  val NumberCurrent: bool =
    val o = nodes.get(if (bkt.owner == "") "r1" else bkt.owner)
    takeoverUnderWay or SESSIONS.forall(s =>
      val c = copyAt(newestAt(s))
      bkt.keys.get(s).num >= c.at or o.dirty.contains(s) or o.pend.get(s).st != "idle"
        or (cLog(c) == log.id and o.sc.get(s) <= cSeq(c)))

  // Point 3 and point 5's read back: each copy names the copy before it on <sess>.*, by its number, or as "the one
  // directly before me" for a later copy of a batch.
  val ChainIntact: bool = SESSIONS.forall(s =>
    val cs = copiesOf(s)
    cs.forall(b =>
      val before = cs.filter(a => a.at < b.at)
      before == Set() or b.prev == DIRECT or b.prev == maxOf(before.map(x => x.at))))

  // "NATS gives a batch numbers without a hole", so "the one directly before me" is the copy whose number is one less.
  val BatchWithoutHole: bool = mbox.copies.forall(b => b.prev != DIRECT or copyAt(b.at - 1).sess == b.sess)

  // The read service finds a session's copies from the newest one back, since each names the one before it: from the
  // session's newest copy that the mailbox holds, the walk by the copies before reaches every copy of the session that
  // the mailbox holds.
  def walkBack(s: str): Set[int] =
    val cs = copiesOf(s).filter(c => c.at >= mbox.first)
    cs.fold((maxOf(cs.map(c => c.at)), Set()), (acc, c0) =>
      val cur = acc._1
      val c = copyAt(cur)
      if (cur < mbox.first or cur <= 0 or c.sess != s) (0, acc._2)
      else (if (c.prev == DIRECT) cur - 1 else c.prev, acc._2.union(Set(cur))))._2
  val WalkBackComplete: bool =
    SESSIONS.forall(s => copiesOf(s).filter(c => c.at >= mbox.first).map(c => c.at).subseteq(walkBack(s)))

  // A bounded stand-in for "the session's mail goes on": no write of one session is refused more than four times in a row.
  val MailGoesOn: bool = ghost.refused.keys().forall(k => ghost.refused.get(k) <= MAX_REFUSED)

  // The sign that the log has lost its end: once the log has lost messages from its end with no server saying so, a
  // slice taken over after that does not let its place pass the highest log number that a copy of such a message names,
  // unless the sign stands. A place that had passed that number before the takeover is the case of the other sign
  // (another message, or none, at the slice's place), which the model leaves out.
  val LostEndSigned: bool =
    val h = maxOf(mbox.copies.filter(c => c.logId == log.id and ghost.cut.contains(c.uid)).map(c => c.seq))
    ghost.lookFrom < 0 or bkt.sign or bkt.plog != log.id or h <= ghost.lookFrom or bkt.pseq < h

  // No false sign: the sign stands only after the log lost a message under the identity it had when the sign was
  // raised (a removal by age is no loss).
  val SignOnlyAfterLoss: bool = not(bkt.sign) or ghost.cutLogs.contains(ghost.signLog)

  // Every property above, so that the TLA+ that Quint compiles keeps each one for TLC's configuration.
  val wayAChecks: bool = AtLeastOnce and Order and NoGapForStoredMessage and NoRepeat and NumberCurrent and ChainIntact
    and MailGoesOn and WalkBackComplete and LostEndSigned and SignOnlyAfterLoss and GapEntryFirst and ServiceGapFirst
    and RecordKeepsGap and GapOnce and GapNotForLoss and LossTold

  // ---------------- Observations: each shows that runs reach a case of the profile list ----------------

  // Two owners with a pause: a former owner's write is in flight while another holds the owner key.
  val twoOwnersSeen: bool = wire.exists(w => w.rep != bkt.owner and nodes.get(w.rep).role == "owner")
  // A change of rights between two copies: a session holds copies under two hashes.
  val rightsChangeSeen: bool = SESSIONS.exists(s => copiesOf(s).map(c => c.gen).size() >= 2)
  // A project turning private with a late copy in flight: a copy of topic A for s2, judged before the closing, is in
  // flight while P is closing.
  val lateCopySeen: bool = closed and wire.exists(w => w.sess == "s2" and w.items.indices().exists(i => ghost.topic.get(w.items[i].uid) == "A"))
  // A hub server that stood still: a copy stored after the connection it was sent on ended.
  val stallSeen: bool = closed and mbox.copies.exists(c => c.st >= priv.closedAt and c.st > nodes.get("r1").end and c.st > nodes.get("r2").end)
  // A copy that a stream without quorum took is waiting while P is closing.
  val takenSeen: bool = closed and wire.exists(w => w.stage == "taken")
  // A read service replica that judged a read of topic A before the closing is paused with it after P counts as private.
  val readPausedSeen: bool = priv.counted and rd.paused and rd.answers.exists(x => ghost.topic.get(x.uid) == "A" and x.sess == "s2")
  // A replica that starts during the change and serves.
  val startDuringChangeSeen: bool =
    closed and not(priv.counted) and rdAlive and rd.end - LIFE >= priv.closedAt and rd.answers != Set()
  // A leader that is behind: a list read after the closing that does not name P.
  val staleListSeen: bool =
    closed and ((rd.lk and rd.lat >= priv.closedAt and not(rd.lpriv)) or
      REPLICAS.exists(r => nodes.get(r).lk and nodes.get(r).lat >= priv.closedAt and not(nodes.get(r).lpriv)))
  // A restore of the log: a copy under the restored log's identity.
  val logRecopySeen: bool = log.id == 2 and mbox.copies.exists(c => c.logId == 2)
  // A restore of the mailbox stream: a copy stored under the new identity beyond the backup.
  val mboxRecopySeen: bool = mbox.id == 2 and mbox.last > backup.mbox.last and mbox.copies.exists(c => c.at > backup.mbox.last)
  // An unloadable last copy: a copy stored while its session's index cannot be loaded, or after a damaged last copy.
  val unloadableSeen: bool = mbox.copies.exists(c =>
    mbox.noIndex.exists(d => d._1 == c.sess and c.at > d._2) or mbox.damaged.exists(d => copyAt(d).sess == c.sess and d < c.at))
  // A session whose copies all ended by age gets its next one.
  val agedOutSeen: bool = mbox.copies.exists(c => c.prev > 0 and c.prev < mbox.first and c.at >= mbox.first and
    not(mbox.copies.exists(x => x.sess == c.sess and x.at > c.prev and x.at < c.at)))
  // A slice that is behind while a list is written again: the log has passed an older list of one session, and keeps
  // another session's older list beside its renewal above the slice's place.
  val behindListSeen: bool = log.first > 1 and bkt.plog == log.id and
    (bkt.pseq + 1).to(log.last).exists(q => ent(q).kind == "list" and listIn(log, ent(q).sess, q).kind == "list")
  // A batch: a copy that names the one directly before it.
  val batchSeen: bool = mbox.copies.exists(c => c.prev == DIRECT)
  // allMeet: a former owner's write is in flight while another holds the owner key, the restored mailbox stream is
  // full, all at once.
  val allMeetSeen: bool = twoOwnersSeen and mbox.full and mbox.id >= 2
  // A former owner's write is in flight while its session's newest copy lies in a block whose index cannot be loaded
  // (upstream NATS names a lower number for that session; the hub's build an error).
  val lostIndexLateWriteSeen: bool = wire.exists(w =>
    w.rep != bkt.owner and nodes.get(w.rep).role == "owner" and mbox.noIndex.exists(d => d._1 == w.sess)
      and natsLast(w.sess) < newestAt(w.sess))
  // A read by number at a leader that lags: an owner decides a refusal while the leader has not applied every copy.
  val lagReadSeen: bool = mbox.lead < mbox.last and REPLICAS.exists(r => SESSIONS.exists(s => nodes.get(r).pend.get(s).st == "check"))
  // T5's case: a takeover found a session with no list that counted at the slice's place, and gave it a gap.
  val listEndsSeen: bool = ghost.gaps != Set()
  // An owner stands at a message that it cannot read.
  val badEntrySeen: bool =
    REPLICAS.exists(r => nodes.get(r).role == "owner" and SESSIONS.exists(s => env.bad.contains(nodes.get(r).sc.get(s))))
  // LogCut's cases: a takeover after the log lost its end below a stored copy; the sign raised.
  val cutTakeoverSeen: bool =
    ghost.lookFrom >= 0 and mbox.copies.exists(c => c.logId == log.id and ghost.cut.contains(c.uid))
  val lostEndSignSeen: bool = bkt.sign
  // The age case: a takeover 72 hours on, after the log removed its first message (number 3) by its age.
  val agedTakeoverSeen: bool = ghost.takeoverAt >= MAXAGE and log.first > 3
  // The sign after a server that lost its files leads: no loss of the log's end.
  val startSignSeen: bool = bkt.sign and ghost.cut == Set()
  // The exception of AtLeastOnce: a session whose lists a loss of the log's start took, with no answer of the read
  // service since; and a gap that the read service named.
  val unansweredSeen: bool = ghost.unanswered != Set()
  val serviceGapSeen: bool = ghost.told != Set()
  val timeGapSeen: bool = ghost.timeTold != Set()
  // Profile "tinyRow": no copy of s1 stored after its row fell back (TLC breaking it shows the case reached).
  val noCopyAfterRowBack: bool = ghost.rowBackAt < 0 or copiesOf("s1").forall(c => c.at <= ghost.rowBackAt)
  // Profile "tinyNoNum": no write was stored and answered "refused, no number" (TLC breaking it shows the step fired).
  val noLandedNoNumber: bool = env.budget.get("landNoNum") == 2
}

// Every profile, for simulation; `--init` picks one profile alone.
module wayASim {
  import wayA.*
  action init = nondet p = PROFILES.oneOf() initProfile(p)
  action initTwoOwners = initProfile("twoOwners")
  action initRights = initProfile("rights")
  action initLateCopy = initProfile("lateCopy")
  action initNoQuorum = initProfile("noQuorum")
  action initReadPause = initProfile("readPause")
  action initReplicaStarts = initProfile("replicaStarts")
  action initStaleLeader = initProfile("staleLeader")
  action initLogRestore = initProfile("logRestore")
  action initMboxRestore = initProfile("mboxRestore")
  action initUnloadable = initProfile("unloadable")
  action initAgedOut = initProfile("agedOut")
  action initBehindList = initProfile("behindList")
  action initTakeoverClose = initProfile("takeoverClose")
  action initAllMeet = initProfile("allMeet")
  action initLeaderLag = initProfile("leaderLag")
  action initListEnds = initProfile("listEnds")
  action initBadEntry = initProfile("badEntry")
  action initLogCut = initProfile("logCut")
  action step = systemStep
}

// TLC's runs of one profile each, since TLC starts from `init`: the profiles with a takeover, a pause or a lost answer.
module wayATwoOwnersTlc {
  import wayA.*
  action init = initProfile("twoOwners")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayALogCutTlc {
  import wayA.*
  action init = initProfile("logCut")
  action step = systemStep
  val checks: bool = wayAChecks
}

// Profile "tiny" with writes that are stored and answered "refused, no number", at most twice.
module wayATinyNoNumTlc {
  import wayA.*
  action init = initProfile("tinyNoNum")
  action step = systemStep
  val checks: bool = wayAChecks and noLandedNoNumber
}

// Profile "tiny" with the fall-back of a row, at most twice.
module wayATinyRowTlc {
  import wayA.*
  action init = initProfile("tinyRow")
  action step = systemStep
  val checks: bool = wayAChecks and noCopyAfterRowBack
}

// From `initRowLoss`, a row that falls back to an earlier value of its own or is gone.
module wayARowLossTlc {
  import wayA.*
  action init = initRowLoss("rowLoss")
  action step = systemStep
  val checks: bool = wayAChecks
}

// The same, where the row can only be gone.
module wayARowLossZeroTlc {
  import wayA.*
  action init = initRowLoss("rowLossZero")
  action step = systemStep
  val checks: bool = wayAChecks
}

// The aged starts (profiles "rowAged" and "rowAgedZero").
module wayARowAgedTlc {
  import wayA.*
  action init = initRowLoss("rowAged")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayARowAgedZeroTlc {
  import wayA.*
  action init = initRowLoss("rowAgedZero")
  action step = systemStep
  val checks: bool = wayAChecks
}

// Rule A's aged start with one message to come (profile "rowAgedPub").
module wayARowAgedPubTlc {
  import wayA.*
  action init = initRowLoss("rowAgedPub")
  action step = systemStep
  val checks: bool = wayAChecks
}

// The smallest profile, which TLC can check to its end: run with one session.
module wayATinyTlc {
  import wayA.*
  action init = initProfile("tiny")
  action step = systemStep
  val checks: bool = wayAChecks
}

// The same with a loss of the log's start, a loss of fan-out's bucket, or the quiet log.
module wayATinyLossTlc {
  import wayA.*
  action init = initProfile("tinyLoss")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayATinyLostTlc {
  import wayA.*
  action init = initProfile("tinyLost")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayATinyQuietTlc {
  import wayA.*
  action init = initProfile("tinyQuiet")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayATakeoverCloseTlc {
  import wayA.*
  action init = initProfile("takeoverClose")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayALeaderLagTlc {
  import wayA.*
  action init = initProfile("leaderLag")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayABadEntryTlc {
  import wayA.*
  action init = initProfile("badEntry")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayALogRestoreTlc {
  import wayA.*
  action init = initProfile("logRestore")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayAAllMeetTlc {
  import wayA.*
  action init = initProfile("allMeet")
  action step = systemStep
  val checks: bool = wayAChecks
}
