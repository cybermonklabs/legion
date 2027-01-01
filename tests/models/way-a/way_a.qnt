








module waFault {
  pure val FAULT = "none"
}

module wayA {
  import waFault.*

  pure val REPLICAS = Set("r1", "r2")
  pure val SESSIONS = Set("s1", "s2")

  pure val TOPICS = Set("A", "B")



  pure val MIN = 12
  pure val LIFE = 120
  pure val MAXAGE = 51840
  pure val AGE71 = 51120
  pure val HOUR = 720



  pure val SUB = 16
  pure val LEADER = 4


  pure val STALL = 48
  pure val HANG = 31
  pure val CLOCK = 12
  pure val CLOSING = 5
  pure val HOLD = STALL + HANG
  pure val MARGIN = STALL + HANG + CLOCK + CLOSING
  pure val FRESH = 12




  pure val QUEUE = 32


  pure val STORE_WAIT = LIFE + MARGIN + LEADER
  pure val FULL_WAIT = STORE_WAIT + HOLD + HOLD + QUEUE



  pure val WAIT =
    if (FAULT == "no-wait") 0 else if (FAULT == "wait-without-margin") LIFE + LEADER
    else if (FAULT == "margin-short") STORE_WAIT - 1 else if (FAULT == "wait-1100") STORE_WAIT
    else if (FAULT == "live-short") FULL_WAIT - 1 else FULL_WAIT

  pure val FOLLOW = if (FAULT == "short-follow") 1 else LIFE + MARGIN
  pure val NOEND = 1000000
  pure val DIRECT = -2
  pure val MAX_REFUSED = 4








  pure val MODE = "single-own"




























  pure val LEAD_LOOK = "off"
  pure val KEPT_FORMS = Set("top-copy", "top-copy-once")
  pure val OLD_LEAD_FORMS = Set("old-lead", "each-copy", "own-copy", "gap-copy").union(KEPT_FORMS)




  pure val LOSS_ONLY_WITH_LEAD_CHANGE = false
  pure val OLDLEAD = 4
















  pure val PROGRESS = "by-start"
  pure val STORED: bool = not(Set("free", "young-start").contains(PROGRESS))
  pure val OWNPLACE: bool = Set("own-place", "served-start", "own-copy", "by-start").contains(PROGRESS)


  pure val BUDGET_KEYS = Set(
    "publish", "follow", "rewrite", "rights", "lose", "close", "pause", "takeover", "lost", "noquorum", "noend",
    "qstart", "logRestore", "backup", "mboxRestore", "damage", "noindex", "expire", "age", "full", "lag", "unreadable",
    "cut", "ageLog", "tick", "startLoss", "bucketLoss", "heartbeat", "rowBack", "landNoNum", "sread",
    "adopt", "giveAgain", "crash", "renewLogin", "refuse", "copyLoss", "renewal", "recordCut", "recordRestore", "move",
    "tailDraw", "rowLoss", "silent", "placeLoss", "signDraw", "bucketBack", "behind", "noCopy",
  )


  pure val RSSURE: str = "subagent_mail_before_list"
  pure val RSNOCOPY: str = "copy_missing"
  pure val RSREASONS: Set[str] = Set(RSSURE, "row_lost", "list_chain_broken", "chain_not_readable", "stood_still",
    "list_missing", "before_first_copy", RSNOCOPY)
  pure val PROFILES = Set(
    "twoOwners", "rights", "lateCopy", "noQuorum", "readPause", "replicaStarts", "staleLeader", "logRestore",
    "mboxRestore", "unloadable", "agedOut", "behindList", "takeoverClose", "allMeet", "leaderLag", "listEnds", "badEntry",
    "logCut",
  )
  pure val RSPROFILES = Set(
    "readMail", "readLog", "readAge", "readRights", "readAnswers", "readTwice", "readLogList", "readGap",
    "readRanges", "readClip", "readFull", "readRoom", "readJoins", "readDraw", "readBucket", "readTail",
    "readSide", "readChain", "repairLists",
  )


  pure val RSLISTPROFILES: Set[str] = Set("listChange", "listLoss", "listRestore", "listStay", "listHandover",
    "listRows", "listLate", "listSign", "listHandoverCut")


  pure val RSLISTSEARCHED: Set[str] = RSLISTPROFILES.exclude(Set("listHandoverCut"))

  pure val RSKEPT: Set[str] = RSPROFILES.union(RSLISTPROFILES).union(Set("valueCases", "listGone"))

  pure val READER_PROFILES: Set[str] = Set("readPause", "staleLeader").union(RSPROFILES).union(RSLISTPROFILES)















  type Entry = {
    uid: int, kind: str, topic: str, sess: str, topics: Set[str], gen: int, sees: Set[str], fw: int, ro: int,
    write: int, firstWrite: int, count: int, built: int, ended: bool, stay: int, since: int, ofSeq: int, ofWrite: int,
    before: int, fwr: bool,
  }
  type Lead = { id: int, since: int, lost: int -> Entry }



  type Log = { id: int, first: int, last: int, ents: int -> Entry, high: int, lead: Lead }











  type Copy = {
    at: int, sess: str, gen: int, logId: int, seq: int, uid: int, prev: int, st: int, gapLog: int, gapFrom: int,
    gapTo: int, topic: str, reason: str, forLog: int, forUid: int, alone: bool,
  }






  type Mbox = {
    id: int, first: int, last: int, copies: Set[Copy], damaged: Set[int], noIndex: Set[(str, int)], full: bool,
    lead: int, lost: Set[int],
  }




  type Key = { num: int, mlog: int, mseq: int, muid: int, e: int }

  type Row = { logId: int, seq: int, write: int }






















  type Bucket = {
    rev: int, owner: str, keys: str -> Key, krev: str -> int, m: int, plog: int, pseq: int, pw: int, sign: bool,
    hi: MRec, bid: int, pat: int, logAt: int, mid: int, lists: str -> Row, began: (int, int), gone: Set[str],
    entry: int, note: int, marks: str -> int, owes: str -> RSOwes, look: (int, int), stretch: Set[(int, int)],
  }



  type RSOwes = { since: int, after: int, by: int }




  type MRec = { logId: int, seq: int, t: int, at: int }
  type Backup = {
    taken: bool, mbox: Mbox, keys: str -> Key, m: int, plog: int, pseq: int, pw: int, hi: MRec, pat: int,
    logAt: int, mid: int, lists: str -> Row, entry: int, logKey: int, look: (int, int), stretch: Set[(int, int)],
  }

  type Item = {
    logId: int, seq: int, uid: int, gapLog: int, gapFrom: int, gapTo: int, topic: str, reason: str,
    forLog: int, forUid: int,
  }


  type Write = {
    wid: int, rep: str, conn: int, sess: str, gen: int, items: List[Item], cond: int, prev: int, sentAt: int,
    stage: str,
  }




  type Pend = {
    st: str, wid: int, items: List[Item], cond: int, prev: int, gen: int, cend: int, named: int, since: int, mfl: int,
  }
































  type Rep = {
    role: str, paused: bool, conn: int, end: int, late: int, up: bool, idRead: bool, rev: int, knownLog: int,
    knownMbox: int, lk: bool, lpriv: bool, lat: int,
    sc: str -> int, lst: str -> Entry, key: str -> Key, krev: str -> int, pend: str -> Pend, dirty: Set[str], mseen: int,
    fpos: int, funtil: int, rowNum: str -> int, gto: str -> int,
    mine: str -> Row, mineKey: str -> Key, refusedRows: Set[str], placed: int, read: int -> int, looked: bool,
    goodLead: int, lookLead: int, start: (int, int), got: Set[(int, int)], named: Set[(int, int)],
    inHand: str -> Entry, youngStart: bool, took: int, storedStart: (int, int), stretch: Set[(int, int)],
    kept: Set[(int, int, int)], tailFrom: int, namedLead: int,
    placeless: bool,
    cmp: Set[str], owe: Set[str], readE: str -> int, readPlace: int, readBegan: (int, int),
  }



  type Text = { sess: str, uid: int, sgen: int, sentAt: int, stage: str }



  type RSPlace = { seq: int, logId: int, logSeq: int }
  type RSHandled = { logId: int, logSeq: int, messageId: int }
  type RSRange = { lo: int, hi: int }
  type RSGapAck = { session: str, gapId: int }



  type RSGap = {
    gapId: int, kind: str, session: str, mailboxId: int, lastLost: int, since: int, openStart: bool, noted: int,
    order: int,
  }

  type RSListId = { logId: int, seq: int, write: int }
  type RSGivenAck = { givenAt: int, session: str, seq: int }
  type RSGiven = { mailboxId: int, givenAt: int, since: int, next: int, to: int, requestId: int }








  type RSReading = {
    stage: str, replica: str, program: str, requestId: int, sess: str, mailboxId: int, after: int,
    list: Set[int], missed: Set[int], sweeps: int, put: Set[int], held: int, bad: Set[int],
    asked: Set[int], none: Set[int], page: Set[int], losses: Set[(int, int)], until: int,
  }

  type RSListed = { seq: int, entry: Entry }



  type RSWriting = {
    why: str, logId: int, entry: Entry, after: int, above: int, noted: bool, since: int, takenUp: int,
  }


  type RSWhole = { on: bool, above: int, every: bool, since: int }



  type RSListCopy = {
    rev: int, recordsId: int, logId: int, newest: RSListed, before: RSListed, writing: RSWriting, lastCount: int,
    whole: RSWhole,
  }


  type RSListAsk = {
    start: bool, whole: bool, ends: bool, base: RSListId, add: Set[str], remove: Set[str], lastWrite: int,
  }


  type RSHost = {
    base: RSListId, topics: Set[str], stay: int, agent: Set[str], wholeStay: int,
  }





  type RSRecord = {
    rev: int, recordsId: int, mailboxId: int, logId: int, fanoutId: int, context: int,
    place: RSPlace, othersPlace: RSPlace, handled: RSHandled,
    gaps: Set[RSGap], notedLost: List[RSRange],
    givenAgain: RSGiven, lastGivenId: int, replaced: Set[str], unfinished: Set[str], maybeUpTo: int,
  }







  type RSProgram = {
    session: str, connection: int, context: int, sees: Set[str], up: bool, firstPage: bool,
    waits: str -> int, mailboxId: int, logId: int, places: str -> RSPlace, gaps: Set[RSGapAck], given: Set[RSGivenAck],
    full: Set[RSGapAck], saved: Set[int], passed: RSListId, said: int -> int, host: RSHost, lastWrite: int,
  }


  type RSLogin = {
    connection: int, since: int, end: int, late: int, knownEnd: bool, own: bool, shared: bool,
  }


  type RSReplica = {
    up: bool, paused: bool, connection: int, since: int, end: int, late: int, knownEnd: bool, own: bool, shared: bool,
    leaving: RSLogin, privateKnown: bool, privateAt: int, privateClosed: bool, synced: bool,
  }
  type RSRequest = {
    requestId: int, session: str, context: int, connection: int, sees: Set[str],
    mailboxId: int, logId: int, after: str -> int, reach: int,
    places: str -> RSPlace, handled: RSHandled, gaps: Set[RSGapAck], givenAgain: Set[RSGivenAck], ask: RSListAsk,
  }
  type RSCopy = {
    session: str, seq: int, before: int, logId: int, logSeq: int, messageId: int,
    topic: str, kind: str, handledElsewhere: str, givenAt: int,
  }




  type RSAnswer = {
    requestId: int, status: str, mailboxId: int, logId: int, context: int,
    copies: List[RSCopy], through: str -> RSPlace, places: str -> RSPlace,
    gaps: Set[RSGap], givenAgain: List[RSCopy], hostHandled: RSHandled,
    more: bool, retryAfterMs: int, gapsFull: bool, list: RSListed, stay: int, lastWrite: int,
  }


  type RSCall = {
    stage: str, request: RSRequest, publication: int, replicaConnection: int, mailboxId: int, logId: int,
    snapshots: str -> RSRecord, proposals: str -> RSRecord, todo: Set[str], answer: RSAnswer,
  }

  type RSOutbound = {
    replica: str, program: str, verb: str, publication: int, replicaConnection: int, programConnection: int,
    answer: RSAnswer, stage: str, sentAt: int,
  }

  type RSPublication = { publication: int, program: str, verb: str, request: RSRequest }


  type RSMaker = { replica: str, connection: int, own: bool }



  type RSBeat = {
    session: str, maker: RSMaker, awaited: bool, word: str, mail: bool, logId: int, gaps: bool, gapsFull: bool,
    list: RSListId,
  }

  type RSRound = { takers: Set[RSMaker], awaited: bool }








  type RSListJob = {
    stage: str, session: str, connection: int, renews: bool, copy: RSListCopy, next: RSListCopy, record: RSRecord,
    cause: (str, int), owns: int, change: bool, landed: RSListed, refused: bool, dropped: bool, noted: bool,
    baseNoted: bool, wholeNoted: bool, gaps: Set[RSGap], status: str, list: RSListed,
    was: { owns: int, change: bool, dropped: bool }, recordRev: int, seenLog: int, seenRecords: int, seenMbox: int,
    full: bool,
    mark: (str, int),
  }


  type RSListSend = {
    replica: str, key: str, connection: int, entry: Entry, after: int, stage: str, seq: int, sentAt: int,
  }

  type RSVersion = { records: str -> RSRecord, copies: str -> RSListCopy }







  type RSRecovery = { before: int, through: int, at: int, ready: bool, drawn: bool, draws: int, keptAt: int }


  type RSOldPlace = { on: bool, place: Bucket }

  type RSSlice = { plog: int, pseq: int, logAt: int }









  type ReadServiceState = {
    records: str -> RSRecord, programs: str -> RSProgram, replicas: str -> RSReplica,
    calls: (str, str, str) -> RSCall, pending: Set[RSPublication], outbox: Set[RSOutbound],
    rounds: str -> RSRound, beats: Set[RSBeat], lists: (str, str) -> RSListJob, texts: Set[Text],
    mailboxRecovery: RSRecovery, logRecovery: RSRecovery, copies: str -> RSListCopy, sends: Set[RSListSend],
    stays: str -> int, presence: str -> int, recordsId: int, recordsSeen: int, versions: List[RSVersion],
    oldPlace: RSOldPlace,
    other: RSSlice, cutTo: int, limit: (int, int, int), keyBack: int, streamFrom: int, silent: Set[int],
    reading: RSReading,
    nextRequestId: int, nextPublication: int, nextGapId: int,
    last: { replica: str, program: str, verb: str, request: RSRequest, answer: RSAnswer },
  }




  type RSTold = { gap: RSGap, causes: Set[(str, int)], numbers: Set[int], upTo: int, through: int }
  type RSFound = { causes: Set[(str, int)], numbers: Set[int] }

  type RSHeard = { program: str, list: RSListId, gaps: Set[int] }





























  type RSJudge = {
    backward: bool, wrongContext: bool, earlyOwn: bool, stranded: bool, expiredUntold: bool, lossUntold: bool,
    leaked: bool, givenMoved: bool, lostGap: bool, losses: Set[(str, str, int)], confirmed: Set[RSTold],
    wrongStart: bool, wrongThrough: bool, entryUntold: bool, doubled: bool,
    kept: Set[(str, int, int, int)], taken: Set[(str, int)],
    reusedId: bool, rangeLost: bool, refusedWrite: bool, wrongClip: bool, readerBack: bool,
    covered: Set[(str, int, int)], toldAgain: Set[(str, int, int)], handovers: Set[(str, str, int, int)],
    usedIds: Set[int],
    hostMiss: bool,
    told: Set[(str, RSTold)], wrongCause: bool, wrongFull: bool, wrongCut: bool, wrongEnd: bool, tells: int -> RSTold,
    wrongPair: bool,
    wrongGiven: bool,
    wrongAt: bool, oldestLost: Set[(str, int, int, int)], drawn: Set[(str, (str, int))], toldTwice: bool,
    heard: List[RSHeard], placeAtLoss: int,
    beatTells: (str, RSMaker) -> (int, int),
    answered: Set[(str, int, int)], vanished: Set[(str, int, int, int)], lostMail: Set[(int, int)],
    untoldBase: bool, wholeLost: bool, savedAlone: bool, stopped: Set[(str, (str, int))],
    lateStart: bool, wrongNext: bool,
    rowsGone: Set[(str, int, int, int)], rowsKept: Set[int], claimed: Set[(str, str, int)], uncaused: bool,
    readOut: Set[(str, int)], skipped: bool, hasty: bool,
    wholeSent: Set[(int, int)], undone: bool,
    signed: Set[(int, int, int, int, int, int)], listFirst: bool, signedIdle: bool,
    recut: int, baseLost: Set[(str, str)], dealt: int, lookUntold: bool,
    keyOwes: Set[(int, int, int)], needless: bool, readOwes: Set[(str, int, int, int, int)],
    renamed: Set[(int, int)], oldRead: Set[(int, int, int)], oldSign: Set[int], oldInPass: bool, marked: bool,
    placeOwes: Set[(str, int, int, int, int)], copyOwes: Set[(str, int, int, int, int)],
    agedOver: Set[(str, int, int)], wrote: Set[(int, int)], lostAbove: Set[(int, int)],
  }

  type Tok = { gen: int, sees: Set[str], place: int }
  type Priv = { closedAt: int, counted: bool }




































  type Ghost = {
    due: int -> Set[str], topic: int -> str, firstSeen: (str, int) -> List[int], repeats: Set[(str, int, int)],
    leaks: Set[(str, int)], lateStores: Set[(str, int)], refused: (str, str) -> int, alerts: int, takeoverAt: int,
    gaps: Set[(str, int, int)], cut: Set[int], lookFrom: int, cutLogs: Set[int], signLog: int,
    unread: Set[(int, int)], young: Set[(str, int)], pwt: int, lost: Set[str], unanswered: Set[str],
    told: Set[(str, int, int)], asked: Set[(str, RSMaker)], timeTold: Set[(str, int, int)], noted: Set[(str, int)],
    atBucketLoss: Set[int], looked: Set[(str, int, int)], beganNew: bool, noGapDue: Set[int],
    pageMiss: Set[str], lostUnread: Set[(int, int)], rowsHeld: str -> Set[Key], rowBackAt: int,
    placeShown: bool, signPlace: int, readAgain: Set[int], cutNums: Set[(int, int, int)],
    silent: Set[(str, int)], taken: Set[(str, str)], runGaps: Set[(str, str)], namedUnsigned: bool,
  }




  type Env = {
    profile: str, budget: str -> int, now: int, wid: int, uid: int, bad: Set[int], noCopy: Set[int],
    stored: int -> int,
  }

  var env: Env
  var log: Log
  var mbox: Mbox
  var bkt: Bucket
  var backup: Backup
  var nodes: str -> Rep
  var rs: ReadServiceState
  var rsg: RSJudge
  var wire: Set[Write]
  var ses: str -> Tok
  var priv: Priv

  var ghost: Ghost

  pure def maxOf(s: Set[int]): int = s.fold(0, (a, b) => if (b > a) b else a)
  pure def min2(a: int, b: int): int = if (a < b) a else b
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def has(l: List[int], u: int): bool = l.indices().exists(i => l[i] == u)
  pure val NOLIST: Entry = {
    uid: 0, kind: "none", topic: "", sess: "", topics: Set(), gen: 0, sees: Set(), fw: 0, ro: 0,
    write: 0, firstWrite: 0, count: 0, built: 0, ended: false, stay: 0, since: 0, ofSeq: 0, ofWrite: 0,
    before: 0, fwr: false,
  }
  pure def msgEntry(u: int, t: str): Entry = { ...NOLIST, uid: u, kind: "msg", topic: t }
  pure def listEntry(u: int, s: str, ts: Set[str], g: int, sv: Set[str], fw: int, ro: int): Entry =
    {
      ...NOLIST, uid: u, kind: "list", sess: s, topics: ts, gen: g, sees: sv, fw: fw, ro: ro,
      write: u, firstWrite: u, count: 1,
    }

  pure def follows(e: Entry): Set[str] = if (e.topic == "") e.topics else Set()

  pure def restsOnOther(e: Entry): bool = e.ro != 0 or e.ended or e.topic != ""
  pure val ZERO: Key = { num: 0, mlog: 0, mseq: 0, muid: 0, e: 0 }
  pure val NOROW: Row = { logId: 0, seq: 0, write: 0 }
  pure val NOMARKS: str -> int = SESSIONS.mapBy(s => -1)
  pure val NOOWES: RSOwes = { since: -1, after: 0, by: 0 }
  pure val NONEOWED: str -> RSOwes = SESSIONS.mapBy(s => NOOWES)
  pure val NOLIMIT: (int, int, int) = (0, 0, 0)
  pure val IDLE: Pend = {
    st: "idle", wid: 0, items: [], cond: 0, prev: 0, gen: 0, cend: 0, named: 0, since: -1, mfl: NOEND,
  }
  pure val NOCOPY: Copy = {
    at: 0, sess: "", gen: 0, logId: 0, seq: 0, uid: 0, prev: 0, st: 0, gapLog: 0, gapFrom: 0, gapTo: 0, topic: "",
    reason: "", forLog: 0, forUid: 0, alone: false,
  }
  pure val NOREC: MRec = { logId: 0, seq: 0, t: 0, at: -1 }

  pure def rsOpenItem(it: Item): bool = it.gapTo > 0 and it.gapLog == 0 and it.reason == "stood_still"


  pure def cLog(c: Copy): int = if (c.gapTo > 0) c.gapLog else c.logId
  pure def cSeq(c: Copy): int = if (c.gapTo > 0) c.gapTo else c.seq
  pure def itLog(it: Item): int = if (it.gapTo > 0) it.gapLog else it.logId
  pure def itSeq(it: Item): int = if (it.gapTo > 0) it.gapTo else it.seq

  pure def cUid(c: Copy): int = if (c.gapTo > 0) 0 else c.uid
  pure def itUid(it: Item): int = if (it.gapTo > 0) 0 else it.uid

  pure def rsForLog(c: Copy): int = if (c.reason == RSNOCOPY) c.forLog else cLog(c)

  pure def rsSameMessage(c: Copy, e: Copy): bool =
    if (c.gapTo == 0) c.uid == e.forUid else c.reason == RSNOCOPY and c.forUid == e.forUid



  pure def markKey(k: Key, num: int, gap: bool, mlog: int, mseq: int, muid: int): Key =
    if (gap and (FAULT == "gap-not-in-row" or mlog == 0)) { ...k, num: num }
    else { ...k, num: num, mlog: mlog, mseq: mseq, muid: muid }



  pure def rsKeepsTime(k: Key, forUid: int): Key =
    if (forUid == 0) k
    else if (FAULT == "gap-time-beside-higher-number") { ...k, muid: forUid }
    else if (FAULT == "gap-clears-row-time") { ...k, muid: 0 }
    else k
  pure def pick(cs: Set[Copy]): Copy = cs.fold(NOCOPY, (a, c) => c)

  pure def visibleTo(topic: str, sv: Set[str], privP: bool): bool = topic != "A" or not(privP) or sv.contains("P")

  pure def listIn(l: Log, s: str, p: int): Entry =
    if (p <= l.first) NOLIST
    else range(l.first, p).foldl(NOLIST, (acc, q) =>
      if (q <= l.last and l.ents.get(q).kind == "list" and l.ents.get(q).sess == s) l.ents.get(q) else acc)



  pure def budgetsSmall(p: str): str -> int =







    if (p == "tiny")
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



    else if (p == "rowLoss" or p == "rowLossZero")
      Map("publish" -> 1, "takeover" -> 1, "ageLog" -> 4, "tick" -> 1, "rowBack" -> 1, "age" -> 3, "sread" -> 3)


    else if (p == "rowRenew")
      Map("publish" -> 1, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 4, "tick" -> 1, "rowBack" -> 1, "age" -> 3,
        "sread" -> 3)


    else if (p == "rowAged" or p == "rowAgedZero")
      Map("takeover" -> 1, "ageLog" -> 1, "age" -> 1, "tick" -> 1, "sread" -> 2)

    else if (p == "rowAgedPub")
      Map("takeover" -> 1, "publish" -> 1, "ageLog" -> 1, "tick" -> 1, "sread" -> 2)

    else if (p == "rowBegan" or p == "rowRestored") Map("takeover" -> 1, "publish" -> 1, "sread" -> 2)
    else if (p == "rowBeganLost") Map("takeover" -> 1, "sread" -> 3)
    else if (p == "rowRestoredNew") Map("takeover" -> 1, "publish" -> 1, "sread" -> 3)


    else if (p == "rowFirstLost")
      Map("publish" -> 3, "takeover" -> 1, "bucketLoss" -> 1, "ageLog" -> 1, "tick" -> 1, "age" -> 2, "sread" -> 1)
    else Map()
  pure def budgetsLists(p: str): str -> int =



    if (p == "listChange") Map("publish" -> 1, "follow" -> 3, "renewal" -> 1, "crash" -> 1, "heartbeat" -> 1)
    else if (p == "listLoss")
      Map("publish" -> 4, "follow" -> 4, "renewal" -> 1, "crash" -> 1, "cut" -> 1, "recordCut" -> 1)

    else if (p == "listSign") Map("publish" -> 3, "renewal" -> 1, "cut" -> 1, "signDraw" -> 1)
    else if (p == "listRestore")
      Map("publish" -> 2, "follow" -> 4, "crash" -> 1, "cut" -> 1, "recordCut" -> 1, "logRestore" -> 1,
        "recordRestore" -> 1)

    else if (p == "listRows")
      Map("publish" -> 2, "follow" -> 1, "renewal" -> 2, "rowLoss" -> 1, "placeLoss" -> 1, "takeover" -> 1)
    else if (p == "listStay") Map("publish" -> 1, "follow" -> 3, "move" -> 1)
    else if (p == "listLate") Map("publish" -> 1, "follow" -> 7, "adopt" -> 1)
    else if (p == "listHandover")
      Map("publish" -> 2, "renewal" -> 1, "adopt" -> 1, "crash" -> 1, "logRestore" -> 1)
    else if (p == "listHandoverCut") Map("publish" -> 2, "renewal" -> 1, "adopt" -> 1, "cut" -> 1)
    else budgetsSmall(p)
  pure def budgetsRead(p: str): str -> int =


    if (p == "readMail")
      Map("publish" -> 3, "backup" -> 1, "mboxRestore" -> 1, "adopt" -> 1, "crash" -> 1, "giveAgain" -> 1, "pause" -> 1)
    else if (p == "readLog") Map("publish" -> 3, "logRestore" -> 1, "adopt" -> 1, "crash" -> 1)
    else if (p == "readAge") Map("publish" -> 2, "rewrite" -> 2, "expire" -> 4, "age" -> 2, "adopt" -> 1)
    else if (p == "readRights")
      Map("publish" -> 3, "rights" -> 1, "close" -> 1, "pause" -> 1, "renewLogin" -> 1, "follow" -> 1)
    else if (p == "readAnswers")
      Map("publish" -> 2, "heartbeat" -> 1, "crash" -> 1, "renewLogin" -> 1, "refuse" -> 1, "noend" -> 1,
        "bucketLoss" -> 1, "startLoss" -> 1, "takeover" -> 1, "follow" -> 2)

    else if (p == "readTwice") Map("publish" -> 2, "backup" -> 1, "mboxRestore" -> 2, "logRestore" -> 2)

    else if (p == "readLogList") Map("publish" -> 2, "logRestore" -> 1, "heartbeat" -> 1, "crash" -> 1)

    else if (p == "readGap") Map("publish" -> 2, "rewrite" -> 2, "ageLog" -> 4, "age" -> 2)

    else if (p == "readRanges") Map("publish" -> 8, "copyLoss" -> 1, "ageLog" -> 8, "age" -> 6, "rewrite" -> 2)

    else if (p == "readClip") Map("publish" -> 3, "backup" -> 1, "mboxRestore" -> 1, "adopt" -> 1)

    else if (p == "readFull")
      Map("publish" -> 3, "logRestore" -> 3, "backup" -> 1, "mboxRestore" -> 2, "adopt" -> 1, "copyLoss" -> 1,
        "giveAgain" -> 2)

    else if (p == "readRoom") Map("publish" -> 1, "logRestore" -> 3, "backup" -> 1, "mboxRestore" -> 2)

    else if (p == "readJoins") Map("heartbeat" -> 1, "bucketLoss" -> 1, "startLoss" -> 2)

    else if (p == "readDraw")
      Map("publish" -> 1, "rewrite" -> 2, "ageLog" -> 3, "age" -> 1, "backup" -> 1, "mboxRestore" -> 1,
        "logRestore" -> 1, "bucketLoss" -> 1)

    else if (p == "readBucket")
      Map("publish" -> 1, "follow" -> 1, "ageLog" -> 1, "bucketLoss" -> 1, "heartbeat" -> 1)

    else if (p == "readSide") Map("publish" -> 6, "copyLoss" -> 3, "damage" -> 1, "heartbeat" -> 1)

    else if (p == "readChain") Map("publish" -> 3, "adopt" -> 2, "giveAgain" -> 1, "copyLoss" -> 1, "silent" -> 1)

    else if (p == "readTail")
      Map("publish" -> 2, "cut" -> 1, "rewrite" -> 2, "ageLog" -> 2, "tailDraw" -> 1, "heartbeat" -> 1)
    else if (p == "repairLists") Map("follow" -> 2, "logRestore" -> 1, "backup" -> 1, "mboxRestore" -> 1, "adopt" -> 1)
    else budgetsLists(p)
  pure def budgetsShared(p: str): str -> int =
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

    else if (p == "allMeet")
      Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1, "full" -> 1, "backup" -> 1, "mboxRestore" -> 1)

    else if (p == "leaderLag") Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1, "lag" -> 2)


    else if (p == "listEnds") Map("publish" -> 3, "rewrite" -> 1, "expire" -> 3, "pause" -> 1, "takeover" -> 1)

    else if (p == "badEntry") Map("publish" -> 3, "unreadable" -> 1, "pause" -> 1, "takeover" -> 1)


    else if (p == "logCut")
      Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1, "cut" -> 1, "ageLog" -> 3, "startLoss" -> 1,
        "rewrite" -> 2)



    else if (p == "singleCases")
      Map("publish" -> 4, "pause" -> 2, "takeover" -> 2, "lost" -> 1, "logRestore" -> 1)
    else if (p == "cutCases")
      Map("publish" -> 4, "pause" -> 2, "takeover" -> 2, "lost" -> 1, "cut" -> 1, "ageLog" -> 3, "logRestore" -> 1,
        "rewrite" -> 2)



    else if (p == "cutTwice")
      Map("publish" -> 4, "rewrite" -> 2, "pause" -> 3, "takeover" -> 3, "cut" -> 2, "ageLog" -> 1, "noindex" -> 1,
        "copyLoss" -> 2, "placeLoss" -> 1, "behind" -> 1, "full" -> 1, "noCopy" -> 1)


    else if (p == "agedPass")
      Map("publish" -> 4, "rewrite" -> 4, "pause" -> 3, "takeover" -> 3, "cut" -> 2, "ageLog" -> 4, "behind" -> 1,
        "lost" -> 1, "full" -> 1)


    else if (p == "valueCases")
      Map("publish" -> 6, "rewrite" -> 3, "pause" -> 3, "takeover" -> 4, "cut" -> 2, "ageLog" -> 3,
        "lost" -> 1, "logRestore" -> 2, "backup" -> 1, "bucketBack" -> 1, "heartbeat" -> 2, "copyLoss" -> 1,
        "startLoss" -> 1)

    else if (p == "listGone")
      Map("publish" -> 3, "rewrite" -> 2, "logRestore" -> 1, "ageLog" -> 3, "takeover" -> 2, "pause" -> 1,
        "heartbeat" -> 2)


    else if (p == "restoredCases")
      Map("publish" -> 6, "rewrite" -> 3, "pause" -> 3, "takeover" -> 3, "cut" -> 2, "ageLog" -> 3, "noindex" -> 1,
        "copyLoss" -> 2, "logRestore" -> 1, "startLoss" -> 1, "noCopy" -> 1)


    else if (p == "restoredBehind")
      Map("publish" -> 6, "rewrite" -> 3, "pause" -> 3, "takeover" -> 3, "cut" -> 2, "ageLog" -> 3, "behind" -> 1,
        "logRestore" -> 1)

    else if (p == "oldLog")
      Map("publish" -> 5, "rewrite" -> 2, "logRestore" -> 1, "pause" -> 1, "takeover" -> 1)

    else if (p == "closeCases") Map("publish" -> 4, "pause" -> 2, "takeover" -> 2, "close" -> 1)
    else if (p == "gapCases")
      Map("publish" -> 4, "rewrite" -> 2, "pause" -> 2, "takeover" -> 2, "lost" -> 1, "ageLog" -> 4, "startLoss" -> 1)
    else budgetsRead(p)
  pure def budgetsOf(p: str): str -> int =
    val m = budgetsShared(p)
    BUDGET_KEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)



  def allowed(k: str): bool = env.budget.get(k) > 0
  def spend(k: str): Env = { ...env, budget: env.budget.set(k, env.budget.get(k) - 1) }
  def ent(p: int): Entry = log.ents.get(p)
  def listAt(s: str, p: int): Entry = listIn(log, s, p)

  def newestBefore(s: str, p: int): int =
    1.to(p - 1).fold(0, (a, q) => if (q > a and q <= log.last and ent(q).kind == "list" and ent(q).sess == s) q else a)


  def followsAt(s: str, p: int): Entry =
    if (listAt(s, p) != NOLIST or not(ghost.lost.contains(s)) or newestBefore(s, p) == 0) listAt(s, p)
    else ent(newestBefore(s, p))

  def listNum(s: str, p: int): int =
    if (p <= log.first) 0
    else range(log.first, p).foldl(0, (acc, q) => if (q <= log.last and ent(q).kind == "list" and ent(q).sess == s) q else acc)


  def rowsAt(pos: int): str -> Row = SESSIONS.mapBy(s =>
    val n = listNum(s, pos + 1)
    val row = bkt.lists.get(s)
    val higher = row.logId != log.id or n > row.seq or FAULT == "row-goes-back"
    if (n > 0 and higher and (bkt.plog != log.id or n > bkt.pseq)) { logId: log.id, seq: n, write: ent(n).write }
    else bkt.lists.get(s))
  def closed: bool = priv.closedAt >= 0
  def copiesOf(s: str): Set[Copy] = mbox.copies.filter(c => c.sess == s)
  def copyAt(a: int): Copy = pick(mbox.copies.filter(c => c.at == a))




  def hidden(c: Copy): bool = mbox.noIndex.exists(d => d._1 == c.sess and c.at <= d._2) or mbox.lost.contains(c.at)
  pure val UPSTREAM = FAULT == "upstream-zero" or FAULT == "noindex-readable"
  def indexLost(s: str): bool =
    val cs = copiesOf(s).filter(c => c.at >= mbox.first)
    cs != Set() and hidden(copyAt(maxOf(cs.map(c => c.at))))
  def natsLast(s: str): int = maxOf(copiesOf(s).filter(c => c.at >= mbox.first and not(hidden(c))).map(c => c.at))

  def natsLastExact(s: str, g: int): int =
    maxOf(copiesOf(s).filter(c => c.at >= mbox.first and c.gen == g and not(hidden(c))).map(c => c.at))

  def leaderLast(s: str, g: int): int =
    maxOf(copiesOf(s).filter(c => c.at >= mbox.first and c.at <= mbox.lead and not(hidden(c))
      and (FAULT != "exact-subject" or c.gen == g)).map(c => c.at))



  def readAt(x: int): Copy =
    val c = copyAt(x)
    if (x < mbox.first or x > mbox.lead or mbox.lost.contains(x) or mbox.damaged.contains(x)
      or (hidden(c) and FAULT != "noindex-readable")) NOCOPY
    else c
  def newestAt(s: str): int = maxOf(copiesOf(s).map(c => c.at))

  def alive(me: Rep): bool = me.up and env.now < me.end + me.late

  def canSend(me: Rep): bool = me.up and env.now <= me.end + me.late + CLOSING

  def active(me: Rep): bool = not(me.paused) and alive(me) and me.idRead and not(bkt.sign)
  def fresh(lk: bool, lat: int): bool = lk and (FAULT == "stale-list-ok" or env.now - lat <= FRESH)



  def listRead(stale: bool): bool =
    closed and not(stale and (env.now < priv.closedAt + LEADER or (FAULT == "stale-inclusive" and env.now == priv.closedAt + LEADER)))
  def toGet(s: str, u: int): bool =
    ghost.due.get(u).contains(s) and visibleTo(ghost.topic.get(u), ses.get(s).sees, closed)
  def held(s: str, u: int): bool = copiesOf(s).exists(c => c.uid == u)






  action initWith(p: str, readerOn: bool): bool =
    val ents =
      if (Set("tiny", "tinyRow", "tinyNoNum", "tinyLoss", "tinyLost", "rowFirstLost").contains(p))
        Map(1 -> listEntry(1, "s1", Set("A", "B"), 1, Set("P"), 1, 0))
      else if (p == "tinyQuiet") Map()
      else Map(
        1 -> listEntry(1, "s1", Set("A", "B"), 1, Set("P"), 1, 0),
        2 -> listEntry(2, "s2", Set("A", "B"), 1, Set(), 2, 0),
      )
    val all3 = if (SESSIONS.contains("s3") and ents.keys().size() == 2)
      ents.put(3, listEntry(3, "s3", Set("A", "B"), 1, Set(), 3, 0)) else ents
    val unstarted = FAULT == "list-before-place"
    val plog0 = if (unstarted) 0 else 1
    val pw0 = if (unstarted) -1 else 0
    val pat0 = if (RSKEPT.contains(p)) pw0 else -1
    val m0 = {
      id: 1, first: 1, last: 0, copies: Set(), damaged: Set(), noIndex: Set(), full: false, lead: 0, lost: Set(),
    }
    val rep0: Rep = {
      role: "standby", paused: false, conn: 1, end: LIFE, late: 0, up: true, idRead: true, rev: 1, knownLog: 1,
      knownMbox: 1, lk: true, lpriv: false, lat: 0,
      sc: SESSIONS.mapBy(s => 1), lst: SESSIONS.mapBy(s => NOLIST), key: SESSIONS.mapBy(s => ZERO), krev: SESSIONS.mapBy(s => 0),
      pend: SESSIONS.mapBy(s => IDLE), dirty: Set(), mseen: 0, fpos: 0, funtil: -1, rowNum: SESSIONS.mapBy(s => 0),
      gto: SESSIONS.mapBy(s => 0), mine: SESSIONS.mapBy(s => NOROW),
      mineKey: SESSIONS.mapBy(s => ZERO), refusedRows: Set(), placed: 0, read: Map(), looked: false,
      goodLead: 0, lookLead: 0, start: (0, 0), got: Set(), named: Set(), inHand: SESSIONS.mapBy(s => NOLIST),
      youngStart: false, took: 0, storedStart: (0, 0), stretch: Set(), kept: Set(), tailFrom: 0, namedLead: 0,
      placeless: false,
      cmp: Set(), owe: Set(), readE: SESSIONS.mapBy(s => 0), readPlace: 0, readBegan: (0, 0),
    }
    all {
      env' = {
        profile: p, budget: budgetsOf(p), now: 0, wid: 0, uid: max2(2, all3.keys().size()), bad: Set(),
        noCopy: Set(),
        stored: if (timesKept(p)) all3.keys().mapBy(q => q - 1) else Map(),
      },
      log' = { id: 1, first: 1, last: all3.keys().size(), ents: all3, high: all3.keys().size(),
        lead: { id: 1, since: 0 - MIN, lost: Map() } },
      mbox' = m0,
      bkt' = {
        rev: 1, owner: if (unstarted) "" else "r1", keys: SESSIONS.mapBy(s => ZERO), krev: SESSIONS.mapBy(s => 0), m: 0,
        plog: plog0, pseq: 0, pw: pw0, sign: false, hi: NOREC, bid: 1, pat: pat0,
        logAt: -1, mid: if (RSKEPT.contains(p)) 1 else 0, lists: SESSIONS.mapBy(s => NOROW),
        began: (plog0, 0), gone: Set(), entry: 0, note: -1, marks: NOMARKS, owes: NONEOWED, look: (0, 0),
        stretch: Set(),
      },
      backup' = {
        taken: false, mbox: m0, keys: SESSIONS.mapBy(s => ZERO), m: 0, plog: plog0, pseq: 0, pw: pw0, hi: NOREC,
        pat: pat0, logAt: -1, mid: if (RSKEPT.contains(p)) 1 else 0, lists: SESSIONS.mapBy(s => NOROW),
        entry: 0, logKey: 1, look: (0, 0), stretch: Set(),
      },
      nodes' = Map("r1" -> (if (unstarted) rep0 else { ...rep0, role: "owner" }), "r2" -> rep0),
      rs' = rsStart0(readerOn, all3), rsg' = RSJUDGE0,
      wire' = Set(),
      ses' = SESSIONS.mapBy(s => { gen: 1, sees: if (s == "s1") Set("P") else Set(), place: 0 }),
      priv' = { closedAt: -1, counted: false },
      ghost' = {
        due: Map(), topic: Map(), firstSeen: SESSIONS.map(s => (s, 1)).mapBy(k => []), repeats: Set(), leaks: Set(),
        lateStores: Set(), gaps: Set(), cut: Set(), lookFrom: -1, cutLogs: Set(), signLog: 0, unread: Set(), young: Set(),
        pwt: pw0, lost: Set(), unanswered: Set(), told: Set(), asked: Set(), timeTold: Set(), noted: Set(), pageMiss: Set(),
        atBucketLoss: Set(), looked: Set(), beganNew: false, noGapDue: Set(),
        lostUnread: Set(), rowsHeld: SESSIONS.mapBy(s => Set()), rowBackAt: -1,
        placeShown: false, signPlace: -1, readAgain: Set(), cutNums: Set(), silent: Set(), taken: Set(), runGaps: Set(),
        namedUnsigned: false,
        refused: tuples(REPLICAS, SESSIONS).mapBy(k => 0), alerts: 0, takeoverAt: -1,
      },
    }

  action initProfile(p: str): bool = initWith(p, READER_PROFILES.contains(p))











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
    val k1 = { num: 1, mlog: 1, mseq: 2, muid: 2, e: 1 }
    val k2 = { num: 2, mlog: 1, mseq: 3, muid: 3, e: 1 }
    val k3 = { num: 3, mlog: 1, mseq: 4, muid: 4, e: 1 }
    val kr = if (renew) k3 else k2
    val row = if (p == "rowAged" or pub) k1 else if (p == "rowAgedZero") ZERO else kr
    val n = if (renew) 3 else 2
    val m1 = {
      id: 1, first: 1, last: if (pub) 3 else n, copies: if (renew or pub) Set(c1, c2, c3) else Set(c1, c2),
      damaged: Set(), noIndex: Set(), full: false, lead: if (pub) 3 else n, lost: Set(),
    }
    val rep: Rep = {
      role: "standby", paused: false, conn: 1, end: MAXAGE + LIFE, late: 0, up: true, idRead: true, rev: 1, knownLog: 1,
      knownMbox: 1, lk: true, lpriv: false, lat: MAXAGE,
      sc: SESSIONS.mapBy(s => if (renew) 5 else 4), lst: SESSIONS.mapBy(s => if (s == "s1") lst1 else NOLIST),
      key: SESSIONS.mapBy(s => if (s == "s1") kr else ZERO), krev: SESSIONS.mapBy(s => if (s == "s1") n else 0),
      pend: SESSIONS.mapBy(s => IDLE), dirty: Set(), mseen: n, fpos: n, funtil: -1,
      rowNum: SESSIONS.mapBy(s => if (s == "s1") n else 0), gto: SESSIONS.mapBy(s => 0), cmp: Set(), owe: Set(),
      readE: SESSIONS.mapBy(s => 0), readPlace: 0, readBegan: (0, 0),
      mine: SESSIONS.mapBy(s => NOROW), mineKey: SESSIONS.mapBy(s => ZERO), refusedRows: Set(), placed: n + 1,
      read: Map(), looked: false, goodLead: 0, lookLead: 0, start: (0, 0), got: Set(), named: Set(),
      inHand: SESSIONS.mapBy(s => NOLIST), youngStart: false, took: 0, storedStart: (0, 0), stretch: Set(),
      kept: Set(), tailFrom: 0,
      namedLead: 0,
      placeless: false,
    }
    val r1 = if (pub) {
      ...rep, role: "owner", sc: SESSIONS.mapBy(s => 5), key: SESSIONS.mapBy(s => if (s == "s1") k3 else ZERO),
      dirty: Set("s1"), mseen: 3, fpos: 3,
    } else { ...rep, role: "owner" }
    all {
      env' = {
        profile: p, budget: budgetsOf(p), now: if (renew) HOUR else MAXAGE, wid: 0, uid: 5, bad: Set(),
        noCopy: Set(),
        stored: Map(1 -> 0, 2 -> 1, 3 -> 2, 4 -> 3, 5 -> 4),
      },
      log' = { id: 1, first: if (aged) 4 else if (pub) 5 else 1, last: 5, ents: ents, high: 5,
        lead: { id: 1, since: 0 - MIN, lost: Map() } },
      mbox' = { ...m1, first: if (aged) 3 else if (pub) 4 else 1 },
      bkt' = {
        rev: 1, owner: "r1", keys: SESSIONS.mapBy(s => if (s == "s1") row else ZERO),
        krev: SESSIONS.mapBy(s => if (s == "s1") (if (aged or pub) 3 else n) else 0), m: n, plog: 1, pseq: n + 1, pw: -1,
        sign: false, hi: { logId: 1, seq: n + 1, t: n, at: -1 }, bid: 1,
        gone: if (p == "rowAgedZero") Set("s1") else Set(), began: (1, 0), entry: 0, note: -1,
        marks: NOMARKS, owes: NONEOWED,
        look: (0, 0), stretch: Set(),
        pat: -1, logAt: -1, mid: 0, lists: SESSIONS.mapBy(s => NOROW),
      },
      backup' = {
        taken: false, mbox: m1, keys: SESSIONS.mapBy(s => ZERO), m: 0, plog: 1, pseq: 0, pw: -1, hi: NOREC,
        entry: 0, logKey: 1, look: (0, 0), stretch: Set(),
        pat: -1, logAt: -1, mid: 0, lists: SESSIONS.mapBy(s => NOROW),
      },
      nodes' = Map("r1" -> r1, "r2" -> rep),
      rs' = rsStart0(false, Map(5 -> ents.get(5))), rsg' = RSJUDGE0,
      wire' = Set(),
      ses' = Map("s1" -> { gen: 1, sees: Set("P"), place: if (p == "rowAged" or pub) 1 else 0 },
        "s2" -> { gen: 1, sees: Set(), place: 0 }),
      priv' = { closedAt: -1, counted: false },
      ghost' = {
        atBucketLoss: Set(), looked: Set(), beganNew: false, noGapDue: Set(),
        placeShown: false, signPlace: -1, readAgain: Set(), cutNums: Set(),
        due: Map(2 -> Set("s1"), 3 -> Set("s1"), 4 -> Set("s1")), topic: Map(2 -> "A", 3 -> "B", 4 -> "A"),
        firstSeen: SESSIONS.map(s => (s, 1)).mapBy(k => if (k._1 == "s1") (if (renew or pub) [2, 3, 4] else [2, 3]) else []),
        repeats: Set(), leaks: Set(),
        lateStores: Set(), gaps: Set(), cut: Set(), lookFrom: -1, cutLogs: Set(), signLog: 0, young: Set(),
        unread: if (pub) Set((1, 4)) else Set(),
        pwt: -1, lost: Set(), unanswered: Set(), told: Set(), asked: Set(), timeTold: Set(), noted: Set(), pageMiss: Set(),
        lostUnread: Set(), rowsHeld: SESSIONS.mapBy(s => if (s == "s1") (if (renew) Set(k1, k2, k3) else Set(k1, k2)) else Set()),
        rowBackAt: if (aged or pub) 2 else -1,
        silent: Set(), refused: tuples(REPLICAS, SESSIONS).mapBy(k => 0), alerts: 0, takeoverAt: -1,
        taken: Set(), runGaps: Set(), namedUnsigned: false,
      },
    }
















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
    val newest = if (began) 4 else if (lost) 5 else 1
    val k4 = { num: 1, mlog: 1, mseq: 3, muid: 3, e: 4 }
    val k1 = { num: 1, mlog: 1, mseq: 2, muid: 2, e: 1 }
    val m1 = {
      id: 1, first: if (empty) 1 else 2, last: if (empty) 2 else 1, copies: if (empty) Set(c1, c2) else Set(c1),
      damaged: Set(), noIndex: Set(), full: false, lead: if (empty) 2 else 1, lost: Set(),
    }
    val rep: Rep = {
      role: "standby", paused: false, conn: 1, end: LIFE, late: 0, up: true, idRead: true, rev: if (empty) 2 else 1,
      knownLog: if (newLog) 2 else 1, knownMbox: 1, lk: true, lpriv: false, lat: 0,
      sc: SESSIONS.mapBy(s => 1), lst: SESSIONS.mapBy(s => NOLIST), key: SESSIONS.mapBy(s => ZERO),
      krev: SESSIONS.mapBy(s => 0), pend: SESSIONS.mapBy(s => IDLE), dirty: Set(), mseen: 0, fpos: 0, funtil: -1,
      rowNum: SESSIONS.mapBy(s => 0), gto: SESSIONS.mapBy(s => 0), cmp: Set(), owe: Set(),
      readE: SESSIONS.mapBy(s => 0), readPlace: 0, readBegan: (0, 0),
      mine: SESSIONS.mapBy(s => NOROW), mineKey: SESSIONS.mapBy(s => ZERO), refusedRows: Set(),
      placed: if (began) 4 else if (empty) 0 else 3,
      read: Map(), looked: false, goodLead: 0, lookLead: 0, start: (0, 0), got: Set(), named: Set(),
      inHand: SESSIONS.mapBy(s => NOLIST), youngStart: false, took: 0, storedStart: (0, 0), stretch: Set(),
      kept: Set(), tailFrom: 0,
      namedLead: 0,
      placeless: false,
    }
    val r1 = if (began) {
      ...rep, role: "owner", sc: SESSIONS.mapBy(s => 5), lst: SESSIONS.mapBy(s => if (s == "s1") ents.get(4) else NOLIST),
      key: SESSIONS.mapBy(s => if (s == "s1") k4 else ZERO), krev: SESSIONS.mapBy(s => if (s == "s1") 1 else 0),
      rowNum: SESSIONS.mapBy(s => if (s == "s1") 1 else 0), mseen: 1, fpos: 1,
    } else if (empty) rep else {
      ...rep, role: "owner", up: false, knownLog: 1, sc: SESSIONS.mapBy(s => 4),
      lst: SESSIONS.mapBy(s => if (s == "s1") l1 else NOLIST),
      key: SESSIONS.mapBy(s => if (s == "s1") k1 else ZERO), krev: SESSIONS.mapBy(s => if (s == "s1") 1 else 0),
      rowNum: SESSIONS.mapBy(s => if (s == "s1") 1 else 0), mseen: 1, fpos: 1,
    }
    all {
      env' = {
        profile: p, budget: budgetsOf(p), now: 0, wid: 0, uid: if (lost) 5 else if (began or fresh) 4 else 3, bad: Set(),
        noCopy: Set(),
        stored: Map(),
      },
      log' = {
        id: if (newLog) 2 else 1, first: if (began or lost) 4 else 1, last: ents.keys().size(), ents: ents,
        high: if (newLog) 0 else ents.keys().size(), lead: { id: 1, since: 0 - MIN, lost: Map() },
      },
      mbox' = m1,
      bkt' = {
        rev: if (empty) 2 else 1, owner: if (empty) "" else "r1", keys: SESSIONS.mapBy(s => ZERO),
        krev: SESSIONS.mapBy(s => if (s == "s1") 2 else 0), m: if (empty) 0 else 1, plog: if (empty) 0 else 1,
        pseq: if (began) 4 else if (empty) 0 else 3, pw: -1, sign: false,
        hi: if (empty) NOREC else { logId: 1, seq: c1.seq, t: c1.seq, at: -1 }, bid: if (empty) 2 else 1,
        pat: -1, logAt: -1, mid: 0, lists: SESSIONS.mapBy(s => NOROW),
        gone: if (empty) Set() else Set("s1"), began: if (began) (1, 2) else if (empty) (0, 0) else (1, 0), entry: 0,
        note: -1, marks: NOMARKS, owes: NONEOWED, look: (0, 0),
        stretch: Set(),
      },
      backup' = {
        taken: false, mbox: m1, keys: SESSIONS.mapBy(s => ZERO), m: 0, plog: 1, pseq: 0, pw: -1, hi: NOREC,
        entry: 0, logKey: 1, look: (0, 0), stretch: Set(),
        pat: -1, logAt: -1, mid: 0, lists: SESSIONS.mapBy(s => NOROW),
      },
      nodes' = Map("r1" -> r1, "r2" -> rep),
      rs' = { ...rsStart0(false, Map(newest -> ents.get(newest))), streamFrom: if (newLog) 2 else 1 }, rsg' = RSJUDGE0,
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
        atBucketLoss: Set(), looked: Set(), beganNew: false, noGapDue: Set(),
        placeShown: false, signPlace: -1, readAgain: Set(), cutNums: Set(),
        lostUnread: Set(), rowsHeld: SESSIONS.mapBy(s => if (s == "s1" and began) Set(k4)
          else if (s == "s1" and p == "rowRestored") Set(k1) else Set()), rowBackAt: -1,
        silent: Set(), refused: tuples(REPLICAS, SESSIONS).mapBy(k => 0), alerts: 0, takeoverAt: -1,
        taken: Set(), runGaps: Set(), namedUnsigned: false,
      },
    }

  action keepRest: bool = all { backup' = backup, rs' = rs, rsg' = rsg, ses' = ses, priv' = priv }





  def clocked: Env = if (budgetsOf(env.profile).get("tick") > 0) spend("tick") else env








  def lossesDrawn: bool = rs.mailboxRecovery.ready and rs.logRecovery.ready
  def fanoutMayWrite: bool = lossesDrawn or FAULT == "place-before-loss-draw"
  def ownerRuns: bool =
    fanoutMayWrite and bkt.owner != "" and bkt.plog == log.id and bkt.pseq == log.last and not(bkt.sign)
      and not(nodes.get(bkt.owner).paused) and nodes.get(bkt.owner).role == "owner" and nodes.get(bkt.owner).rev == bkt.rev
  def placeTime(at: int): int = if (RSKEPT.contains(env.profile)) at else -1
  def placeLogAt(pos: int): int =
    if (pos <= 0 or pos > log.last or not(RSKEPT.contains(env.profile)) or not(timesKept(env.profile))) -1

    else if (pos < log.first and FAULT != "log-at-of-ended-entry") (if (bkt.plog == log.id) bkt.logAt else -1)
    else env.stored.get(ent(pos).uid) / SUB
  def placeEntry(me: Rep, pos: int): int =
    if (pos <= 0 or not(rsLooks)) 0
    else if (me.read.keys().contains(pos)) me.read.get(pos)
    else if (pos == bkt.pseq and bkt.plog == log.id) bkt.entry else 0
  def placeNames(id: int): int = if (RSKEPT.contains(env.profile)) id else 0


  def beganUnknown: bool = bkt.began._1 <= 0
  def beganAt(pos: int): (int, int) =
    if (not(beganUnknown)) bkt.began else (log.id, if (FAULT == "began-reset-after-unknown") pos else 0)
  def renewed(d: int): Bucket =
    if (FAULT != "time-at-first-start" and d >= HOUR and bkt.pw >= 0 and ownerRuns)
      { ...bkt, pw: env.now + d, pat: placeTime(env.now + d), began: beganAt(bkt.pseq) }
    else bkt
  action tick(d: int): bool = all {
    mbox.lead == mbox.last,
    budgetsOf(env.profile).get("tick") == 0 or allowed("tick"),
    env' = { ...clocked, now: env.now + d },

    wire' = wire.filter(w => w.stage != "hub" or env.now + d <= w.sentAt + HOLD),
    rs' = {
      ...rs, texts: rs.texts.filter(x => env.now + d <= x.sentAt + (if (x.stage == "queue") QUEUE else HOLD)),
      outbox: rs.outbox.filter(x => x.stage == "made" or env.now + d <= x.sentAt + HOLD),
      sends: rs.sends.filter(x => env.now + d <= x.sentAt + HOLD),
    },
    rsg' = rsg,
    log' = log, mbox' = mbox, bkt' = renewed(d), nodes' = nodes,
    ghost' = {
      ...ghost, pwt: if (d >= HOUR and ghost.pwt >= 0 and ownerRuns) env.now + d else ghost.pwt,
      beganNew: ghost.beganNew or renewed(d).began != bkt.began,
    },
    backup' = backup, ses' = ses, priv' = priv,
  }





  def timed: bool = budgetsOf(env.profile).get("ageLog") > 0


  pure def timesKept(p: str): bool =
    budgetsOf(p).get("ageLog") > 0 or (RSKEPT.contains(p)
      and (budgetsOf(p).get("logRestore") > 0 or budgetsOf(p).get("mboxRestore") > 0))

  def nextStored: int =
    val mx = env.stored.keys().fold(-1, (a, k) => max2(a, env.stored.get(k)))
    if (mx >= env.now * SUB) mx + 1 else env.now * SUB
  def stamp: int -> int = if (timesKept(env.profile)) env.stored.put(env.uid + 1, nextStored) else env.stored
  def utime(u: int): int = if (timed) env.stored.get(u) else u

  def stime(c: Copy): int = if (c.gapTo > 0) c.st * SUB else utime(c.uid)

  action publish(t: str): bool =
    val u = env.uid + 1
    val q = log.last + 1
    all {
      allowed("publish"),
      log' = { ...log, last: q, ents: log.ents.put(q, msgEntry(u, t)) },
      ghost' = {
        ...ghost,
        due: ghost.due.put(u, SESSIONS.filter(s => follows(followsAt(s, q)).contains(t))),
        topic: ghost.topic.put(u, t),
      },
      env' = { ...spend("publish"), uid: u, stored: stamp },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, keepRest,
    }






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











  action addRecord(k: str, s: str, ts: Set[str], tok: Tok): bool =
    val u = env.uid + 1
    val q = log.last + 1
    val b = listNum(s, q)
    val be = if (b > 0) ent(b) else NOLIST
    val repeat = k == "rewrite" and b > 0 and be.topics == ts and be.gen == tok.gen and be.sees == tok.sees
    val fw = if (repeat and FAULT != "renewal-no-first") be.fw else q
    val e = {
      ...listEntry(u, s, ts, tok.gen, tok.sees, fw, if (repeat) be.ro else rsRestsOn({ seq: b, entry: be })),
      topic: be.topic,
      firstWrite: if (repeat) be.firstWrite else u, count: rsCount(rs.copies.get(s)) + 1, built: be.write, before: b,
      ended: repeat and be.ended, stay: be.stay, since: be.since, ofSeq: be.ofSeq, ofWrite: be.ofWrite,
    }
    val programs = if (k != "lose") rs.programs else RSPROGRAMS.mapBy(p =>
      if (rsSession(p) == s) { ...rs.programs.get(p), up: false } else rs.programs.get(p))
    all {
      allowed(k), not(rsDuty), rs.copies.get(s).writing.why == "",
      b > 0 or rs.copies.get(s).newest.seq == 0 or FAULT == "list-beside-lost",
      rsLogDrawn or FAULT == "list-write-before-log-ready",
      log' = { ...log, last: q, ents: log.ents.put(q, e) },
      ses' = ses.set(s, tok),
      env' = { ...spend(k), uid: u, stored: stamp },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
      backup' = backup, rsg' = rsg, priv' = priv,
      rs' = { ...rs, programs: programs, copies: rs.copies.set(s, rsCopyNow(s, q, e)) },
    }

  action follow(s: str, ts: Set[str]): bool = all { ts != listAt(s, log.last + 1).topics, addRecord("follow", s, ts, ses.get(s)) }
  action rewrite(s: str): bool =
    all { listAt(s, log.last + 1) != NOLIST, addRecord("rewrite", s, listAt(s, log.last + 1).topics, ses.get(s)) }

  action rehash(s: str): bool =
    addRecord("rights", s, listAt(s, log.last + 1).topics, { ...ses.get(s), gen: ses.get(s).gen + 1 })

  action loseP: bool = all {
    ses.get("s1").sees.contains("P"),
    addRecord("lose", "s1", listAt("s1", log.last + 1).topics, { ...ses.get("s1"), gen: ses.get("s1").gen + 1, sees: Set() }),
  }


  action close: bool = all {
    allowed("close"), not(closed),
    priv' = { ...priv, closedAt: env.now },
    env' = spend("close"),
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, rs' = rs, rsg' = rsg, ses' = ses,
  }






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



  def logStood(k: int): Set[int] =
    val lower = log.ents.keys().filter(n =>
      log.first <= n and (n <= k or FAULT == "at-by-newest-entry") and n <= log.last)
    if (lower == Set() or not(timesKept(env.profile))) Set()
    else Set(env.stored.get(ent(maxOf(lower)).uid) / SUB)
  pure def mailboxStood(m: Mbox, k: int): Set[int] =
    val lower = m.copies.filter(c => c.at >= m.first and c.at <= k and c.at <= m.last and not(m.lost.contains(c.at)))
    lower.filter(c => c.at == maxOf(lower.map(x => x.at))).map(c => c.st)




  def placeForLog(newId: int): Set[int] =
    Set((bkt.plog, bkt.logAt), (rs.other.plog, rs.other.logAt))
      .filter(x => x._1 != 0 and x._1 != newId and x._2 >= 0).map(x => x._2)
  def placeForMailboxes(rec: MRec, names: int, newId: int): Set[int] =
    if (names == newId or rec.at < 0 or not(timesKept(env.profile))) Set() else Set(rec.at)




  def lostSince(stood: Set[int], times: Set[int]): int =
    if (stood != Set()) maxOf(stood)
    else if (times == Set()) env.now - 2 * MAXAGE else maxOf(times) - MAXAGE


  def drawnAt(stood: Set[int], times: Set[int], written: int): int =
    if (FAULT == "recovery-from-now") env.now
    else if (stood != Set()) lostSince(stood, times)
    else if (FAULT == "at-72h-before-draw") env.now - MAXAGE
    else if (FAULT == "at-without-place") env.now - 2 * MAXAGE
    else if (FAULT == "at-by-place-key" and written >= 0) written - MAXAGE
    else if (FAULT == "at-earlier-of-two-times" and written >= 0) min2(env.now - 2 * MAXAGE, written - MAXAGE)
    else lostSince(stood, times)


  def logKept(k: int): Set[(int, int)] =
    if (not(timesKept(env.profile))) Set()
    else log.first.to(min2(k, log.last)).map(n => (n, env.stored.get(ent(n).uid) / SUB))
  pure def mailboxKept(m: Mbox, k: int): Set[(int, int)] =
    m.copies.filter(c => c.at >= m.first and c.at <= min2(k, m.last) and not(m.lost.contains(c.at)))
      .map(c => (c.at, c.st))
  def rightStarts(stood: Set[(int, int)], times: Set[int]): Set[int] =
    if (stood.size() > 0) stood.filter(x => stood.forall(y => y._1 <= x._1)).map(x => x._2)
    else if (times.size() > 0) times.filter(x => times.forall(y => y <= x)).map(x => x - MAXAGE)
    else Set(env.now - 2 * MAXAGE)


  pure def oldestLost(kind: str, id: int, times: Set[int], lossAt: int): Set[(str, int, int, int)] =
    val young = times.filter(x => x >= lossAt - MAXAGE)
    young.filter(x => young.forall(y => x <= y)).map(x => (kind, id, x, lossAt))



  def rsLimitAt(id: int, k: int): (int, int, int) =
    val top = min2(log.last, if (FAULT != "place-above-limit-skipped") k else if (bkt.pseq <= k) bkt.pseq else 0)
    if (top <= 0 or top < log.first) (id, 0, 0) else (id, top, ent(top).uid)

  def rsDrawnApart: bool = rsServed
    or Set("restoredCases", "restoredBehind", "valueCases", "listGone").contains(env.profile)


  def rsLossId: int = if (rs.logRecovery.drawn or rs.keyBack != 0) log.id else rs.logRecovery.before

  def rsCutFrom(from: int): Set[(int, int, int)] =
    ghost.cutNums.union(max2(from, log.first).to(log.last).map(q => (rsLossId, q, ent(q).uid)))

  def rsKeptAt(k: int): int = if (k <= 0 or not(timesKept(env.profile))) -1 else env.stored.get(ent(k).uid)





  def rsRightThrough(k: int): int = ghost.cutNums.filter(x => x._1 == log.id and x._2 >= log.first)
    .fold(k, (n, x) => min2(n, x._2 - 1))



  action logRestore(k: int): bool =
    rsLogRecovers(k, if (rsByStart) k else max2(log.first - 1, rsRightThrough(k)))

  def rsStoredBelow(k: int, t: int): int =
    val old = log.first.to(k).filter(q => utime(ent(q).uid) < t)
    if (old == Set()) log.first - 1 else maxOf(old)






  def rsDrawTime(note: int): int =
    val from = if (bkt.look._2 > 0) utime(bkt.look._2) else 0
    if (not(rsByStart) or bkt.plog != log.id or FAULT == "draw-without-starts") note
    else if (note < 0) from else min2(note, from)




  def rsTellsFrom(note: int, n: int): bool =
    val t = rsDrawTime(note)
    if (t < 0) FAULT != "draw-without-starts" else n > rsStoredBelow(log.last, t)


  def rsTellsLost(note: int, n: int, u: int): bool =
    val k = rsStoredBelow(log.last, rsDrawTime(note))
    rsTellsFrom(note, n) and (not(rsByStart) or rsDrawTime(note) < 0 or k < log.first
      or utime(ent(k).uid) / SUB <= utime(u) / SUB)





  action rsLogRecovers(k: int, known: int): bool =
    val from = rsDrawTime(if (bkt.sign) bkt.note else -1)
    val t = if (FAULT == "through-from-store-last") k
      else if (FAULT == "through-from-last-loss" and bkt.sign and rs.cutTo >= 0) min2(k, rs.cutTo)
      else if (from < 0) known
      else if (bkt.sign and bkt.note >= 0) rsStoredBelow(k, from)
      else min2(known, rsStoredBelow(k, from))
    val kept = {
      id: log.id + 1, first: log.first, last: k, ents: log.ents.keys().filter(q => q <= k).mapBy(q => log.ents.get(q)),
      high: t, lead: { id: log.lead.id + 1, since: env.now, lost: Map() },
    }
    val taken = SESSIONS.filter(s => newestBefore(s, log.last + 1) > k or rsTaken(s))
    all {
      allowed("logRestore"), log.first - 1 <= t, t <= k, k <= log.last,
      log' = kept,
      nodes' = REPLICAS.mapBy(r => { ...nodes.get(r), up: false }),
      env' = spend("logRestore"),
      mbox' = mbox, bkt' = if (FAULT == "old-sign-counts") bkt else { ...bkt, sign: false, note: -1 },
      ghost' = ghost, backup' = backup, ses' = ses, priv' = priv,
      rs' = {
        ...rs, logRecovery: {
          before: log.id, through: t, at: drawnAt(logStood(t), placeForLog(log.id + 1), bkt.pat),
          ready: not(rsDrawnApart), drawn: not(rsDrawnApart), draws: if (rsDrawnApart) 0 else 1, keptAt: rsKeptAt(t),
        },
        limit: if (rsDrawnApart) NOLIMIT else rsLimitAt(log.id + 1, t), cutTo: -1, streamFrom: log.id + 1,
        oldPlace: rsPlaceSent,
        sends: if (FAULT == "log-restore-passes-writes") rs.sends else Set(),
        recordsSeen: min2(rs.recordsSeen, k),
      },
      rsg' = {
        ...rsLogLost(k), recut: -1, placeAtLoss: bkt.pat,
        losses: rsg.losses.union(SESSIONS.map(s => (s, "log", log.id + 1))),
        kept: rsg.kept.union(rightStarts(logKept(t), placeForLog(log.id + 1))
          .map(x => ("log", log.id, log.id + 1, x))),
        oldestLost: rsg.oldestLost.union(if (not(timesKept(env.profile))) Set() else oldestLost("log", log.id + 1,
          log.ents.keys().filter(q => q > k and q >= log.first and q <= log.last)
            .map(q => env.stored.get(ent(q).uid) / SUB)
            .union(ghost.cutNums.filter(x => x._1 == log.id and x._2 >= log.first)
              .map(x => env.stored.get(x._3) / SUB)), env.now)),
        taken: rsg.taken.union(taken.map(s => (s, log.id + 1))),
      },
      wire' = if (FAULT == "log-restore-passes-writes") wire.filter(w => w.stage != "client") else Set(),
    }




  def rsStoredRead(q: int): bool =
    def stands(n: int, u: int): bool = n >= q and n >= log.first and n <= log.last and u > 0 and ent(n).uid == u
    stands(bkt.pseq, bkt.entry) or SESSIONS.exists(s => stands(bkt.keys.get(s).mseq, bkt.keys.get(s).muid))
      or mbox.copies.exists(c => not(hidden(c)) and stands(rsNamesOne(c)._2, rsNamesOne(c)._3))



  def rsReadOwed(k: int): Set[(str, int, int, int, int)] =
    val owed = (k + 1).to(log.last)
      .filter(q => q >= log.first and ghost.due.keys().contains(ent(q).uid) and rsStoredRead(q))
    val least = if (rs.logRecovery.drawn or rs.keyBack != 0) log.id + 1 else log.id
    owed.fold(rsg.readOwes, (xs, q) => xs.union(
      SESSIONS.filter(s => toGet(s, ent(q).uid)).map(s => (s, log.id, least, q, ent(q).uid))))



  def rsLostAbove(k: int): Set[(int, int)] = if (not(rs.logRecovery.drawn) or rs.keyBack != 0) Set()
    else (k + 1).to(log.last).filter(q => q >= log.first and q > rs.logRecovery.through).map(q => (log.id, ent(q).uid))


  action logCut(k: int): bool = all {
    allowed("cut"), log.first - 1 <= k, k < log.last,
    log' = {
      ...log, last: k, ents: log.ents.keys().filter(q => q <= k).mapBy(q => log.ents.get(q)),
      lead: if (not(LOSS_ONLY_WITH_LEAD_CHANGE)) log.lead
        else { id: log.lead.id + 1, since: env.now, lost: (k + 1).to(log.last).mapBy(q => log.ents.get(q)) },
    },
    ghost' = {
      ...ghost, cut: ghost.cut.union((k + 1).to(log.last).map(q => ent(q).uid)), cutLogs: ghost.cutLogs.union(Set(log.id)),
      placeShown: rsLooks and bkt.plog == log.id and bkt.pseq > k, cutNums: rsCutFrom(k + 1),
    },
    env' = spend("cut"),
    mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire,
    backup' = backup, rs' = { ...rs, cutTo: k }, ses' = ses, priv' = priv,
    rsg' = {
      ...rsLogLost(k), readOwes: rsReadOwed(k), lostAbove: rsg.lostAbove.union(rsLostAbove(k)),
      recut: if (rs.logRecovery.drawn) rsg.recut else if (rsg.recut < 0) k else min2(rsg.recut, k),
      oldestLost: if (not(timesKept(env.profile)) or (rs.logRecovery.drawn and not(allowed("tailDraw")))) rsg.oldestLost
        else rsg.oldestLost.union(oldestLost("log", if (rs.logRecovery.drawn) log.id + 1 else log.id,
          (k + 1).to(log.last).filter(q => q >= log.first).map(q => env.stored.get(ent(q).uid) / SUB), env.now)),
    },
  }

  action rsLeadMoves: bool = all {
    LOSS_ONLY_WITH_LEAD_CHANGE, log' = { ...log, lead: { id: log.lead.id + 1, since: env.now, lost: Map() } },
    env' = env, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }

  action rsOtherPasses(q: int): bool = all {
    allowed("tailDraw"), rs.other.plog == log.id, rs.other.pseq < q, log.first <= q, q <= log.last,
    rs.cutTo < 0 or rs.other.pseq <= rs.cutTo,
    rs' = { ...rs, other: { plog: log.id, pseq: q, logAt: env.stored.get(ent(q).uid) / SUB } }, rsg' = rsg, rsKeepCore,
  }



  action rsTailNoticed: bool = all {
    allowed("tailDraw"), rs.cutTo >= 0, bkt.plog == log.id, bkt.pseq > rs.cutTo,
    log' = { ...log, id: log.id + 1 },
    nodes' = REPLICAS.mapBy(r => { ...nodes.get(r), up: false }),
    env' = spend("tailDraw"), wire' = Set(),
    rs' = { ...rs, sends: Set(), oldPlace: { on: false, place: RSNOPLACE }, cutTo: -1, logRecovery: {
      before: log.id, through: rs.cutTo, at: 0, ready: not(rsServed), drawn: not(rsServed), draws: 0,
      keptAt: rsKeptAt(rs.cutTo),
    }, limit: if (rsServed) NOLIMIT else rsLimitAt(log.id + 1, rs.cutTo) },
    rsg' = { ...rsg, placeAtLoss: bkt.pat, losses: rsg.losses.union(SESSIONS.map(s => (s, "log", log.id + 1))) },
    mbox' = mbox, bkt' = bkt, ghost' = ghost, backup' = backup, ses' = ses, priv' = priv,
  }



  def rsDealtId: int = if (FAULT == "sign-ends-in-silence") log.id else log.id + 1
  action rsLossDealtWith: bool = all {
    allowed("signDraw"), bkt.sign, rs.cutTo >= 0,
    log' = { ...log, id: rsDealtId, high: rs.cutTo, lead: { ...log.lead, lost: Map() } },
    nodes' = REPLICAS.mapBy(r => { ...nodes.get(r), up: false }),
    env' = spend("signDraw"), wire' = Set(), bkt' = { ...bkt, sign: false, note: -1 },
    rs' = { ...rs, sends: Set(), oldPlace: { on: false, place: RSNOPLACE }, cutTo: -1,
      recordsSeen: min2(rs.recordsSeen, rs.cutTo), logRecovery: {
        before: log.id, through: rs.cutTo, at: 0, ready: not(rsServed), drawn: not(rsServed), draws: 0,
        keptAt: rsKeptAt(rs.cutTo),
      }, limit: if (rsServed) NOLIMIT else rsLimitAt(rsDealtId, rs.cutTo) },
    rsg' = {
      ...rsg, placeAtLoss: bkt.pat, dealt: rsDealtId,
      losses: rsg.losses.union(SESSIONS.map(s => (s, "log", rsDealtId))),
      taken: rsg.taken.union(SESSIONS.filter(rsListAway).map(s => (s, rsDealtId))),
    },
    ghost' = { ...ghost, readAgain: ghost.readAgain.union(
      (rs.cutTo + 1).to(log.last).filter(q => ent(q).kind == "msg").map(q => ent(q).uid)) },
    mbox' = mbox, backup' = backup, ses' = ses, priv' = priv,
  }



  def askedAfter(ss: Set[str]): Set[(str, RSMaker)] =
    if (FAULT == "old-answer-counts") ghost.asked else ghost.asked.filter(x => not(ss.contains(x._1)))



  action loseStart: bool =
    val gone = SESSIONS.filter(s => log.first.to(log.last).exists(q => ent(q).kind == "list" and ent(q).sess == s))
    all {
      allowed("startLoss"), log.first <= log.last,
      log' = { ...log, first: log.last + 1 },
      ghost' = {
        ...ghost, cutLogs: ghost.cutLogs.union(Set(log.id)), lost: ghost.lost.union(gone),
        unanswered: ghost.unanswered.union(gone), asked: askedAfter(gone), cutNums: rsCutFrom(log.first),
      },
      env' = spend("startLoss"),
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire,
      backup' = backup, rs' = rs, rsg' = rsLogLost(log.first - 1), ses' = ses, priv' = priv,
    }




  pure def rsUnread(x: RSRecovery): RSRecovery = if (x.ready) x else { ...x, drawn: false, draws: 0 }
  action bucketLoss: bool =
    val listed = SESSIONS.filter(s => newestBefore(s, log.last + 1) > 0)
    all {
      allowed("bucketLoss"),
      bkt' = {
        rev: bkt.rev + 1, owner: "", keys: SESSIONS.mapBy(s => ZERO), krev: SESSIONS.mapBy(s => bkt.krev.get(s) + 1),
        m: 0, plog: 0, pseq: 0, pw: -1, sign: false, hi: NOREC, bid: bkt.bid + 1, pat: -1,
        logAt: -1, mid: 0, lists: SESSIONS.mapBy(s => NOROW), began: (0, 0), gone: Set(), entry: 0, note: -1,
        marks: NOMARKS, owes: NONEOWED, look: (0, 0), stretch: Set(),
      },
      env' = spend("bucketLoss"),
      log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, backup' = backup, ses' = ses, priv' = priv,


      rs' = { ...rs, mailboxRecovery: rsUnread(rs.mailboxRecovery), logRecovery: rsUnread(rs.logRecovery),
        other: { plog: 0, pseq: 0, logAt: -1 } },
      rsg' = { ...rsg, losses: rsg.losses.union(SESSIONS.map(s => (s, "fanout", bkt.bid + 1))) },
      ghost' = {
        ...ghost, pwt: -1, lostUnread: ghost.unread, beganNew: false,
        atBucketLoss: ghost.atBucketLoss.union(log.first.to(log.last).filter(q => ent(q).kind == "msg")
          .map(q => ent(q).uid)),
        unanswered: ghost.unanswered.union(listed), asked: askedAfter(listed),
      },
    }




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




  action expireCopy: bool =
    val c = copyAt(mbox.first)
    all {
      allowed("age"), mbox.first <= mbox.last,
      c == NOCOPY or (if (timed) env.now + HOUR >= c.st + MAXAGE else c.logId != log.id or c.seq < log.first),
      mbox' = { ...mbox, first: mbox.first + 1 },
      env' = spend("age"),
      log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }





  action loseCopy(n: int): bool = all {
    allowed("copyLoss"), n >= mbox.first, copyAt(n) != NOCOPY, not(mbox.lost.contains(n)),
    n < newestAt(copyAt(n).sess), REPLICAS.forall(r => nodes.get(r).pend.get(copyAt(n).sess).st == "idle"),
    mbox' = { ...mbox, lost: mbox.lost.union(Set(n)) }, env' = spend("copyLoss"),
    log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }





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
      log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, backup' = backup, priv' = priv,
      rs' = rs, rsg' = rsg,
    }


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



  action uncopyable(q: int): bool = all {
    allowed("noCopy"), q >= log.first, q <= log.last, ent(q).kind == "msg",
    env' = { ...spend("noCopy"), noCopy: env.noCopy.union(Set(ent(q).uid)) },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }


  action takeBackup: bool = all {
    allowed("backup"),
    backup' = {
      taken: true, mbox: mbox, keys: bkt.keys, m: bkt.m, plog: bkt.plog, pseq: bkt.pseq, pw: bkt.pw, hi: bkt.hi,
      pat: bkt.pat, logAt: bkt.logAt, mid: bkt.mid, lists: bkt.lists, entry: bkt.entry,
      logKey: if (rs.logRecovery.drawn) log.id else rs.logRecovery.before, look: bkt.look, stretch: bkt.stretch,
    },
    env' = spend("backup"),
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    rs' = rs, rsg' = rsg, ses' = ses, priv' = priv,
  }


  action rsBucketBack: bool = all {
    allowed("bucketBack"), backup.taken, rs.logRecovery.drawn,
    bkt' = {
      ...bkt, rev: bkt.rev + 1, owner: "", keys: backup.keys,
      krev: SESSIONS.mapBy(s => bkt.krev.get(s) + 1), m: backup.m, plog: backup.plog, pseq: backup.pseq,
      pw: backup.pw, hi: backup.hi, pat: backup.pat, logAt: backup.logAt, mid: backup.mid,
      lists: backup.lists, entry: backup.entry, look: backup.look, stretch: backup.stretch, sign: false, note: -1,
    },
    rs' = if (backup.logKey == log.id) rs else {
      ...rs, keyBack: backup.logKey, limit: NOLIMIT,
      logRecovery: { ...rs.logRecovery, ready: false, drawn: false, draws: 0 },
    },
    ghost' = { ...ghost, pwt: backup.pw }, env' = spend("bucketBack"),
    log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, backup' = backup,
    rsg' = rsg, ses' = ses, priv' = priv,
  }


  def restoredOrder(s: str): List[int] =
    range(1, backup.mbox.last + 1).foldl([], (l, a) =>
      backup.mbox.copies.filter(c => c.sess == s and c.at == a and not(has(l, c.uid))).fold(l, (l2, c) => l2.append(c.uid)))







  action mboxRestore: bool =
    mailboxesBack({ ...bkt, keys: backup.keys, krev: SESSIONS.mapBy(s => bkt.krev.get(s) + 1), m: backup.m,
      plog: backup.plog, pseq: backup.pseq, pw: backup.pw, hi: backup.hi, pat: backup.pat, logAt: backup.logAt,
      mid: backup.mid, lists: backup.lists, entry: backup.entry, look: backup.look, stretch: backup.stretch }, env.now)



  action mailboxesBack(after: Bucket, lossAt: int): bool =
    val nid = if (FAULT == "same-identity") mbox.id else mbox.id + 1
    val times = placeForMailboxes(after.hi, after.mid, nid)
    all {
      allowed("mboxRestore"), backup.taken,
      mbox' = { ...backup.mbox, id: nid, lead: backup.mbox.last },
      bkt' = after,
      nodes' = REPLICAS.mapBy(r => { ...nodes.get(r), up: false }),
      wire' = Set(),
      ghost' = {
        ...ghost, firstSeen: SESSIONS.fold(ghost.firstSeen, (f, s) => f.put((s, nid), restoredOrder(s))), pwt: after.pw,
      },
      env' = spend("mboxRestore"),
      log' = log, backup' = backup, ses' = ses, priv' = priv,
      rs' = { ...rs, oldPlace: rsPlaceSent, mailboxRecovery: {
        before: mbox.id, through: backup.mbox.last,
        at: drawnAt(mailboxStood(backup.mbox, backup.mbox.last), times, after.pat), ready: not(rsServed),
        drawn: not(rsServed), draws: if (rsServed) 0 else 1, keptAt: -1,
      } },
      rsg' = {
        ...rsg, placeAtLoss: after.pat, losses: rsg.losses.union(SESSIONS.map(s => (s, "mailbox", nid))),
        kept: rsg.kept.union(rightStarts(mailboxKept(backup.mbox, backup.mbox.last), times)
          .map(x => ("mailbox", mbox.id, nid, x))),
        oldestLost: rsg.oldestLost.union(oldestLost("mailbox", nid, mbox.copies
          .filter(c => c.at > backup.mbox.last and c.at >= mbox.first and not(mbox.lost.contains(c.at)))
          .map(c => c.st), lossAt)),
      },
    }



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







  def markAt(k: Key, s: str, n: int): Key =
    val c = copyAt(n)
    val named = copiesOf(s).filter(d => d.at <= n and d.at >= mbox.first and not(hidden(d)) and cLog(d) > 0)
    val d = copyAt(maxOf(named.map(x => x.at)))
    if (FAULT == "gap-hides-copy" or not(c.gapTo > 0 and c.gapLog == 0))
      markKey(k, n, c.gapTo > 0, cLog(c), cSeq(c), cUid(c))
    else rsKeepsTime(if (named == Set()) { ...k, num: n } else markKey(k, n, d.gapTo > 0, cLog(d), cSeq(d), cUid(d)),
      c.forUid)


  def headerRaise(ks: str -> Key, from: int, read: bool, mark: bool): str -> Key =
    SESSIONS.mapBy(s =>
      val cs = copiesOf(s).filter(c => c.at > from and not(hidden(c)))
      if (cs == Set() or not(read)) ks.get(s)
      else
        val c = copyAt(maxOf(cs.map(x => x.at)))
        if (c.at <= ks.get(s).num) ks.get(s)
        else if (not(mark)) { ...ks.get(s), num: c.at }
        else markAt(ks.get(s), s, c.at))


  def placeStart: int = if (bkt.plog == log.id) bkt.pseq else min2(bkt.pseq, log.high)




  def rsStores: bool = STORED and rsLooks and LEAD_LOOK == "gap-copy"
  def rsSums: bool = rsStores and PROGRESS != "stored-start"
  def rsOwns: bool = rsStores and OWNPLACE
  def rsByOwnCopy: bool = rsStores and Set("own-copy", "by-start").contains(PROGRESS)
  def rsByStart: bool = rsStores and PROGRESS == "by-start"
  def rsFrom: int = if (rsStores and FAULT != "takeover-from-place") bkt.look._1 else bkt.pseq
  def placeFrom: int = if (bkt.plog == log.id) rsFrom else min2(rsFrom, log.high)
  def rsIsBehind(s: str): bool = bkt.marks.get(s) >= 0


  def rsStartOf(s: str, start: int): int = if (not(rsIsBehind(s))) start
    else if (rsStores and FAULT != "mark-beyond-start") min2(bkt.marks.get(s), start) else bkt.marks.get(s)





  def rsMarksAgain(start: int): str -> int =
    if (not(rsByStart) or FAULT == "mark-waits-for-pass" or bkt.plog != log.id) bkt.marks
    else SESSIONS.mapBy(s => if (rsIsBehind(s)) rsStartOf(s, start) else bkt.marks.get(s))





  def tailRaise(ks: str -> Key, from: int): str -> Key =
    headerRaise(ks, from, FAULT != "no-tail-read", FAULT != "tail-no-mark")









  def rowStands: bool = SESSIONS.exists(s => bkt.lists.get(s).write > 0 or bkt.keys.get(s) != ZERO)
  def lostPlace: bool = FAULT != "no-place-last"
    and (rowStands or log.first.to(log.last).exists(q => ent(q).kind == "list"))

  pure val FIRSTBACK = 1
  def startAt: int = if (bkt.plog != 0) placeFrom else if (lostPlace) log.first - 1
    else if (Set("no-place-last", "first-start-at-end").contains(FAULT)) log.last
    else max2(log.first - 1, log.last - FIRSTBACK)

  def beganStart(start: int): (int, int) =
    (log.id, if (rowStands and FAULT != "began-from-new-place") 0 else start)









  def listRule(s: str, n: int): (Entry, int) =
    val at = listNum(s, n + 1)
    val above = (n + 1).to(log.last).filter(q => q >= log.first and ent(q).kind == "list" and ent(q).sess == s)
    val e = above.fold(log.last + 1, (a, q) => min2(a, q))
    val f = if (FAULT == "repeat-own-number" or FAULT == "list-not-kept") e else ent(e).fw
    if (at > 0) (ent(at), 0)
    else if (above == Set()) (NOLIST, 0)
    else if (f <= n) (ent(e), 0)
    else if (not(restsOnOther(ent(e)))) (NOLIST, 0)
    else (ent(e), e - 1)



  def rightListGap(s: str, n: int): Set[int] =
    val stand = log.first.to(log.last).filter(q => ent(q).kind == "list" and ent(q).sess == s)
    stand.filter(q => q > n and stand.forall(x => q <= x) and ent(q).fw > n and restsOnOther(ent(q)))
      .map(q => q - 1)
  def looksAt(n: int): Set[(str, int, int)] =
    SESSIONS.fold(Set(), (acc, s) => acc.union(rightListGap(s, n).map(q => (s, log.id, q))))

  def entryCaused(s: str, it: Item): bool =
    if (it.reason == "stood_still") it.gapTo < log.first
    else rightListGap(s, log.first - 1).contains(it.gapTo) or ghost.looked.contains((s, log.id, it.gapTo))



  def rsNoCopyUpTo(s: str, n: int, p: int): bool =
    not(copiesOf(s).exists(c => c.at <= n and c.logId == log.id and c.seq == p))













  def rowLost(me: Rep, s: str, pl: int, began: (int, int)): bool =
    val q = newestBefore(s, pl + 1)
    val d = if (FAULT == "began-by-rests-on" and q > 0 and ent(q).ro > 0) ent(q).ro else q
    val otherBegan = began._1 != log.id
    if (q > 0) otherBegan or d > began._2 else me.lst.get(s) != NOLIST and otherBegan




  def isFirstList(e: Entry): bool = not(restsOnOther(e)) and e.built == 0 and 1 <= e.fw and e.fw <= log.last
    and log.ents.get(e.fw).uid == e.uid
  def isNew(s: str, e: Entry, p: int): bool =
    isFirstList(e) and p <= e.fw + 1 and (not(e.fwr) or FAULT == "written-back-as-new") and natsLast(s) == 0



  def rsUnderLog(k: Key, l: Entry): Key =
    if (FAULT == "row-number-from-old-log" and l != NOLIST) { ...k, mlog: log.id } else k






  def owning(me: Rep, rev: int, follow: bool): Rep =
    val start = startAt
    val rule = SESSIONS.mapBy(s => listRule(s, max2(rsStartOf(s, start), log.first - 1)))
    val ks = tailRaise(bkt.keys, bkt.m)
    val lsts = SESSIONS.mapBy(s => if (FAULT == "rule-at-gap-only") listAt(s, start + 1) else rule.get(s)._1)
    {
      ...me, role: "owner", rev: rev, knownLog: log.id, knownMbox: mbox.id,
      sc: SESSIONS.mapBy(s => rsStartOf(s, start) + 1),
      lst: lsts,
      gto: SESSIONS.mapBy(s => if (FAULT == "rule-at-gap-only") 0
        else if (bkt.plog == 0 and FAULT == "gap-after-bucket-loss") max2(rule.get(s)._2, start + 1)
        else rule.get(s)._2),
      key: SESSIONS.mapBy(s => rsUnderLog(ks.get(s), lsts.get(s))), krev: bkt.krev,
      pend: SESSIONS.mapBy(s => IDLE),
      dirty: SESSIONS.filter(s => ks.get(s).num != bkt.keys.get(s).num),
      rowNum: SESSIONS.mapBy(s => bkt.keys.get(s).num), mine: SESSIONS.mapBy(s => NOROW),
      mineKey: SESSIONS.mapBy(s => ZERO), refusedRows: Set(),
      placed: if (bkt.plog != 0) placeStart else start, read: rsReadAtStart(start), looked: false,

      goodLead: 0, lookLead: 0, start: rsStartTaken(start), got: Set(), named: rsPlaceNamed,
      inHand: SESSIONS.mapBy(s => NOLIST), youngStart: rsLooks and rsYoungLead, took: start,
      storedStart: rsStartTaken(start),
      stretch: if (rsSums and bkt.plog == log.id and FAULT != "sum-ignored") bkt.stretch else Set(),
      tailFrom: if (bkt.plog == 0) mbox.last else bkt.m,
      placeless: bkt.plog == 0,
      namedLead: if (rsLooks and LEAD_LOOK == "gap-copy") log.lead.id else 0,
      kept: rsKept(if (bkt.hi.seq > 0) Set((bkt.hi.logId, bkt.hi.seq, bkt.hi.t)) else Set(),
        if (FAULT == "no-tail-read") Set() else mbox.copies.filter(c => c.at > bkt.m and not(hidden(c)))),
      mseen: max2(bkt.m, if (FAULT == "no-tail-read") bkt.m else mbox.last),
      fpos: mbox.last,
      funtil: if (follow) env.now + FOLLOW else -1,


      cmp: if (rsDuty) Set() else SESSIONS,
      owe: Set(),
      readE: SESSIONS.mapBy(s => bkt.keys.get(s).e),
      readPlace: if (bkt.plog != 0) placeStart else start,
      readBegan: if (bkt.plog == 0) beganStart(start) else bkt.began,
    }









  action readIds(r: str): bool =
    val me = nodes.get(r)
    val seen = { ...me, idRead: true, knownLog: log.id, knownMbox: mbox.id }
    val stillOwner = me.role == "owner" and bkt.owner == r and bkt.rev == me.rev
    val mboxChanged = mbox.id != me.knownMbox and FAULT != "restore-keeps-memory"
    val logChanged = log.id != me.knownLog
    val place = if (FAULT == "restore-keeps-reading") log.high
      else if (bkt.plog != 0) placeFrom
      else min2(if (rsStores) min2(me.placed, me.start._1) else me.placed, log.high)
    val starts = SESSIONS.mapBy(s => min2(me.sc.get(s), place + 1))
    val again = SESSIONS.mapBy(s => listRule(s, starts.get(s) - 1))
    val nxt =
      if (me.role == "owner" and not(stillOwner)) { ...seen, role: "standby" }
      else if (not(stillOwner)) seen
      else if (mboxChanged) owning(seen, me.rev, false)
      else if (logChanged) {
        ...seen, sc: starts,
        lst: SESSIONS.mapBy(s => again.get(s)._1), gto: SESSIONS.mapBy(s => again.get(s)._2),
        key: SESSIONS.mapBy(s => rsUnderLog(me.key.get(s), again.get(s)._1)),
        mine: SESSIONS.mapBy(s => NOROW), mineKey: SESSIONS.mapBy(s => ZERO), refusedRows: Set(),
        read: rsReadTo(place), looked: false, goodLead: 0, lookLead: 0, start: rsStartTaken(place),
        got: Set(), named: Set(), inHand: SESSIONS.mapBy(s => NOLIST), youngStart: false, took: place,
        storedStart: rsStartTaken(place), stretch: Set(),

        namedLead: if (me.namedLead == 0) 0 else log.lead.id,
      }
      else seen
    all {
      not(me.paused), alive(me), not(me.idRead), fanoutMayWrite, nodes' = nodes.set(r, nxt),
      ghost' = if (stillOwner and mboxChanged)
        { ...ghost, looked: ghost.looked.union(looksAt(max2(startAt, log.first - 1))) }
        else if (stillOwner and logChanged)
          { ...ghost, looked: SESSIONS.fold(ghost.looked, (x, s) => x.union(looksAt(starts.get(s) - 1))) }
        else ghost,
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, wire' = wire, keepRest,
    }


  action readList(r: str, stale: bool): bool =
    val me = nodes.get(r)
    all { not(me.paused), alive(me), setNode(r, { ...me, lk: true, lpriv: listRead(stale), lat: env.now }) }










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



  def rsOtherAt(n: int, at: int): bool = n >= log.first and (n > log.last or utime(ent(n).uid) != at)
  def rsCopyOther(cs: Set[Copy], rec: MRec): bool = LEAD_LOOK == "each-copy" and rsLooks and (
    cs.exists(c => c.seq > 0 and present(c.logId) and rsOtherAt(c.seq, stime(c)))
      or (rec.seq > 0 and present(rec.logId) and rsOtherAt(rec.seq, rec.t)))



  def rsNamesOne(c: Copy): (int, int, int) =
    if (c.reason == RSNOCOPY) (c.forLog, c.gapTo, c.forUid) else (c.logId, c.seq, c.uid)


  def rsNamedBy(cs: Set[Copy]): Set[(int, int)] =
    cs.filter(c => c.reason != RSNOCOPY or not(Set("gap-by-number", "gap-id-without-message").contains(FAULT)))
      .map(c => rsNamesOne(c)).filter(x => x._3 > 0 and present(x._1)).map(x => (x._2, utime(x._3)))













  def rsCompares(c: Copy, from: int): bool =
    if (rsNamesOne(c)._2 <= from) FAULT != "below-place-skipped"
    else FAULT != "gap-above-place-uncompared" or c.reason != RSNOCOPY
  def rsNamedAbove(from: int, cs: Set[Copy]): Set[(int, int)] =
    val rows = SESSIONS.map(s => bkt.keys.get(s)).filter(k => k.muid > 0 and present(k.mlog))
      .map(k => (k.mseq, utime(k.muid)))
    rows.filter(x => x._1 > from).union(rsNamedBy(cs.filter(c => rsCompares(c, from))))
      .union(if (present(bkt.hi.logId) and bkt.hi.seq > 0 and bkt.hi.seq >= from) Set((bkt.hi.seq, bkt.hi.t))
        else Set())

  def rsTailCopies(newest: bool): Set[Copy] = mbox.copies.filter(c =>
    c.at > bkt.m and not(hidden(c)) and (not(newest) or c.at == natsLast(c.sess)))


  def rsStaleAt(n: int, stale: bool): bool = stale and log.lead.lost.keys().contains(n)
  def rsLogUid(n: int, stale: bool): int = if (rsStaleAt(n, stale)) log.lead.lost.get(n).uid
    else if (n >= log.first and n <= log.last) ent(n).uid else 0
  def rsNumberLost(x: (int, int), stale: bool): bool =
    not(rsStaleAt(x._1, stale) and utime(log.lead.lost.get(x._1).uid) == x._2)
      and endLost(Set(), { ...NOREC, logId: log.id, seq: x._1, t: x._2 })

  def rsUidFoundAt(x: (int, int), stale: bool): int =
    val old = rsLogUid(x._1, stale)
    val now = rsLogUid(x._1, false)
    if (old > 0 and utime(old) == x._2) old else if (now > 0 and utime(now) == x._2) now else 0


  def rsRowListGone(from: int): bool = rs.cutTo >= from and ghost.cutLogs.contains(log.id) and rsRowsLost != Set()
  def rsRowsLost: Set[int] = SESSIONS.map(s => bkt.keys.get(s).e).filter(u =>
    ghost.cut.contains(u) and not(ghost.cutNums.exists(x => x._1 != log.id and x._3 == u)))


  pure val HIGHEST_ONLY = Set("look-highest-only", "compare-as-place-moves").contains(FAULT)
  def rsNamedLost(from: int, cs: Set[Copy], stale: bool): bool =
    val named = rsNamedAbove(from, cs)
    val top = maxOf(named.map(x => x._1))
    named.exists(x => (not(HIGHEST_ONLY) or x._1 == top) and rsNumberLost(x, stale))
      or (not(stale) and rsRowListGone(from) and (not(HIGHEST_ONLY) or named == Set()))


  def rsEarliest(times: Set[int]): int = times.fold(-1, (a, t) => if (a < 0 or t < a) t else a)
  def rsNamedMisses(from: int, cs: Set[Copy], stale: bool): Set[int] =
    rsNamedAbove(from, cs).filter(x => rsNumberLost(x, stale)).map(x => x._2)
      .union(if (stale or not(rsRowListGone(from))) Set() else rsRowsLost.map(u => utime(u)))


  def rsPlaceTimes: Set[int] =
    val known = bkt.owner != "" and nodes.get(bkt.owner).read.keys().contains(bkt.pseq)
    val u = if (known) nodes.get(bkt.owner).read.get(bkt.pseq) else bkt.entry
    if (rsStores) rsStoredNames.filter(x => rsNotThere(x)).map(x => utime(x._2))
    else if (u > 0) Set(utime(u)) else Set()



  def rsStoredNames: Set[(int, int)] = Set(bkt.look, (bkt.pseq, bkt.entry)).filter(x =>
    if (FAULT == "place-check-skipped") x == bkt.look else FAULT != "start-check-skipped" or x == (bkt.pseq, bkt.entry))
  def rsStoredLost(stale: bool): bool = if (rsStores) bkt.plog == log.id and rsStoredNames.exists(x =>
      rsNotThere(x) and not(stale and rsHeldBefore(x)))
    else rsPlaceTaken and not(rsStaleAt(bkt.pseq, stale))


  def rsPlaceNamed: Set[(int, int)] = if (rsStores and bkt.plog == log.id and bkt.entry > 0 and bkt.pseq > rsFrom
    and not(Set("place-check-skipped", "place-number-not-read").contains(FAULT))) Set((bkt.pseq, bkt.entry)) else Set()

  def rsHeldBefore(x: (int, int)): bool =
    log.lead.lost.keys().contains(x._1) and log.lead.lost.get(x._1).uid == x._2
  def rsTakeoverMisses(from: int, cs: Set[Copy], stale: bool, placeLost: bool): Set[int] =
    rsNamedMisses(from, cs, stale).union(if (placeLost) rsPlaceTimes else Set())
      .union(if (rsLimitLost(stale)) Set(utime(rs.limit._3)) else Set())



  def rsCountsRead(me: Rep, from: int, cs: Set[Copy], stale: bool): Rep =
    val lists = max2(from + 1, log.first).to(log.last).filter(q =>
      ent(q).kind == "list" and SESSIONS.exists(s => bkt.keys.get(s).e == ent(q).uid)).map(q => (q, utime(ent(q).uid)))
    val right = rsNamedAbove(from, cs).union(lists)
      .filter(x => x._1 > from and rsUidFoundAt(x, stale) > 0).map(x => (x._1, rsUidFoundAt(x, stale)))
    if (right == Set() or FAULT == "next-look-from-own-reads") me else rsNamesAlso(me, right)
  pure def rsNamesAlso(me: Rep, right: Set[(int, int)]): Rep = { ...me, looked: false, named: me.named.union(right) }






  def rsLimitDue: bool = rsLooks and LEAD_LOOK == "gap-copy" and FAULT != "place-time-anew"
    and rs.limit._1 == log.id and rs.limit._2 > 0 and (bkt.plog != log.id
      or (rsFrom < rs.logRecovery.through and FAULT != "limit-only-at-first-place"))
  def rsLimitLost(stale: bool): bool = rsLimitDue and rsNumberLost((rs.limit._2, utime(rs.limit._3)), stale)


  def rsLimitRead(me: Rep, stale: bool): Rep =
    val n = rs.limit._2
    if (not(rsLimitDue) or FAULT == "limit-not-read" or rsLogUid(n, stale) == 0) me
    else rsNamesAlso(me, Set((n, rsLogUid(n, stale))))



  def rsCompared(me: Rep): bool = me.namedLead == 0 or me.namedLead == log.lead.id



  def rsFirstPlaceCompared(me: Rep): bool = not(rsLooks) or LEAD_LOOK != "gap-copy" or bkt.plog == log.id
    or me.lookLead == log.lead.id or FAULT == "first-place-keeps-comparison"


  def rsLostToAll(x: (int, int, int)): bool = x._1 == log.id and ghost.cut.contains(x._3)
    and (x._2 >= log.first or (timed and env.now < utime(x._3) / SUB + AGE71))

  def rsRestoredLost: Set[(int, int, int)] = ghost.cutNums.filter(x => x._1 == log.id and x._2 <= rs.logRecovery.through
    and (x._2 >= log.first or (timed and env.now < utime(x._3) / SUB + AGE71)))
  def rsNamedTruth(from: int): bool = rsPlaceTaken or rsRowListGone(from)
    or (rsRestoredLost != Set() and (bkt.plog != log.id or rsFrom < rs.logRecovery.through))
    or SESSIONS.map(s => bkt.keys.get(s)).exists(k => k.mseq > from and rsLostToAll((k.mlog, k.mseq, k.muid)))
    or rsTailCopies(bkt.plog == 0).exists(c => rsLostToAll(rsNamesOne(c)))


  def rsNamedPassed(me: Rep): bool =
    val upTo = SESSIONS.filter(s => not(rsIsBehind(s))).fold(log.last + 1, (m, s) => min2(m, me.sc.get(s)))
    FAULT == "compare-as-place-moves" and (
      rsNamedAbove(bkt.pseq, if (me.placeless) Set() else rsTailCopies(false))
        .exists(x => x._1 < upTo and rsNumberLost(x, false))
      or (rsRowListGone(bkt.pseq) and rs.cutTo + 1 < upTo))








  action takeover(r: str): bool = rsTakesOver(r, false)


  action rsTakesStale(r: str): bool = all {
    rsLooks, LEAD_LOOK == "gap-copy", rsYoungLead, log.lead.lost.keys() != Set(), rsTakesOver(r, true),
  }




  def rsCopyValue: int =
    val cs = mbox.copies.filter(c => c.at >= mbox.first and not(hidden(c)) and rsForLog(c) >= rs.streamFrom)
    if (cs == Set()) 0 else rsForLog(copyAt(maxOf(cs.map(c => c.at))))
  def rsKeyOlder: bool = rsCopyValue > 0 and rsCopyValue != log.id
    and (rsCopyValue != rs.logRecovery.before or FAULT == "copy-value-wins")
  action rsTakesOver(r: str, stale: bool): bool = if (rsKeyOlder) rsKeyFromCopy(r) else rsTakesSlice(r, stale)

  action rsKeyFromCopy(r: str): bool = all {
    allowed("takeover") or bkt.owner == "", nodes.get(r).role != "owner", active(nodes.get(r)), fanoutMayWrite,
    log' = { ...log, id: rsCopyValue, high: 0 },
    rs' = { ...rs, limit: NOLIMIT, logRecovery: { ...rs.logRecovery, through: 0 } },
    nodes' = REPLICAS.mapBy(x => { ...nodes.get(x), up: false }), wire' = Set(),
    rsg' = rsg, env' = env, mbox' = mbox, bkt' = bkt, backup' = backup, ghost' = ghost, ses' = ses, priv' = priv,
  }
  action rsTakesSlice(r: str, stale: bool): bool =
    val me = nodes.get(r)
    val start = startAt
    val noPlace = bkt.plog == 0

    val startWord = if (lostPlace or start < log.last) -1 else env.now
    val noList = SESSIONS.filter(s => listAt(s, start + 1) == NOLIST
      and not((start + 1).to(log.last).exists(q => q >= log.first and ent(q).kind == "list" and ent(q).sess == s))
      and 1.to(start).exists(q => q <= log.last and ent(q).kind == "list" and ent(q).sess == s))
    val tailRead = if (FAULT == "no-tail-read") Set() else rsTailCopies(noPlace and LEAD_LOOK == "gap-copy")
    val looked = if (FAULT == "look-without-later-copies") Set() else tailRead
    val placeLost = rsStoredLost(stale) and FAULT != "place-without-look"
    val taken = owning(me, bkt.rev + 1, true)
    val sign = if (LEAD_LOOK == "gap-copy") placeLost or rsNamedLost(start, looked, stale) or rsLimitLost(stale)
        or (FAULT == "earlier-number-is-sign" and SESSIONS.exists(s => rsNewestUpTo(s, bkt.m).exists(c =>
          c.gapTo == 0 and c.logId != log.id and rsOtherAt(c.seq, stime(c)))))
      else endLost(looked, bkt.hi) or rsCopyOther(tailRead, bkt.hi)
    all {
      allowed("takeover") or bkt.owner == "", me.role != "owner", active(me), fanoutMayWrite,
      bkt' = {
        ...bkt, rev: bkt.rev + 1, owner: r, sign: sign,
        note: if (LEAD_LOOK == "gap-copy") rsEarliest(rsTakeoverMisses(start, looked, stale, placeLost)) else -1,
        plog: if (noPlace) log.id else bkt.plog, pseq: if (noPlace) start else bkt.pseq,
        pw: if (noPlace) startWord else bkt.pw,
        pat: if (noPlace) placeTime(env.now) else bkt.pat,
        logAt: if (noPlace) placeLogAt(start) else bkt.logAt,
        entry: if (noPlace) (if (start >= log.first and start <= log.last) ent(start).uid else 0) else bkt.entry,
        mid: if (noPlace) placeNames(me.knownMbox) else bkt.mid, lists: if (noPlace) rowsAt(start) else bkt.lists,
        began: if (noPlace) beganStart(start) else bkt.began,
        look: if (noPlace) rsEntryAt(rsReadTo(start), start) else bkt.look,
        stretch: if (noPlace) Set() else bkt.stretch, marks: if (sign) bkt.marks else rsMarksAgain(start),
        owes: if (FAULT == "rewrite-drops-owed-gap") NONEOWED else bkt.owes,
      },
      nodes' = nodes.set(r,
        if (LEAD_LOOK == "gap-copy" and rsLooks) rsLimitRead(rsCountsRead(taken, start, looked, stale), stale)
        else taken),
      ghost' = {
        ...ghost, takeoverAt: env.now, looked: ghost.looked.union(looksAt(max2(start, log.first - 1))),
        gaps: if (FAULT == "no-gap" or noPlace) ghost.gaps
          else ghost.gaps.union(noList.map(s => (s, log.id, start + 1))),
        lookFrom: if (ghost.cut != Set() and bkt.plog == log.id) start else ghost.lookFrom,
        signLog: if (sign) log.id else ghost.signLog,

        namedUnsigned: ghost.namedUnsigned
          or (LEAD_LOOK == "gap-copy" and rsLooks and not(sign) and not(stale) and rsNamedTruth(start)),
        alerts: if (noPlace and lostPlace) ghost.alerts + 1 else ghost.alerts,
        pwt: if (noPlace) startWord else ghost.pwt,
        beganNew: if (noPlace) rowStands else ghost.beganNew,
        noGapDue: if (noPlace) ghost.noGapDue.union(rsg.rowsGone
          .filter(x => bkt.lists.get(x._1).write == 0 and rsNoGapDue(x._1, start)).map(x => x._2)) else ghost.noGapDue,
      },
      env' = if (bkt.owner == "") env else spend("takeover"),
      log' = log, mbox' = mbox, wire' = wire, keepRest,
    }





  def rsLateTimes(cs: Set[Copy]): Set[int] = rsNamedBy(cs).filter(x => rsNumberLost(x, false)).map(x => x._2)
  def rsLateLost(cs: Set[Copy]): bool = rsLooks and LEAD_LOOK == "gap-copy" and FAULT != "late-copy-uncompared"
    and bkt.plog == log.id and rsLateTimes(cs).exists(t => not(bkt.sign)
      or (rsByOwnCopy and FAULT != "stopped-slice-skips-late-copy" and (t < bkt.note or (rsByStart and bkt.note < 0))))
  action rsSignsLate(cs: Set[Copy]): bool = all {
    bkt' = { ...bkt, sign: true, note:
      rsEarliest(rsLateTimes(cs).union(if (bkt.sign and bkt.note >= 0) Set(bkt.note) else Set())) },
    ghost' = { ...ghost, signLog: log.id, signPlace: if (bkt.sign) ghost.signPlace else bkt.pseq },
    env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
  }


  def rsLateRead(me: Rep, cs: Set[Copy]): Rep =
    if (not(rsLooks) or LEAD_LOOK != "gap-copy"
      or Set("late-copy-not-read", "late-copy-uncompared", "next-look-from-own-reads").contains(FAULT)) me
    else
      val right = rsNamedBy(cs).filter(x => rsLogUid(x._1, false) > 0 and utime(rsLogUid(x._1, false)) == x._2)
        .map(x => (x._1, ent(x._1).uid))
      if (right == Set()) me else rsNamesAlso(me, right)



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
      not(me.paused), alive(me), me.idRead, me.role == "owner", seen != Set(),
      if (rsLateLost(seen)) rsSignsLate(seen)
      else setNode(r, rsLateRead(rsKeeps({
        ...me, key: ks, fpos: maxOf(seen.map(c => c.at)), mseen: max2(me.mseen, maxOf(seen.map(c => c.at))),
        dirty: me.dirty.union(SESSIONS.filter(s => ks.get(s) != me.key.get(s))),
      }, seen), seen)),
    }

  def followerDone(me: Rep): bool =
    env.now > me.funtil and not(mbox.copies.exists(c => c.at > me.fpos and c.st <= me.funtil and not(hidden(c))))

  def judgeable(me: Rep, t: str): bool = t != "A" or fresh(me.lk, me.lat)




  def rsBeforeGap(c: Copy, p: int): bool = not(timed) or p > log.last or utime(ent(p).uid) / SUB <= c.st


  def skipped(me: Rep, s: str, q: int): bool =
    val k = me.key.get(s)
    k.mlog == log.id and q <= k.mseq and (PROGRESS != "served-start" or not(rsStores) or k.muid > 0
      or copiesOf(s).exists(c => c.gapTo == k.mseq and c.gapLog == log.id and rsBeforeGap(c, q)))

  def rsSeen(me: Rep, s: str): Set[Copy] = copiesOf(s).filter(c =>
    c.at > me.tailFrom and c.at <= me.key.get(s).num and not(hidden(c)))

  def rsEntryOver(c: Copy, p: int): bool =
    c.gapTo > 0 and c.gapLog == log.id and c.gapFrom <= p and p <= c.gapTo
      and (not(rsStores) or not(Set("served-start", "own-copy", "by-start").contains(PROGRESS))
        or FAULT == "cover-by-number"
        or rsBeforeGap(c, p))






  def rsGapHolds(me: Rep, s: str, n: int): bool =
    val k = me.key.get(s)
    (FAULT == "copy-number-hides-age" and k.mlog == log.id and k.mseq >= n)
      or copiesOf(s).exists(c => c.gapTo >= n and c.gapLog == log.id and env.now < c.st + AGE71 and (
        (k.mlog == log.id and k.mseq == c.gapTo and k.muid == 0)
          or (FAULT != "gap-forgotten" and rsSeen(me, s).contains(c))))





  def rsNamesAt(c: Copy, p: int): bool = if (c.reason == RSNOCOPY)
      c.forLog == log.id and (c.gapTo == p or FAULT == "gap-id-without-message")
    else c.logId == log.id and c.seq == p
  def rsSaysMessage(c: Copy, p: int): bool = rsNamesAt(c, p) and (if (c.reason == RSNOCOPY)
      Set("gap-by-number", "gap-id-without-message").contains(FAULT) or utime(c.forUid) == utime(ent(p).uid)
    else stime(c) == utime(ent(p).uid))

  def rsNewestUpTo(s: str, n: int): Set[Copy] =
    val lower = copiesOf(s).filter(c => c.at <= n and c.at >= mbox.first and not(hidden(c)) and cLog(c) > 0)
    lower.filter(c => c.at == maxOf(lower.map(x => x.at)))









  def rsServedBefore(me: Rep, s: str, p: int): bool =
    val t = utime(ent(p).uid)
    (FAULT != "served-copy-settles-nothing"
      and rsSeen(me, s).exists(c => rsNamesOne(c)._2 == p and rsNamesOne(c)._3 == ent(p).uid))
      or (FAULT != "earlier-time-settles-nothing"
        and rsNewestUpTo(s, me.tailFrom).exists(c => cLog(c) != log.id and (
          if (FAULT == "earlier-copy-by-number") cSeq(c) >= p
          else if (c.gapTo == 0) stime(c) >= t
          else cSeq(c) >= p and (not(timed) or t / SUB <= c.st))))




  def rsAbsent(me: Rep, s: str, p: int): bool =
    LEAD_LOOK == "gap-copy" and not(me.placeless) and p >= log.first and p <= log.last and ent(p).kind == "msg"
      and skipped(me, s, p) and follows(me.lst.get(s)).contains(ent(p).topic)
      and (if (rsByOwnCopy and rsIsBehind(s) and FAULT != "pass-by-row-number") rsUnserved(me, s, p)
        else (p > (if (rsStores) me.took else bkt.pseq) or not(rsIsBehind(s)))
          and not(rsSeen(me, s).exists(c => rsNamesAt(c, p) or rsEntryOver(c, p))) and not(rsServedBefore(me, s, p))
          and (FAULT != "mailbox-ahead-row-trusted"
            or rsSeen(me, s).exists(c => rsForLog(c) == log.id and cSeq(c) >= p)))


  def rsReadBack(me: Rep, s: str): Set[Copy] =
    val mine = copiesOf(s).filter(c => c.at >= mbox.first and c.at <= me.key.get(s).num and not(hidden(c)))
    val ends = mine.filter(c => (c.gapTo == 0 or FAULT == "walk-ends-at-gap") and rsForLog(c) == log.id
      and cSeq(c) <= rsStartOf(s, me.took))
    mine.filter(c => c.at >= maxOf(ends.map(x => x.at)))





  def rsUnserved(me: Rep, s: str, p: int): bool =
    not(rsReadBack(me, s).exists(c => rsSaysMessage(c, p) or rsEntryOver(c, p)
        or (rsNamesOne(c)._2 == p and rsNamesOne(c)._3 == ent(p).uid)))
      and not(FAULT == "later-pass-by-row-number"
        and copiesOf(s).exists(c => c.at == me.key.get(s).num and c.st > ghost.takeoverAt))
      and not(FAULT == "pass-takes-short-cut"
        and rsNewestUpTo(s, me.tailFrom).exists(c => cLog(c) == log.id and cSeq(c) >= p))
  def rsCopyWrong(me: Rep, s: str, p: int): bool =
    val cs = rsSeen(me, s)
    not(cs.exists(c => rsEntryOver(c, p)))
      and cs.exists(c => rsNamesAt(c, p) and not(rsSaysMessage(c, p)))
      and not(cs.exists(c => rsSaysMessage(c, p)))
  def wants(me: Rep, s: str, q: int): bool =
    q <= log.last and q >= log.first and ent(q).kind == "msg" and not(skipped(me, s, q))
      and follows(me.lst.get(s)).contains(ent(q).topic) and judgeable(me, ent(q).topic)
      and visibleTo(ent(q).topic, me.lst.get(s).sees, me.lpriv)
  def rsNoCopyAt(q: int): bool = q >= log.first and q <= log.last and env.noCopy.contains(ent(q).uid)




  def rsNoCopySaid(me: Rep, s: str, p: int): bool = FAULT != "no-copy-told-twice"
    and rsReadBack(me, s).exists(c => rsNamesOne(c)._2 == p and utime(rsNamesOne(c)._3) == utime(ent(p).uid))
  def itemAt(q: int): Item = {
    logId: log.id, seq: q, uid: ent(q).uid, gapLog: 0, gapFrom: 0, gapTo: 0, topic: ent(q).topic, reason: "",
    forLog: 0, forUid: 0,
  }

























  def placeYoung: bool =
    val q = bkt.pseq
    val fromWrite = FAULT != "start-without-time" and bkt.pw >= 0 and log.first > q + 1 and env.now < bkt.pw + AGE71
    val fromTable = 0 < q and q < log.first and env.now < utime(ent(q).uid) / SUB + AGE71
    timed and present(bkt.plog) and (fromWrite or fromTable)

  def trueYoung: bool =
    val q = bkt.pseq
    timed and bkt.plog == log.id and (
      (ghost.pwt >= 0 and log.first > q + 1 and env.now < ghost.pwt + AGE71)
      or (0 < q and q < log.first and env.now < utime(ent(q).uid) / SUB + AGE71))



  def rsRowPlace: int =
    if (FAULT == "passed-by-start" and bkt.plog == log.id) rsFrom
    else if (bkt.plog != 0 or bkt.owner == "") placeStart else nodes.get(bkt.owner).placed



  def rsNewAt(s: str, p: int): bool =
    val e = ent(p)
    e.topic == "" and (not(e.ended) or FAULT == "end-counts-as-new") and e.built == 0 and e.ro == 0 and e.fw == p
      and (e.firstWrite == e.write or FAULT == "written-back-is-new")
      and (natsLast(s) == 0 or FAULT == "new-despite-mailbox")



  def rsNoGapDue(s: str, place: int): bool = listNum(s, place + 1) == 0
    and log.first.to(log.last).exists(q => rsListAt(s, q) and ent(q).before == 0)





  def rsPassedEntry(s: str, p: int, list: bool): int =
    val before = if (not(list)) 0 else if (FAULT == "began-predecessor-from-log") listNum(s, p) else ent(p).before
    if (rsStores and list and p <= rsRowPlace) p
    else if (list and before <= rsRowPlace) before else listNum(s, rsRowPlace + 1)




  def rsSinceBegan(s: str, p: int, list: bool): bool =
    val n = rsPassedEntry(s, p, list)
    val number = if (n == 0) 0
      else if (FAULT == "began-by-rests-on") ent(if (list) p else n).ro
      else if (FAULT == "began-by-first-seq") ent(if (list) p else n).fw else n
    val none = list and ent(p).before == 0 and (bkt.began._1 != log.id or FAULT == "none-before-counts-at-zero")
    not(list and rsNewAt(s, p)) and (n > 0 or none) and (FAULT == "every-missing-row-lost"
      or (if (bkt.began._1 == 0) FAULT != "began-missing"
        else if (bkt.began._1 < 0) FAULT != "began-unreadable"
        else (bkt.began._1 != log.id and FAULT != "began-across-log-identities") or number >= bkt.began._2))

  def rsRowLostAt(s: str, p: int, list: bool): int =
    val n = rsPassedEntry(s, p, list)
    if (n > 0) n else p

  def rsHoldsRow(me: Rep, s: str): bool =
    me.mine.get(s).write > 0 and me.knownLog == log.id and me.knownMbox == mbox.id

  def rsJustTold(s: str, word: str, n: int): bool =
    val c = copyAt(natsLast(s))
    c.sess == s and c.reason == word and c.gapTo == n
  def rsListAt(s: str, p: int): bool = p >= log.first and p <= log.last and ent(p).kind == "list" and ent(p).sess == s


  def rsRowWord(r: str, s: str): str =
    val me = nodes.get(r)
    val p = me.sc.get(s)
    val row = bkt.lists.get(s)
    val list = rsListAt(s, p)
    if (not(rsDuty) or me.role != "owner" or FAULT == "row-lost-untold") ""
    else if (row.write > 0 and FAULT != "row-lost-though-it-stands") {
      if (list and row.logId == log.id and ent(p).before <= row.seq and row.seq < p and ent(p).write != row.write
        and (ent(p).built != row.write or FAULT == "chain-gap-at-each-list")
        and not(rsJustTold(s, "list_chain_broken", p))) "list_chain_broken" else ""
    }
    else if (rsSinceBegan(s, p, list) and not(rsJustTold(s, "row_lost", rsRowLostAt(s, p, list)))
      and (not(rsHoldsRow(me, s)) or FAULT == "running-owner-writes-gap")) "row_lost" else ""

  def rsRowMissing(s: str): bool = rsDuty and bkt.lists.get(s).write == 0 and listNum(s, rsRowPlace + 1) > 0

  def rsRowOpen(r: str, s: str): bool =
    nodes.get(r).role == "owner" and rsRowMissing(s) and not(rsHoldsRow(nodes.get(r), s))


  action rsFanoutWrites(r: str, s: str, c: Copy, judged: RSJudge): bool =
    val me = nodes.get(r)
    val at = mbox.last + 1
    all {
      active(me), me.role == "owner", bkt.rev == me.rev, fanoutMayWrite, mbox.lead == mbox.last, not(mbox.full),
      me.pend.get(s).st == "idle", rsCompared(me),
      mbox' = { ...mbox, last: at, lead: at, copies: mbox.copies.union(Set(
        { ...c, at: at, sess: s, gen: ses.get(s).gen, st: env.now })) },
      nodes' = nodes.set(r, {
        ...me, namedLead: 0, key: me.key.set(s, { ...me.key.get(s), num: at }), dirty: me.dirty.union(Set(s)),
        mseen: at,
      }),
      rsg' = if (rsByStart) { ...judged, wrote: judged.wrote.union(Set((me.rev, at))) } else judged,
      env' = env, log' = log, bkt' = bkt, wire' = wire, ghost' = ghost,
      backup' = backup, rs' = rs, ses' = ses, priv' = priv,
    }
  action rsFanoutStores(r: str, s: str, c: Copy): bool = rsFanoutWrites(r, s, c, rsg)

  def rsEntryWith(r: str, s: str, word: str, n: int): Copy =
    { ...NOCOPY, prev: max2(nodes.get(r).key.get(s).num, natsLast(s)), gapTo: n, reason: word }


  def rsEntryCauses(s: str, word: str): Set[(str, str, int)] =
    val row = bkt.lists.get(s)
    if (word == "list_chain_broken") rsg.vanished.filter(v => v._1 == s and v._2 == log.id and v._3 >= row.seq)
      .map(v => (s, "list", 1000 * v._3 + v._4))
    else rsg.rowsGone.filter(x => x._1 == s).map(x => (s, "row", x._2))
      .union(if (row.write == 0 and (bkt.began._1 != log.id or ghost.beganNew)) Set((s, "began", bkt.bid)) else Set())


  action rsFanoutEntry(r: str, s: str, word: str, n: int): bool =
    val causes = rsEntryCauses(s, word)
    all {
      RSREASONS.contains(word), n > 0,
      rsFanoutWrites(r, s, rsEntryWith(r, s, word, n), {
        ...rsg, claimed: rsg.claimed.union(causes), uncaused: rsg.uncaused or causes.exclude(rsg.claimed) == Set(),
      }),
    }
  action rsRowGap(r: str, s: str): bool =
    val p = nodes.get(r).sc.get(s)
    val word = rsRowWord(r, s)
    all {
      word != "",
      rsFanoutEntry(r, s, word, if (word == "list_chain_broken") p else rsRowLostAt(s, p, rsListAt(s, p))),
    }


  action rsRowWritten(r: str, s: str, row: Row, key: Key, judged: RSJudge): bool =
    val me = nodes.get(r)
    val known = if (key.num > me.key.get(s).num) key else me.key.get(s)
    all {
      rsDuty, active(me), me.role == "owner", bkt.rev == me.rev, bkt.lists.get(s).write == 0, row.write > 0,
      rsCompared(me),
      bkt' = {
        ...bkt, lists: bkt.lists.set(s, row), keys: bkt.keys.set(s, key), krev: bkt.krev.set(s, bkt.krev.get(s) + 1),
      },
      nodes' = nodes.set(r, {
        ...me, namedLead: 0, key: me.key.set(s, known), krev: me.krev.set(s, bkt.krev.get(s) + 1),
        mine: me.mine.set(s, row),
        mineKey: me.mineKey.set(s, key), rowNum: me.rowNum.set(s, key.num),
        dirty: if (known == key) me.dirty.exclude(Set(s)) else me.dirty.union(Set(s)),
        refusedRows: me.refusedRows.exclude(Set(s)),
      }),
      rsg' = judged, env' = env, log' = log, mbox' = mbox, wire' = wire, ghost' = ghost,
      backup' = backup, rs' = rs, ses' = ses, priv' = priv,
    }



  action rsRowAnew(r: str, s: str): bool =
    val me = nodes.get(r)
    val refused = me.krev.get(s) != bkt.krev.get(s)
    val passed = listNum(s, rsRowPlace + 1)
    val n = if (passed > 0 or not(refused)) passed else listNum(s, me.sc.get(s))
    val c = copyAt(natsLast(s))
    val k = me.key.get(s)
    all {
      bkt.plog == log.id or bkt.plog == 0, n > 0, not(rsHoldsRow(me, s)), rsRowWord(r, s) == "",
      rsRowWritten(r, s, { logId: log.id, seq: n, write: ent(n).write },
        if (c.at <= k.num) k else markAt(k, s, c.at), rsg),
    }



  action rsRowRefused(r: str, s: str): bool =
    val me = nodes.get(r)
    all {
      rsDuty, active(me), me.role == "owner", bkt.rev == me.rev, me.mine.get(s).write > 0,
      bkt.lists.get(s).write == 0, me.krev.get(s) != bkt.krev.get(s), not(me.refusedRows.contains(s)),
      setNode(r, { ...me, refusedRows: me.refusedRows.union(Set(s)) }),
    }
  action rsRowRead(r: str, s: str): bool =
    val me = nodes.get(r)
    all {
      active(me), me.role == "owner", me.refusedRows.contains(s), me.krev.get(s) != bkt.krev.get(s),
      setNode(r, { ...me, krev: me.krev.set(s, bkt.krev.get(s)) }),
    }
  action rsRowAgain(r: str, s: str): bool =
    val me = nodes.get(r)
    all {
      me.refusedRows.contains(s), me.krev.get(s) == bkt.krev.get(s), rsHoldsRow(me, s),
      rsRowWritten(r, s, me.mine.get(s), me.mineKey.get(s), { ...rsg, rowsKept: rsg.rowsKept.union(
        rsg.rowsGone.filter(x => x._1 == s and x._4 == me.rev).map(x => x._2)) }),
    }


  def rsStoresRow(me: Rep, s: str, pos: int): bool = me.dirty.contains(s) or rowsAt(pos).get(s) != bkt.lists.get(s)
  def rsRowsStand(me: Rep, pos: int): bool = not(rsDuty) or SESSIONS.forall(s => not(rsStoresRow(me, s, pos))
    or (me.krev.get(s) == bkt.krev.get(s) and not(rsRowMissing(s))))


  action rsPlaceGone: bool = all {
    allowed("placeLoss"), bkt.plog != 0,
    bkt' = {
      ...bkt, m: 0, plog: 0, pseq: 0, pw: -1, hi: NOREC, pat: -1, logAt: -1, mid: 0, began: (0, 0), entry: 0,
      look: (0, 0), stretch: Set(),
    },
    env' = spend("placeLoss"), ghost' = { ...ghost, pwt: -1 },
    log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
  }

  action rsRowGone(s: str): bool = all {
    allowed("rowLoss"), bkt.lists.get(s).write > 0,
    bkt' = {
      ...bkt, lists: bkt.lists.set(s, NOROW), keys: bkt.keys.set(s, ZERO), krev: bkt.krev.set(s, bkt.krev.get(s) + 1),
    },
    rsg' = { ...rsg, rowsGone: rsg.rowsGone.union(Set((s, rsg.rowsGone.size() + 1, mbox.last, bkt.rev))) },
    env' = spend("rowLoss"), log' = log, mbox' = mbox, nodes' = nodes, wire' = wire,
    ghost' = {
      ...ghost, noGapDue: if (bkt.plog == 0 or not(rsNoGapDue(s, placeStart))) ghost.noGapDue
        else ghost.noGapDue.union(Set(rsg.rowsGone.size() + 1)),
    },
    backup' = backup, rs' = rs, ses' = ses, priv' = priv,
  }

  def rsReadTo(n: int): int -> int =
    if (rsLooks) log.first.to(min2(n, log.last)).mapBy(q => ent(q).uid) else Map()

  pure def rsEntryAt(read: int -> int, n: int): (int, int) = (n, if (read.keys().contains(n)) read.get(n) else 0)


  def rsReadAtStart(n: int): int -> int =
    val stands = rsReadTo(n)
    val u = if (n == bkt.pseq) bkt.entry else bkt.look._2
    if (bkt.plog != log.id) stands
    else if (rsStores) (if (u > 0) stands.put(n, u) else stands)
    else if (bkt.owner == "") (if (bkt.entry > 0) stands.put(n, bkt.entry) else stands)
    else if (not(nodes.get(bkt.owner).read.keys().contains(n))) stands
    else stands.put(n, nodes.get(bkt.owner).read.get(n))




  def rsStartTaken(n: int): (int, int) =
    if (rsStores and bkt.plog != log.id and bkt.look._2 > 0 and n == bkt.look._1) bkt.look
    else if (rsOwns and bkt.plog != log.id and rs.limit._1 == log.id and rs.limit._3 > 0 and n == log.high
      and FAULT != "start-time-from-log") (rs.limit._2, rs.limit._3)
    else rsEntryAt(rsReadAtStart(n), n)
  def rsReadNext(me: Rep, s: str, p: int): Rep =
    if (not(rsLooks) or p < log.first or p > log.last) me else rsGets(me, s, p, ent(p).uid)


  def rsGets(me: Rep, s: str, p: int, u: int): Rep =
    val seen = if (rsIsBehind(s)) { ...me, looked: false } else rsNotesRead(me, p, u)
    if (rsIsBehind(s) and FAULT == "pass-read-uncompared") seen else { ...seen, got: me.got.union(Set((p, u))) }
  pure def rsNotesRead(me: Rep, p: int, u: int): Rep =
    { ...me, looked: false, read: if (me.read.keys().contains(p)) me.read else me.read.put(p, u) }


  def rsReadOther(me: Rep, n: int): bool =
    me.read.keys().contains(n) and n >= log.first and (n > log.last or ent(n).uid != me.read.get(n))
  def rsPlaceTaken: bool =
    rsLooks and bkt.plog == log.id
      and (if (bkt.owner != "" and not(rsStores)) rsReadOther(nodes.get(bkt.owner), bkt.pseq)
      else bkt.entry > 0 and bkt.pseq >= log.first and (bkt.pseq > log.last or ent(bkt.pseq).uid != bkt.entry))


  def rsKept(old: Set[(int, int, int)], cs: Set[Copy]): Set[(int, int, int)] =
    if (not(KEPT_FORMS.contains(LEAD_LOOK))) Set()
    else
      val named = old.filter(x => x._1 == log.id)
        .union(cs.filter(c => c.seq > 0 and c.logId == log.id).map(c => (c.logId, c.seq, stime(c))))
      val h = maxOf(named.map(x => x._2))
      named.filter(x => x._2 == h)

  def rsKeeps(me: Rep, cs: Set[Copy]): Rep =
    val news = rsKept(me.kept, cs.filter(c => not(me.read.keys().contains(c.seq)) or me.read.get(c.seq) != c.uid))
    if (LEAD_LOOK == "top-copy-once" or news == me.kept) me else { ...me, kept: news, looked: false }


  def rsKeptOther(me: Rep): bool = FAULT != "look-drops-kept" and me.kept.exists(x =>
    x._1 == log.id and x._2 > bkt.pseq and endLost(Set(), { ...NOREC, logId: x._1, seq: x._2, t: x._3 }))












  def rsYoungLead: bool = env.now < log.lead.since + MIN
  def rsLookTakes(me: Rep): Set[(int, int)] =
    val place = rsEntryAt(me.read, bkt.pseq)
    val other = me.goodLead != log.lead.id or (LEAD_LOOK == "minute" and rsYoungLead)
    val top = max2(me.start._1, maxOf(me.named.map(x => x._1)))
    val low = PROGRESS == "young-start" and me.youngStart
    if (LEAD_LOOK == "off") Set(place)
    else if (not(other) or LEAD_LOOK == "no-numbers") Set(place, rsEntryAt(me.read, maxOf(me.read.keys())))
    else if (FAULT == "own-read-below-skipped")
      me.named.union(Set(me.start)).filter(x => x._1 == top).union(Set(place))
        .union(me.got.filter(x => x._1 > top or (low and x._1 <= me.start._1)))
    else if (FAULT == "look-leaves-start-out")
      me.named.union(me.got).filter(x => x._1 > me.start._1).union(Set(place))
    else me.named.filter(x => x._1 >= me.start._1).union(Set(place, me.start))
      .union(me.got.filter(x => low or x._1 > me.start._1))

  def rsNotThere(x: (int, int)): bool =
    x._2 > 0 and x._1 >= log.first and (x._1 > log.last or ent(x._1).uid != x._2)


  def rsSignsOld(named: Set[(int, int)]): bool = named.exists(x => rsNotThere(x)
    and rsg.oldRead.contains((log.id, x._1, x._2))
    and rsg.renamed.exists(v => v._2 == log.id and ghost.cutNums.contains((v._1, x._1, x._2))))
  def rsNotesSign(named: Set[(int, int)]): RSJudge =
    if (rsSignsOld(named)) { ...rsg, oldSign: rsg.oldSign.union(Set(log.id)) } else rsg



  def rsUnsaid(me: Rep): bool = Set("own-copy", "gap-copy").contains(LEAD_LOOK)
    and bkt.plog == log.id and SESSIONS.exists(s =>
    me.read.keys().exists(n => n > rsFrom and n < me.sc.get(s) and n >= log.first and not(rsReadOther(me, n))
      and ent(n).kind == "msg" and follows(listAt(s, n)).contains(ent(n).topic)
      and visibleTo(ent(n).topic, listAt(s, n).sees, me.lpriv)
      and (if (LEAD_LOOK == "gap-copy") rsCopyWrong(me, s, n) else not(copiesOf(s).exists(c =>
        if (c.gapTo > 0) c.gapLog == log.id and c.gapFrom <= n and n <= c.gapTo
        else c.logId == log.id and c.seq == n and stime(c) == utime(ent(n).uid))))))

  def rsWrongTimes(me: Rep, s: str): Set[int] = rsSeen(me, s).filter(c =>
    rsForLog(c) == log.id and cSeq(c) > rsFrom and cSeq(c) >= log.first and cSeq(c) <= log.last
      and rsNamesOne(c)._3 > 0 and rsCopyWrong(me, s, cSeq(c)) and not(rsSaysMessage(c, cSeq(c))))
    .map(c => utime(rsNamesOne(c)._3))


  def rsLookMisses(me: Rep, cs: Set[Copy], again: bool): Set[int] =
    rsLookTakes(me).union(if (rsOwns and not(rsByStart)) me.stretch else Set())
      .filter(x => rsNotThere(x)).map(x => utime(x._2))
      .union(SESSIONS.fold(Set(), (a, s) => a.union(rsWrongTimes(me, s))))
      .union(if (again) rsNamedMisses(rsFrom, cs, false) else Set())

  def rsNewestGot(me: Rep): (int, int) =
    val read = me.got.union(Set(me.start, rsEntryAt(me.read, maxOf(me.read.keys()))))
    val newest = maxOf(read.map(x => x._1))
    read.filter(x => x._1 == newest).fold((newest, 0), (a, x) => if (x._2 > a._2) x else a)


  def rsServedTo(me: Rep, s: str): int =
    val seen = rsSeen(me, s)
    max2(me.took + 1, me.sc.get(s)).to(log.last).filter(n => n >= log.first and ent(n).kind == "msg"
        and follows(listAt(s, n)).contains(ent(n).topic) and visibleTo(ent(n).topic, listAt(s, n).sees, me.lpriv)
        and (skipped(me, s, n) or bkt.marks.get(s) >= n)
        and not(seen.exists(c => rsSaysMessage(c, n) or rsEntryOver(c, n))))
      .fold(log.last, (a, n) => min2(a, n - 1))







  def rsSettledTo(me: Rep, s: str): int =
    val passedTo = bkt.marks.get(s)
    val sent = me.pend.get(s).items
    val counts = sent.indices().exists(i => not(rsOpenItem(sent[i])) and
      FAULT == (if (sent[i].reason == RSNOCOPY) "unanswered-gap-counts" else "unanswered-copy-counts"))
    val nextAt = me.sc.get(s) + (if (counts) 1 else 0)
    if (passedTo < 0) nextAt - 1
    else if (FAULT == "start-waits-for-marks") max2(me.took, passedTo)
    else if (PROGRESS == "served-start") rsServedTo(me, s)
    else if (passedTo <= me.took or nextAt > passedTo or FAULT == "mark-above-start-counts") log.last
    else me.took


  def rsOwnPlace(me: Rep): int = SESSIONS.fold(log.last, (a, s) => min2(a, rsSettledTo(me, s)))
  def rsStartNow(me: Rep): (int, int) =
    val newest = rsNewestGot(me)
    val own = rsOwnPlace(me)
    if (not(rsOwns) or own >= newest._1 or FAULT == "start-past-owed") newest else rsEntryAt(me.read, own)


  def rsSumFirst(me: Rep): bool = rsOwns and me.stretch != Set() and not(rsYoungLead)


  def rsRecordGone(me: Rep): bool = rsStoredLost(false)
    or (not(rsByStart) and me.stretch.exists(x => rsNotThere(x)))


  def rsGoodLookDue(me: Rep): bool = LEAD_LOOK == "gap-copy" and not(rsYoungLead)
    and (not(rsOwns) or (bkt.plog == log.id and not(rsSumFirst(me))))
    and (me.goodLead != log.lead.id or (rsOwns and rsStartNow(me)._1 > me.storedStart._1))
  action rsLookAgain(r: str): bool =
    val me = nodes.get(r)
    val again = not(rsCompared(me))
    val cs = if (Set("no-tail-read", "look-without-later-copies").contains(FAULT)) Set() else rsTailCopies(me.placeless)
    val unplaced = bkt.plog != log.id
    val sumFirst = rsSumFirst(me)
    val lost = (FAULT == "sign-after-key-value" and rsg.renamed.exists(v => v._2 == log.id))
      or (if (unplaced) rsLimitLost(false)
        else (if (sumFirst) rsRecordGone(me) else rsLookTakes(me).exists(x => rsNotThere(x)) or rsUnsaid(me)
            or rsKeptOther(me) or rsNamedPassed(me))
          or (again and rsNamedLost(rsFrom, cs, false)))
    val counted = if (again) rsCountsRead(me, rsFrom, cs, false) else me
    val right = if (unplaced) rsLimitRead(counted, false) else counted
    val found = lost and FAULT != "place-without-look"





    val young = OLD_LEAD_FORMS.contains(LEAD_LOOK) and rsYoungLead
    val early = sumFirst or (unplaced and rsOwns and FAULT != "start-set-before-first-place")
    val good = (unplaced and not(rsStores)) or not(young or early) or FAULT == "start-in-first-minute"
    val start = if (good) rsNewestGot(right) else right.start
    all {
      rsLooks, active(me), me.role == "owner",
      lost or again or rsGoodLookDue(me) or (not(sumFirst) and (not(me.looked) or not(rsFirstPlaceCompared(me)))),
      bkt' = if (not(found)) bkt else { ...bkt, sign: true,
        note: rsEarliest(if (not(unplaced)) rsLookMisses(me, cs, again)
          else if (rs.limit._3 > 0) Set(utime(rs.limit._3)) else Set()) },
      ghost' = if (found) { ...ghost, signLog: log.id, signPlace: bkt.pseq } else ghost,
      nodes' = nodes.set(r, if (found) me else {
        ...right, looked: true, goodLead: if (young or early) 0 else log.lead.id, lookLead: log.lead.id, start: start,
        storedStart: if (good) rsStartNow(right) else right.storedStart,
        got: if (good) Set() else right.got, named: right.named.filter(x => x._1 >= start._1),
        youngStart: right.youngStart and not(good), namedLead: if (me.namedLead == 0) 0 else log.lead.id,
      }),
      rsg' = if (found and not(unplaced)) rsNotesSign(rsLookTakes(me)) else rsg,
      env' = env, log' = log, mbox' = mbox, wire' = wire, backup' = backup, rs' = rs, ses' = ses, priv' = priv,
    }



  action rsLooksStale(r: str): bool =
    val me = nodes.get(r)
    val again = not(rsCompared(me))
    val cs = rsTailCopies(me.placeless)
    val counted = if (again) rsCountsRead(me, rsFrom, cs, true) else me
    val takes = rsLookTakes(me)
    all {
      rsLooks, LEAD_LOOK == "gap-copy", active(me), me.role == "owner", env.now < log.lead.since + OLDLEAD,
      not(me.looked) or again or not(rsFirstPlaceCompared(me)), not(again and rsNamedLost(rsFrom, cs, true)),
      if (bkt.plog != log.id) rsLimitLost(false) and not(rsLimitLost(true))
      else takes.exists(x => rsNotThere(x)) and takes.forall(x => not(rsNotThere(x)) or rsHeldBefore(x))
        and takes.forall(x => takes.forall(y => x._1 != y._1 or x._2 == y._2 or x._2 == 0 or y._2 == 0))
        and not(rsUnsaid(me)),
      setNode(r, {
        ...(if (bkt.plog != log.id) rsLimitRead(counted, true) else counted), looked: true, goodLead: 0,
        lookLead: log.lead.id, namedLead: if (me.namedLead == 0) 0 else log.lead.id,
      }),
    }







  def rsSumRead(me: Rep): bool = me.stretch != Set()
    and max2(me.took + 1, log.first).to(bkt.pseq).forall(n => me.read.keys().contains(n))
  def rsSumStands(me: Rep): bool = me.stretch.forall(x => x._1 < log.first
    or (me.read.keys().contains(x._1) and me.read.get(x._1) == x._2))










  def rsListEnded(me: Rep): bool = rsByStart and me.stretch != Set() and log.first > bkt.look._1 + 1





  def rsOwnGap(me: Rep, s: str, c: Copy): bool = rsg.wrote.contains((me.rev, c.at)) and c.at <= me.key.get(s).num
  def rsOpenFound(me: Rep, s: str, c: Copy): bool = rsOpenGap(c) and c.forLog == log.id and c.at >= mbox.first
    and not(hidden(c)) and (rsOwnGap(me, s, c)
      or (FAULT != "open-gap-not-sought" and copiesOf(s).forall(x => x.gapTo > 0 or x.at < c.at)))

  def rsSinceStands(me: Rep, s: str): bool = copiesOf(s).exists(c => rsOpenFound(me, s, c)
    and (c.forUid == bkt.look._2 or (rsOwnGap(me, s, c) and c.forUid < bkt.look._2)))
    or (FAULT == "numbered-gap-spares" and rsGapHolds(me, s, log.first - 1))

  def rsMarkTook(me: Rep, s: str): bool =
    rsIsBehind(s) and (bkt.owes.get(s).by == me.rev or FAULT == "any-mark-stands-in")
  def rsSinceDue(me: Rep, s: str): bool = rsListEnded(me) and not(rsMarkTook(me, s))
    and not(Set("ended-sum-tells-nobody", "ended-sum-never-done").contains(FAULT)) and not(rsSinceStands(me, s))


  def rsMarkOwes(me: Rep, s: str): bool =
    val o = bkt.owes.get(s)
    rsIsBehind(s) and o.since >= 0
      and not(copiesOf(s).exists(c => rsOpenFound(me, s, c) and c.at > o.after and c.forUid <= o.since))


  def rsGapSince(me: Rep, s: str): int =
    if (not(rsMarkOwes(me, s))) bkt.look._2
    else if (rsSinceDue(me, s)) min2(bkt.look._2, bkt.owes.get(s).since) else bkt.owes.get(s).since

  def rsSinceOut(me: Rep, s: str): bool =
    val sent = me.pend.get(s).items
    sent.indices().exists(i => rsOpenItem(sent[i]))
  def rsSinceNext(me: Rep, s: str): bool =
    (rsSinceDue(me, s) or rsMarkOwes(me, s)) and me.pend.get(s).st == "idle"



  def rsSinceTold(me: Rep, s: str): bool = rsMarkTook(me, s)
    or (if (rsSinceOut(me, s)) FAULT == "sent-gap-counts" else not(rsSinceDue(me, s)))



  action rsTellsSince(r: str, s: str): bool =
    val me = compared(nodes.get(r), s)
    val num = me.key.get(s).num
    val items = [{
      logId: 0, seq: 0, uid: 0, gapLog: 0, gapFrom: 0, gapTo: max2(1, bkt.look._1), topic: "", reason: "stood_still",
      forLog: log.id, forUid: rsGapSince(nodes.get(r), s),
    }]
    all {
      rsSinceNext(nodes.get(r), s), bkt.plog == log.id, active(me), me.role == "owner", bkt.rev == me.rev,
      if (me.owe.contains(s)) missingRowGap(r, s)
      else all {
        rsCompared(me), fanoutMayWrite,
        nodes' = nodes.set(r, { ...me, pend: me.pend.set(s, {
          st: "out", wid: env.wid + 1, items: items, cond: num, prev: num, gen: ses.get(s).gen, cend: me.end, named: 0,
          since: -1, mfl: me.mseen,
        }) }),
        wire' = wire.union(Set({
          wid: env.wid + 1, rep: r, conn: me.conn, sess: s, items: items, gen: ses.get(s).gen, cond: num, prev: num,
          sentAt: -1, stage: "client",
        })),
        env' = { ...env, wid: env.wid + 1 },
        log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
      },
    }
  def rsSumDue(me: Rep): bool =
    if (rsListEnded(me)) FAULT != "ended-sum-never-done" and SESSIONS.forall(s => rsSinceTold(me, s))
    else rsSumRead(me) and (rsSumStands(me)
      or (not(rsYoungLead) and SESSIONS.forall(s => me.pend.get(s).st == "idle")))
  action rsSumCompared(r: str): bool =
    val me = nodes.get(r)
    val gone = me.stretch.filter(x => rsNotThere(x))
    val cs = rsTailCopies(false)
    val right = rsListEnded(me) or rsSumStands(me)
    val sign = not(right) and (gone != Set() or rsStoredLost(false) or rsNamedLost(startAt, cs, false))
    val dated = if (rsByStart) Set() else gone.map(x => utime(x._2))
    all {
      active(me), me.role == "owner", bkt.owner == r, bkt.rev == me.rev, bkt.plog == log.id, rsSumDue(me),
      bkt' = if (sign) { ...bkt, sign: true, note:
          rsEarliest(dated.union(rsPlaceTimes).union(rsNamedMisses(startAt, cs, false))) }
        else if (right) bkt else { ...bkt, marks: rsMarksAgain(startAt) },
      ghost' = if (sign) { ...ghost, signLog: log.id, signPlace: bkt.pseq } else ghost,
      rsg' = if (sign) rsNotesSign(me.stretch) else rsg,
      nodes' = if (sign) nodes else nodes.set(r, if (right or FAULT == "no-restart-after-sum")
          { ...me, stretch: Set() }
        else rsLimitRead(rsCountsRead(owning(me, me.rev, true), startAt, cs, false), false)),
      env' = env, log' = log, mbox' = mbox, wire' = wire, backup' = backup, rs' = rs, ses' = ses, priv' = priv,
    }







  def rsOldFits(me: Rep, s: str, p: int, u: int): bool =
    rsIsBehind(s) or skipped(me, s, p) or not(me.read.keys().contains(p)) or me.read.get(p) == u
  def rsOldComes(me: Rep, s: str): bool =
    val p = me.sc.get(s)
    rsLooks and log.lead.lost.keys().contains(p) and env.now < log.lead.since + OLDLEAD and bkt.plog == log.id
      and me.inHand.get(s) == NOLIST and rsOldFits(me, s, p, log.lead.lost.get(p).uid)
  action rsNotesOld(r: str, s: str, me: Rep, p: int, u: int): bool = all {
    nodes' = nodes.set(r, me),
    rsg' = { ...rsg, oldRead: rsg.oldRead.union(Set((log.id, p, u))), oldInPass: rsg.oldInPass or rsIsBehind(s) },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, wire' = wire, ghost' = ghost, backup' = backup, rs' = rs,
    ses' = ses, priv' = priv,
  }


  action rsReceivesOld(r: str, s: str): bool =
    val me = nodes.get(r)
    val p = me.sc.get(s)
    val e = log.lead.lost.get(p)
    all {
      active(me), me.role == "owner", me.pend.get(s).st == "idle", rsOldComes(me, s),
      rsNotesOld(r, s, { ...(if (FAULT == "counts-when-handled") me else rsGets(me, s, p, e.uid)),
        inHand: me.inHand.set(s, e) }, p, e.uid),
    }
  action rsReadsOld(r: str, s: str): bool =
    val me = nodes.get(r)
    val p = me.sc.get(s)
    val waits = me.inHand.get(s) != NOLIST
    val e = if (waits) me.inHand.get(s) else log.lead.lost.get(p)
    all {
      active(me), me.role == "owner", me.pend.get(s).st == "idle", waits or rsOldComes(me, s),
      rsNotesOld(r, s, { ...(if (waits and FAULT != "counts-when-handled") me else rsGets(me, s, p, e.uid)),
        sc: me.sc.set(s, p + 1), inHand: me.inHand.set(s, NOLIST),
        lst: if (e.kind == "list" and e.sess == s) me.lst.set(s, e) else me.lst }, p, e.uid),
    }






  action rsWritesMark(r: str, s: str, n: int): bool =
    val me = nodes.get(r)
    all {
      rsLooks, active(me), me.role == "owner", bkt.owner == r, bkt.rev == me.rev, bkt.plog == log.id, rsCompared(me),
      me.pend.get(s).st == "idle", not(me.dirty.contains(s)), me.inHand.get(s) == NOLIST, not(rsMarkOwes(me, s)),
      bkt' = { ...bkt, marks: bkt.marks.set(s, n), owes: bkt.owes.set(s, NOOWES) },
      nodes' = nodes.set(r, { ...me, namedLead: 0 }),
      log' = log, mbox' = mbox, wire' = wire, ghost' = ghost, backup' = backup, rs' = rs, ses' = ses, priv' = priv,
    }
  action rsFallsBehind(r: str, s: str): bool = all {
    allowed("behind"), SESSIONS.forall(x => not(rsIsBehind(x))), nodes.get(r).sc.get(s) - 1 == bkt.pseq,
    rsWritesMark(r, s, nodes.get(r).sc.get(s) - 1), env' = spend("behind"), rsg' = { ...rsg, marked: true },
  }

  action rsMarkMoves(r: str, s: str): bool =
    val done = nodes.get(r).sc.get(s) - 1
    all {
      rsIsBehind(s), if (rsOwns) done != bkt.marks.get(s) else done > bkt.marks.get(s),
      FAULT != "mark-waits-for-pass" or done > nodes.get(r).took, rsWritesMark(r, s, done), env' = env, rsg' = rsg,
    }
  action rsMarkEnds(r: str, s: str): bool = all {
    rsIsBehind(s), nodes.get(r).sc.get(s) > bkt.pseq, rsWritesMark(r, s, -1), env' = env, rsg' = rsg,
  }




  def rsMarkMayTake(me: Rep, s: str): bool =
    rsSinceOut(me, s) and rsListEnded(me) and not(rsMarkTook(me, s)) and FAULT != "refused-gap-holds-place"
      and me.pend.get(s).st != "check" and not(wire.exists(w => w.wid == me.pend.get(s).wid and w.stage == "client"))
      and SESSIONS.forall(x => x == s or not(rsIsBehind(x)))
  action rsMarkTakes(r: str, s: str): bool =
    val me = nodes.get(r)
    val had = bkt.owes.get(s).since
    all {
      rsMarkMayTake(me, s), active(me), me.role == "owner", bkt.owner == r, bkt.rev == me.rev, bkt.plog == log.id,
      rsCompared(me), fanoutMayWrite,
      bkt' = {
        ...bkt, marks: bkt.marks.set(s, if (rsIsBehind(s)) bkt.marks.get(s) else bkt.look._1),
        owes: bkt.owes.set(s, {
          since: if (FAULT == "refused-gap-forgotten") -1 else if (had < 0) me.pend.get(s).items[0].forUid
            else min2(had, me.pend.get(s).items[0].forUid),
          after: mbox.last, by: me.rev,
        }),
      },
      nodes' = nodes.set(r, { ...me, namedLead: 0, pend: me.pend.set(s, IDLE) }), rsg' = { ...rsg, marked: true },
      env' = env, log' = log, mbox' = mbox, wire' = wire, ghost' = ghost, backup' = backup, rs' = rs, ses' = ses,
      priv' = priv,
    }
  def rsMayPlace(me: Rep): bool = not(rsLooks) or FAULT == "place-before-look"
    or (me.looked and not(rsUnsaid(me)) and rsFirstPlaceCompared(me) and me.stretch == Set())
  action handle(r: str, s: str, batch: bool): bool =
    val p = nodes.get(r).sc.get(s)
    val me0 = rsReadNext(nodes.get(r), s, p)
    val me = compared(me0, s)
    val e = ent(p)
    val k0 = me.key.get(s)
    val atZero = FAULT == "first-list-starts-at-zero" and bkt.keys.get(s) == ZERO and isFirstList(e)
    val below = p < log.first
    val known = me.lst.get(s) != NOLIST
    val look = below and not(known) and FAULT != "look-only-at-start"
    val rule = listRule(s, log.first - 1)
    val owed = not(below) and p <= me.gto.get(s)
    val absent = rsAbsent(me, s, p)
    val copyless = not(below) and not(owed) and rsNoCopyAt(p) and wants(me, s, p)
    val unsaid = (copyless and FAULT != "no-copy-silent" and not(rsNoCopySaid(me, s, p)))
      or (not(below) and not(owed) and absent and judgeable(me, e.topic)
        and visibleTo(e.topic, me.lst.get(s).sees, me.lpriv) and FAULT != "gap-silent")
    val gapTo = if (look) max2(log.first - 1, rule._2)
      else if (below) log.first - 1 else if (unsaid) p else me.gto.get(s)
    val found = look and rule._1 != NOLIST and FAULT != "gap-known-only"
    val placeSign = timed and below and placeYoung and FAULT != "first-number-decides"




    val aged = not(rsStores) or (rsByStart and FAULT != "age-by-log-place")
      or log.first - 1 > (if (rsIsBehind(s)) bkt.marks.get(s) else placeStart)
    val heldBack = if (rsByStart and not(owed)) rsGapHolds(me, s, gapTo) else k0.mlog == log.id and k0.mseq >= gapTo
    val gap = unsaid or (((timed and below and aged and (known or found)) or owed)
      and (FAULT == "gap-all-again" or not(heldBack)))
    val named = FAULT == "gap-names-message"
    val gi = {
      logId: if (named) log.id else 0, seq: if (named) gapTo else 0, uid: 0,
      gapLog: if (unsaid) 0 else log.id,
      gapFrom: if (unsaid or (rsByStart and not(owed))) p else if (k0.mlog == log.id) max2(p, k0.mseq + 1) else p,
      gapTo: gapTo, topic: "", forLog: if (unsaid) log.id else 0, forUid: if (unsaid) e.uid else 0,
      reason: if (unsaid) RSNOCOPY else if (owed or (look and rule._2 > 0)) "list_missing" else "stood_still",
    }
    val two = not(gap) and MODE == "batch" and batch and wants(me, s, p + 1) and not(env.bad.contains(p + 1))
      and not(rsNoCopyAt(p + 1))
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
      rsRowWord(r, s) == "", not(rsRowOpen(r, s)),
      active(me), me.role == "owner", me.pend.get(s).st == "idle", p <= log.last,
      not(me.owe.contains(s)), me.inHand.get(s) == NOLIST, not(rsMarkOwes(me, s)),
      not(env.bad.contains(p)) or FAULT == "pass-unreadable",
      below or owed or env.bad.contains(p) or e.kind != "msg" or (skipped(me, s, p) and not(absent))
        or not(follows(me.lst.get(s)).contains(e.topic)) or judgeable(me, e.topic),
      if (placeSign) all {
        bkt' = { ...bkt, sign: true, note: rsEarliest(if (rsStores) Set(utime(bkt.entry)) else rsPlaceTimes) },
        ghost' = { ...ghost, signLog: log.id, signPlace: bkt.pseq },
        env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
      }
      else if (gap) all {
        nodes' = nodes.set(r, {
          ...me, pend: me.pend.set(s, pd), sc: if (FAULT == "gap-place-first") me.sc.set(s, gapTo + 1) else me.sc,
          lst: if (look) me.lst.set(s, rule._1) else me.lst,
        }),
        wire' = wire.union(Set(w)),
        env' = { ...env, wid: env.wid + 1 },
        log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, rs' = rs, ses' = ses, priv' = priv,
        rsg' = { ...rsg, uncaused: rsg.uncaused
          or not(if (unsaid) rsNoCopyUpTo(s, k0.num, p) else entryCaused(s, gi)),
          agedOver: if (not(rsByStart) or gi.reason != "stood_still") rsg.agedOver
            else rsg.agedOver.union(copiesOf(s).filter(c => c.gapTo == 0 and cLog(c) == log.id and cSeq(c) >= gapTo
              and not(rsg.wrote.contains((me.rev, c.at)))).map(c => (s, gapTo, c.at))) },
        ghost' = if (below and trueYoung) { ...ghost, young: ghost.young.union(Set((s, log.id))) } else ghost,
      }
      else if (below)
        setNode(r, { ...me0, lst: if (look) me0.lst.set(s, rule._1) else me0.lst, sc: me0.sc.set(s, log.first) })
      else if (env.bad.contains(p)) setNode(r, { ...me0, sc: me0.sc.set(s, p + 1) })




      else if (e.kind == "list" and e.sess == s)
        val onward = { ...me0, lst: me0.lst.set(s, e), sc: me0.sc.set(s, p + 1) }
        val renewed = {
          ...onward, dirty: me0.dirty.union(Set(s)),
          key: me0.key.set(s, rsUnderLog(
            { ...me0.key.get(s), num: if (atZero) 0 else me0.key.get(s).num, e: e.uid }, e)),
        }

        val newer = rsStores and (p + 1).to(log.last).exists(q => ent(q).uid == me0.key.get(s).e)
        setNode(r, if (rsDuty or newer) onward else if (atZero) leaveCmp(renewed, s) else renewed)
      else if (e.kind == "list" or not(follows(me0.lst.get(s)).contains(e.topic))
        or (FAULT == "copied-judged-before-b" and skipped(me0, s, p)))
        setNode(r, { ...me0, sc: me0.sc.set(s, p + 1) })
      else if (not(visibleTo(e.topic, me0.lst.get(s).sees, me0.lpriv)))
        setNode(r, { ...me0, sc: me0.sc.set(s, p + 1) })



      else if (copyless or (FAULT != "copied-judged-before-b" and skipped(me, s, p)))
        setNode(r, { ...me, sc: me.sc.set(s, p + 1) })
      else all {
        nodes' = nodes.set(r, { ...(if (two) rsReadNext(me, s, p + 1) else me), pend: me.pend.set(s, pd) }),
        wire' = wire.union(Set(w)),
        env' = { ...env, wid: env.wid + 1 },
        log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
      },
    }



  action push(w: Write): bool =
    val me = nodes.get(w.rep)
    all {
      w.stage == "client", not(me.paused), canSend(me), w.conn == me.conn or FAULT == "client-resend", rsCompared(me),
      wire' = wire.exclude(Set(w)).union(Set({ ...w, conn: me.conn, stage: "hub", sentAt: env.now })),
      nodes' = nodes.set(w.rep, { ...me, namedLead: 0 }),
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
    }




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
        setNode(r, { ...me, pend: me.pend.set(s, IDLE),
          sc: if (LEAD_LOOK != "gap-copy" and itLog(lastIt) == log.id) me.sc.set(s, itSeq(lastIt) + 1) else me.sc })
      else all {
        nodes' = nodes.set(r, { ...me, pend: me.pend.set(s, { ...pd, st: "out", wid: env.wid + 1, cend: me.end }) }),
        wire' = wire.union(Set(w)),
        env' = { ...env, wid: env.wid + 1 },
        log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
      },
    }







  action resolve(r: str, s: str): bool =
    val me = nodes.get(r)
    val pd = me.pend.get(s)
    val ks = headerRaise(me.key, me.mseen, true, true)
    val lastItem = pd.items[pd.items.length() - 1]
    val done = ks.get(s).mlog == itLog(lastItem) and ks.get(s).mseq >= itSeq(lastItem)
    val follow = FAULT != "follower-stops-at-read" and pd.cend + MARGIN > me.funtil

    val late = mbox.copies.filter(c => c.at > me.fpos and not(hidden(c)))
    all {
      FAULT != "resend-only", active(me), me.role == "owner",
      pd.st == "lost" or (pd.st == "out" and not(wire.exists(x => x.wid == pd.wid and x.stage == "client"))),
      if (rsLateLost(late)) rsSignsLate(late)
      else setNode(r, rsLateRead(rsKeeps({
        ...me, key: ks, mseen: max2(me.mseen, mbox.last),
        dirty: me.dirty.union(SESSIONS.filter(x => ks.get(x) != me.key.get(x))),
        sc: if (rsForgets(lastItem) or (LEAD_LOOK != "gap-copy" and done and itLog(lastItem) == log.id))
          me.sc.set(s, itSeq(lastItem) + 1) else me.sc,
        pend: me.pend.set(s,


          if (done or pd.st == "lost" or LEAD_LOOK == "gap-copy") IDLE
          else { ...pd, st: "retry", cond: ks.get(s).num, prev: ks.get(s).num }),
        fpos: if (follow) max2(me.fpos, mbox.last) else me.fpos,
        funtil: if (follow) pd.cend + MARGIN else me.funtil,
      }, mbox.copies.filter(c => c.at > me.mseen and not(hidden(c)))), late)),
    }






  def passed(n: int): Set[Copy] = mbox.copies.filter(c =>
    c.at > bkt.m and c.at <= n and c.seq > 0 and present(c.logId) and not(mbox.lost.contains(c.at)))
  def recBase: MRec = if (present(bkt.hi.logId)) bkt.hi
    else { ...NOREC, at: if (FAULT == "named-at-cleared") -1 else bkt.hi.at }
  def hiAfter(n: int): MRec =
    val cs = passed(n)
    val h = maxOf(cs.map(c => c.seq))
    val newest = copyAt(maxOf(cs.filter(c => c.seq == h).map(c => c.at)))
    val named = mbox.copies.filter(c => c.at > bkt.m and c.at <= n and c.gapTo == 0
      and env.stored.keys().contains(c.uid)).map(c => env.stored.get(c.uid) / SUB)
    val at = named.fold(recBase.at, (x, y) => max2(x, y))
    if (FAULT == "end-mark-stale") bkt.hi
    else if (cs == Set() or h < recBase.seq or (h == recBase.seq and FAULT != "end-mark-keeps-one"))
      { ...recBase, at: at }
    else { logId: log.id, seq: h, t: stime(newest), at: at }



  def twoIds(n: int): bool =
    val cs = passed(n)
    FAULT != "end-mark-keeps-one" and cs.exists(c =>
      (recBase.seq > 0 and c.seq == recBase.seq and stime(c) != recBase.t)
        or cs.exists(d => d.seq == c.seq and stime(d) != stime(c)))


  action signAtM(n: int): bool =
    val cs = passed(n)
    val rec = if (recBase.seq > 0) Set((recBase.seq, recBase.t)) else Set()
    val named = cs.map(c => (c.seq, stime(c))).union(rec)
    val two = named.filter(x => named.exists(y => x._1 == y._1 and x._2 != y._2)).map(x => x._2)
    all {
      bkt' = { ...bkt, sign: true, note: if (LEAD_LOOK == "gap-copy") rsEarliest(two) else bkt.note }, nodes' = nodes,
      ghost' = { ...ghost, signLog: log.id },
    }




  def placeWord(pos: int): int =
    if (FAULT == "time-at-first-start") (if (pos == bkt.pseq and bkt.plog == log.id) bkt.pw else -1)
    else if (pos == log.last) env.now else -1




  def rsBelowPlace(n: int, pos: int): int =
    if (LEAD_LOOK != "gap-copy" or Set("mailbox-ahead", "mailbox-ahead-row-trusted").contains(FAULT)) n
    else mbox.copies.fold(n, (a, c) =>
      if (c.at > bkt.m and c.at <= n and rsForLog(c) == log.id and cSeq(c) > pos) min2(a, c.at - 1) else a)


  val rsMailboxPlaceKept: bool =
    val place = if (bkt.plog == log.id) rsFrom else 0
    mbox.copies.forall(c => c.at <= bkt.m implies (rsForLog(c) != log.id or cSeq(c) <= place))



  action writeKeys(r: str): bool =
    val me = nodes.get(r)
    val pos = SESSIONS.fold(log.last + 1, (m, s) => min2(m, me.sc.get(s))) - 1
    val mNext = rsBelowPlace(me.mseen, pos)
    all {
      MODE == "batch", active(me), me.role == "owner", rsMayPlace(me), rsCompared(me),
      me.dirty != Set() or pos != bkt.pseq or mNext != bkt.m or bkt.plog != log.id,
      rsRowsStand(me, pos),
      if (bkt.rev != me.rev and FAULT != "keys-without-owner-key") all { refusedOnOwner(r, me), ghost' = ghost }
      else if (twoIds(mNext)) signAtM(mNext)
      else all {
        bkt' = {
          ...bkt, keys: SESSIONS.mapBy(s => if (me.dirty.contains(s)) me.key.get(s) else bkt.keys.get(s)), m: mNext,
          hi: hiAfter(mNext), plog: log.id, pseq: pos, pw: placeWord(pos), pat: placeTime(env.now),
          logAt: placeLogAt(pos), mid: placeNames(me.knownMbox), lists: rowsAt(pos), began: beganAt(pos),
          gone: bkt.gone.exclude(me.dirty), entry: placeEntry(me, pos), look: rsStartWith(me, pos),
          stretch: rsStretchTo(me, pos),
        },
        nodes' = nodes.set(r, {
          ...me, dirty: Set(), placed: pos, looked: false, namedLead: 0,
          rowNum: SESSIONS.mapBy(s => if (me.dirty.contains(s)) me.key.get(s).num else me.rowNum.get(s)),
          mine: if (not(rsDuty)) me.mine
            else SESSIONS.mapBy(s => if (rsStoresRow(me, s, pos)) rowsAt(pos).get(s) else me.mine.get(s)),
          mineKey: if (not(rsDuty)) me.mineKey
            else SESSIONS.mapBy(s => if (rsStoresRow(me, s, pos)) me.key.get(s) else me.mineKey.get(s)),
        }),
        ghost' = {
          ...ghost, pwt: if (pos == log.last) env.now else -1, beganNew: ghost.beganNew or beganUnknown,
          placeShown: ghost.placeShown or rsReadOther(me, pos),
          rowsHeld: if (allowed("rowBack")) SESSIONS.mapBy(s =>
            if (me.dirty.contains(s)) ghost.rowsHeld.get(s).union(Set(me.key.get(s))) else ghost.rowsHeld.get(s))
            else ghost.rowsHeld,
        },
      },
      env' = env, log' = log, mbox' = mbox, wire' = wire, keepRest,
    }

  action refusedOnOwner(r: str, me: Rep): bool = all {
    bkt' = bkt,
    nodes' = nodes.set(r, if (bkt.owner != r) { ...me, role: "standby", pend: SESSIONS.mapBy(s => IDLE) } else me),
  }


  action rsFormerLearns(r: str): bool = all {
    nodes.get(r).role == "owner", r != bkt.owner, not(nodes.get(r).paused),
    refusedOnOwner(r, nodes.get(r)),
    env' = env, log' = log, mbox' = mbox, wire' = wire, ghost' = ghost, keepRest,
  }


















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
    val taken = not(ok) and own and bkt.owner == r and (current or adopt) and k.e != kept.e
    all {
      MODE != "batch", active(me), me.role == "owner", me.dirty.contains(s), not(rsRowMissing(s)),
      not(me.owe.contains(s)), rsCompared(me),
      if (ok) all {
        bkt' = {
          ...bkt, keys: bkt.keys.set(s, me.key.get(s)), krev: if (own) bkt.krev.set(s, nrev) else bkt.krev,
          gone: bkt.gone.exclude(Set(s)),
        },
        nodes' = nodes.set(r, {
          ...me, namedLead: 0, dirty: me.dirty.exclude(Set(s)), krev: if (own) me.krev.set(s, nrev) else me.krev,
          mineKey: if (rsDuty) me.mineKey.set(s, me.key.get(s)) else me.mineKey,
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
        { ...ghost, rowsHeld: ghost.rowsHeld.set(s, ghost.rowsHeld.get(s).union(Set(me.key.get(s)))) }
        else if (taken) { ...ghost, taken: ghost.taken.union(Set((r, s))) } else ghost,
    }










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








  action missingRowGap(r: str, s: str): bool =
    val me = compared(nodes.get(r), s)
    val n = natsLast(s)
    val c = readAt(n)
    val k0 = me.key.get(s)
    val k = if (FAULT != "row-lost-keeps-mark" and n > k0.num and c != NOCOPY)
      markAt(k0, s, n) else k0
    val a = mbox.last + 1
    val g = { ...NOCOPY, at: a, sess: s, gen: ses.get(s).gen, prev: if (FAULT == "gap-names-none") 0 else n,
      st: env.now, gapTo: 1, reason: "row_lost", alone: not(copiesOf(s).exists(x => x.at >= mbox.first)) }
    all {
      active(me), me.role == "owner", me.owe.contains(s), me.pend.get(s).st == "idle", rsCompared(me),
      not(mbox.full), mbox.lead == mbox.last, not(indexLost(s)),
      mbox' = { ...mbox, last: a, copies: mbox.copies.union(Set(g)), lead: a },
      nodes' = nodes.set(r, {
        ...me, namedLead: 0, owe: me.owe.exclude(Set(s)), key: me.key.set(s, { ...k, num: a, e: me.lst.get(s).uid }),
        dirty: me.dirty.union(Set(s)), mseen: max2(me.mseen, a),
      }),
      env' = env, log' = log, bkt' = bkt, wire' = wire, keepRest,
      ghost' = if (nodes.get(r).cmp.contains(s)) ghost else { ...ghost, runGaps: ghost.runGaps.union(Set((r, s))) },
    }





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






  def mPos(me: Rep): int =
    val a = if (FAULT == "m-before-row") NOEND else me.dirty.fold(NOEND, (acc, s) => mbox.copies.fold(acc, (x, c) =>
      if (c.sess == s and c.at > me.rowNum.get(s) and c.at <= me.key.get(s).num) min2(x, c.at - 1) else x))
    val b = if (FAULT == "m-past-unanswered") NOEND else SESSIONS.fold(NOEND, (acc, s) =>
      if (me.pend.get(s).st != "idle") min2(acc, me.pend.get(s).mfl) else acc)
    val c = if (FAULT == "m-past-tail-read" or followerDone(me)) NOEND else me.fpos
    rsBelowPlace(min2(me.mseen, min2(a, min2(b, c))), if (bkt.plog == log.id) rsFrom else 0)
  action writeM(r: str): bool =
    val me = nodes.get(r)
    val pos = mPos(me)
    all {
      MODE != "batch", active(me), me.role == "owner", pos > bkt.m, rsCompared(me),
      if (bkt.rev != me.rev) all { refusedOnOwner(r, me), ghost' = ghost }
      else if (twoIds(pos)) signAtM(pos)
      else all {
        bkt' = { ...bkt, m: pos, hi: hiAfter(pos), mid: placeNames(me.knownMbox) },
        nodes' = nodes.set(r, { ...me, namedLead: 0 }), ghost' = ghost,
      },
      env' = env, log' = log, mbox' = mbox, wire' = wire, keepRest,
    }





  def placePos(me: Rep): int =
    val pos = SESSIONS.filter(s => not(rsIsBehind(s))).fold(log.last + 1, (m, s) =>
      min2(m, if (me.dirty.contains(s) and FAULT != "place-before-row") placeStart + 1 else me.sc.get(s))) - 1
    if (rsStores and bkt.plog == log.id) max2(bkt.pseq, pos) else pos



  def rsStartWith(me: Rep, pos: int): (int, int) =
    val asPlace = FAULT == "start-kept-as-place" and me.rev > 1
    if (not(rsStores) or me.storedStart._1 > pos or asPlace) (pos, placeEntry(me, pos)) else me.storedStart


  def rsStretchTo(me: Rep, pos: int): Set[(int, int)] = if (not(rsSums)) Set()
    else me.read.keys().filter(n => rsStartWith(me, pos)._1 < n and n <= pos).map(n => (n, me.read.get(n)))

  def rsPlaceMoves(me: Rep): bool = placePos(me) != bkt.pseq or bkt.plog != log.id
    or (rsStores and me.stretch == Set() and rsStartWith(me, placePos(me)) != bkt.look)
  action writePlace(r: str): bool =
    val me = nodes.get(r)
    val pos = placePos(me)
    all {
      MODE != "batch", active(me), me.role == "owner", rsPlaceMoves(me), rsMayPlace(me),
      rsCompared(me),
      SESSIONS.forall(s => rowsAt(pos).get(s) == bkt.lists.get(s) or not(rsRowMissing(s))),
      if (bkt.rev == me.rev or FAULT == "place-no-owner") all {
        bkt' = {
          ...bkt, plog: log.id, pseq: pos, pw: placeWord(pos), pat: placeTime(env.now), logAt: placeLogAt(pos),
          mid: placeNames(me.knownMbox), lists: rowsAt(pos), began: beganAt(pos), entry: placeEntry(me, pos),
          look: rsStartWith(me, pos), stretch: rsStretchTo(me, pos),
        },
        rsg' = { ...rsg, placeOwes: rsg.placeOwes.union(rsPlaceOwes(me, pos)) },
        nodes' = if (not(rsDuty)) nodes.set(r, { ...me, looked: false, namedLead: 0 }) else nodes.set(r, {
          ...me, placed: pos, looked: false, namedLead: 0,
          mine: SESSIONS.mapBy(s =>
            if (rowsAt(pos).get(s) != bkt.lists.get(s)) rowsAt(pos).get(s) else me.mine.get(s)),
          mineKey: SESSIONS.mapBy(s =>
            if (rowsAt(pos).get(s) != bkt.lists.get(s)) bkt.keys.get(s) else me.mineKey.get(s)),
        }),
        ghost' = {
          ...ghost, pwt: if (pos == log.last) env.now else -1, beganNew: ghost.beganNew or beganUnknown,
          placeShown: ghost.placeShown or rsReadOther(me, pos),
        },
      }
      else all { refusedOnOwner(r, me), ghost' = ghost, rsg' = rsg },
      env' = env, log' = log, mbox' = mbox, wire' = wire, backup' = backup, rs' = rs, ses' = ses, priv' = priv,
    }



  action valuePlaceFor(young: bool): bool =
    val place = nodes.get("r1").sc.get("s1") - 1
    val look = if (young) bkt.look else (place, ent(place).uid)
    all {
      bkt' = { ...bkt, pseq: place, entry: ent(place).uid, logAt: placeLogAt(place), look: look,
        stretch: (look._1 + 1).to(place).map(n => (n, ent(n).uid)) },
      env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }
  action valuePlacePastS2: bool = valuePlaceFor(false)
  action valuePlaceYoung: bool = valuePlaceFor(true)




  action sessionEnds(s: str): bool = all {
    bkt' = { ...bkt, keys: bkt.keys.set(s, ZERO), krev: bkt.krev.set(s, bkt.krev.get(s) + 1) },
    env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }





  action barrier(r: str): bool =
    val me = nodes.get(r)
    all {
      active(me), me.role == "owner", closed, not(priv.counted), env.now >= priv.closedAt + WAIT,
      FAULT == "no-barrier" or not(wire.exists(w => w.stage == "taken")),
      FAULT == "no-barrier" or not(mbox.full),
      mbox' = if (FAULT == "no-barrier") mbox else { ...mbox, last: mbox.last + 1, lead: mbox.last + 1 },
      priv' = { ...priv, counted: true },
      env' = env, log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
      backup' = backup, rs' = rs, rsg' = rsg, ses' = ses,
    }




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

  pure def condFrom(l: int): int = if (FAULT == "zero-on-named") 0 else l



  def onRefusal(me: Rep, w: Write, last: int): Rep =
    val s = w.sess
    if (FAULT == "refusal-done") { ...me, sc: me.sc.set(s, itSeq(w.items[w.items.length() - 1]) + 1), pend: me.pend.set(s, IDLE) }
    else { ...me, pend: me.pend.set(s, { ...me.pend.get(s), st: "check", named: last, since: -1 }) }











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
    val foreign = c != NOCOPY and (c.sess != s
      or (not(upper) and not(ownGap) and (cLog(c) != k0.mlog or cSeq(c) != k0.mseq)))
    val lost = foreign or (notYet and mbox.lead == mbox.last and pd.since >= 0 and env.now >= pd.since + MIN)
    val cl = copyAt(last)
    val k = if (FAULT == "gap-loses-copy-floor") markKey(k0, last, cl.gapTo > 0, cLog(cl), cSeq(cl), cUid(cl))
      else markAt(k0, s, last)
    val same = FAULT == "no-log-id" or cLog(c) == itLog(lastItem)
    val emptyAsDamage = FAULT == "empty-as-damage" and not(upper) and last == 0
    val nxt =
      if (lost) { ...me, pend: me.pend.set(s, { ...pd, st: "loss" }) }
      else if (notYet) { ...me, pend: me.pend.set(s, { ...pd, since: if (pd.since < 0) env.now else pd.since }) }
      else if (upper)
        if (LEAD_LOOK == "gap-copy") {


          ...me, key: me.key.set(s, if (gone or damaged) { ...k0, num: last } else k), pend: me.pend.set(s, IDLE),
          dirty: me.dirty.union(Set(s)),
          sc: if (FAULT == "floor-by-number" and not(gone or damaged) and lastItem.gapTo == 0 and same
            and cSeq(c) >= itSeq(lastItem)) me.sc.set(s, itSeq(lastItem) + 1) else me.sc,
        }
        else if (gone or damaged) retried(me, s, pd.items, condFrom(last), last, pd.gen, { ...k0, num: last })
        else if (same and cSeq(c) >= itSeq(lastItem))
          { ...me, key: me.key.set(s, k), sc: me.sc.set(s, itSeq(lastItem) + 1), pend: me.pend.set(s, IDLE), dirty: me.dirty.union(Set(s)) }
        else if (n == 2 and same and cSeq(c) >= itSeq(pd.items[0])) retried(me, s, [lastItem], condFrom(last), last, pd.gen, k)
        else retried(me, s, pd.items, condFrom(last), last, pd.gen, k)
      else if (emptyAsDamage) retried(me, s, pd.items, pd.cond, pd.prev, pd.gen, k0)
      else if (gone or damaged) retried(me, s, pd.items, condFrom(last), own, pd.gen, k0)
      else retried(me, s, pd.items, own, own, pd.gen, k0)
    all {
      active(me), me.role == "owner", pd.st == "check", nxt != me,
      nodes' = nodes.set(r, rsKeeps(nxt, Set(c))),
      ghost' =
        if (not(upper) and damaged and not(lost) and not(emptyAsDamage)) { ...ghost, alerts: ghost.alerts + 1 } else ghost,
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, wire' = wire, keepRest,
    }






  def rsGapDone(me: Rep, s: str, n: int): Rep = { ...me, sc: me.sc.set(s, n + 1), pend: me.pend.set(s, IDLE) }
  pure def rsForgets(it: Item): bool = FAULT == "unanswered-gap-forgotten" and it.reason == RSNOCOPY
  def onNoNumber(me: Rep, w: Write, full: bool): Rep =
    val s = w.sess
    if (rsForgets(w.items[0])) rsGapDone(me, s, w.items[0].gapTo) else
    if (full and FAULT == "full-for-good") { ...me, sc: me.sc.set(s, itSeq(w.items[w.items.length() - 1]) + 1), pend: me.pend.set(s, IDLE) }
    else retried(me, s, w.items, w.cond, w.prev, w.gen, me.key.get(s))



  pure def copiesFrom(w: Write, items: List[Item], prev: int, base: int, now: int): Set[Copy] =
    items.indices().map(i => {
      at: base + 1 + i, sess: w.sess, gen: w.gen, logId: items[i].logId, seq: items[i].seq, uid: items[i].uid,
      prev: if (i == 0 or FAULT == "batch-names-before") prev else DIRECT, st: now,
      gapLog: items[i].gapLog, gapFrom: items[i].gapFrom, gapTo: items[i].gapTo, topic: items[i].topic,
      reason: items[i].reason, forLog: items[i].forLog, forUid: items[i].forUid, alone: false,
    })



  def isRepeat(s: str, it: Item): bool = copiesOf(s).exists(c => c.uid == it.uid and c.logId >= it.logId)

  def withCopies(g: Ghost, s: str, gen: int, items: List[Item]): Ghost =
    val its = items.select(it => it.gapTo == 0)
    val us = uids(items)
    val fs = g.firstSeen.get((s, mbox.id))
    val seeNot = not(ses.get(s).sees.contains("P"))
    {
      ...g,
      firstSeen: g.firstSeen.set((s, mbox.id), us.foldl(fs, (l, u) => if (has(l, u)) l else l.append(u))),
      repeats: g.repeats.union(its.indices().filter(i => isRepeat(s, its[i]) or us.indices().exists(j => j < i and us[j] == us[i]))
        .map(i => (s, mbox.id, us[i]))),
      lateStores: g.lateStores.union(us.indices().filter(i =>
        ses.get(s).gen == gen and g.topic.get(us[i]) == "A" and priv.counted and seeNot).map(i => (s, us[i]))),
    }


  def livePushes(w: Write, items: List[Item]): Set[Text] =
    items.indices().filter(i => items[i].gapTo == 0)
      .map(i => { sess: w.sess, uid: items[i].uid, sgen: w.gen, sentAt: env.now, stage: "first" })
  pure def uids(items: List[Item]): List[int] = items.foldl([], (l, it) => if (it.gapTo > 0) l else l.append(it.uid))
  def batchInFlight: bool = wire.exists(x => x.stage == "rest")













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
          key: me.key.set(s, rsKeepsTime(markKey(me.key.get(s), base + n, lastIt.gapTo > 0, itLog(lastIt),
            itSeq(lastIt), itUid(lastIt)), lastIt.forUid)),

          sc: if (rsOpenItem(lastIt)) me.sc else me.sc.set(s, itSeq(lastIt) + 1),
          pend: me.pend.set(s, IDLE), dirty: me.dirty.union(Set(s)),
          mseen: max2(me.mseen, base + n),
        })
        else if (ok or idxErr) nodes.set(w.rep, onNoNumber(me, w, ok))
        else nodes.set(w.rep, onRefusal(me, w, last)),

      ghost' = {
        ...g0,
        refused:
          if (not(hears) or (ok and not(stores)) or idxErr or noNum) ghost.refused
          else ghost.refused.set(rk, if (stores) 0 else ghost.refused.get(rk) + 1),
      },
      env' = if (noNum) spend("landNoNum") else if (answered) env else spend("lost"),
      log' = log, bkt' = bkt, backup' = backup, ses' = ses, priv' = priv,
      rs' = if (stores and not(interlope)) { ...rs, texts: rs.texts.union(livePushes(w, stored)) } else rs,

      rsg' = if (rsByStart and stores and not(interlope))
        { ...rsg, copyOwes: rsg.copyOwes.union(rsOwedBy(news.map(c => rsNamesOne(c)))),
          wrote: rsg.wrote.union(news.map(c => (nodes.get(w.rep).rev, c.at))) } else rsg,
    }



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
          ...me, sc: me.sc.set(s, it.seq + 1),
          key: me.key.set(s, { ...me.key.get(s), num: base + 1, mlog: it.logId, mseq: it.seq, muid: it.uid }),
          pend: me.pend.set(s, IDLE), dirty: me.dirty.union(Set(s)), mseen: max2(me.mseen, base + 1),
        }),
      ghost' = if (q == Set()) g1 else
        val fs = g1.firstSeen.get((s, mbox.id))
        val u = qw.items[0].uid
        { ...g1, repeats: if (has(fs, u)) g1.repeats.union(Set((s, mbox.id, u))) else g1.repeats,
          firstSeen: if (has(fs, u)) g1.firstSeen else g1.firstSeen.set((s, mbox.id), fs.append(u)) },
      env' = env, log' = log, bkt' = bkt, backup' = backup, ses' = ses, priv' = priv,
      rs' = { ...rs, texts: rs.texts.union(livePushes(x, x.items)).union(if (q == Set()) Set() else livePushes(qw, qw.items)) },
      rsg' = rsg,
    }




  pure def rsSession(p: str): str =
    if (p == "s1a" or p == "s1b") "s1" else if (p == "s3a" or p == "s3b") "s3" else "s2"
  pure val RSPROGRAMS: Set[str] = Set("s1a", "s1b", "s2a", "s2b", "s3a", "s3b")
    .filter(p => SESSIONS.contains(rsSession(p)))
  pure val RSVERBS = Set("mail", "receipt")

  pure val RSCALLS: Set[str] = RSVERBS.union(Set("list"))
  pure val RSSLOTS: Set[(str, str, str)] = tuples(REPLICAS, RSPROGRAMS, RSCALLS)

  pure val RSJOBS: Set[(str, str)] = tuples(REPLICAS, RSPROGRAMS.union(SESSIONS))


  pure val RSPAGE = 2
  pure val RSGIVEN_PAGE: int = 1

  pure val RSRANGE_LIMIT = 256
  pure val RSGAP_LIMIT = 32


  pure val APART = 19

  pure val RSRETRY = 1000

  pure val RSTAKEUP: int = 1

  pure val RSTOOHIGH: int = 1000000


  pure val RSPAGEKEPT: int = 3
  pure val RSNOREADING: RSReading = {
    stage: "", replica: "", program: "", requestId: 0, sess: "", mailboxId: 0, after: 0, list: Set(), missed: Set(),
    sweeps: 0, put: Set(), held: 0, bad: Set(), asked: Set(), none: Set(), page: Set(), losses: Set(), until: -1,
  }
  pure val NOLISTED: RSListed = { seq: 0, entry: NOLIST }
  pure val NOWRITING: RSWriting = {
    why: "", logId: 0, entry: NOLIST, after: 0, above: 0, noted: true, since: 0, takenUp: -1,
  }
  pure val NOWHOLE: RSWhole = { on: false, above: 0, every: false, since: 0 }
  pure val NOASK: RSListAsk = {
    start: false, whole: false, ends: false, base: RSNOLIST, add: Set(), remove: Set(), lastWrite: -1,
  }
  pure def rsCopyAt(x: RSListed): RSListCopy = {
    rev: 1, recordsId: 1, logId: 1, newest: x, before: NOLISTED, writing: NOWRITING, lastCount: 0, whole: NOWHOLE,
  }
  pure val RSZERO: RSPlace = { seq: 0, logId: 0, logSeq: 0 }
  pure val RSHANDLED: RSHandled = { logId: 0, logSeq: 0, messageId: 0 }
  pure val RSGIVEN: RSGiven = { mailboxId: 0, givenAt: 0, since: 0, next: 0, to: 0, requestId: 0 }
  pure val RSNOLIST: RSListId = { logId: 0, seq: 0, write: 0 }
  pure val RSREQUEST: RSRequest = {
    requestId: 0, session: "", context: 0, connection: 0, sees: Set(), mailboxId: 0, logId: 0,
    after: Map(), reach: 0, places: Map(), handled: RSHANDLED, gaps: Set(), givenAgain: Set(), ask: NOASK,
  }
  pure val RSANSWER: RSAnswer = {
    requestId: 0, status: "", mailboxId: 0, logId: 0, context: 0, copies: [], through: Map(), places: Map(),
    gaps: Set(), givenAgain: [], hostHandled: RSHANDLED, more: false, retryAfterMs: 0, gapsFull: false,
    list: NOLISTED, stay: 0, lastWrite: -1,
  }
  pure val RSCALL: RSCall = {
    stage: "idle", request: RSREQUEST, publication: 0, replicaConnection: 0, mailboxId: 0, logId: 0,
    snapshots: Map(), proposals: Map(), todo: Set(), answer: RSANSWER,
  }
  pure val RSROUND: RSRound = { takers: Set(), awaited: true }
  pure val NOLOGIN: RSLogin = {
    connection: 0, since: 0, end: 0, late: 0, knownEnd: false, own: false, shared: false,
  }
  pure def rsRecordAt(bid: int): RSRecord = {
    rev: 1, recordsId: 1, mailboxId: 1, logId: 1, fanoutId: bid, context: 1,
    place: RSZERO, othersPlace: RSZERO, handled: RSHANDLED, gaps: Set(),
    notedLost: [], givenAgain: RSGIVEN, lastGivenId: 0, replaced: Set(), unfinished: Set(), maybeUpTo: 0,
  }
  pure val RSLISTJOB: RSListJob = {
    stage: "idle", session: "", connection: 0, renews: false, copy: rsCopyAt(NOLISTED), next: rsCopyAt(NOLISTED),
    record: rsRecordAt(0), cause: ("", 0), owns: 0, change: false, landed: NOLISTED, refused: false, dropped: false,
    noted: false, baseNoted: false, wholeNoted: false, gaps: Set(), status: "", list: NOLISTED,
    was: { owns: 0, change: false, dropped: false }, recordRev: 0, seenLog: 0, seenRecords: 0,
    seenMbox: 0, full: false, mark: ("", 0),
  }

  pure def rsHostWith(l: int, x: RSListed): RSHost = {
    base: rsNamed(l, x), topics: x.entry.topics, stay: x.entry.stay, agent: x.entry.topics, wholeStay: -1,
  }


  pure def rsProgramAt(p: str, c: int, g: int, sv: Set[str], h: RSHost): RSProgram = {
    session: rsSession(p), connection: c, context: g, sees: sv, up: true, firstPage: false,
    waits: RSCALLS.mapBy(v => 0), mailboxId: 0, logId: 0, places: Map(), gaps: Set(), given: Set(),
    full: Set(), saved: Set(), passed: RSNOLIST, said: Map(), host: h, lastWrite: -1,
  }
  pure def rsReplicaAt(on: bool): RSReplica = {
    up: on, paused: false, connection: if (on) 1 else 0, since: 0, end: if (on) LIFE else 0, late: 0, knownEnd: on,
    own: false, shared: on, leaving: NOLOGIN, privateKnown: on, privateAt: 0, privateClosed: false, synced: on,
  }

  pure def rsFirstList(ents: int -> Entry, s: str): RSListed =
    ents.keys().filter(q => ents.get(q).sess == s).fold(NOLISTED, (x, q) => { seq: q, entry: ents.get(q) })
  pure val RSNOPLACE: Bucket = {
    rev: 0, owner: "", keys: SESSIONS.mapBy(s => ZERO), krev: SESSIONS.mapBy(s => 0), m: 0, plog: 0, pseq: 0, pw: -1,
    sign: false, hi: NOREC, bid: 0, pat: -1, logAt: -1, mid: 0, lists: SESSIONS.mapBy(s => NOROW),
    began: (0, 0), gone: Set(), entry: 0, note: -1, marks: NOMARKS, owes: NONEOWED, look: (0, 0),
    stretch: Set(),
  }
  pure def rsStart0(on: bool, ents: int -> Entry): ReadServiceState = {
    records: SESSIONS.mapBy(s => rsRecordAt(if (FAULT == "bid-after-list") 0 else 1)),
    programs: RSPROGRAMS.mapBy(p => rsProgramAt(p, 1, 1, if (rsSession(p) == "s1") Set("P") else Set(),
      rsHostWith(1, rsFirstList(ents, rsSession(p))))),
    replicas: REPLICAS.mapBy(r => rsReplicaAt(on)),
    calls: RSSLOTS.mapBy(k => RSCALL), pending: Set(), outbox: Set(),
    rounds: SESSIONS.mapBy(s => RSROUND), beats: Set(),
    lists: RSJOBS.mapBy(k => RSLISTJOB), texts: Set(),
    mailboxRecovery: { before: 0, through: 0, at: 0, ready: true, drawn: true, draws: 1, keptAt: -1 },
    logRecovery: { before: 0, through: 0, at: 0, ready: true, drawn: true, draws: 1, keptAt: -1 },
    copies: SESSIONS.mapBy(s => rsCopyAt(rsFirstList(ents, s))), sends: Set(), stays: SESSIONS.mapBy(s => 0),
    presence: SESSIONS.mapBy(s => 0),
    recordsId: 1, recordsSeen: 0, versions: [], oldPlace: { on: false, place: RSNOPLACE },
    other: { plog: 1, pseq: 0, logAt: -1 }, cutTo: -1, limit: NOLIMIT, keyBack: 0, streamFrom: 1,
    silent: Set(),
    reading: RSNOREADING, nextRequestId: 1, nextPublication: 1, nextGapId: 1,
    last: { replica: "", program: "", verb: "", request: RSREQUEST, answer: RSANSWER },
  }
  pure val RSJUDGE0: RSJudge = {
    backward: false, wrongContext: false, earlyOwn: false, stranded: false, expiredUntold: false, lossUntold: false,
    leaked: false, givenMoved: false, lostGap: false, losses: Set(), confirmed: Set(),
    wrongStart: false, wrongThrough: false, entryUntold: false, doubled: false, kept: Set(), taken: Set(),
    reusedId: false, rangeLost: false, refusedWrite: false, wrongClip: false, readerBack: false,
    covered: Set(), toldAgain: Set(), handovers: Set(), usedIds: Set(), hostMiss: false, told: Set(),
    wrongCause: false, drawn: Set(), toldTwice: false,
    wrongPair: false,
    wrongFull: false, wrongCut: false, wrongEnd: false, wrongGiven: false, tells: Map(), beatTells: Map(),
    wrongAt: false, oldestLost: Set(), heard: [], placeAtLoss: -1,
    answered: Set(), vanished: Set(), lostMail: Set(), untoldBase: false, wholeLost: false, savedAlone: false,
    stopped: Set(), lateStart: false, wrongNext: false,
    rowsGone: Set(), rowsKept: Set(), claimed: Set(), uncaused: false, readOut: Set(), skipped: false, hasty: false,
    wholeSent: Set(), undone: false, signed: Set(), listFirst: false, signedIdle: false,
    recut: -1, baseLost: Set(), dealt: 0, lookUntold: false,
    keyOwes: Set(), needless: false, readOwes: Set(), renamed: Set(), oldRead: Set(), oldSign: Set(),
    oldInPass: false, marked: false, placeOwes: Set(), copyOwes: Set(), agedOver: Set(), wrote: Set(),
    lostAbove: Set(),
  }



  pure def rsOpenGap(c: Copy): bool = c.gapTo > 0 and c.gapLog == 0 and c.reason == "stood_still"
  def rsOpenTells(c: Copy, id: int, u: int): bool = rsOpenGap(c) and c.forLog == id
    and (c.forUid == 0 or utime(c.forUid) / SUB <= utime(u) / SUB) and utime(u) / SUB <= c.st

  pure def rsNoNumber(c: Copy): bool = c.gapTo > 0 and c.gapLog == 0


  pure def rsPlaceOf(c: Copy): RSPlace =
    if (rsNoNumber(c)) { seq: c.at, logId: 0, logSeq: 0 } else { seq: c.at, logId: cLog(c), logSeq: cSeq(c) }


  pure def rsPlaceAfter(p: RSPlace, c: Copy): RSPlace =
    if (not(rsNoNumber(c))) rsPlaceOf(c)
    else if (FAULT == "place-takes-entry-number") { seq: c.at, logId: 0, logSeq: c.gapTo }
    else { ...p, seq: c.at }
  pure def rsHigher(a: RSPlace, b: RSPlace): RSPlace = if (b.seq > a.seq) b else a
  pure def rsLater(a: RSHandled, b: RSHandled, current: int): RSHandled =
    if (b.messageId == 0) a
    else if (a.messageId == 0 or (b.logId == a.logId and b.logSeq > a.logSeq)
      or (b.logId == current and a.logId != current)) b else a


  pure def rsGapNumber(tells: int -> RSTold, gs: Set[RSGap]): int =
    gs.fold(0, (n, g) => max2(n, maxOf(tells.get(g.gapId).causes.filter(c => c._1 == "list").map(c => c._2))))
  pure def rsGapTime(tells: int -> RSTold, gs: Set[RSGap]): int =
    gs.filter(g => tells.get(g.gapId).causes.exists(c => c._1 == "fanout")).fold(-1, (n, g) => max2(n, g.noted))
  pure def rsGapAck(g: RSGap): RSGapAck = { session: g.session, gapId: g.gapId }

  pure def rsEnds(q: RSRequest, g: RSGap): bool =
    if (FAULT == "receipt-checks-session") q.gaps.contains(rsGapAck(g)) else q.gaps.exists(x => x.gapId == g.gapId)
  pure def rsTexts(a: RSAnswer): Set[RSCopy] =
    a.copies.indices().map(i => a.copies[i]).union(a.givenAgain.indices().map(i => a.givenAgain[i]))


  action rsKeepStores: bool = all {
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    wire' = wire, ses' = ses, priv' = priv,
  }
  action rsKeepCore: bool = all { rsKeepStores, ghost' = ghost }




  def rsServed: bool = REPLICAS.exists(r => rs.replicas.get(r).connection > 0)
  def rsLogin(r: str, c: int): RSLogin =
    val me = rs.replicas.get(r)
    if (c == 0) NOLOGIN
    else if (c == me.leaving.connection) me.leaving
    else if (c == me.connection) {
      connection: c, since: me.since, end: me.end, late: me.late, knownEnd: me.knownEnd, own: me.own, shared: me.shared,
    }
    else NOLOGIN
  def rsRuns(r: str): bool = rs.replicas.get(r).up and not(rs.replicas.get(r).paused)
  def rsWorks(r: str, c: int): bool =
    rsRuns(r) and rsLogin(r, c).connection > 0 and env.now < rsLogin(r, c).end + rsLogin(r, c).late



  def rsSignedIn(me: RSReplica, knownEnd: bool, late: int, apart: bool, since: int): RSReplica = {
    ...me, up: true, connection: me.connection + 1, since: since,
    end: if (knownEnd) env.now + LIFE else NOEND, late: late, knownEnd: knownEnd, own: apart, shared: not(apart),
    privateKnown: FAULT == "new-conn-keeps-list" and me.privateKnown,
    synced: FAULT == "new-conn-keeps-list" and me.synced,
  }


  pure def rsBeatsSettled(st: ReadServiceState): ReadServiceState =
    val served = REPLICAS.exists(r => st.replicas.get(r).connection > 0)
    val logins = REPLICAS.map(r => (r, st.replicas.get(r))).filter(x => x._2.up)
    val owns = logins.filter(x => x._2.own).map(x => { replica: x._1, connection: x._2.connection, own: true })
      .union(logins.filter(x => x._2.leaving.own)
        .map(x => { replica: x._1, connection: x._2.leaving.connection, own: true }))
    val queue = not(served) or logins.exists(x => x._2.shared or x._2.leaving.shared)
    {
      ...st, rounds: SESSIONS.mapBy(s =>
        val round = st.rounds.get(s)
        if (not(st.beats.exists(x => x.session == s and x.awaited)) and owns.subseteq(round.takers)
          and (not(queue) or round.takers.exists(m => not(m.own)))) RSROUND
        else round),
    }


  def rsWithout(r: str, gone: Set[int]): ReadServiceState = {
    ...rs, outbox: rs.outbox.filter(x => x.replica != r or not(gone.contains(x.replicaConnection)) or x.stage == "sent"
      or FAULT == "old-answer-new-conn"),
    calls: RSSLOTS.mapBy(k =>
      if (k._1 == r and gone.contains(rs.calls.get(k).replicaConnection)) RSCALL else rs.calls.get(k)),
    lists: RSJOBS.mapBy(k =>
      if (k._1 == r and gone.contains(rs.lists.get(k).connection)) RSLISTJOB else rs.lists.get(k)),
    beats: rs.beats.filter(x => x.maker.replica != r or not(gone.contains(x.maker.connection))),
  }
  def rsPairs(r: str): Set[int] = Set(rs.replicas.get(r).connection, rs.replicas.get(r).leaving.connection)
  action rsSetReplica(r: str, st: ReadServiceState, me: RSReplica): bool = all {
    rs' = rsBeatsSettled({ ...st, replicas: st.replicas.set(r, me) }),
    rsg' = { ...rsg, stopped: rsg.stopped.union(rsMarksOf(RSJOBS.filter(k => st.lists.get(k).stage == "idle"))) },
  }



  action rsConnectAt(r: str, knownEnd: bool, late: int): bool =
    val me = rs.replicas.get(r)
    all {
      rsRuns(r), not(me.knownEnd) or env.now >= me.end + me.late, knownEnd or allowed("noend"),
      rsSetReplica(r, rsWithout(r, rsPairs(r)),
        { ...rsSignedIn(me, knownEnd, late, true, env.now), leaving: NOLOGIN }),
      env' = if (knownEnd) env else spend("noend"),
      log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses, priv' = priv,
      ghost' = ghost,
    }

  action rsRestartAt(r: str, knownEnd: bool, late: int): bool =
    val me = rs.replicas.get(r)
    val first = me.connection == 0
    all {
      not(me.up), not(first) or allowed("qstart"), knownEnd or (not(first) and allowed("noend")),
      rsSetReplica(r, rs, { ...rsSignedIn(me, knownEnd, late, true, env.now), leaving: NOLOGIN, paused: false }),
      env' = if (first) spend("qstart") else if (knownEnd) env else spend("noend"),
      log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses, priv' = priv,
      ghost' = ghost,
    }
  action rsRestart(r: str, knownEnd: bool): bool = rsRestartAt(r, knownEnd, 0)

  action rsRenewLogin(r: str, late: int): bool =
    val me = rs.replicas.get(r)
    all {
      allowed("renewLogin"), rsWorks(r, me.connection), me.knownEnd, me.leaving == NOLOGIN,
      rsSetReplica(r, rs, {
        ...rsSignedIn(me, true, late, me.own, if (me.own) me.since else env.now), leaving: rsLogin(r, me.connection),
      }),
      env' = spend("renewLogin"),
      log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses, priv' = priv,
      ghost' = ghost,
    }
  action rsLeave(r: str): bool =
    val me = rs.replicas.get(r)
    all {
      me.up, me.leaving != NOLOGIN,
      rsSetReplica(r, rsWithout(r, Set(me.leaving.connection)), { ...me, leaving: NOLOGIN }), rsKeepCore,
    }

  action rsTurn(r: str): bool =
    val me = rs.replicas.get(r)
    all {
      rsWorks(r, me.connection), me.own, me.shared or env.now >= me.since + APART,
      rsSetReplica(r, rs, if (me.shared) { ...me, own: false } else { ...me, shared: true }), rsKeepCore,
    }
  action rsCrash(r: str): bool = all {
    allowed("crash"), rs.replicas.get(r).up,
    rsSetReplica(r, rsWithout(r, rsPairs(r)), { ...rs.replicas.get(r), up: false, leaving: NOLOGIN }),
    env' = spend("crash"),
    log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses, priv' = priv,
    ghost' = ghost,
  }
  action rsPause(r: str): bool = all {
    allowed("pause"), rsRuns(r),
    rsSetReplica(r, rs, { ...rs.replicas.get(r), paused: true }), env' = spend("pause"),
    log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses, priv' = priv,
    ghost' = ghost,
  }
  action rsResume(r: str): bool = all {
    rs.replicas.get(r).paused, rsSetReplica(r, rs, { ...rs.replicas.get(r), paused: false }), rsKeepCore,
  }

  action rsPrivateReadFrom(r: str, stale: bool, synced: bool): bool = all {
    rsWorks(r, rs.replicas.get(r).connection),
    rsSetReplica(r, rs, {
      ...rs.replicas.get(r), privateKnown: true, privateAt: env.now, privateClosed: listRead(stale), synced: synced,
    }),
    rsKeepCore,
  }
  action rsPrivateRead(r: str, synced: bool): bool = rsPrivateReadFrom(r, false, synced)



  def rsSettled: bool =
    if (FAULT == "one-store-settles") rs.mailboxRecovery.drawn or rs.logRecovery.drawn
    else rs.mailboxRecovery.drawn and rs.logRecovery.drawn






  def rsDrawnThrough(r: RSRecovery): int =
    if (not(timesKept(env.profile))) r.through
    else
      val stand = log.first.to(min2(r.through, log.last))
      val from = if (FAULT != "draw-from-standing-entry") r.keptAt
        else stand.fold(-1, (a, q) => max2(a, env.stored.get(ent(q).uid)))
      maxOf(stand.filter(q => env.stored.get(ent(q).uid) <= from))






  def rsDrawJudged(kind: str, id: int, before: int, at: int, stood: Set[(int, int)], times: Set[int],
      taken: bool): RSJudge =
    val late = rsg.oldestLost.exists(x => x._1 == kind and x._2 == id and at > x._3
      and (stood != Set() or times != Set() or taken or env.now <= x._4 + MAXAGE)
      and not(stood == Set() and times.exists(y => y > x._4)))
    {
      ...rsg, kept: rsg.kept.filter(k => k._1 != kind or k._3 != id)
        .union(rightStarts(stood, times).map(x => (kind, before, id, x))),
      wrongAt: rsg.wrongAt or late, recut: if (kind == "log") -1 else rsg.recut,
    }



  def rsMayDraw(x: RSRecovery): bool = not(x.ready) and (not(x.drawn) or FAULT == "draw-over-stored")
  action rsDrawMailboxes(answered: bool): bool =
    val r = rs.mailboxRecovery
    val times = placeForMailboxes(bkt.hi, bkt.mid, mbox.id)
    val at = drawnAt(mailboxStood(mbox, r.through), times, bkt.pat)
    all {
      rsMayDraw(r),
      rs' = { ...rs, mailboxRecovery: { ...r, ready: answered, drawn: true, draws: r.draws + 1, at: at } },
      rsg' = rsDrawJudged("mailbox", mbox.id, r.before, at, mailboxKept(mbox, r.through), times, bkt.mid == mbox.id),
      rsKeepCore,
    }


  action rsDrawLog(answered: bool): bool =
    val r = rs.logRecovery
    val n = rsDrawnThrough(r)
    val times = placeForLog(log.id)
    val at = drawnAt(logStood(n), times, bkt.pat)
    val right = if (rsg.recut < 0) r.through else min2(r.through, rsg.recut)
    all {
      rs.keyBack == 0, rsMayDraw(r),
      log' = { ...log, high: min2(log.high, n) },
      rs' = { ...rs, logRecovery: { ...r, through: n, ready: answered, drawn: true, draws: r.draws + 1, at: at },
        limit: rsLimitAt(log.id, n), cutTo: -1 },
      rsg' = rsDrawJudged("log", log.id, r.before, at, logKept(right), times, bkt.plog == log.id),
      env' = env, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ghost' = ghost,
      ses' = ses, priv' = priv,
    }












  def rsValueCarried: bool = mbox.copies.exists(c => rsForLog(c) == log.id and c.at >= mbox.first and not(hidden(c)))
  def rsKeyNames: (int, int) = if (FAULT == "key-by-start") bkt.look else (bkt.pseq, bkt.entry)
  def rsKeySame(stale: bool): bool = rsKeyNames._2 > 0 and bkt.logAt >= 0 and rsKeyNames._1 >= log.first
    and ((rsKeyNames._1 <= log.last and ent(rsKeyNames._1).uid == rsKeyNames._2)
      or (stale and rsHeldBefore(rsKeyNames)))
  def rsKeyEnded: bool = rsKeyNames._2 == 0 or bkt.logAt < 0
    or (rsKeyNames._1 < log.first and (not(timed) or FAULT == "young-place-ended"
      or env.now >= utime(rsKeyNames._2) / SUB + AGE71))
  action rsKeyAnew(answered: bool): bool = rsKeyWritten(answered, false)


  action rsKeyStale(answered: bool): bool = all {
    env.now < log.lead.since + OLDLEAD, not(rsKeySame(false)), rsKeySame(true), rsKeyWritten(answered, true),
  }
  action rsKeyWritten(answered: bool, stale: bool): bool =
    val carried = rsValueCarried
    val same = rsKeySame(stale)
    val bad = not(same) and not(rsKeyEnded)
    val freshValue = not(carried) or FAULT == "key-draws-always"
      or (bad and not(Set("key-without-comparison", "copy-value-though-gone").contains(FAULT)))
      or (rsKeyEnded and FAULT == "ended-draws-value")
    val nid = if (freshValue) log.id + 1 else log.id
    val n = if (not(freshValue) and (same or FAULT == "key-without-comparison")) rsKeyNames._1 else 0
    val before = if (freshValue and carried) log.id else rs.keyBack
    val times = placeForLog(nid)
    val at = if (n > 0) utime(rsKeyNames._2) / SUB else drawnAt(Set(), times, bkt.pat)
    val owes = ghost.cutNums.filter(x => x._1 == log.id and x._2 <= bkt.pseq)
    all {
      rs.keyBack != 0, not(rs.logRecovery.drawn),
      log' = { ...log, id: nid, high: n },
      rs' = { ...rs, keyBack: 0, cutTo: -1, limit: if (n == 0) NOLIMIT else (nid, n, rsKeyNames._2),
        logRecovery: { before: before, through: n, at: at, ready: answered, drawn: true, draws: 1,
          keptAt: rsKeptAt(min2(n, log.last)) } },
      rsg' = { ...rsg, keyOwes: rsg.keyOwes.union(owes),
        needless: rsg.needless or (freshValue and carried and not(bad)),
        renamed: if (freshValue) rsg.renamed.union(Set((log.id, nid))) else rsg.renamed,
        losses: if (freshValue) rsg.losses.union(SESSIONS.map(s => (s, "log", nid))) else rsg.losses,
        kept: rsg.kept.filter(x => x._1 != "log" or x._3 != nid).union(Set(("log", before, nid, at))) },
      nodes' = if (freshValue) REPLICAS.mapBy(r => { ...nodes.get(r), up: false }) else nodes,
      wire' = if (freshValue) Set() else wire,
      env' = env, mbox' = mbox, bkt' = bkt, backup' = backup, ghost' = ghost, ses' = ses, priv' = priv,
    }
  action rsConfirmMailboxes: bool = rsDrawMailboxes(true)
  action rsConfirmLog: bool = rsDrawLog(true)

  action rsDrawReadBack: bool = all {
    not(lossesDrawn), rs.mailboxRecovery.drawn and rs.logRecovery.drawn, FAULT != "unanswered-draw-ends",
    rs' = { ...rs, mailboxRecovery: { ...rs.mailboxRecovery, ready: true },
      logRecovery: { ...rs.logRecovery, ready: true } },
    rsg' = rsg, rsKeepCore,
  }

  def rsLogDrawn: bool = rs.logRecovery.drawn





  def rsPlaceSent: RSOldPlace = {
    on: rsServed and RSKEPT.contains(env.profile) and ownerRuns and bkt.pw >= 0,
    place: { ...bkt, pw: env.now, pat: placeTime(env.now) },
  }

  action rsOldPlaceLands: bool =
    val x = rs.oldPlace.place
    val lands = x.rev == bkt.rev or FAULT == "old-place-no-owner"
    all {
      rs.oldPlace.on, env.now <= x.pw + HOLD,
      bkt' = if (not(lands)) bkt else {
        ...bkt, plog: if (FAULT == "old-place-names-new") log.id else x.plog, pseq: x.pseq, pw: x.pw, pat: x.pat,
        logAt: x.logAt, mid: x.mid, m: x.m, hi: x.hi, lists: x.lists, entry: x.entry, look: x.look, stretch: x.stretch,
      },
      rs' = { ...rs, oldPlace: { on: false, place: RSNOPLACE } },
      rsg' = if (lands) { ...rsg, placeAtLoss: max2(rsg.placeAtLoss, x.pat) } else rsg,
      ghost' = if (lands) { ...ghost, pwt: x.pw } else ghost,
      env' = env, log' = log, mbox' = mbox, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses, priv' = priv,
    }



  def rsDuty: bool = RSLISTPROFILES.contains(env.profile)

  def rsLooks: bool = rsDuty or (LEAD_LOOK != "off"
    and Set("cutCases", "cutTwice", "agedPass", "restoredCases", "restoredBehind", "closeCases", "oldLog",
      "valueCases", "listGone").contains(env.profile))
  pure def rsCount(c: RSListCopy): int = if (c.newest.seq > 0) c.newest.entry.count else c.lastCount
  pure def rsNamed(l: int, x: RSListed): RSListId =
    val e = x.entry
    if (x.seq == 0) RSNOLIST
    else {
      logId: l,
      seq: if (FAULT == "base-by-newest-writing") x.seq else if (e.topic != "") e.ofSeq else e.fw,
      write: if (FAULT == "base-by-newest-writing") e.write else if (e.topic != "") e.ofWrite else e.firstWrite,
    }


  def rsRestsOn(x: RSListed): int = if (FAULT == "rests-on-newest-writing") x.seq else rsNamed(log.id, x).seq



  pure def rsLastWrite(x: RSListed): int =
    if (x.seq == 0) 0
    else if (FAULT == "last-write-of-handover-list" and x.entry.topic != "") x.entry.ofWrite
    else if (FAULT == "last-write-by-newest-writing") x.entry.write
    else x.entry.firstWrite
  def rsLast(s: str): RSListed = { seq: listNum(s, log.last + 1), entry: listAt(s, log.last + 1) }
  def rsStands(s: str, x: RSListed): bool =
    x.seq >= log.first and x.seq <= log.last and x.seq > 0
      and ent(x.seq).sess == s and ent(x.seq).kind == "list" and ent(x.seq).write == x.entry.write
  def rsRowEntry(s: str): RSListed =
    val row = bkt.lists.get(s)
    if (row.logId == log.id and row.seq >= log.first and row.seq <= log.last and row.seq > 0
      and ent(row.seq).kind == "list" and ent(row.seq).sess == s and ent(row.seq).write == row.write)
      { seq: row.seq, entry: ent(row.seq) }
    else NOLISTED
  def rsKnown(s: str, base: RSListId): int =
    val c = rs.copies.get(s)
    max2(if (bkt.plog == log.id) bkt.pseq else 0,
      max2(if (bkt.lists.get(s).logId == log.id) bkt.lists.get(s).seq else 0,
        max2(if (c.logId == log.id) max2(c.newest.seq, c.whole.above) else 0,
          if (base.logId == log.id) base.seq else 0)))
  def rsCopyNow(s: str, q: int, e: Entry): RSListCopy = {
    ...rs.copies.get(s), rev: rs.copies.get(s).rev + 1, recordsId: rs.recordsId, logId: log.id,
    newest: { seq: q, entry: e }, before: rs.copies.get(s).newest, lastCount: 0,
  }
  def rsStillHeld(s: str, id: int, cap: int): bool =
    log.first.to(cap).exists(q => ent(q).kind == "list" and ent(q).sess == s and ent(q).firstWrite == id)
      or rs.copies.get(s).newest.entry.firstWrite == id or rs.copies.get(s).writing.entry.firstWrite == id
  def rsLogLost(k: int): RSJudge = {
    ...rsg, vanished: rsg.vanished.union((k + 1).to(log.last).filter(q => ent(q).kind == "list")
      .map(q => (ent(q).sess, log.id, q,
        if (ent(q).topic != "") ent(q).ofWrite else ent(q).firstWrite))),
    answered: rsg.answered.filter(x => rsStillHeld(x._1, x._2, k)),
    lostMail: rsg.lostMail.union((k + 1).to(log.last).filter(q => q >= log.first and ent(q).kind == "msg")
      .map(q => (rsLossId, ent(q).uid))),
  }


  pure def rsWholeTopics(x: RSHost): Set[str] =
    if (x.wholeStay != x.stay and FAULT != "whole-from-saved-list") x.agent else x.topics
  pure def rsWholeAnew(w: RSWhole): RSWhole =
    if (w.on and FAULT != "every-lost") { ...w, above: 0, every: true } else w
  def rsWithLog(c: RSListCopy): RSListCopy = {
    ...c, logId: log.id, whole: if (c.logId != log.id) rsWholeAnew(c.whole) else c.whole,
  }
  pure def rsLanded(e: Entry, u: int, q: int): Entry =
    val first = if (e.fw == 0) q else e.fw
    { ...e, uid: u, fw: first, ofSeq: if (e.topic != "" and e.ofSeq == 0) first else e.ofSeq }


  def rsNumberFree(c: RSListCopy): bool =
    val e = c.newest.entry
    if (c.logId == log.id) e.fw < log.first or e.fw > log.last or ent(e.fw).write == e.firstWrite
    else c.logId == rs.logRecovery.before and e.fw <= rs.logRecovery.through




  def rsBackEntry(c: RSListCopy): Entry =
    val e = c.newest.entry
    val same = c.logId == log.id
    {
      ...e, uid: 0,
      fw: if (e.topic == "") (if (FAULT == "list-back-keeps-first") e.fw else 0)
        else if (FAULT == "handover-loses-first-number") 0
        else if (rsNumberFree(c) or FAULT == "handover-keeps-taken-number") e.fw else 0,
      ro: if (FAULT == "back-rests-on-none") 0 else e.ro, ofSeq: if (e.topic == "" or same) e.ofSeq else 0,
      topic: if (FAULT == "back-as-list") "" else e.topic,
      ended: FAULT != "back-as-list" and e.ended,
    }
  def rsListAway(s: str): bool =
    val c = rs.copies.get(s)
    c.newest.seq > 0 and not(c.newest.seq <= log.last and ent(c.newest.seq).write == c.newest.entry.write)
  def rsTaken(s: str): bool = rs.copies.get(s).logId != log.id and rsListAway(s)
  def rsListUnsure(s: str): bool =
    val c = rs.copies.get(s)
    c.recordsId != rs.recordsId or (rsDuty and c.logId != log.id)
      or (c.writing.why != "" and c.writing.why != "renewal" and FAULT != "answer-while-writing")
  def rsInForce(s: str): bool =
    val e = rsLastEntry(s)
    e.kind == "list" and not(e.ended) and e.stay == rs.stays.get(s) and (e.topic == "" or e.topics != Set())

  pure def rsOwnEnd(e: Entry): bool = e.ended and e.topic == ""
  def rsVersions: List[RSVersion] =
    if (allowed("recordCut") or allowed("recordRestore"))
      rs.versions.append({ records: rs.records, copies: rs.copies }) else rs.versions
  pure def rsNewer(a: RSListed, b: RSListed): bool =
    if (FAULT == "newer-by-place") a.seq > b.seq else a.entry.count > b.entry.count
  pure def rsListEnd(j: RSListJob, status: str, x: RSListed): RSListJob = {
    ...j, stage: "answer", status: status, list: x,
  }
  def rsListSave(j: RSListJob, c: RSListCopy): RSListJob = {
    ...j, stage: "put", copy: rs.copies.get(j.session), next: c,
  }
  pure def rsNotedFor(j: RSListJob, why: str, id: int): bool = j.noted and j.cause == (why, id)
  def rsListGap(j: RSListJob, why: str, id: int, at: int, open: bool): RSListJob =
    val a = rsReconciled(j.session, rs.records.get(j.session), true)
    val noted = rsNote(a, j.session, true, 0, at, open)
    {
      ...j, stage: "note", record: noted, recordRev: rs.records.get(j.session).rev,
      cause: (why, id), seenLog: log.id, seenRecords: rs.recordsId, seenMbox: mbox.id,
    }
  def rsListMissing(j: RSListJob, c: RSListCopy): RSListJob =
    val back = rsBackEntry(c)
    val w = {
      ...NOWRITING, why: "lost", logId: log.id, entry: back, after: rsLast(j.session).seq,
      above: if (c.logId == log.id) rsKnown(j.session, RSNOLIST) else 0,
      noted: c.logId != log.id, since: env.now,
    }
    if (c.newest.entry.topic != "" and FAULT == "handover-not-back")
      rsListSave({ ...j, owns: 0, change: false, refused: false, noted: false, dropped: j.dropped or j.change },
        { ...rsWithLog(c), newest: NOLISTED, lastCount: rsCount(c), writing: NOWRITING })
    else rsListSave({
      ...j, owns: back.write, change: false, refused: false, landed: NOLISTED, noted: false,
      dropped: j.dropped or j.change,
    }, { ...c, writing: w })
  def rsListAccept(j: RSListJob, c: RSListCopy, x: RSListed): RSListJob =
    val adopted = { ...rsWithLog(c), newest: x, before: c.newest, writing: NOWRITING, lastCount: 0 }
    if (x.seq <= c.newest.seq and c.logId == log.id) rsListMissing(j, adopted)
    else rsListSave({ ...j, refused: false, dropped: j.dropped or (j.change and x.entry.write != j.owns) }, adopted)
  def rsFromBackup(j: RSListJob): RSListJob =
    val s = j.session
    val c = rs.copies.get(s)
    val row = bkt.lists.get(s)
    val inRow = rsRowEntry(s)
    val x = if (inRow.seq > 0) inRow else rsLast(s)
    val rowLost = row.logId == log.id and row.seq >= log.first and row.seq > 0 and inRow.seq == 0
    val every = c.logId != log.id
    val wanted = {
      on: rowLost or every or c.whole.on,
      above: max2(if (c.logId == log.id) c.whole.above else 0, if (rowLost) row.seq else 0),
      every: every or c.whole.every, since: if (c.whole.on) c.whole.since else env.now,
    }
    val updated = {
      ...c, recordsId: rs.recordsId, logId: log.id, newest: x, before: NOLISTED, writing: NOWRITING,
      lastCount: if (x.seq == 0) rsCount(c) else 0, whole: wanted,
    }
    val a = rsReconciled(s, rs.records.get(s), true)
    if (bkt.plog != log.id or bkt.pseq < rs.recordsSeen) rsListEnd(j, "unavailable", NOLISTED)
    else if (a != rs.records.get(s)) {
      ...j, stage: "note", record: { ...a, context: if (x.seq > 0) x.entry.gen else a.context },
      recordRev: rs.records.get(s).rev, cause: ("store", rs.recordsId),
    }
    else if (rowLost and not(rsNotedFor(j, "row", row.seq)))
      rsListGap(j, "row", row.seq, env.now - MAXAGE, true)
    else rsListSave(j, updated)
  def rsListStartWrite(j: RSListJob, q: RSRequest, renewal: bool): RSListJob =
    val s = j.session
    val c = rs.copies.get(s)
    val e = c.newest.entry
    val u = env.uid + 1
    val a = q.ask


    val rests = if (renewal or a.ends) e.ro
      else if (a.whole and FAULT != "whole-rests-on-newest") 0 else rsRestsOn(c.newest)
    val topics = if (renewal) e.topics else if (a.ends) Set()
      else if (a.whole) a.add else e.topics.union(a.add).exclude(a.remove)
    val nextEntry = {
      ...listEntry(u, s, topics, if (renewal or a.ends) e.gen else q.context,
        if (renewal or a.ends) e.sees else q.sees, if (renewal) e.fw else 0, rests),
      firstWrite: if (renewal) e.firstWrite else u, count: max2(rsCount(c), e.count) + 1, built: e.write,
      ended: if (renewal) e.ended else a.ends, stay: if (renewal or a.ends) e.stay else rs.stays.get(s),
      topic: if (renewal) e.topic else "", since: if (renewal) e.since else 0,
      ofSeq: if (renewal) e.ofSeq else 0, ofWrite: if (renewal) e.ofWrite else 0,
    }
    val writing = {
      ...NOWRITING, why: if (renewal) "renewal" else "change", logId: log.id, entry: nextEntry,
      after: c.newest.seq, above: rsKnown(s, a.base), noted: true, since: env.now,
    }
    val begun = rsListSave({ ...j, owns: u, change: not(renewal), refused: false, landed: NOLISTED },
      { ...c, writing: writing })

    if (a.start and FAULT != "list-before-presence") { ...begun, stage: "presence" } else begun
  def rsListClassify(j: RSListJob, q: RSRequest, caller: bool): RSListJob =
    val s = j.session
    val c = rs.copies.get(s)
    val a = q.ask
    val own = rsNamed(log.id, c.newest)
    val known = max2(log.last, rsKnown(s, RSNOLIST))
    val high = not(a.whole) and a.base.seq > known + RSTOOHIGH
    val b = if (high) RSNOLIST else a.base
    val inLog = b.seq > 0 and b.seq >= log.first and b.seq <= log.last
    val atBase = if (inLog) ent(b.seq) else NOLIST
    val sameId = atBase.kind == "list" and atBase.sess == s
      and (if (atBase.topic != "") atBase.ofWrite else atBase.firstWrite) == b.write
    val keptBefore = b.logId == rs.logRecovery.before and b.seq <= rs.logRecovery.through
    val counts = b.logId == log.id or keptBefore or sameId
    val above = b.seq > 0 and counts and b.seq > own.seq
    val equalOther = b.seq > 0 and counts and b.seq == own.seq and b.write != own.write
      and FAULT != "list-number-only"
    val different = b.seq > 0 and (not(counts) or b.seq < own.seq or equalOther)
    val readLost = b.seq >= log.first and not(sameId) and not(keptBefore)
      and (not(counts) or (b.seq < own.seq and FAULT != "higher-list-no-saved-check"))
    val baseLost = equalOther or (different and readLost)
    val none = not(rsInForce(s)) or above or (c.whole.on and c.whole.every
      and (b.seq == 0 or b.logId != log.id))
    val status = if (none) "no_list" else if (b.seq == 0 or different) "changed" else "stored"

    val restsOnLast = a.lastWrite == rsLastWrite(c.newest) or FAULT == "whole-ignores-last-write"
      or (a.lastWrite < 0 and FAULT == "whole-without-field-taken")
    if (not(caller)) {
      if (j.renews and j.owns == 0 and c.newest.seq > 0 and log.last >= rsKnown(s, RSNOLIST)
        and (not(rsOwnEnd(c.newest.entry)) or FAULT == "own-end-renewed"))
        rsListStartWrite(j, RSREQUEST, true)
      else rsListEnd(j, "", NOLISTED)
    }
    else if (a.ends and (not(rsInForce(s)) or c.newest.entry.topic != "" or not(counts) or b.seq != own.seq
      or b.write != own.write))
      rsListEnd(j, "ended", NOLISTED)
    else if (high and a.start and not(j.baseNoted) and rs.records.get(s).gaps == Set())
      rsListGap(j, "high", a.base.seq, env.now - MAXAGE, true)
    else if (above and not(j.refused)) { ...j, refused: true }
    else if (above and rsNewer(rsLast(s), c.newest)) rsListAccept(j, c, rsLast(s))

    else if (different and inLog and env.bad.contains(b.seq)) rsListEnd(j, "unavailable", NOLISTED)
    else if ((above or baseLost) and not(j.baseNoted) and (FAULT != "read-after-no-list" or rsInForce(s)))
      rsListGap(j, "base", b.seq,
        if (b.logId == rs.logRecovery.before) rs.logRecovery.at else env.now - MAXAGE,
        b.logId != rs.logRecovery.before)
    else if (above and (not(c.whole.on) or c.whole.above < b.seq))
      rsListSave(j, { ...c, whole: {
        on: true, above: b.seq, every: c.whole.every, since: if (c.whole.on) c.whole.since else env.now,
      } })
    else if (a.whole and not(none)) rsListEnd(j, "changed", c.newest)
    else if (not(a.start) and c.newest.entry.topic != "" and status == "stored")
      rsListEnd(j, "unavailable", NOLISTED)
    else if ((a.whole and none and restsOnLast) or status == "stored") {
      if (log.last < rsKnown(s, b) or (rsDuty and bkt.plog != log.id))
        rsListEnd(j, "unavailable", NOLISTED)
      else rsListStartWrite(j, { ...q, ask: { ...a, base: b } }, false)
    }
    else if (a.start and FAULT == "presence-at-each-start") { ...rsListEnd(j, status, c.newest), stage: "presence" }
    else rsListEnd(j, status, c.newest)

  def rsListRefused(j: RSListJob, c: RSListCopy): RSListJob =
    val w = c.writing
    val last = rsLast(j.session)

    val first = if (w.why == "lost") rsBackEntry(c).fw else w.entry.fw
    if (last.entry.write == w.entry.write and last.seq > max2(w.after, w.above))
      { ...j, landed: last, refused: false }
    else if (rsNewer(last, c.newest)) rsListAccept(j, c, last)
    else if (w.why != "lost" and last.entry.write == c.newest.entry.write and last.seq > c.newest.seq) {
      if (not(rsNotedFor(j, "back", c.newest.seq)))
        rsListGap(j, "back", c.newest.seq, env.now - MAXAGE, true)
      else rsListAccept(j, c, last)
    }
    else if (w.why != "lost" and c.newest.seq > 0
      and (last.seq != c.newest.seq or last.entry.write != c.newest.entry.write)) rsListMissing(j, c)
    else if (w.after != last.seq or w.entry.built != last.entry.write or w.entry.fw != first)
      rsListSave({ ...j, refused: false }, {
        ...c, writing: { ...w, after: last.seq, entry: { ...w.entry, built: last.entry.write, fw: first } },
      })
    else { ...j, stage: "send", refused: false }
  def rsListNext(j: RSListJob, q: RSRequest, caller: bool): RSListJob =
    val s = j.session
    val c = rs.copies.get(s)
    val w = c.writing
    val row = bkt.lists.get(s)
    val rowEntry = rsRowEntry(s)
    val ownDone = j.owns > 0 and w.entry.write != j.owns

    val written = j.landed.seq > 0 and j.landed.entry.write == w.entry.write
      and j.landed.seq > w.after and (j.landed.seq > w.above or FAULT == "list-back-before-log")
    if (caller and q.ask.whole and q.ask.lastWrite < 0 and FAULT != "whole-without-field-taken")
      rsListEnd(j, "bad_request", NOLISTED)
    else if (not(rsLogDrawn) and FAULT != "list-write-before-log-ready") rsListEnd(j, "unavailable", NOLISTED)
    else if (c.recordsId != rs.recordsId) rsFromBackup(j)
    else if (ownDone and j.change) rsListEnd(j,
      if (c.newest.entry.write == j.owns) {
        if (c.newest.entry.ended) "ended" else "stored"
      } else "unavailable", c.newest)
    else if (w.why != "") {
      if (w.logId != log.id) {
        if (rs.records.get(s).logId != log.id and FAULT != "copy-identity-before-gap") {
          ...j, stage: "note", record: rsReconciled(s, rs.records.get(s), true),
          recordRev: rs.records.get(s).rev, cause: ("store", log.id),
        }
        else if (rsTaken(s)) rsListMissing(j, c)
        else rsListSave({ ...j, dropped: j.dropped or j.change }, { ...rsWithLog(c), writing: NOWRITING })
      }
      else if (w.why == "lost" and not(w.noted) and j.owns == w.entry.write) {
        if (rsNotedFor(j, "back", c.newest.seq))
          rsListSave(j, { ...c, writing: { ...w, noted: true } })
        else rsListGap(j, "back", c.newest.seq, env.now - MAXAGE, true)
      }
      else if (written) {
        if (w.why == "change" and c.whole.on and not(j.wholeNoted) and FAULT != "whole-cleared-untold")
          rsListGap(j, "whole", c.whole.above, c.whole.since, false)
        else rsListSave(j, {
          ...rsWithLog(c), newest: j.landed, before: c.newest, lastCount: 0, writing: NOWRITING,
          whole: if (w.why == "change" or FAULT == "renewal-clears-whole") NOWHOLE else rsWithLog(c).whole,
        })
      }
      else if ((log.last < w.above and FAULT != "list-back-before-log") or (rsDuty and bkt.plog != log.id))
        rsListEnd(j, "unavailable", NOLISTED)
      else if (j.owns != w.entry.write) {
        if (env.now < max2(w.since, w.takenUp) + RSTAKEUP) rsListEnd(j, "unavailable", NOLISTED)
        else rsListSave({ ...j, owns: w.entry.write, change: false }, { ...c, writing: { ...w, takenUp: env.now } })
      }
      else if (w.why == "lost" or j.refused) rsListRefused(j, c)
      else { ...j, stage: "send" }
    }
    else if (c.logId != log.id and FAULT != "list-write-before-log-ready") {
      if (rs.records.get(s).logId != log.id and FAULT != "copy-identity-before-gap") {
        ...j, stage: "note", record: rsReconciled(s, rs.records.get(s), true),
        recordRev: rs.records.get(s).rev, cause: ("store", log.id),
      }
      else if (rsTaken(s)) rsListMissing(j, c)
      else rsListSave(j, rsWithLog(c))
    }
    else if (rowEntry.seq > 0 and (c.newest.seq == 0 or rsNewer(rowEntry, c.newest))) rsListAccept(j, c, rowEntry)
    else if (rowEntry.seq > c.newest.seq and rowEntry.entry.write == c.newest.entry.write) {
      if (not(rsNotedFor(j, "back", c.newest.seq)))
        rsListGap(j, "back", c.newest.seq, env.now - MAXAGE, true)
      else rsListAccept(j, c, rowEntry)
    }
    else if (row.logId == log.id and row.seq >= log.first and row.seq > c.newest.seq
      and row.write != c.newest.entry.write and rowEntry.seq == 0
      and (not(c.whole.on) or row.seq > c.whole.above) and FAULT != "row-loss-ignored") {
      if (not(rsNotedFor(j, "row", row.seq))) rsListGap(j, "row", row.seq, env.now - MAXAGE, true)
      else rsListSave(j, { ...c, whole: {
        on: true, above: row.seq, every: c.whole.every, since: if (c.whole.on) c.whole.since else env.now,
      } })
    }
    else if (c.newest.seq > 0 and (c.newest.seq < log.first or (bkt.plog == log.id and bkt.pseq >= c.newest.seq
      and (row.seq != c.newest.seq or row.write != c.newest.entry.write) and not(rsStands(s, c.newest))))) {
      if (c.newest.seq < log.first) rsListSave(j, { ...c, newest: NOLISTED, lastCount: rsCount(c) })
      else rsListMissing(j, c)
    }
    else if (j.dropped) rsListEnd(j, "unavailable", NOLISTED)
    else rsListClassify(j, q, caller)


  def rsLastEntry(s: str): Entry =
    if ((rsDuty or rsTaken(s)) and FAULT != "handover-from-log-only") rs.copies.get(s).newest.entry
    else listAt(s, log.last + 1)

  def rsReaches(s: str, x: str): bool = s != x and SESSIONS.fold(rsLastEntry(s).topic, (at, y) =>
    if (at == "" or at == x) at else rsLastEntry(at).topic) == x

  def rsLeads(s: str, reader: str): bool =
    if (FAULT == "chain-one-link") rsLastEntry(s).topic == reader
    else rsReaches(s, reader) and rsLastEntry(reader).topic == ""

  def rsWay(s: str, reader: str): Set[str] =
    SESSIONS.filter(x => (x == s or rsReaches(s, x)) and rsReaches(x, reader))
  def rsNames(s: str): Set[str] = rs.records.get(s).replaced.filter(n => rsLeads(n, s))
  def rsPlace(s: str, reader: str): RSPlace =
    val a = rs.records.get(s)
    if (s == reader) a.place else rsHigher(a.place, a.othersPlace)


  def rsHandledTo(s: str, reader: str): int =
    val a = rs.records.get(s)
    if (a.mailboxId == mbox.id) rsPlace(s, reader).seq
    else if (a.mailboxId == rs.mailboxRecovery.before) min2(rsPlace(s, reader).seq, rs.mailboxRecovery.through)
    else 0

  def rsHandoverTime(s: str): int =
    if (FAULT == "handover-time-from-writing") env.stored.get(rsLastEntry(s).uid) / SUB else rsLastEntry(s).since
  def rsFanoutPast(s: str, reader: str): bool =
    bkt.plog == log.id and bkt.pseq >= max2(newestBefore(reader, log.last + 1),
      maxOf(rsWay(s, reader).union(Set(s)).map(x => listNum(x, log.last + 1))))
  def rsCopies(s: str): Set[Copy] =
    copiesOf(s).filter(c => c.at >= mbox.first and c.at <= mbox.last and not(mbox.lost.contains(c.at)))
  def rsFinished(s: str, reader: str): bool =
    val a = rs.records.get(s)
    a.mailboxId == mbox.id and a.logId == log.id and a.gaps == Set() and a.givenAgain.givenAt == 0
      and not(rsTaken(s)) and not(rsListUnsure(s)) and rsExpiry(s, reader, a) == a
      and not(rsCopies(s).exists(c => c.at > rsPlace(s, reader).seq)) and rsFanoutPast(s, reader)
  def rsBoxes(s: str): Set[str] = Set(s).union(rsNames(s).intersect(rs.records.get(s).unfinished))

  def rsOwnWaits(q: RSRequest, page: RSAnswer): bool = rsNames(q.session).exists(n =>
    rs.records.get(q.session).unfinished.contains(n)
      and (env.now < maxOf(rsWay(n, q.session).map(x => rsHandoverTime(x))) + MIN or FAULT == "wait-without-end")
      and ((not(rsFanoutPast(n, q.session)) and FAULT != "wait-for-copies-only")
        or not(page.through.keys().contains(n))
        or page.through.get(n).seq < maxOf(rsCopies(n).map(c => c.at))))



  def rsMovesOn(s: str, reader: str): Set[(str, str, int, int)] =
    val way = SESSIONS.fold((s, Set()), (acc, y) =>
      val last = newestBefore(acc._1, log.last + 1)
      val moves = if (acc._1 == reader or last == 0) Set()
        else rsg.handovers.filter(h => h._1 == acc._1 and h._2 == ent(last).topic)
      if (moves == Set()) acc else (ent(last).topic, acc._2.union(moves)))
    if (way._1 == reader) way._2 else Set()
  def rsMustWait(reader: str, page: RSAnswer): bool = rs.records.get(reader).unfinished.exists(x =>
    val way = rsMovesOn(x, reader)
    way.exists(h => env.now < h._4 + MIN)
      and (bkt.plog != log.id or way.exists(h => bkt.pseq < h._3) or not(page.through.keys().contains(x))
        or rsCopies(x).exists(c => c.at > page.through.get(x).seq)))

  def rsBehind(reader: str): Set[str] = SESSIONS.fold(Set(reader), (acc, y) =>
    acc.union(rsg.handovers.filter(h => acc.contains(h._2)).map(h => h._1))).exclude(Set(reader))
  def rsMayWait(reader: str): bool = rsg.handovers.exists(h => env.now < h._4 + MIN
    and (h._2 == reader or rsBehind(reader).contains(h._2))
    and (bkt.plog != log.id or bkt.pseq < log.last or rsBehind(reader).exists(x => rsCopies(x) != Set())))



  def rsStart(q: RSRequest, s: str): RSPlace =
    val place = rsPlace(s, q.session)
    val after = if (q.after.keys().contains(s)) q.after.get(s) else place.seq
    val copy = copyAt(maxOf(copiesOf(s).filter(c => c.at <= after).map(c => c.at)))
    if (after == place.seq) place
    else if (FAULT == "through-old-log-number") { ...place, seq: after }
    else if (copy.at == after) rsPlaceOf(copy)
    else { ...rsHigher(if (place.seq < after) place else RSZERO, rsPlaceOf(copy)), seq: after }


  def rsCanJudge(r: str, q: RSRequest, c: Copy): bool =
    val me = rs.replicas.get(r)
    c.topic != "A" or (me.synced and (q.sees.contains("P") or fresh(me.privateKnown, me.privateAt)))
  def rsVisible(r: str, q: RSRequest, c: Copy): bool =
    rsCanJudge(r, q, c) and visibleTo(c.topic, q.sees, rs.replicas.get(r).privateClosed)

  pure def rsRangeHas(ranges: List[RSRange], n: int): bool =
    ranges.indices().exists(i => ranges[i].lo <= n and n <= ranges[i].hi)


  pure def rsRangeUnion(ranges: List[RSRange], added: RSRange, limit: int): List[RSRange] =
    val met = ranges.foldl(added, (m, x) =>
      if (x.hi + 1 < added.lo or x.lo > added.hi + 1) m else { lo: min2(m.lo, x.lo), hi: max2(m.hi, x.hi) })
    val every = ranges.select(x => x.hi + 1 < added.lo).append(met)
      .concat(ranges.select(x => x.lo > added.hi + 1))
    if (every.length() <= limit) every
    else [{ lo: every[0].lo, hi: every[1].hi }].concat(every.tail().tail())
  pure def rsRangeCut(ranges: List[RSRange], cap: int): List[RSRange] =
    ranges.foldl([], (xs, x) => if (x.lo <= cap) xs.append({ lo: x.lo, hi: min2(x.hi, cap) }) else xs)

  pure def rsRangePast(ranges: List[RSRange], seq: int): List[RSRange] =
    ranges.foldl([], (xs, x) => if (x.hi > seq) xs.append({ lo: max2(x.lo, seq + 1), hi: x.hi }) else xs)

  pure def rsJoinGaps(older: RSGap, newer: RSGap): RSGap = {
    ...newer, gapId: if (FAULT == "join-keeps-gap-id") older.gapId else newer.gapId,
    since: min2(older.since, newer.since), lastLost: max2(older.lastLost, newer.lastLost),
    openStart: if (FAULT == "join-loses-open-start") older.openStart and newer.openStart
      else older.openStart or newer.openStart,
  }

  def rsGapLimit: int = if (env.profile == "readFull") 2 else if (env.profile == "readRoom") 4 else RSGAP_LIMIT


  pure def rsPairOf(gaps: Set[RSGap]): Set[RSGap] =
    val lost = gaps.filter(g => g.kind == "lost")
    def mates(g: RSGap): Set[RSGap] =
      lost.filter(x => x.session == g.session and x.mailboxId == g.mailboxId and x.order < g.order)
    val later = lost.filter(g => mates(g) != Set())
    val last = later.filter(g => later.forall(x =>
      if (FAULT == "full-record-joins-oldest-pair") x.order >= g.order else x.order <= g.order))
    last.union(last.fold(Set(), (acc, g) => mates(g).filter(x => mates(g).forall(y =>
      if (FAULT == "full-record-joins-oldest-mate") y.order >= x.order else y.order <= x.order))))

  pure def rsSlot(s: str): int = if (s == "s1") 0 else if (s == "s2") 1 else 2




  def rsNote(a: RSRecord, s: str, list: bool, last: int, at: int, open: bool): RSRecord =
    val found = {
      gapId: if (FAULT == "gap-id-from-meaning") 2 * ((last + 1) * 1000000 + at + 4 * MAXAGE) + rsSlot(s)
        else rs.nextGapId + rsSlot(s),
      kind: "lost", session: s, mailboxId: if (FAULT == "restored-mailbox-id-kept") a.mailboxId else mbox.id,
      lastLost: last, since: at * 5000, openStart: open, noted: env.now,
      order: rs.nextGapId + rsSlot(s),
    }
    val alike = a.gaps.filter(g => g.kind == "lost" and g.mailboxId == mbox.id)
    val thisCall = alike.exclude(rs.records.get(s).gaps)
    val newest = alike.filter(g => g.order == maxOf(alike.map(x => x.order)))
    val full = a.gaps.exclude(thisCall).size() >= rsGapLimit
    val joins = thisCall.union(if (full or (list and FAULT != "list-gap-beside-log")) newest else Set())
    val pair = if (full and joins == Set() and FAULT != "full-record-joins-own-only") rsPairOf(a.gaps) else Set()
    val later = pair.filter(g => g.order == maxOf(pair.map(x => x.order)))
    val made = later.map(g => pair.exclude(later).fold(
      {
        ...g, gapId: rs.nextGapId + SESSIONS.size() + rsSlot(s),
        order: if (FAULT == "joined-pair-goes-last") rs.nextGapId + SESSIONS.size() + rsSlot(s) else g.order,
      }, (x, old) => rsJoinGaps(old, x)))
    if (full and joins == Set() and pair == Set() and FAULT == "full-record-drops-gap") a
    else { ...a, gaps: a.gaps.exclude(joins).exclude(pair).union(made).union(Set(
      if (FAULT == "join-forgets-older") found else joins.fold(found, (g, old) => rsJoinGaps(old, g)))) }


  def rsNextGapId(noted: bool): int = if (noted) rs.nextGapId + 2 * SESSIONS.size() else rs.nextGapId
  def rsCut(p: RSPlace, cap: int): RSPlace =
    if (p.seq <= cap) p else if (cap == 0) RSZERO
    else if (FAULT == "clip-takes-copy-log") rsPlaceOf(copyAt(cap))
    else { ...p, seq: cap }




  def rsListAbove(s: str, r: RSRecovery): bool =
    val c = rs.copies.get(s)
    val old = if (c.logId != log.id) c.newest else if (not(rsStands(s, c.before))) c.before else NOLISTED
    val n = if (FAULT == "open-start-by-first-writing") old.entry.fw else old.seq
    FAULT == "open-start-always" or (FAULT != "open-start-missing" and n > r.through)


  def rsRecoveryGap(a: RSRecord, s: str, recorded: int, r: RSRecovery, logGap: bool): RSRecord =
    if (recorded == r.before)
      rsNote(a, s, false, 0, if (FAULT == "recovery-at-noting") env.now - MAXAGE else r.at,
        logGap and rsListAbove(s, r))
    else rsNote(a, s, false, 0, if (FAULT == "slept-two-known-start") r.at else env.now - MAXAGE, true)


  def rsReconciled(s: str, a: RSRecord, bucket: bool): RSRecord =
    val mb = a.mailboxId != mbox.id
    val lg = a.logId != log.id
    val rc = a.recordsId != rs.recordsId
    val fb = bucket and a.fanoutId != 0 and a.fanoutId != bkt.bid
    val cuts = mb and FAULT != "receipt-keeps-restored-place"
    val cap = if (a.mailboxId == rs.mailboxRecovery.before) rs.mailboxRecovery.through else 0
    val records = if (rc) rsNote(a, s, false, 0, env.now - MAXAGE, true) else a
    val mailbox = if (mb) rsRecoveryGap(records, s, a.mailboxId, rs.mailboxRecovery, false) else records
    val logged = if (lg and (FAULT != "log-loss-only-rows" or bkt.keys.get(s).num > 0)
      and (FAULT != "no-list-no-loss-gap" or not(rsNoListStands(s))))
      rsRecoveryGap(mailbox, s, a.logId, rs.logRecovery, true) else mailbox
    val noted = if (fb and FAULT != "bid-without-gap") rsNote(logged, s, false, 0, env.now - MAXAGE, true) else logged
    {
      ...noted, recordsId: rs.recordsId, mailboxId: if (FAULT == "restored-mailbox-id-kept") a.mailboxId else mbox.id,
      logId: log.id, fanoutId: if (fb) bkt.bid else a.fanoutId,
      place: if (cuts) rsCut(a.place, cap) else a.place,
      othersPlace: if (cuts) rsCut(a.othersPlace, cap) else a.othersPlace,
      notedLost: if (mb) rsRangeCut(a.notedLost, cap) else a.notedLost,
      givenAgain: if (not(mb) or a.givenAgain.givenAt == 0) a.givenAgain
        else if (a.givenAgain.next > min2(a.givenAgain.to, cap) and FAULT != "empty-stretch-stays") RSGIVEN
        else {
          ...a.givenAgain, mailboxId: mbox.id, to: min2(a.givenAgain.to, cap), next: min2(a.givenAgain.next, cap + 1),
        },
      maybeUpTo: if (mb) maxOf(rsCopies(s).map(c => c.at)) else a.maybeUpTo,
      unfinished: if ((mb or lg or fb or rc) and FAULT != "replaced-stays-finished")
        a.unfinished.union(a.replaced) else a.unfinished,
    }
  def rsEntries(s: str): Set[Copy] = rsCopies(s).filter(c => c.gapTo > 0)

  def rsEntryOpen(c: Copy): bool =
    if (FAULT == "row-lost-closed" and c.reason == "row_lost") false
    else if (FAULT == "unknown-reason-closed" and c.reason != "row_lost") false
    else c.reason != RSSURE


  def rsEntryTime(c: Copy): int =
    if (FAULT == "entry-from-store-time") c.st
    else if (c.reason == "row_lost") c.st - MAXAGE
    else if (timed and c.reason == RSNOCOPY) utime(c.forUid) / SUB
    else if (timed and c.gapLog != 0) utime(ent(c.gapFrom).uid) / SUB else c.st




  pure def rsPrevOf(c: Copy): int = if (c.prev == DIRECT) c.at - 1 else c.prev
  def rsNamedBelow(s: str, place: int, n: int): Copy =
    val taken = rsCopies(s).filter(c => place < c.at and c.at < n)
    val named = taken.filter(c => taken.exists(d => c.at < d.at and rsPrevOf(d) == c.at)).map(c => c.at)
    val first = rsCopies(s).filter(c => c.at == place).map(c => rsPrevOf(c))
    val at = if (named != Set()) maxOf(named) else maxOf(first)
    if (rsCopies(s).exists(c => c.at == at)) copyAt(at) else NOCOPY

  def rsStandingBelow(s: str, n: int): Copy = copyAt(maxOf(rsCopies(s).filter(c => c.at < n).map(c => c.at)))

  def rsMissingEnds(s: str): Set[int] =
    rsCopies(s).map(c => if (c.prev == DIRECT) c.at - 1 else c.prev).union(Set(bkt.keys.get(s).num))
      .filter(n => n > 0 and not(rsCopies(s).exists(c => c.at == n)))

  def rsCovered(a: RSRecord, place: int, lo: int, hi: int): bool =
    if (FAULT == "one-mark-for-losses") hi <= max2(place,
      maxOf(a.notedLost.indices().map(i => a.notedLost[i].hi)))
    else if (FAULT == "open-last-lost-is-evidence" and a.gaps.exists(g => g.lastLost >= hi)) true
    else lo.to(hi).forall(n => n <= place or rsRangeHas(a.notedLost, n))
  def rsNoteRange(a: RSRecord, s: str, place: int, lo: int, hi: int, at: int, open: bool): RSRecord =
    if (rsCovered(a, place, lo, hi)) a
    else {
      ...rsNote(a, s, false, hi, at, open),
      notedLost: if (FAULT == "range-only-at-receipt") a.notedLost
        else rsRangeUnion(a.notedLost,
          { lo: if (FAULT == "range-only-last-number") hi else lo, hi: hi }, RSRANGE_LIMIT),
    }


  def rsExpiry(s: str, reader: str, a: RSRecord): RSRecord =
    val place = (if (s == reader) a.place else rsHigher(a.place, a.othersPlace)).seq
    val entries = rsEntries(s).filter(c => c.at > place).fold(a, (x, c) =>
      rsNoteRange(x, s, place, c.at, c.at, rsEntryTime(c), rsEntryOpen(c)))
    if (FAULT == "expiry-only-own" and s != reader) a
    else rsMissingEnds(s).filter(n => n > place).fold(entries, (x, n) =>
      val below = rsStandingBelow(s, n)
      val from = if (FAULT == "start-at-last-output") below else rsNamedBelow(s, place, n)
      rsNoteRange(x, s, place, max2(place, below.at) + 1, n,
        if (from == NOCOPY) env.now - MAXAGE else from.st, from == NOCOPY))


  def rsReceiptRecord(q: RSRequest, s: str, a: RSRecord): RSRecord =
    val own = s == q.session
    val current = if (own) a.place else if (FAULT == "first-reader-receipt-only") a.othersPlace
      else rsHigher(a.place, a.othersPlace)
    val requested = if (q.places.keys().contains(s)) q.places.get(s) else current
    val right = q.context == rs.records.get(q.session).context
    val moved = if (right) rsHigher(current, requested) else current
    val ack = q.givenAgain.filter(x => x.session == s and x.givenAt == a.givenAgain.givenAt)
    val high = maxOf(ack.map(x => x.seq))
    val nextGiven = if (ack == Set()) a.givenAgain.next else max2(a.givenAgain.next, min2(high, a.givenAgain.to) + 1)
    {
      ...a, place: if (own) moved else a.place, othersPlace: if (own) a.othersPlace else moved,
      handled: if (own) rsLater(a.handled, q.handled, log.id) else a.handled,
      gaps: if (FAULT == "gap-id-from-meaning")
        a.gaps.filter(g => not(rsEnds(q, g))) else a.gaps,
      notedLost: rsRangePast(a.notedLost, if (own) moved.seq else a.place.seq),
      givenAgain: if (a.givenAgain.givenAt > 0 and nextGiven > a.givenAgain.to) RSGIVEN
        else { ...a.givenAgain, next: nextGiven },
    }





  def rsCauseStart(before: RSRecord, cause: (str, int)): (int, bool) =
    val recorded = if (cause._1 == "mailbox") before.mailboxId else before.logId
    rsg.kept.filter(k => k._1 == cause._1 and k._2 == recorded and k._3 == cause._2)
      .fold(((env.now - MAXAGE) * 5000, true), (x, k) => (k._4 * 5000, false))



  def rsMissed(s: str, before: RSRecord): Set[int] =
    val listless = not(log.first.to(log.last).exists(q => ent(q).kind == "list" and ent(q).sess == s))
    val lost = rsg.lostMail.filter(x => x._1 >= before.logId and x._1 < log.id).map(x => x._2)
    val uncopied = if (not(listless)) Set() else log.first.to(min2(rs.logRecovery.through, log.last))
      .filter(q => ent(q).kind == "msg").map(q => ent(q).uid)
    if (not(timesKept(env.profile))) Set()
    else lost.union(uncopied).filter(u => ghost.due.keys().contains(u) and toGet(s, u) and not(held(s, u)))
      .map(u => env.stored.get(u) / SUB)
  def rsNumberStart(s: str, n: int, from: int): (int, bool) =
    val standing = copiesOf(s).filter(c => c.at >= mbox.first and not(mbox.lost.contains(c.at)))
    val entry = standing.filter(c => c.at == n and c.gapTo > 0)
    def names(d: Copy, k: int): bool = d.prev == k or (d.prev == DIRECT and d.at == k + 1)
    val proven = standing.filter(c => from < c.at and standing.exists(d => c.at < d.at and d.at < n and names(d, c.at)))
    val behind = if (proven != Set()) proven.filter(c => proven.forall(d => d.at <= c.at))
      else standing.filter(c => standing.exists(d => d.at == from and names(d, c.at)))
    if (entry != Set()) entry.fold((0, false), (x, c) =>
      ((if (c.reason == "row_lost") c.st - MAXAGE
        else if (timed and c.reason == RSNOCOPY) env.stored.get(c.forUid) / SUB
        else if (timed and c.gapLog != 0) env.stored.get(log.ents.get(c.gapFrom).uid) / SUB else c.st) * 5000,
        c.reason != RSSURE))
    else behind.fold(((env.now - MAXAGE) * 5000, true), (x, c) => (c.st * 5000, false))

  def rsReadFrom(s: str, a: RSRecord): int =
    if (rsLastEntry(s).topic == "") a.place.seq else max2(a.place.seq, a.othersPlace.seq)


  def rsStartsLate(s: str, g: RSGap, n: int): bool =
    val chain = 1.to(mbox.last).fold((n, Set()), (acc, i) =>
      if (acc._1 <= 0) acc else (rsPrevOf(copyAt(acc._1)), acc._2.union(Set(acc._1))))._2
    val lost = chain.filter(x => mbox.lost.contains(x) and chain.forall(y => y <= x or mbox.lost.contains(y)))
    val beside = rsCopies(s).filter(c => c.at < n and not(chain.contains(c.at)))
    not(g.openStart) and lost.exists(x => copyAt(x).st * 5000 < g.since)
      and not(beside.exists(x => x.st * 5000 == g.since and beside.exists(d => x.at < d.at and rsPrevOf(d) == x.at)))



  def rsFound(s: str, before: RSRecord, after: RSRecord, list: bool): RSFound =
    val stores = Set(("mailbox", before.mailboxId, after.mailboxId), ("log", before.logId, after.logId),
        ("fanout", before.fanoutId, after.fanoutId), ("records", before.recordsId, after.recordsId))
      .filter(x => x._2 != 0 and x._2 != x._3).map(x => (x._1, x._3))
    val cap = if (before.mailboxId == rs.mailboxRecovery.before) rs.mailboxRecovery.through else 0
    val noted = if (before.mailboxId == after.mailboxId) before.notedLost else rsRangeCut(before.notedLost, cap)
    {
      causes: if (list and (not(rsTaken(s)) or stores == Set())) stores.union(Set(("list",
        if (FAULT == "noted-one-low") log.last - 1 else log.last))) else stores,
      numbers: copiesOf(s).filter(c => (c.gapTo > 0 or not(rsCopies(s).contains(c)))
        and rsRangeHas(after.notedLost, c.at) and not(rsRangeHas(noted, c.at))).map(c => c.at),
    }

  pure def rsTakesUp(g: RSGap, x: RSGap): bool = g.kind == x.kind and g.mailboxId == x.mailboxId
    and g.since <= x.since and g.lastLost >= x.lastLost and (g.openStart or not(x.openStart))




  def rsTells(m: int -> RSTold, s: str, before: RSRecord, after: RSRecord, list: bool): int -> RSTold =
    val here = rsFound(s, before, after, list)
    after.gaps.exclude(before.gaps).fold(m, (acc, g) =>
      val joined = before.gaps.exclude(after.gaps).filter(x => rsTakesUp(g, x)).map(x => rsg.tells.get(x.gapId))
      val found = if (g.mailboxId == mbox.id) here else { causes: Set(), numbers: Set() }
      acc.put(g.gapId, {
        gap: g, causes: joined.fold(found.causes, (x, t) => x.union(t.causes)),
        numbers: joined.fold(found.numbers.filter(n => n <= g.lastLost), (x, t) => x.union(t.numbers)),
        upTo: env.uid, through: rs.logRecovery.through,
      }))




  def rsStartsFit(s: str, before: RSRecord, after: RSRecord, list: bool): bool =
    rsStartsFitWith(s, before, after, list, Set())

  def rsStartsFitWith(s: str, before: RSRecord, after: RSRecord, list: bool, more: Set[(int, bool)]): bool =
    val here = rsFound(s, before, after, list)
    val added = after.gaps.exclude(before.gaps)
    val joined = before.gaps.exclude(after.gaps)
    added.forall(g =>
      val own = g.mailboxId == mbox.id
      val older = joined.filter(x => x.mailboxId == g.mailboxId)
      val ends = if (g.lastLost > 0 and not(older.exists(x => x.lastLost == g.lastLost))) Set(g.lastLost) else Set()
      val starts = older.map(x => (x.since, x.openStart)).union(if (not(own)) Set() else more
        .union(here.causes.map(c => rsCauseStart(before, c)))
        .union(here.numbers.union(ends).map(n => rsNumberStart(s, n, rsReadFrom(s, after)))))
      val longer = starts.exists(x => x._2)
      val logLost = own and here.causes.exists(c => c._1 == "log")
      g.since == starts.fold(env.now * 5000, (at, x) => min2(at, x._1)) and (if (g.openStart) longer or logLost
        else not(longer) and (not(logLost) or rsMissed(s, before).forall(t => g.since <= t * 5000))))



  def rsRoomRight(own: int, held: Set[RSGap], added: Set[RSGap], gone: Set[RSGap], g: RSGap): bool =
    val two = gone.filter(x => x.mailboxId == g.mailboxId)
    held.size() == rsGapLimit and added.exists(x => x.mailboxId == own) and two.size() == 2
      and held.forall(x => x.mailboxId != own)
      and two.exists(l => two.exists(p => p.order < l.order and g.order == l.order
        and held.forall(x => x.mailboxId != l.mailboxId or x.order <= p.order or x.order >= l.order)
        and held.forall(y => y.order <= l.order
          or held.forall(x => x.mailboxId != y.mailboxId or x.order >= y.order))))

  def rsNoRoom(held: Set[RSGap], id: int): bool = held.size() >= rsGapLimit
    and held.forall(x => x.mailboxId != id and held.forall(y => x == y or x.mailboxId != y.mailboxId))




  def rsEndsAgain(s: str, before: RSRecord, after: RSRecord): Set[int] =
    val place = rsHigher(before.place, before.othersPlace).seq
    copiesOf(s).filter(c => c.gapTo > 0 and c.at > place and not(rsCopies(s).contains(c))
      and rsRangeHas(before.notedLost, c.at) and not(rsg.toldAgain.contains((s, mbox.id, c.at)))
      and (max2(place, rsStandingBelow(s, c.at).at) + 1).to(c.at).exists(n => not(rsRangeHas(before.notedLost, n))))
      .map(c => c.at).filter(n => after.gaps.exclude(before.gaps).exists(g => n <= g.lastLost))




  def rsGapsJudged(tells: int -> RSTold, s: str, before: RSRecord, after: RSRecord, confirmed: Set[RSGap],
      own: int): RSJudge =
    val added = after.gaps.exclude(before.gaps)
    val gone = before.gaps.exclude(after.gaps).exclude(confirmed)
    val causes = gone.fold(Set(), (acc, g) => acc.union(tells.get(g.gapId).causes))
    val numbers = gone.fold(Set(), (acc, g) => acc.union(tells.get(g.gapId).numbers))
    val again = rsEndsAgain(s, before, after)
    {
      ...rsg, tells: tells, toldAgain: rsg.toldAgain.union(again.map(n => (s, mbox.id, n))),
      reusedId: rsg.reusedId or added.exists(g => rsg.usedIds.contains(g.gapId)),
      usedIds: rsg.usedIds.union(added.map(g => g.gapId)),
      covered: rsg.covered.union(added.fold(Set(), (acc, g) =>
        acc.union(tells.get(g.gapId).numbers.map(n => (s, g.mailboxId, n))))),
      doubled: rsg.doubled or (rsg.taken.contains((s, log.id)) and added.exists(g =>
        tells.get(g.gapId).causes.exists(c => c._1 == "list"))),
      drawn: rsg.drawn.union(added.fold(Set(), (acc, g) =>
        acc.union(tells.get(g.gapId).causes.exclude(causes).map(c => (s, c))))),
      wrongPair: rsg.wrongPair or added.exists(g => g.mailboxId != own
        and not(rsRoomRight(own, before.gaps.exclude(confirmed), added, gone, g))),
      wrongCause: rsg.wrongCause or added.filter(g => g.mailboxId == own).exists(g =>
        val newly = tells.get(g.gapId).causes.exclude(causes)
        newly.exists(c => rsg.drawn.contains((s, c))
          or added.exists(x => x != g and tells.get(x.gapId).causes.exclude(causes).contains(c)))
          or (newly == Set() and not(again.exists(n => n <= g.lastLost))
            and tells.get(g.gapId).numbers.exclude(numbers).forall(n => rsg.covered.contains((s, mbox.id, n))))),
      lostGap: rsg.lostGap or gone.exists(x => not(added.exists(g => rsTakesUp(g, x)))),
      lateStart: rsg.lateStart
        or added.exists(g => tells.get(g.gapId).numbers.exists(n => rsStartsLate(s, g, n))),
    }
  pure def rsNoted(tells: int -> RSTold, s: str, before: RSRecord, after: RSRecord): Set[(str, int)] =
    after.gaps.exclude(before.gaps).fold(Set(), (acc, g) => acc.union(tells.get(g.gapId).causes
      .filter(c => c._1 == "list" or c._1 == "fanout").map(c => (s, if (c._1 == "list") c._2 else -1))))

  pure def rsCutRight(p: RSPlace, cap: int): RSPlace =
    if (p.seq <= cap) p else if (cap == 0) RSZERO else { seq: cap, logId: p.logId, logSeq: p.logSeq }





  action rsPublishCall(p: str, verb: str, q: RSRequest): bool = all {
    rs.programs.get(p).up, rs.programs.get(p).context == ses.get(rsSession(p)).gen,
    rs.programs.get(p).waits.get(verb) == 0, q.requestId > 0,
    rs' = rsPublished(rs, p, verb, q), rsg' = rsg, rsKeepCore,
  }
  action rsMailPublish(p: str, id: int, mailboxId: int, after: str -> int, reach: int): bool =
    val pg = rs.programs.get(p)
    rsPublishCall(p, "mail", {
      ...RSREQUEST, requestId: id, session: pg.session, context: pg.context, sees: pg.sees,
      connection: pg.connection, mailboxId: mailboxId, after: after, reach: reach,
    })

  action rsReceiptPublish(p: str, id: int, mailboxId: int, logId: int,
      places: str -> RSPlace, handled: RSHandled, gaps: Set[RSGapAck], givenAgain: Set[RSGivenAck]): bool =
    val pg = rs.programs.get(p)
    all {
      pg.firstPage or (gaps != Set() and gaps.subseteq(pg.full) and places.keys() == Set() and handled == RSHANDLED
        and givenAgain == Set()),
      rsPublishCall(p, "receipt", {
        ...RSREQUEST, requestId: id, session: pg.session, context: pg.context, sees: pg.sees,
        connection: pg.connection, mailboxId: mailboxId, logId: logId, places: places,
        handled: handled, gaps: gaps, givenAgain: givenAgain,
      }),
    }

  action rsTakeOn(r: str, c: int, x: RSPublication): bool = all {
    rs.pending.contains(x), rsWorks(r, c), rs.calls.get((r, x.program, x.verb)).stage == "idle",
    rs' = { ...rs, pending: rs.pending.exclude(Set(x)), calls: rs.calls.set((r, x.program, x.verb), {
      ...RSCALL, stage: "requested", request: x.request, publication: x.publication, replicaConnection: c,
    }) },
    rsg' = rsg, rsKeepCore,
  }

  def rsMessageTime(c: Copy): int =
    if (FAULT == "given-again-by-copy-time" or not(env.stored.keys().contains(c.uid))) c.st
    else env.stored.get(c.uid) / SUB


  def rsStopsAt(r: str, q: RSRequest, n: int): bool =
    (rs.silent.contains(n) and FAULT != "given-again-passes-silent")
      or (not(mbox.lost.contains(n)) and (readAt(n) == NOCOPY or not(rsCanJudge(r, q, copyAt(n)))))
  def rsMayGive(r: str, q: RSRequest, a: RSRecord, c: Copy): bool =
    not(mbox.lost.contains(c.at)) and c.gapTo == 0 and rsMessageTime(c) >= a.givenAgain.since and rsVisible(r, q, c)


  def rsGivenOn(r: str, q: RSRequest, s: str, a: RSRecord): RSRecord =
    val g = a.givenAgain
    val open = copiesOf(s).filter(c => g.next <= c.at and c.at <= g.to)
    val heldUp = if (FAULT == "given-again-stops-at-lost") mbox.lost else Set()
    val left = open.filter(c => c.at >= mbox.first
      and (heldUp.contains(c.at) or rsStopsAt(r, q, c.at) or rsMayGive(r, q, a, c))).map(c => c.at)
    val over = open.filter(c => left.forall(n => c.at < n)).map(c => c.at)
    if (g.givenAt == 0 or FAULT == "given-again-next-stays") a
    else if (left == Set() and FAULT != "empty-stretch-stays") { ...a, givenAgain: RSGIVEN }
    else { ...a, givenAgain: { ...g, next: max2(g.next, maxOf(over) + 1) } }


  def rsHoldsStretch(r: str, q: RSRequest, since: int, c: Copy): bool =
    c.at >= mbox.first and (rs.silent.contains(c.at) or (not(mbox.lost.contains(c.at))
      and (readAt(c.at) == NOCOPY or not(rsCanJudge(r, q, c))
        or (c.gapTo == 0 and rsVisible(r, q, c) and rsSentAt(c) >= since))))
  def rsNextRight(r: str, q: RSRequest, s: str, a: RSRecord): bool =
    val g = a.givenAgain
    val open = copiesOf(s).filter(c => g.next <= c.at and c.at <= g.to)
    g.givenAt == 0 or open.exists(c => open.forall(d => c.at <= d.at) and rsHoldsStretch(r, q, g.since, c))
  def rsNextSkips(r: str, q: RSRequest, s: str, before: RSRecord, after: RSRecord): bool =
    val g = before.givenAgain
    val movedTo = if (after.givenAgain.givenAt == 0) g.to + 1 else after.givenAgain.next
    g.givenAt > 0 and g.mailboxId == mbox.id and copiesOf(s).exists(c =>
      g.next <= c.at and c.at < movedTo and c.at <= g.to and rsHoldsStretch(r, q, g.since, c))
  def rsSentAt(c: Copy): int = env.stored.keys().filter(u => u == c.uid).fold(c.st, (x, u) => env.stored.get(u) / SUB)

  action rsServerSilent(n: int): bool = all {
    allowed("silent"), n >= mbox.first, n <= mbox.last,
    rs' = { ...rs, silent: rs.silent.union(Set(n)) }, rsg' = rsg, env' = spend("silent"),
    log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses, priv' = priv,
    ghost' = ghost,
  }
  action rsServerAnswers(n: int): bool = all {
    rs.silent.contains(n), rs' = { ...rs, silent: rs.silent.exclude(Set(n)) }, rsg' = rsg, rsKeepCore,
  }
  action rsRead(r: str, p: str, verb: str): bool =
    val key = (r, p, verb)
    val call = rs.calls.get(key)
    val q = call.request
    val bucket = verb != "mail" or FAULT != "page-before-bid"
    val endedFirst = SESSIONS.mapBy(s => if (verb == "receipt")
      { ...rs.records.get(s),
        gaps: rs.records.get(s).gaps.filter(g => not(rsEnds(q, g))),
        notedLost: if (FAULT == "receipt-drops-ranges" and q.gaps != Set()) [] else rs.records.get(s).notedLost,
      }
      else rs.records.get(s))
    val own = rsReconciled(q.session, endedFirst.get(q.session), bucket)
    val boxes = Set(q.session).union(rsNames(q.session).intersect(own.unfinished))
    val proposals = boxes.mapBy(s =>
      val reconciled = rsReconciled(s, endedFirst.get(s), bucket)
      val proposed = if (verb == "receipt") rsReceiptRecord(q, s, reconciled)
        else rsGivenOn(r, q, s, rsExpiry(s, q.session, reconciled))
      if (verb == "receipt" and FAULT == "above-row-still-writes"
        and q.places.keys().contains(s) and q.places.get(s).seq > bkt.keys.get(s).num)
        { ...proposed, place: reconciled.place, othersPlace: reconciled.othersPlace }
      else proposed)
    val above = verb == "receipt" and q.context == rs.records.get(q.session).context
      and boxes.exists(s => q.places.keys().contains(s) and q.places.get(s).seq > bkt.keys.get(s).num)
    val over = boxes.filter(s => proposals.get(s).gaps.size() > rsGapLimit)
    val refusal = if (not(rsSettled)) "unavailable"
      else if (q.mailboxId != 0 and q.mailboxId != mbox.id) "other_mailbox"
      else if ((above and FAULT != "above-row-still-writes") or over != Set()) "unavailable"

      else if (verb == "mail" and boxes.exists(s => rsListUnsure(s))) "unavailable"
      else if (verb == "mail" and rsDuty and not(rsInForce(q.session))) "no_list" else ""


    val gapPage = verb == "mail" and refusal == "unavailable" and rsSettled and over != Set()
    val shown = if (over.exists(s => s != q.session)) over.exclude(Set(q.session))
      else if (FAULT == "full-page-waits-with-mail" and rsOwnWaits(q, RSANSWER)) Set() else over
    val todo = if (refusal != "") Set() else boxes.filter(s => proposals.get(s) != rs.records.get(s))

    val openProposals = if (refusal != "" and FAULT != "refusal-keeps-proposals") Map() else proposals
    all {
      rsWorks(r, call.replicaConnection), call.stage == "requested",
      rs' = { ...rs,
        nextGapId: rsNextGapId((refusal == "" or FAULT == "refusal-draws-gap-id")
          and boxes.exists(s => proposals.get(s).gaps.exclude(rs.records.get(s).gaps) != Set())),
        calls: rs.calls.set(key, {
          ...call, stage: if (refusal != "") "committed" else "read", mailboxId: mbox.id, logId: log.id,
          snapshots: boxes.mapBy(s => rs.records.get(s)), proposals: openProposals, todo: todo,
          answer: { ...RSANSWER, status: if (gapPage) "page" else refusal,
            gapsFull: over != Set() and refusal == "unavailable" and rsSettled and FAULT != "full-page-without-word",
            gaps: if (gapPage) shown.fold(Set(), (acc, s) => acc.union(rs.records.get(s).gaps)) else Set(),
            retryAfterMs: if (refusal == "unavailable") RSRETRY else 0 },
        }),
      },
      rsg' = { ...rsg, refusedWrite: rsg.refusedWrite or (above and todo != Set()),
        tells: boxes.fold(rsg.tells, (m, s) => rsTells(m, s, endedFirst.get(s), proposals.get(s), false)),

        wrongStart: rsg.wrongStart
          or (rsSettled and boxes.exists(s => not(rsStartsFit(s, endedFirst.get(s), proposals.get(s), false)))),
        wrongNext: rsg.wrongNext or (verb == "mail" and refusal == ""
          and boxes.exists(s => not(rsNextRight(r, q, s, proposals.get(s)))
            or rsNextSkips(r, q, s, rs.records.get(s), proposals.get(s)))) },
      rsKeepCore,
    }


  action rsCommit(r: str, p: str, verb: str, s: str): bool =
    val key = (r, p, verb)
    val call = rs.calls.get(key)
    val q = call.request
    val before = rs.records.get(s)
    val written = { ...call.proposals.get(s), rev: before.rev + 1 }
    val asRead = before.rev == call.snapshots.get(s).rev
      and rs.records.get(q.session).context == call.snapshots.get(q.session).context
    val stores = (asRead or FAULT == "receipt-no-revision")
      and call.mailboxId == mbox.id and call.logId == log.id and (s == q.session or rsLeads(s, q.session))
    val ordinary = before.mailboxId == written.mailboxId
    val moves = written.place != before.place or (s != q.session
      and written.othersPlace != rsHigher(before.place, before.othersPlace))
      or (s == q.session and written.othersPlace != before.othersPlace)
    val confirmed = before.gaps.filter(g => not(written.gaps.contains(g)) and rsEnds(q, g))
    val cap = if (before.mailboxId == rs.mailboxRecovery.before) rs.mailboxRecovery.through else 0
    val reached = rsHigher(written.place, written.othersPlace).seq
    val ownPlace = written.place.seq
    val keptRanges = before.notedLost.indices().forall(i =>
      val x = before.notedLost[i]
      x.lo.to(if (ordinary) x.hi else min2(x.hi, cap)).forall(n => n <= ownPlace or rsRangeHas(written.notedLost, n)))
    val cutPlace = rsCutRight(before.place, cap)
    val cutOthers = if (verb == "receipt" and s != q.session) rsHigher(cutPlace, rsCutRight(before.othersPlace, cap))
      else rsCutRight(before.othersPlace, cap)
    val named = if (q.places.keys().contains(s)) q.places.get(s) else RSZERO
    all {
      rsWorks(r, call.replicaConnection), call.stage == "read", call.todo.contains(s),
      if (stores) all {
        rs' = { ...rs, records: rs.records.set(s, written), calls: rs.calls.set(key, {
          ...call, todo: call.todo.exclude(Set(s)), stage: if (call.todo == Set(s)) "committed" else "read",
        }) },
        rsg' = {
          ...rsGapsJudged(rsg.tells, s, before, written, confirmed, mbox.id), backward: rsg.backward or (ordinary and
            (written.place.seq < before.place.seq or written.othersPlace.seq < before.othersPlace.seq)),
          wrongContext: rsg.wrongContext
            or (moves and ordinary and q.context != rs.records.get(q.session).context),
          confirmed: rsg.confirmed.union(confirmed.map(g => rsg.tells.get(g.gapId))),
          givenMoved: rsg.givenMoved or (moves and ordinary and q.givenAgain != Set() and q.places == Map()),
          rangeLost: rsg.rangeLost or not(keptRanges)
            or written.gaps.exclude(before.gaps).exists(g =>
              g.lastLost > reached and not(rsRangeHas(written.notedLost, g.lastLost))),
          wrongClip: rsg.wrongClip or (not(ordinary) and not(
            (written.place == cutPlace or (s == q.session and written.place == named and named.seq > cutPlace.seq))
            and (written.othersPlace == cutOthers
              or (s != q.session and written.othersPlace == named and named.seq > cutOthers.seq)))),
          readerBack: rsg.readerBack or (verb == "receipt" and s != q.session
            and written.othersPlace.seq < written.place.seq),
        },
        ghost' = {
          ...ghost, noted: ghost.noted.union(rsNoted(rsg.tells, s, before, written)).filter(n =>
            n._1 != s or not(confirmed.exists(g => if (n._2 < 0)
              rsg.tells.get(g.gapId).causes.exists(c => c._1 == "fanout") and rsGapTime(rsg.tells, written.gaps) < 0
              else rsg.tells.get(g.gapId).causes.contains(("list", n._2))))),
        },
      } else all {
        rs' = { ...rs, calls: rs.calls.set(key, { ...call, stage: "requested", todo: Set() }) },
        rsg' = rsg, ghost' = ghost,
      },
      rsKeepStores,
    }
  action rsNoWrite(r: str, p: str, verb: str): bool =
    val key = (r, p, verb)
    val call = rs.calls.get(key)
    all {
      rsWorks(r, call.replicaConnection), call.stage == "read", call.todo == Set(),
      rs' = { ...rs, calls: rs.calls.set(key, { ...call, stage: "committed" }) },
      rsg' = rsg, rsKeepCore,
    }

  def rsCopyView(q: RSRequest, c: Copy, givenAt: int): RSCopy = {
    session: c.sess, seq: c.at, before: if (c.prev == DIRECT) c.at - 1 else c.prev,
    logId: c.logId, logSeq: c.seq, messageId: c.uid, topic: c.topic, kind: "message", givenAt: givenAt,
    handledElsewhere: if (c.at <= rs.records.get(c.sess).maybeUpTo and c.sess != q.session) "maybe"
      else if (c.sess == q.session and c.at <= rs.records.get(c.sess).othersPlace.seq) "yes" else "no",
  }

  pure def rsPassed(page: RSAnswer, s: str, c: Copy): str -> RSPlace =
    page.through.put(s, rsPlaceAfter(page.through.get(s), c))

  def rsAdvances(q: RSRequest, page: RSAnswer): bool =
    page.through.keys().exists(s => page.through.get(s).seq > rsStart(q, s).seq)

  pure def rsFirstGaps(gaps: Set[RSGap], space: int): Set[RSGap] =
    gaps.filter(g => gaps.filter(x => x.order < g.order).size() < space)

  def rsGapSpace(page: RSAnswer): int =
    (if (FAULT == "page-over-gap-limit") RSGAP_LIMIT else rsGapLimit) - page.gaps.size()


  def rsFoundAt(s: str, before: RSRecord, start: int, found: Set[RSGap]): int =
    val top = found.map(g => g.lastLost).fold(mbox.last + 1, (m, n) => min2(m, n))
    (start + 1).to(mbox.last)
      .filter(n => rsRangeHas(rs.records.get(s).notedLost, n) and not(rsRangeHas(before.notedLost, n)))
      .fold(top, (m, n) => min2(m, n))


  def rsReadingPage(r: str, q: RSRequest, s: str, initial: RSAnswer, cutAt: int): RSAnswer =
    val x = rs.reading
    range(max2(x.after, rsStart(q, s).seq) + 1, mbox.last + 1).foldl(initial, (a, n) =>
      val c = copyAt(n)
      if ((cutAt > 0 and n >= cutAt) or a.more or a.retryAfterMs > 0) a
      else if (x.page.contains(n)) {
        if (a.copies.length() >= RSPAGE) { ...a, more: true }
        else if (not(rsCanJudge(r, q, c))) { ...a, retryAfterMs: RSRETRY }
        else if (c.gapTo > 0 or not(rsVisible(r, q, c))) { ...a, through: rsPassed(a, s, c) }
        else { ...a, copies: a.copies.append(rsCopyView(q, c, 0)), through: rsPassed(a, s, c) }
      }
      else if (x.losses.exists(l => l._1 == n)) { ...a, through: a.through.put(s,
        if (x.put.contains(n)) rsPlaceAfter(a.through.get(s), c) else { ...a.through.get(s), seq: n }) }
      else a)




  def rsMailboxPage(r: str, q: RSRequest, s: str, acc: RSAnswer, before: RSRecord): RSAnswer =
    val gaps = rs.records.get(s).gaps
    val space = rsGapSpace(acc)
    val taken = if (FAULT == "joined-gap-as-found") Set() else before.gaps.exclude(gaps)
    val standing = gaps.filter(g => before.gaps.contains(g) or g.lastLost == 0
      or taken.exists(x => x.mailboxId == g.mailboxId and x.since >= g.since and x.lastLost <= g.lastLost))
    val start = rsStart(q, s).seq
    val cutAt = if (standing.size() > space) start + 1
      else if (gaps.size() > space) rsFoundAt(s, before, start, gaps.exclude(standing)) else 0
    val initial = {
      ...acc, through: acc.through.put(s, rsStart(q, s)),
      gaps: acc.gaps.union(if (cutAt == 0) gaps else rsFirstGaps(standing, space)),
    }
    val page = if (rsReadingFor(r, q, s)) rsReadingPage(r, q, s, initial, cutAt)
      else range(mbox.first, mbox.last + 1).foldl(initial, (a, n) =>
      val c = copyAt(n)
      if (cutAt > 0 and n >= cutAt and FAULT != "page-cut-keeps-copies") a
      else if (a.retryAfterMs > 0 or a.more or c == NOCOPY or c.sess != s or n <= start or mbox.lost.contains(n)) a
      else if (a.copies.length() >= RSPAGE) { ...a, more: true }
      else if (readAt(n) == NOCOPY or not(rsCanJudge(r, q, c))) { ...a, retryAfterMs: RSRETRY }
      else if (c.gapTo > 0 or not(rsVisible(r, q, c))) { ...a, through: rsPassed(a, s, c) }
      else { ...a, copies: a.copies.append(rsCopyView(q, c, 0)), through: rsPassed(a, s, c) })
    val row = bkt.keys.get(s)
    if ((row.num < mbox.first or mbox.lost.contains(row.num)) and row.num > page.through.get(s).seq
      and page.retryAfterMs == 0 and not(page.more) and cutAt == 0 and not(rsReadingFor(r, q, s)))
      { ...page, through: page.through.put(s, { seq: row.num, logId: row.mlog, logSeq: row.mseq }) }
    else page


  def rsThroughRight(q: RSRequest, s: str, c: Copy): RSPlace =
    val start = rsStart(q, s)
    val named = rsCopies(s).filter(d => start.seq < d.at and d.at < c.at and not(rsNoNumber(d))).map(d => d.at)
    if (not(rsNoNumber(c)) or start.seq == c.at) rsPlaceOf(c)
    else { ...(if (named == Set()) start else rsPlaceOf(copyAt(maxOf(named)))), seq: c.at }

  def rsGapsLeft(page: RSAnswer, s: str): Set[RSGap] = rs.records.get(s).gaps.exclude(page.gaps)



  def rsWithGiven(r: str, q: RSRequest, page: RSAnswer): RSAnswer =
    val boxes = rsBoxes(q.session)
    val numbers = range(mbox.first, mbox.last + 1)
    val order = if (FAULT != "given-again-by-mailbox") numbers
      else numbers.select(n => copyAt(n).sess != q.session).concat(numbers.select(n => copyAt(n).sess == q.session))
    order.foldl((page, false), (acc, n) =>
      val a = acc._1
      val c = copyAt(n)
      val limit = a.givenAgain.length() >= RSGIVEN_PAGE and FAULT != "given-again-over-limit"
      val full = a.copies.length() + a.givenAgain.length() >= RSPAGE and FAULT != "given-again-past-room"
      if (acc._2 or not(boxes.contains(c.sess))) acc
      else
        val stretch = rs.records.get(c.sess).givenAgain
        if (stretch.givenAt == 0 or n < stretch.next or n > stretch.to) acc
        else if (mbox.lost.contains(n) and FAULT != "given-again-stops-at-lost"
          and not(rsStopsAt(r, q, n))) acc
        else if (limit or full) (a, true)
        else if (FAULT == "given-again-waits-for-gap" and rsGapsLeft(page, c.sess) != Set()) acc
        else if (readAt(n) == NOCOPY or rsStopsAt(r, q, n)) (a, FAULT != "given-again-passes-unjudged")
        else if (c.gapTo > 0 or rsMessageTime(c) < stretch.since or not(rsVisible(r, q, c))) acc
        else ({ ...a, givenAgain: a.givenAgain.append(rsCopyView(q, c, stretch.givenAt)) }, false))._1

  def rsGivenRight(r: str, q: RSRequest, page: RSAnswer): Set[int] =
    val open = rsBoxes(q.session).fold(Set(), (acc, s) =>
      val g = rs.records.get(s).givenAgain
      acc.union(copiesOf(s).filter(c => (rsCopies(s).contains(c) or (rs.silent.contains(c.at) and c.at >= mbox.first))
        and g.givenAt > 0 and g.next <= c.at and c.at <= g.to)))
    val shut = open.filter(c => rs.silent.contains(c.at) or readAt(c.at) == NOCOPY or not(rsCanJudge(r, q, c)))
      .map(c => c.at)
    val may = open.filter(c => c.gapTo == 0 and rsSentAt(c) >= rs.records.get(c.sess).givenAgain.since
      and shut.forall(n => c.at < n) and rsVisible(r, q, c)).map(c => c.at)
    may.filter(n => may.filter(m => m < n).size() < min2(RSGIVEN_PAGE, RSPAGE - page.copies.length()))

  def rsPageEnded(page: RSAnswer): bool =
    page.more or page.retryAfterMs > 0 or page.through.keys().exists(s => rsGapsLeft(page, s) != Set())



  def rsPage(r: str, q: RSRequest, before: str -> RSRecord): RSAnswer =
    val boxes = rsBoxes(q.session)
    val asRead = boxes.mapBy(s => if (before.keys().contains(s)) before.get(s) else rs.records.get(s))
    val empty = {
      ...RSANSWER, status: "page", hostHandled: if (q.after == Map()) rs.records.get(q.session).handled else RSHANDLED,
    }
    val inherited = ["s1", "s2", "s3"].select(n => SESSIONS.contains(n)).foldl(empty, (a, s) =>
      if (s == q.session or not(boxes.contains(s))) a
      else if (rsPageEnded(a) and FAULT != "page-goes-on-behind-cut") { ...a, through: a.through.put(s, rsStart(q, s)) }
      else rsMailboxPage(r, q, s, a, asRead.get(s)))
    val waits = FAULT != "own-mail-first" and rsOwnWaits(q, inherited)
    val leaves = FAULT == "page-leaves-mailbox-out"
      and inherited.gaps.size() + rs.records.get(q.session).gaps.size() > rsGapLimit
    val stops = leaves or (FAULT != "own-mail-first" and rsPageEnded(inherited))
    val own = if (stops or (waits and FAULT != "own-gaps-while-waiting")) inherited
      else if (waits) { ...inherited, gaps: inherited.gaps.union(
        rsFirstGaps(rs.records.get(q.session).gaps, rsGapSpace(inherited))) }
      else rsMailboxPage(r, q, q.session, inherited, asRead.get(q.session))
    val reached = if (own.through.keys().contains(q.session)) own.through.get(q.session).seq else 0
    val cut = boxes.exists(s => rsGapsLeft(own, s) != Set())
    val more = own.more or (cut and (not(waits) or rsPageEnded(inherited)) and own.retryAfterMs == 0
      and (rsAdvances(q, own) or FAULT == "more-without-progress"))
    val ordinary = { ...own, more: more, retryAfterMs:
      if ((waits or cut or reached < q.reach) and not(more)) RSRETRY else own.retryAfterMs }
    rsWithGiven(r, q, ordinary)



  def rsGapEnd(s: str, g: RSGap, start: int, stood: Set[RSGap]): int =
    val told = rsg.tells.get(g.gapId)
    val older = stood.exclude(rs.records.get(s).gaps).map(x => rsg.tells.get(x.gapId)).exists(x =>
      x.causes.union(x.numbers.map(n => ("number", n))) != Set() and x.causes.subseteq(told.causes)
        and x.numbers.subseteq(told.numbers))
    if (g.lastLost == 0 or stood.contains(g) or told.causes != Set() or older) start
    else told.numbers.filter(n => n > start).fold(g.lastLost, (m, n) => min2(m, n)) - 1
  def rsReceiptAnswer(q: RSRequest): RSAnswer = {
    ...RSANSWER, status: "success", places: rsBoxes(q.session).mapBy(s => rsPlace(s, q.session)),
  }


  action rsMake(r: str, p: str, verb: str): bool =
    val key = (r, p, verb)
    val call = rs.calls.get(key)
    val q = call.request
    val bucket = FAULT != "page-before-bid"
    val boxes = rsBoxes(q.session)
    val stands = call.mailboxId == mbox.id and call.logId == log.id and (call.answer.status != "" or verb != "mail"
      or boxes.forall(s =>
        rsReconciled(s, rs.records.get(s), bucket) == rs.records.get(s)
          and rsExpiry(s, q.session, rs.records.get(s)) == rs.records.get(s)
          and rsGivenOn(r, q, s, rs.records.get(s)) == rs.records.get(s) and not(rsListUnsure(s))))
    val body =
      if (call.answer.status == "page" and FAULT == "full-page-gives-again") rsWithGiven(r, q, call.answer)
      else if (call.answer.status != "") call.answer
      else if (not(rsLogin(r, call.replicaConnection).knownEnd) and FAULT != "endless-ok")
        { ...RSANSWER, status: "unavailable", retryAfterMs: RSRETRY }
      else if (verb == "receipt") rsReceiptAnswer(q)
      else rsPage(r, q, call.snapshots)
    val answer = { ...body, requestId: q.requestId, mailboxId: mbox.id, logId: log.id, context: q.context }
    val page = answer.status == "page" and answer.through != Map()
    val gapsOf = boxes.mapBy(s => answer.gaps.filter(g => g.session == s))
    val said = rsg.confirmed.union(answer.gaps.map(g => rsg.tells.get(g.gapId)))




    def outOf(s: str): Set[int] =
      answer.copies.indices().filter(i => answer.copies[i].session == s).map(i => answer.copies[i].seq)
    val ended = boxes.filter(n => n != q.session and answer.through.keys().contains(n)
      and (rsCopies(n).exists(c => c.at > answer.through.get(n).seq
        and (answer.copies.length() >= RSPAGE or readAt(c.at) == NOCOPY or not(rsCanJudge(r, q, c))))
        or (rsGapsLeft(answer, n) != Set() and answer.gaps.size() == rsGapLimit)))
    val behind = boxes.filter(s =>
      if (s == q.session) ended != Set() else ended.exists(n => rsSlot(n) < rsSlot(s)))
    def bare(s: str): bool = outOf(s) == Set() and answer.gaps.intersect(rs.records.get(s).gaps) == Set()
      and (if (s == q.session) not(answer.through.keys().contains(s))
        else answer.through.keys().contains(s) and answer.through.get(s) == rsStart(q, s))
    val later = boxes.filter(s => bare(s) and (behind.contains(s) or (s == q.session and rsMayWait(s))))
    val owed = boxes.filter(s => not(later.contains(s))
      and (rsGapsLeft(answer, s) == Set() or answer.gaps.size() != rsGapLimit))
    val stood = boxes.mapBy(s => if (call.snapshots.keys().contains(s)) call.snapshots.get(s).gaps else Set())
    val reads = verb == "mail" and rsReads(r, p)
    val had = rsg.readOut.union(boxes.fold(Set(), (acc, s) => acc.union(outOf(s).map(n => (s, n)))))
    val source = rs.reading.sess
    all {
      rsWorks(r, call.replicaConnection), call.stage == "committed",
      not(reads) or rs.reading.stage == "noted" or not(rsReadingHolds),
      if (stands) all {
        rs' = {
          ...rs, calls: rs.calls.set(key, RSCALL),
          outbox: rs.outbox.union(Set({
            replica: r, program: p, verb: verb, publication: call.publication,
            replicaConnection: call.replicaConnection, programConnection: q.connection, answer: answer,
            stage: "made", sentAt: -1,
          })),
          last: { replica: r, program: p, verb: verb, request: q, answer: answer },
          reading: if (reads) rsReadingOut else rs.reading,
        },
        rsg' = {
          ...rsg, readOut: if (page and env.profile == "readSide") had else rsg.readOut,
          skipped: rsg.skipped or (reads and page and answer.through.keys().contains(source)
            and rsReadingSkips(source, answer.through.get(source).seq,
              had.filter(y => y._1 == source).map(y => y._2))),
          earlyOwn: rsg.earlyOwn
            or (page and rsMustWait(q.session, answer) and answer.through.keys().contains(q.session)),
          stranded: rsg.stranded or (page and rsg.handovers.filter(h => h._2 == q.session).exists(h =>
            rsCopies(h._1).exists(c => c.at > rsHandledTo(h._1, q.session))
              and not(answer.through.keys().contains(h._1)))),
          expiredUntold: rsg.expiredUntold or (page and owed.exists(s => copiesOf(s).exists(c =>
            c.at > rsPlace(s, q.session).seq
              and (c.at < mbox.first or mbox.lost.contains(c.at))
              and (c.at <= bkt.keys.get(s).num or rsCopies(s).exists(x => x.at > c.at))
              and not(said.exists(t => t.gap.session == s and (t.gap.mailboxId == mbox.id
                  or (t.gap.mailboxId == rs.mailboxRecovery.before and c.at <= rs.mailboxRecovery.through))
                and t.numbers.contains(c.at)))))),
          entryUntold: rsg.entryUntold or (page and owed.exists(s => rsEntries(s).exists(c =>
            c.at > rsPlace(s, q.session).seq and not(said.exists(t =>
              t.gap.session == s and t.gap.mailboxId == mbox.id and t.numbers.contains(c.at)))))),
          wrongThrough: rsg.wrongThrough or (page and answer.through.keys().exists(s =>
            val through = answer.through.get(s)
            val place = rsPlace(s, q.session)
            through != place and (if (copyAt(through.seq).sess == s and readAt(through.seq) != NOCOPY)
              through != rsThroughRight(q, s, copyAt(through.seq))
              else not(copiesOf(s).map(c => rsPlaceOf(c)).union(Set(place, RSZERO)).exists(x =>
                x.seq <= through.seq and through == { ...x, seq: through.seq }))))),
          wrongPair: rsg.wrongPair or (answer.gapsFull and not(call.snapshots.keys().exists(s =>
            rsNoRoom(call.snapshots.get(s).gaps, call.mailboxId)))),
          wrongFull: rsg.wrongFull or answer.gaps.size() > rsGapLimit
            or (answer.status == "page" and not(page) and (answer.gaps == Set() or answer.copies.length() > 0
              or answer.givenAgain.length() > 0 or answer.more or answer.retryAfterMs == 0))
            or (answer.status == "page" and answer.gapsFull == page),
          wrongGiven: rsg.wrongGiven or (page and (answer.givenAgain.indices().map(i => answer.givenAgain[i].seq)
              != rsGivenRight(r, q, answer)
            or answer.givenAgain.length() != rsGivenRight(r, q, answer).size())),
          wrongCut: rsg.wrongCut or (page and (behind.exists(s => not(bare(s))) or boxes.exists(s =>
              val named = answer.through.keys().contains(s)
              val shown = answer.gaps.intersect(rs.records.get(s).gaps)
              (not(named) and (shown != Set() or not(later.contains(s))))
                or (named and not(later.contains(s)) and rsGapsLeft(answer, s).exists(g =>
                  answer.gaps.size() != rsGapLimit or shown.exists(x => x.order > g.order)
                    or answer.through.get(s).seq > max2(rsStart(q, s).seq,
                      rsGapEnd(s, g, rsStart(q, s).seq, stood.get(s)))))))),
          wrongEnd: rsg.wrongEnd or (page and (if (answer.more) answer.retryAfterMs > 0 or not(rsAdvances(q, answer))
            else answer.retryAfterMs == 0 and (not(answer.through.keys().contains(q.session))
              or boxes.exists(s => rsGapsLeft(answer, s) != Set())))),
          lookUntold: rsg.lookUntold or (page and rsg.dealt == log.id and owed.exists(s =>
            said.filter(t => t.gap.session == s and t.causes.contains(("log", log.id))).size() != 1)),
          lossUntold: rsg.lossUntold or (page and rsg.losses.exists(l => owed.contains(l._1)
            and l._3 == (if (l._2 == "log") log.id else if (l._2 == "mailbox") mbox.id
              else if (l._2 == "records") rs.recordsId else bkt.bid)
            and not(said.exists(t => t.gap.session == l._1 and t.causes.contains((l._2, l._3)))))),
          leaked: rsg.leaked or (priv.counted and not(q.sees.contains("P"))
            and rsTexts(answer).exists(c => c.topic == "A")),
        },
        ghost' = if (not(page)) ghost else {
          ...ghost, pageMiss: ghost.pageMiss.union(owed.filter(s =>
            missed(ghost.noted, s, rsGapNumber(rsg.tells, gapsOf.get(s)), rsGapTime(rsg.tells, gapsOf.get(s))))),
        },
      } else all {
        rs' = { ...rs, calls: rs.calls.set(key, { ...call, stage: "requested" }) }, rsg' = rsg, ghost' = ghost,
      },
      rsKeepStores,
    }


  action rsSend(x: RSOutbound): bool =
    val l = rsLogin(x.replica, if (FAULT == "old-answer-new-conn") rs.replicas.get(x.replica).connection
      else x.replicaConnection)
    all {
      rs.outbox.contains(x), x.stage == "made", rsRuns(x.replica),
      l.connection > 0, env.now <= l.end + l.late + CLOSING,
      rs' = { ...rs, outbox: rs.outbox.exclude(Set(x)).union(Set({ ...x, stage: "sent", sentAt: env.now })) },
      rsg' = rsg, rsKeepCore,
    }



  pure def rsHostTells(pg: RSProgram, shown: Set[RSGap], news: Set[RSGap]): RSProgram = {
    ...pg, gaps: pg.gaps.union(shown.map(g => rsGapAck(g))), saved: pg.saved.union(shown.map(g => g.gapId)),
    said: news.fold(pg.said, (m, g) => m.put(g.gapId, 1 + (if (m.keys().contains(g.gapId)) m.get(g.gapId) else 0))),
  }
  pure def rsHostPage(pg: RSProgram, gaps: Set[RSGap]): RSProgram =
    rsHostTells(pg, gaps, gaps.filter(g => not(pg.saved.contains(g.gapId))))
  pure def rsHostList(pg: RSProgram, list: RSListId, gaps: Set[RSGap]): RSProgram =
    if (gaps == Set() or (list == pg.passed and FAULT != "list-gap-each-time")) pg
    else
      val told = if (FAULT == "list-gap-by-id") rsHostPage(pg, gaps) else rsHostTells(pg, gaps, gaps)
      { ...told, passed: list, saved: if (FAULT == "list-gap-not-saved") pg.saved else told.saved }



  action rsDeliver(x: RSOutbound): bool =
    val pg = rs.programs.get(x.program)
    val a = x.answer
    val awaited = pg.waits.get(x.verb) == a.requestId
    val page = awaited and a.status == "page"
    val listed = awaited and x.verb == "list" and Set("stored", "changed").contains(a.status)
    val named = rsNamed(a.logId, a.list)
    val pg1 = if (awaited) { ...pg, waits: pg.waits.set(x.verb, 0) } else pg
    val leaks = rsTexts(a).filter(c => c.topic == "A" and priv.counted and not(pg.sees.contains("P")))
    val here = a.gaps.map(g => rsg.tells.get(g.gapId))
    val withList = { ...(if (FAULT == "host-saves-list-alone") pg1 else rsHostList(pg1, named, a.gaps)),
      host: { ...rsHostWith(a.logId, a.list), agent: pg.host.agent }, lastWrite: -1 }
    val owed = if (FAULT == "first-last-write-kept" and pg.lastWrite >= 0) pg.lastWrite
      else if (FAULT == "null-last-write-left-out" and a.lastWrite == 0) -1 else a.lastWrite
    all {
      rs.outbox.contains(x), x.stage == "sent", pg.up, pg.connection == x.programConnection,
      rs' = {
        ...rs, outbox: rs.outbox.exclude(Set(x)),
        programs: rs.programs.set(x.program,

          if (page and a.gapsFull) {
            ...rsHostPage(pg1, a.gaps), full: pg.full.union(a.gaps.map(g => rsGapAck(g))),
          }
          else if (page) {
            ...rsHostPage(pg1, a.gaps), firstPage: true, mailboxId: a.mailboxId, logId: a.logId,
            places: a.through.keys().fold(if (pg.mailboxId == a.mailboxId) pg.places else Map(),
              (m, s) => m.put(s, a.through.get(s))),
            given: pg.given.union(a.givenAgain.indices().map(i =>
              { givenAt: a.givenAgain[i].givenAt, session: a.givenAgain[i].session, seq: a.givenAgain[i].seq })),
          }
          else if (awaited and a.status == "other_mailbox") { ...pg1, mailboxId: 0, places: Map() }
          else if (listed) withList
          else if (awaited and x.verb == "list" and a.status == "no_list")
            { ...pg1, host: { ...pg.host, wholeStay: a.stay }, lastWrite: owed }
          else pg1),
      },
      ghost' = {
        ...ghost, leaks: ghost.leaks.union(leaks.map(c => (pg.session, c.messageId))),
        told: if (page or listed) ghost.told.union(here.fold(Set(), (acc, t) => acc.union(
          t.causes.filter(c => c._1 == "list").map(c => (t.gap.session, a.logId, c._2))))) else ghost.told,
        timeTold: if (page or listed) ghost.timeTold.union(here.filter(t => t.causes.exists(c => c._1 == "fanout"))
          .map(t => (t.gap.session, a.logId, t.gap.noted))) else ghost.timeTold,
      },
      rsg' = {
        ...rsg, hostMiss: rsg.hostMiss or (page and here.exists(t => pg.gaps.contains(rsGapAck(t.gap))
          and not(rsg.told.exists(y => y._1 == x.program and y._2.gap.gapId == t.gap.gapId
            and t.causes.subseteq(y._2.causes) and t.numbers.subseteq(y._2.numbers))))),
        told: if (page) rsg.told.union(here.map(t => (x.program, t)))
          else if (listed) rsg.told.union(here.filter(t => withList.saved.contains(t.gap.gapId))
            .map(t => (x.program, t)))
          else rsg.told,
        heard: if ((page or listed) and a.gaps != Set()) rsg.heard.append({ program: x.program,
          list: if (listed) named else RSNOLIST, gaps: a.gaps.map(g => g.gapId) }) else rsg.heard,
        savedAlone: rsg.savedAlone or (listed and withList.host.base == named and named != pg.passed
          and a.gaps.exists(g => not(withList.saved.contains(g.gapId)))),
        toldTwice: rsg.toldTwice or (page and a.gaps.exists(g => not(pg.saved.contains(g.gapId))
          and rsg.told.exists(y => y._1 == x.program and y._2.gap.gapId == g.gapId))),
      },
      rsKeepStores,
    }


  action rsListAnswer(p: str, list: RSListId, gaps: Set[RSGap]): bool =
    val takenIn = rsHostList(rs.programs.get(p), list, gaps)
    all {
      not(rsDuty), rs.programs.get(p).up, gaps.size() <= 1, gaps.subseteq(rs.records.get(rsSession(p)).gaps),
      rs' = { ...rs, programs: rs.programs.set(p, takenIn) },
      rsg' = {
        ...rsg, heard: rsg.heard.append({ program: p, list: list, gaps: gaps.map(g => g.gapId) }),
        told: rsg.told.union(gaps.filter(g => takenIn.saved.contains(g.gapId)).map(g => (p, rsg.tells.get(g.gapId)))),
      },
      rsKeepCore,
    }

  action rsGiveUp(p: str, verb: str): bool = all {
    rs.programs.get(p).waits.get(verb) != 0,
    rs' = { ...rs, programs: rs.programs.set(p, {
      ...rs.programs.get(p), waits: rs.programs.get(p).waits.set(verb, 0),
    }) },
    rsg' = rsg, rsKeepCore,
  }





  action rsListRead(r: str, p: str, ts: Set[str]): bool =
    val pg = rs.programs.get(p)
    val e = rsLastEntry(pg.session)
    val after = listNum(pg.session, log.last + 1)
    all {
      not(rsDuty), rsLogDrawn or FAULT == "list-write-before-log-ready",
      allowed("follow"), pg.up, pg.context == ses.get(pg.session).gen, rsWorks(r, rs.replicas.get(r).connection),
      rs.lists.get((r, p)).stage == "idle", e != NOLIST, e.topic == "", ts != e.topics,
      rs' = { ...rs, lists: rs.lists.set((r, p), {
        ...RSLISTJOB, stage: "read", session: pg.session, connection: rs.replicas.get(r).connection,
        next: { ...rs.copies.get(pg.session), writing: { ...NOWRITING, logId: log.id, after: after,
          entry: listEntry(0, pg.session, ts, pg.context, pg.sees, 0, rsRestsOn(rsLast(pg.session))) } },
      }) },
      env' = spend("follow"),
      rsg' = rsg, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses,
      priv' = priv, ghost' = ghost,
    }
  action rsListStore(r: str, p: str): bool =
    val x = rs.lists.get((r, p))
    val w = x.next.writing
    val s = rsSession(p)
    val q = log.last + 1
    val u = env.uid + 1
    val stores = w.logId == log.id and (listNum(s, q) == w.after or FAULT == "list-no-condition")
    val e = {
      ...w.entry, uid: u, fw: q, write: u, firstWrite: u, count: rsCount(rs.copies.get(s)) + 1,
      built: rs.copies.get(s).newest.entry.write, before: w.after, stay: rs.stays.get(s),
    }
    all {
      rsLogDrawn or FAULT == "list-write-before-log-ready",
      x.stage == "read", rsWorks(r, x.connection),
      log' = if (stores) { ...log, last: q, ents: log.ents.put(q, e) } else log,
      env' = if (stores) { ...env, uid: u, stored: stamp } else env,
      rs' = { ...rs, lists: rs.lists.set((r, p), RSLISTJOB),
        copies: if (stores) rs.copies.set(s, rsCopyNow(s, q, e)) else rs.copies },
      rsg' = rsg, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses,
      priv' = priv, ghost' = ghost,
    }


  pure def rsPublished(st: ReadServiceState, p: str, verb: str, q: RSRequest): ReadServiceState = {
    ...st, nextRequestId: max2(st.nextRequestId, q.requestId + 1), nextPublication: st.nextPublication + 1,
    programs: st.programs.set(p, { ...st.programs.get(p), waits: st.programs.get(p).waits.set(verb, q.requestId) }),
    pending: st.pending.union(Set({ publication: st.nextPublication, program: p, verb: verb, request: q })),
  }
  action rsListAsk(p: str, id: int, ask: RSListAsk): bool =
    val pg = rs.programs.get(p)
    val q = {
      ...RSREQUEST, requestId: id, session: pg.session, context: pg.context, sees: pg.sees,
      connection: pg.connection, ask: ask,
    }
    val topics = if (ask.whole) ask.add else pg.host.agent.union(ask.add).exclude(ask.remove)
    val pg1 = { ...pg, host: { ...pg.host, agent: topics } }
    all {
      allowed("follow"), pg.up, pg.context == ses.get(pg.session).gen, id > 0, pg.waits.get("list") == 0,
      rs' = rsPublished({ ...rs, programs: rs.programs.set(p, pg1) }, p, "list", q),
      env' = spend("follow"),
      rsg' = if (ask.whole) { ...rsg, wholeSent: rsg.wholeSent.union(Set((id, env.uid))) } else rsg,
      log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire,
      ses' = ses, priv' = priv, ghost' = ghost,
    }
  action rsListOpen(r: str, s: str, renews: bool): bool = all {
    rsWorks(r, rs.replicas.get(r).connection), rs.lists.get((r, s)).stage == "idle",
    not(renews) or allowed("renewal"),
    rs' = { ...rs, lists: rs.lists.set((r, s), {
      ...RSLISTJOB, stage: "look", session: s, connection: rs.replicas.get(r).connection, renews: renews,
    }) },
    env' = if (renews) spend("renewal") else env,
    rsg' = rsg, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire,
    ses' = ses, priv' = priv, ghost' = ghost,
  }

  def rsMarksOf(ks: Set[(str, str)]): Set[(str, (str, int))] =
    ks.filter(k => rs.lists.get(k).noted and rs.lists.get(k).mark._1 != "")
      .map(k => (rs.lists.get(k).session, rs.lists.get(k).mark))



  def rsListCause(r: str, k: str, j: RSListJob): (str, int) =
    val s = j.session
    val id = if (j.cause._1 == "back")
        10 * j.copy.newest.entry.firstWrite
          + rsg.vanished.filter(v => v._1 == s and v._4 == j.copy.newest.entry.firstWrite).size()
      else if (j.cause._1 == "whole") j.owns
      else if (j.cause._1 == "row") 10 * j.cause._2 + log.id
      else rs.calls.get((r, k, "list")).request.requestId
    val overtaken = RSJOBS.filter(x => x != (r, k) and rs.lists.get(x).session == s
      and (not(rsWorks(x._1, rs.lists.get(x).connection)) or rs.lists.get(x).copy.rev != rs.copies.get(s).rev))
    val before = rsg.stopped.union(rsMarksOf(overtaken))
      .filter(x => x._1 == s and x._2._1 == j.cause._1 and x._2._2 / 100 == id).map(x => x._2._2 + 1)
    (j.cause._1, max2(100 * id, maxOf(before)))

  def rsListStart(r: str, k: str, j: RSListJob): (int, bool) =
    val unknown = ((env.now - MAXAGE) * 5000, true)
    if (j.cause._1 == "whole") (j.copy.whole.since * 5000, false)
    else if (j.cause._1 != "base") unknown
    else rsg.kept.filter(x => x._1 == "log" and x._3 == log.id
        and x._2 == rs.calls.get((r, k, "list")).request.ask.base.logId)
      .fold(unknown, (acc, x) => (x._4 * 5000, false))

  def rsBaseLost(s: str, b: RSListId): bool =
    b.seq >= log.first and rsg.vanished.contains((s, b.logId, b.seq, b.write))
      and not(b.seq <= log.last and ent(b.seq).sess == s and ent(b.seq).firstWrite == b.write)
  action rsListLook(r: str, k: str): bool =
    val caller = RSPROGRAMS.contains(k)
    val call = if (caller) rs.calls.get((r, k, "list")) else RSCALL
    val oldJob = rs.lists.get((r, k))
    val j = if (oldJob.stage == "idle") {
      ...RSLISTJOB, stage: "look", session: call.request.session, connection: call.replicaConnection,
    } else oldJob
    val ahead = {
      ...rsListNext(j, call.request, caller), copy: rs.copies.get(j.session),
      seenLog: log.id, seenRecords: rs.recordsId, seenMbox: mbox.id,
      was: { owns: j.owns, change: j.change, dropped: j.dropped },
    }
    val s = j.session
    val a = rs.records.get(s)
    val draws = Set("presence", "put").contains(ahead.stage) and ahead.next.writing.entry.write == env.uid + 1
    val notes = ahead.stage == "note"
    val added = if (notes) ahead.record.gaps.exclude(a.gaps) else Set()
    val listed = notes and ahead.cause._1 != "store"
    val decides = caller and (draws or ahead.status == "changed")
    val found = if (notes) rsTells(rsg.tells, s, a, ahead.record, false) else rsg.tells
    val tells = if (not(listed)) found else added.fold(found, (m, g) => m.put(g.gapId, {
      ...found.get(g.gapId), causes: found.get(g.gapId).causes.union(Set(rsListCause(r, k, ahead))),
    }))
    all {
      (oldJob.stage == "look" or (caller and oldJob.stage == "idle" and call.stage == "requested")),
      rsWorks(r, j.connection),
      rs' = { ...rs, nextGapId: rsNextGapId(added != Set()),
        lists: rs.lists.set((r, k), if (listed) { ...ahead, mark: rsListCause(r, k, ahead) } else ahead) },
      env' = if (draws) { ...env, uid: env.uid + 1 } else env,
      rsg' = {
        ...rsg, tells: tells, wrongStart: rsg.wrongStart or (notes and not(rsStartsFitWith(s, a, ahead.record,
          false, if (listed) Set(rsListStart(r, k, ahead)) else Set()))),
        undone: rsg.undone or (caller and draws and call.request.ask.whole and rsg.wholeSent.exists(x =>
          x._1 == call.request.requestId and rs.copies.get(s).newest.entry.firstWrite > x._2)),
        baseLost: if (not(decides)) rsg.baseLost
          else if (rsBaseLost(s, call.request.ask.base)) rsg.baseLost.union(Set((r, k)))
          else rsg.baseLost.exclude(Set((r, k))),
      },
      log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire,
      ses' = ses, priv' = priv, ghost' = ghost,
    }

  action rsListNote(r: str, k: str): bool =
    val j = rs.lists.get((r, k))
    val s = j.session
    val a = rs.records.get(s)
    val fits = j.record.gaps.size() <= rsGapLimit
    val stands = a.rev == j.recordRev and log.id == j.seenLog and rs.recordsId == j.seenRecords
    val written = { ...j.record, rev: a.rev + 1 }
    val news = written.gaps.exclude(a.gaps)
    val answers = Set("base", "whole").contains(j.cause._1)
    all {
      j.stage == "note", rsWorks(r, j.connection),
      if (stands and fits) all {
        rs' = {
          ...rs, records: rs.records.set(s, written), versions: rsVersions,
          lists: rs.lists.set((r, k), {
            ...j, stage: "look", noted: j.cause._1 != "store",
            baseNoted: j.baseNoted or Set("base", "high").contains(j.cause._1),
            wholeNoted: j.wholeNoted or j.cause._1 == "whole", gaps: if (answers) j.gaps.union(news) else j.gaps,
          }),
        },
        rsg' = rsGapsJudged(rsg.tells, s, a, written, Set(),
          if (FAULT == "judged-by-present-mailbox") mbox.id else j.seenMbox),
        ghost' = { ...ghost, noted: ghost.noted.union(rsNoted(rsg.tells, s, a, written)) },
      } else all {
        rs' = { ...rs, lists: rs.lists.set((r, k), if (fits) { ...j, stage: "look" }
          else rsListEnd({ ...j, full: true }, "unavailable", NOLISTED)) },
        rsg' = rsg, ghost' = ghost,
      },
      rsKeepStores,
    }

  def rsSignedOver(s: str, id: int): (int, int, int, int, int, int) =
    (id, log.id, rs.recordsId, rs.stays.get(s), rs.copies.get(s).newest.entry.write, rsLastEntry(s).write)

  action rsListPresence(r: str, p: str, stored: bool): bool =
    val j = rs.lists.get((r, p))
    val s = j.session
    val id = rs.calls.get((r, p, "list")).request.requestId
    val after = if (not(stored) and FAULT != "unconfirmed-presence-goes-on") rsListEnd(j, "unavailable", NOLISTED)
      else { ...j, stage: if (FAULT == "presence-at-each-start" and j.status != "") "answer" else "put" }
    all {
      j.stage == "presence", rsWorks(r, j.connection),
      rs' = {
        ...rs, lists: rs.lists.set((r, p), after),
        presence: if (stored) rs.presence.set(s, id) else rs.presence,
      },
      rsg' = if (stored) { ...rsg, signed: rsg.signed.union(Set(rsSignedOver(s, id))) } else rsg,
      rsKeepCore,
    }

  action rsListPut(r: str, k: str): bool =
    val j = rs.lists.get((r, k))
    val s = j.session
    val c = rs.copies.get(s)
    val stands = rs.recordsId == j.seenRecords and log.id == j.seenLog
      and (c.rev == j.copy.rev or FAULT == "list-no-condition")
    val written = { ...j.next, rev: c.rev + 1 }
    val e = written.newest.entry
    val done = written.writing.why == "" and e.write == j.owns and j.change
    val clears = c.whole.on and not(written.whole.on)
    val q = if (RSPROGRAMS.contains(k)) rs.calls.get((r, k, "list")).request else RSREQUEST
    val signsOn = q.ask.start and j.change and written.writing.why == "change" and written.writing.entry.write == j.owns
    val after = { ...j, copy: written, noted: false }
    all {
      j.stage == "put", rsWorks(r, j.connection),
      rsLogDrawn or FAULT == "list-write-before-log-ready",
      if (stands) all {
        rs' = { ...rs, copies: rs.copies.set(s, written), versions: rsVersions, lists: rs.lists.set((r, k),
          if (done) rsListEnd(after, if (e.ended) "ended" else "stored", written.newest)
          else { ...after, stage: "look" }) },
        rsg' = {
          ...rsg, wholeLost: rsg.wholeLost or (clears and not(j.wholeNoted)),
          answered: if (done) rsg.answered.union(Set((s, e.firstWrite, e.count))) else rsg.answered,
          handovers: rsg.handovers.filter(x => x._1 != s or written.newest.seq == 0 or e.topic == x._2),
          listFirst: rsg.listFirst or (signsOn and not(rsg.signed.exists(x => x._1 == q.requestId))),
        },
      } else all {
        rs' = { ...rs, lists: rs.lists.set((r, k), {
          ...j, stage: "look", owns: j.was.owns, change: j.was.change, dropped: j.was.dropped,
        }), presence: if (FAULT == "presence-withdrawn") rs.presence.set(s, 0) else rs.presence },
        rsg' = { ...rsg, stopped: rsg.stopped.union(rsMarksOf(Set((r, k)))) },
      },
      rsKeepCore,
    }

  action rsListSend(r: str, k: str): bool =
    val j = rs.lists.get((r, k))
    val w = rs.copies.get(j.session).writing
    val sends = w.why != "" and w.entry.write == j.owns and w.logId == log.id
    all {
      j.stage == "send", rsWorks(r, j.connection),
      rsLogDrawn or FAULT == "list-write-before-log-ready",
      rs' = if (not(sends)) { ...rs, lists: rs.lists.set((r, k), { ...j, stage: "look" }) }
        else { ...rs, lists: rs.lists.set((r, k), { ...j, stage: "sent" }), sends: rs.sends.union(Set({
          replica: r, key: k, connection: j.connection, after: w.after, stage: "out", seq: 0, sentAt: env.now,
          entry: w.entry,
        })) },
      rsg' = rsg, rsKeepCore,
    }
  action rsListLand(x: RSListSend): bool =
    val s = x.entry.sess
    val q = log.last + 1
    val u = env.uid + 1
    val accepts = x.after == rsLast(s).seq or FAULT == "list-no-condition"
    val landed = { ...rsLanded(x.entry, u, q), before: x.after }
    all {
      rs.sends.contains(x), x.stage == "out",
      log' = if (accepts) { ...log, last: q, ents: log.ents.put(q, landed) } else log,
      env' = if (accepts) { ...env, uid: u, stored: stamp } else env,
      rs' = { ...rs, sends: rs.sends.exclude(Set(x)).union(Set(
        if (accepts) { ...x, stage: "stored", seq: q, entry: landed }
        else { ...x, stage: "refused", seq: rsLast(s).seq })) },
      rsg' = rsg, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire,
      ses' = ses, priv' = priv, ghost' = ghost,
    }

  action rsListHear(x: RSListSend): bool =
    val j = rs.lists.get((x.replica, x.key))
    val waiting = j.stage == "sent" and j.connection == x.connection and j.owns == x.entry.write
    all {
      rs.sends.contains(x), x.stage != "out", rsWorks(x.replica, x.connection),
      rs' = { ...rs, sends: rs.sends.exclude(Set(x)), lists: if (not(waiting)) rs.lists
        else rs.lists.set((x.replica, x.key), {
          ...j, stage: "look", refused: x.stage == "refused",
          landed: if (x.stage == "stored") { seq: x.seq, entry: x.entry } else NOLISTED,
        }) },
      rsg' = rsg, rsKeepCore,
    }

  action rsListUnheard(x: RSListSend): bool =
    val j = rs.lists.get((x.replica, x.key))
    all {
      rs.sends.contains(x), rsWorks(x.replica, x.connection),
      j.stage == "sent", j.connection == x.connection, j.owns == x.entry.write,
      rs' = { ...rs, sends: if (x.stage == "out") rs.sends else rs.sends.exclude(Set(x)),
        lists: rs.lists.set((x.replica, x.key), { ...j, stage: "look", refused: true }) },
      rsg' = rsg, rsKeepCore,
    }
  action rsListGiveUp(r: str, k: str): bool = all {
    rs.lists.get((r, k)).stage != "idle",
    rs' = { ...rs, lists: rs.lists.set((r, k), RSLISTJOB) },
    rsg' = { ...rsg, stopped: rsg.stopped.union(rsMarksOf(Set((r, k)))) }, rsKeepCore,
  }



  def rsListOwed(j: RSListJob): Set[RSGap] =
    val open = rs.records.get(j.session).gaps.filter(g => j.gaps.exists(x => x == g or rsTakesUp(g, x)))
    val owed = if (open != Set()) open else j.gaps
    owed.filter(g => owed.forall(x => x.order <= g.order))
  action rsListMake(r: str, p: str): bool =
    val call = rs.calls.get((r, p, "list"))
    val q = call.request
    val j = rs.lists.get((r, p))
    val s = j.session
    val listed = Set("stored", "changed").contains(j.status)


    val lost = if (FAULT == "base-judged-at-answer") rsBaseLost(s, q.ask.base) else rsg.baseLost.contains((r, p))
    val answer = {
      ...RSANSWER, requestId: q.requestId, status: j.status, mailboxId: mbox.id, logId: log.id, context: q.context,
      list: if (listed) j.list else NOLISTED, stay: rs.stays.get(s),
      lastWrite: if (j.status == "no_list") rsLastWrite(j.list) else -1,
      gaps: if (listed and FAULT != "list-answer-without-gap") rsListOwed(j) else Set(),
      retryAfterMs: if (j.status == "unavailable") RSRETRY else 0, gapsFull: j.full,
    }
    all {
      j.stage == "answer", call.stage == "requested", rsWorks(r, j.connection),
      rs' = {
        ...rs, calls: rs.calls.set((r, p, "list"), RSCALL), lists: rs.lists.set((r, p), RSLISTJOB),
        outbox: rs.outbox.union(Set({
          replica: r, program: p, verb: "list", publication: call.publication, replicaConnection: j.connection,
          programConnection: q.connection, answer: answer, stage: "made", sentAt: -1,
        })),
        last: { replica: r, program: p, verb: "list", request: q, answer: answer },
      },
      rsg' = { ...rsg, untoldBase: rsg.untoldBase or (listed and lost and answer.gaps == Set()),
        signedIdle: rsg.signedIdle or (q.ask.start and Set("changed", "no_list").contains(j.status)
          and rsg.signed.contains(rsSignedOver(s, q.requestId))),
        stopped: rsg.stopped.union(rsMarksOf(Set((r, p)))) },
      rsKeepCore,
    }
  action rsReturns(s: str, ts: Set[str]): bool = all {
    allowed("move"),
    rs' = { ...rs, stays: rs.stays.set(s, rs.stays.get(s) + 1), programs: RSPROGRAMS.mapBy(p =>
      if (rsSession(p) == s) { ...rs.programs.get(p), host: { ...rs.programs.get(p).host, agent: ts } }
      else rs.programs.get(p)) },
    env' = spend("move"), rsg' = rsg,
    log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire,
    ses' = ses, priv' = priv, ghost' = ghost,
  }


  def rsJudgeBack(v: RSVersion): RSJudge =
    val told = SESSIONS.mapBy(s => v.records.get(s).gaps.map(g => rsg.tells.get(g.gapId))
      .union(rsg.told.map(x => x._2).filter(t => t.gap.session == s)))
    {
      ...rsg, answered: rsg.answered.filter(x => v.copies.get(x._1).newest.entry.firstWrite == x._2
        or v.copies.get(x._1).writing.entry.firstWrite == x._2
        or log.first.to(log.last).exists(q =>
          ent(q).kind == "list" and ent(q).sess == x._1 and ent(q).firstWrite == x._2)),
      drawn: rsg.drawn.filter(x => told.get(x._1).exists(t => t.causes.contains(x._2))),
      covered: rsg.covered.filter(x => told.get(x._1)
        .exists(t => t.gap.mailboxId == x._2 and t.numbers.contains(x._3))),
    }

  action rsRecordCut(i: int): bool =
    val v = rs.versions[i]
    all {
      allowed("recordCut"), i >= 0, i < rs.versions.length(),
      rs' = { ...rs, records: v.records, copies: v.copies, versions: rs.versions.slice(0, i) },
      rsg' = rsJudgeBack(v), env' = spend("recordCut"),
      log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire,
      ses' = ses, priv' = priv, ghost' = ghost,
    }
  action rsRecordsRestore(i: int): bool =
    val v = rs.versions[i]
    all {
      allowed("recordRestore"), i >= 0, i < rs.versions.length(),
      rs' = {
        ...rs, records: v.records, copies: v.copies, recordsId: rs.recordsId + 1, recordsSeen: log.last,
        versions: rs.versions.slice(0, i), calls: RSSLOTS.mapBy(k => RSCALL), lists: RSJOBS.mapBy(k => RSLISTJOB),
      },
      rsg' = {
        ...rsJudgeBack(v), losses: rsg.losses.union(SESSIONS.map(s => (s, "records", rs.recordsId + 1))),
      },
      env' = spend("recordRestore"), log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
      wire' = wire, ses' = ses, priv' = priv, ghost' = ghost,
    }

  action rsContext(s: str): bool = all {
    rs.records.get(s).context != ses.get(s).gen,
    rs' = { ...rs, records: rs.records.set(s, {
      ...rs.records.get(s), context: ses.get(s).gen, rev: rs.records.get(s).rev + 1,
    }) },
    rsg' = rsg, rsKeepCore,
  }
  action rsProgramStops(p: str): bool = all {
    rs.programs.get(p).up,
    rs' = { ...rs, programs: rs.programs.set(p, { ...rs.programs.get(p), up: false }) },
    rsg' = rsg, rsKeepCore,
  }

  action rsReconnect(p: str): bool =
    val s = rsSession(p)
    all {
      rsLastEntry(s).topic == "",
      rs' = { ...rs, programs: rs.programs.set(p,
        { ...rsProgramAt(p, rs.programs.get(p).connection + 1, ses.get(s).gen, ses.get(s).sees,
          { ...rs.programs.get(p).host, wholeStay: -1 }),
          passed: rs.programs.get(p).passed, said: rs.programs.get(p).said,
          lastWrite: if (FAULT == "last-write-saved") rs.programs.get(p).lastWrite else -1,
          saved: if (FAULT == "host-forgets-gaps") Set() else rs.programs.get(p).saved }) },
      rsg' = rsg, rsKeepCore,
    }


  action rsAdopt(s: str, reader: str): bool =
    val c = rs.copies.get(s)
    val e = rsLastEntry(s)
    val q = log.last + 1
    val u = env.uid + 1
    val base = rsNamed(c.logId, c.newest)


    val brings = if (FAULT == "adopt-forgets-older") Set(s) else Set(s).union(rs.records.get(s).replaced)
    val handed = {
      ...e, uid: u, write: u, firstWrite: u, count: rsCount(c) + 1, built: e.write, topic: reader, fw: q,
      before: listNum(s, q), since: env.now, ofSeq: base.seq, ofWrite: base.write,
    }
    all {
      rsLogDrawn or FAULT == "list-write-before-log-ready",
      c.writing.why == "", not(rsDuty) or (c.recordsId == rs.recordsId and c.logId == log.id and c.newest == rsLast(s)),
      allowed("adopt"), s != reader, e != NOLIST, e.topic == "", rsLastEntry(reader) != NOLIST,
      rsLastEntry(reader).topic == "",
      RSPROGRAMS.filter(p => rsSession(p) == s).forall(p => not(rs.programs.get(p).up)),
      log' = { ...log, last: q, ents: log.ents.put(q, handed) },
      env' = { ...spend("adopt"), uid: u, stored: env.stored.put(u, nextStored) },
      rs' = { ...rs, copies: rs.copies.set(s, rsCopyNow(s, q, handed)), records: rs.records.set(reader, {
        ...rs.records.get(reader), rev: rs.records.get(reader).rev + 1,
        replaced: rs.records.get(reader).replaced.union(brings),
        unfinished: rs.records.get(reader).unfinished.union(brings),
      }) },
      rsg' = { ...rsg, handovers: rsg.handovers.union(Set((s, reader, q, nextStored / SUB))) },
      mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses,
      priv' = priv, ghost' = ghost,
    }
  action rsFinish(s: str, reader: str): bool = all {
    rsNames(reader).contains(s), rs.records.get(reader).unfinished.contains(s), rsFinished(s, reader),
    rs' = { ...rs, records: rs.records.set(reader, {
      ...rs.records.get(reader), rev: rs.records.get(reader).rev + 1,
      unfinished: rs.records.get(reader).unfinished.exclude(Set(s)),
    }) },
    rsg' = rsg, rsKeepCore,
  }



  def rsGiveAgainAnswer(s: str, requestId: int): str = rsGiveAgainAnswerIn(s, s, requestId)
  def rsGiveAgainAnswerIn(s: str, reader: str, requestId: int): str =
    val cut = rsReconciled(s, rs.records.get(s), true)
    if (requestId == rs.records.get(s).lastGivenId) "marked"
    else if (not(rsSettled)) "unavailable"
    else if (rsLastEntry(reader).topic != "" and FAULT != "give-again-of-replaced") "replaced"
    else if (s != reader and not(rsNames(reader).contains(s))) "not_replaced"
    else if (rsStretch(cut, s == reader)._1 > rsStretch(cut, s == reader)._2) "nothing"
    else if (cut.gaps.size() > rsGapLimit) "unavailable" else "marked"



  action rsGiveAgain(s: str, requestId: int): bool = rsGiveAgainIn(s, s, requestId)


  pure def rsStretch(a: RSRecord, own: bool): (int, int) =
    if (own) (1, a.place.seq)
    else (if (FAULT == "give-again-from-start") 1 else a.place.seq + 1,
      if (FAULT == "give-again-to-own-place") a.place.seq else a.othersPlace.seq)

  action rsReopens(s: str, reader: str): bool = all {
    rsSettled, allowed("giveAgain"), rsNames(reader).contains(s), not(rs.records.get(reader).unfinished.contains(s)),
    rs' = { ...rs, records: rs.records.set(reader, {
      ...rs.records.get(reader), rev: rs.records.get(reader).rev + 1,
      unfinished: rs.records.get(reader).unfinished.union(Set(s)),
    }) },
    rsg' = rsg, rsKeepCore,
  }
  action rsGiveAgainIn(s: str, reader: str, requestId: int): bool =
    val a = rs.records.get(s)
    val uncut = FAULT == "give-again-before-mailbox-ready" or FAULT == "give-again-uncut"
    val cut = if (uncut) a else rsReconciled(s, a, true)
    val stretch = rsStretch(cut, s == reader)
    val written = {
      ...cut, rev: a.rev + 1, lastGivenId: requestId, givenAgain: {
        mailboxId: mbox.id, givenAt: max2(env.now * 5000, a.givenAgain.givenAt + 1), since: env.now - MAXAGE,
        next: stretch._1, to: stretch._2, requestId: requestId,
      },
    }
    val tells = rsTells(rsg.tells, s, a, written, false)
    if (requestId == a.lastGivenId) all { rs' = rs, rsg' = rsg, rsKeepCore }
    else all {
      rsSettled or FAULT == "give-again-before-mailbox-ready",
      allowed("giveAgain"), stretch._1 <= stretch._2,
      s == reader or (rsNames(reader).contains(s)
        and (rs.records.get(reader).unfinished.contains(s) or FAULT == "give-again-without-reopen")),
      cut.gaps.size() <= rsGapLimit or FAULT == "give-again-without-room",
      rsLastEntry(reader).topic == "" or FAULT == "give-again-of-replaced",
      rs' = {
        ...rs, nextRequestId: max2(rs.nextRequestId, requestId + 1), records: rs.records.set(s, written),
        nextGapId: rsNextGapId(written.gaps.exclude(a.gaps) != Set()),
      },
      env' = spend("giveAgain"),
      rsg' = {
        ...rsGapsJudged(tells, s, a, written, Set(), mbox.id),
        wrongStart: rsg.wrongStart or not(rsStartsFit(s, a, written, false)),
      },
      ghost' = { ...ghost, noted: ghost.noted.union(rsNoted(tells, s, a, written)) },
      log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes, wire' = wire, ses' = ses,
      priv' = priv,
    }






  def rsReadingHolds: bool =
    val x = rs.reading
    val call = rs.calls.get((x.replica, x.program, "mail"))
    call.stage == "committed" and call.answer.status == "" and call.request.requestId == x.requestId
      and x.mailboxId == mbox.id
  def rsReadingAt(stage: str): bool = rs.reading.stage == stage and rsReadingHolds


  def rsReadingOver: bool =
    val x = rs.reading
    if (x.stage == "out") env.now >= x.until
      or REPLICAS.exists(r => rs.calls.get((r, x.program, "mail")).stage != "idle") else not(rsReadingHolds)

  def rsReads(r: str, p: str): bool =
    rs.reading.stage != "" and rs.reading.stage != "out" and rs.reading.replica == r and rs.reading.program == p

  def rsReadingFor(r: str, q: RSRequest, s: str): bool =
    rs.reading.stage == "noted" and rs.reading.replica == r and rs.reading.requestId == q.requestId
      and rs.reading.sess == s and rsSession(rs.reading.program) == q.session

  def rsSound(s: str, n: int): bool =
    readAt(n) != NOCOPY and copyAt(n).sess == s and rsPrevOf(copyAt(n)) < n


  def rsReadingNamed(x: RSReading): Set[int] =
    x.put.map(n => rsPrevOf(copyAt(n))).union(Set(bkt.keys.get(x.sess).num)).union(x.bad)


  def rsReadingOpen(x: RSReading): Set[int] =
    val listed = if (FAULT == "loss-before-asking") Set() else x.list.filter(n => n < maxOf(x.none))
    rsReadingNamed(x).union(listed).filter(n => n > x.after and not(x.put.contains(n)) and not(x.asked.contains(n)))




  def rsReadingVerdict(x: RSReading): { page: Set[int], last: int, losses: Set[(int, int)] } =
    val top = maxOf(x.put.union(Set(bkt.keys.get(x.sess).num)))
    val sure = 1.to(mbox.last).fold({ at: top, page: Set() }, (a, i) =>
      if (not(x.put.contains(a.at))) a else { at: rsPrevOf(copyAt(a.at)), page: a.page.union(Set(a.at)) })
    range(x.after + 1, mbox.last + 1).foldl({ page: sure.page, last: x.after, losses: Set() }, (a, n) =>
      val names = rsPrevOf(copyAt(n))
      val behind = maxOf(a.page.filter(m => x.put.exists(d => m < d and d < n and rsPrevOf(copyAt(d)) == m)))
      val fits = if (n > sure.at) sure.page.contains(n)
        else names == a.last or a.last == x.after or x.none.contains(names)
      if (x.none.contains(n)) { ...a, losses: a.losses.union(Set((n, behind))) }
      else if (not(x.put.contains(n))) a
      else if (fits) { ...a, page: a.page.union(Set(n)), last: n }
      else { ...a, losses: a.losses.union(Set((n, behind))) })
  action rsReadingStart(r: str, p: str, s: str, list: Set[int], leaves: Set[int]): bool =
    val call = rs.calls.get((r, p, "mail"))
    all {
      rsWorks(r, call.replicaConnection), call.stage == "committed", call.answer.status == "",
      rsBoxes(call.request.session).contains(s), rs.records.get(s).mailboxId == mbox.id,
      rs.reading.stage == "" or rsReadingOver, leaves.subseteq(rsCopies(s).map(c => c.at)),
      rs' = { ...rs, reading: {
        ...RSNOREADING, stage: "read", replica: r, program: p, requestId: call.request.requestId, sess: s,
        mailboxId: mbox.id, after: rsStart(call.request, s).seq, list: list, missed: leaves,
      } },
      rsg' = rsg, rsKeepCore,
    }

  action rsReadingSweeps: bool =
    val x = rs.reading
    val met = rsCopies(x.sess).map(c => c.at).filter(n => n > x.after and not(x.missed.contains(n)))
    val found = met.filter(n => rsSound(x.sess, n))
    val news = if (FAULT == "aside-counted-twice") found else found.exclude(x.put)
    all {
      rsReadingAt("read"), x.sweeps < 2,
      rs' = { ...rs, reading: {
        ...x, sweeps: x.sweeps + 1, put: x.put.union(found), held: x.held + news.size(),
        bad: x.bad.union(met.exclude(found)),
      } },
      rsg' = rsg, rsKeepCore,
    }



  action rsReadingAsks(n: int): bool =
    val x = rs.reading
    val sound = rsSound(x.sess, n)
    val kept = sound and FAULT != "leader-copy-dropped"
    val lost = not(sound) and (readAt(n) == NOCOPY or rsReadingNamed(x).contains(n))
    all {
      rsReadingAt("read"), x.sweeps == 2, rsReadingOpen(x).contains(n),
      rs' = { ...rs, reading: {
        ...x, asked: x.asked.union(Set(n)), put: if (kept) x.put.union(Set(n)) else x.put,
        held: if (kept) x.held + 1 else x.held, none: if (lost) x.none.union(Set(n)) else x.none,
      } },
      rsg' = rsg, rsKeepCore,
    }
  action rsReadingDecides: bool =
    val x = rs.reading
    val v = rsReadingVerdict(x)
    val stand = rsCopies(x.sess).map(c => c.at)
      .filter(n => n > x.after and not(x.put.contains(n)) and rsSound(x.sess, n))
    all {
      rsReadingAt("read"), x.sweeps == 2, rsReadingOpen(x) == Set(),
      rs' = { ...rs, reading: { ...x, stage: "decided", page: v.page, losses: v.losses } },
      rsg' = { ...rsg, hasty: rsg.hasty or stand.exists(n => x.asked.contains(n)
        or (x.list.contains(n) and v.losses.exists(l => n < l._1 and readAt(l._1) == NOCOPY))) },
      rsKeepCore,
    }


  def rsReadingSince(x: RSReading, n: int, behind: int): Copy =
    readAt(if (FAULT == "start-at-last-output") max2(x.after, maxOf(x.page.filter(m => m < n)))
      else if (behind > 0) behind else rsPrevOf(readAt(x.after)))


  action rsReadingNotes: bool =
    val x = rs.reading
    val s = x.sess
    val key = (x.replica, x.program, "mail")
    val call = rs.calls.get(key)
    val a = rs.records.get(s)
    val place = rsPlace(s, rsSession(x.program)).seq
    val lost = x.losses.map(l => l._1)
    val found = range(x.after + 1, mbox.last + 1).foldl(a, (b, n) => x.losses.filter(l => l._1 == n).fold(b, (c, l) =>
      val from = rsReadingSince(x, n, l._2)
      rsNoteRange(c, s, place, max2(x.after, maxOf(x.page.filter(m => m < n))) + 1, n,
        if (from == NOCOPY) env.now - MAXAGE else from.st, from == NOCOPY)))
    val before = a.gaps.filter(g =>
      g.kind == "lost" and g.mailboxId == mbox.id and not(call.snapshots.get(s).gaps.contains(g)))
    val written = if (found == a) a else { ...found, rev: a.rev + 1, gaps: found.gaps.exclude(before).map(g =>
      if (a.gaps.contains(g) or g.mailboxId != mbox.id) g else before.fold(g, (y, old) => rsJoinGaps(old, y))) }
    val added = written.gaps.exclude(a.gaps).filter(g => g.mailboxId == mbox.id)
    val tells = added.fold(rsTells(rsg.tells, s, a, written, false), (m, g) => m.put(g.gapId, {
      ...m.get(g.gapId), numbers: m.get(g.gapId).numbers.union(lost.filter(n => n <= g.lastLost)),
    }))
    val beside = lost.filter(n => not(mbox.lost.contains(n)) and not(rsRangeHas(a.notedLost, n)))
    all {
      rsReadingAt("decided"),
      if (written.gaps.size() > rsGapLimit) all {
        rs' = { ...rs, reading: RSNOREADING, calls: rs.calls.set(key, {
          ...call, snapshots: call.snapshots.set(s, a), answer: {
            ...RSANSWER, status: "page", gaps: a.gaps, retryAfterMs: RSRETRY,
            gapsFull: FAULT != "full-page-without-word",
          },
        }) },
        rsg' = rsg,
      } else all {
        rs' = {
          ...rs, records: rs.records.set(s, written), nextGapId: rsNextGapId(written.gaps.exclude(a.gaps) != Set()),
          reading: { ...x, stage: "noted" },
        },
        rsg' = {
          ...rsGapsJudged(tells, s, a, written, Set(), mbox.id),
          wrongStart: rsg.wrongStart or not(rsStartsFitWith(s, a, written, false,
            beside.map(n => rsNumberStart(s, n, x.after)))),
        },
      },
      rsKeepCore,
    }

  def rsReadingOut: RSReading =
    val x = rs.reading
    { ...x, stage: "out", put: x.put.intersect(x.page), held: x.held - x.put.exclude(x.page).size(),
      until: env.now + RSPAGEKEPT }




  def rsReadingSkips(s: str, top: int, had: Set[int]): bool =
    val chain = 1.to(mbox.last).fold((max2(natsLast(s), bkt.keys.get(s).num), Set()), (acc, i) =>
      if (acc._1 <= 0) acc else (rsPrevOf(copyAt(acc._1)), acc._2.union(Set(acc._1))))._2
    val beside = rsCopies(s).filter(c => not(chain.contains(c.at)))
    val gaps = rsHeld(s).map(x => x.gap).filter(g => g.mailboxId == mbox.id)
    rsCopies(s).exists(c => c.at <= top and c.gapTo == 0 and not(had.contains(c.at))
      and (chain.contains(c.at) or rs.reading.put.contains(c.at))
      and not(gaps.exists(g => g.lastLost >= c.at and (g.openStart or g.since <= c.st * 5000
        or beside.exists(x => x.st * 5000 == g.since
          and beside.exists(d => x.at < d.at and d.at < g.lastLost and rsPrevOf(d) == x.at))))))
  action rsReadingFrees: bool = all {
    rs.reading.stage != "" and rsReadingOver, rs' = { ...rs, reading: RSNOREADING }, rsg' = rsg, rsKeepCore,
  }
  action rsReadingStep: bool = any {
    nondet r = REPLICAS.oneOf() nondet p = RSPROGRAMS.oneOf() nondet s = SESSIONS.oneOf()
    nondet list = 1.to(mbox.last).powerset().oneOf()
    nondet leaves = rsCopies(s).map(c => c.at).powerset().oneOf() rsReadingStart(r, p, s, list, leaves),
    rsReadingSweeps, rsReadingDecides, rsReadingNotes, rsReadingFrees,
    all { mbox.last > 0, nondet n = 1.to(mbox.last).oneOf() rsReadingAsks(n) },
  }




  action rsForward(x: Text): bool = all {
    rs.texts.contains(x), x.stage != "queue",
    rs' = { ...rs, texts: rs.texts.exclude(Set(x)).union(Set({
      ...x, stage: if (x.stage == "first") "server" else "queue", sentAt: env.now,
    })) },
    rsg' = rsg, rsKeepCore,
  }

  action rsDeliverLive(x: Text): bool =
    val delivered = ses.get(x.sess).gen == x.sgen
    val leak = delivered and ghost.topic.get(x.uid) == "A" and priv.counted and not(ses.get(x.sess).sees.contains("P"))
    all {
      rs.texts.contains(x), x.stage == "queue",
      rs' = { ...rs, texts: rs.texts.exclude(Set(x)) },
      ghost' = if (leak) { ...ghost, leaks: ghost.leaks.union(Set((x.sess, x.uid))) } else ghost,
      rsg' = rsg, rsKeepStores,
    }























  def rsTakesBeat(m: RSMaker): bool =
    if (not(rsServed)) m == { replica: "r1", connection: 0, own: false }
    else rsWorks(m.replica, m.connection)
      and (if (m.own) rsLogin(m.replica, m.connection).own else rsLogin(m.replica, m.connection).shared)


  def rsNoGap: bool = FAULT == "answer-without-gap" or FAULT == "sent-again-new"




  def rsListPassed(s: str): bool =
    val c = rs.copies.get(s)
    c.logId != log.id or (bkt.plog == log.id and bkt.pseq >= c.newest.seq)



  def rsListWaits(s: str): bool =
    listAt(s, log.last + 1) == NOLIST and not(rsListPassed(s)) and FAULT != "answer-hides-loss"
  def rsListGone(s: str): bool =
    not(rsDuty) and (rsTaken(s)
      or (listAt(s, log.last + 1) == NOLIST and (rsListPassed(s) or FAULT == "gone-before-place"))
      or (FAULT == "standing-list-gone" and rs.records.get(s).gaps != Set())) and FAULT != "answer-from-memory"

  def rsNoListStands(s: str): bool =
    val lists = log.first.to(log.last).filter(q => ent(q).kind == "list" and ent(q).sess == s)
    (lists == Set() and rsListPassed(s))
      or (rsg.taken.contains((s, log.id)) and lists.forall(q => q <= rs.logRecovery.through))
  def rsLooked(s: str): RSRecord =
    val a = rsReconciled(s, rs.records.get(s), true)
    if ((rsListGone(s) or (FAULT == "gap-without-cause" and a.gaps != Set())) and not(rsNoGap)
      and (not(rsTaken(s)) or FAULT == "list-gap-beside-log"))
      rsNote(a, s, true, 0, if (FAULT == "list-gap-from-now") env.now else env.now - MAXAGE, true)
    else a
  def rsWritten(s: str, looked: RSRecord): RSRecord =
    val a = rs.records.get(s)
    val kept = if (FAULT == "gap-only-in-answer" and rsListGone(s) and not(rsTaken(s)))
        { ...looked, gaps: looked.gaps.intersect(a.gaps) }
      else looked
    if (kept == a) a else { ...kept, rev: a.rev + 1 }
  def rsListAgain(s: str): Entry =
    val last = rsLast(s)
    val again = if (rsTaken(s)) rsLanded(rsBackEntry(rs.copies.get(s)), env.uid + 1, log.last + 1)
      else {
        ...listEntry(env.uid + 1, s, ent(newestBefore(s, log.last + 1)).topics, ses.get(s).gen, ses.get(s).sees,
          log.last + 1, rsBackEntry(rs.copies.get(s)).ro),
        count: rsCount(rs.copies.get(s)) + 1, stay: rs.stays.get(s),
      }
    { ...again, built: last.entry.write, before: last.seq, fwr: true }
  action rsHeartbeat(r: str, c: int, s: str, own: bool, stored: bool): bool =
    val m = { replica: r, connection: c, own: own }
    val round = rs.rounds.get(s)
    val a = rs.records.get(s)
    val wanted = if (stored and rsSettled) rsLooked(s) else a
    val reads = stored and rsSettled and not(rsListUnsure(s)) and wanted.gaps.size() <= rsGapLimit
    val looked = if (reads) wanted else a
    val writes = reads and rsListGone(s)
    val tells = rsTells(rsg.tells, s, a, looked, rsNoListStands(s))
    val named = if (reads) (rsGapNumber(tells, looked.gaps), rsGapTime(tells, looked.gaps)) else (0, -1)
    val noted = ghost.noted.union(rsNoted(tells, s, a, looked))
    val beat = {
      session: s, maker: m, awaited: round.awaited, word: if (stored) "stands" else "unavailable", mail: reads,
      logId: log.id, gaps: reads and looked.gaps != Set(),
      list: if (reads) rsNamed(log.id, rs.copies.get(s).newest) else RSNOLIST,
      gapsFull: stored and rsSettled and wanted.gaps.size() > rsGapLimit and FAULT != "full-page-without-word",
    }
    all {
      budgetsOf(env.profile).get("heartbeat") > 0, newestBefore(s, log.last + 1) > 0 or rsTaken(s),
      RSPROGRAMS.exists(p => rsSession(p) == s and rs.programs.get(p).up),
      rsTakesBeat(m), not(round.takers.contains(m)), own or not(round.takers.exists(x => not(x.own))),
      stored or allowed("refuse"),
      log' = if (writes) { ...log, last: log.last + 1, ents: log.ents.put(log.last + 1, rsListAgain(s)) } else log,
      env' = if (writes) { ...env, uid: env.uid + 1, stored: stamp } else if (stored) env else spend("refuse"),
      rs' = rsBeatsSettled({
        ...rs, nextGapId: rsNextGapId(looked.gaps.exclude(a.gaps) != Set()),
        records: rs.records.set(s, if (reads) rsWritten(s, looked) else a),
        copies: if (writes) rs.copies.set(s, rsCopyNow(s, log.last + 1, rsListAgain(s))) else rs.copies,
        rounds: rs.rounds.set(s, { ...round, takers: round.takers.union(Set(m)) }),
        beats: if (stored or not(own)) rs.beats.union(Set(beat)) else rs.beats,
      }),
      ghost' = {
        ...ghost, noted: noted,
        asked: if (reads and ghost.unanswered.contains(s) and not(rsListWaits(s))) ghost.asked.union(Set((s, m)))
          else ghost.asked.exclude(Set((s, m))),
        pageMiss: if (reads and missed(noted, s, named._1, named._2)) ghost.pageMiss.union(Set(s))
          else ghost.pageMiss,
      },
      rsg' = { ...rsGapsJudged(tells, s, a, rsWritten(s, looked), Set(), mbox.id),
        beatTells: rsg.beatTells.put((s, m), named),
        wrongStart: rsg.wrongStart or not(rsStartsFit(s, a, looked, rsNoListStands(s))) },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire,
      backup' = backup, ses' = ses, priv' = priv,
    }

  action rsNoteFanout(s: str): bool = all {
    rs.records.get(s).fanoutId == 0, newestBefore(s, log.last + 1) > 0,
    rs' = { ...rs, records: rs.records.set(s,
      { ...rs.records.get(s), fanoutId: bkt.bid, rev: rs.records.get(s).rev + 1 }) },
    rsg' = rsg, rsKeepCore,
  }



  pure def missed(n: Set[(str, int)], s: str, hb: int, t: int): bool =
    n.exists(g => g._1 == s and ((g._2 > 0 and hb < g._2) or (g._2 < 0 and t < 0)))


  action rsBeatAnswer(x: RSBeat): bool =
    val s = x.session
    val named = rsg.beatTells.get((s, x.maker))
    all {
      rs.beats.contains(x),
      rs' = rsBeatsSettled({
        ...rs, rounds: if (x.awaited) rs.rounds.set(s, { ...rs.rounds.get(s), awaited: false }) else rs.rounds,
        beats: rs.beats.exclude(Set(x)).map(y => if (x.awaited and y.session == s) { ...y, awaited: false } else y),
      }),
      ghost' = if (not(x.awaited and x.mail)) ghost else {
        ...ghost, unanswered: if (ghost.asked.contains((s, x.maker))) ghost.unanswered.exclude(Set(s)) else ghost.unanswered,
        told: if (named._1 > 0) ghost.told.union(Set((s, x.logId, named._1))) else ghost.told,
        timeTold: if (named._2 >= 0) ghost.timeTold.union(Set((s, x.logId, named._2))) else ghost.timeTold,
      },
      rsg' = rsg, rsKeepStores,
    }

  action rsBeatLost(x: RSBeat): bool = all {
    rs.beats.contains(x), rs' = rsBeatsSettled({ ...rs, beats: rs.beats.exclude(Set(x)) }), rsg' = rsg, rsKeepCore,
  }

  action rsBeatNext(s: str): bool = all {
    rsServed, rs.rounds.get(s).takers != Set(),
    rs' = {
      ...rs, rounds: rs.rounds.set(s, RSROUND),
      beats: rs.beats.map(y => if (y.session == s) { ...y, awaited: false } else y),
    },
    rsg' = rsg, rsKeepCore,
  }





  action rsSignIn(s: str): bool =
    val a = rs.records.get(s)
    val looked = rsLooked(s)
    val tells = rsTells(rsg.tells, s, a, looked, rsNoListStands(s))
    val hb = rsGapNumber(tells, looked.gaps)
    val t = rsGapTime(tells, if (FAULT == "page-before-bid") a.gaps else looked.gaps)
    val noted = ghost.noted.union(rsNoted(tells, s, a, looked))
    all {
      not(rsServed), rsLogDrawn, budgetsOf(env.profile).get("heartbeat") > 0, newestBefore(s, log.last + 1) > 0,
      log' = if (rsListGone(s)) { ...log, last: log.last + 1, ents: log.ents.put(log.last + 1, rsListAgain(s)) }
        else log,
      env' = if (rsListGone(s)) { ...env, uid: env.uid + 1, stored: stamp } else env,
      rs' = { ...rs,
        nextGapId: rsNextGapId(looked.gaps.exclude(a.gaps) != Set()),
        records: rs.records.set(s, rsWritten(s, looked)),
        copies: if (rsListGone(s)) rs.copies.set(s, rsCopyNow(s, log.last + 1, rsListAgain(s))) else rs.copies },
      ghost' = {
        ...ghost, noted: noted,
        unanswered: if (rsListWaits(s)) ghost.unanswered else ghost.unanswered.exclude(Set(s)),
        told: if (hb > 0) ghost.told.union(Set((s, log.id, hb))) else ghost.told,
        timeTold: if (t >= 0) ghost.timeTold.union(Set((s, log.id, t))) else ghost.timeTold,
        pageMiss: if (missed(noted, s, hb, t)) ghost.pageMiss.union(Set(s)) else ghost.pageMiss,
      },
      rsg' = { ...rsGapsJudged(tells, s, a, rsWritten(s, looked), Set(), mbox.id),
        wrongStart: rsg.wrongStart or not(rsStartsFit(s, a, looked, rsNoListStands(s))) },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire,
      backup' = backup, ses' = ses, priv' = priv,
    }



  action envStep: bool = any {
    nondet d = Set(1, 4, MIN, STALL, LIFE).oneOf() tick(d),
    nondet t = TOPICS.oneOf() publish(t),
    nondet s = SESSIONS.oneOf() any {
      nondet ts = TOPICS.powerset().oneOf() follow(s, ts),
      rewrite(s), rehash(s), damage(s), loseIndex(s), sessRead(s),
      nondet k = ghost.rowsHeld.get(s).union(Set(ZERO)).oneOf() rowBack(s, k),
    },
    loseP, close, expire, expireCopy, repair, takeBackup, mboxRestore, fill, room, leaderLag, catchUp, readable,

    ageLog, all {
      allowed("ageLog"), env.profile != "tinyQuiet" or (bkt.plog == log.id and bkt.pseq == log.last), tick(MAXAGE),
    },
    loseStart, bucketLoss, rsBucketBack, rsTailNoticed, rsLossDealtWith,
    all { log.last > 0, nondet q = 1.to(log.last).oneOf() rsOtherPasses(q) },
    nondet r = REPLICAS.oneOf() nondet s = SESSIONS.oneOf() any {
      rsRowGap(r, s), rsRowAnew(r, s), rsRowRefused(r, s), rsRowRead(r, s), rsRowAgain(r, s),
    },
    nondet s = SESSIONS.oneOf() rsRowGone(s), rsPlaceGone,
    all {
      rs.versions.length() > 0,
      nondet i = rs.versions.indices().oneOf() any { rsRecordCut(i), rsRecordsRestore(i) },
    },
    nondet s = SESSIONS.oneOf() nondet ts = TOPICS.powerset().oneOf() rsReturns(s, ts),
    all { mbox.last > 0, nondet n = 1.to(mbox.last).oneOf() any {
      loseCopy(n), rsServerSilent(n), rsServerAnswers(n),
    } },
    nondet k = (log.first - 1).to(log.last).oneOf() any { logRestore(k), unreadable(k), logCut(k) },
  }

  action replicaStep: bool = nondet r = REPLICAS.oneOf() any {
    pause(r), resume(r), readIds(r), takeover(r), followTail(r), writeKeys(r), writeM(r), writePlace(r), rsLookAgain(r),
    barrier(r),
    nondet s = SESSIONS.oneOf() writeRow(r, s),
    nondet s = SESSIONS.oneOf() rsReadsOld(r, s),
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



  action rsAskStep(p: str): bool =
    val pg = rs.programs.get(p)
    any {
      rsMailPublish(p, rs.nextRequestId, 0, Map(), 0),
      all {
        pg.firstPage,
        rsMailPublish(p, rs.nextRequestId, pg.mailboxId, pg.places.keys().mapBy(s => pg.places.get(s).seq),
          newestAt(pg.session)),
      },
      nondet places = Set(false, true).oneOf() nondet gaps = Set(false, true).oneOf()
      rsReceiptPublish(p, rs.nextRequestId, pg.mailboxId, pg.logId, if (places) pg.places else Map(), RSHANDLED,
        if (gaps) pg.gaps else Set(), pg.given),
      all {
        pg.full != Set(),
        rsReceiptPublish(p, rs.nextRequestId, pg.mailboxId, pg.logId, Map(), RSHANDLED, pg.full, Set()),
      },
      nondet verb = RSCALLS.oneOf() rsGiveUp(p, verb),
      nondet topic = TOPICS.oneOf() nondet adds = Set(true, false).oneOf()
      rsListAsk(p, rs.nextRequestId, { ...NOASK, base: pg.host.base,
        add: if (adds) Set(topic) else Set(), remove: if (adds) Set() else Set(topic) }),
      rsListAsk(p, rs.nextRequestId, { ...NOASK, start: true, base: pg.host.base }),
      rsListAsk(p, rs.nextRequestId, { ...NOASK, ends: true, base: pg.host.base }),
      all {
        pg.host.wholeStay >= 0,
        rsListAsk(p, rs.nextRequestId, { ...NOASK, start: true, whole: true, base: pg.host.base,
          add: rsWholeTopics(pg.host), lastWrite: pg.lastWrite }),
      },
      rsProgramStops(p), rsReconnect(p),
    }
  action rsCallStep: bool = nondet r = REPLICAS.oneOf() nondet p = RSPROGRAMS.oneOf() any {
    rsAskStep(p),
    all {
      rs.pending != Set(),
      nondet x = rs.pending.oneOf() nondet c = rsPairs(r).oneOf() rsTakeOn(r, c, x),
    },
    nondet verb = RSVERBS.oneOf() any {
      rsRead(r, p, verb), rsNoWrite(r, p, verb), rsMake(r, p, verb),
      nondet s = SESSIONS.oneOf() rsCommit(r, p, verb, s),
    },
    all { rs.outbox != Set(), nondet x = rs.outbox.oneOf() any { rsSend(x), rsDeliver(x) } },
    nondet ts = TOPICS.powerset().oneOf() rsListRead(r, p, ts),
    rsListStore(r, p),
    nondet k = RSPROGRAMS.union(SESSIONS).oneOf() any {
      rsListLook(r, k), rsListNote(r, k), rsListPut(r, k), rsListSend(r, k), rsListGiveUp(r, k),
    },
    rsListMake(r, p),
    nondet stored = Set(true, false).oneOf() rsListPresence(r, p, stored),
    nondet s = SESSIONS.oneOf() nondet renews = Set(true, false).oneOf() rsListOpen(r, s, renews),
    all { rs.sends != Set(), nondet x = rs.sends.oneOf() any { rsListLand(x), rsListHear(x), rsListUnheard(x) } },
    nondet s = SESSIONS.oneOf() any {
      rsContext(s), rsGiveAgain(s, rs.nextRequestId),
      nondet reader = SESSIONS.oneOf() any {
        rsAdopt(s, reader), rsFinish(s, reader), rsReopens(s, reader), rsGiveAgainIn(s, reader, rs.nextRequestId),
      },
    },
  }
  action rsLoginStep: bool = nondet r = REPLICAS.oneOf() nondet late = Set(0, CLOCK).oneOf() any {
    nondet knownEnd = Set(false, true).oneOf() any { rsConnectAt(r, knownEnd, late), rsRestartAt(r, knownEnd, late) },
    rsRenewLogin(r, late), rsLeave(r), rsTurn(r), rsCrash(r), rsPause(r), rsResume(r),
    rsConfirmMailboxes, rsConfirmLog, rsDrawMailboxes(false), rsDrawLog(false), rsDrawReadBack, rsOldPlaceLands,
    rsKeyAnew(true), rsKeyAnew(false),
    nondet stale = Set(false, true).oneOf() nondet synced = Set(false, true).oneOf() rsPrivateReadFrom(r, stale, synced),
  }
  action readerStep: bool = any {
    all { rsServed, rsCallStep },
    rsLoginStep,
    all { rs.texts != Set(), nondet x = rs.texts.oneOf() any { rsForward(x), rsDeliverLive(x) } },
  }
  action serviceStep: bool = nondet s = SESSIONS.oneOf() any {
    nondet r = REPLICAS.oneOf() nondet c = rsPairs(r).oneOf() nondet own = Set(false, true).oneOf()
    nondet stored = Set(true, not(allowed("refuse"))).oneOf()
    rsHeartbeat(r, c, s, own, stored),
    all { rs.beats != Set(), nondet x = rs.beats.oneOf() any { rsBeatAnswer(x), rsBeatLost(x) } },
    rsBeatNext(s), rsNoteFanout(s), rsSignIn(s),
    all { env.profile == "readSide", rsReadingStep },
  }

  action systemStep: bool = any { envStep, replicaStep, storeStep, readerStep, serviceStep }













  def gapCovers(s: str, q: int): bool = ghost.gaps.exists(g => g._1 == s and g._2 == log.id and g._3 <= q
    and not(g._3.to(q - 1).exists(p => p >= log.first and p <= log.last and ent(p).kind == "list" and ent(p).sess == s)))




  def rsNoLongerHeld(q: int): bool = q < log.first or ghost.atBucketLoss.contains(ent(q).uid)
  def toldBefore(s: str, q: int, at: int): bool = copiesOf(s).exists(d => d.at < at and (if (d.reason == RSNOCOPY)
      d.gapTo == q and d.forUid == ent(q).uid
    else (rsNoLongerHeld(q) and rsOpenTells(d, log.id, ent(q).uid))
      or (d.gapTo > 0 and d.gapLog == log.id and d.gapFrom <= q and q <= d.gapTo and rsBeforeGap(d, q))))
  def serviceTold(s: str, q: int): bool = ghost.told.exists(g => g._1 == s and g._2 == log.id and q <= g._3)



  def timeTold(s: str, q: int): bool =
    rsNoLongerHeld(q)
      and ghost.timeTold.exists(g => g._1 == s and g._2 == log.id and utime(ent(q).uid) / SUB <= g._3)





  def rsStillOwed(s: str, q: int): bool = (rsg.marked or rsStores) and (if (bkt.owner == "")
      (rsStores or rsIsBehind(s)) and q > rsStartOf(s, placeFrom)
    else rsOwesStill(nodes.get(bkt.owner), s, q))

  def rsOwesStill(me: Rep, s: str, q: int): bool = ((rsStores or rsIsBehind(s)) and me.sc.get(s) <= q)
    or rsLookTakes(me).exists(x => x._1 == q and rsNotThere(x))
    or (rsStillNames(q) and ghost.cutNums.exists(x => x._1 == log.id and x._2 >= log.first and x._2 <= q))
  def heldOrTold(q: int): bool =
    q > log.last or ent(q).kind != "msg" or SESSIONS.forall(s =>
      toGet(s, ent(q).uid) implies (held(s, ent(q).uid) or gapCovers(s, q) or toldBefore(s, q, mbox.last + 1)
        or serviceTold(s, q) or timeTold(s, q) or ghost.unanswered.contains(s) or rsStillOwed(s, q)))






  def rsPlaceTells(n: int): bool = rsPlaceTaken and rsPlaceTimes.exists(t => rsTellsFrom(t, n))
  def rsLossShown(q: int): bool = rsLooks and rs.cutTo >= 0
    and (rsPlaceTells(q) or (bkt.sign and rsTellsFrom(bkt.note, q))) and (q > rs.cutTo
    or (FAULT != "second-loss-not-counted"
      and ghost.cutNums.exists(x => x._1 == log.id and x._2 >= log.first and x._2 <= q)))




  def rsLossHidden(q: int): bool = rsLooks and rs.cutTo >= 0 and q > rs.cutTo and not(ghost.placeShown)
















  def rsLossUnread(n: int, u: int): bool = mbox.copies.exists(c =>
    not(hidden(c)) and rsNamesOne(c) == (log.id, n, u) and (if (bkt.owner == "") c.at > bkt.m
      else c.at > nodes.get(bkt.owner).fpos and c.st <= nodes.get(bkt.owner).funtil))







  def rsGapReaches(x: (str, int, int, int, int), form: str): bool =
    val a = rs.records.get(x._1)
    val t = env.stored.get(x._5) / SUB
    val above = rsg.lostAbove.contains((x._2, x._5)) or form == "any-number"
    above and (
      (log.id == x._2 and a.logId != log.id and rs.logRecovery.drawn and a.logId == rs.logRecovery.before
        and (rs.logRecovery.at <= t or form == "any-start"))
      or (a.logId == log.id and a.gaps.exists(g => (g.openStart or g.since <= t * 5000 or form == "any-start")
        and (x._5 <= rsg.tells.get(g.gapId).upTo or (form == "by-time" and t <= g.noted))
        and (x._4 > rsg.tells.get(g.gapId).through or form == "any-number")
        and rsg.tells.get(g.gapId).causes.exists(c => c._1 == "log" and c._2 >= x._2))))
  def rsReadLossTold(x: (str, int, int, int, int)): bool =
    val r = rs.logRecovery
    val a = rs.records.get(x._1)
    val t = env.stored.get(x._5) / SUB
    val signed = bkt.sign and ghost.signLog == log.id
    held(x._1, x._5) or (signed and (log.id != x._2 or rsTellsLost(bkt.note, x._4, x._5))) or rsGapSaysLost(x)
      or rsMarkWillTell(x)
      or (log.id == x._2 and (rsLossUnread(x._4, x._5) or (not(signed) and (bkt.plog != log.id or bkt.pseq < x._4
        or rsLossNamed(x._4, x._5)))))
      or (log.id >= x._3 and a.logId != log.id and (not(r.drawn) or a.logId != r.before or r.at <= t
        or rsListAbove(x._1, r)))
      or (a.logId == log.id and a.gaps.exists(g => (g.openStart or g.since <= t * 5000)
        and rsg.tells.get(g.gapId).causes.exists(c => c._1 == "log" and c._2 >= x._3)))

  def rsLossNamed(n: int, u: int): bool = (rsPlaceTaken and rsPlaceTimes.exists(t => rsTellsLost(t, n, u)))
    or (rsStores and rsSignTimes.exists(t => rsTellsLost(t, n, u)))


  def rsGapSaysLost(x: (str, int, int, int, int)): bool = rsByStart and copiesOf(x._1).exists(c =>
    rsOpenTells(c, x._2, x._5) or (c.gapTo > 0 and c.gapLog == x._2 and c.gapFrom <= x._4 and x._4 <= c.gapTo
      and utime(x._5) / SUB <= c.st))


  def rsMarkWillTell(x: (str, int, int, int, int)): bool =
    val o = bkt.owes.get(x._1)
    rsByStart and rsIsBehind(x._1) and log.id == x._2 and o.since >= 0
      and (o.since == 0 or utime(o.since) / SUB <= utime(x._5) / SUB)
      and not(copiesOf(x._1).exists(c => rsOpenGap(c) and c.at > o.after and c.forUid <= o.since))
  def rsReadsTold(form: str): bool = rsg.readOwes.forall(x => rsReadLossTold(x) or rsGapReaches(x, form))
  val StoredReadLossTold: bool = rsReadsTold("")


  def rsPlaceOwes(me: Rep, pos: int): Set[(str, int, int, int, int)] = if (not(rsLooks)) Set() else
    me.read.keys().filter(n =>
        n <= pos and ghost.cut.contains(me.read.get(n)) and ghost.due.keys().contains(me.read.get(n)))
      .fold(Set(), (xs, n) => xs.union(SESSIONS.filter(s => toGet(s, me.read.get(n)))
        .map(s => (s, log.id, log.id + 1, n, me.read.get(n)))))







  def rsSignTimes: Set[int] =
    val names = (if (bkt.plog != log.id) Set() else rsStoredNames)
      .union(if (bkt.owner == "") Set() else rsLookTakes(nodes.get(bkt.owner)))
    val list = (if (bkt.plog != log.id or (rsByStart and bkt.owner != "")) Set() else bkt.stretch)
      .union(if (bkt.owner == "") Set() else nodes.get(bkt.owner).stretch).filter(x => rsNotThere(x))
    names.filter(x => rsNotThere(x)).map(x => utime(x._2))
      .union(if (rsLimitLost(false)) Set(utime(rs.limit._3)) else Set())
      .union(if (not(rsByStart)) list.map(x => utime(x._2)) else if (list == Set()) Set() else Set(-1))
  def rsStillNames(n: int): bool = rsStores and rsSignTimes.exists(t => rsTellsFrom(t, n))



  def rsCopyOwes: Set[(str, int, int, int, int)] =
    rsOwedBy(mbox.copies.filter(c => not(hidden(c))).map(c => rsNamesOne(c)))
  def rsOwedBy(names: Set[(int, int, int)]): Set[(str, int, int, int, int)] =
    names.filter(x => x._1 == log.id and ghost.cut.contains(x._3) and ghost.due.keys().contains(x._3))
      .fold(Set(), (xs, x) => xs.union(SESSIONS.filter(s => toGet(s, x._3))
        .map(s => (s, log.id, log.id + 1, x._2, x._3))))


  val PlaceReadLossTold: bool = rsg.placeOwes.union(rsg.readOwes).union(rsg.copyOwes).union(rsCopyOwes)
    .forall(x => rsReadLossTold(x) or rsGapReaches(x, ""))

  val LostAboveThrough: bool = not(rs.logRecovery.drawn) or ghost.cutNums.forall(x => x._1 != rs.logRecovery.before
    or (x._2 > rs.logRecovery.through and rs.logRecovery.at <= env.stored.get(x._3) / SUB))

  val OldSignEnds: bool = not(bkt.sign) or ghost.signLog == log.id





  val LostKeyTold: bool = rsg.keyOwes.forall(x => not(ghost.due.keys().contains(x._3)) or SESSIONS.forall(s =>
    not(toGet(s, x._3)) or rsReadLossTold((s, x._1, x._1 + 1, x._2, x._3))))
  val LostKeyNew: bool = rsg.keyOwes.forall(x => log.id != x._1 and (rs.logRecovery.before != x._1
    or (x._2 > rs.logRecovery.through and rs.logRecovery.at <= env.stored.get(x._3) / SUB)))

  val NoNeedlessValue: bool = not(rsg.needless)
  val AtLeastOnce: bool = bkt.plog != log.id or 1.to(bkt.pseq).forall(q => rsLossShown(q) or heldOrTold(q))
  val AtLeastOnceButHidden: bool =
    bkt.plog != log.id or 1.to(bkt.pseq).forall(q => rsLossShown(q) or rsLossHidden(q) or heldOrTold(q))



  val Order: bool = ghost.firstSeen.keys().forall(k =>
    val l = ghost.firstSeen.get(k).select(u => toGet(k._1, u) and not(ghost.readAgain.contains(u)))
    l.indices().forall(i => i == 0 or l[i - 1] < l[i]))




  val GapEntryCaused: bool = not(rsg.uncaused)



  val RSRowLossTold: bool = rsg.rowsGone.forall(x => bkt.lists.get(x._1).write == 0 or rsg.rowsKept.contains(x._2)
    or ghost.noGapDue.contains(x._2) or copiesOf(x._1).exists(c => c.at > x._3 and c.reason == "row_lost"))











  val GapEntryFirst: bool = SESSIONS.forall(s => copiesOf(s).forall(c => c.gapTo > 0 or c.logId != log.id or
    ghost.unread.forall(a => a._1 != log.id or a._2 >= c.seq or not(toGet(s, ent(a._2).uid)) or ghost.lostUnread.contains(a)
      or (ghost.lost.contains(s) and (serviceTold(s, a._2) or ghost.noted.exists(g => g._1 == s and g._2 >= a._2)))
      or copiesOf(s).exists(d => d.uid == ent(a._2).uid and d.at < c.at) or toldBefore(s, a._2, c.at))))



  val ServiceGapFirst: bool = ghost.pageMiss == Set()

  val RecordKeepsGap: bool = ghost.noted.forall(g => if (g._2 > 0)
    rsGapNumber(rsg.tells, rs.records.get(g._1).gaps) >= g._2 or ghost.told.exists(t => t._1 == g._1 and t._3 >= g._2)
    else rsGapTime(rsg.tells, rs.records.get(g._1).gaps) >= 0 or ghost.timeTold.exists(t => t._1 == g._1))














  val GapOnce: bool = SESSIONS.forall(s => copiesOf(s).forall(e =>
    if (e.gapTo == 0) true
    else if (e.reason == RSNOCOPY) copiesOf(s).forall(c => c.at >= e.at or not(rsSameMessage(c, e)))
    else if (rsOpenGap(e)) copiesOf(s).forall(c => c.at >= e.at or not(rsOpenGap(c)) or c.forLog != e.forLog
      or c.forUid != e.forUid or c.at < mbox.first or hidden(c)
      or copiesOf(s).exists(x => x.gapTo == 0 and c.at < x.at and x.at < e.at))
    else e.gapLog == 0 or copiesOf(s).forall(c =>
      c.at >= e.at or cLog(c) != e.gapLog or cSeq(c) < e.gapTo
        or (e.reason == "stood_still" and c.gapTo == 0 and rsg.agedOver.contains((s, e.gapTo, c.at)))
        or (c.at < mbox.first and copiesOf(s).exists(g => g.gapTo > 0 and g.gapLog == 0 and g.reason != RSNOCOPY
          and c.at < g.at and g.at < e.at)))))


  val NoCopyToldOnce: bool = SESSIONS.forall(s => copiesOf(s).forall(e => e.reason != RSNOCOPY
    or copiesOf(s).forall(c => c.at == e.at or c.reason != RSNOCOPY or c.forUid != e.forUid)))



  val LossTold: bool = ghost.silent == Set()






  val GapNotForLoss: bool = ghost.young == Set()



  val LiveSecrecy: bool = ghost.leaks == Set()


  val LateCopySecrecy: bool = ghost.lateStores == Set()




  val NoRepeat: bool = ghost.repeats.forall(x => ghost.readAgain.contains(x._3))





  def takeoverUnderWay: bool =
    bkt.owner == "" or (
      val o = nodes.get(bkt.owner)
      o.paused or not(alive(o)) or o.role != "owner" or not(o.idRead) or not(followerDone(o)))

  val NumberCurrent: bool =
    val o = nodes.get(if (bkt.owner == "") "r1" else bkt.owner)
    takeoverUnderWay or SESSIONS.forall(s =>
      val c = copyAt(newestAt(s))
      bkt.keys.get(s).num >= c.at or o.dirty.contains(s) or o.pend.get(s).st != "idle"
        or (rsForLog(c) == log.id and o.sc.get(s) <= cSeq(c))
        or (rsg.rowsGone.exists(x => x._1 == s) and (bkt.lists.get(s).write == 0 or c.at < mbox.first)))





  val ChainIntact: bool = SESSIONS.forall(s =>
    val cs = copiesOf(s)
    cs.forall(b =>
      val before = cs.filter(a => a.at < b.at)
      before == Set() or b.prev == DIRECT or b.prev == maxOf(before.map(x => x.at))
        or (b.prev == 0 and before.forall(a => a.at < mbox.first) and rsg.rowsGone.exists(x => x._1 == s))
        or (b.gapTo > 0 and b.prev == 0 and b.alone)))



  val RowTakenNamesOwnList: bool = ghost.taken == Set()




  val CleanRowStands: bool = REPLICAS.forall(r =>
    val me = nodes.get(r)
    bkt.owner != r or not(me.up) or me.role != "owner" or SESSIONS.forall(s =>
      me.dirty.contains(s) or me.krev.get(s) != bkt.krev.get(s) or bkt.keys.get(s).e == me.key.get(s).e))


  val OnlyNewOwnerTellsRowLost: bool = ghost.runGaps == Set()
  val c30Checks: bool = RowTakenNamesOwnList and CleanRowStands and OnlyNewOwnerTellsRowLost



  val BatchWithoutHole: bool = mbox.copies.forall(b => b.prev != DIRECT or copyAt(b.at - 1).sess == b.sess)




  def walkBack(s: str): Set[int] =
    val cs = copiesOf(s).filter(c => c.at >= mbox.first)
    cs.fold((maxOf(cs.map(c => c.at)), Set()), (acc, c0) =>
      val cur = acc._1
      val c = copyAt(cur)
      if (cur < mbox.first or cur <= 0 or c.sess != s) (0, acc._2)
      else (if (c.prev == DIRECT) cur - 1 else c.prev, acc._2.union(Set(cur))))._2
  val WalkBackComplete: bool =
    SESSIONS.forall(s => copiesOf(s).filter(c => c.at >= mbox.first).map(c => c.at).subseteq(walkBack(s)))


  val MailGoesOn: bool = ghost.refused.keys().forall(k => ghost.refused.get(k) <= MAX_REFUSED)






  val LostEndSigned: bool =
    val h = maxOf(mbox.copies.filter(c => c.logId == log.id and ghost.cut.contains(c.uid)).map(c => c.seq))
    ghost.lookFrom < 0 or bkt.sign or bkt.plog != log.id or h <= ghost.lookFrom or bkt.pseq < h





  val SignOnlyAfterLoss: bool =
    not(bkt.sign) or ghost.cutLogs.contains(ghost.signLog) or rsg.oldSign.contains(ghost.signLog)



  val NamedLossSigned: bool = not(ghost.namedUnsigned)


  val wayAChecks: bool = AtLeastOnce and wayAOtherChecks
  val wayAOtherChecks: bool = Order and GapEntryCaused and NoRepeat and NumberCurrent and ChainIntact
    and MailGoesOn and WalkBackComplete and LostEndSigned and SignOnlyAfterLoss and GapEntryFirst and ServiceGapFirst
    and RecordKeepsGap and GapOnce and NoCopyToldOnce and GapNotForLoss and LossTold and NamedLossSigned




  val RSPlaceNeverBack: bool = not(rsg.backward)

  val RSPlaceFitsRestore: bool = SESSIONS.forall(s =>
    val a = rs.records.get(s)
    val most = max2(rs.mailboxRecovery.through, bkt.keys.get(s).num)
    a.mailboxId != mbox.id or rs.mailboxRecovery.before == 0 or (a.place.seq <= most and a.othersPlace.seq <= most))

  val RSWrongContextMovesNoPlace: bool = not(rsg.wrongContext)

  val RSPredecessorBeforeOwn: bool = not(rsg.earlyOwn)


  val RSRestoredPredecessorRead: bool = not(rsg.stranded)

  val RSExpiryEachMailbox: bool = not(rsg.expiredUntold)

  val RSLossEachSession: bool = not(rsg.lossUntold)

  val RSReplyPrivacy: bool = not(rsg.leaked)

  val RSGapUntilReceipt: bool = not(rsg.lostGap)

  val RSGivenMovesNoPlace: bool = not(rsg.givenMoved)



  val RSListRestsOnNewest: bool = log.first.to(log.last).forall(q =>
    val e = ent(q)
    e.kind != "list" or e.fw != q or e.before == 0 or e.before == newestBefore(e.sess, q))

  val RSGapStart: bool = not(rsg.wrongStart)

  val RSThroughOwnNumber: bool = not(rsg.wrongThrough)

  val RSEntryEachGap: bool = not(rsg.entryUntold)

  val RSOneGapEachLoss: bool = not(rsg.doubled)

  val RSGapIdsFresh: bool = not(rsg.reusedId)
  val RSUniqueOpenGapIds: bool = SESSIONS.forall(s =>
    rs.records.get(s).gaps.size() == rs.records.get(s).gaps.map(g => g.gapId).size())

  val RSNotedRangesDurable: bool = not(rsg.rangeLost)




  val RSGapHasCause: bool = not(rsg.wrongCause)

  def rsHeld(s: str): Set[RSTold] = rs.records.get(s).gaps.map(g => rsg.tells.get(g.gapId))
    .union(rsg.told.map(x => x._2).filter(t => t.gap.session == s))
  val RSLossKept: bool = rsg.drawn.forall(x => rsHeld(x._1).exists(t => t.causes.contains(x._2)))
    and rsg.covered.forall(x => rsHeld(x._1).exists(t => t.gap.mailboxId == x._2 and t.numbers.contains(x._3)))

  val RSPageGapOnce: bool = not(rsg.toldTwice)


  def rsHearings(p: str, id: int): int =
    val mine = rsg.heard.indices().filter(i => rsg.heard[i].program == p)
    val lists = mine.filter(i => rsg.heard[i].list != RSNOLIST and rsg.heard[i].gaps.contains(id)
      and not(mine.exists(j => j < i and rsg.heard[j].list == rsg.heard[i].list and rsg.heard[j].gaps != Set())))
    val before = mine.exists(i => rsg.heard[i].list == RSNOLIST and rsg.heard[i].gaps.contains(id)
      and lists.forall(j => i < j))
    lists.size() + (if (before) 1 else 0)
  val RSHostNotices: bool = RSPROGRAMS.forall(p =>
    val said = rs.programs.get(p).said
    rsg.heard.indices().fold(said.keys(), (ids, i) => ids.union(rsg.heard[i].gaps)).forall(id =>
      (if (said.keys().contains(id)) said.get(id) else 0) == rsHearings(p, id)))


  val RSRecoveryStart: bool = not(rsg.wrongAt)


  val RSDrawFirst: bool = lossesDrawn or (bkt.pat <= rsg.placeAtLoss
    and (rs.logRecovery.ready or (bkt.plog != log.id and mbox.copies.forall(c => cLog(c) != log.id)))
    and (rs.mailboxRecovery.ready or mbox.last == rs.mailboxRecovery.through))


  val RSGivenAgainFits: bool = SESSIONS.forall(s =>
    val a = rs.records.get(s)
    a.givenAgain.givenAt == 0 or (a.givenAgain.mailboxId == a.mailboxId and a.givenAgain.to <= rsReadFrom(s, a)
      and (a.mailboxId != mbox.id or a.givenAgain.to <= mbox.last)))
  val RSRangeLimit: bool = SESSIONS.forall(s => rs.records.get(s).notedLost.length() <= RSRANGE_LIMIT)

  val RSAboveRowWritesNothing: bool = not(rsg.refusedWrite)

  val RSClipKeepsLog: bool = not(rsg.wrongClip)

  val RSReaderStartsAtHighest: bool = not(rsg.readerBack)

  val RSHostTellsEachLoss: bool = not(rsg.hostMiss)


  val RSGapLimit: bool = not(rsg.wrongFull) and SESSIONS.forall(s => rs.records.get(s).gaps.size() <= rsGapLimit)


  val RSRoomByRightPair: bool = not(rsg.wrongPair)


  val RSPageEnds: bool = not(rsg.wrongEnd)

  val RSPageCut: bool = not(rsg.wrongCut)

  val RSGivenAgainGoesOut: bool = not(rsg.wrongGiven)

  val RSListKeepsAnswered: bool = SESSIONS.forall(s =>
    val c = rs.copies.get(s)
    val rests = c.writing.why == "" and c.logId == log.id and c.recordsId == rs.recordsId and c.newest == rsLast(s)
    not(rests) or rsg.answered.filter(x => x._1 == s).forall(x =>
      c.newest.entry.firstWrite == x._2 or c.newest.entry.count > x._3))

  val RSListGapWithBase: bool = not(rsg.untoldBase)

  val RSWholeGapBeforeClear: bool = not(rsg.wholeLost)

  val RSWholeUndoesNothing: bool = not(rsg.undone)

  val RSPresenceBeforeList: bool = not(rsg.listFirst)



  val RSPresenceOnlyToStore: bool = not(rsg.signedIdle)

  val RSEndIsFirstWriting: bool = log.first.to(log.last).forall(q =>
    not(rsOwnEnd(ent(q))) or (ent(q).firstWrite == ent(q).write and ent(q).fw == q))


  val RSLastWriteWhileOwed: bool = RSPROGRAMS.forall(p =>
    (rs.programs.get(p).lastWrite >= 0) == (rs.programs.get(p).host.wholeStay >= 0))

  val RSHostSavesListAndGap: bool = not(rsg.savedAlone)

  val RSHandoverKeepsTime: bool = SESSIONS.forall(s => rsLastEntry(s).topic == ""
    or rsg.handovers.exists(x => x._1 == s and x._2 == rsLastEntry(s).topic and x._4 == rsHandoverTime(s)))

  val RSLostStart: bool = not(rsg.lateStart)


  val RSReaderSkipsNothing: bool = not(rsg.skipped)
  val RSReaderUsesLeader: bool = not(rsg.hasty)
  val RSHeldOnce: bool = rs.reading.held == rs.reading.put.size()
  val rsReaderChecks: bool = RSReaderSkipsNothing and RSReaderUsesLeader and RSHeldOnce

  val RSGivenMovesOn: bool = not(rsg.wrongNext)

  val RSOneDraw: bool = rs.mailboxRecovery.draws <= 1 and rs.logRecovery.draws <= 1

  val RSSignHoldsPlace: bool = not(rsLooks and bkt.sign and ghost.signPlace >= 0) or bkt.pseq == ghost.signPlace

  val RSLookToldOnce: bool = not(rsg.lookUntold)
  val rsListChecks: bool = RSSignHoldsPlace and RSLookToldOnce and RSOneDraw and RSLostStart and RSGivenMovesOn
    and RSRowLossTold and RSListKeepsAnswered
    and RSListGapWithBase and RSWholeGapBeforeClear and RSHostSavesListAndGap and RSHandoverKeepsTime
    and RSWholeUndoesNothing and RSLastWriteWhileOwed and RSPresenceBeforeList and RSPresenceOnlyToStore
    and RSEndIsFirstWriting
  val rsChecks: bool = rsListChecks and rsReaderChecks and RSPlaceNeverBack and RSPlaceFitsRestore
    and RSWrongContextMovesNoPlace
    and RSPredecessorBeforeOwn and RSRestoredPredecessorRead and RSExpiryEachMailbox and RSLossEachSession
    and RSReplyPrivacy and RSGapUntilReceipt and RSGivenMovesNoPlace and RSGivenAgainGoesOut and RSListRestsOnNewest
    and RSGapStart and RSThroughOwnNumber and RSEntryEachGap and RSOneGapEachLoss
    and RSGapIdsFresh and RSUniqueOpenGapIds and RSNotedRangesDurable and RSGapHasCause and RSRangeLimit
    and RSAboveRowWritesNothing and RSClipKeepsLog and RSReaderStartsAtHighest and RSHostTellsEachLoss
    and RSGapLimit and RSRoomByRightPair and RSPageEnds and RSPageCut and RSLossKept and RSPageGapOnce
    and RSGivenAgainFits and RSRecoveryStart and RSDrawFirst and RSHostNotices




  val twoOwnersSeen: bool = wire.exists(w => w.rep != bkt.owner and nodes.get(w.rep).role == "owner")

  val rightsChangeSeen: bool = SESSIONS.exists(s => copiesOf(s).map(c => c.gen).size() >= 2)


  val lateCopySeen: bool = closed and wire.exists(w => w.sess == "s2" and w.items.indices().exists(i => ghost.topic.get(w.items[i].uid) == "A"))

  val stallSeen: bool = closed and mbox.copies.exists(c => c.st >= priv.closedAt and c.st > nodes.get("r1").end and c.st > nodes.get("r2").end)

  val takenSeen: bool = closed and wire.exists(w => w.stage == "taken")


  val readPausedSeen: bool = priv.counted and rs.outbox.exists(x => x.stage == "made"
    and rs.replicas.get(x.replica).paused and rsSession(x.program) == "s2" and rsTexts(x.answer).exists(c => c.topic == "A"))

  val startDuringChangeSeen: bool = closed and not(priv.counted) and rs.outbox.exists(x =>
    x.stage == "made" and rsTexts(x.answer) != Set() and rsLogin(x.replica, x.replicaConnection).since >= priv.closedAt)

  val staleListSeen: bool =
    closed and REPLICAS.exists(r =>
      (rs.replicas.get(r).privateKnown and rs.replicas.get(r).privateAt >= priv.closedAt
        and not(rs.replicas.get(r).privateClosed))
      or (nodes.get(r).lk and nodes.get(r).lat >= priv.closedAt and not(nodes.get(r).lpriv)))

  val severalAnswersSeen: bool = rs.beats.exists(x => rs.beats.exists(y =>
    x != y and x.session == y.session and x.awaited and y.awaited and x.maker.replica == y.maker.replica))

  val logRecopySeen: bool = log.id == 2 and mbox.copies.exists(c => c.logId == 2)

  val mboxRecopySeen: bool = mbox.id == 2 and mbox.last > backup.mbox.last and mbox.copies.exists(c => c.at > backup.mbox.last)

  val unloadableSeen: bool = mbox.copies.exists(c =>
    mbox.noIndex.exists(d => d._1 == c.sess and c.at > d._2) or mbox.damaged.exists(d => copyAt(d).sess == c.sess and d < c.at))

  val agedOutSeen: bool = mbox.copies.exists(c => c.prev > 0 and c.prev < mbox.first and c.at >= mbox.first and
    not(mbox.copies.exists(x => x.sess == c.sess and x.at > c.prev and x.at < c.at)))


  val behindListSeen: bool = log.first > 1 and bkt.plog == log.id and
    (bkt.pseq + 1).to(log.last).exists(q => ent(q).kind == "list" and listIn(log, ent(q).sess, q).kind == "list")

  val batchSeen: bool = mbox.copies.exists(c => c.prev == DIRECT)


  val allMeetSeen: bool = twoOwnersSeen and mbox.full and mbox.id >= 2


  val lostIndexLateWriteSeen: bool = wire.exists(w =>
    w.rep != bkt.owner and nodes.get(w.rep).role == "owner" and mbox.noIndex.exists(d => d._1 == w.sess)
      and natsLast(w.sess) < newestAt(w.sess))

  val lagReadSeen: bool = mbox.lead < mbox.last and REPLICAS.exists(r => SESSIONS.exists(s => nodes.get(r).pend.get(s).st == "check"))

  val listEndsSeen: bool = ghost.gaps != Set()

  val badEntrySeen: bool =
    REPLICAS.exists(r => nodes.get(r).role == "owner" and SESSIONS.exists(s => env.bad.contains(nodes.get(r).sc.get(s))))

  val cutTakeoverSeen: bool =
    ghost.lookFrom >= 0 and mbox.copies.exists(c => c.logId == log.id and ghost.cut.contains(c.uid))
  val lostEndSignSeen: bool = bkt.sign

  val placeSignSeen: bool = bkt.sign and ghost.signPlace >= 0
  val lossDealtSeen: bool = rsg.dealt > 0 and rsg.dealt == log.id
  val lossDealtPageSeen: bool = lossDealtSeen and rs.last.answer.status == "page" and rs.last.answer.logId == rsg.dealt
  val lossHiddenSeen: bool = not(AtLeastOnce) and AtLeastOnceButHidden

  val agedTakeoverSeen: bool = ghost.takeoverAt >= MAXAGE and log.first > 3

  val startSignSeen: bool = bkt.sign and ghost.cut == Set()


  val unansweredSeen: bool = ghost.unanswered != Set()
  val serviceGapSeen: bool = ghost.told != Set()
  val timeGapSeen: bool = ghost.timeTold != Set()

  val oldAnswerSeen: bool = rs.beats.exists(x => x.mail and x.awaited and ghost.unanswered.contains(x.session)
    and not(ghost.asked.contains((x.session, x.maker))))

  val presenceSeen: bool = rsg.signed != Set()
  val presenceUnheardSeen: bool = tuples(REPLICAS, RSPROGRAMS).exists(k =>
    val j = rs.lists.get(k)
    val q = rs.calls.get((k._1, k._2, "list")).request
    j.stage == "answer" and j.status == "unavailable" and q.ask.start and j.owns > 0
      and j.next.writing.why == "change" and j.next.writing.entry.write == j.owns
      and not(rsg.signed.exists(x => x._1 == q.requestId)))
  val presenceBesideSeen: bool = Set("changed", "no_list").contains(rs.last.answer.status)
    and rsg.signed.exists(x => x._1 == rs.last.request.requestId and SESSIONS.exists(s => rs.presence.get(s) == x._1))

  val ownEndSeen: bool = log.first.to(log.last).exists(q => rsOwnEnd(ent(q)))
  val ownEndDueSeen: bool = tuples(REPLICAS, SESSIONS).exists(k =>
    val j = rs.lists.get(k)
    j.renews and j.stage == "answer" and rsOwnEnd(j.copy.newest.entry))

  val beganNewSeen: bool = ghost.beganNew
  val noGapDueSeen: bool = ghost.noGapDue != Set()

  val noteAfterRestoreSeen: bool = rs.lists.keys().exists(k =>
    val j = rs.lists.get(k)
    j.stage == "note" and j.seenMbox != mbox.id and rs.records.get(j.session).rev == j.recordRev
      and j.seenLog == log.id and j.seenRecords == rs.recordsId)

  val noCopyAfterRowBack: bool = ghost.rowBackAt < 0 or copiesOf("s1").forall(c => c.at <= ghost.rowBackAt)

  val noLandedNoNumber: bool = env.budget.get("landNoNum") == 2
}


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

module wayATinyNoNumTlc {
  import wayA.*
  action init = initProfile("tinyNoNum")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks and noLandedNoNumber
}

module wayATinyRowTlc {
  import wayA.*
  action init = initProfile("tinyRow")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks and noCopyAfterRowBack
}


module wayARowLossTlc {
  import wayA.*
  action init = initRowLoss("rowLoss")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}

module wayARowLossZeroTlc {
  import wayA.*
  action init = initRowLoss("rowLossZero")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}

module wayARowAgedTlc {
  import wayA.*
  action init = initRowLoss("rowAged")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}
module wayARowAgedZeroTlc {
  import wayA.*
  action init = initRowLoss("rowAgedZero")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayARowAgedPubTlc {
  import wayA.*
  action init = initRowLoss("rowAgedPub")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}

module wayARowRestoredTlc {
  import wayA.*
  action init = initBegan("rowRestored")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}

module wayATinyTlc {
  import wayA.*
  action init = initProfile("tiny")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayATinyLossTlc {
  import wayA.*
  action init = initProfile("tinyLoss")
  action step = systemStep
  val checks: bool = wayAChecks
}




module wayATinyLossRuns {
  import wayA.*
  run signInAfterLossCaseTest =
    initProfile("tinyLoss").then(publish("A")).then(tick(MAXAGE)).then(loseStart).then(reconnect("r1"))
      .then(readIds("r1")).then(handle("r1", "s1", false))
      .then(if (MODE == "batch") writeKeys("r1") else writePlace("r1")).then(rsSignIn("s1"))
      .expect(AtLeastOnce and ServiceGapFirst and ghost.told.exists(g => g._1 == "s1" and g._3 == 2) and log.last == 3
        and bkt.pseq == 2)
  action pushOne = all { wire.exists(w => w.stage == "client"),
    nondet w = wire.filter(x => x.stage == "client").oneOf() push(w) }
  action storeOne = all { wire.exists(w => w.stage == "hub"),
    nondet w = wire.filter(x => x.stage == "hub").oneOf() storeApply(w, true, false, false) }



  action gapNoted: bool = initProfile("tinyLoss").then(loseStart).then(publish("A")).then(tick(MAXAGE)).then(ageLog)
    .then(reconnect("r1")).then(readIds("r1")).then(handle("r1", "s1", false))
    .then(if (MODE == "batch") writeKeys("r1") else writePlace("r1")).then(rsHeartbeat("r1", 0, "s1", false, true))
    .then(publish("B")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushOne).then(storeOne)
  run gapNotedCaseTest = gapNoted.expect(GapEntryFirst and ServiceGapFirst and RecordKeepsGap
    and mbox.copies.size() == 1 and ghost.noted == Set(("s1", 2)) and ghost.told == Set())

  run gapNotedLowFaultTest = gapNoted.expect(not(GapEntryFirst))


  run gapNotedOnlyInAnswerFaultTest = gapNoted.expect(not(RecordKeepsGap))


  run noListNoCopyCaseTest = initProfile("tinyLoss").then(loseStart).then(publish("A")).then(tick(MAXAGE)).then(ageLog)
    .then(reconnect("r1")).then(readIds("r1")).then(handle("r1", "s1", false)).then(publish("B"))
    .then(handle("r1", "s1", false))
    .expect(nodes.get("r1").lst.get("s1") == NOLIST and wire == Set() and mbox.copies == Set() and GapEntryFirst)
}
module wayATinyLostTlc {
  import wayA.*
  action init = initProfile("tinyLost")
  action step = systemStep
  val checks: bool = wayAChecks
}





module wayATinyLostRuns {
  import wayA.*
  action lostBucket: bool =
    initProfile("tinyLost").then(publish("A")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog).then(ageLog)
      .then(bucketLoss)
  action beatAny = all { rs.beats != Set(), nondet x = rs.beats.oneOf() rsBeatAnswer(x) }
  action heard: bool =
    reconnect("r1").then(readIds("r1")).then(takeover("r1")).then(rsHeartbeat("r1", 0, "s1", false, true)).then(beatAny)
  run bucketHeardCaseTest = lostBucket.then(heard).expect(AtLeastOnce and timeGapSeen and bkt.pseq == 2)
  run bidNotedLateFaultTest = lostBucket.then(rsNoteFanout("s1")).then(heard).expect(not(AtLeastOnce))
  run signInCaseTest = lostBucket.then(rsSignIn("s1"))
    .expect(AtLeastOnce and ServiceGapFirst and timeGapSeen and ghost.noted == Set(("s1", -1)))
  run pageBeforeBidFaultTest = lostBucket.then(rsSignIn("s1")).expect(not(ServiceGapFirst))



  action pushOne = all { wire.exists(w => w.stage == "client"), nondet w = wire.filter(x => x.stage == "client").oneOf() push(w) }
  action storeOne =
    all { wire.exists(w => w.stage == "hub"), nondet w = wire.filter(x => x.stage == "hub").oneOf() storeApply(w, true, false, false) }
  run bucketThenAgeCaseTest =
    initProfile("tinyLost").then(publish("A")).then(publish("B")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog)
      .then(bucketLoss).then(ageLog).then(reconnect("r1")).then(readIds("r1")).then(takeover("r1"))
      .then(handle("r1", "s1", false)).then(pushOne).then(storeOne)
      .then(all { GapEntryFirst, rsHeartbeat("r1", 0, "s1", false, true) }).then(beatAny)
      .expect(GapEntryFirst and ServiceGapFirst and RecordKeepsGap and AtLeastOnce and timeGapSeen
        and mbox.copies.size() == 1)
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
  val checks: bool = wayAChecks and c30Checks
}
module wayAAllMeetTlc {
  import wayA.*
  action init = initProfile("allMeet")
  action step = systemStep
  val checks: bool = wayAChecks
}




module wayARuns {
  import wayA.*

  action pushAny = all { wire.exists(w => w.stage == "client"), nondet w = wire.filter(x => x.stage == "client").oneOf() push(w) }
  action storeAny = all { wire.exists(w => w.stage != "client"), nondet w = wire.filter(x => x.stage != "client").oneOf() storeApply(w, true, false, false) }
  action takeAny = all { wire.exists(w => w.stage == "hub"), nondet w = wire.filter(x => x.stage == "hub").oneOf() take(w) }

  action pageFor(p: str): bool =
    rsMailPublish(p, rs.nextRequestId, 0, Map(), 0)
      .then(all { rs.pending != Set(), nondet x = rs.pending.oneOf() rsTakeOn("r1", rs.replicas.get("r1").connection, x) })
      .then(rsRead("r1", p, "mail")).then(rsNoWrite("r1", p, "mail")).then(rsMake("r1", p, "mail"))
  action sendAny = all {
    rs.outbox.exists(x => x.stage == "made"), nondet x = rs.outbox.filter(y => y.stage == "made").oneOf() rsSend(x),
  }



  action unchangedAll = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest }
  def owns(r: str): bool = nodes.get(r).role == "owner"
  action rowOr(r: str, s: str): bool = if (owns(r) and nodes.get(r).dirty.contains(s)) writeRow(r, s) else unchangedAll
  action mOr(r: str): bool = if (owns(r) and mPos(nodes.get(r)) > bkt.m) writeM(r) else unchangedAll
  action placeOr(r: str): bool =
    if (owns(r) and rsPlaceMoves(nodes.get(r)) and nodes.get(r).stretch == Set()) writePlace(r) else unchangedAll

  action rsSinceSent(r: str, s: str): bool =
    if (owns(r) and rsSinceNext(nodes.get(r), s) and not(bkt.sign)) rsTellsSince(r, s) else unchangedAll

  action rsSinceOr(r: str, s: str): bool =
    if (owns(r) and rsSinceNext(nodes.get(r), s) and not(bkt.sign)) rsTellsSince(r, s).then(
      if (wire.exists(w => w.rep == r and w.stage == "client")) pushFrom(r).then(storeFrom(r)) else unchangedAll)
    else unchangedAll

  action rsSumOr(r: str): bool = rsSinceOr(r, "s1").then(rsSinceOr(r, "s1")).then(rsSinceOr(r, "s2"))
    .then(rsSinceOr(r, "s2")).then(
    if (owns(r) and rsSumDue(nodes.get(r)) and not(bkt.sign)) rsSumCompared(r) else unchangedAll)

  action writesAll(r: str): bool =
    if (MODE == "batch") writeKeys(r) else rowOr(r, "s1").then(rowOr(r, "s2")).then(mOr(r)).then(placeOr(r))
  action rsLookOr(r: str): bool =
    val me = nodes.get(r)
    val shown = if (not(rsStores)) rsPlaceTaken else bkt.plog == log.id
      and (if (rsSumFirst(me)) rsRecordGone(me) else rsLookTakes(me).exists(x => rsNotThere(x)))
    val due = not(rsCompared(me)) or (rsStores and rsGoodLookDue(me))
      or (not(rsSumFirst(me)) and (not(me.looked) or not(rsFirstPlaceCompared(me))))
    if (owns(r) and (shown or due))
      rsLookAgain(r)
    else unchangedAll
  action wk(r: str): bool =
    if (not(rsLooks)) writesAll(r) else if (rsStores) rsLookOr(r).then(rsSumOr(r)).then(
      if (bkt.sign) unchangedAll else rsLookOr(r).then(if (bkt.sign) unchangedAll else writesAll(r)))
    else rsLookOr(r).then(if (bkt.sign) unchangedAll else writesAll(r))

  pure def deliverable(x: Text): bool = x.stage == "queue"
  action deliverAny = if (rs.outbox.exists(x => x.stage == "sent")) all {
      nondet x = rs.outbox.filter(y => y.stage == "sent").oneOf() rsDeliver(x),
    } else all {
      rs.texts.exists(deliverable), nondet x = rs.texts.filter(deliverable).oneOf() rsDeliverLive(x),
    }
  action forwardAny = all {
    rs.texts.exists(x => x.stage != "queue"), nondet x = rs.texts.filter(y => y.stage != "queue").oneOf() rsForward(x),
  }

  action s2GetsU3 =
    publish("A").then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))

  action r1Again = reconnect("r1").then(readIds("r1"))

  action waitOut = tick(FULL_WAIT).then(r1Again)

  action again(r: str, s: str): bool = resend(r, s).then(pushAny).then(storeAny).then(check(r, s))


  action storeFrom(r: str): bool = all {
    wire.exists(w => w.rep == r and w.stage != "client"),
    nondet w = wire.filter(x => x.rep == r and x.stage != "client").oneOf() storeApply(w, true, false, false),
  }



  run landedNoNumberCaseTest =
    initProfile("tinyNoNum").then(publish("A")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(all {
        wire.exists(w => w.stage != "client"),
        nondet w = wire.filter(x => x.stage != "client").oneOf() storeApply(w, true, false, true),
      })
      .then(resend("r1", "s1")).then(pushAny).then(storeAny).then(check("r1", "s1"))
      .expect(allHold and mbox.copies.size() == 1 and nodes.get("r1").pend.get("s1").st == "idle"
        and nodes.get("r1").sc.get("s1") == 3)





  run batchConditionFirstOnlyTest =
    initProfile("twoOwners")
      .then(publish("B")).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", true))
      .then(pushAny).then(pause("r1"))
      .then(takeover("r2"))
      .then(storeFrom("r1"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(handle("r2", "s1", false)).then(pushAny).then(storeFrom("r2"))
      .then(all { wire.exists(x => x.stage == "rest"), nondet x = wire.filter(y => y.stage == "rest").oneOf() storeRest(x) })
      .expect(not(NoRepeat))




  run followerStopsAtReadTest =
    initProfile("lateCopy")
      .then(publish("A")).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(writeRow("r1", "s2"))
      .then(handle("r1", "s2", false)).then(pushAny)
      .then(resolve("r1", "s2"))
      .then(close)
      .then(tick(STALL)).then(storeAny)
      .then(tick(LIFE)).then(r1Again).then(readList("r1", false))
      .then(handle("r1", "s2", false))
      .expect(not(NumberCurrent))



  run oldAnswerOnNewConnTest =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(pageFor("s2a")).then(rsPause("r1"))
      .then(close)
      .then(waitOut)
      .then(barrier("r1"))
      .then(rsResume("r1")).then(rsConnectAt("r1", true, 0)).then(sendAny).then(deliverAny)
      .expect(not(LiveSecrecy))




  run waitWithoutMarginTest =
    initProfile("lateCopy")
      .then(s2GetsU3)
      .then(close)
      .then(tick(STALL)).then(tick(STALL)).then(tick(MIN))
      .then(pushAny)
      .then(tick(MIN)).then(r1Again).then(tick(LEADER))
      .then(barrier("r1"))
      .then(storeAny)
      .expect(not(LateCopySecrecy))



  run noWaitTest =
    initProfile("lateCopy").then(s2GetsU3).then(close).then(barrier("r1")).then(pushAny).then(storeAny)
      .expect(not(LateCopySecrecy))



  run endlessConnectionTest =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(tick(LIFE)).then(rsConnectAt("r1", false, 0)).then(rsPrivateReadFrom("r1", false, true))
      .then(pageFor("s2a")).then(rsPause("r1"))
      .then(close)
      .then(tick(FULL_WAIT)).then(r1Again)
      .then(barrier("r1"))
      .then(rsResume("r1")).then(sendAny).then(deliverAny)
      .expect(not(LiveSecrecy))



  run noBarrierTest =
    initProfile("noQuorum")
      .then(s2GetsU3).then(pushAny).then(takeAny)
      .then(close)
      .then(waitOut)
      .then(barrier("r1"))
      .then(storeAny)
      .expect(not(LateCopySecrecy))



  run clientResendTest =
    initProfile("lateCopy")
      .then(s2GetsU3)
      .then(close)
      .then(waitOut)
      .then(barrier("r1"))
      .then(pushAny).then(storeAny)
      .expect(not(LateCopySecrecy))








  run newConnKeepsListTest =
    initProfile("lateCopy")
      .then(publish("A"))
      .then(tick(105)).then(close).then(tick(3)).then(readList("r1", true))
      .then(tick(MIN)).then(reconnectAt("r1", CLOCK)).then(readIds("r1"))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pause("r1"))
      .then(tick(LIFE)).then(tick(MIN)).then(tick(4))
      .then(resume("r1")).then(pushAny)
      .then(tick(1)).then(r1Again)
      .then(tick(STALL)).then(tick(MIN)).then(tick(MIN)).then(tick(6)).then(storeAny)
      .then(tick(HOLD)).then(forwardAny).then(tick(HOLD)).then(forwardAny)
      .then(r1Again).then(tick(QUEUE - 10)).then(barrier("r1"))
      .then(tick(10)).then(deliverAny)
      .expect(not(LiveSecrecy) and LateCopySecrecy)




  action latestCopyAt(c0: int): bool =
    initProfile("lateCopy")
      .then(publish("A"))
      .then(tick(c0)).then(close).then(tick(LIFE - c0))
      .then(reconnectAt("r1", CLOCK)).then(readIds("r1")).then(readList("r1", true))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pause("r1"))
      .then(tick(LIFE)).then(tick(MIN)).then(tick(CLOSING))
      .then(resume("r1")).then(pushAny)
      .then(tick(1)).then(r1Again)
      .then(tick(STALL)).then(tick(MIN)).then(tick(MIN)).then(tick(6))

  action latestTextAt(c0: int): bool =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(tick(c0)).then(close).then(tick(LIFE - c0))
      .then(rsConnectAt("r1", true, CLOCK)).then(rsPrivateReadFrom("r1", true, true)).then(pageFor("s2a"))
      .then(rsPause("r1"))
      .then(tick(LIFE)).then(tick(MIN)).then(tick(CLOSING))
      .then(rsResume("r1")).then(sendAny)
      .then(tick(1)).then(r1Again)
      .then(tick(STALL)).then(tick(MIN)).then(tick(MIN)).then(tick(6))

  action latestCopy = latestCopyAt(117)
  action latestText = latestTextAt(117)



  run marginShortTest = latestCopy.then(barrier("r1")).then(storeAny).expect(not(LateCopySecrecy))
  run marginShortReadTest = latestText.then(barrier("r1")).then(deliverAny).expect(not(LiveSecrecy))



  action pushHeldToTheEnd = tick(HOLD).then(forwardAny).then(tick(HOLD)).then(forwardAny).then(r1Again).then(tick(QUEUE))



  run liveShortTest = latestCopy.then(storeAny).then(pushHeldToTheEnd).then(barrier("r1")).then(deliverAny)
    .expect(not(LiveSecrecy) and LateCopySecrecy)




  run staleAtTwentyTest = latestCopyAt(116).then(storeAny).then(pushHeldToTheEnd).then(barrier("r1")).then(deliverAny)
    .expect(not(LiveSecrecy))






  run numberWithoutLogTest =
    initProfile("logRestore")
      .then(publish("B")).then(publish("B"))
      .then(handle("r1", "s1", false)).then(writeRow("r1", "s1")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(handle("r1", "s1", false)).then(pushAny).then(pause("r1"))
      .then(takeover("r2")).then(writeRow("r2", "s1")).then(storeAny)
      .then(logRestore(2))
      .then(reconnect("r2")).then(readIds("r2"))
      .then(publish("B"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny).then(check("r2", "s1"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r2"))
      .expect(not(AtLeastOnce))




  run exactSubjectTest =
    initProfile("rights")
      .then(s2GetsU3).then(pushAny).then(pause("r1"))
      .then(close)
      .then(takeover("r2")).then(readList("r2", false))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(rehash("s2")).then(publish("B"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(storeAny)
      .then(pushAny).then(storeAny)
      .expect(not(ChainIntact))



  action agedOutU6 =
    initProfile("agedOut")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
      .then(rewrite("s1")).then(rewrite("s2"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(wk("r1"))
      .then(expire).then(expire).then(expire).then(expireCopy).then(expireCopy)
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(pushAny).then(storeAny)


  run emptyAsDamageTest =
    agedOutU6.then(check("r1", "s1"))
      .then(again("r1", "s1")).then(again("r1", "s1")).then(again("r1", "s1")).then(again("r1", "s1"))
      .expect(not(MailGoesOn))


  run refusalDoneTest =
    agedOutU6
      .then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(not(AtLeastOnce))





  run noTailReadTest =
    initProfile("takeoverClose")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(pause("r1")).then(takeover("r2"))
      .then(close).then(readList("r2", false))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(writeRow("r2", "s2"))
      .then(handle("r2", "s2", false))
      .then(tick(LIFE)).then(tick(LIFE)).then(reconnect("r2")).then(readIds("r2"))
      .expect(not(NumberCurrent))




  run shortFollowTest =
    initProfile("takeoverClose")
      .then(s2GetsU3).then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(writeRow("r2", "s2"))
      .then(tick(STALL)).then(storeAny)
      .then(close).then(readList("r2", false))
      .then(handle("r2", "s2", false))
      .then(tick(LIFE)).then(tick(LIFE)).then(reconnect("r2")).then(readIds("r2"))
      .expect(not(NumberCurrent))





  run resendOnlyTest =
    initProfile("lateCopy")
      .then(publish("A")).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(writeRow("r1", "s2"))
      .then(tick(LIFE - STALL)).then(readList("r1", false)).then(handle("r1", "s2", false)).then(pushAny)
      .then(tick(STALL)).then(r1Again).then(close).then(readList("r1", false))
      .then(handle("r1", "s2", false))
      .then(tick(4)).then(storeAny)
      .expect(not(NumberCurrent))


  action copyBeforeKeys =
    initProfile("twoOwners")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))



  run tailNoMarkTest = copyBeforeKeys.then(pushAny).then(storeAny).expect(not(NoRepeat))





  run lateKeysTest =
    initProfile("twoOwners")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(pause("r1")).then(takeover("r2"))
      .then(publish("B"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny)
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(followTail("r2")).then(wk("r2"))
      .then(resume("r1")).then(wk("r1"))
      .then(tick(LIFE)).then(tick(LIFE)).then(reconnect("r2")).then(readIds("r2"))
      .expect(not(NumberCurrent))




  action listEnded =
    initProfile("listEnds")
      .then(publish("B")).then(rewrite("s1")).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false))
      .then(wk("r1"))
      .then(expire).then(expire)
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s1", false))
      .then(wk("r2"))

  run listEndedTest = listEnded.expect(not(AtLeastOnce))



  action refusedThenLag =
    initProfile("leaderLag")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(pushAny)
      .then(storeFrom("r1")).then(storeFrom("r2"))
      .then(leaderLag)




  run notThereAsDamageTest =
    refusedThenLag
      .then(check("r2", "s1")).then(catchUp)
      .then(resend("r2", "s1")).then(pushAny).then(storeAny)
      .expect(not(NoRepeat))



  action indexLostU4 =
    initProfile("unloadable")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(loseIndex("s1"))
      .then(publish("B")).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)




  run noIndexReadableTest =
    indexLostU4.then(check("r1", "s1"))
      .then(again("r1", "s1")).then(again("r1", "s1")).then(again("r1", "s1")).then(again("r1", "s1"))
      .expect(not(MailGoesOn))



  run zeroOnNamedTest =
    initProfile("unloadable")
      .then(publish("B"))
      .then(takeover("r2"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(damage("s1"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny).then(check("r2", "s1"))
      .then(again("r2", "s1")).then(again("r2", "s1")).then(again("r2", "s1")).then(again("r2", "s1"))
      .expect(not(MailGoesOn))




  run listNotKeptTest =
    initProfile("behindList")
      .then(publish("B")).then(rewrite("s1"))
      .then(expire)
      .then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(handle("r2", "s2", false))
      .then(wk("r2"))
      .expect(not(AtLeastOnce))



  run fullForGoodTest =
    initProfile("allMeet")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny)
      .then(fill).then(storeAny)
      .then(room)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(not(AtLeastOnce))



  val allHold: bool = AtLeastOnce and Order and NoRepeat and NumberCurrent and
    ChainIntact and MailGoesOn and BatchWithoutHole and WalkBackComplete and GapEntryCaused and GapEntryFirst
    and ServiceGapFirst and RecordKeepsGap and GapOnce and GapNotForLoss



  run readPausedCaseTest =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(pageFor("s2a")).then(rsPause("r1"))
      .then(close)
      .then(waitOut)
      .then(barrier("r1"))
      .expect(readPausedSeen and allHold)




  run latestCopyCaseTest =
    latestCopy.then(storeAny).then(pushHeldToTheEnd).then(deliverAny).then(tick(1)).then(barrier("r1"))
      .expect(allHold and priv.counted and env.now == priv.closedAt + FULL_WAIT
        and mbox.copies.exists(c => c.st == priv.closedAt + STORE_WAIT - 1))

  run latestTextCaseTest =
    latestText.then(deliverAny).then(tick(FULL_WAIT - STORE_WAIT + 1)).then(r1Again).then(barrier("r1"))
      .expect(allHold and priv.counted and env.now == priv.closedAt + FULL_WAIT)



  run livePushLateFinding =
    latestCopy.then(storeAny).then(tick(1)).then(barrier("r1")).then(forwardAny).then(forwardAny).then(deliverAny)
      .expect(not(LiveSecrecy) and LateCopySecrecy)


  run livePushLatestFinding =
    latestCopy.then(storeAny).then(tick(1)).then(barrier("r1")).then(tick(HOLD - 1)).then(forwardAny)
      .then(tick(HOLD)).then(forwardAny).then(tick(QUEUE)).then(deliverAny)
      .expect(not(LiveSecrecy) and env.now == priv.closedAt + FULL_WAIT - 1)

  run livePushBoundFinding =
    latestCopy.then(storeAny).then(tick(1)).then(barrier("r1")).then(tick(HOLD - 1)).then(forwardAny)
      .then(tick(HOLD)).then(forwardAny).then(tick(QUEUE + 1))
      .expect(rs.texts == Set() and LiveSecrecy)


  run agedOutCaseTest =
    agedOutU6.then(check("r1", "s1"))
      .then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .expect(agedOutSeen and allHold)



  run copyBeforeKeysCaseTest =
    copyBeforeKeys
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r2"))
      .expect(allHold and copiesOf("s1").size() == 1 and bkt.keys.get("s1").num == 1 and bkt.pseq == 3)



  run leaderLagCaseTest =
    refusedThenLag
      .then(check("r2", "s1")).then(catchUp).then(check("r2", "s1"))
      .expect(lagReadSeen == false and allHold and copiesOf("s1").size() == 1 and nodes.get("r2").pend.get("s1").st == "idle")




  run lagRowCaseTest =
    initProfile("leaderLag")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(storeAny).then(followTail("r2"))
      .then(leaderLag)
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
      .then(check("r2", "s1")).then(catchUp).then(check("r2", "s1"))
      .then(resend("r2", "s1")).then(pushAny).then(storeAny)
      .expect(allHold and copiesOf("s1").size() == 2 and ghost.alerts == 0)



  run lostIndexCaseTest =
    indexLostU4.then(repair).then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .expect(allHold and copiesOf("s1").size() == 2 and ghost.alerts == 0)




  action resendOverLostIndex =
    initProfile("unloadable")
      .then(publish("B")).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(all { wire.exists(w => w.stage == "hub"), nondet w = wire.filter(x => x.stage == "hub").oneOf() storeApply(w, false, false, false) })
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny)
      .then(loseIndex("s1"))
      .then(resume("r1")).then(resolve("r1", "s1"))
      .then(resend("r1", "s1")).then(pushAny).then(storeAny)


  run resendOverLostIndexTest = resendOverLostIndex.expect(not(WalkBackComplete))

  run resendOverLostIndexCaseTest =
    resendOverLostIndex.expect(allHold and copiesOf("s1").size() == 2 and nodes.get("r1").pend.get("s1").st == "retry")


  run listEndedCaseTest = listEnded.expect(allHold and ghost.gaps.exists(g => g._1 == "s2") and bkt.pseq == 5)



  action quorumReturn =
    initProfile("mboxRestore")
      .then(takeBackup).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .then(mboxRestore).then(reconnect("r1")).then(readIds("r1"))

  run quorumReturnCaseTest =
    quorumReturn
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(allHold and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1 and bkt.pseq == 3)

  run sameIdentityTest = quorumReturn.then(wk("r1")).expect(not(AtLeastOnce))


  action badU3 =
    initProfile("badEntry").then(publish("B")).then(unreadable(3))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
  run unreadableStopCaseTest = badU3.then(wk("r1")).expect(badEntrySeen and allHold and bkt.pseq == 2)
  run unreadableCaseTest =
    badU3.then(wk("r1")).then(readable)
      .then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(allHold and bkt.pseq == 3 and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1)

  run passUnreadableTest =
    badU3.then(handle("r1", "s1", false)).then(handle("r1", "s2", false)).then(wk("r1")).expect(not(AtLeastOnce))


  run rightsCaseTest =
    initProfile("rights")
      .then(s2GetsU3).then(pushAny).then(pause("r1"))
      .then(close)
      .then(takeover("r2")).then(readList("r2", false))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(rehash("s2")).then(publish("B"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(storeAny)
      .then(pushAny).then(storeAny).then(check("r2", "s2"))
      .then(resend("r2", "s2")).then(pushAny).then(storeAny)
      .expect(rightsChangeSeen and allHold)



  run fullWaitsCaseTest =
    initProfile("allMeet")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny)
      .then(fill).then(storeAny)
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny)
      .then(room)
      .then(resend("r2", "s1")).then(pushAny).then(storeAny)
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r2"))
      .expect(bkt.pseq == 3 and copiesOf("s1").size() == 1 and allHold)



  run allMeetCaseTest =
    initProfile("allMeet")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(takeBackup)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
      .then(mboxRestore)
      .then(r1Again)
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(pause("r1"))
      .then(fill)
      .then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
      .expect(allMeetSeen and allHold)







  action finish(r: str): bool = rowOr(r, "s1").then(rowOr(r, "s2")).then(mOr(r)).then(placeOr(r))

  action settle(r: str): bool = tick(LIFE).then(tick(LIFE)).then(reconnect(r)).then(readIds(r))
  val allDone: bool = allHold and not(takeoverUnderWay) and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1
    and bkt.pseq == 3 and bkt.keys.get("s1").num == 1 and bkt.keys.get("s2").num == 2

  action copiedIn(p: str): bool =
    initProfile(p)
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
  action copied: bool = copiedIn("twoOwners")


  val allButRepeat: bool = AtLeastOnce and Order and NumberCurrent and ChainIntact and MailGoesOn and BatchWithoutHole
    and WalkBackComplete
  action storeLost = all {
    wire.exists(w => w.stage != "client"),
    nondet w = wire.filter(x => x.stage != "client").oneOf() storeApply(w, false, false, false),
  }
  action r2Takes: bool = pause("r1").then(takeover("r2"))

  action r2Skips(s: str): bool = handle("r2", s, false).then(handle("r2", s, false)).then(handle("r2", s, false))

  run stopAfterCopiesCaseSingle =
    copied.then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2")).then(settle("r2")).expect(allDone)

  run stopAfterOneRowCaseSingle =
    copied.then(writeRow("r1", "s1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2"))
      .then(settle("r2")).expect(allDone)

  run stopAfterRowsCaseSingle =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)

  run stopBeforePlaceCaseSingle =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(r2Takes)
      .then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2")).then(settle("r2")).expect(allDone)


  run mBelowWaitingCaseSingle =
    copied.then(writeRow("r1", "s1")).then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone and bkt.m == 2)

  action r2Copies(s: str): bool =
    handle("r2", s, false).then(handle("r2", s, false)).then(handle("r2", s, false)).then(pushAny).then(storeAny)



  run mRestoreCaseSingle =
    copiedIn("singleCases").then(writeRow("r1", "s1")).then(writeM("r1")).then(logRestore(3)).then(reconnect("r2"))
      .then(readIds("r2")).then(takeover("r2")).then(r2Copies("s1"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(missingRowGap("r2", "s2"))
      .then(handle("r2", "s2", false)).then(pushAny).then(storeAny).then(followTail("r2"))
      .then(finish("r2"))
      .then(settle("r2")).expect(allButRepeat and bkt.m == 5 and bkt.pseq == 3)


  action besideCopy: bool =
    copiedIn("singleCases").then(writeRow("r1", "s1")).then(writeM("r1")).then(logRestore(3)).then(reconnect("r2"))
      .then(readIds("r2")).then(takeover("r2")).then(r2Copies("s1"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(missingRowGap("r2", "s2"))
  run gapBesideCopyCaseSingle =
    besideCopy.expect(ChainIntact and copiesOf("s2").exists(c => c.gapTo > 0 and c.prev == 2 and not(c.alone)))
  run gapNamesNoneFaultSingle = besideCopy.expect(not(ChainIntact))


  run mBeforeRowsFaultSingle =
    copied.then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2"))
      .then(settle("r2")).expect(allDone)


  run mBetweenRowsCaseSingle =
    copied.then(writeRow("r1", "s1")).then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)



  action restoredAfterM: bool =
    copiedIn("singleCases").then(writeM("r1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2"))
      .then(takeover("r2"))
  run mBeforeRestoreFaultSingle = restoredAfterM.then(settle("r2")).expect(not(NumberCurrent))




  run mBeforeRestoreGoesOnFaultSingle =
    restoredAfterM
      .then(handle("r2", "s1", false)).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
      .then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(missingRowGap("r2", "s2"))
      .then(handle("r2", "s2", false)).then(pushAny).then(storeAny)
      .then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allButRepeat and bkt.m == 6 and bkt.pseq == 3)

  run stopAfterPlaceCaseSingle =
    copied.then(finish("r1")).then(r2Takes).then(finish("r2")).then(settle("r2")).expect(allDone)

  run placeWaitsCaseSingle =
    copied.then(writeRow("r1", "s1")).then(mOr("r1")).expect(allHold and placePos(nodes.get("r1")) == 0)
  run placeAfterRowsCaseSingle =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writePlace("r1")).expect(allHold and bkt.pseq == 3)


  run lateRowCaseSingle =
    copied.then(r2Takes).then(resume("r1")).then(writeRow("r1", "s1")).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)


  action lateRowAfter: bool =
    copied.then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(followTail("r2"))
      .then(finish("r2")).then(resume("r1")).then(writeRow("r1", "s1"))

  run lateRowAfterCaseSingle =
    lateRowAfter.then(settle("r2")).expect(allHold and not(takeoverUnderWay) and bkt.keys.get("s1").num == 3)

  run rowNoConditionFaultSingle = lateRowAfter.then(settle("r2")).expect(not(NumberCurrent))



  run placeBeforeRowFaultSingle =
    copied.then(writeRow("r1", "s1")).then(writePlace("r1")).then(r2Takes).then(missingRowGap("r2", "s2"))
      .then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allHold and not(takeoverUnderWay) and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 2
        and bkt.pseq == 3 and bkt.keys.get("s1").num == 1 and bkt.keys.get("s2").num == 3)


  run placeNoOwnerFaultSingle =
    initProfile("twoOwners").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(writeRow("r1", "s1"))
      .then(r2Takes).then(r2Skips("s1")).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(handle("r2", "s2", false)).then(pushAny).then(storeAny).then(finish("r2"))
      .then(resume("r1")).then(writePlace("r1"))
      .expect(allHold and bkt.pseq == 0 and nodes.get("r1").role == "owner")


  action unansweredFirstIn(p: str): bool =
    initProfile(p).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeLost)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny).then(writeRow("r1", "s2"))
  action unansweredFirst: bool = unansweredFirstIn("singleCases")

  run mNoAnswerCaseSingle = unansweredFirst.then(mOr("r1")).expect(allHold and bkt.m == 0)
  run mNoAnswerSettledCaseSingle =
    unansweredFirst.then(resolve("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .then(check("r1", "s1")).then(finish("r1"))
      .expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 1 and bkt.pseq == 3)



  run noAnswerRestoreCaseSingle =
    unansweredFirst.then(mOr("r1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
      .then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
      .then(r2Copies("s2")).then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allButRepeat and bkt.m == 5)



  run noAnswerRestoreFaultSingle =
    unansweredFirst.then(writeM("r1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2"))
      .then(takeover("r2")).then(settle("r2")).expect(not(NumberCurrent))




  action lateCopyAfterTakeoverIn(p: str): bool =
    initProfile(p).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(r2Takes).then(storeAny)
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny).then(writeRow("r2", "s2"))
  action lateCopyAfterTakeover: bool = lateCopyAfterTakeoverIn("singleCases")

  run lateCopyTailCaseSingle = lateCopyAfterTakeover.then(mOr("r2")).expect(allHold and bkt.m == 0)
  run lateCopyReadCaseSingle =
    lateCopyAfterTakeover.then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 1)


  action secondTakeover: bool =
    pause("r2").then(resume("r1")).then(tick(LIFE)).then(reconnect("r1")).then(readIds("r1")).then(takeover("r1"))
  run lateCopyRestoreFaultSingle =
    lateCopyAfterTakeover.then(writeM("r2")).then(pause("r2")).then(resume("r1")).then(logRestore(3))
      .then(reconnect("r1")).then(readIds("r1")).then(takeover("r1")).then(settle("r1")).expect(not(NumberCurrent))

  run lateCopyNoRestoreFaultSingle = lateCopyAfterTakeover.then(writeM("r2")).then(secondTakeover).then(settle("r1"))
    .expect(allHold)



  action endedBetween: bool =
    copiedIn("singleCases").then(finish("r1"))
      .then(publish("B")).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(sessionEnds("s1"))
      .then(handle("r1", "s2", false)).then(pushAny).then(storeAny).then(writeRow("r1", "s2")).then(mOr("r1"))
  run endedWaitsCaseSingle = endedBetween.expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 0)


  run endedSessionCaseSingle =
    endedBetween.then(rowOr("r1", "s1")).then(rowOr("r1", "s1")).then(finish("r1"))
      .expect(allHold and bkt.m == 4 and bkt.pseq == 4 and bkt.keys.get("s1").num == 3 and bkt.keys.get("s2").num == 4)







  run cutCopiesCaseTest =
    copiedIn("cutCases").then(logCut(2)).then(r2Takes).expect(allHold and LostEndSigned and bkt.sign)

  action cutSkipped(r: str): bool =
    publish("B").then(skips(r, "s1")).then(skips(r, "s2")).then(wk(r))
  action skips(r: str, s: str): bool = handle(r, s, false).then(handle(r, s, false)).then(handle(r, s, false))

  action finds(r: str, s: str): bool = skips(r, s).then(pushAny).then(storeAny).then(check(r, s))

  run cutNoLookTest =
    copiedIn("cutCases").then(logCut(2)).then(r2Takes).then(cutSkipped("r2"))
      .expect(not(LostEndSigned) and not(AtLeastOnce))

  run cutAfterRowsCaseSingle =
    copiedIn("cutCases").then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(logCut(2)).then(r2Takes)
      .expect(allHold and LostEndSigned and bkt.sign)



  run cutAfterMCaseSingle =
    copiedIn("cutCases").then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(logCut(2))
      .then(r2Takes).expect(allHold and LostEndSigned and bkt.sign)


  run cutAfterMStaleFaultSingle =
    copiedIn("cutCases").then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(logCut(2))
      .then(r2Takes).then(publish("B")).then(skips("r2", "s1")).then(skips("r2", "s2")).then(finish("r2"))
      .expect(not(LostEndSigned) and not(AtLeastOnce))




  run cutMBeforeRowCaseSingle =
    copiedIn("cutCases").then(mOr("r1")).then(logCut(2)).then(r2Takes).expect(allHold and LostEndSigned and bkt.sign)
  run cutNoAnswerCaseSingle =
    unansweredFirstIn("cutCases").then(mOr("r1")).then(logCut(2)).then(r2Takes)
      .expect(allHold and LostEndSigned and bkt.sign)
  run cutLateCopyCaseSingle =
    lateCopyAfterTakeoverIn("cutCases").then(mOr("r2")).then(logCut(2)).then(secondTakeover)
      .expect(allHold and LostEndSigned and bkt.sign)



  action oneCopiedState: bool =
    initProfile("cutCases").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(wk("r1")).then(logCut(2)).then(r2Takes)
  run cutOneSessionCaseTest = oneCopiedState.expect(allHold and LostEndSigned and bkt.sign)


  run cutOneSessionStaleFaultTest =
    oneCopiedState.then(publish("B")).then(skips("r2", "s1")).then(skips("r2", "s2")).then(pushAny).then(storeAny)
      .then(wk("r2")).expect(not(LostEndSigned) and not(AtLeastOnce))



  action laterCopyState: bool =
    copiedIn("cutCases").then(wk("r1"))
      .then(publish("B")).then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(wk("r1"))
      .then(logCut(3)).then(r2Takes)
  run cutLaterCopyCaseTest = laterCopyState.expect(allHold and LostEndSigned and bkt.sign)


  run cutLaterCopyStaleFaultTest =
    laterCopyState.then(publish("B")).then(handle("r2", "s1", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny).then(wk("r2")).expect(not(LostEndSigned) and not(AtLeastOnce))





  action reusedCopyState: bool =
    initProfile("cutCases").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(wk("r1")).then(logCut(2)).then(publish("B"))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny).then(r2Takes)
  run cutReusedCopyCaseTest = reusedCopyState.expect(allHold and LostEndSigned and bkt.sign)

  run cutReusedCopyStaleFaultTest =
    reusedCopyState.then(skips("r2", "s1")).then(skips("r2", "s2")).then(wk("r2"))
      .expect(not(LostEndSigned) and not(AtLeastOnce))




  action agedState: bool =
    copiedIn("cutCases").then(wk("r1")).then(rewrite("s1")).then(rewrite("s2")).then(tick(MAXAGE))
      .then(ageLog).then(ageLog).then(ageLog)
      .then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
  run cutAgedOutCaseTest = agedState.expect(allHold and SignOnlyAfterLoss and not(bkt.sign))

  run cutAgedSignFaultTest = agedState.expect(not(SignOnlyAfterLoss))



  action twoCopiesState: bool =
    initProfile("cutCases").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(logCut(2)).then(publish("B"))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)

  action toM(r: str): bool =
    if (MODE == "batch") writeKeys(r) else rowOr(r, "s1").then(rowOr(r, "s2")).then(mOr(r))
  run cutTwoCopiesCaseTest =
    twoCopiesState.then(toM("r1")).expect(allHold and SignOnlyAfterLoss and bkt.sign and bkt.m == 0)


  run cutTwoCopiesKeptFaultTest = twoCopiesState.then(wk("r1")).expect(not(AtLeastOnce))


  run cutTwoCopiesKeptFaultSingle =
    twoCopiesState.then(toM("r1")).then(r2Takes).then(skips("r2", "s1")).then(skips("r2", "s2")).then(finish("r2"))
      .expect(not(LostEndSigned))



  action restoredState: bool =
    copiedIn("cutCases").then(wk("r1")).then(logRestore(2)).then(reconnect("r2")).then(readIds("r2"))
      .then(takeover("r2"))
  run cutRestoreCaseTest = restoredState.expect(allButRepeat and SignOnlyAfterLoss and not(bkt.sign))

  run cutRestoreOldIdFaultTest = restoredState.expect(not(SignOnlyAfterLoss))





  action cutAgedListBack: bool =
    initProfile("cutCases").then(publish("B")).then(handle("r1", "s1", false)).then(readList("r2", false))
      .then(tick(MAXAGE)).then(reconnectAt("r2", 0)).then(pause("r1")).then(publish("B")).then(pause("r2")).then(resume("r2"))
      .then(resume("r1")).then(rewrite("s1")).then(tick(4)).then(rewrite("s1")).then(ageLog).then(tick(MAXAGE))
      .then(publish("B")).then(reconnectAt("r1", CLOCK)).then(readList("r1", false)).then(logRestore(7)).then(tick(LIFE))
      .then(tick(MAXAGE)).then(reconnectAt("r1", CLOCK)).then(publish("B")).then(logCut(7)).then(reconnectAt("r2", CLOCK))
  run cutAgedListRestoreCaseTest =
    cutAgedListBack.then(readIds("r1")).then(readIds("r2"))
      .then(tick(1)).then(tick(LIFE)).then(tick(MIN)).then(tick(MAXAGE))
      .then(tick(MIN)).then(tick(MAXAGE)).then(tick(STALL)).then(tick(LIFE)).then(tick(STALL)).then(reconnectAt("r1", CLOCK))
      .then(reconnectAt("r2", CLOCK)).then(readIds("r2")).then(tick(STALL)).then(tick(MIN)).then(readIds("r1"))
      .then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s1", false)).then(writeRow("r1", "s1")).then(readList("r2", false)).then(writePlace("r1"))
      .then(readList("r1", true)).then(tick(1)).then(handle("r1", "s1", false))
      .expect(AtLeastOnce and nodes.get("r1").lst.get("s1") != NOLIST and nodes.get("r1").pend.get("s1").st == "out")






  action gapStart: bool =
    initProfile("gapCases")
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(wk("r1"))
  action gapMsgs: bool = publish("B").then(publish("B"))


  action gapDays: bool =
    tick(LIFE).then(rewrite("s1")).then(rewrite("s2")).then(tick(MAXAGE - 1))
      .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(r1Again)
  action gapState: bool = gapStart.then(gapMsgs).then(gapDays)
  action pushFrom(r: str): bool = all {
    wire.exists(w => w.rep == r and w.stage == "client"),
    nondet w = wire.filter(x => x.rep == r and x.stage == "client").oneOf() push(w),
  }

  action written(r: str, s: str): bool = handle(r, s, false).then(pushFrom(r)).then(storeFrom(r))

  action gapOn(r: str, s: str): bool = handle(r, s, false).then(handle(r, s, false)).then(written(r, s))
  action r2After: bool = pause("r1").then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))




  def logGapsOf(s: str): Set[Copy] = copiesOf(s).filter(c => c.gapTo > 0 and c.gapLog > 0)
  def rowLostOf(s: str): Set[Copy] = copiesOf(s).filter(c => c.gapTo > 0 and c.gapLog == 0)
  val oneEntryEach: bool = SESSIONS.forall(s => logGapsOf(s).size() == 1)
  val rowLostOnce: bool = SESSIONS.forall(s => rowLostOf(s).size() <= 1)

  action r2RowsLost: bool = missingRowGap("r2", "s1").then(missingRowGap("r2", "s2"))




  run gapEntriesCaseTest =
    gapState.then(written("r1", "s1")).then(written("r1", "s2")).then(publish("B"))
      .then(gapOn("r1", "s1")).then(gapOn("r1", "s2")).then(wk("r1"))
      .expect(allHold and oneEntryEach and bkt.pseq == 7
        and copyAt(1).logId == 0 and copyAt(1).gapTo == 4 and copyAt(1).gapFrom == 3)


  run gapQuietCaseTest =
    gapStart.then(gapMsgs)
      .then(written("r1", "s1")).then(written("r1", "s1")).then(written("r1", "s2")).then(written("r1", "s2"))
      .then(wk("r1")).then(gapDays).then(publish("B")).then(gapOn("r1", "s1")).then(gapOn("r1", "s2")).then(wk("r1"))
      .expect(allHold and mbox.copies.forall(c => c.gapTo == 0) and mbox.last == 6 and bkt.pseq == 7)




  action gapTakenState: bool = gapState.then(written("r1", "s1")).then(written("r1", "s2")).then(r2After)
  run gapTakeoverCaseTest =
    gapTakenState.then(r2RowsLost).then(handle("r2", "s1", false)).then(handle("r2", "s2", false)).then(publish("B"))
      .then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and SignOnlyAfterLoss and not(bkt.sign) and oneEntryEach and rowLostOnce and bkt.pseq == 7)


  run gapNamesMessageFaultTest = gapTakenState.expect(bkt.sign and not(SignOnlyAfterLoss))


  run gapNotInRowFaultTest = gapTakenState.then(missingRowGap("r2", "s1")).then(written("r2", "s1")).expect(not(GapOnce))



  action lostStartState: bool = gapStart.then(gapMsgs).then(loseStart).then(publish("B")).then(handle("r1", "s1", false))
  run gapLostStartCaseTest = lostStartState.expect(allHold and SignOnlyAfterLoss and bkt.sign)

  run gapLostStartFaultTest = lostStartState.expect(not(GapNotForLoss))


  run gapStopCaseTest =
    gapState.then(written("r1", "s1")).then(r2After).then(r2RowsLost).then(handle("r2", "s1", false))
      .then(written("r2", "s2")).then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and oneEntryEach and rowLostOnce and bkt.pseq == 7)


  run gapStopAfterRowCaseSingle =
    gapState.then(written("r1", "s1")).then(writeRow("r1", "s1")).then(writeM("r1")).then(r2After).then(r2RowsLost)
      .then(handle("r2", "s1", false)).then(written("r2", "s2"))
      .then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and oneEntryEach and rowLostOnce and bkt.pseq == 7)

  run gapNotInRowFaultSingle =
    gapState.then(written("r1", "s1")).then(writeRow("r1", "s1")).then(writeM("r1")).then(r2After)
      .then(missingRowGap("r2", "s1")).then(written("r2", "s1")).expect(not(GapOnce))



  action gapServedState: bool =
    gapStart.then(gapMsgs).then(written("r1", "s1")).then(written("r1", "s1")).then(wk("r1")).then(gapDays)
      .then(r2After)
  run gapServedCaseTest =
    gapServedState.then(r2RowsLost).then(handle("r2", "s1", false)).then(written("r2", "s2"))
      .then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and logGapsOf("s1") == Set() and logGapsOf("s2").size() == 1 and rowLostOnce and bkt.pseq == 7)

  run gapServedAgainFaultTest =
    gapServedState.then(missingRowGap("r2", "s1")).then(written("r2", "s1")).expect(not(GapOnce))



  run gapPlaceFirstFaultTest =
    gapState.then(handle("r1", "s1", false)).then(handle("r1", "s2", false)).then(wk("r1")).then(r2After)
      .then(publish("B")).then(missingRowGap("r2", "s1")).then(gapOn("r2", "s1"))
      .expect(not(GapEntryFirst) and not(AtLeastOnce))


  action gapLostState: bool =
    gapState.then(written("r1", "s1")).then(handle("r1", "s2", false)).then(pushFrom("r1")).then(storeLost)
      .then(wk("r1"))
  run gapLostWaitsCaseTest = gapLostState.expect(allHold and bkt.pseq == 2)
  run gapLostAnswerCaseTest =
    gapLostState.then(resolve("r1", "s2")).then(wk("r1")).expect(allHold and oneEntryEach and bkt.pseq == 4)


  pure val K1: Key = { num: 1, mlog: 1, mseq: 2, muid: 2, e: 1 }

  action endedUnread: bool = ageLog.then(ageLog).then(ageLog).then(expireCopy).then(expireCopy)


  action goneTakeover: bool =
    initRowLoss("rowLossZero").then(rowBack("s1", ZERO)).then(takeover("r2")).then(endedUnread)


  run goneRowCaseRow = goneTakeover.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and ses.get("s1").place == 4 and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)


  run zeroRowNoGapFaultRow = goneTakeover.then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1"))
    .expect(not(LossTold))




  action runningRefused: bool = initRowLoss("rowLoss").then(sessRead("s1")).then(rowBack("s1", K1))
    .then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(writeRow("r1", "s1"))
  action laterCopy: bool = tick(MAXAGE).then(reconnect("r1")).then(readIds("r1"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(publish("B")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
  run refusedRowKeptCaseRow = runningRefused.then(laterCopy).expect(LossTold and copyAt(4).prev == 3)


  run adoptOlderRowFaultRow = runningRefused.then(laterCopy).expect(not(LossTold))



  action runningGone: bool = initRowLoss("rowLoss").then(rowBack("s1", ZERO))
    .then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(writeRow("r1", "s1"))
  run runningGoneCaseRow = runningGone.then(writeRow("r1", "s1"))
    .expect(LossTold and OnlyNewOwnerTellsRowLost and nodes.get("r1").owe == Set()
      and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").num == 3)

  run runningOwnerTellsFaultRow = runningGone.then(missingRowGap("r1", "s1"))
    .expect(mbox.copies.exists(c => c.gapTo > 0 and c.gapLog == 0) and not(OnlyNewOwnerTellsRowLost))



  action runningZero: bool = initProfile("tinyRow").then(rowBack("s1", ZERO)).then(handle("r1", "s1", false))
    .then(writeRow("r1", "s1"))
  run runningZeroCaseRow = runningZero.then(writeRow("r1", "s1"))
    .expect(NoRepeat and RowTakenNamesOwnList and CleanRowStands and nodes.get("r1").owe == Set()
      and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").e == 1)


  run refusalClearsFaultRow = runningZero
    .expect(not(nodes.get("r1").dirty.contains("s1")) and bkt.keys.get("s1") != nodes.get("r1").key.get("s1")
      and not(RowTakenNamesOwnList) and not(CleanRowStands))

  run runningZeroRefusedCaseRow = runningZero.expect(CleanRowStands and nodes.get("r1").dirty.contains("s1"))




  action olderRowGone: bool = initRowLoss("rowLoss").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(endedUnread)
  run olderRowCaseRow = olderRowGone.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and OnlyNewOwnerTellsRowLost and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)


  run olderRowNoAgeCheckFaultRow = olderRowGone.then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
    .expect(not(LossTold))




  run agedBeforeSecondGapCaseRow = initRowLoss("rowLoss").then(handle("r1", "s1", false)).then(ageLog).then(pushAny)
    .then(storeAny).then(tick(MAXAGE)).then(reconnectAt("r1", CLOCK)).then(ageLog).then(readIds("r1")).then(ageLog)
    .then(publish("A")).then(expireCopy).then(reconnectAt("r2", CLOCK)).then(readList("r1", false))
    .then(writeRow("r1", "s1")).then(rowBack("s1", { num: 2, mlog: 1, mseq: 3, muid: 3, e: 1 })).then(readIds("r2"))
    .then(expireCopy).then(sessRead("s1")).then(ageLog).then(handle("r1", "s1", false)).then(writeM("r1"))
    .then(expireCopy).then(handle("r1", "s1", false)).then(pushAny).then(writeRow("r1", "s1"))
    .then(readList("r2", false)).then(takeover("r2")).then(storeAny).then(writeRow("r1", "s1"))
    .then(missingRowGap("r2", "s1")).then(followTail("r2")).then(handle("r2", "s1", false)).then(pushAny)
    .then(sessRead("s1")).then(storeAny)
    .expect(GapOnce and LossTold and mbox.first == 4 and copyAt(4).gapTo > 0 and copyAt(4).gapLog == 0
      and copyAt(5).gapLog == 1 and copyAt(5).gapTo == 4)

  run agedOlderRowCaseRow = initRowLoss("rowAged").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  run agedGoneRowCaseRow = initRowLoss("rowAgedZero").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and ses.get("s1").place == 4 and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)





  action renewedRow: bool = initRowLoss("rowRenew").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
  action renewedLater: bool = tick(MAXAGE).then(reconnect("r2")).then(readIds("r2"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
  run renewedRowCaseRow = renewedRow.then(renewedLater)
    .expect(LossTold and bkt.keys.get("s1").e == 5 and copyAt(4).prev == 3)


  run renewWithoutCompareFaultRow = renewedRow.then(renewedLater).expect(not(LossTold))


  run lateReadRowCaseRow = initRowLoss("rowRenew").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(rewrite("s1")).then(tick(MAXAGE)).then(reconnect("r2")).then(readIds("r2"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(missingRowGap("r2", "s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(4).gapTo > 0 and ses.get("s1").place == 4)


  action copyLandsAfterTakeover: bool = initProfile("tinyRow").then(publish("A")).then(handle("r1", "s1", false))
    .then(handle("r1", "s1", false)).then(takeover("r2")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)

  run judgedAfterBCaseRow = copyLandsAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1 and bkt.keys.get("s1").num == 1 and nodes.get("r2").cmp == Set())

  run copiedJudgedBeforeBFaultRow = copyLandsAfterTakeover.then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .expect(not(NoRepeat))


  run beganCaseRow = initBegan("rowBegan").then(takeover("r2")).then(missingRowGap("r2", "s1")).then(publish("A"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)


  run beganByRestsOnFaultRow = initBegan("rowBegan").then(takeover("r2")).then(publish("A"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1"))
    .expect(not(LossTold))


  run beganLostCaseRow = initBegan("rowBeganLost").then(takeover("r2")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (1, 3) and mbox.copies.forall(c => c.gapTo == 0) and copyAt(3).prev == 2)



  run restoredCaseRow = initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(missingRowGap("r2", "s1")).then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false))
    .then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)


  run restoredGapAloneCaseRow = initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(missingRowGap("r2", "s1")).then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false))
    .then(pushAny).then(storeAny)
    .expect(ChainIntact and copyAt(2).gapTo > 0 and copyAt(2).prev == 0 and copyAt(2).alone and copyAt(3).prev == 2)


  run writtenBackAsNewFaultRow = initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(sessRead("s1")).expect(not(LossTold))



  run restoredNewCaseRow = initBegan("rowRestoredNew").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (2, 0) and mbox.copies.forall(c => c.gapTo == 0) and bkt.keys.get("s1").num == 2
      and copyAt(3).prev == 2)



  action firstLostTakeover: bool = initProfile("rowFirstLost").then(publish("A")).then(publish("B"))
    .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
    .then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(bucketLoss).then(takeover("r2"))
    .then(handle("r2", "s1", false))
  run firstListCaseRow = firstLostTakeover.then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .expect(ChainIntact and NoRepeat and mbox.copies.size() == 3 and copyAt(3).prev == 2)



  action firstLostEnded: bool = firstLostTakeover.then(writeRow("r2", "s1")).then(tick(MAXAGE)).then(reconnect("r2"))
    .then(readIds("r2")).then(expireCopy).then(expireCopy).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
  run firstListEndedCaseRow = firstLostEnded.then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny)
    .then(storeAny).then(sessRead("s1")).expect(LossTold and copyAt(3).prev == 2)


  run firstListAtZeroFaultRow = firstLostEnded.then(sessRead("s1")).expect(not(LossTold))



  action agedPubCopy: bool = initRowLoss("rowAgedPub").then(writeRow("r1", "s1")).then(publish("B"))
    .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
  run agedPubRefusedCaseRow = agedPubCopy.expect(LossTold and copyAt(4).prev == 3)


  run agedPubAdoptFaultRow = agedPubCopy.expect(not(LossTold))





  action goneWhileSent: bool = initProfile("tinyRow").then(publish("A")).then(handle("r1", "s1", false))
    .then(writeRow("r1", "s1")).then(writePlace("r1")).then(rowBack("s1", ZERO)).then(handle("r1", "s1", false))
    .then(pushAny).then(takeover("r2")).then(storeAny).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
  run rowLostGoneCaseRow = goneWhileSent
    .expect(NoRepeat and mbox.copies.size() == 2 and copyAt(2).gapTo > 0 and copyAt(2).prev == 1
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 3)
  action agedWhileSent: bool = initRowLoss("rowLoss").then(handle("r1", "s1", false)).then(pushAny).then(takeover("r2"))
    .then(storeAny).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
  run rowLostAgedCaseRow = agedWhileSent
    .expect(NoRepeat and mbox.copies.size() == 4 and copyAt(4).gapTo > 0 and copyAt(4).prev == 3
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 5)

  run rowLostKeepsMarkGoneFaultRow = goneWhileSent.then(pushAny).then(storeAny).expect(not(NoRepeat))
  run rowLostKeepsMarkAgedFaultRow = agedWhileSent.then(pushAny).then(storeAny).expect(not(NoRepeat))




  action lostAfterTakeover: bool = initProfile("tinyLost").then(publish("A")).then(handle("r1", "s1", false))
    .then(handle("r1", "s1", false)).then(takeover("r2")).then(bucketLoss).then(pushAny)
    .then(handle("r2", "s1", false)).then(storeAny)
  run takeoverReadCaseRow = lostAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1 and nodes.get("r2").owe == Set() and nodes.get("r2").cmp == Set()
      and nodes.get("r2").role == "standby" and bkt.keys.get("s1") == ZERO)


  action addTakeover: bool = all {
    env' = { ...env, budget: env.budget.set("takeover", env.budget.get("takeover") + 1) },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }





  action gapHidesState: bool = goneWhileSent.then(tick(LIFE)).then(reconnect("r1")).then(readIds("r1"))
    .then(readList("r1", false)).then(addTakeover).then(takeover("r1")).then(missingRowGap("r1", "s1"))
    .then(handle("r1", "s1", false))
  run gapHidesCopyCaseRow = gapHidesState
    .expect(NoRepeat and mbox.copies.size() == 3 and nodes.get("r1").pend.get("s1").st == "idle"
      and nodes.get("r1").sc.get("s1") == 3 and nodes.get("r1").key.get("s1").mseq == 2)

  run gapHidesCopyFaultRow = gapHidesState.then(pushAny).then(storeAny).expect(not(NoRepeat))

  action addNoNum: bool = all {
    env' = { ...env, budget: env.budget.set("landNoNum", env.budget.get("landNoNum") + 1) },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action storeNoNum = all {
    wire.exists(w => w.stage != "client"),
    nondet w = wire.filter(x => x.stage != "client").oneOf() storeApply(w, true, false, true),
  }



  action refusedOnGap: bool = initProfile("tinyRow").then(publish("A")).then(handle("r1", "s1", false))
    .then(writeRow("r1", "s1")).then(writePlace("r1")).then(rowBack("s1", ZERO)).then(handle("r1", "s1", false))
    .then(pushAny).then(takeover("r2")).then(addNoNum).then(storeNoNum).then(missingRowGap("r2", "s1"))
    .then(resend("r1", "s1")).then(pushAny).then(storeAny).then(check("r1", "s1")).then(resend("r1", "s1"))
  run gapKeepsCopyFloorCaseRow = refusedOnGap
    .expect(NoRepeat and mbox.copies.size() == 2 and nodes.get("r1").pend.get("s1").st == "idle")

  run gapLosesCopyFloorFaultRow = refusedOnGap.then(pushAny).then(storeAny).expect(not(NoRepeat))
}


module wayAPathsRuns {
  import wayAPaths.*



  run newestListBehindTest =
    pinit("behind")
      .then(ppublish("T")).then(pmove(2)).then(plist("c", Set()))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(pclear("r1", "c")).then(pbatch("r1"))
      .expect(not(AtLeastOnceP))



  run directPredecessorOnlyTest =
    pinit("chain")
      .then(preplace("b")).then(pnames("b"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(preadOld("b", "a"))
      .then(pmove(0)).then(preplace("c")).then(pnames("c")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(pclear("r1", "c")).then(pbatch("r1"))
      .expect(not(AtLeastOnceP))




  run chainSigninTest =
    pinit("chain")
      .then(preplace("b")).then(pnames("b"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(preadOld("b", "a"))
      .then(pmove(0)).then(preplace("c")).then(pnames("c")).then(psignin("b")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .expect(not(DirectMailPrivate) and chainMoveSeen)



  run chainSigninCaseTest =
    pinit("chain")
      .then(preplace("b")).then(pnames("b"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(preadOld("b", "a"))
      .then(pmove(0)).then(preplace("c")).then(pnames("c")).then(ppublish("Da")).then(psignin("b")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pliveStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(pbatch("r1"))
      .expect(DirectMailPrivate and AtLeastOnceP and chainMoveSeen and boxes.get("b").indices().exists(i => boxes.get("b")[i] == 10)
        and not(boxes.get("c").indices().exists(i => boxes.get("c")[i] == 10)))




  action endedList =
    pinit("chain")
      .then(preplace("b")).then(pnames("b"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(preadOld("b", "a"))
      .then(plistEnd("b")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(pmove(0)).then(preplace("c")).then(pnames("c"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
  run endedListTest = endedList.expect(not(AtLeastOnceP))
  run endedListCaseTest = endedList.then(preadOld("c", "b"))
    .expect(AtLeastOnceP and DirectMailPrivate and boxes.get("b").indices().exists(i => boxes.get("b")[i] == 6)
      and oldRead.contains(("c", 6)))



  action foreignNameList =
    pinit("behind")
      .then(plist("a", Set("Db"))).then(ppublish("T")).then(ppublish("Db"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pbatch("r1"))
  run foreignNameListCaseTest = foreignNameList
    .expect(AtLeastOnceP and DirectMailPrivate and boxes.get("a") == [4])

  run listFilteredTest = foreignNameList.expect(not(AtLeastOnceP) and DirectMailPrivate)

  run uncheckedDirectNameTest = foreignNameList.expect(not(AtLeastOnceP) and not(DirectMailPrivate))



  action newWithMail =
    pinit("newSession")
      .then(ppublish("Dc")).then(ppublish("T")).then(pnew("c"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pbatch("r1"))
  run newWithMailCaseTest =
    newWithMail.then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(pclear("r1", "c")).then(pbatch("r1"))
      .expect(AtLeastOnceP and DirectMailPrivate and boxes.get("c") == [3] and not(pb.marks.get("c").on))

  run newNoMarkTest = newWithMail.expect(not(AtLeastOnceP))



  action wakeLeave: bool =
    pinit("chain").then(preplace("b")).then(pnames("b")).then(psignin("a")).then(ppublish("Da"))
      .then(plistEnd("a")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
  run wakeLeaveCaseTest =
    wakeLeave.expect(AtLeastOnceP and DirectMailPrivate and boxes.get("a") == [6, 8] and boxes.get("b") == [])

  run endedDropsOwnTest = wakeLeave.expect(not(AtLeastOnceP))
}




module wayAPaths {
  import waFault.*

  pure val PSESS = Set("a", "b", "c")

  pure val PRED = Map("a" -> "", "b" -> "a", "c" -> "b")
  pure val SUCC = Map("a" -> "b", "b" -> "c", "c" -> "")
  pure val DNAME = Map("a" -> "Da", "b" -> "Db", "c" -> "Dc")
  pure val DOWNER = Map("Da" -> "a", "Db" -> "b", "Dc" -> "c")
  pure val PTOPICS = Set("T", "Da", "Db", "Dc")
  pure val PREPS = Set("r1", "r2")
  pure val PKEYS = Set("publish", "move", "list", "replace", "names", "signin", "crash", "takeover", "readOld", "end", "new")
  pure val PPROFILES = Set("behind", "chain", "fastChain", "newSession")





  type PEnt = { kind: str, topic: str, sess: str, topics: Set[str], start: int, names: Set[str] }
  type PMark = { on: bool, from: int }

  type PBucket = { pos: int, marks: str -> PMark }

  type PRep = { role: str, live: int, rb: int, marks: str -> PMark }
  type PEnv = { profile: str, budget: str -> int }

  var penv: PEnv
  var plog: int -> PEnt
  var plast: int

  var boxes: str -> List[int]
  var pb: PBucket
  var preps: str -> PRep

  var oldRead: Set[(str, int)]
  var readDone: Set[(str, str)]

  pure val NOENT: PEnt = { kind: "none", topic: "", sess: "", topics: Set(), start: -1, names: Set() }
  pure val OFF: PMark = { on: false, from: 0 }
  pure def lastOf(l: List[int]): int = l.foldl(0, (a, x) => if (x > a) x else a)

  pure def pbudgets(p: str): str -> int =
    val m =
      if (p == "behind") Map("publish" -> 4, "move" -> 1, "list" -> 1, "crash" -> 1, "takeover" -> 1)
      else if (p == "chain" or p == "fastChain")
        Map("publish" -> 4, "move" -> 1, "list" -> 1, "replace" -> 2, "names" -> 2, "signin" -> 1, "readOld" -> 3, "end" -> 1)

      else if (p == "newSession") Map("publish" -> 3, "new" -> 1, "list" -> 1, "crash" -> 1, "takeover" -> 1)
      else Map()
    PKEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)

  def pallowed(k: str): bool = penv.budget.get(k) > 0
  def pspend(k: str): PEnv = { ...penv, budget: penv.budget.set(k, penv.budget.get(k) - 1) }
  def pe(q: int): PEnt = plog.get(q)
  def placesBefore(q: int): Set[int] = 1.to(q - 1).filter(p => p <= plast)
  def recOf(s: str, kind: str, q: int): Set[int] = placesBefore(q).filter(p => pe(p).kind == kind and pe(p).sess == s)


  def refusedList(p: int): bool = pe(p).kind == "list" and pe(p).topics.exists(t => t != "T" and t != DNAME.get(pe(p).sess))



  def recsAt(s: str, q: int, back: bool): Set[int] =
    1.to(plast).filter(p => pe(p).sess == s and
      (FAULT == "unchecked-direct-name" or FAULT == "list-filtered" or not(refusedList(p))) and (
      ((pe(p).kind == "list" or pe(p).kind == "move" or pe(p).kind == "end" or pe(p).kind == "new") and p < q) or
      (back and (pe(p).kind == "move" or (pe(p).kind == "new" and pe(p).start >= 0)) and pe(p).start < q)))
  def onPath(s: str, q: int): bool = recsAt(s, q, false) != Set()


  def progTopics(s: str, q: int, back: bool): Set[str] =
    val newest = recsAt(s, q, back).fold(0, (a, p) => if (p > a) p else a)

    val ts = if (newest == 0 or (pe(newest).kind == "new" and newest >= q)) Set() else pe(newest).topics
    if (FAULT == "list-filtered") ts.filter(t => t == "T" or t == DNAME.get(s)) else ts



  def addedNames(s: str, q: int): Set[str] =
    val ns = recOf(s, "names", q).fold(Set(), (acc, p) => acc.union(pe(p).names))
    ns.filter(x => FAULT == "woken-name-kept" or (recOf(x, "signin", q) == Set() and
      (FAULT == "through-names-kept" or throughSessions(x, s).forall(y => recOf(y, "signin", q) == Set()))))
      .map(x => DNAME.get(x))

  pure def throughSessions(x: str, s: str): Set[str] =
    if (SUCC.get(x) == s or SUCC.get(x) == "") Set() else Set(SUCC.get(x))



  def endedAt(s: str, q: int): bool =
    val rs = 1.to(plast).filter(p => p < q and pe(p).sess == s and
      (pe(p).kind == "list" or pe(p).kind == "move" or pe(p).kind == "end" or pe(p).kind == "new"))
    rs != Set() and pe(rs.fold(0, (a, p) => if (p > a) p else a)).kind == "end"


  def takenFrom(s: str, x: str, q: int): bool =
    1.to(plast).exists(p => p < q and pe(p).kind == "names" and pe(p).sess != s and pe(p).names.contains(x)
      and addedNames(pe(p).sess, q).contains(DNAME.get(x)))

  def follows(s: str, q: int, back: bool): Set[str] =
    if (recsAt(s, q, back) == Set()) Set()
    else if (endedAt(s, q))
      (if (takenFrom(s, s, q) or FAULT == "ended-drops-own") Set() else Set(DNAME.get(s)))
        .union(if (FAULT == "ended-drops-inherited") Set() else addedNames(s, q).filter(d => not(takenFrom(s, DOWNER.get(d), q))))
    else progTopics(s, q, back).union(Set(DNAME.get(s))).union(addedNames(s, q))




  def trueRecs(s: str, q: int): Set[int] = 1.to(plast).filter(p => pe(p).sess == s and not(refusedList(p)) and
    ((pe(p).kind == "list" and p < q) or (pe(p).kind == "end" and p < q) or (pe(p).kind == "new" and p < q) or
      (pe(p).kind == "move" and pe(p).start < q and (p < q or p <= pb.pos))))


  def newWaits(s: str, q: int): bool = 1.to(plast).exists(p => pe(p).kind == "new" and pe(p).sess == s and q < p and p <= pb.pos)
  def trueTopics(s: str, q: int): Set[str] =
    val newest = trueRecs(s, q).fold(0, (a, p) => if (p > a) p else a)
    if (newest == 0) Set() else pe(newest).topics.filter(t => t == "T")


  def replacedBefore(x: str, q: int): bool =
    SUCC.get(x) != "" and recOf(SUCC.get(x), "replace", q) != Set() and recOf(x, "signin", q) == Set()
  def chainOwner(x: str, q: int): str =
    if (not(replacedBefore(x, q))) x
    else
      val y = SUCC.get(x)
      if (not(replacedBefore(y, q))) y else SUCC.get(y)
  def chainPath(x: str, q: int): Set[str] =
    if (not(replacedBefore(x, q))) Set(x)
    else if (not(replacedBefore(SUCC.get(x), q))) Set(x, SUCC.get(x))
    else Set(x, SUCC.get(x), SUCC.get(SUCC.get(x)))
  def toGetP(s: str, q: int): bool =
    val e = pe(q)
    if (e.topic == "T") trueTopics(s, q).contains("T")
    else chainOwner(DOWNER.get(e.topic), q) == s and (trueRecs(s, q) != Set() or newWaits(s, q))



  def namesFor(y: str, x: str): int =
    recOf(y, "names", plast + 1).filter(p => pe(p).names.contains(x)).fold(0, (a, p) => if (a == 0 or p < a) p else a)
  def inherited(s: str): Set[str] = Set(PRED.get(s), if (PRED.get(s) == "") "" else PRED.get(PRED.get(s))).exclude(Set(""))


  def heldP(s: str, q: int): bool =
    boxes.get(s).indices().exists(i => boxes.get(s)[i] == q) or oldRead.contains((s, q)) or
      (pe(q).topic != "T" and recOf(s, "replace", plast + 1) != Set() and
        inherited(s).exists(x => not(readDone.contains((s, x))) and
          (recOf(s, "names", plast + 1) == Set() or (namesFor(s, x) > 0 and q < namesFor(s, x))) and
          boxes.get(x).indices().exists(i => boxes.get(x)[i] == q)))


  action pinit(p: str): bool = all {
    penv' = { profile: p, budget: pbudgets(p) },
    plog' = Map(1 -> { ...NOENT, kind: "list", sess: "a", topics: Set("T") }, 2 -> { ...NOENT, kind: "list", sess: "b", topics: Set("T") }),
    plast' = 2,
    boxes' = PSESS.mapBy(s => []),
    pb' = { pos: 0, marks: PSESS.mapBy(s => OFF) },
    preps' = Map("r1" -> { role: "owner", live: 1, rb: 1, marks: PSESS.mapBy(s => OFF) },
                 "r2" -> { role: "standby", live: 1, rb: 1, marks: PSESS.mapBy(s => OFF) }),
    oldRead' = Set(), readDone' = Set(),
  }

  action pappend(k: str, e: PEnt): bool = all {
    pallowed(k),
    plog' = plog.put(plast + 1, e), plast' = plast + 1, penv' = pspend(k),
    boxes' = boxes, pb' = pb, preps' = preps, oldRead' = oldRead, readDone' = readDone,
  }
  action ppublish(t: str): bool = pappend("publish", { ...NOENT, kind: "msg", topic: t })

  action plist(s: str, ts: Set[str]): bool = all { onPath(s, plast + 1), pappend("list", { ...NOENT, kind: "list", sess: s, topics: ts }) }

  action pmove(start: int): bool = all {
    not(onPath("c", plast + 1)), start < plast,
    pappend("move", { ...NOENT, kind: "move", sess: "c", topics: Set("T"), start: start }),
  }


  action preplace(y: str): bool = all {
    PRED.get(y) != "", recOf(y, "replace", plast + 1) == Set(), onPath(y, plast + 1),
    PRED.get(y) == "a" or recOf(PRED.get(y), "replace", plast + 1) != Set(),
    penv.profile != "chain" or PRED.get(y) == "a" or (namesFor(PRED.get(y), "a") > 0 and readDone.contains((PRED.get(y), "a"))),
    pappend("replace", { ...NOENT, kind: "replace", sess: y, names: Set(PRED.get(y)) }),
  }


  action pnames(y: str): bool =
    val preds = Set(PRED.get(y)).union(
      if (FAULT != "direct-predecessor-only" and PRED.get(PRED.get(y)) != "" and recOf(PRED.get(y), "replace", plast + 1) != Set())
        Set(PRED.get(PRED.get(y))) else Set())
    all {
      recOf(y, "replace", plast + 1) != Set(), not(replacedBefore(y, plast + 1)),
      recOf(y, "names", plast + 1).forall(p => pe(p).names != preds),
      pappend("names", { ...NOENT, kind: "names", sess: y, names: preds }),
    }

  action psignin(x: str): bool = all {
    SUCC.get(x) != "", recOf(SUCC.get(x), "replace", plast + 1) != Set(),
    pappend("signin", { ...NOENT, kind: "signin", sess: x }),
  }

  action plistEnd(s: str): bool = all { onPath(s, plast + 1), not(endedAt(s, plast + 1)), pappend("end", { ...NOENT, kind: "end", sess: s }) }


  action pnew(s: str): bool =
    val waiting = 1.to(plast).filter(p => pe(p).kind == "msg" and pe(p).topic == DNAME.get(s))
    val start = if (waiting == Set()) -1 else waiting.fold(plast, (a, p) => if (p < a) p else a) - 1
    all { not(onPath(s, plast + 1)), pappend("new", { ...NOENT, kind: "new", sess: s, topics: Set("T"), start: start }) }




  action preadOld(y: str, x: str): bool =
    val p0 = namesFor(y, x)
    val upTo = if (FAULT == "read-before-name") pb.pos + 1 else p0
    all {
      pallowed("readOld"), inherited(y).contains(x), not(readDone.contains((y, x))), recOf(y, "replace", plast + 1) != Set(),
      if (FAULT == "read-before-name") true else p0 > 0 and pb.pos >= p0,
      oldRead' = oldRead.union(boxes.get(x).foldl(Set(), (acc, q) =>
        if (q < upTo and pe(q).topic != "T") acc.union(Set((y, q))) else acc)),
      readDone' = readDone.union(Set((y, x))),
      penv' = pspend("readOld"),
      plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, preps' = preps,
    }

  def addTo(bs: str -> List[int], s: str, q: int): str -> List[int] =
    if (lastOf(bs.get(s)) >= q) bs else bs.set(s, bs.get(s).append(q))




  action pliveStep(r: str): bool =
    val me = preps.get(r)
    val q = me.live
    val e = pe(q)
    val gets = PSESS.filter(s => e.kind == "msg" and follows(s, q, false).contains(e.topic) and
      (FAULT == "live-copies-behind" or not(me.marks.get(s).on)))
    val anyOn = PSESS.exists(s => me.marks.get(s).on)
    val startsMark = e.kind == "move" or (e.kind == "new" and e.start >= 0 and FAULT != "new-no-mark")
    all {
      me.role == "owner", q <= plast,
      boxes' = gets.fold(boxes, (bs, s) => addTo(bs, s, q)),
      preps' = preps.set(r, {
        ...me, live: q + 1,
        marks: if (startsMark) me.marks.set(e.sess, { on: true, from: e.start + 1 }) else me.marks,
        rb: if (not(startsMark)) me.rb else if (not(anyOn) or e.start + 1 < me.rb) e.start + 1 else me.rb,
      }),
      penv' = penv, plog' = plog, plast' = plast, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }



  action prbStep(r: str): bool =
    val me = preps.get(r)
    val q = me.rb
    val e = pe(q)
    val gets = PSESS.filter(s => me.marks.get(s).on and me.marks.get(s).from <= q and e.kind == "msg" and
      follows(s, if (FAULT == "newest-list-behind") me.live else q, true).contains(e.topic))
    all {
      me.role == "owner", PSESS.exists(s => me.marks.get(s).on), q < me.live,
      boxes' = gets.fold(boxes, (bs, s) => addTo(bs, s, q)),
      preps' = preps.set(r, { ...me, rb: q + 1 }),
      penv' = penv, plog' = plog, plast' = plast, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }



  action pclear(r: str, s: str): bool =
    val me = preps.get(r)
    all {
      me.role == "owner", me.marks.get(s).on,
      me.rb >= me.live or (FAULT == "mark-cleared-early" and me.rb > me.marks.get(s).from),
      preps' = preps.set(r, { ...me, marks: me.marks.set(s, OFF) }),
      penv' = penv, plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }



  action pbatch(r: str): bool =
    val me = preps.get(r)
    all {
      me.role == "owner",
      pb' = { pos: me.live - 1, marks: if (FAULT == "place-before-mark") pb.marks else me.marks },
      penv' = penv, plog' = plog, plast' = plast, boxes' = boxes, preps' = preps, oldRead' = oldRead, readDone' = readDone,
    }
  action pmarks(r: str): bool = all {
    preps.get(r).role == "owner", FAULT == "place-before-mark",
    pb' = { ...pb, marks: preps.get(r).marks },
    penv' = penv, plog' = plog, plast' = plast, boxes' = boxes, preps' = preps, oldRead' = oldRead, readDone' = readDone,
  }

  action pcrash(r: str): bool = all {
    pallowed("crash"), preps.get(r).role == "owner",
    preps' = preps.set(r, { role: "standby", live: 1, rb: 1, marks: PSESS.mapBy(s => OFF) }),
    penv' = pspend("crash"), plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, oldRead' = oldRead, readDone' = readDone,
  }

  action ptakeover(r: str): bool =
    val low = PSESS.fold(pb.pos + 1, (a, s) => if (pb.marks.get(s).on and pb.marks.get(s).from < a) pb.marks.get(s).from else a)
    all {
      pallowed("takeover"), preps.get(r).role != "owner", not(PREPS.exists(x => preps.get(x).role == "owner")),
      preps' = preps.set(r, { role: "owner", live: pb.pos + 1, rb: low, marks: pb.marks }),
      penv' = pspend("takeover"), plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }

  action pstep: bool = any {
    nondet t = PTOPICS.oneOf() ppublish(t),
    nondet s = PSESS.oneOf() nondet ts = PTOPICS.powerset().oneOf() plist(s, ts),
    nondet st = 0.to(plast).oneOf() pmove(st),
    nondet y = PSESS.oneOf() any {
      preplace(y), pnames(y), psignin(y), plistEnd(y), pnew(y), nondet x = PSESS.oneOf() preadOld(y, x),
    },
    nondet r = PREPS.oneOf() any {
      pliveStep(r), prbStep(r), pbatch(r), pmarks(r), pcrash(r), ptakeover(r),
      nondet s = PSESS.oneOf() pclear(r, s),
    },
  }



  val AtLeastOnceP: bool = 1.to(pb.pos).forall(q =>
    q > plast or pe(q).kind != "msg" or PSESS.forall(s =>
      toGetP(s, q) implies (heldP(s, q) or (pb.marks.get(s).on and pb.marks.get(s).from <= q))))



  val DirectMailPrivate: bool = PSESS.forall(y => boxes.get(y).indices().forall(i =>
    val q = boxes.get(y)[i]
    pe(q).topic == "T" or chainPath(DOWNER.get(pe(q).topic), q).contains(y)))


  val behindCaughtUpSeen: bool = PSESS.exists(s => pe(1.to(plast).fold(1, (a, p) => if (pe(p).kind == "move") p else a)).kind == "move")
    and boxes.get("c").length() >= 2 and not(pb.marks.get("c").on) and pb.pos >= plast
  val chainMoveSeen: bool = recOf("c", "names", plast + 1).exists(p => pe(p).names.size() == 2) and
    boxes.get("c").indices().exists(i => pe(boxes.get("c")[i]).topic == "Da")
  val newBehindSeen: bool = 1.to(plast).exists(p => pe(p).kind == "new" and pe(p).start >= 0) and pb.marks.get("c").on
  val signinSeen: bool = 1.to(plast).exists(p => pe(p).kind == "signin") and pb.pos >= plast
  val oldReadSeen: bool = oldRead != Set()
}

module wayAPathsSim {
  import wayAPaths.*
  action init = nondet p = PPROFILES.oneOf() pinit(p)
  action initBehind = pinit("behind")
  action initChain = pinit("chain")
  action initFastChain = pinit("fastChain")
  action initNewSession = pinit("newSession")
  action step = pstep
}











module wayALoss {
  import waFault.*

  pure val LSESS = Set("s1", "s2")
  pure val LMIN = 12
  pure val TEN = 120
  pure val LKEYS = Set("publish", "mloss", "lloss", "bloss", "crash")



  pure val LPROFILES = Set("mboxLoss", "lossTwice", "caughtUp", "logLoss", "lateTakeover")
  pure val LHUB = Set("mboxLoss", "caughtUp")



  type LEnt = { uid: int, t: int }


  type LLog = { first: int, last: int, ents: int -> LEnt, epoch: int }


  type LCopy = { at: int, sess: str, uid: int, lseq: int, lval: int, prev: int, st: int }
  type LMbox = { last: int, copies: Set[LCopy] }

  type LKey = { num: int, mseq: int, mval: int, t: int }
  type LMark = { on: bool, from: int }


  type LBucket = {
    rev: int, mloss: int, lloss: int, pos: int, puid: int, pt: int, m: int, keys: str -> LKey, marks: str -> LMark,
  }

  type LCur = { seq: int, uid: int, t: int, todo: Set[str] }



  type LOwner = {
    rev: int, live: int, keys: str -> LKey, marks: str -> LMark, mloss: int, lloss: int, puid: int, pt: int,
    cur: LCur, sign: str, signSess: str, since: int, checked: bool, epoch0: int, rread: int -> int,
  }
  type LEnv = { profile: str, budget: str -> int, now: int, uid: int, vals: int }



  type LGhost = {
    due: int -> Set[str], passed: Set[int], lost: Set[(str, int)], lossAt: int, high: (str, int) -> int,
    lowered: bool,
  }

  var le: LEnv
  var llog: LLog
  var lmb: LMbox
  var lb: LBucket
  var lo: LOwner

  var lsnap: LBucket
  var lg: LGhost

  pure val LZERO: LKey = { num: 0, mseq: 0, mval: 0, t: 0 }
  pure val LOFF: LMark = { on: false, from: 0 }
  pure val NOCUR: LCur = { seq: 0, uid: 0, t: 0, todo: Set() }
  pure val LNONE: LCopy = { at: 0, sess: "", uid: 0, lseq: 0, lval: 0, prev: 0, st: 0 }
  pure def lmax(xs: Set[int]): int = xs.fold(0, (a, b) => if (b > a) b else a)
  pure def lmin2(a: int, b: int): int = if (a < b) a else b
  pure def keyOf(c: LCopy): LKey = { num: c.at, mseq: c.lseq, mval: c.lval, t: c.st }
  pure def highOf(g: LGhost, s: str, v: int): int = if (g.high.keys().contains((s, v))) g.high.get((s, v)) else 0

  pure def written(g: LGhost, ks: str -> LKey, v: int): LGhost = {
    ...g,
    lowered: g.lowered or LSESS.exists(s => ks.get(s).num < highOf(g, s, v)),
    high: LSESS.fold(g.high, (h, s) => h.put((s, v), if (ks.get(s).num > highOf(g, s, v)) ks.get(s).num else highOf(g, s, v))),
  }
  pure def lbudgets(p: str): str -> int =
    val m =
      if (p == "mboxLoss") Map("publish" -> 3, "mloss" -> 1)
      else if (p == "lossTwice") Map("publish" -> 3, "mloss" -> 2, "bloss" -> 1)
      else if (p == "caughtUp") Map("publish" -> 2, "mloss" -> 1)
      else if (p == "logLoss") Map("publish" -> 5, "lloss" -> 1)
      else if (p == "lateTakeover") Map("publish" -> 4, "lloss" -> 1, "crash" -> 1)
      else Map()
    LKEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)

  def lallowed(k: str): bool = le.budget.get(k) > 0
  def lspend(k: str): LEnv = { ...le, budget: le.budget.set(k, le.budget.get(k) - 1) }
  def lcopiesOf(s: str): Set[LCopy] = lmb.copies.filter(c => c.sess == s)
  def lcopyAt(a: int): LCopy = lmb.copies.filter(c => c.at == a).fold(LNONE, (x, c) => c)
  def llast(s: str): int = lmax(lcopiesOf(s).map(c => c.at))
  def inLog(u: int): bool = llog.first.to(llog.last).exists(q => llog.ents.get(q).uid == u)
  def seqOf(u: int): int = llog.first.to(llog.last).fold(0, (a, q) => if (llog.ents.get(q).uid == u) q else a)
  def uidAt(q: int): int = if (q >= llog.first and q <= llog.last) llog.ents.get(q).uid else 0
  def tAt(q: int): int = if (q >= llog.first and q <= llog.last) llog.ents.get(q).t else 0
  def lastBefore(t: int): int = llog.first.to(llog.last).filter(q => llog.ents.get(q).t < t).fold(llog.first - 1, (a, q) => if (q > a) q else a)


  def copiedL(k: LKey, q: int): bool = (FAULT == "no-log-loss-value" or k.mval == lo.lloss) and q <= k.mseq
  def lpassedUpTo(p: int): Set[int] = llog.first.to(p).filter(q => q <= llog.last).map(q => llog.ents.get(q).uid)







  type LApp = { stores: bool, sign: bool, wait: bool, copy: LCopy }
  def appendL(s: str, q: int, u: int): LApp =
    val k = lo.keys.get(s)
    val nl = llast(s)
    val own = lcopyAt(k.num)
    val foreign = k.num > 0 and own != LNONE and (own.sess != s or own.lseq != k.mseq or own.lval != k.mval)
    val notThere = k.num > lmb.last
    val damage = nl < k.num and (FAULT == "damage-rule" or (FAULT == "minute-only" and foreign))
    val stores = nl == k.num or damage
    {
      stores: stores,
      sign: not(stores) and (foreign or (notThere and lo.since >= 0 and le.now >= lo.since + LMIN)),
      wait: not(stores) and notThere and not(foreign),
      copy: { at: lmb.last + 1, sess: s, uid: u, lseq: q, lval: lo.lloss, prev: k.num, st: le.now },
    }

  action linit(p: str): bool =
    val caught = p == "caughtUp"
    val k2 = { num: 2, mseq: 2, mval: 0, t: 0 }
    val keys0 = if (caught) Map("s1" -> LZERO, "s2" -> k2) else LSESS.mapBy(s => LZERO)
    val marks0 = if (caught) Map("s1" -> { on: true, from: 1 }, "s2" -> LOFF) else LSESS.mapBy(s => LOFF)
    val b0 = {
      rev: 1, mloss: 0, lloss: 0, pos: if (caught) 2 else 0, puid: if (caught) 2 else 0, pt: 0,
      m: if (caught) 2 else 0, keys: keys0, marks: marks0,
    }
    all {

      le' = { profile: p, budget: lbudgets(p), now: if (caught) 180 * LMIN else 0, uid: if (caught) 2 else 0, vals: 0 },
      llog' = {
        first: 1, last: if (caught) 2 else 0, ents: if (caught) Map(1 -> { uid: 1, t: 0 }, 2 -> { uid: 2, t: 0 }) else Map(),
        epoch: 0,
      },
      lmb' =
        if (caught) { last: 2, copies: Set({ at: 1, sess: "s2", uid: 1, lseq: 1, lval: 0, prev: 0, st: 0 },
                                           { at: 2, sess: "s2", uid: 2, lseq: 2, lval: 0, prev: 1, st: 0 }) }
        else { last: 0, copies: Set() },
      lb' = b0, lsnap' = b0,
      lo' = {
        rev: 1, live: b0.pos + 1, keys: keys0, marks: marks0, mloss: 0, lloss: 0, puid: b0.puid, pt: 0, cur: NOCUR,
        sign: "", signSess: "", since: -1, checked: false, epoch0: 0, rread: Map(),
      },
      lg' = {
        due: if (caught) Map(1 -> LSESS, 2 -> LSESS) else Map(), passed: if (caught) Set(1, 2) else Set(), lost: Set(),
        lossAt: 0, high: Map(), lowered: false,
      },
    }

  action lpublish: bool =
    val u = le.uid + 1
    val q = llog.last + 1
    all {
      lallowed("publish"),
      llog' = { ...llog, last: q, ents: llog.ents.put(q, { uid: u, t: le.now }) },
      lg' = { ...lg, due: lg.due.put(u, LSESS) },
      le' = { ...lspend("publish"), uid: u },
      lmb' = lmb, lb' = lb, lo' = lo, lsnap' = lsnap,
    }
  action ltick(d: int): bool = all {
    le' = { ...le, now: le.now + d },
    llog' = llog, lmb' = lmb, lb' = lb, lo' = lo, lsnap' = lsnap, lg' = lg,
  }

  action lmboxLoss(k: int): bool = all {
    lallowed("mloss"), k >= 0, k < lmb.last,
    lmb' = { last: k, copies: lmb.copies.filter(c => c.at <= k) },
    lg' = { ...lg, lost: lg.lost.union(lmb.copies.filter(c => c.at > k).map(c => (c.sess, c.uid))), lossAt: k },
    le' = lspend("mloss"), llog' = llog, lb' = lb, lo' = lo, lsnap' = lsnap,
  }

  action llogLoss(k: int): bool = all {
    lallowed("lloss"), k >= llog.first - 1, k < llog.last,
    llog' = { ...llog, last: k, ents: llog.ents.keys().filter(q => q <= k).mapBy(q => llog.ents.get(q)), epoch: llog.epoch + 1 },
    le' = lspend("lloss"), lmb' = lmb, lb' = lb, lo' = lo, lsnap' = lsnap, lg' = lg,
  }




  def restartedFrom(b: LBucket): LOwner =
    val above = lmb.copies.filter(c => c.at > b.m)
    val ks = LSESS.mapBy(s =>
      val cs = above.filter(c => c.sess == s)
      if (cs == Set()) b.keys.get(s) else keyOf(lcopyAt(lmax(cs.map(c => c.at)))))
    val named = above.filter(c => c.lval == b.lloss)
    val h = lmax(named.map(c => c.lseq))
    val hc = named.filter(c => c.lseq == h).fold(LNONE, (x, c) => c)
    val sign = FAULT != "no-takeover-log-check" and h >= llog.first and (h > llog.last or llog.ents.get(h).uid != hc.uid)
    {
      rev: b.rev + 1, live: b.pos + 1, keys: ks, marks: b.marks, mloss: b.mloss, lloss: b.lloss, puid: b.puid, pt: b.pt,
      cur: NOCUR, sign: if (sign) "log" else "", signSess: "", since: -1, checked: false, epoch0: llog.epoch, rread: Map(),
    }
  action lcrash: bool = all {
    lallowed("crash"),
    lo' = restartedFrom(lb), lb' = { ...lb, rev: lb.rev + 1 },
    le' = lspend("crash"), llog' = llog, lmb' = lmb, lsnap' = lsnap, lg' = lg,
  }



  action lbktLoss: bool = all {
    lallowed("bloss"), lsnap != lb,
    lb' = { ...lsnap, rev: lb.rev + 1 }, lo' = restartedFrom({ ...lsnap, rev: lb.rev }),
    le' = lspend("bloss"), llog' = llog, lmb' = lmb, lsnap' = lsnap, lg' = lg,
  }



  action lread: bool =
    val e = llog.ents.get(lo.live)
    val todo = LSESS.filter(s => not(lo.marks.get(s).on))
    all {
      lo.sign == "", lo.cur.todo == Set(), lo.live >= llog.first, lo.live <= llog.last,
      FAULT != "log-check-at-start" or lo.checked,
      lo' =
        if (todo == Set()) { ...lo, live: lo.live + 1, puid: e.uid, pt: e.t, rread: lo.rread.put(lo.live, e.uid) }
        else { ...lo, cur: { seq: lo.live, uid: e.uid, t: e.t, todo: todo }, rread: lo.rread.put(lo.live, e.uid) },
      le' = le, llog' = llog, lmb' = lmb, lb' = lb, lsnap' = lsnap, lg' = lg,
    }


  action lappend(s: str): bool =
    val cu = lo.cur
    val nl = llast(s)
    val upper = nl > lo.keys.get(s).num
    val skip = not(upper) and copiedL(lo.keys.get(s), cu.seq)
    val a = appendL(s, cu.seq, cu.uid)
    val done = cu.todo.exclude(Set(s))
    val fin = done == Set()
    val moved = {
      ...lo, since: -1, cur: if (fin) NOCUR else { ...cu, todo: done },
      live: if (fin) cu.seq + 1 else lo.live, puid: if (fin) cu.uid else lo.puid, pt: if (fin) cu.t else lo.pt,
    }
    all {
      lo.sign == "", cu.todo.contains(s),
      upper or skip or a.stores or a.sign or (a.wait and lo.since < 0),
      if (upper) all { lmb' = lmb, lo' = { ...lo, keys: lo.keys.set(s, keyOf(lcopyAt(nl))) } }
      else if (skip) all { lmb' = lmb, lo' = moved }
      else if (a.stores) all {
        lmb' = { last: lmb.last + 1, copies: lmb.copies.union(Set(a.copy)) }, lo' = { ...moved, keys: lo.keys.set(s, keyOf(a.copy)) },
      }
      else if (a.sign) all { lmb' = lmb, lo' = { ...lo, sign: "mbox", signSess: s } }
      else all { lmb' = lmb, lo' = { ...lo, since: le.now } },
      le' = le, llog' = llog, lb' = lb, lsnap' = lsnap, lg' = lg,
    }

  action lrb(s: str): bool =
    val mk = lo.marks.get(s)
    val q = mk.from
    val nl = llast(s)
    val upper = nl > lo.keys.get(s).num
    val skip = not(upper) and copiedL(lo.keys.get(s), q)
    val a = appendL(s, q, uidAt(q))
    val advanced = { ...lo, since: -1, marks: lo.marks.set(s, { on: true, from: q + 1 }) }
    all {
      lo.sign == "", mk.on,
      if (q >= lo.live) all { lo.cur.todo == Set(), lmb' = lmb, lo' = { ...lo, marks: lo.marks.set(s, LOFF) } }
      else all {
        q >= llog.first, q <= llog.last,
        upper or skip or a.stores or a.sign or (a.wait and lo.since < 0),
        if (upper) all { lmb' = lmb, lo' = { ...lo, keys: lo.keys.set(s, keyOf(lcopyAt(nl))) } }
        else if (skip) all { lmb' = lmb, lo' = advanced }
        else if (a.stores) all {
          lmb' = { last: lmb.last + 1, copies: lmb.copies.union(Set(a.copy)) }, lo' = { ...advanced, keys: lo.keys.set(s, keyOf(a.copy)) },
        }
        else if (a.sign) all { lmb' = lmb, lo' = { ...lo, sign: "mbox", signSess: s } }
        else all { lmb' = lmb, lo' = { ...lo, since: le.now } },
      },
      le' = le, llog' = llog, lb' = lb, lsnap' = lsnap, lg' = lg,
    }





  action lbatch: bool =
    val p = lb.pos



    val moved = FAULT == "leader-since-check" and llog.epoch != lo.epoch0
    val roundLost = moved and lo.rread.keys().exists(q => q > llog.last or llog.ents.get(q).uid != lo.rread.get(q))
    val sign = roundLost or
      (FAULT != "log-check-at-start" and p >= llog.first and (p > llog.last or llog.ents.get(p).uid != lb.puid))
    val np = lo.live - 1
    all {
      lo.sign == "", lo.cur.todo == Set(), lo.rev == lb.rev,
      sign or np != lb.pos or lo.keys != lb.keys or lo.marks != lb.marks,
      if (sign) all { lb' = lb, lo' = { ...lo, sign: "log" }, lg' = lg }
      else all {
        lb' = { ...lb, pos: np, puid: lo.puid, pt: lo.pt, m: lmb.last, keys: lo.keys, marks: lo.marks },
        lo' = { ...lo, checked: false, epoch0: llog.epoch, rread: Map() },
        lg' = { ...written(lg, lo.keys, lb.mloss), passed: lg.passed.union(lpassedUpTo(np)) },
      },
      le' = le, llog' = llog, lmb' = lmb, lsnap' = lsnap,
    }
  action lstartRound: bool =
    val p = lb.pos
    val sign = p >= llog.first and (p > llog.last or llog.ents.get(p).uid != lb.puid)
    all {
      FAULT == "log-check-at-start", lo.sign == "", not(lo.checked),
      lo' = if (sign) { ...lo, sign: "log" } else { ...lo, checked: true },
      le' = le, llog' = llog, lmb' = lmb, lb' = lb, lsnap' = lsnap, lg' = lg,
    }








  action declareMbox: bool =
    val nv = if (FAULT == "loss-count") lb.mloss + 1 else le.vals + 1
    val counted = LSESS.mapBy(s => if (lo.keys.get(s).num >= lb.keys.get(s).num) lo.keys.get(s) else lb.keys.get(s))
    val surv = LSESS.mapBy(s => lcopyAt(llast(s)))
    val harmed = LSESS.filter(s => llast(s) != counted.get(s).num)
    val from = LSESS.mapBy(s => if (surv.get(s) == LNONE or surv.get(s).lval != lo.lloss) llog.first else surv.get(s).lseq + 1)
    val byTime = FAULT == "slice-back-by-time"
    val back = lastBefore(counted.get(lo.signSess).t - TEN)
    val ks = LSESS.mapBy(s => if (byTime or harmed.contains(s)) keyOf(surv.get(s)) else counted.get(s))
    val ms = LSESS.mapBy(s =>
      if (byTime or not(harmed.contains(s))) lo.marks.get(s)
      else if (lo.marks.get(s).on and lo.marks.get(s).from < from.get(s)) lo.marks.get(s)
      else { on: true, from: from.get(s) })
    val live2 = if (byTime) lmin2(lo.live, back + 1) else lo.live
    all {
      lb.mloss == lo.mloss,
      lb' =
        if (byTime) { ...lb, mloss: nv, keys: ks, marks: ms, pos: live2 - 1, puid: uidAt(live2 - 1), pt: tAt(live2 - 1) }
        else { ...lb, mloss: nv, keys: ks, marks: ms },
      lsnap' = lb,
      lo' = {
        ...lo, keys: ks, marks: ms, mloss: nv, live: live2, cur: NOCUR, sign: "", signSess: "", since: -1,
        puid: if (byTime) uidAt(live2 - 1) else lo.puid, pt: if (byTime) tAt(live2 - 1) else lo.pt,
      },
      le' = { ...le, vals: le.vals + 1 },
      lg' = written(lg, ks, nv),
      llog' = llog, lmb' = lmb,
    }



  action declareLog: bool =
    val nv = le.vals + 1
    val back = lastBefore(lb.pt - TEN)
    val ms = LSESS.mapBy(s => if (lo.marks.get(s).on and lo.marks.get(s).from > back + 1) { on: true, from: back + 1 } else lo.marks.get(s))
    all {
      lb' = { ...lb, lloss: nv, pos: back, puid: uidAt(back), pt: tAt(back), marks: ms },
      lo' = {
        ...lo, lloss: nv, live: back + 1, marks: ms, puid: uidAt(back), pt: tAt(back), cur: NOCUR, sign: "", since: -1,
        checked: true, epoch0: llog.epoch, rread: Map(),
      },
      le' = { ...le, vals: le.vals + 1 },
      lsnap' = lsnap, lg' = lg, llog' = llog, lmb' = lmb,
    }
  action ldeclare: bool = all { lo.sign != "", lo.rev == lb.rev, if (lo.sign == "mbox") declareMbox else declareLog }

  action lstep: bool = any {
    lpublish,
    nondet d = Set(1, LMIN, TEN).oneOf() ltick(d),
    nondet k = 0.to(lmb.last).oneOf() lmboxLoss(k),
    nondet k = (llog.first - 1).to(llog.last).oneOf() llogLoss(k),
    lbktLoss, lcrash, lread, lbatch, lstartRound, ldeclare,
    nondet s = LSESS.oneOf() any { lappend(s), lrb(s) },
  }

  def owedByMark(s: str, u: int): bool = lb.marks.get(s).on and seqOf(u) >= lb.marks.get(s).from
  def exemptL(s: str, u: int): bool = lg.lost.contains((s, u)) and not(lcopiesOf(s).exists(c => c.at > lg.lossAt))





  val AtLeastOnceL: bool = lg.passed.forall(u => not(inLog(u)) or seqOf(u) > lb.pos or lg.due.get(u).forall(s =>
    lcopiesOf(s).exists(c => c.uid == u) or owedByMark(s, u) or exemptL(s, u)))

  val NumberNeverLowered: bool = not(lg.lowered)

  val ChainIntactL: bool = LSESS.forall(s =>
    val cs = lcopiesOf(s)
    cs.forall(b =>
      val before = cs.filter(a => a.at < b.at)
      before == Set() or b.prev == lmax(before.map(x => x.at))))

  val mboxLossDeclaredSeen: bool = lb.mloss != 0
  val logLossDeclaredSeen: bool = lb.lloss != 0
}

module wayALossSim {
  import wayALoss.*
  action init = nondet p = LHUB.oneOf() linit(p)
  action initMboxLoss = linit("mboxLoss")
  action initLossTwice = linit("lossTwice")
  action initCaughtUp = linit("caughtUp")
  action initLogLoss = linit("logLoss")
  action initLateTakeover = linit("lateTakeover")
  action step = lstep
}


module wayALossRuns {
  import wayALoss.*

  val lAllHold: bool = AtLeastOnceL and NumberNeverLowered and ChainIntactL
  action round = lread.then(lappend("s1")).then(lappend("s2"))



  action t8 =
    linit("mboxLoss")
      .then(lpublish).then(round).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))
      .then(lmboxLoss(2)).then(lappend("s2")).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))

  run mboxLossCaseTest =
    t8.then(ldeclare).then(lrb("s1")).then(lrb("s1")).then(round).then(lbatch)
      .expect(lAllHold and mboxLossDeclaredSeen)


  run damageRuleTest = t8.then(lappend("s2")).then(lbatch).expect(not(AtLeastOnceL) and not(ChainIntactL))
  run minuteOnlyTest = t8.then(lappend("s2")).then(lbatch).expect(not(AtLeastOnceL) and not(ChainIntactL))




  action t8c =
    linit("lossTwice")
      .then(lpublish).then(round).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))
      .then(lmboxLoss(2)).then(lappend("s2")).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))
      .then(ldeclare).then(lrb("s1")).then(lrb("s1")).then(round).then(lbatch)
      .then(lmboxLoss(3)).then(lbktLoss)
      .then(lread).then(lappend("s1"))
      .then(ldeclare)

  run lossTwiceCaseTest = t8c.then(lrb("s1")).then(lrb("s1")).then(round).then(lbatch).expect(lAllHold)

  run lossCountTest = t8c.expect(not(NumberNeverLowered))



  action t8d =
    linit("caughtUp")
      .then(lrb("s1")).then(lrb("s1")).then(lrb("s1")).then(lbatch)
      .then(ltick(LMIN)).then(lpublish).then(round).then(lbatch)
      .then(ltick(LMIN)).then(lmboxLoss(2))
      .then(lpublish).then(lread).then(lappend("s2")).then(ltick(LMIN)).then(lappend("s2"))
      .then(ldeclare)
  run caughtUpCaseTest =
    t8d.then(lrb("s1")).then(lrb("s1")).then(lrb("s1")).then(lrb("s1")).then(lrb("s2")).then(lrb("s2"))
      .then(round).then(lbatch)
      .expect(lAllHold)

  run sliceBackByTimeTest = t8d.then(round).then(round).then(lbatch).expect(not(AtLeastOnceL))




  action t8b =
    linit("logLoss")
      .then(lpublish).then(round).then(lpublish).then(round).then(lbatch)
      .then(llogLoss(1)).then(lpublish).then(lpublish)
      .then(round).then(lbatch).then(ldeclare)
      .then(round).then(round).then(round).then(lbatch)
  run logLossCaseTest = t8b.expect(lAllHold and logLossDeclaredSeen)

  run noLogLossValueTest = t8b.expect(not(AtLeastOnceL))



  run checkAtStartTest =
    linit("logLoss")
      .then(lstartRound).then(lpublish).then(round).then(lpublish).then(round).then(lbatch)
      .then(lstartRound).then(llogLoss(1)).then(lpublish).then(lpublish)
      .then(round).then(lbatch)
      .expect(not(AtLeastOnceL))




  action t8e =
    linit("lateTakeover")
      .then(lpublish).then(lpublish).then(round).then(round)
      .then(llogLoss(1)).then(lpublish).then(lpublish)
      .then(lcrash)
  run lateTakeoverCaseTest = t8e.then(ldeclare).then(round).then(round).then(round).then(lbatch).expect(lAllHold)

  run noTakeoverLogCheckTest = t8e.then(round).then(round).then(round).then(lbatch).expect(not(AtLeastOnceL))




  action lossInsideRound =
    linit("logLoss")
      .then(lpublish).then(lpublish).then(lpublish)
      .then(round).then(lbatch).then(round).then(round)
      .then(llogLoss(2)).then(lpublish).then(lpublish)
      .then(round)
  run lossInsideRoundFinding = lossInsideRound.then(lbatch).expect(not(AtLeastOnceL))


  run lossInsideRoundRepairTest =
    lossInsideRound.then(lbatch).then(ldeclare).then(round).then(round).then(round).then(round).then(lbatch)
      .expect(lAllHold and logLossDeclaredSeen)
}















module wayAWritten {
  import waFault.*



  pure val LIFE = 600
  pure val CLOCK = 60
  pure val CLOSING = 25
  pure val STALL = 240
  pure val HANG = 155
  pure val HOLD = STALL + HANG
  pure val HOLDLONG = 480
  pure val STALE = 20
  pure val LISTSTILL = 480

  pure val UNKNOWN = 60



  pure val LAST = LISTSTILL + STALE + LIFE + CLOCK + CLOSING - 1


  pure val WAIT =
    if (FAULT == "wait-short") LAST else if (FAULT == "wait-two-short") LAST + HOLD
    else if (FAULT == "old-count") 1200 else 1800

  pure val MAXLEAD = 60

  pure val JUDGES = Set("r1", "r2", "q")
  pure val HUBS = Set("h1", "h2")
  pure val NOREAD = "none"


  pure val WKEYS = Set("close", "publish", "connect", "lead", "restore", "still", "short")










  pure val NOTE = if (FAULT == "late-note") 60 else 10
  pure val SHORT = NOTE + 2
  pure val LIST = "list"
  pure val SERVERS = Set(LIST).union(HUBS)





  type WJudge = { on: bool, hub: str, end: int, grace: int, lk: str, rat: int, clock: int, still: bool, rcv: int }

  type WHub = { still: bool, from: int, max: int, seen: bool }


  type WMsg = { t: int, priv: bool, due: int }



  type WEnv = {
    profile: str, budget: str -> int, now: int, closed: bool, closedAt: int, keyAt: int, lead: int,
    restored: bool, keyMissing: bool, confirmed: bool, confirmedAt: int, shown: bool,


    staleUntil: int, listStill: bool, listFrom: int, listMax: int, listSeen: bool,


    rule: bool, hangs: int, silent: Set[str], restartAt: int,
  }
  var wenv: WEnv
  var judges: str -> WJudge
  var hubs: str -> WHub
  var msgs: int -> WMsg
  var nmsg: int

  var oldJudged: Set[(str, int)]
  var leaks: Set[(str, int)]






  pure val HANGPROFILES = Set("twoHangs", "threeHangs", "threeHangs480", "hangsShort", "hangsShort20")
  pure def wbudgets(p: str): str -> int =
    WKEYS.mapBy(k =>
      if (k == "restore") (if (p == "restore") 1 else 0)
      else if (k == "still")
        (if (p == "twoStill" or p == "twoHangs" or p == "hangsShort" or p == "hangsShort20") 2
         else if (p == "threeHangs" or p == "threeHangs480") 3 else if (p == "near") 0 else 1)
      else if (k == "short") (if (p == "hangsShort" or p == "hangsShort20") 2 else 0)
      else if (k == "close") (if (p == "near" or p == "nearTwo") 0 else 1)
      else if (k == "lead") (if (FAULT == "old-count" and p != "near" and p != "nearTwo") 1 else 0)
      else if (HANGPROFILES.contains(p)) 1
      else 6)
  def wallowed(k: str): bool = wenv.budget.get(k) > 0
  def wspend(k: str): WEnv = { ...wenv, budget: wenv.budget.set(k, wenv.budget.get(k) - 1) }
  def storeNow: int = wenv.now + wenv.lead

  def countFrom: int =
    val start = if (wenv.restored and wenv.confirmedAt > wenv.closedAt) wenv.confirmedAt else wenv.closedAt
    if (wenv.restartAt > start) wenv.restartAt else start



  def shownNow: bool = wenv.shown or (wenv.closed and (not(wenv.restored) or wenv.confirmed) and
    (if (FAULT == "old-count") storeNow - wenv.keyAt >= WAIT else wenv.now - countFrom >= WAIT))

  def dueNow: int =
    if (wenv.closed and not(wenv.restored and not(wenv.confirmed)))
      (if (FAULT == "old-count") wenv.keyAt + WAIT - wenv.lead else countFrom + WAIT)
    else NOEDGE
  def hubHold: int = if (wenv.profile == "threeHangs480") HOLDLONG else HOLD

  def unseenLimit: int = if (wenv.profile == "hangsShort20") 20 else SHORT
  def hanging(s: str): bool = if (s == LIST) wenv.listStill else hubs.get(s).still
  def hangFrom(s: str): int = if (s == LIST) wenv.listFrom else hubs.get(s).from
  def seen(s: str): bool = if (s == LIST) wenv.listSeen else hubs.get(s).seen





  def outcomes: Set[str] =
    if (wenv.restored and not(wenv.confirmed))
      (if (FAULT == "no-synced") (if (wenv.keyMissing) Set("public") else Set("private")) else Set(NOREAD))
    else if (not(wenv.closed)) Set("public")
    else if (wenv.now <= wenv.staleUntil or FAULT == "direct-get") Set("public", "private")
    else Set("private")
  def connAlive(j: str): bool =
    val me = judges.get(j)
    me.on and not(hubs.get(me.hub).still) and (wenv.now < me.end or wenv.now <= me.grace)


  def aliveWhenStopped(j: str, h: str): bool =
    val me = judges.get(j)
    me.on and me.hub == h and (hubs.get(h).from < me.end or hubs.get(h).from <= me.grace)


  def canPass(j: str): bool = connAlive(j) or (hubs.get(judges.get(j).hub).still and aliveWhenStopped(j, judges.get(j).hub))

  def readingValid(j: str): bool =
    val me = judges.get(j)
    me.lk != NOREAD and (FAULT == "never-ages" or me.clock - me.rat < UNKNOWN)
  action wkeepJudges: bool = all { judges' = judges, hubs' = hubs, msgs' = msgs, nmsg' = nmsg }
  action wkeepGhost: bool = all { oldJudged' = oldJudged, leaks' = leaks }

  pure def wenv0(p: str, r: bool): WEnv = {
    profile: p, budget: wbudgets(p), now: 0, closed: false, closedAt: 0, keyAt: 0, lead: 0,
    restored: false, keyMissing: false, confirmed: false, confirmedAt: 0, shown: false,
    staleUntil: -1, listStill: false, listFrom: 0, listMax: LISTSTILL, listSeen: false,
    rule: r, hangs: 0, silent: Set(), restartAt: -1,
  }

  action winitRule(p: str, r: bool): bool = all {
    wenv' = if (p == "near" or p == "nearTwo")
        { ...wenv0(p, r), closed: true, staleUntil: STALE, listStill: true }
      else wenv0(p, r),
    judges' = JUDGES.mapBy(j => { on: false, hub: "h1", end: 0, grace: -1, lk: NOREAD, rat: 0, clock: 0, still: false, rcv: -1 }),
    hubs' = HUBS.mapBy(h => { still: false, from: 0, max: HOLD, seen: false }),
    msgs' = Map(), nmsg' = 0, oldJudged' = Set(), leaks' = Set(),
  }
  action winitWith(p: str): bool = winitRule(p, false)




  action wtickBy(d: int, held: bool): bool = all {
    d > 0, HUBS.forall(h => not(hubs.get(h).still) or wenv.now + d <= hubs.get(h).from + hubs.get(h).max),
    not(wenv.listStill) or wenv.now + d <= wenv.listFrom + wenv.listMax,
    not(wenv.rule) or SERVERS.forall(s => not(hanging(s)) or seen(s) or wenv.now + d <= hangFrom(s) + unseenLimit),
    wenv' = { ...wenv, now: wenv.now + d },
    judges' = if (held) judges else JUDGES.mapBy(j => val me = judges.get(j) if (me.still) me else { ...me, clock: me.clock + d }),
    hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  action wtick(d: int): bool = wtickBy(d, false)


  action wclose: bool =
    val on = if (FAULT == "ongoing-not-counted") Set() else SERVERS.filter(s => hanging(s) and seen(s))
    all {
      wallowed("close"),
      wenv' = { ...wspend("close"), closed: true, closedAt: wenv.now, keyAt: storeNow, staleUntil: wenv.now + STALE,
        hangs: on.size(), silent: if (FAULT == "servers-not-hangs") on else Set() },
      wkeepJudges, wkeepGhost,
    }


  action listStillFor(k: str): bool = all {
    wallowed(k), not(wenv.listStill),
    not(wenv.closed) or wenv.now <= wenv.staleUntil,
    wenv' = { ...wspend(k), listStill: true, listFrom: wenv.now, listMax: if (k == "short") unseenLimit else LISTSTILL,
      listSeen: false },
    wkeepJudges, wkeepGhost,
  }
  action listStill: bool = listStillFor("still")

  action listWake: bool = all {
    wenv.listStill,
    wenv' = { ...wenv, listStill: false, listFrom: 0, listMax: LISTSTILL, listSeen: false,
      staleUntil: if (wenv.closed and wenv.now + STALE > wenv.staleUntil) wenv.now + STALE else wenv.staleUntil },
    wkeepJudges, wkeepGhost,
  }
  action wpublish: bool = all {
    wallowed("publish"),
    msgs' = msgs.put(nmsg, { t: wenv.now, priv: shownNow, due: dueNow }), nmsg' = nmsg + 1,
    wenv' = wspend("publish"), judges' = judges, hubs' = hubs, wkeepGhost,
  }

  action leaderChange(l: int): bool = all { wallowed("lead"), wenv' = { ...wspend("lead"), lead: l }, wkeepJudges, wkeepGhost }



  action wrestore(missing: bool): bool = all {
    wallowed("restore"), wenv.closed,
    wenv' = { ...wspend("restore"), restored: true, keyMissing: missing, confirmed: false, shown: shownNow },
    wkeepJudges, wkeepGhost,
  }
  action wconfirm: bool = all {
    wenv.restored, not(wenv.confirmed),
    wenv' = { ...wenv, confirmed: true, confirmedAt: wenv.now, keyAt: if (wenv.keyMissing) storeNow else wenv.keyAt },
    wkeepJudges, wkeepGhost,
  }




  action connect(j: str, h: str, step: int): bool =
    val me = judges.get(j)
    all {
      wallowed("connect"), not(me.still), not(hubs.get(h).still),
      judges' = judges.set(j, {
        ...me, on: true, hub: h, end: wenv.now + LIFE + step + CLOSING, grace: -1,
        lk: if (FAULT == "list-carried") me.lk else NOREAD,
      }),
      wenv' = wspend("connect"), hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }

  action readListAs(j: str, v: str): bool =
    val me = judges.get(j)
    all {
      not(me.still), connAlive(j), outcomes.contains(v),
      judges' = judges.set(j, { ...me, lk: v, rat: me.clock }),
      wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }
  action readList(j: str): bool = nondet v = outcomes.oneOf() readListAs(j, v)

  action connectRead(j: str, h: str, step: int, v: str): bool =
    val me = judges.get(j)
    all {
      wallowed("connect"), not(me.still), not(hubs.get(h).still), outcomes.contains(v),
      judges' = judges.set(j, { ...me, on: true, hub: h, end: wenv.now + LIFE + step + CLOSING, grace: -1, lk: v, rat: me.clock }),
      wenv' = wspend("connect"), hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }

  action deliver(j: str): bool = all {
    connAlive(j),
    judges' = judges.set(j, { ...judges.get(j), rcv: wenv.now }),
    wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }



  action judgeMsg(j: str, u: int): bool =
    val me = judges.get(j)
    val m = msgs.get(u)
    all {
      not(me.still), m.t <= me.rcv, readingValid(j), canPass(j),
      oldJudged' = if (me.lk == "public") oldJudged.union(Set((j, u))) else oldJudged,
      leaks' = if (me.lk == "public" and m.priv) leaks.union(Set((j, u))) else leaks,
      wenv' = wenv, wkeepJudges,
    }

  action publishJudged(j: str): bool =
    val me = judges.get(j)
    all {
      wallowed("publish"), not(me.still), connAlive(j), readingValid(j),
      msgs' = msgs.put(nmsg, { t: wenv.now, priv: shownNow, due: dueNow }), nmsg' = nmsg + 1,
      judges' = judges.set(j, { ...me, rcv: wenv.now }),
      oldJudged' = if (me.lk == "public") oldJudged.union(Set((j, nmsg))) else oldJudged,
      leaks' = if (me.lk == "public" and shownNow) leaks.union(Set((j, nmsg))) else leaks,
      wenv' = wspend("publish"), hubs' = hubs,
    }


  action standStill(j: str): bool = all {
    not(judges.get(j).still),
    judges' = judges.set(j, { ...judges.get(j), still: true }),
    wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  action comeBack(j: str): bool = all {
    judges.get(j).still,
    judges' = judges.set(j, { ...judges.get(j), still: false }),
    wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }


  action hubStillFor(h: str, k: str): bool = all {
    wallowed(k), not(hubs.get(h).still),
    hubs' = hubs.set(h, { still: true, from: wenv.now, max: if (k == "short") unseenLimit else hubHold, seen: false }),
    wenv' = wspend(k), judges' = judges, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  action hubStill(h: str): bool = hubStillFor(h, "still")



  action hubResume(h: str): bool =
    val hb = hubs.get(h)
    all {
      hb.still,
      hubs' = hubs.set(h, { still: false, from: 0, max: HOLD, seen: false }),
      judges' = JUDGES.mapBy(j => val me = judges.get(j)
        if (aliveWhenStopped(j, h)) { ...me, rcv: wenv.now, grace: wenv.now } else me),
      wenv' = wenv, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }


  action notice(s: str): bool =
    val counting = wenv.closed and not(shownNow)
    val sv = wenv.silent.union(Set(s))
    val again = counting and (if (FAULT == "servers-not-hangs") sv == SERVERS else wenv.hangs + 1 >= 3)
    val first = if (FAULT == "ongoing-not-counted") Set() else SERVERS.filter(x => hanging(x) and (seen(x) or x == s))
    all {
      wenv.rule, hanging(s), not(seen(s)), wenv.now >= hangFrom(s) + NOTE + 1,
      wenv' = { ...wenv, listSeen: wenv.listSeen or s == LIST,
        hangs: if (again) first.size() else if (counting) wenv.hangs + 1 else wenv.hangs,
        silent: if (FAULT != "servers-not-hangs") Set() else if (again) first else if (counting) sv else wenv.silent,
        restartAt: if (again) wenv.now else wenv.restartAt },
      hubs' = if (s == LIST) hubs else hubs.set(s, { ...hubs.get(s), seen: true }),
      judges' = judges, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }

  action wstep: bool = any {
    nondet d = Set(1, 10, STALE, UNKNOWN - 1, UNKNOWN, 2 * UNKNOWN, HOLD, LIFE).oneOf() wtick(d),
    wclose, wpublish, wconfirm, listWake,
    nondet k = Set("still", "short").oneOf() listStillFor(k),
    nondet s = SERVERS.oneOf() notice(s),
    nondet l = Set(MAXLEAD / 2, MAXLEAD).oneOf() leaderChange(l),
    nondet b = Set(false, true).oneOf() wrestore(b),
    nondet j = JUDGES.oneOf() any {
      nondet h = HUBS.oneOf() nondet st = Set(0, CLOCK).oneOf() connect(j, h, st),
      readList(j), deliver(j), standStill(j), comeBack(j),
      all { nmsg > 0, nondet u = 0.to(nmsg - 1).oneOf() judgeMsg(j, u) },
    },
    nondet h = HUBS.oneOf() any { nondet k = Set("still", "short").oneOf() hubStillFor(h, k), hubResume(h) },
  }




  def timerEdges(full: bool): Set[int] =
    val on = JUDGES.filter(j => judges.get(j).on)
    val unseen = if (wenv.rule) SERVERS.filter(s => hanging(s) and not(seen(s))) else Set()
    Set(
      if (wenv.listStill) wenv.listFrom + wenv.listMax else -1,
      wenv.staleUntil,
      if (dueNow == NOEDGE) -1 else dueNow,
    ).union(on.map(j => judges.get(j).end - 1))
      .union(if (full) Set(wenv.staleUntil + 1).union(on.map(j => judges.get(j).end))
        .union(JUDGES.filter(j => judges.get(j).lk != NOREAD and not(judges.get(j).still))
          .map(j => wenv.now + UNKNOWN - 1 - (judges.get(j).clock - judges.get(j).rat))) else Set())
      .union(HUBS.filter(h => hubs.get(h).still).map(h => hubs.get(h).from + hubs.get(h).max))
      .union(unseen.map(s => hangFrom(s) + NOTE + 1)).union(unseen.map(s => hangFrom(s) + unseenLimit))
      .map(t => t - wenv.now).filter(d => d > 0)
  def edges: Set[int] = timerEdges(true)

  def nextEdge(full: bool): Set[int] =
    val es = timerEdges(full)
    if (es == Set()) Set() else Set(es.fold(NOEDGE, (a, x) => if (x < a) x else a))

  action wstepEdges: bool = any {
    nondet d = Set(1).union(nextEdge(true)).oneOf() wtick(d),
    wpublish, listWake, listStill,
    nondet j = JUDGES.oneOf() any {
      nondet h = HUBS.oneOf() nondet st = Set(0, CLOCK).oneOf() connect(j, h, st),
      readList(j), deliver(j), standStill(j), comeBack(j),
      all { nmsg > 0, nondet u = 0.to(nmsg - 1).oneOf() judgeMsg(j, u) },
    },
    nondet h = HUBS.oneOf() any { hubStill(h), hubResume(h) },
  }










  def holdsR1(k: str): bool =
    val me = judges.get("r1")
    val longest = if (k == "short") unseenLimit else hubHold
    me.on and me.hub == "h1" and ((wenv.now < me.end and wenv.now + longest >= me.end) or wenv.now <= me.grace)
  action wstepHangsBy(times: Set[int]): bool = all {
    oldJudged == Set(),
    any {
      nondet d = times.oneOf() wtickBy(d, true),
      wclose, listWake, hubResume("h1"),
      nondet k = Set("still", "short").oneOf() any {
        all { not(judges.get("r1").on), listStillFor(k) },
        all { holdsR1(k), hubStillFor("h1", k) },
      },
      nondet s = Set(LIST, "h1").oneOf() notice(s),
      connectRead("r1", "h1", CLOCK, "public"),
      publishJudged("r1"),
      all { judges.get("r1").lk == "public", hubs.get("h1").still, aliveWhenStopped("r1", "h1"), wpublish },
      all { nmsg > 0, judgeMsg("r1", nmsg - 1) },
    },
  }

  action wstepHangs: bool = wstepHangsBy(Set(1).union(nextEdge(true)))


  action wstepHangsTlc: bool = wstepHangsBy(timerEdges(false))
  pure val NOEDGE = 1000000



  val WrittenSecrecy: bool = leaks == Set()

  def oldLatest: int = oldJudged.fold(-1, (a, p) =>
    val t = msgs.get(p._2).t - wenv.closedAt
    if (wenv.closed and t > a) t else a)
  val oldLateSeen: bool = oldLatest >= LIFE
  val restoreSeen: bool = wenv.confirmed and oldJudged != Set()


  val OldBeforeLast: bool = oldLatest < LAST
  val OldNotAfterLast: bool = oldLatest <= LAST
  val OldBeforeTwo: bool = oldLatest < LAST + HOLD
  val OldNotAfterTwo: bool = oldLatest <= LAST + HOLD
  val OldBefore1700: bool = oldLatest < 1700


  def oldSlack: int = oldJudged.fold(NOEDGE, (a, p) => val m = msgs.get(p._2) if (m.due - m.t < a) m.due - m.t else a)




  pure val TWOLAST = LAST + LISTSTILL + 2 * STALE
  pure val THREELAST = TWOLAST + LISTSTILL + STALE
  pure val UNSEENLAST = TWOLAST + 2 * (SHORT + STALE)
  pure val LATESLACK = WAIT - (TWOLAST + SHORT + STALE)
  val OldBeforeTwoHangs: bool = oldLatest < TWOLAST
  val OldNotAfterTwoHangs: bool = oldLatest <= TWOLAST
  val OldBeforeThree: bool = oldLatest < THREELAST
  val OldNotAfterThree: bool = oldLatest <= THREELAST
  val OldBeforeUnseen: bool = oldLatest < UNSEENLAST
  val OldNotAfterUnseen: bool = oldLatest <= UNSEENLAST
  val SlackAboveLate: bool = oldSlack > LATESLACK
  val SlackNotBelowLate: bool = oldSlack >= LATESLACK

  val hangChecks: bool = WrittenSecrecy and OldBeforeTwoHangs and OldNotAfterTwoHangs and OldBeforeThree and
    OldNotAfterThree and OldBeforeUnseen and OldNotAfterUnseen and SlackAboveLate and SlackNotBelowLate and
    OldBeforeTwo and OldNotAfterTwo and OldBefore1700
}

module wayAWrittenSim {
  import wayAWritten.*
  action init = winitWith("written")
  action initWritten = winitWith("written")
  action initRestore = winitWith("restore")
  action initTwoStill = winitWith("twoStill")
  action step = wstep
}



module wayAWrittenNear {
  import wayAWritten.*
  action init = winitWith("near")
  action initNear = winitWith("near")
  action initNearTwo = winitWith("nearTwo")
  action step = wstepEdges
}



module wayAWrittenRuns {
  import wayAWritten.*
  pure val C = 100


  pure val HUBLAST = STALE + LIFE + CLOCK + CLOSING + HOLD - 1




  action leadBy(l: int): bool = if (l == 0) all { wenv' = wenv, wkeepJudges, wkeepGhost } else leaderChange(l)
  action oldOwnerIn(p: str, l: int): bool =
    winitWith(p)
      .then(wtick(C)).then(wclose).then(leadBy(l))
      .then(wtick(STALE)).then(connect("r1", "h1", CLOCK)).then(readListAs("r1", "public"))
      .then(standStill("r1"))
  action oldOwner(l: int): bool = oldOwnerIn("written", l)



  action fromLastSecond: bool =
    wtick(LIFE + CLOCK + CLOSING - 1).then(hubStill("h1")).then(wtick(HOLD))
  action latestOld(l: int): bool =
    oldOwner(l).then(fromLastSecond).then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))




  action listLeaderOld(p: str, step: int, l: int): bool =
    winitWith(p)
      .then(wtick(C)).then(listStill).then(wclose).then(leadBy(l)).then(wtick(LISTSTILL)).then(listWake)
      .then(wtick(STALE)).then(connect("r1", "h1", step)).then(readListAs("r1", "public")).then(standStill("r1"))
  action listLeaderLatest(step: int, l: int): bool =
    listLeaderOld("written", step, l).then(wtick(LIFE + step + CLOSING - 1)).then(wpublish).then(deliver("r1"))
      .then(comeBack("r1")).then(judgeMsg("r1", 0))

  run listLeaderCaseTest =
    listLeaderLatest(0, 0).expect(WrittenSecrecy and oldLatest == LISTSTILL + STALE + LIFE + CLOSING - 1)

  run lastMomentCaseTest = listLeaderLatest(CLOCK, 0).expect(WrittenSecrecy and oldLatest == LAST)

  run lastMomentOneLaterCaseTest =
    listLeaderOld("written", CLOCK, 0).then(wtick(LIFE + CLOCK + CLOSING)).then(wpublish).then(comeBack("r1"))
      .expect(not(connAlive("r1")) and not(canPass("r1")) and judges.get("r1").rcv < msgs.get(0).t)



  action twoStillLatest =
    listLeaderOld("twoStill", CLOCK, 0).then(wtick(LIFE + CLOCK + CLOSING - 1)).then(hubStill("h1")).then(wtick(HOLD))
      .then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
  run twoStillCaseTest = twoStillLatest.expect(WrittenSecrecy and oldLatest == LAST + HOLD)
  run twoStillWaitShortTest = twoStillLatest.expect(not(WrittenSecrecy))



  run writtenLatestCaseTest = latestOld(0).expect(WrittenSecrecy and oldLatest == HUBLAST)

  run secondOwnerCaseTest =
    oldOwner(0)
      .then(wtick(STALE)).then(connect("r2", "h2", 0)).then(readListAs("r2", "private"))
      .then(wtick(LIFE + CLOCK + CLOSING - 1 - STALE)).then(hubStill("h1")).then(wtick(HOLD))
      .then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
      .expect(WrittenSecrecy and oldLatest == HUBLAST)

  run writtenOneLaterCaseTest =
    oldOwner(0).then(fromLastSecond).then(hubResume("h1")).then(wtick(1)).then(wpublish).then(comeBack("r1"))
      .expect(not(connAlive("r1")) and not(canPass("r1")) and judges.get("r1").rcv < msgs.get(0).t)



  action honestOld(d: int): bool =
    winitWith("written")
      .then(wtick(C)).then(wclose).then(wtick(STALE)).then(connect("r1", "h1", CLOCK)).then(readListAs("r1", "public"))
      .then(wtick(d)).then(wpublish).then(deliver("r1"))
  run honestLatestCaseTest = honestOld(UNKNOWN - 1).then(judgeMsg("r1", 0))
    .expect(WrittenSecrecy and oldLatest == STALE + UNKNOWN - 1)
  run honestOneLaterCaseTest = honestOld(UNKNOWN).expect(not(readingValid("r1")))



  run oldCountLeadTest = listLeaderLatest(CLOCK, MAXLEAD).expect(not(WrittenSecrecy))




  run restoreCaseTest =
    oldOwnerIn("restore", 0)
      .then(wtick(300 - STALE)).then(wrestore(false)).then(connect("r2", "h2", 0)).then(readListAs("r2", NOREAD))
      .then(wtick(100)).then(wconfirm).then(readListAs("r2", "private"))
      .then(wtick(WAIT - 1)).then(wpublish).then(wtick(1)).then(wpublish)
      .expect(WrittenSecrecy and countFrom == C + 400 and not(msgs.get(0).priv) and msgs.get(1).priv)

  run restoreLatestCaseTest =
    oldOwnerIn("restore", 0)
      .then(wtick(300 - STALE)).then(wrestore(true)).then(wtick(100)).then(wconfirm)
      .then(wtick(LIFE + CLOCK + CLOSING - 1 - (300 - STALE) - 100)).then(hubStill("h1")).then(wtick(HOLD))
      .then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
      .expect(WrittenSecrecy and oldLatest == HUBLAST and countFrom == C + 400)



  action lostAfterShowing(v: str): bool =
    winitWith("restore")
      .then(wtick(C)).then(wclose).then(wtick(WAIT)).then(wrestore(true))
      .then(connect("r1", "h1", 0)).then(readListAs("r1", v)).then(wpublish).then(deliver("r1"))
  run lostAfterShowingCaseTest =
    lostAfterShowing(NOREAD).expect(WrittenSecrecy and shownNow and msgs.get(0).priv and not(readingValid("r1")))


  run noSyncedTest = lostAfterShowing("public").then(judgeMsg("r1", 0)).expect(not(WrittenSecrecy))



  run waitShortTest = listLeaderLatest(CLOCK, 0).expect(not(WrittenSecrecy))


  run listCarriedTest =
    oldOwner(0)
      .then(wtick(LIFE + CLOCK + CLOSING - 1)).then(comeBack("r1")).then(connect("r1", "h1", CLOCK)).then(standStill("r1"))
      .then(wtick(LIFE + CLOCK + CLOSING - 1)).then(comeBack("r1")).then(connect("r1", "h1", CLOCK)).then(standStill("r1"))
      .then(wtick(WAIT - 2 * (LIFE + CLOCK + CLOSING - 1) - STALE)).then(wpublish).then(deliver("r1"))
      .then(comeBack("r1")).then(judgeMsg("r1", 0))
      .expect(not(WrittenSecrecy))



  run neverAgesTest =
    winitWith("written")
      .then(wtick(C)).then(wclose).then(wtick(STALE)).then(connect("r1", "h1", CLOCK)).then(readListAs("r1", "public"))
      .then(fromLastSecond).then(wpublish).then(hubResume("h1")).then(judgeMsg("r1", 0))
      .expect(WrittenSecrecy and oldLatest == HUBLAST)


  run directGetTest =
    winitWith("written")
      .then(wtick(C)).then(wclose).then(wtick(WAIT)).then(connect("r1", "h1", 0)).then(readListAs("r1", "public"))
      .then(wpublish).then(deliver("r1")).then(judgeMsg("r1", 0))
      .expect(not(WrittenSecrecy))
}








module wayANames {
  import waFault.*

  pure val ENDLIFE = 72




  type R1 = {
    now: int, blist: Set[str], clist: Set[str], cOn: bool, back: Set[str], endAt: int, tool: str,
    deliveries: List[Set[str]],
  }
  var r1s: R1
  def endStands: bool = r1s.endAt >= 0 and r1s.now < r1s.endAt + ENDLIFE
  def removed: bool = not(r1s.blist.contains("Da"))


  def newPath: Set[str] =
    if (r1s.tool == "awake" or (r1s.tool == "asking" and r1s.endAt < 0)) Set("a")
    else if (endStands) Set()
    else if (r1s.cOn) (if (r1s.clist.contains("Da")) Set("c") else Set())
    else if (r1s.blist.contains("Da")) Set("b") else Set()
  def oldPath: Set[str] = if (r1s.tool == "serving") Set("a") else Set()

  action r1init: bool = r1s' = {
    now: 0, blist: Set("Db", "Da"), clist: Set(), cOn: false, back: Set(), endAt: -1, tool: "awake", deliveries: [],
  }
  action moveBack: bool = all { r1s.tool == "awake", r1s' = { ...r1s, tool: "asking" } }

  action takeName: bool = all {
    r1s.tool == "asking", not(removed),
    r1s' = { ...r1s, blist: r1s.blist.exclude(Set("Da")), back: if (FAULT == "no-note") r1s.back else r1s.back.union(Set("Da")) },
  }
  action writeEnd: bool = all { r1s.tool == "asking", r1s.endAt < 0, r1s' = { ...r1s, endAt: r1s.now } }


  action askAgain: bool = all {
    r1s.tool == "asking",
    if (FAULT == "end-first")
      if (r1s.endAt < 0) r1s' = { ...r1s, endAt: r1s.now } else r1s' = { ...r1s, tool: "serving" }
    else if (not(removed)) r1s' = { ...r1s, blist: r1s.blist.exclude(Set("Da")), back: r1s.back.union(Set("Da")) }
    else if (r1s.endAt < 0) r1s' = { ...r1s, endAt: r1s.now }
    else r1s' = { ...r1s, tool: "serving" },
  }

  action replaceHolder: bool = all {
    not(r1s.cOn),
    r1s' = { ...r1s, cOn: true, clist: r1s.blist.union(Set("Da")).exclude(r1s.back).union(Set("Dc")) },
  }
  action hours(h: int): bool = all { h > 0, r1s' = { ...r1s, now: r1s.now + h } }
  action mailToA: bool = r1s' = { ...r1s, deliveries: r1s.deliveries.append(newPath.union(oldPath)) }

  val OnePath: bool = r1s.deliveries.indices().forall(i => not(r1s.deliveries[i].contains("a") and r1s.deliveries[i].size() > 1))
  val DeliveredR1: bool = r1s.deliveries.indices().forall(i => r1s.deliveries[i] != Set())




  type R2 = { lists: List[(str, Set[str])], inFlight: bool, cReadUpTo: int, copies: List[(int, str)] }
  var r2s: R2

  pure val NAMEOF = Map("a" -> "Da", "b" -> "Db", "c" -> "Dc")
  def newestOf(x: str, q: int): int =
    0.to(q - 1).filter(p => p < r2s.lists.length() and r2s.lists[p]._1 == x).fold(-1, (a, p) => if (p > a) p else a)
  def namedByCounting(x: str, q: int): bool =
    0.to(q - 1).exists(p => p < r2s.lists.length() and r2s.lists[p]._1 != x and newestOf(r2s.lists[p]._1, q) == p
      and r2s.lists[p]._2.contains(NAMEOF.get(x)))

  def ownerAt(q: int): str =
    val cands = 0.to(q - 1).filter(p => p < r2s.lists.length() and r2s.lists[p]._2.contains("Da") and
      (FAULT == "late-list-names" or not(namedByCounting(r2s.lists[p]._1, q))))
    if (cands == Set()) "a" else r2s.lists[cands.fold(-1, (a, p) => if (p > a) p else a)]._1
  action r2init: bool = r2s' = { lists: [("b", Set("Db", "Da"))], inFlight: true, cReadUpTo: 0, copies: [] }

  action cReplacesB: bool = all {
    r2s' = { ...r2s, lists: r2s.lists.append(("c", Set("Dc", "Db", "Da"))), cReadUpTo: r2s.lists.length() + 1 },
  }
  action lateList: bool = all { r2s.inFlight, r2s' = { ...r2s, lists: r2s.lists.append(("b", Set("Db", "Da"))), inFlight: false } }
  action mailToA2: bool =
    val q = r2s.lists.length() + r2s.copies.length()
    r2s' = { ...r2s, copies: r2s.copies.append((q, ownerAt(r2s.lists.length()))) }

  val InheritedMailRead: bool = r2s.copies.indices().forall(i =>
    r2s.copies[i]._2 == "c" or (r2s.copies[i]._2 == "b" and r2s.copies[i]._1 < r2s.cReadUpTo))
}

module wayANamesRuns {
  import wayANames.*
  action keep2: bool = r2s' = r2s
  action keep1: bool = r1s' = r1s




  action moveBackStop: bool =
    all { r1init, r2init }.then(all { moveBack, keep2 }).then(all { takeName, keep2 })
      .then(all { askAgain, keep2 }).then(all { askAgain, keep2 })
      .then(all { replaceHolder, keep2 }).then(all { hours(ENDLIFE), keep2 }).then(all { mailToA, keep2 })
  run moveBackCaseTest = moveBackStop.expect(OnePath and DeliveredR1 and not(r1s.clist.contains("Da")))

  run noNoteTest = moveBackStop.expect(not(OnePath) and r1s.clist.contains("Da"))


  run endFirstTest =
    all { r1init, r2init }.then(all { moveBack, keep2 }).then(all { askAgain, keep2 }).then(all { askAgain, keep2 })
      .then(all { hours(ENDLIFE), keep2 }).then(all { mailToA, keep2 })
      .expect(not(OnePath))



  action lateHolderList: bool =
    all { r1init, r2init }.then(all { cReplacesB, keep1 }).then(all { lateList, keep1 }).then(all { mailToA2, keep1 })
  run lateListCaseTest = lateHolderList.expect(InheritedMailRead and r2s.copies[0]._2 == "c")


  run lateListNamesTest = lateHolderList.expect(not(InheritedMailRead))
}



























module wayAMoves {
  import waFault.*

  pure val AGE = 72







  type VEnt = {
    kind: str, cw: int, tp: str, tps: Set[str], from: int, flid: int, gone: bool, el: int, t: int, lt: int, gb: bool,
    r3: bool,
  }


  type VCopy = { m: int, id: int, cw: int, lid: int }

  type VList = { num: int, cw: int, tps: Set[str] }




  type VFan = { pos: int, behind: bool, lst: VList, from: int, endAt: int, stay: int, note: int, noteAt: int }

  type VTool = { step: str, todo: List[str], f: int, n: int, rp: int, fin: int, start: int }

  type VPlace = { mv: int, num: int, lid: int }

  type VGap = { lid: int, lo: int, hi: int, why: str }



  type VAgain = { mv: int, num: int, lid: int, stood: bool, tps: Set[str] }




  type VRec = {
    place: int, fin: int, cw: int, open: bool, sp: int, slid: int, gap: Set[VGap], rlid: int, wopen: bool,
  }
  type V = {
    log: int -> VEnt, last: int,
    lfirst: int,
    lid: int,
    rend: int,
    now: int,
    slice: int,
    fan: VFan,

    own: { on: bool, todo: List[str], tk: VList, start: int },
    mbox: List[VCopy],
    rec: VRec,

    rq: { on: bool, from: int, flid: int, tps: Set[str], away: bool, r3: bool },
    path: str,
    newConn: bool,
    cons: { on: bool, pos: int },
    tool: VTool,
    late: List[VCopy],
    shown: List[int],
    movedAt: int,
    mv: int,
    pc: VPlace,
    mvAt: VPlace,
    present: bool,
    want: Set[str],
    oldTps: Set[str],
    req: { on: bool, tps: Set[str] },
    ans: { on: bool, mv: int, lid: int, tps: Set[str] },
    saved: { mv: int, lid: int },
    told: Set[VGap],
    bk: { on: bool, log: int -> VEnt, last: int, rec: VRec, mvAt: VPlace },



    gtook: Set[int], gre: bool, gearly: Set[VCopy], gtopic: bool, gfl: bool,


    gloss: Set[int], gstood: bool, gagain: Set[VAgain],
  }
  var v: V

  pure val NOTOOL = { step: "none", todo: [], f: 0, n: 0, rp: 0, fin: 0, start: 0 }
  pure val NOLIST: VList = { num: 0, cw: 0, tps: Set() }
  pure val NOREC: VRec = { place: 0, fin: 0, cw: 0, open: false, sp: 0, slid: 0, gap: Set(), rlid: 0, wopen: false }
  pure val NORQ = { on: false, from: -1, flid: 0, tps: Set(), away: false, r3: false }
  pure val NOPLACE: VPlace = { mv: 0, num: 0, lid: 1 }
  pure val NOOWN = { on: false, todo: [], tk: NOLIST, start: 0 }
  pure def vmin(a: int, b: int): int = if (a < b) a else b
  pure def vmax(a: int, b: int): int = if (a > b) a else b
  pure def firstOf(s: Set[int]): int = s.fold(0, (a, p) => if (a == 0 or p < a) p else a)
  pure def newestOf(s: Set[int]): int = s.fold(0, (a, p) => if (p > a) p else a)

  pure val ORDER: List[str] = if (FAULT == "note-first") ["note", "mark"] else ["mark", "note"]


  pure def vstartOf(w: Set[str]): V = {
    log: Map(), last: 0, lfirst: 1, lid: 1, rend: 0, now: 0, slice: 0,
    fan: { pos: 0, behind: false, lst: NOLIST, from: 0, endAt: -1, stay: 0, note: 0, noteAt: 0 },
    own: { ...NOOWN, on: true }, mbox: [], rec: NOREC, rq: NORQ, path: "old", newConn: false,
    cons: { on: true, pos: 0 }, tool: NOTOOL, late: [], shown: [], movedAt: 0, mv: 0, pc: NOPLACE, mvAt: NOPLACE,
    present: true, want: w, oldTps: Set(), req: { on: false, tps: Set() }, ans: { on: false, mv: 0, lid: 0, tps: Set() },
    saved: { mv: 0, lid: 0 }, told: Set(), bk: { on: false, log: Map(), last: 0, rec: NOREC, mvAt: NOPLACE },
    gtook: Set(), gre: false, gearly: Set(), gtopic: false, gfl: false,
    gloss: Set(), gstood: false, gagain: Set(),
  }
  action vinitWith(w: Set[str]): bool = v' = vstartOf(w)
  action vinit: bool = vinitWith(Set("A"))

  def ent(q: int): VEnt = v.log.get(q)

  def idOf(q: int): int = (ent(q).el - 1) * 1000 + q
  def vlistOf(q: int): VList = { num: q, cw: ent(q).cw, tps: ent(q).tps }


  def listForStart(l: VList): VList =
    if (FAULT != "takeover-by-newest-list" and v.fan.behind and v.fan.stay == l.cw and v.fan.lst.num <= l.num)
      v.fan.lst
    else l

  def onSubject(q: int): bool =
    (ent(q).kind == "list" or ent(q).kind == "end") and not(ent(q).gone) and v.now < ent(q).t + AGE
  def lastOnSubject: int = 1.to(v.last).fold(0, (a, q) => if (onSubject(q)) q else a)
  def newestList: int =
    val p = lastOnSubject
    if (p > 0 and ent(p).kind == "list") p else 0

  def stayLists: Set[int] = 1.to(v.last).filter(p => ent(p).kind == "list" and ent(p).cw == v.mv)

  def replaced(lg: int -> VEnt): int -> VEnt =
    lg.keys().mapBy(q => if (lg.get(q).kind == "list" or lg.get(q).kind == "end") { ...lg.get(q), gone: true } else lg.get(q))

  def renewed(lg: int -> VEnt, t: int): int -> VEnt =
    lg.keys().mapBy(q =>
      if (lg.get(q).kind == "list" and not(lg.get(q).gone) and v.now < lg.get(q).t + AGE) { ...lg.get(q), t: t }
      else lg.get(q))







  def countedFan(c: VCopy): bool = FAULT == "came-with-ignored" or FAULT == "row-of-earlier-stay" or c.cw >= v.fan.lst.cw
  def countedLib(c: VCopy): bool = FAULT == "came-with-ignored" or FAULT == "library-takes-late" or c.cw >= v.rec.cw






  def sameEntry(c: VCopy): bool = c.m <= v.last and ent(c.m).kind == "msg" and idOf(c.m) == c.id
  def newestCounted(mb: List[VCopy]): int = mb.indices().fold(0, (a, i) =>
    if ((countedFan(mb[i]) or (FAULT == "row-present-change" and i >= v.movedAt)) and sameEntry(mb[i]) and mb[i].m > a
        and (if (FAULT == "own-log-copy-ignored") mb[i].lid != v.lid
          else mb[i].lid == v.lid or FAULT == "old-log-copy-counts"))
      mb[i].m
    else a)


  def covered(q: int): bool =
    v.fan.lst.num > 0 and v.fan.lst.tps.contains(ent(q).tp) and
    (q < v.fan.lst.num or (ent(q).lt >= 0 and ent(q).t < ent(q).lt + AGE))



  def copyFor(q: int): List[VCopy] =
    if (ent(q).kind == "msg" and q >= v.lfirst and q > v.fan.from and covered(q) and q > newestCounted(v.mbox) and
        (v.fan.endAt < 0 or q < v.fan.endAt or FAULT == "copies-past-end"))
      v.mbox.append({ m: q, id: idOf(q), cw: v.fan.lst.cw, lid: v.lid })
    else v.mbox


  def early(q: int): bool =
    val named = stayLists.filter(p => ent(p).tps.contains(ent(q).tp))
    named != Set() and firstOf(named) != firstOf(stayLists) and q < firstOf(named)
  def withCopy(q: int): V =
    val mb = copyFor(q)
    val made = mb.length() > v.mbox.length()
    { ...v, mbox: mb,
      gearly: if (made and v.gre and early(q)) v.gearly.union(Set(mb[mb.length() - 1])) else v.gearly }
  def show(id: int): List[int] = if (v.shown.indices().exists(i => v.shown[i] == id)) v.shown else v.shown.append(id)

  def ageGap(q: int): Set[VGap] = if (v.fan.lst.num > 0) Set({ lid: v.lid, lo: q - 1, hi: q, why: "age" }) else Set()




  def taken(l: VEnt): bool =
    FAULT != "row-lacks-note" and
    (v.fan.note == l.cw or (FAULT == "newest-copy-decides" and v.mbox != [] and v.mbox[v.mbox.length() - 1].cw == l.cw))



  def startOf(q: int): int =
    val l = ent(q)
    val byRecord = FAULT == "start-from-record"
    val f = if (not(byRecord)) l.from else if (v.mvAt.mv == l.cw) v.mvAt.num else -1
    val fl = if (byRecord) v.mvAt.lid else l.flid
    if (f < 0 or taken(l)) -1 else if (fl == v.lid or FAULT == "from-number-raw") f else vmin(f, v.rend)


  def meet(q: int): VFan =
    if (ent(q).cw == v.fan.stay) { ...v.fan, lst: vlistOf(q), pos: q }
    else { ...v.fan, lst: vlistOf(q), pos: q, stay: ent(q).cw, from: q, endAt: -1 }

  action vpublishOn(tp: str): bool =
    val n = v.last + 1
    val sl = newestOf(stayLists)
    val lt = if (sl == 0) -1 else if (v.present) v.now else ent(sl).t
    v' = { ...v, last: n,
      log: v.log.put(n, { kind: "msg", cw: 0, tp: tp, tps: Set(), from: -1, flid: 0, gone: false, el: v.lid, t: v.now,
        lt: lt, gb: not(v.gfl), r3: false }) }
  action vpublish: bool = vpublishOn("A")







  action vsliceStep: bool = all {
    v.own.on, v.own.todo == [], v.slice < v.last,
    val q = v.slice + 1
    val isList = ent(q).kind == "list" and v.now < ent(q).t + AGE
    val st = if (isList) startOf(q) else -1
    val markEnds = v.fan.behind and v.fan.endAt >= 0 and q >= v.fan.endAt
    v' =
      if (st >= 0) { ...v, slice: q, own: { ...v.own, todo: ORDER, tk: vlistOf(q), start: st } }
      else if (isList and FAULT == "place-before-list-row" and not(v.fan.behind))
        { ...v, slice: q, own: { ...v.own, todo: ["row"], tk: vlistOf(q), start: q } }
      else if (isList) { ...v, slice: q, fan: if (v.fan.behind) v.fan else meet(q) }
      else if (v.fan.behind and not(markEnds)) { ...v, slice: q }
      else if (ent(q).kind == "msg" and q < v.lfirst)
        { ...v, slice: q, fan: { ...v.fan, behind: false, pos: vmax(q, v.fan.pos) }, told: v.told.union(ageGap(q)) }
      else
        { ...withCopy(q), slice: q,
          fan: { ...v.fan, behind: false, pos: if (not(v.fan.behind) and q > v.fan.pos) q else v.fan.pos } },
  }



  action vfollowStep: bool = all {
    v.own.on, v.own.todo != [],
    val tk = v.own.tk
    val keep = FAULT == "mark-of-earlier-stay" and v.fan.behind
    val rest = { ...v.own, todo: v.own.todo.tail() }
    v' =
      if (v.own.todo.head() == "row") { ...v, own: rest, fan: meet(v.own.start) }
      else if (v.own.todo.head() == "mark")
        { ...v, own: rest, gtook: v.gtook.union(Set(tk.cw)), gre: v.gtook.contains(tk.cw),
          fan: { ...v.fan, pos: if (keep) v.fan.pos else v.own.start, behind: keep or v.own.start < v.slice,
            lst: listForStart(tk),
            from: if (keep) v.fan.from else v.own.start, stay: tk.cw, endAt: -1 } }
      else { ...v, own: rest, fan: { ...v.fan, note: tk.cw, noteAt: tk.num }, gloss: v.gloss.exclude(Set(tk.cw)),
        gagain: if (not(v.gloss.contains(tk.cw))) v.gagain
          else v.gagain.union(Set({ mv: tk.cw, num: tk.num, lid: v.lid, stood: v.gstood, tps: tk.tps })) },
  }


  action vbackStep: bool = all {
    v.own.on, v.own.todo == [], v.fan.behind, v.fan.pos < v.slice,
    val q = v.fan.pos + 1
    val nf = { ...v.fan, pos: q, behind: q < v.slice }
    v' =
      if (ent(q).kind == "list" and q >= v.fan.lst.num) { ...v, fan: { ...meet(q), behind: q < v.slice } }
      else if (ent(q).kind == "msg" and q < v.lfirst) { ...v, fan: nf, told: v.told.union(ageGap(q)) }
      else { ...withCopy(q), fan: nf },
  }

  action vsuspend: bool = all { v.path == "new", not(v.fan.behind), v' = { ...v, fan: { ...v.fan, behind: true } } }

  action vownerCopies(q: int): bool = all { q <= v.last, v' = { ...v, mbox: copyFor(q) } }
  action vlateMake(q: int): bool =
    all { q <= v.last, v' = { ...v, late: [{ m: q, id: idOf(q), cw: v.fan.lst.cw, lid: v.lid }] } }

  action vlateLand: bool = all { v.late != [], v' = { ...v, mbox: v.mbox.concat(v.late), late: [] } }

  action vstop: bool = all { v.own.on, v' = { ...v, own: NOOWN } }






  action vtakeover: bool = all {
    not(v.own.on),
    val stands = stayLists.filter(q => v.now < ent(q).t + AGE)
    val at = stands.filter(q => q <= v.slice)
    val p = if (newestList == 0) 0 else if (at != Set()) newestOf(at) else firstOf(stands)
    val st = if (p > 0) startOf(p) else -1
    val n = v.slice
    val lost = v.fan.lst.num == 0
    val gap = if (lost and p > n + 1 and FAULT != "bucket-gap-untold")
      Set({ lid: v.lid, lo: n, hi: p - 1, why: "bucket" }) else Set()
    v' =
      if (st >= 0) { ...v, own: { on: true, todo: ORDER, tk: vlistOf(p), start: st }, told: v.told.union(gap) }
      else if (lost and p > 0)
        { ...v, own: { ...NOOWN, on: true }, told: v.told.union(gap),
          fan: { ...v.fan, lst: vlistOf(p), stay: ent(p).cw, pos: n, from: vmax(n, p), endAt: -1 } }
      else { ...v, own: { ...NOOWN, on: true } },
  }


  action vbucketLost: bool = v' = { ...v, slice: v.lfirst - 1,
    fan: { pos: v.lfirst - 1, behind: false, lst: NOLIST, from: v.lfirst - 1, endAt: -1, stay: 0, note: 0, noteAt: 0 },
    own: NOOWN, gtook: Set(), gloss: v.gloss.union(v.gtook), gstood: newestList > 0 }


  def newestCopyCw: int = if (v.mbox == []) 0 else v.mbox[v.mbox.length() - 1].cw

  def wordCounts: bool = v.saved.mv == v.mv and (v.saved.lid == v.lid or FAULT == "word-any-identity")

  def vrule: int =
    val ls = lastOnSubject
    if (ls > 0 and ent(ls).cw == v.mv) 1
    else if (v.rec.cw == v.mv and v.rec.open and FAULT != "no-line-two") 2
    else if (v.rec.cw == v.mv or newestCopyCw == v.mv or wordCounts) 3
    else 4


  def vruleFree: int =
    val ls = lastOnSubject
    if (ls > 0 and ent(ls).cw == v.mv) 1
    else if (v.rec.cw == v.mv and v.rec.wopen) 2
    else if (v.rec.cw == v.mv or newestCopyCw == v.mv or (v.saved.mv == v.mv and v.saved.lid == v.lid)) 3
    else 4

  def gapBelow(f: int, fl: int): Set[VGap] =
    val s = if (fl == v.lid) f else vmin(f, v.rend)
    if (s < v.lfirst - 1) Set({ lid: v.lid, lo: s, hi: v.lfirst - 1, why: "first" }) else Set()

  def listTps: Set[str] =
    if (v.saved.mv == v.mv and FAULT != "old-topics-always") v.req.tps else v.req.tps.union(v.oldTps)




  action vrsDecide: bool = all {
    v.req.on, not(v.rq.on), v.path == "new",
    val r = vrule
    val ls = lastOnSubject
    val g2 = gapBelow(v.rec.sp, v.rec.slid)
    val d =
      if (r == 1)
        { ...v, rq: { on: true, from: if (FAULT == "later-list-no-from") -1 else ent(ls).from, flid: ent(ls).flid,
          tps: listTps, away: false, r3: ent(ls).r3 and ent(ls).from == -1 } }
      else if (r == 2)
        { ...v, rq: { on: true, from: v.rec.sp, flid: v.rec.slid, tps: listTps, away: false, r3: false },
          rec: if (g2.subseteq(v.rec.gap)) v.rec else { ...v.rec, gap: v.rec.gap.union(g2), open: FAULT != "word-next-write" } }
      else if (r == 3) { ...v, rq: { on: true, from: -1, flid: 0, tps: listTps, away: true, r3: vruleFree == 3 } }
      else
        { ...v, rq: { on: true, from: v.pc.num, flid: v.pc.lid, tps: listTps, away: false, r3: false },
          rec: { place: v.mbox.length(), fin: v.pc.num, cw: v.mv, open: true, sp: v.pc.num, slid: v.pc.lid,
            gap: gapBelow(v.pc.num, v.pc.lid), rlid: v.lid, wopen: true } }
    v' = { ...d, gtopic: v.gtopic or (v.saved.mv == v.mv and not(listTps.subseteq(v.req.tps))) },
  }





  action vrsList: bool = all {
    v.rq.on,
    val n = v.last + 1
    val l = { kind: "list", cw: v.mv, tp: "", tps: v.rq.tps, from: v.rq.from, flid: v.rq.flid, gone: false, el: v.lid,
      t: v.now, lt: -1, gb: false, r3: v.rq.r3 }
    val rg = if (v.rec.rlid != 0 and v.rec.rlid != v.lid) Set({ lid: v.lid, lo: v.rend, hi: n, why: "restore" })
      else Set()
    v' = { ...v, log: replaced(v.log).put(n, l), last: n, rq: NORQ, req: { ...v.req, on: false },
      ans: { on: true, mv: v.mv, lid: v.lid, tps: v.rq.tps.exclude(v.req.tps) }, rec: { ...v.rec, rlid: v.lid },
      told: v.told.union(v.rec.gap).union(rg)
        .union(if (v.rq.away) Set({ lid: v.lid, lo: 0, hi: n, why: "away" }) else Set()),
      gfl: true },
  }

  action vrsStop: bool = all { v.rq.on, v' = { ...v, rq: NORQ } }

  action vrsClose: bool = all {
    v.rec.cw == v.mv, v.rec.open, lastOnSubject > 0, ent(lastOnSubject).kind == "list", ent(lastOnSubject).cw == v.mv,
    v' = { ...v, rec: { ...v.rec, open: false, gap: Set(), wopen: false } },
  }

  action vsave: bool = all {
    v.ans.on,
    v' = { ...v, saved: { mv: v.ans.mv, lid: v.ans.lid }, want: v.want.union(v.ans.tps), ans: { ...v.ans, on: false } },
  }

  action vstate(t: Set[str]): bool = all {
    v.present, v.path == "new", not(v.req.on), v' = { ...v, want: t, req: { on: true, tps: t } },
  }
  action vleave: bool = all { v.present, v' = { ...v, present: false, log: renewed(v.log, v.now) } }
  action vreturn: bool = all {
    not(v.present), v' = { ...v, present: true, req: if (v.path == "new") { on: true, tps: v.want } else v.req },
  }

  action vhours(h: int): bool = all {
    h > 0,
    val t = v.now + h
    val lg = if (v.present) renewed(v.log, t) else v.log
    val aged = 1.to(v.last).filter(q => lg.get(q).kind == "msg" and lg.get(q).t + AGE <= t)
    v' = { ...v, now: t, log: lg, lfirst: vmax(v.lfirst, newestOf(aged) + 1) },
  }

  action vbackup: bool = all {
    not(v.bk.on), v' = { ...v, bk: { on: true, log: v.log, last: v.last, rec: v.rec, mvAt: v.mvAt } },
  }







  action vrestore: bool = all {
    v.bk.on,
    val e = v.bk.last
    val lg = v.bk.log
    val kept = 1.to(e).filter(q =>
      lg.get(q).kind == "list" and lg.get(q).cw == v.fan.stay and v.now < lg.get(q).t + AGE)
    val at = kept.filter(q => q <= vmin(v.fan.pos, e))
    val p = if (at != Set()) newestOf(at) else firstOf(kept)
    val nl = if (v.fan.lst.num <= e) v.fan.lst else if (p == 0) NOLIST
      else { num: p, cw: lg.get(p).cw, tps: lg.get(p).tps }
    val void = FAULT != "move-note-from-old-log"
      and ((v.fan.note != 0 and v.fan.noteAt > e) or (v.fan.lst.num > e and p == 0))
    v' = { ...v, log: lg, last: e, lid: v.lid + 1, rend: e, rec: v.bk.rec, mvAt: v.bk.mvAt, rq: NORQ, own: NOOWN,
      lfirst: vmin(v.lfirst, e + 1), slice: vmin(v.slice, e), cons: { ...v.cons, pos: vmin(v.cons.pos, e) },
      fan: { ...v.fan, pos: vmin(v.fan.pos, e), from: vmin(v.fan.from, e),
        endAt: if (v.fan.endAt > e) -1 else v.fan.endAt, lst: nl, note: if (void) 0 else v.fan.note,
        noteAt: if (void) 0 else v.fan.noteAt, stay: if (void) 0 else v.fan.stay },
      gfl: lg.keys().exists(q => lg.get(q).kind == "list" and lg.get(q).cw == v.mv),
      bk: { ...v.bk, on: false } },
  }




  action vread: bool = all {
    v.newConn, v.present, v.rec.cw == v.mv, v.rec.place < v.mbox.length(),
    val c = v.mbox[v.rec.place]
    v' = { ...v, shown: if (countedLib(c)) show(c.id) else v.shown,
      rec: { ...v.rec, place: v.rec.place + 1, fin: if (countedLib(c)) c.m else v.rec.fin } },
  }

  action vdeliverOld: bool = all {
    v.path == "old", v.cons.on, not(v.newConn), v.cons.pos < v.last,
    val q = v.cons.pos + 1
    v' = { ...v, cons: { ...v.cons, pos: q }, shown: if (ent(q).kind == "msg" and q >= v.lfirst) show(idOf(q)) else v.shown },
  }

  action vdrainOld: bool = all {
    v.path == "old", v.cons.on, not(v.newConn),
    v' = { ...v, cons: { ...v.cons, pos: v.last },
      shown: range(v.cons.pos + 1, v.last + 1).foldl(v.shown, (l, q) =>
        if (ent(q).kind == "msg" and q >= v.lfirst and not(l.indices().exists(i => l[i] == idOf(q)))) l.append(idOf(q))
        else l) },
  }



  action vmove: bool = all {
    v.path == "old", v.cons.on, not(v.newConn), v.tool.step == "none",
    val p = { mv: v.mv + 1, num: v.cons.pos, lid: v.lid }
    v' = { ...v, path: "new", newConn: true, cons: { ...v.cons, on: false }, mv: p.mv, pc: p, mvAt: p, oldTps: v.want,
      req: { on: v.present, tps: v.want }, movedAt: v.mbox.length() },
  }

  action vtoNew: bool = vmove.then(vrsDecide).then(vrsList)

  action vbackPath: bool = all {
    v.path == "new", v.tool.step == "none",
    v' = { ...v, path: "old", gfl: false,
      tool: { ...NOTOOL, step: "reads", todo: if (FAULT == "record-first") ["R", "N", "F"] else ["F", "N", "R"] } },
  }
  action vnewEnd: bool = all { v.newConn, v.path == "old", v' = { ...v, newConn: false } }




  def markBase: int = if (v.fan.stay != v.mv and FAULT != "mark-of-earlier-stay") v.mvAt.num else v.fan.pos
  def readOne(t: VTool, r: str): VTool =
    if (r == "F") { ...t, f: if (FAULT == "slice-place") v.slice else markBase }
    else if (r == "N") { ...t, n: v.mbox.length() }
    else { ...t, rp: v.rec.place, fin: v.rec.fin }
  action vtoolRead: bool = all {
    v.tool.step == "reads", v.tool.todo != [],
    v' = { ...v, tool: { ...readOne(v.tool, v.tool.todo.head()), todo: v.tool.todo.tail() } },
  }


  def vstart: int = if (FAULT == "fanout-place" or v.tool.n == v.tool.rp) v.tool.f + 1 else v.tool.fin + 1



  action vend: bool = all {
    v.tool.step == "reads", v.tool.todo == [],
    val n = v.last + 1
    v' = { ...v, last: n,
      log: replaced(v.log).put(n, { kind: "end", cw: v.mv, tp: "", tps: Set(), from: -1, flid: 0, gone: false, el: v.lid,
        t: v.now, lt: -1, gb: false, r3: false }),
      fan: { ...v.fan, endAt: if (FAULT == "own-place") v.fan.pos + 1 else n,
        behind: v.fan.behind and FAULT != "mark-ends-at-once" },
      tool: { ...v.tool, step: "ended", start: vstart } },
  }

  action vserves: bool = all {
    v.tool.step == "ended", not(v.newConn),
    v' = { ...v, cons: { on: true, pos: v.tool.start - 1 }, tool: NOTOOL },
  }

  action vback: bool =
    vbackPath.then(vtoolRead).then(vtoolRead).then(vtoolRead).then(vend).then(vnewEnd).then(vserves)



  def shownSet: Set[int] = v.shown.foldl(Set(), (s, q) => s.union(Set(q)))
  val VAllShown: bool = 1.to(v.last).forall(q => ent(q).kind != "msg" or shownSet.contains(idOf(q)))
  val VOrder: bool = v.shown.indices().forall(i => i == 0 or v.shown[i - 1] < v.shown[i])
  def copyPastEnd: bool = v.fan.endAt >= 0 and v.mbox.indices().exists(i => v.mbox[i].m > v.fan.endAt)




  def afterStart(q: int): bool = ent(q).el > v.pc.lid or (ent(q).el == v.pc.lid and q > v.pc.num)
  def stayEnd: int = firstOf(1.to(v.last).filter(p => ent(p).kind == "end" and ent(p).cw == v.mv))
  def inForce(q: int): int =
    val below = stayLists.filter(p => p < q)
    if (below == Set()) firstOf(stayLists) else newestOf(below)
  def owed(q: int): bool =
    ent(q).kind == "msg" and stayLists != Set() and afterStart(q) and (stayEnd == 0 or q < stayEnd) and
    ent(inForce(q)).tps.contains(ent(q).tp) and ent(newestOf(stayLists)).tps.contains(ent(q).tp) and
    ((ent(q).gb and q < firstOf(stayLists)) or (ent(q).lt >= 0 and ent(q).t < ent(q).lt + AGE))

  def passed(q: int): bool = v.fan.stay == v.mv and q <= (if (v.fan.behind) v.fan.pos else v.slice)
  def copied(q: int): bool = v.mbox.indices().exists(i => v.mbox[i].id == idOf(q) and v.mbox[i].cw == v.mv)
  def toldFor(q: int): bool = v.told.exists(g => g.lo < q and q <= g.hi and ent(q).el <= g.lid)




  def line3Told(q: int): bool =
    val p = firstOf(stayLists.filter(x => x > q))
    p > 0 and ent(p).r3 and toldFor(q)
  val MovedStandingCopied: bool =
    1.to(v.last).forall(q => not(owed(q) and passed(q) and q >= v.lfirst) or copied(q) or line3Told(q))

  val MovedNoSilentLoss: bool = 1.to(v.last).forall(q => not(owed(q) and passed(q) and not(copied(q))) or toldFor(q))






  def lossBrought(c: VCopy): bool = FAULT != "bucket-loss-excuses-none"
    and v.gagain.exists(g => g.mv == c.cw and g.lid == c.lid and c.m < g.num
      and (sameEntry(c) implies g.tps.contains(ent(c.m).tp)))


  val NoEarlyFollowMail: bool = v.gearly.forall(c => lossBrought(c))

  val TopicStaysEnded: bool = not(v.gtopic)


  def notAsked(c: VCopy): bool =
    c.cw == v.mv and sameEntry(c) and stayLists != Set() and not(ent(inForce(c.m)).tps.contains(ent(c.m).tp))
  def unasked(c: VCopy): bool = notAsked(c) and not(lossBrought(c))
  val MovedNoUnaskedCopy: bool = v.mbox.indices().forall(i => not(unasked(v.mbox[i])))



  def bucketTold(c: VCopy): bool =
    v.told.exists(g => g.why == "bucket" and g.lid == c.lid and g.lo < c.m and c.m <= g.hi)
  def broughtBesideList(c: VCopy): bool =
    v.gagain.exists(g => g.stood and g.mv == c.cw and g.lid == c.lid and c.m < g.num)
  val BucketGapFirst: bool = v.mbox.indices().forall(i =>
    val c = v.mbox[i]
    not((notAsked(c) or (c.cw == v.mv and sameEntry(c) and early(c.m))) and broughtBesideList(c)) or bucketTold(c))


  val MovedNoRepeat: bool = v.mbox.indices().forall(i => v.mbox.indices().forall(j =>
    i >= j or v.mbox[i].id != v.mbox[j].id or v.mbox[i].lid != v.mbox[j].lid or v.mbox[i].cw != v.mbox[j].cw))
  val movedChecks: bool =
    MovedStandingCopied and MovedNoSilentLoss and NoEarlyFollowMail and TopicStaysEnded and MovedNoUnaskedCopy
    and MovedNoRepeat and BucketGapFirst

  val earlyMailSeen: bool = v.gearly != Set()
}

module wayAMovesRuns {
  import wayAMoves.*


  action vfollowOr: bool = if (v.own.on and v.own.todo != []) vfollowStep else all { v' = v }
  action vbackOr: bool =
    if (v.own.on and v.own.todo == [] and v.fan.behind and v.fan.pos < v.slice) vbackStep else all { v' = v }
  action vreadOr: bool =
    if (v.newConn and v.present and v.rec.cw == v.mv and v.rec.place < v.mbox.length()) vread else all { v' = v }
  action vsliceOr: bool = if (v.own.on and v.own.todo == [] and v.slice < v.last) vsliceStep else all { v' = v }

  action vcatchUp: bool =
    vfollowOr.then(vfollowOr).then(vbackOr).then(vbackOr).then(vbackOr).then(vbackOr).then(vbackOr).then(vbackOr)

  action vfan: bool = vsliceOr.then(vcatchUp)
  action vfanAll: bool = vfan.then(vfan).then(vfan).then(vfan).then(vfan).then(vfan).then(vfan).then(vfan)
  def hasCopy(q: int): bool = v.mbox.indices().exists(i => v.mbox[i].m == q and v.mbox[i].cw == v.mv)




  action thereBackAgain: bool =
    vinit.then(vpublish).then(vpublish).then(vdeliverOld).then(vdeliverOld)
      .then(vtoNew).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep)
      .then(vread).then(vread)
      .then(vpublish).then(vsliceStep)
      .then(vback).then(vdrainOld).then(vpublish).then(vdrainOld)
      .then(vtoNew).then(vpublish)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vread)
  run thereBackAgainCaseTest = thereBackAgain.expect(VAllShown and VOrder and v.shown == [1, 2, 4, 5, 6, 8, 10])


  run fanoutPlaceTest = thereBackAgain.expect(not(VAllShown))




  action readOrder: bool =
    vinit.then(vtoNew).then(vpublish).then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vread)
      .then(vbackPath).then(vtoolRead).then(vtoolRead).then(vpublish).then(vsliceStep).then(vtoolRead)
      .then(vend).then(vnewEnd).then(vserves).then(vdrainOld)
  run readOrderCaseTest = readOrder.expect(VAllShown and VOrder)
  run recordFirstTest = readOrder.expect(not(VAllShown))






  action lateAfterMove: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vownerCopies(2)).then(vownerCopies(3)).then(vownerCopies(4)).then(vlateMake(5)).then(vread)
      .then(vback).then(vdeliverOld)
      .then(vtoNew).then(vlateLand)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vcatchUp)
      .then(vreadOr).then(vreadOr).then(vreadOr).then(vreadOr)
  run lateAfterMoveCaseTest = lateAfterMove.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])

  run cameWithIgnoredTest = lateAfterMove.expect(not(VAllShown))

  run libraryTakesLateTest = lateAfterMove.expect(not(VOrder))


  run rowPresentChangeTest = lateAfterMove.expect(not(VAllShown))



  action lateNotBehind: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vownerCopies(2)).then(vownerCopies(3)).then(vownerCopies(4)).then(vlateMake(5)).then(vread)
      .then(vback).then(vdrainOld)
      .then(vtoNew).then(vlateLand).then(vpublish)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vcatchUp).then(vsliceStep).then(vread).then(vread)
  run lateNotBehindCaseTest = lateNotBehind.expect(VAllShown and VOrder and not(v.fan.behind))



  action backOwed: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vsliceStep).then(vsliceStep)
      .then(vback).then(vdrainOld)
  run backOwedCaseTest = backOwed.expect(VAllShown and VOrder and v.shown == [2, 3, 4])

  run slicePlaceTest = backOwed.expect(not(VAllShown))




  action endBehind: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread)
      .then(vbackPath).then(vtoolRead).then(vtoolRead).then(vtoolRead).then(vpublish).then(vpublish).then(vend)
      .then(vpublish).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vreadOr).then(vreadOr)
      .then(vnewEnd).then(vserves).then(vdrainOld)
  run endBehindCaseTest =
    endBehind.expect(VAllShown and VOrder and not(copyPastEnd) and v.mbox.length() == 3 and v.shown == [2, 3, 4, 6])




  run ownPlaceTest = endBehind.expect(VAllShown and VOrder and v.mbox.length() == 1)
  run copiesPastEndTest = endBehind.expect(VAllShown and VOrder and copyPastEnd)


  action markAtBack: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vback)
  run markAtBackCaseTest =
    markAtBack.expect(v.fan.behind).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vdrainOld).expect(not(v.fan.behind) and VAllShown and VOrder)


  run markEndsAtOnceTest = markAtBack.then(vdrainOld).expect(not(v.fan.behind) and v.slice < 5 and VAllShown and VOrder)





  action overBackOver: bool =
    vinit.then(vtoNew).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vread)
      .then(vback).then(vdeliverOld)
      .then(vtoNew).then(vsliceStep).then(vsliceStep).then(vcatchUp).then(vreadOr).then(vreadOr)
  run overBackOverCaseTest = overBackOver.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])


  run rowOfEarlierStayTest = overBackOver.expect(not(VAllShown))



  action behindBack: bool =
    vinit.then(vtoNew).then(vpublish).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vsliceStep).then(vsliceStep)
      .then(vback).then(vdeliverOld).then(vtoNew)

  action quickBack: bool = behindBack.then(vback).then(vdrainOld)
  run quickBackCaseTest = quickBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])

  run quickBackMarkTest = quickBack.expect(not(VAllShown))

  action ownerBack: bool =
    behindBack.then(vstop).then(vtakeover).then(vcatchUp).then(vreadOr).then(vreadOr).then(vreadOr)
  run ownerBackCaseTest = ownerBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])

  run ownerBackMarkTest = ownerBack.expect(not(VAllShown))






  action endedBeforeRow: bool =
    vinitWith(Set("A", "B")).then(vtoNew).then(vsave).then(vsliceStep).then(vcatchUp)
      .then(vpublishOn("B")).then(vsliceStep).then(vstate(Set("A"))).then(vrsDecide).then(vrsList)
      .then(vsliceStep).then(vstop).then(vtakeover).then(vpublishOn("B")).then(vsliceStep)
  run endedBeforeRowCaseTest = endedBeforeRow.expect(movedChecks and v.fan.lst.num == 3 and hasCopy(2) and not(hasCopy(4)))
  run placeBeforeListRowTest =
    endedBeforeRow.expect(not(MovedNoUnaskedCopy) and MovedStandingCopied and v.fan.lst.num == 1 and hasCopy(4))





  action bucketPreFollow: bool =
    vinit.then(vtoNew).then(vstate(Set("A", "B"))).then(vrsDecide).then(vsliceStep).then(vfollowStep)
      .then(vfollowStep).then(vbackStep).then(vleave).then(vhours(40)).then(vhours(40)).then(vbucketLost)
      .then(vpublishOn("B")).then(vrsList).then(vtakeover).then(vfollowStep).then(vfollowStep).then(vsliceStep)
      .then(vsliceStep)
  run bucketPreFollowCaseTest =
    bucketPreFollow.expect(movedChecks and hasCopy(2) and not(ent(inForce(2)).tps.contains("B")) and
      v.told.exists(g => g.why == "bucket" and g.lo == 0 and g.hi == 2))


  action followDecided: bool =
    vinit.then(vtoNew).then(vstate(Set("A", "B"))).then(vrsDecide).then(vsliceStep).then(vfollowStep)
      .then(vfollowStep).then(vbackStep).then(vleave).then(vhours(40)).then(vhours(40))

  action bucketStopPreFollow: bool =
    followDecided.then(vbucketLost).then(vpublishOn("B")).then(vrsList).then(vtakeover).then(vfollowStep)
      .then(vstop).then(vtakeover).then(vfollowStep).then(vfollowStep).then(vsliceStep).then(vsliceStep)
  run bucketStopPreFollowCaseTest =
    bucketStopPreFollow.expect(movedChecks and hasCopy(2) and v.gearly.size() == 1)

  action bucketNoListYet: bool =
    followDecided.then(vbucketLost).then(vpublishOn("B")).then(vtakeover).then(vrsList)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vfollowStep)
  run bucketNoListYetCaseTest =
    bucketNoListYet.then(vfollowStep).then(vbackStep).then(vbackStep)
      .expect(movedChecks and hasCopy(2) and v.told == Set() and not(v.gstood))
  run bucketNoListYetStopCaseTest =
    bucketNoListYet.then(vstop).then(vtakeover).then(vfollowStep).then(vfollowStep).then(vbackStep).then(vbackStep)
      .expect(movedChecks and hasCopy(2) and v.told == Set() and v.gearly.size() == 1)

  action bucketListStood: bool =
    followDecided.then(vpublishOn("B")).then(vrsList).then(vsliceStep).then(vsliceStep).then(vbucketLost)
      .then(vtakeover).then(vfollowStep).then(vfollowStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
  run bucketListStoodCaseTest =
    bucketListStood.expect(movedChecks and hasCopy(2) and v.gstood and v.told.map(g => (g.why, g.lo, g.hi))
      == Set(("bucket", 0, 2)))

  run bucketGapUntoldTest = bucketListStood.expect(not(BucketGapFirst) and hasCopy(2) and v.told == Set())



  run bucketShortGapCounterexample =
    vinit.then(vpublish).then(vtoNew).then(vsliceStep).then(vsliceStep).then(vfollowStep).then(vfollowStep)
      .then(vbackStep).then(vbackStep).then(vbucketLost).then(vtakeover).then(vfollowStep).then(vstop)
      .then(vstate(Set("A", "B"))).then(vrsDecide).then(vleave).then(vhours(40)).then(vhours(40))
      .then(vpublishOn("B")).then(vrsList).then(vtakeover).then(vfollowStep).then(vfollowStep)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .expect(not(BucketGapFirst) and hasCopy(3) and NoEarlyFollowMail and MovedNoUnaskedCopy)


  action followAfterLoss: bool =
    vinit.then(vtoNew).then(vsave).then(vfanAll).then(vbucketLost).then(vtakeover).then(vfanAll)
      .then(vpublishOn("B")).then(vfanAll).then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList).then(vfanAll)
  run followAfterLossCaseTest = followAfterLoss.expect(movedChecks and v.mbox == [] and v.gagain.size() == 1)
  run rowLacksNoteAfterLossTest = followAfterLoss.expect(not(NoEarlyFollowMail) and hasCopy(2))




  action owed4: bool = vinit.then(vpublish).then(vpublish).then(vpublish).then(vpublish).then(vtoNew)
  action atList: bool = owed4.then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
  def allCopied(s: Set[int]): bool = s.forall(q => hasCopy(q))

  action anew: bool = vstop.then(vtakeover).then(vcatchUp)


  action stopFirstStep: bool = atList.then(vfollowStep).then(anew).then(vfanAll)
  run stopMarkNoteCaseTest = stopFirstStep.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))


  run noteFirstTest = stopFirstStep.expect(not(MovedStandingCopied) and not(MovedNoSilentLoss))

  action stopNoteCopy: bool = atList.then(vfollowStep).then(vfollowStep).then(anew).then(vfanAll)
  run stopNoteCopyCaseTest = stopNoteCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))

  action stopAfterCopy: bool =
    atList.then(vfollowStep).then(vfollowStep).then(vbackStep).then(anew).then(vfanAll)
  run stopAfterCopyCaseTest = stopAfterCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4)



  action bucketAfterCopies: bool =
    atList.then(vfollowStep).then(vfollowStep).then(vbackStep).then(vstop).then(vtakeover).then(vbackStep)
      .then(vbackStep).then(vbucketLost).then(vtakeover).then(vcatchUp).then(vfanAll)
  run bucketAfterCopiesCaseTest =
    bucketAfterCopies.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4 and
      v.told.exists(g => g.why == "bucket"))


  run newestCopyDecidesTest = bucketAfterCopies.expect(not(MovedStandingCopied) and MovedNoSilentLoss)


  run ownLogCopyIgnoredTest = bucketAfterCopies.expect(not(MovedNoRepeat))



  action recordStop: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vpublish).then(vmove)
      .then(vrsDecide).then(vrsStop).then(vrsDecide).then(vrsList).then(vfanAll)
  run recordStopCaseTest = recordStop.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and ent(5).from == 0)


  run noLineTwoTest = recordStop.expect(not(MovedStandingCopied) and ent(5).from == -1)




  action gapStop: bool =
    vinit.then(vpublish).then(vhours(50)).then(vpublish).then(vmove).then(vrsDecide).then(vrsStop)
      .then(vhours(30)).then(vrsDecide).then(vrsStop).then(vrsDecide).then(vrsList).then(vfanAll)
  run gapStopCaseTest = gapStop.expect(movedChecks and hasCopy(2) and ent(3).from == 0 and toldFor(1))


  run wordNextWriteTest = gapStop.expect(not(MovedStandingCopied) and ent(3).from == -1)




  action sleeper: bool =
    vinit.then(vpublish).then(vleave).then(vmove).then(vhours(40)).then(vpublish).then(vhours(40)).then(vpublish)
      .then(vhours(20)).then(vreturn).then(vrsDecide).then(vrsList).then(vfanAll).then(vreadOr).then(vreadOr)
  run sleeperCaseTest =
    sleeper.expect(movedChecks and ent(4).from == 0 and allCopied(Set(2, 3)) and toldFor(1) and v.shown == [2, 3])






  action away120: bool =
    vinitWith(Set("A", "B")).then(vtoNew).then(vsave).then(vfanAll).then(vrsClose)
      .then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vsave).then(vfanAll).then(vleave)
      .then(vhours(60)).then(vpublishOn("A")).then(vpublishOn("B")).then(vfanAll)
      .then(vhours(59)).then(vpublishOn("A")).then(vfanAll)
      .then(vhours(1)).then(vreturn).then(vrsDecide).then(vrsList).then(vfanAll).then(vreadOr).then(vreadOr)
  run away120CaseTest =
    away120.expect(movedChecks and hasCopy(3) and not(hasCopy(4)) and not(hasCopy(5)) and ent(6).from == -1 and
      ent(6).tps == Set("A") and v.told.exists(g => g.why == "away" and g.lo < 5 and 5 <= g.hi) and v.shown == [3])


  run oldTopicsAlwaysTest = away120.expect(not(TopicStaysEnded) and ent(6).tps == Set("A", "B"))





  action restoreFirst: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vmove).then(vbackup).then(vrsDecide).then(vrsList)
      .then(vsave).then(vrestore).then(vtakeover).then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vfanAll)
  run restoreFirstCaseTest =
    restoreFirst.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(4).from == 0 and ent(4).flid == 1 and v.lid == 2)

  run wordAnyIdentityTest = restoreFirst.expect(not(MovedStandingCopied) and ent(4).from == -1)




  action restoreBeforeMove: bool =
    vinit.then(vpublish).then(vbackup).then(vpublish).then(vpublish).then(vdeliverOld).then(vdeliverOld)
      .then(vdeliverOld).then(vmove).then(vrestore).then(vtakeover).then(vpublish).then(vrsDecide).then(vrsList)
      .then(vfanAll)
  run restoreBeforeMoveCaseTest = restoreBeforeMove.expect(movedChecks and hasCopy(2) and ent(3).from == 3)


  run startFromRecordTest = restoreBeforeMove.expect(not(MovedStandingCopied))

  run fromNumberRawTest = restoreBeforeMove.expect(not(MovedStandingCopied))





  run restoreVoidsNoteCaseTest = vinit.then(vmove).then(vbackup).then(vpublishOn("B")).then(vrsDecide).then(vrsList)
    .then(vsliceStep).then(vsliceStep).then(vfollowStep).then(vfollowStep).then(vrestore).then(vtakeover)
    .then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList).then(vsliceStep).then(vfollowStep).then(vfollowStep)
    .then(vpublishOn("B")).then(vsliceStep).then(vbackStep).then(vbackStep)
    .expect(movedChecks and v.mbox.length() == 1 and hasCopy(2))




  action noteBeforeList: bool =
    vinit.then(vstop).then(vmove).then(vrsDecide).then(vrsStop).then(vbackup).then(vrsDecide).then(vrsList)
      .then(vtakeover).then(vfollowStep).then(vfollowStep).then(vrestore).then(vtakeover).then(vpublish)
      .then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vfanAll)
  run noteBeforeListCaseTest = noteBeforeList.expect(movedChecks and hasCopy(1) and ent(2).from == 0)
  run moveNoteFromOldLogTest =
    noteBeforeList.expect(not(MovedStandingCopied) and MovedNoSilentLoss and not(hasCopy(1)) and toldFor(1))





  action restoreStay: bool = vinit.then(vstop).then(vpublish).then(vmove).then(vpublish).then(vrsDecide).then(vbackup)
    .then(vpublishOn("B")).then(vrsList).then(vtakeover).then(vfollowStep).then(vrestore).then(vtakeover)
    .then(vstate(Set("A"))).then(vrsDecide).then(vrsList)
  run restoreVoidsStayCaseTest =
    restoreStay.then(vsliceStep).then(vsliceStep).expect(movedChecks and v.fan.stay == 0 and v.mbox == [])
  run restoreBeginsAgainCaseTest = restoreStay.then(vfanAll)
    .expect(movedChecks and allCopied(Set(1, 2)) and v.told.exists(g => g.why == "restore" and g.lo == 2))



  run restoreEndsOwnerCaseTest = vinit.then(vbackup).then(vstop).then(vtakeover).then(vpublishOn("B"))
    .then(vdeliverOld).then(vsliceStep).then(vmove).then(vleave).then(vpublish).then(vrsDecide).then(vrsList)
    .then(vsliceStep).then(vreturn).then(vsave).then(vsliceStep).then(vrestore).then(vpublish).then(vrsDecide)
    .then(vrsList).then(vtakeover).then(vcatchUp).then(vfanAll)
    .expect(movedChecks and hasCopy(1) and v.lid == 2 and v.own.todo == [])




  run restoreGapCaseTest = vinit.then(vstop).then(vmove).then(vrsDecide).then(vrsStop).then(vbackup).then(vrsDecide)
    .then(vrsList).then(vtakeover).then(vfollowStep).then(vsave).then(vfollowStep).then(vrestore).then(vtakeover)
    .then(vhours(40)).then(vpublishOn("B")).then(vpublish).then(vpublish).then(vsliceStep).then(vleave).then(vreturn)
    .then(vrsDecide).then(vsliceStep).then(vsliceStep).then(vhours(40)).then(vrsList).then(vfanAll)
    .expect(movedChecks and allCopied(Set(2, 3)) and toldFor(2) and toldFor(3) and not(hasCopy(1)))




  action lineThree: bool = vinit.then(vpublish).then(vbackup).then(vtoNew).then(vfanAll).then(vrestore)
    .then(vtakeover).then(vpublish).then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vfanAll)
  run lineThreeAfterRestoreCaseTest = lineThree
    .expect(movedChecks and hasCopy(1) and not(hasCopy(2)) and toldFor(2) and ent(3).from == -1 and ent(3).r3)

  run lineThreeRenewedCaseTest = lineThree.then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vfanAll)
    .expect(movedChecks and ent(4).kind == "list" and ent(4).from == -1 and ent(4).r3 and toldFor(2))






  action restoredMoreTopics: bool = vinit.then(vbucketLost).then(vtakeover).then(vmove).then(vhours(40))
    .then(vrsDecide).then(vpublishOn("B")).then(vrsStop).then(vrsDecide).then(vpublishOn("A")).then(vbackup)
    .then(vleave).then(vsliceStep).then(vrsList).then(vsliceStep).then(vstop).then(vtakeover).then(vreturn)
    .then(vfollowStep).then(vrsClose).then(vfollowStep).then(vbackStep).then(vsliceStep).then(vbackStep)
    .then(vrsDecide).then(vbackStep).then(vrsList).then(vpublishOn("B")).then(vsave).then(vsliceStep)
    .then(vstate(Set("A"))).then(vsliceStep).then(vrsDecide).then(vrsList).then(vrestore).then(vstate(Set("A", "B")))
    .then(vrsDecide).then(vsave).then(vtakeover).then(vhours(40)).then(vrsList).then(vsliceStep).then(vrsClose)
    .then(vsave).then(vfollowStep).then(vfollowStep)
  run restoredListWithMoreTopicsCaseTest = restoredMoreTopics.then(vfanAll)
    .expect(movedChecks and MovedNoRepeat and v.lid == 2 and v.mbox.length() == 3 and hasCopy(1)
      and v.mbox.indices().filter(i => v.mbox[i].m == 2).map(i => v.mbox[i].lid) == Set(1, 2))

  run oldLogCopyCountsTest = restoredMoreTopics.then(vbackStep)
    .expect(not(MovedStandingCopied) and not(hasCopy(1)) and v.fan.pos == 1)




  action renewedBehind: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vtoNew).then(vstate(Set("A"))).then(vrsDecide)
      .then(vrsList).then(vfanAll)
  run renewedBehindCaseTest = renewedBehind.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(5).from == 0)



  action renewedAged: bool =
    vinit.then(vtoNew).then(vstate(Set("A"))).then(vleave).then(vhours(10)).then(vpublish).then(vrsDecide)
      .then(vrsList).then(vhours(65)).then(vfanAll)
  run renewedAgedCaseTest = renewedAged.expect(movedChecks and hasCopy(2) and ent(3).from == 0)


  run laterListNoFromTest = renewedAged.expect(not(MovedStandingCopied) and not(MovedNoSilentLoss))




  action followLater: bool =
    vinit.then(vpublishOn("B")).then(vtoNew).then(vsave).then(vfanAll).then(vpublishOn("B"))
      .then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList).then(vsave).then(vfanAll)
      .then(vpublishOn("B")).then(vfanAll)
  run followLaterCaseTest = followLater.expect(movedChecks and not(hasCopy(1)) and not(hasCopy(3)) and hasCopy(5))


  run rowLacksNoteTest = followLater.expect(not(NoEarlyFollowMail) and hasCopy(1))




  action followBetweenMarkNote: bool =
    vinit.then(vpublishOn("B")).then(vpublish).then(vtoNew).then(vsave)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vfollowStep)
      .then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList)
      .then(vstop).then(vtakeover).then(vfollowStep).then(vfollowStep)
      .then(vbackStep).then(vbackStep).then(vbackStep).then(vsliceStep)
  run followBetweenMarkNoteCaseTest =
    followBetweenMarkNote.expect(NoEarlyFollowMail and MovedStandingCopied and MovedNoSilentLoss
      and not(hasCopy(1)) and hasCopy(2))




  action followAged: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vfollowStep).then(vstate(Set("A", "B"))).then(vleave).then(vhours(5))
      .then(vpublishOn("B")).then(vpublish).then(vrsDecide).then(vrsList).then(vstop).then(vhours(70))
      .then(vtakeover).then(vcatchUp).then(vfanAll)
  run followAgedCaseTest = followAged.expect(movedChecks and not(hasCopy(2)) and hasCopy(3))

  run takeoverByNewestListTest = followAged.expect(not(NoEarlyFollowMail) and hasCopy(2))
}

















module wayAWayBack {
  import waFault.*


  type BEnt = { kind: str, sess: str, to: str }


  type BWord = { given: bool, counted: Set[int], cover: Set[str], coverAll: bool, wentTo: str, since: int }
  type B = {
    log: int -> BEnt, last: int,
    fp: int, fanUp: bool,
    box: str -> List[int], hd: str -> int,
    dlv: Set[(int, str)],
    mover: str,
    reads: Set[str],
    hpos: int,
    mayHave: bool,
    ostart: int, op: int,
    endAt: int,
    asks: int, word: BWord,
  }
  var wb: B

  pure val BS = Set("A", "B", "X")
  pure val NOWORD: BWord = { given: false, counted: Set(), cover: Set(), coverAll: false, wentTo: "", since: 0 }
  pure val MAXASKS = 6
  pure def bmax(a: int, b: int): int = if (a > b) a else b
  def bent(p: int): BEnt = wb.log.get(p)

  def entryAt(n: str, q: int): int =
    1.to(q - 1).fold(0, (a, p) => if (p > a and bent(p).sess == n and bent(p).kind != "msg") p else a)
  def kindOf(e: int): str = if (e == 0) "none" else bent(e).kind




  def atEnd(start: str, cur: str, nxt: str): str =
    if (FAULT == "after-end-to-h") nxt else if (FAULT == "after-end-nobody") "" else if (FAULT == "link-before-dead") cur
    else start



  def chainEnd(n: str, q: int): str =
    val e0 = entryAt(n, q)
    val t1 = if (kindOf(e0) == "hand") bent(e0).to else n
    val e1 = entryAt(t1, q)
    val t2 = if (kindOf(e1) == "hand") bent(e1).to else t1
    val e2 = entryAt(t2, q)
    if (kindOf(e0) == "mend") ""
    else if (kindOf(e0) != "hand") n
    else if (kindOf(e1) == "mend") atEnd(n, n, t1)
    else if (kindOf(e1) != "hand") t1
    else if (e1 < e0) n
    else if (kindOf(e2) == "mend") atEnd(n, t1, t2)
    else if (kindOf(e2) != "hand") t2
    else if (e2 < e1) (if (FAULT == "link-before-dead") t1 else n)
    else t2

  def rawNext(n: str, q: int): str = if (kindOf(entryAt(n, q)) == "hand") bent(entryAt(n, q)).to else n
  def reachesTo(n: str, x: str, q: int): bool = n != x and (rawNext(n, q) == x or rawNext(rawNext(n, q), q) == x)
  def lastBefore(n: str, x: str, q: int): str =
    if (n != x and rawNext(n, q) == x) n else if (reachesTo(n, x, q)) rawNext(n, q) else ""


  def reader(y: str): str =
    val r = chainEnd(y, wb.last + 1)
    if (r == "" or r == wb.mover) "" else if (kindOf(entryAt(r, wb.last + 1)) != "list") "" else r
  def copyMsg(bx: str -> List[int], e: BEnt, p: int): str -> List[int] =
    if (e.kind == "msg" and chainEnd(e.sess, p) != "") bx.set(chainEnd(e.sess, p), bx.get(chainEnd(e.sess, p)).append(p))
    else bx
  def unreadIn(y: str): Set[int] = wb.box.get(y).indices().filter(i => i >= wb.hd.get(y)).map(i => wb.box.get(y)[i])
  def unreadOver(ys: Set[str]): Set[int] = ys.fold(Set(), (s, y) => s.union(unreadIn(y)))
  def holders(p: int): Set[str] = BS.filter(y => wb.box.get(y).indices().exists(i => wb.box.get(y)[i] == p))
  def lastFinished(x: str): int = if (wb.hd.get(x) == 0) 0 else wb.box.get(x)[wb.hd.get(x) - 1]

  def signinOver(x: str): int =
    1.to(wb.last).fold(0, (a, p) =>
      if (p > a and bent(p).sess == x and bent(p).kind == "list" and kindOf(entryAt(x, p)) == "hand") p else a)

  action binit: bool = wb' = {
    log: Map(1 -> { kind: "list", sess: "A", to: "" }, 2 -> { kind: "list", sess: "B", to: "" },
      3 -> { kind: "list", sess: "X", to: "" }),
    last: 3, fp: 4, fanUp: true, box: BS.mapBy(s => []), hd: BS.mapBy(s => 0), dlv: Set(), mover: "", reads: Set(),
    hpos: 0, mayHave: false, ostart: -1, op: -1, endAt: -1, asks: 0, word: NOWORD,
  }

  action bappend(e: BEnt): bool =
    val q = wb.last + 1
    val sync = wb.fanUp and wb.fp == q
    wb' = { ...wb, log: wb.log.put(q, e), last: q, fp: if (sync) q + 1 else wb.fp,
      box: if (sync) copyMsg(wb.box, e, q) else wb.box }
  action bfan1: bool = all { wb.fp <= wb.last, wb' = { ...wb, fp: wb.fp + 1, box: copyMsg(wb.box, bent(wb.fp), wb.fp) } }
  action bfanAll: bool = wb' = { ...wb, fp: wb.last + 1, fanUp: true,
    box: range(wb.fp, wb.last + 1).foldl(wb.box, (bx, p) => copyMsg(bx, bent(p), p)) }
  action bfanStop: bool = all { wb.fanUp, wb' = { ...wb, fanUp: false } }
  action bfanUp: bool = all { not(wb.fanUp), wb' = { ...wb, fanUp: true } }
  action bmsg(n: str): bool = bappend({ kind: "msg", sess: n, to: "" })


  action bhand(s: str, h: str): bool = all {
    s != h, s != wb.mover, h != wb.mover,
    kindOf(entryAt(s, wb.last + 1)) == "list", kindOf(entryAt(h, wb.last + 1)) == "list",
    bappend({ kind: "hand", sess: s, to: h }),
  }

  action bsignin(s: str): bool = all {
    s != wb.mover, kindOf(entryAt(s, wb.last + 1)) != "list", bappend({ kind: "list", sess: s, to: "" }),
  }

  action bbackOther(s: str): bool = all {
    s != wb.mover, kindOf(entryAt(s, wb.last + 1)) == "list", bappend({ kind: "mend", sess: s, to: "" }),
  }

  action bread(y: str): bool = all {
    reader(y) != "", wb.hd.get(y) < wb.box.get(y).length(),
    wb' = { ...wb, hd: wb.hd.set(y, wb.hd.get(y) + 1),
      dlv: wb.dlv.union(Set((wb.box.get(y)[wb.hd.get(y)], reader(y)))) },
  }



  action btoolRead(x: str): bool =
    val q = wb.last + 1
    val e = entryAt(x, q)
    val stands = kindOf(e) == "hand"
    val start0 = if (wb.hd.get(x) < wb.box.get(x).length()) lastFinished(x) + 1 else wb.fp
    val si = signinOver(x)
    val waits = stands and FAULT != "old-before-end" and (FAULT != "wait-if-leads" or chainEnd(x, q) != x)
    val st = if (waits) -1 else if (FAULT == "old-from-receipt") start0 else bmax(start0, si)
    all {
      wb.mover == "", kindOf(e) == "list" or stands,
      wb' = { ...wb, mover: x, reads: BS.filter(y => chainEnd(y, q) == x).union(Set(x)), hpos: if (stands) e else 0,
        mayHave: stands or si > 0 or 1.to(wb.last).exists(p => bent(p).kind == "hand" and bent(p).to == x),
        ostart: st, op: st },
    }

  action bend: bool =
    val q = wb.last + 1
    val sync = wb.fanUp and wb.fp == q
    all {
      wb.mover != "", wb.endAt < 0,
      wb' = { ...wb, log: wb.log.put(q, { kind: "mend", sess: wb.mover, to: "" }), last: q,
        fp: if (sync) q + 1 else wb.fp, endAt: q,
        ostart: if (wb.ostart < 0) q else wb.ostart, op: if (wb.ostart < 0) q else wb.op },
    }





  def owedHere(p: int): bool = p < wb.endAt and (bent(p).sess != wb.mover or p < wb.ostart)
  def taken: Set[int] =
    if (FAULT == "own-before-signin")
      unreadOver(wb.reads).filter(p => p < wb.endAt and (bent(p).sess != wb.mover or p < signinOver(wb.mover)))
    else if (FAULT == "count-own-name") unreadOver(wb.reads).filter(p => owedHere(p) and bent(p).sess == wb.mover)
    else if (FAULT == "count-others-only") unreadOver(wb.reads).filter(p => owedHere(p) and bent(p).sess != wb.mover)
    else if (FAULT == "count-own-mailbox")
      wb.reads.fold(Set(), (s, y) => s.union(unreadIn(y).filter(p => owedHere(p) and bent(p).sess == y)))
    else if (FAULT == "count-direct-only")
      unreadOver(wb.reads.filter(y => y == wb.mover or rawNext(y, wb.endAt) == wb.mover)).filter(owedHere)
    else unreadOver(wb.reads).filter(owedHere)





  action bask(can: bool): bool =
    val q = wb.last + 1
    val complete = can and wb.endAt >= 0 and (wb.fp > wb.endAt or FAULT == "count-before-passed")
    val went = if (wb.hpos > 0 and FAULT != "no-went-to") bent(wb.hpos).to else ""
    val since = if (wb.hpos > 0 and FAULT != "no-went-to") wb.hpos else 0
    all {
      wb.mover != "", not(wb.word.given),
      if (not(complete) and can and wb.endAt >= 0 and wb.asks < MAXASKS) wb' = { ...wb, asks: wb.asks + 1 }
      else wb' = { ...wb, asks: wb.asks + 1, word:
        if (FAULT == "no-word") { ...NOWORD, given: true }
        else if (complete) { ...NOWORD, given: true, counted: taken, wentTo: went, since: since }
        else if (FAULT == "no-word-uncounted" or not(wb.mayHave)) { ...NOWORD, given: true }
        else if (FAULT == "uncounted-leads-only")
          { ...NOWORD, given: true, cover: BS.filter(y => reachesTo(y, wb.mover, q)), wentTo: went, since: since }
        else { ...NOWORD, given: true, coverAll: true, wentTo: went, since: since } },
    }


  def oldServes(p: int): bool =
    bent(p).kind == "msg" and (bent(p).sess == wb.mover or (FAULT == "old-other-names" and wb.reads.contains(bent(p).sess)))
  action bold: bool = all {
    wb.op >= 0, wb.op <= wb.last, wb.word.given,
    wb' = { ...wb, op: wb.op + 1, dlv: if (oldServes(wb.op)) wb.dlv.union(Set((wb.op, wb.mover))) else wb.dlv },
  }
  action boldAll: bool = all {
    wb.mover != "",
    wb' = if (wb.op < 0 or not(wb.word.given)) wb else { ...wb, op: wb.last + 1,
      dlv: wb.dlv.union(wb.op.to(wb.last).filter(p => oldServes(p)).map(p => (p, wb.mover))) },
  }


  val NoTwoAgents: bool = wb.dlv.forall(d => wb.dlv.forall(e => d._1 != e._1 or d._2 == e._2))




  def heard(p: int): bool = wb.word.coverAll or wb.word.counted.contains(p) or wb.word.cover.contains(bent(p).sess)
  val WordCovers: bool =
    not(wb.word.given and wb.endAt >= 0 and wb.fp > wb.endAt and wb.ostart >= 0) or and {
      unreadOver(wb.reads).filter(owedHere).forall(heard),
      wb.hpos == 0 or (wb.word.wentTo == bent(wb.hpos).to and wb.word.since == wb.hpos),
    }


  def afterEndChecked(p: int): bool =
    wb.endAt >= 0 and p > wb.endAt and p < wb.fp and bent(p).kind == "msg" and reachesTo(bent(p).sess, wb.mover, p)
  val AfterEndRule3: bool =
    1.to(wb.last).forall(p => not(afterEndChecked(p)) or holders(p) == Set(lastBefore(bent(p).sess, wb.mover, p)))


  val AfterEndOwn: bool = 1.to(wb.last).forall(p => not(afterEndChecked(p)) or holders(p) == Set(bent(p).sess))


  def chainSince(p: int): Set[str] =
    Set(bent(p).sess, rawNext(bent(p).sess, p), rawNext(rawNext(bent(p).sess, p), p)).exclude(Set(wb.mover))
  def backSince(s: str, p: int): bool =
    entryAt(s, wb.last + 1) > p and kindOf(entryAt(s, wb.last + 1)) == "list"
  def reachableAfterEnd(p: int): bool = or {
    not(chainSince(p).exists(s => backSince(s, p))),
    chainSince(p).exists(s => wb.dlv.contains((p, s))),
    holders(p).exists(y => unreadIn(y).contains(p) and chainSince(p).contains(reader(y)) and backSince(reader(y), p)),
  }
  val AfterEndReachable: bool = 1.to(wb.last).forall(p => not(afterEndChecked(p)) or reachableAfterEnd(p))
  val WayBackHolds: bool = NoTwoAgents and WordCovers and AfterEndOwn and AfterEndReachable


  action bhandNoList(s: str, h: str): bool = all {
    s != h, s != wb.mover, h != wb.mover, kindOf(entryAt(s, wb.last + 1)) == "list",
    bappend({ kind: "hand", sess: s, to: h }),
  }


  val handoverBackSeen: bool = wb.hpos > 0 and wb.endAt >= 0 and wb.word.given and wb.fp > wb.endAt
  val countedSeen: bool = wb.word.counted != Set() and wb.fp > wb.endAt
}



module wayAWayBackSim {
  import wayAWayBack.*
  action init = binit
  action step = any {
    all { wb.last < 13, any {
      nondet n = BS.oneOf() bmsg(n),
      nondet s = BS.oneOf() nondet h = BS.oneOf() bhand(s, h),
      nondet s = BS.oneOf() bsignin(s),
      nondet s = BS.oneOf() bbackOther(s),
      bend,
    } },
    nondet x = BS.oneOf() btoolRead(x),
    bfan1, bfanStop, bfanUp,
    nondet y = BS.oneOf() bread(y),
    nondet c = Set(true, false).oneOf() bask(c),
    bold,
    wb' = wb,
  }
}

module wayAWayBackRuns {
  import wayAWayBack.*


  action backWith(x: str, can: bool): bool = btoolRead(x).then(bend).then(bask(can)).then(boldAll)



  action unreadThenHand: bool = binit.then(bmsg("A")).then(bmsg("A")).then(bhand("A", "X"))
  run unreadCountedCaseTest =
    unreadThenHand.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(4, 5))
  run unreadUncountedCaseTest = unreadThenHand.then(backWith("X", false)).expect(WayBackHolds and wb.word.coverAll)

  run readBeforeCaseTest = unreadThenHand.then(bread("A")).then(backWith("X", true))
    .expect(WayBackHolds and wb.word.counted == Set(5) and wb.dlv == Set((4, "X")))

  run nobodyReplacedCaseTest = binit.then(bmsg("A")).then(backWith("X", false))
    .expect(WayBackHolds and wb.word.given and not(wb.word.coverAll) and wb.word.counted == Set())

  run noWordUncountedTest = unreadThenHand.then(backWith("X", false)).expect(not(WordCovers))

  run noWordTest = unreadThenHand.then(backWith("X", true)).expect(not(WordCovers))



  action openedAgain: bool = binit.then(bhand("A", "X")).then(bmsg("A")).then(bmsg("A")).then(bsignin("A"))
  run openedCountedCaseTest = openedAgain.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(5, 6))
  run openedUncountedCaseTest = openedAgain.then(backWith("X", false)).expect(WayBackHolds and wb.word.coverAll)


  run uncountedLeadsOnlyTest = openedAgain.then(backWith("X", false)).expect(not(WordCovers))



  action throughB: bool = binit.then(bhand("A", "B")).then(bmsg("A")).then(bhand("B", "X"))
  run throughBCaseTest = throughB.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(5))

  run countOwnMailboxTest = throughB.then(backWith("X", true)).expect(not(WordCovers))
  run countOwnNameTest = throughB.then(backWith("X", true)).expect(not(WordCovers))


  action olderLink: bool = binit.then(bmsg("A")).then(bhand("A", "B")).then(bhand("B", "X"))
  run olderLinkCaseTest = olderLink.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(4))

  run countDirectOnlyTest = olderLink.then(backWith("X", true)).expect(not(WordCovers))


  action afterEnd: bool = binit.then(bhand("A", "X")).then(backWith("X", true)).then(bmsg("A"))
  run afterEndCaseTest = afterEnd.expect(WayBackHolds and AfterEndOwn and holders(6) == Set("A"))

  run afterEndToHTest = afterEnd.expect(not(AfterEndOwn))
  run afterEndNobodyTest = afterEnd.expect(not(AfterEndOwn))


  action chainAfterEnd: bool =
    binit.then(bhand("A", "B")).then(bhand("B", "X")).then(backWith("X", true)).then(bmsg("A")).then(bmsg("B"))
  run afterEndChainCaseTest = chainAfterEnd.then(bsignin("A"))
    .expect(WayBackHolds and holders(7) == Set("A") and holders(8) == Set("B") and unreadIn("A").contains(7))

  run bSignsInCaseTest = chainAfterEnd.then(bsignin("B")).then(bread("A")).then(bread("B"))
    .expect(WayBackHolds and wb.dlv == Set((7, "B"), (8, "B")))

  run linkBeforeDeadTest = chainAfterEnd.then(bsignin("A"))
    .expect(not(AfterEndOwn) and not(AfterEndReachable) and holders(7) == Set("B"))


  action olderDead: bool = binit.then(bhand("B", "X")).then(bhandNoList("A", "B")).then(bmsg("A"))
  run olderDeadBStartsCaseTest = olderDead.then(bsignin("B")).then(bread("A"))
    .expect(holders(6) == Set("A") and wb.dlv == Set((6, "B")))
  run olderDeadAStartsCaseTest = olderDead.then(bsignin("A")).then(bread("A"))
    .expect(holders(6) == Set("A") and wb.dlv == Set((6, "A")))



  action signinOrder: bool = binit.then(bmsg("A")).then(bread("A")).then(bhand("A", "B")).then(bmsg("A"))
    .then(bread("B")).then(bsignin("A")).then(bmsg("A")).then(backWith("A", true))
  run signinCaseTest =
    signinOrder.expect(WayBackHolds and wb.ostart == 7 and wb.dlv == Set((4, "A"), (6, "B"), (8, "A")))

  run oldFromReceiptTest = signinOrder.expect(not(NoTwoAgents))



  action standsOrder: bool = binit.then(bhand("A", "B")).then(btoolRead("A")).then(bask(false)).then(bmsg("A"))
    .then(bread("B")).then(boldAll).then(bend).then(bmsg("A")).then(boldAll)
  run handoverStandsCaseTest = standsOrder
    .expect(WayBackHolds and wb.dlv == Set((5, "B"), (7, "A")) and wb.word.wentTo == "B" and wb.word.since == 4)

  run oldBeforeEndTest = standsOrder.expect(not(NoTwoAgents))

  action movedOverAgain: bool = binit.then(bhand("A", "B")).then(bbackOther("B")).then(btoolRead("A")).then(bask(false))
    .then(bsignin("B")).then(bmsg("A")).then(bread("B")).then(boldAll).then(bend).then(boldAll)
  run movedOverAgainCaseTest = movedOverAgain.expect(WayBackHolds and wb.dlv == Set((7, "B")))

  run waitIfLeadsTest = movedOverAgain.expect(not(NoTwoAgents))




  action ownBeforeHandover: bool = binit.then(bmsg("A")).then(bmsg("A")).then(bhand("A", "B")).then(backWith("A", true))
  run ownBeforeHandoverCaseTest = ownBeforeHandover.expect(WayBackHolds and wb.word.counted == Set(4, 5)
    and wb.word.wentTo == "B" and wb.word.since == 6 and reader("A") == "")

  run ownBeforeSigninTest = ownBeforeHandover.expect(not(WordCovers))
  run noWentToTest = ownBeforeHandover.expect(not(WordCovers))


  action ownBeforeSignin: bool = binit.then(bmsg("X")).then(bhand("X", "B")).then(bsignin("X")).then(backWith("X", true))
  run ownBeforeSigninCaseTest = ownBeforeSignin.expect(WayBackHolds and wb.ostart == 6 and wb.word.counted == Set(4))

  run countOthersOnlyTest = ownBeforeSignin.expect(not(WordCovers))




  action lagAsk: bool =
    binit.then(bhand("A", "X")).then(bfanStop).then(bmsg("A")).then(btoolRead("X")).then(bend).then(bask(true))
  run countNotKnownCaseTest = lagAsk.then(bfanAll).then(bask(true)).then(boldAll)
    .expect(WayBackHolds and wb.asks == 2 and wb.word.counted == Set(5))
  run countStillNotKnownCaseTest = lagAsk.then(bask(true)).then(bask(true)).then(bask(true)).then(bask(true))
    .then(bask(true)).then(bask(true)).then(bfanAll).expect(WayBackHolds and wb.word.coverAll)

  run countBeforePassedTest = lagAsk.then(bfanAll).expect(not(WordCovers))



  action otherNames: bool = afterEnd.then(boldAll).then(bsignin("A")).then(bread("A"))
  run oldOwnNameCaseTest = otherNames.expect(WayBackHolds and wb.dlv == Set((6, "A")))

  run oldOtherNamesTest = otherNames.expect(not(NoTwoAgents))
}



















module wayAOpenBoth {
  import waFault.*
  type OEnt = { kind: str, sess: str, to: str, num: int }

  type OCopy = { name: str, box: str, dead: bool }



  type ORec = { names: str -> Set[str], closed: str -> bool, looks: Set[(str, str)], marks: str -> Set[str],
    own: str -> Set[str] }
  type OB = {
    log: int -> OEnt, last: int, base: int,
    fp: int,
    live: str -> bool,
    copies: int -> OCopy,
    lib: Set[(int, str)], open: Set[(int, str)], done: Set[(int, str)],
    conf: Set[int],
    dlv: Set[(int, str, str)],
    told: Set[int],
    words: Set[(str, int, int)],
    openAtChange: Set[(int, str)],
    lateTurn: Set[(int, str)],
    finAt: (str, str) -> int,
    prof: str,
    rec: ORec,
    procSt: (str, str) -> str, procRead: (str, str) -> int,
    ren: str -> int,
    recAt: int -> ORec,
    restored: bool,
    cut: int,
    tail: int -> OEnt,

    lookVer: (str, str) -> int,
    procVer: (str, str) -> int,
    procPre: (str, str) -> bool,
    procVia: (str, str) -> bool,
    retryHands: Set[int],
    mv: int -> (str, str, str, int),
    notices: Set[(str, str, str, bool)],
    took: Set[str],
    procAt: (str, str) -> int,
    procSnap: (str, str) -> (Set[str], bool),
    limit: Set[(str, str)],
    pend: Set[(str, str)],
    badRead: Set[(int, str)],
    badWrite: Set[(str, str)],
    pages: Set[(int, str, bool)],
    resigned: Set[(str, str, int)],



    lk: str -> List[str], lkFormer: str -> bool, lkVer: str -> int,
    gone5: Set[str],
    unf: str -> Set[str], unfVer: str -> int,
    hb: str -> (int, Set[str]),
    le: str -> (str, str, int),
    lateRun: str -> int, lateMax: int,
    lateNames: Set[str],
    nwRun: str -> int, nwMax: int,
  }
  var o: OB


  pure val OS = Set("A", "B", "C", "D")


  pure val APPEND = 5
  pure val NOENT: OEnt = { kind: "none", sess: "", to: "", num: 0 }
  pure def omax(a: int, b: int): int = if (a > b) a else b
  pure def lastOf(x: OB, s: str, q: int): int =
    1.to(q - 1).fold(0, (a, p) => if (p > a and x.log.get(p).sess == s and x.log.get(p).kind != "msg") p else a)
  pure def kindAt(x: OB, e: int): str = if (e == 0) "none" else x.log.get(e).kind
  pure def numAt(x: OB, e: int): int = if (e == 0) 0 else x.log.get(e).num
  pure def toAt(x: OB, e: int, n: str): str = if (kindAt(x, e) == "hand") x.log.get(e).to else n

  pure def deadLink(x: OB, e: int, f: int): bool =
    kindAt(x, f) == "mend" or (kindAt(x, f) == "hand" and numAt(x, f) < numAt(x, e))
  pure def deadBox(n: str, prev: str): str = if (FAULT == "link-before-dead") prev else n



  type OWalk = { box: str, end: str, dead: bool, hands: int, own: int }
  pure def walk(x: OB, n: str, q: int): OWalk =
    val e0 = lastOf(x, n, q)
    val t1 = toAt(x, e0, n)
    val e1 = lastOf(x, t1, q)
    val t2 = toAt(x, e1, t1)
    val e2 = lastOf(x, t2, q)
    val t3 = toAt(x, e2, t2)
    val e3 = lastOf(x, t3, q)
    val h2 = omax(e0, e1)
    val h3 = omax(h2, e2)
    if (kindAt(x, e0) == "mend") { box: "old", end: "", dead: false, hands: 0, own: 0 }
    else if (kindAt(x, e0) != "hand") { box: n, end: n, dead: false, hands: 0, own: 0 }
    else if (deadLink(x, e0, e1)) { box: deadBox(n, n), end: "", dead: true, hands: e0, own: e0 }
    else if (kindAt(x, e1) != "hand") { box: t1, end: t1, dead: false, hands: e0, own: e0 }
    else if (deadLink(x, e1, e2)) { box: deadBox(n, t1), end: "", dead: true, hands: h2, own: e0 }
    else if (kindAt(x, e2) != "hand") { box: t2, end: t2, dead: false, hands: h2, own: e0 }
    else if (deadLink(x, e2, e3)) { box: deadBox(n, t2), end: "", dead: true, hands: h3, own: e0 }
    else if (kindAt(x, e3) != "hand") { box: t3, end: t3, dead: false, hands: h3, own: e0 }
    else { box: n, end: "", dead: true, hands: h3, own: e0 }

  pure def viaMend(x: OB, n: str): bool =
    val e0 = lastOf(x, n, x.last + 1)
    val t1 = toAt(x, e0, n)
    val e1 = lastOf(x, t1, x.last + 1)
    val t2 = toAt(x, e1, t1)
    val e2 = lastOf(x, t2, x.last + 1)
    val e3 = lastOf(x, toAt(x, e2, t2), x.last + 1)
    Set(e0, e1, e2, e3).exists(e => kindAt(x, e) == "mend")
  pure def isReader(x: OB, s: str): bool =
    OS.contains(s) and x.live.get(s) and kindAt(x, lastOf(x, s, x.last + 1)) == "list"


  pure def readerOf(x: OB, y: str): str =
    val e = walk(x, y, x.last + 1).end
    if (isReader(x, e) and (e == y or x.rec.names.get(e).contains(y))) e else ""

  pure def signinOf(x: OB, r: str): int = 1.to(x.last).fold(0, (a, p) =>
    if (p > a and x.log.get(p).sess == r and x.log.get(p).kind == "list" and x.log.get(p).num == p) p else a)

  pure def newest(x: OB, y: str, r: str): int =
    val w = walk(x, y, x.last + 1)
    val signin = signinOf(x, r)
    if (FAULT == "finished-kept") w.hands
    else if (FAULT == "later-link-ignored") omax(w.own, signin)
    else omax(w.hands, signin)
  pure def finished(x: OB, r: str, y: str): bool = x.finAt.get((r, y)) == newest(x, y, r)
  pure def handOf(x: OB, r: str): int =
    1.to(x.last).fold(0, (a, h) => if (h > a and x.log.get(h).kind == "hand" and x.log.get(h).sess == r) h else a)
  pure def ownReach(x: OB, r: str, p: int): bool = FAULT != "handover-only" or handOf(x, r) == 0 or p <= handOf(x, r)
  pure def held(x: OB, p: int): bool = OS.exists(r => x.lib.contains((p, r)) or x.open.contains((p, r)))
  pure def handledBy(x: OB, p: int, r: str): bool =
    x.lib.contains((p, r)) or x.open.contains((p, r)) or x.done.contains((p, r))



  pure def judged(x: OB, r: str, p: int): bool =
    val c = x.copies.get(p)
    if (FAULT == "read-named-mail") readerOf(x, c.box) == r or (isReader(x, r) and x.rec.names.get(r).contains(c.name))
    else if (FAULT == "judge-by-names") isReader(x, r) and (r == c.box or x.rec.names.get(r).contains(c.box))
    else readerOf(x, c.box) == r

  pure def rightReader(x: OB, r: str, p: int): bool =
    val b = x.copies.get(p).box
    r == b or (x.live.get(r) and walk(x, b, x.last + 1).end == r)

  pure def canRead(x: OB, r: str, p: int): bool =
    val c = x.copies.get(p)
    and {
      c.box != "old", r != "", judged(x, r, p), not(handledBy(x, p, r)),
      if (c.box == r) ownReach(x, r, p)
      else if (listOn(x)) x.unf.get(r).contains(c.box) and not(x.conf.contains(p))
      else (not(finished(x, r, c.box)) and not(x.conf.contains(p))),
    }
  pure def reached(x: OB, p: int): bool = OS.exists(a => x.dlv.contains((p, a, "turn")))


  pure def target(x: OB, p: int): str =
    val c = x.copies.get(p)
    if (c.box == "old") "" else if (c.dead) readerOf(x, c.name) else readerOf(x, c.box)




  pure def ledThrough(x: OB, n: str, s: str, q: int): bool =
    val e0 = lastOf(x, n, q)
    val t1 = toAt(x, e0, n)
    val e1 = lastOf(x, t1, q)
    val t2 = toAt(x, e1, t1)
    val e2 = lastOf(x, t2, q)
    kindAt(x, e0) == "hand" and (t1 == s or (kindAt(x, e1) == "hand" and (t2 == s
      or (kindAt(x, e2) == "hand" and toAt(x, e2, t2) == s))))

  pure val WORDLESS = Set("word-copies-at-signin", "link-before-dead", "handover-only")
  pure def toldOf(x: OB, p: int): bool =
    val n = x.copies.get(p).name
    x.told.contains(p) or (not(WORDLESS.contains(FAULT)) and x.words.exists(w => w._2 < p and p < w._3
      and (n == w._1 or (FAULT != "word-own-only" and ledThrough(x, n, w._1, p)))))
  pure def stranded(x: OB, p: int): bool = and {
    target(x, p) != "", not(reached(x, p)), not(held(x, p)), not(toldOf(x, p)), not(canRead(x, target(x, p), p)),
  }



  pure def changed(x: OB, y: OB): OB = { ...y, openAtChange: y.openAtChange.union(x.lib.union(x.open)
    .union(x.pages.map(t => (t._1, t._2))).filter(t =>
    readerOf(x, x.copies.get(t._1).box) == t._2 and readerOf(y, y.copies.get(t._1).box) != t._2)) }
  pure def appended(x: OB, e: OEnt): OB = { ...x, log: x.log.put(x.last + 1, { ...e, num: x.last + 1 }), last: x.last + 1 }
  pure def roomFor(x: OB): bool = x.last < x.base + APPEND

  pure def countOf(x: OB, k: str, s: str): int = (x.base + 1).to(x.last)
    .filter(p => x.log.get(p).kind == k and x.log.get(p).sess == s and x.log.get(p).num == p).size()
  pure def lst(s: str): OEnt = { kind: "list", sess: s, to: "", num: 0 }
  pure def hnd(s: str, t: str): OEnt = { kind: "hand", sess: s, to: t, num: 0 }
  pure val PAIRS = Set(("B", "A"), ("C", "B"))


  pure def heldD(x: OB): bool = Set("pmhD", "pmhDC", "plD").contains(x.prof)
  pure def pairsOf(x: OB): Set[(str, str)] =
    if (heldD(x)) Set(("B", "A"), ("C", "B"), ("D", "C"), ("C", "A"), ("D", "B")) else PAIRS
  pure def splitOn(x: OB): bool =
    Set("wayC", "wayRetry", "wayAll", "pm", "pmD", "pmh", "pmhD", "pmhDC", "plD").contains(x.prof)





  pure def varOn(x: OB): bool = Set("pm", "pmD", "pmh", "pmhD", "pmhDC").contains(x.prof)







  pure def heldOn(x: OB): bool = Set("pmh", "pmhD", "pmhDC").contains(x.prof)
  pure val NOMV = ("", "", "", 0)
  pure def addLook(x: OB, k: (str, str)): OB =
    { ...x, rec: { ...x.rec, looks: x.rec.looks.union(Set(k)) }, lookVer: x.lookVer.set(k, x.lookVer.get(k) + 1) }

  pure def delLook(x: OB, k: (str, str), v: int): OB =
    if (FAULT == "unversioned-delete" or x.lookVer.get(k) == v) { ...x, rec: { ...x.rec, looks: x.rec.looks.exclude(Set(k)) } }
    else x
  pure def renewOn(x: OB): bool = Set("wayRenew", "wayAll").contains(x.prof)
  pure def restoreOn(x: OB): bool = Set("wayRestore", "wayAll").contains(x.prof)

  pure def withRec(x: OB, r: ORec): OB = { ...x, rec: r, recAt: if (restoreOn(x)) x.recAt.put(x.last, r) else x.recAt }


  pure def noted(r: ORec, t: str, s: str): ORec =
    { ...r, names: r.names.set(t, r.names.get(t).union(Set(s)).union(r.names.get(s))),
      marks: r.marks.set(t, r.marks.get(t).exclude(Set(s)).union(r.marks.get(s).exclude(r.names.get(t)))),
      own: r.own.set(t, r.own.get(t).union(Set(s))) }

  pure def olderAt(x: OB, s: str): bool =
    val e = lastOf(x, s, x.last + 1)
    val f = lastOf(x, toAt(x, e, s), x.last + 1)
    kindAt(x, e) == "hand" and kindAt(x, f) == "hand" and numAt(x, f) < numAt(x, e)


  pure def orphan(x: OB, p: int): bool =
    val c = x.copies.get(p)
    and {
      c.box != "old", not(reached(x, p)), not(toldOf(x, p)), walk(x, c.name, x.last + 1).dead,
      OS.exists(r => isReader(x, r) and x.rec.names.get(r).contains(c.name)),
    }
  pure def procIdle(x: OB): bool = tuples(OS, OS).forall(t => x.procSt.get(t) == "idle") and Set(1, 2).forall(r => x.mv.get(r) == NOMV)




  pure def waits(x: OB, l: (str, str)): bool =
    val e = walk(x, l._2, x.last + 1).end
    x.live.get(l._2) or (e != "" and e != l._2 and e != l._1 and x.live.get(e) and x.rec.names.get(l._1).contains(e)
      and x.rec.looks.contains((l._1, e)))
  pure def activeLooks(x: OB): Set[(str, str)] = x.rec.looks.filter(l => not(waits(x, l)))
  pure def quiet(x: OB): bool = if (listOn(x)) quietL(x) else activeLooks(x) == Set() and procIdle(x)
  pure def replacedName(x: OB, n: str): bool = x.rec.closed.get(n) or kindAt(x, lastOf(x, n, x.last + 1)) == "hand"







  pure def replacerGets(x: OB, n: str, nowhere: bool): bool =
    val e = walk(x, n, x.last + 1).end
    e == n or (e != "" and not(x.live.get(e)) and x.rec.names.get(e).contains(n)) or (nowhere and e == "")
  pure def gonePlace(x: OB, n: str): bool =
    val e = walk(x, n, x.last + 1).end
    and {
      e != "", not(x.live.get(e)), e == n or x.rec.names.get(e).contains(n),
      not(OS.exists(h => x.live.get(h) and x.rec.names.get(h).contains(n) and not(x.rec.marks.get(h).contains(n)))),
    }


  pure def placedBy(x: OB, p: int, k: int): bool =
    val c = x.copies.get(p)
    val r = readerOf(x, c.box)
    or {
      reached(x, p), toldOf(x, p), held(x, p), r != "" and canRead(x, r, p),
      if (k == 2) gonePlace(x, c.name) or (listOn(x) and not(c.dead) and waitsReturn(x, c.box))
      else not(OS.exists(h => x.live.get(h) and x.rec.names.get(h).contains(c.name))) and (k == 0 or replacerGets(x, c.name, true)),
    }
  pure def placed(x: OB, p: int): bool = placedBy(x, p, 0)
  pure def holdsOK(x: OB, s: str): bool =
    OS.forall(r => not(x.live.get(r) and x.rec.names.get(r).contains(s)) or walk(x, s, x.last + 1).end == r)

  pure def passOk(x: OB, t: str, s: str): bool =
    val u = walk(x, t, x.last + 1).end
    or {
      not(x.rec.closed.get(t)) and kindAt(x, lastOf(x, t, x.last + 1)) == "list" and not(x.live.get(s))
        and Set("list", "hand").contains(kindAt(x, lastOf(x, s, x.last + 1))),
      FAULT != "replaced-left-alone" and kindAt(x, lastOf(x, t, x.last + 1)) == "hand" and isReader(x, u),
    }

  pure def ostart(p: str, es: List[OEnt], live: str -> bool, r: ORec): OB = {
    log: 1.to(es.length()).mapBy(q => { ...es[q - 1], num: q }), last: es.length(), base: es.length(),
    fp: es.length(), live: live, copies: Map(), lib: Set(), open: Set(), done: Set(), conf: Set(), dlv: Set(),
    told: Set(), words: Set(), openAtChange: Set(), lateTurn: Set(), finAt: tuples(OS, OS).mapBy(t => -1), prof: p, rec: r,
    procSt: tuples(OS, OS).mapBy(t => "idle"), procRead: tuples(OS, OS).mapBy(t => -1), ren: OS.mapBy(s => -1),
    recAt: Map(es.length() -> r), restored: false, cut: 0, tail: Map(), lookVer: tuples(OS, OS).mapBy(t => 0),
    procVer: tuples(OS, OS).mapBy(t => 0), procPre: tuples(OS, OS).mapBy(t => false),
    procVia: tuples(OS, OS).mapBy(t => false), retryHands: Set(), mv: Map(1 -> NOMV, 2 -> NOMV), notices: Set(),
    took: Set(), procAt: tuples(OS, OS).mapBy(t => 0), procSnap: tuples(OS, OS).mapBy(t => (Set(), false)), limit: Set(),
    pend: Set(), badRead: Set(), badWrite: Set(), pages: Set(), resigned: Set(),
    lk: OS.mapBy(s => []), lkFormer: OS.mapBy(s => false), lkVer: OS.mapBy(s => 0), gone5: Set(),
    unf: OS.mapBy(s => Set()), unfVer: OS.mapBy(s => 0), hb: OS.mapBy(s => (-1, Set())), le: OS.mapBy(s => ("", "", 0)),
    lateRun: OS.mapBy(s => 0), lateMax: 0, lateNames: Set(), nwRun: OS.mapBy(s => 0), nwMax: 0,
  }


  pure val REPLACED: ORec = { names: Map("A" -> Set(), "B" -> Set("A"), "C" -> Set("B", "A"), "D" -> Set()),
    closed: Map("A" -> true, "B" -> true, "C" -> false, "D" -> false), looks: Set(), marks: OS.mapBy(s => Set()),
    own: Map("A" -> Set(), "B" -> Set("A"), "C" -> Set("B"), "D" -> Set()) }
  action oinitWith(older: bool): bool = o' = ostart(if (older) "older" else "chain",
    if (older) [lst("A"), lst("B"), lst("C"), hnd("B", "C"), hnd("A", "B")]
    else [lst("A"), lst("B"), lst("C"), hnd("A", "B"), hnd("B", "C")],
    Map("A" -> false, "B" -> false, "C" -> true, "D" -> false), REPLACED)
  action oinit: bool = nondet older = Set(true, false).oneOf() oinitWith(older)

  pure val NOREC: ORec = { names: OS.mapBy(s => Set()), closed: OS.mapBy(s => false), looks: Set(), marks: OS.mapBy(s => Set()),
    own: OS.mapBy(s => Set()) }
  action oinitWay(p: str): bool = o' = ostart(p, [lst("A"), lst("B"), lst("C")],
    Map("A" -> false, "B" -> true, "C" -> true, "D" -> false), NOREC)


  pure def heldStart(p: str, chain: bool): OB = if (chain)
      ostart(p, [lst("A"), lst("B"), lst("C"), lst("D"), hnd("A", "B"), hnd("B", "C")],
        Map("A" -> false, "B" -> false, "C" -> true, "D" -> true), REPLACED)
    else ostart(p, [lst("A"), lst("B"), lst("C"), lst("D")],
      Map("A" -> false, "B" -> true, "C" -> true, "D" -> true), NOREC)
  action oinitHeldP(p: str, chain: bool): bool = o' = heldStart(p, chain)
  action oinitHeld(chain: bool): bool = oinitHeldP("pmhD", chain)
  action oinitHeldD: bool = nondet chain = Set(true, false).oneOf() oinitHeld(chain)


  pure def listStart(x: OB): OB = { ...x, unf: OS.mapBy(s => if (x.live.get(s)) x.rec.names.get(s) else Set()) }
  action oinitListP(chain: bool): bool = o' = listStart(heldStart("plD", chain))
  action oinitList: bool = nondet chain = Set(true, false).oneOf() oinitListP(chain)


  action oinitNoRecord: bool = o' = { ...ostart("plD", [lst("A"), lst("B"), lst("C"), lst("D"),
      { kind: "msg", sess: "A", to: "", num: 0 }, hnd("A", "B")],
      Map("A" -> false, "B" -> true, "C" -> true, "D" -> true), { ...NOREC, closed: NOREC.closed.set("A", true) }),
    fp: 4, lk: OS.mapBy(s => if (s == "A") ["B"] else []), lkVer: OS.mapBy(s => if (s == "A") 1 else 0) }

  action omsg(n: str): bool = all {
    roomFor(o), n != "C", n != "D", 1.to(o.last).forall(p => not(o.log.get(p).kind == "msg" and o.log.get(p).sess == n)),
    o' = appended(o, { kind: "msg", sess: n, to: "", num: 0 }),
  }





  pure def signedIn(x: OB, s: str): OB =
    val over = kindAt(x, lastOf(x, s, x.last + 1)) == "hand"
    val f = walk(x, s, x.last + 1).end
    val y0 = appended({ ...x, live: x.live.set(s, true) }, lst(s))
    val y1 = if (varOn(x) and over and f != "" and f != s) addLook(y0, (f, s)) else y0
    val y = if (listOn(x)) listSignin(y1, s, f, over) else y1
    val went = y.copies.keys().filter(p => y.copies.get(p).name == s and not(y.copies.get(p).dead) and y.copies.get(p).box != s)
    changed(x, withRec({ ...y, told: if (over) y.told.union(went) else y.told,
      resigned: if ((varOn(x) or listOn(x)) and over and f != "" and f != s) y.resigned.union(Set((s, f, x.last + 1)))
        else y.resigned,
      words: if (over) y.words.union(Set((s, lastOf(x, s, x.last + 1), x.last + 1))) else y.words,
      lateNames: Set(), lateRun: OS.mapBy(n => 0) },
      { ...y.rec, closed: y.rec.closed.set(s, false) }))
  action osignin(s: str): bool = all {
    roomFor(o), s != "D", countOf(o, "list", s) < (if (s == "B" or (s == "C" and o.prof == "pmhDC")) 2 else 1),
    not(o.live.get(s)) or kindAt(o, lastOf(o, s, o.last + 1)) == "mend",
    o' = signedIn(o, s),
  }


  action oback(s: str): bool =
    val y = appended(o, { kind: "mend", sess: s, to: "", num: 0 })
    val unread = o.copies.keys().filter(p => readerOf(o, o.copies.get(p).box) == s and not(reached(o, p)))
    all {
      roomFor(o), s != "A", countOf(o, "mend", s) < 1, isReader(o, s),
      o' = changed(o, { ...y, told: y.told.union(unread) }),
    }


  action oend(s: str): bool = all {
    s != "D" or heldD(o), s != "C" or heldD(o), o.live.get(s),
    o' = changed(o, { ...o, live: o.live.set(s, false), lib: o.lib.filter(t => t._2 != s),
      pages: o.pages.filter(t => t._2 != s), lateNames: Set(), lateRun: OS.mapBy(n => 0) }),
  }


  action otake(t: str, s: str): bool = all {
    not(splitOn(o)), roomFor(o), PAIRS.contains((t, s)), countOf(o, "hand", s) < 1,
    (t, s) == ("C", "B") or not(Set("chain", "older").contains(o.prof)),
    not(o.live.get(s)), kindAt(o, lastOf(o, s, o.last + 1)) == "list", isReader(o, t),
    o' = changed(o, withRec({ ...appended(o, hnd(s, t)), badWrite: if (badW(o, t, s)) o.badWrite.union(Set((t, s))) else o.badWrite,
        resigned: o.resigned.filter(r => r._1 != s or not(takenAbove(appended(o, hnd(s, t)), s, r._3))) },
      { ...noted(o.rec, t, s), closed: o.rec.closed.set(s, true) })),
  }




  action tStart(t: str, s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    val y = addLook(o, (t, s))
    all {
      splitOn(o), not(listOn(o)), pairsOf(o).contains((t, s)), o.procSt.get((t, s)) == "idle",
      not(o.rec.looks.contains((t, s))),
      not(o.live.get(s)),


      if (varOn(o)) and {
        kindAt(o, lastOf(o, t, o.last + 1)) == "list", Set("list", "hand").contains(kindAt(o, e)),
        walk(o, s, o.last + 1).end != t,
      } else and { isReader(o, t), kindAt(o, e) == "list", countOf(o, "hand", s) < 1 },
      o' = withRec({ ...y, procSt: o.procSt.set((t, s), "closed"), procRead: o.procRead.set((t, s), e),
          procVia: o.procVia.set((t, s), false), procVer: o.procVer.set((t, s), y.lookVer.get((t, s))) },
        { ...y.rec, closed: o.rec.closed.set(s, true) }),
    }


  action tNote(t: str, s: str): bool =
    val refused = o.rec.closed.get(t) and not(o.rec.names.get(t).contains(s))
    all {
      o.procSt.get((t, s)) == "closed", varOn(o) or not(refused),
      o' = if (refused) { ...o, procSt: o.procSt.set((t, s), "idle") }
        else withRec({ ...o, procSt: o.procSt.set((t, s), "noted"), procPre: if (FAULT == "chain-before-write")
          o.procPre.set((t, s), kindAt(o, lastOf(o, t, o.last + 1)) == "list") else o.procPre }, noted(o.rec, t, s)),
    }







  action tHeld(t: str, s: str): bool =
    val end = walk(o, s, o.last + 1).end
    val other = end != "" and end != s and end != t
    val named = o.rec.names.get(t).contains(end) and FAULT != "out-whatever"
    val y = { ...o, procSt: o.procSt.set((t, s), "idle") }
    all {
      heldOn(o), o.procSt.get((t, s)) == "noted",
      o' = if (end == t) delLook(y, (t, s), o.procVer.get((t, s)))
        else if (other and FAULT == "write-over-live" and o.live.get(end))
          { ...o, procSt: o.procSt.set((t, s), "checked"), procAt: o.procAt.set((t, s), o.last) }
        else if (other and named) (if (FAULT == "done-while-named") delLook(y, (t, s), o.procVer.get((t, s))) else y)
        else if (other) { ...o, procSt: o.procSt.set((t, s), "out"),
          procSnap: o.procSnap.set((t, s), (o.rec.names.get(t), o.rec.closed.get(t))) }
        else if (end == "" and FAULT == "older-left") delLook(y, (t, s), o.procVer.get((t, s)))
        else { ...o, procSt: o.procSt.set((t, s), "checked"), procAt: o.procAt.set((t, s), o.last) },
    }





  action tOut(t: str, s: str): bool =
    val end = walk(o, s, o.last + 1).end
    val same = o.procSnap.get((t, s)) == (o.rec.names.get(t), o.rec.closed.get(t))
    val y = { ...o, procSt: o.procSt.set((t, s), "idle"), procSnap: o.procSnap.set((t, s), (Set(), false)) }
    val left = o.rec.names.get(t).exclude(Set(s))
    val own = o.rec.own.get(t).exclude(Set(s))
    val also = own.union(own.map(m => o.rec.names.get(m)).flatten())
    val mk = if (FAULT == "out-unanswered") o.rec.marks.get(t).exclude(Set(s))
      else o.rec.marks.get(t).exclude(Set(s)).union(o.rec.names.get(s).intersect(left).exclude(also))
    all {
      o.procSt.get((t, s)) == "out",
      o' = if (same) delLook(withRec({ ...y, notices: o.notices.union(Set((t, s, end, end != "" and o.live.get(end)))) },
          { ...o.rec, names: o.rec.names.set(t, left), marks: o.rec.marks.set(t, mk), own: o.rec.own.set(t, own) }),
          (t, s), o.procVer.get((t, s)))
        else y,
    }

  action obeat(r: str, n: str): bool =
    val end = walk(o, n, o.last + 1).end
    all {
      o.pend.contains((r, n)), o.live.get(r),
      o' = { ...o, pend: o.pend.exclude(Set((r, n))), notices: o.notices.union(Set((r, n, end, end != "" and o.live.get(end)))) },
    }



  action tWrite(t: str, s: str): bool =
    val ok = lastOf(o, s, o.last + 1) == o.procRead.get((t, s))
    val doneNow = not(varOn(o)) or FAULT == "done-at-write"
    val w0 = { ...appended(o, hnd(s, t)), procSt: o.procSt.set((t, s), if (doneNow) "idle" else "written"),
      retryHands: if (o.procVia.get((t, s))) o.retryHands.union(Set(o.last + 1)) else o.retryHands,
      badWrite: if (badW(o, t, s)) o.badWrite.union(Set((t, s))) else o.badWrite,
      resigned: o.resigned.filter(r => r._1 != s or not(takenAbove(appended(o, hnd(s, t)), s, r._3))) }
    val w1 = { ...w0, procAt: o.procAt.set((t, s), 0) }
    val w = if (heldOn(o)) p3Take(o, w1, o.procAt.get((t, s))) else { ...w1, took: o.took.union(tookFrom(o, w0)) }
    all {
      o.procSt.get((t, s)) == (if (heldOn(o)) "checked" else "noted"), roomFor(o) or not(ok),
      o' = if (ok) changed(o, if (doneNow) withRec(w, { ...o.rec, looks: o.rec.looks.exclude(Set((t, s))) }) else w)
        else { ...o, procSt: o.procSt.set((t, s), "idle"), procAt: o.procAt.set((t, s), 0) },
    }









  action tCheck(t: str, s: str): bool =
    val end = walk(o, s, o.last + 1).end
    val done = if (FAULT == "chain-before-write") o.procPre.get((t, s))
      else if (heldOn(o)) (if (FAULT == "own-list-ends-look") end != "" else takenAbove(o, s, 0))
      else if (FAULT == "done-anybody") end != "" else end == t
    val y = { ...o, procSt: o.procSt.set((t, s), "idle") }
    all {
      varOn(o), o.procSt.get((t, s)) == "written",
      o' = if (done and heldOn(o)) { ...o, procSt: o.procSt.set((t, s), "judged") }
        else if (done) delLook(y, (t, s), o.procVer.get((t, s))) else y,
    }
  action tDelete(t: str, s: str): bool = all {
    o.procSt.get((t, s)) == "judged",
    o' = delLook({ ...o, procSt: o.procSt.set((t, s), "idle") }, (t, s), o.procVer.get((t, s))),
  }

  action tRetry(t: str, s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    all {
      Set("wayRetry", "wayAll").contains(o.prof), o.rec.looks.contains((t, s)), o.procSt.get((t, s)) == "idle",
      not(o.live.get(s)), kindAt(o, e) == "list",
      o' = { ...o, procSt: o.procSt.set((t, s), "closed"), procRead: o.procRead.set((t, s), e),
        procVia: o.procVia.set((t, s), true) },
    }

  action tStop(t: str, s: str): bool = all {
    varOn(o) or listOn(o) or Set("wayRetry", "wayAll").contains(o.prof), o.procSt.get((t, s)) != "idle",
    o' = { ...o, procSt: o.procSt.set((t, s), "idle"), procAt: o.procAt.set((t, s), 0),
      procSnap: o.procSnap.set((t, s), (Set(), false)) },
  }

  action pStart(t: str, s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    all {
      varOn(o), o.rec.looks.contains((t, s)), o.procSt.get((t, s)) == "idle", not(o.rec.closed.get(t)),
      kindAt(o, lastOf(o, t, o.last + 1)) == "list", not(o.live.get(s)), Set("list", "hand").contains(kindAt(o, e)),
      o' = { ...o, procSt: o.procSt.set((t, s), "closed"), procRead: o.procRead.set((t, s), e),
        procVia: o.procVia.set((t, s), true), procVer: o.procVer.set((t, s), o.lookVer.get((t, s))) },
    }



  action pMove1(r: int, t: str, s: str): bool =
    val u = walk(o, t, o.last + 1).end
    val v = o.lookVer.get((t, s))
    val y = if (FAULT == "delete-before-write") delLook(o, (t, s), v) else addLook(o, (u, s))
    all {
      varOn(o), FAULT != "replaced-left-alone", o.mv.get(r) == NOMV, o.rec.looks.contains((t, s)),
      kindAt(o, lastOf(o, t, o.last + 1)) == "hand", isReader(o, u),
      o' = { ...y, mv: o.mv.set(r, (t, u, s, v)) },
    }
  action pMove2(r: int): bool =
    val m = o.mv.get(r)
    val y = if (FAULT == "delete-before-write") addLook(o, (m._2, m._3)) else delLook(o, (m._1, m._3), m._4)
    all { m != NOMV, o' = { ...y, mv: o.mv.set(r, NOMV) } }
  action mStop(r: int): bool = all { o.mv.get(r) != NOMV, o' = { ...o, mv: o.mv.set(r, NOMV) } }



  action renRead(s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    all {
      renewOn(o), o.ren.get(s) < 0,
      kindAt(o, e) == "list" or (kindAt(o, e) == "hand" and isReader(o, walk(o, s, o.last + 1).end)),
      o' = { ...o, ren: o.ren.set(s, e) },
    }
  action renWrite(s: str): bool =
    val e = o.ren.get(s)
    val ok = e > 0 and lastOf(o, s, o.last + 1) == e
    val again = if (e <= 0) NOENT else if (FAULT == "renewal-new-number") { ...o.log.get(e), num: o.last + 1 }
      else o.log.get(e)
    all {
      e > 0, roomFor(o) or not(ok),
      o' = if (ok) changed(o, { ...o, log: o.log.put(o.last + 1, again), last: o.last + 1, ren: o.ren.set(s, -1) })
        else { ...o, ren: o.ren.set(s, -1) },
    }



  action orestore(k: int, j: int): bool = all {
    restoreOn(o), not(o.restored), 1.to(o.last).forall(p => o.log.get(p).kind != "msg"), o.recAt.keys().contains(j),
    3 <= k, k <= o.last,
    o' = changed(o, { ...o, log: 1.to(k).mapBy(p => o.log.get(p)), last: k, fp: if (o.fp < k) o.fp else k,
      rec: o.recAt.get(j), procSt: tuples(OS, OS).mapBy(t => "idle"), procRead: tuples(OS, OS).mapBy(t => -1),
      ren: OS.mapBy(s => -1), restored: true }),
  }





  pure def byFirst(es: List[OEnt]): List[OEnt] =
    range(1, es.foldl(0, (a, e) => omax(a, e.num)) + 1).foldl([], (l, n) => l.concat(es.select(e => e.num == n)))
  pure def writtenBack(x: OB, es: List[OEnt], end: int): OB =
    val order = if (FAULT == "writeback-order") byFirst(es).foldl([], (l, e) => [e].concat(l)) else byFirst(es)
    order.foldl(x, (y, e) => if (FAULT == "writeback-keeps-number" or (e.kind != "list" and e.num <= end))
      { ...y, log: y.log.put(y.last + 1, e), last: y.last + 1 } else appended(y, e))






  pure def newestOf(x: OB, s: str): int = lastOf(x, s, x.last + 1)
  action ologLoss: bool =
    val es = OS.filter(s => newestOf(o, s) > 0).fold([], (l, s) => l.append(o.log.get(newestOf(o, s))))
    all {
      not(o.restored), o.cut == 0, o.fp == o.last, procIdle(o), o.last + es.length() <= o.base + APPEND,
      o' = changed(o, { ...writtenBack(o, es, o.last), restored: true }),
    }




  action olose(k: int): bool = all {
    not(o.restored), o.cut == 0, o.fp == o.last, procIdle(o), 3 <= k, k < o.last,
    (k + 1).to(o.last).forall(p => o.log.get(p).kind != "msg"),
    o' = changed(o, { ...o, log: 1.to(k).mapBy(p => o.log.get(p)), last: k, fp: k, cut: k,
      tail: (k + 1).to(o.last).mapBy(p => o.log.get(p)) }),
  }


  action owriteBack: bool =
    val lostOf = OS.filter(s => o.tail.keys().exists(p => o.tail.get(p).sess == s)
      and (o.cut + 1).to(o.last).forall(p => o.log.get(p).sess != s or o.log.get(p).kind == "msg"))
    val es = if (FAULT == "writeback-left-out") [] else lostOf.fold([], (l, s) =>
      l.append(o.tail.get(o.tail.keys().filter(p => o.tail.get(p).sess == s).fold(0, (a, p) => omax(a, p)))))
    all {
      o.cut > 0, not(o.restored), procIdle(o), o.last + es.length() <= o.base + APPEND,
      o' = changed(o, { ...writtenBack(o, es, o.cut), restored: true }),
    }

  action ofan: bool =
    val e = if (o.fp < o.last) o.log.get(o.fp + 1) else NOENT
    val w = walk(o, e.sess, o.fp + 1)
    all {
      o.fp < o.last,
      o' = { ...o, fp: o.fp + 1,
        copies: if (e.kind == "msg") o.copies.put(o.fp + 1, { name: e.sess, box: w.box, dead: w.dead }) else o.copies },
    }



  pure def badW(x: OB, t: str, s: str): bool = x.live.get(t) and x.rec.names.get(t).contains(s)
    and not(x.rec.looks.contains((t, s))) and x.lk.get(s) == [] and walk(x, s, x.last + 1).end != t


  pure def handed(x: OB, r: str, p: int, c: bool): OB =
    if (c) { ...x, done: x.done.union(Set((p, r))), dlv: x.dlv.union(Set((p, r, "card"))) }
    else { ...x, lib: x.lib.union(Set((p, r))) }
  pure def lookedAt(x: OB, r: str, p: int): OB =
    if (rightReader(x, r, p)) x else { ...x, badRead: x.badRead.union(Set((p, r))) }
  action ofetch(r: str, p: int): bool = all {
    o.copies.keys().contains(p), canRead(o, r, p),
    o' = handed(lookedAt(o, r, p), r, p, o.conf.contains(p)),
  }



  action olook(r: str, p: int): bool = all {
    o.copies.keys().contains(p), canRead(o, r, p), not(o.pages.exists(t => t._1 == p and t._2 == r)),
    o' = { ...lookedAt(o, r, p), pages: o.pages.union(Set((p, r, o.conf.contains(p)))) },
  }
  action opage(r: str, p: int): bool = all {
    o.pages.exists(t => t._1 == p and t._2 == r), o.live.get(r), not(handledBy(o, p, r)),
    o' = { ...handed(o, r, p, o.pages.exists(t => t._1 == p and t._2 == r and t._3)),
      pages: o.pages.filter(t => not(t._1 == p and t._2 == r)) },
  }

  action ogive(r: str, p: int): bool = all {
    o.lib.contains((p, r)),
    o' = { ...o, lib: o.lib.exclude(Set((p, r))), open: o.open.union(Set((p, r))), dlv: o.dlv.union(Set((p, r, "turn"))),
      lateTurn: if (o.conf.contains(p) and not(o.openAtChange.contains((p, r)))) o.lateTurn.union(Set((p, r)))
        else o.lateTurn },
  }

  action orcpt(r: str, p: int): bool = all {
    o.open.contains((p, r)), o.live.get(r),
    o' = { ...o, open: o.open.exclude(Set((p, r))), done: o.done.union(Set((p, r))),
      conf: if (readerOf(o, o.copies.get(p).box) == r) o.conf.union(Set(p)) else o.conf },
  }

  action odrop(r: str, p: int): bool = all {
    o.lib.contains((p, r)), readerOf(o, o.copies.get(p).box) != r,
    o' = { ...o, lib: o.lib.exclude(Set((p, r))) },
  }
  action ofinish(r: str, y: str): bool =
    val n = newest(o, y, r)
    all {
      not(listOn(o)), y != r, readerOf(o, y) == r, o.fp >= n, o.finAt.get((r, y)) != n,
      o.copies.keys().forall(p => o.copies.get(p).box != y or p >= n or o.conf.contains(p)),
      o' = { ...o, finAt: o.finAt.set((r, y), n) },
    }


  val NoStranded: bool = o.copies.keys().forall(p => not(stranded(o, p)))


  val BothOnlyOpen: bool = o.copies.keys().forall(p =>
    OS.filter(a => o.dlv.contains((p, a, "turn")) and not(o.openAtChange.contains((p, a)))).size() <= 1)

  val ConfirmedShown: bool = o.lateTurn == Set()
  val OpenBothCheck: bool = NoStranded and BothOnlyOpen and ConfirmedShown
  val NamedSessionRule: bool =
    o.copies.keys().forall(p => not(o.copies.get(p).dead) or o.copies.get(p).box == o.copies.get(p).name)

  val noBoth: bool = o.copies.keys().forall(p => OS.filter(a => o.dlv.contains((p, a, "turn"))).size() <= 1)
  val noCard: bool = not(o.dlv.exists(d => d._3 == "card"))

  val noLinkAgain: bool = not(o.copies.keys().exists(p => o.copies.get(p).dead and o.dlv.contains((p, "C", "turn"))
    and (o.base + 1).to(o.last).exists(h => h > p and o.log.get(h).kind == "hand" and o.log.get(h).sess == "B")))

  val noOverAgain: bool = not(countOf(o, "mend", "C") == 1 and countOf(o, "list", "C") >= 1
    and o.copies.keys().exists(p => o.copies.get(p).dead and o.dlv.contains((p, "C", "turn"))))

  val noOlderB: bool = not(o.prof == "older" and o.copies.keys().exists(p => o.copies.get(p).dead
    and o.dlv.contains((p, "B", "turn"))))
  val noOlderA: bool = not(o.prof == "older" and o.copies.keys().exists(p => o.copies.get(p).dead
    and o.dlv.contains((p, "A", "turn"))))

  val noOlderTarget: bool = not(OS.exists(s => olderAt(o, s)))

  val noOrphan: bool = not(o.copies.keys().exists(p => orphan(o, p)))

  val noRetryOlder: bool = not(OS.exists(s => olderAt(o, s) and o.retryHands.contains(lastOf(o, s, o.last + 1))))
  val allChecks: bool = OpenBothCheck and NamedSessionRule and noBoth and noCard and noLinkAgain and noOverAgain
    and noOlderB and noOlderA and noOlderTarget and noOrphan

  val VP1: bool = not(quiet(o)) or o.copies.keys().forall(p => not(replacedName(o, o.copies.get(p).name)) or placed(o, p))
  val VP2: bool = not(quiet(o)) or OS.forall(s => o.live.get(s) or holdsOK(o, s))

  val VP2Literal: bool = OS.forall(s => o.live.get(s) or o.rec.looks.exists(l => l._2 == s) or holdsOK(o, s))




  pure def holderEndGone(x: OB, h: str): bool =
    val e = walk(x, h, x.last + 1).end
    e == "" or not(x.live.get(e)) or viaMend(x, h)
  val VP3: bool = not(procIdle(o)) or activeLooks(o).forall(l => passOk(o, l._1, l._2) or holderEndGone(o, l._1))





  val LateWriteRepaired: bool = not(quiet(o)) or OS.forall(n => viaMend(o, n) or not(walk(o, n, o.last + 1).dead)
    or o.rec.looks.exists(l => l._2 == n) or (listOn(o) and waitsReturn(o, n)))







  pure def takenAbove(x: OB, b: str, p: int): bool =
    val e = lastOf(x, b, x.last + 1)
    val end = walk(x, b, x.last + 1).end
    e > p and kindAt(x, e) == "hand" and end != "" and (x.live.get(end) or x.rec.names.get(end).contains(b))
  val ResignedLookKept: bool = o.resigned.forall(r =>
    o.rec.looks.exists(l => l._2 == r._1 and (l._1 == r._2 or l._1 == walk(o, r._2, o.last + 1).end)))


  val noPassWrite: bool = o.retryHands == Set()
  val noLateLook: bool = not(o.rec.looks.exists(l => o.rec.closed.get(l._1) and not(o.rec.names.get(l._1).contains(l._2))
    and o.procSt.get(l) == "idle"))
  val noNewLookKept: bool = not(Set(1, 2).exists(r => o.mv.get(r) != NOMV
    and o.rec.looks.contains((o.mv.get(r)._1, o.mv.get(r)._3)) and o.lookVer.get((o.mv.get(r)._1, o.mv.get(r)._3)) > o.mv.get(r)._4))
  val varChecks: bool = VP1 and VP2 and VP2Literal and VP3 and noOlderTarget and noPassWrite and noLateLook
    and noNewLookKept and noRetryOlder






  pure def heldByLive(x: OB, n: str): bool = OS.exists(h => x.live.get(h) and x.rec.names.get(h).contains(n))
  pure def selfBack(x: OB, n: str): bool = x.live.get(n) and walk(x, n, x.last + 1).end == n
  pure def endReads(x: OB, n: str): bool =
    val e = walk(x, n, x.last + 1).end
    e == "" or not(x.live.get(e)) or readerOf(x, n) == e
  val VP2R: bool = o.badRead == Set() and o.badWrite == Set()
    and (not(quiet(o)) or OS.forall(n => viaMend(o, n) or endReads(o, n)))



  pure def tookName(x: OB, y: OB, n: str): bool =
    val b = walk(x, n, x.last + 1).end
    b != "" and x.live.get(b) and walk(y, n, y.last + 1).end != b
  pure def tookFrom(x: OB, y: OB): Set[str] = OS.filter(n => tookName(x, y, n))
  val NoTakeLive: bool = o.took == Set()





  val noHeldB: bool = not(o.notices.exists(m => m._1 == "B" and m._2 == "A" and m._4))
  val noHeldC: bool = not(o.notices.exists(m => m._1 == "C" and m._2 == "A" and m._4))
  pure def bTookA(x: OB): bool =
    val g = signinOf(x, "B")
    g > x.base and (walk(x, "A", g + 1).end == "B"
      or (g + 1).to(x.last).exists(h => x.log.get(h).kind == "hand" and x.log.get(h).sess == "A" and x.log.get(h).to == "B"))
  val noE: bool = not(bTookA(o) and not(o.live.get("B")) and o.copies.keys().exists(p => o.copies.get(p).name == "A"
    and p > signinOf(o, "B") and (o.dlv.contains((p, "C", "turn")) or o.dlv.contains((p, "D", "turn")))))
  val noF: bool = not(o.rec.names.get("D").contains("A") and (o.base + 1).to(o.last).exists(h =>
      o.log.get(h).kind == "hand" and o.log.get(h).sess == "C" and o.log.get(h).to == "D" and walk(o, "A", h).end == "B")
    and o.copies.keys().exists(p => o.copies.get(p).name == "A" and o.dlv.contains((p, "D", "turn"))))
  val noG: bool = not(o.notices.exists(m => m._1 == "C" and m._2 == "A" and not(m._4)))
  val noSelfOut: bool = not(quiet(o) and OS.exists(n => selfBack(o, n)
    and OS.exists(h => h != n and o.live.get(h) and o.rec.names.get(h).contains(n))))
  val noBackOut: bool = not(quiet(o) and OS.exists(n => viaMend(o, n) and heldByLive(o, n)))



  pure def stays(x: OB, l: (str, str)): bool =
    val e = walk(x, l._2, x.last + 1).end
    and {
      x.procSt.get(l) == "idle", e != "", e != l._2, e != l._1, not(x.live.get(e)), x.rec.names.get(l._1).contains(e),
      x.rec.looks.contains((l._1, e)),
    }
  val noHStay: bool = not(o.rec.looks.exists(l => stays(o, l)))
  val noH2: bool = not(o.notices.exists(m => m._1 == "C" and m._2 == "B" and m._3 == "D")
    and o.notices.exists(m => m._1 == "C" and m._2 == "A" and m._3 == "D"))
  val noLimit: bool = o.limit == Set()
  val noLimitTold: bool = not(o.limit.exists(l => o.notices.exists(m => m._1 == l._1 and m._2 == l._2)))
  pure def p1With(x: OB, k: int): bool = not(quiet(x)) or x.copies.keys().forall(p =>
    not(replacedName(x, x.copies.get(p).name)) or placedBy(x, p, k))
  val VP1R: bool = p1With(o, 2)
  val VP1S: bool = p1With(o, 1)

  val noNowhereOnly: bool = not(VP1S and not(VP1R))

  val heldChecks: bool = VP1R and VP2R and VP3 and LateWriteRepaired and ResignedLookKept and NoTakeLive
    and VP2 and noOlderTarget and noPassWrite
    and noLateLook and noNewLookKept and noHeldB and noHeldC and noE and noF and noG and noSelfOut and noBackOut
    and noHStay and noH2 and noLimit and noLimitTold and noNowhereOnly










  pure def listOn(x: OB): bool = x.prof == "plD"
  pure def inList(l: List[str], a: str): bool = l.foldl(false, (b, y) => b or y == a)


  pure def readerThere(x: OB, a: str): str =
    val e = walk(x, a, x.last + 1).end
    if (e != "" and not(viaMend(x, a)) and isReader(x, e)) e else ""

  pure def turnList(x: OB, s: str): List[str] =
    val l = x.lk.get(s)
    if (x.lkFormer.get(s) and not(x.gone5.contains(s)) and l.length() > 0) l.slice(0, l.length() - 1) else l



  pure def passTo(x: OB, s: str): str =
    val l = turnList(x, s)
    if (FAULT == "walk-stops-first") (if (l.length() > 0) readerThere(x, l[0]) else "")
    else l.foldl("", (r, a) => if (r != "") r else notBack(x, s, readerThere(x, a)))
  pure def notBack(x: OB, s: str, e: str): str =
    val again = 1.to(x.last).exists(p => p < signinOf(x, e) and x.log.get(p).kind == "list" and x.log.get(p).sess == e)
    if (FAULT == "no-pass-on-return" and e != "" and again and signinOf(x, e) > lastOf(x, s, x.last + 1)) "" else e




  pure def waitsReturn(x: OB, y: str): bool = OS.exists(m => and {
    x.lk.get(m) != [], m == y or (ledThrough(x, y, m, x.last + 1) and x.rec.names.get(m).contains(y)),
    x.lk.get(m).foldl(true, (b, a) => b and not(isReader(x, walk(x, a, x.last + 1).end))),
  })


  pure def leadW(x: OB, s: str): str =
    val end = walk(x, s, x.last + 1).end
    if (kindAt(x, lastOf(x, s, x.last + 1)) == "hand" and (end != "" or FAULT == "look-ends-nowhere")) end else "-"
  pure def onOldPath(x: OB, s: str): bool = walk(x, s, x.last + 1).box == "old"


  pure def endable(x: OB, s: str): bool =
    x.lk.get(s) != [] and x.le.get(s)._1 == "" and (onOldPath(x, s) or leadW(x, s) != "-")
  pure def passable(x: OB, s: str): bool = and {
    x.lk.get(s) != [], not(onOldPath(x, s)), leadW(x, s) == "-", not(x.live.get(s)),
    Set("list", "hand").contains(kindAt(x, lastOf(x, s, x.last + 1))), passTo(x, s) != "",
    x.procSt.get((passTo(x, s), s)) == "idle",
  }
  pure def lCan(x: OB, s: str): bool = endable(x, s) or passable(x, s)

  pure def lIdle(x: OB): bool = procIdle(x) and OS.forall(s => x.le.get(s)._1 == "" and x.hb.get(s)._1 < 0)

  pure def waits5(x: OB, s: str): bool =
    x.lk.get(s) != [] and x.lkFormer.get(s) and not(x.live.get(s)) and not(x.gone5.contains(s))
  pure def wait5(x: OB): bool = OS.exists(s => waits5(x, s))

  pure def fiveDue(x: OB, s: str): bool =
    FAULT != "five-never" and not(x.live.get(s)) and not(x.gone5.contains(s)) and x.lkFormer.get(s)
  pure def quietL(x: OB): bool = lIdle(x) and not(wait5(x)) and not(OS.exists(s => lCan(x, s)))


  pure def finishedL(x: OB, r: str, y: str): bool =
    x.fp >= newest(x, y, r) and x.copies.keys().forall(p => x.copies.get(p).box != y or x.conf.contains(p))





  pure def p3Take(x: OB, w: OB, at: int): OB =
    val moved = tookFrom(x, w)
    val signed = moved.filter(n => signinOf(x, walk(x, n, x.last + 1).end) > at)
    val later = moved.filter(n => FAULT != "exception-signin-only"
      and walk(x, n, at + 1).end != walk(x, n, x.last + 1).end)
    val exc = signed.union(later)
    val told = exc.map(n => (walk(x, n, x.last + 1).end, n))
    val late = later.exclude(signed)
    { ...w, took: x.took.union(moved.exclude(exc)), limit: x.limit.union(told), pend: x.pend.union(told),
      lateNames: x.lateNames.union(late),
      lateRun: OS.mapBy(n => if (late.contains(n)) x.lateRun.get(n) + 1 else x.lateRun.get(n)),
      lateMax: OS.fold(x.lateMax, (m, n) => if (late.contains(n)) omax(m, x.lateRun.get(n) + 1) else m) }

  pure def nwCount(x: OB, s: str): OB =
    val w = walk(x, s, x.last + 1)
    val r = if (w.dead) x.nwRun.get(s) + 1 else if (w.end != "" and x.live.get(w.end)) 0 else x.nwRun.get(s)
    { ...x, nwRun: x.nwRun.set(s, r), nwMax: omax(x.nwMax, r) }


  pure def listSignin(x: OB, s: str, f: str, over: bool): OB =
    val miss = x.rec.names.get(s).exclude(x.unf.get(s))
    val y = if (over and f != "" and f != s) { ...x, lk: x.lk.set(s, x.lk.get(s).select(a => a != f).append(f)),
        lkFormer: x.lkFormer.set(s, true), lkVer: x.lkVer.set(s, x.lkVer.get(s) + 1) }
      else x
    { ...y, gone5: y.gone5.exclude(Set(s)), unf: y.unf.set(s, y.unf.get(s).union(miss)),
      unfVer: if (miss == Set()) y.unfVer else y.unfVer.set(s, y.unfVer.get(s) + 1) }



  action lAsk(t: str, s: str): bool =
    val l = o.lk.get(s)
    val e = lastOf(o, s, o.last + 1)
    val l2 = if (o.lkFormer.get(s) and l.length() > 0) l.slice(0, l.length() - 1).append(t).append(l[l.length() - 1])
      else l.append(t)
    all {
      listOn(o), pairsOf(o).contains((t, s)), kindAt(o, lastOf(o, t, o.last + 1)) == "list", not(o.live.get(s)),
      Set("list", "hand").contains(kindAt(o, e)), walk(o, s, o.last + 1).end != t, not(inList(l, t)),
      o.procSt.get((t, s)) == "idle", not(o.notices.exists(m => m._1 == t and m._2 == s)),
      o' = if (l == []) withRec({ ...o, lk: o.lk.set(s, [t]), lkVer: o.lkVer.set(s, o.lkVer.get(s) + 1),
          procSt: o.procSt.set((t, s), "lclosed"), procRead: o.procRead.set((t, s), e),
          procVia: o.procVia.set((t, s), false), procVer: o.procVer.set((t, s), o.lkVer.get(s) + 1) },
          { ...o.rec, closed: o.rec.closed.set(s, true) })
        else { ...o, lk: o.lk.set(s, l2), lkVer: o.lkVer.set(s, o.lkVer.get(s) + 1) },
    }


  action lPass(u: str, s: str): bool = all {
    listOn(o), passable(o, s), passTo(o, s) == u,
    o' = withRec({ ...o, procSt: o.procSt.set((u, s), "lclosed"),
        procRead: o.procRead.set((u, s), lastOf(o, s, o.last + 1)),
        procVia: o.procVia.set((u, s), true), procVer: o.procVer.set((u, s), o.lkVer.get(s)) },
      { ...o.rec, closed: o.rec.closed.set(s, true) }),
  }





  action lNote(t: str, s: str): bool =
    val refused = o.rec.closed.get(t) and not(o.rec.names.get(t).contains(s))
    val add = Set(s).union(o.rec.names.get(s))
    val told = o.notices.exists(m => m._2 == s and (m._1 == t or walk(o, m._1, o.last + 1).end == t))
    val later = inList(o.lk.get(s), t) or o.lk.get(s).foldl(false, (b, a) => b or walk(o, a, o.last + 1).end == t)
    val q = noted(o.rec, t, s)
    all {
      o.procSt.get((t, s)) == "lclosed",
      o' = if (refused) { ...o, procSt: o.procSt.set((t, s), "idle") }
        else withRec({ ...o, procSt: o.procSt.set((t, s), "lnoted"),
            unf: if (FAULT == "unf-before-hand") o.unf.set(t, o.unf.get(t).union(add)) else o.unf,
            unfVer: if (FAULT == "unf-before-hand") o.unfVer.set(t, o.unfVer.get(t) + 1) else o.unfVer },
          if (told and not(later)) markAt(o, q, s, t) else q),
    }



  action lHeld(t: str, s: str): bool =
    val end = walk(o, s, o.last + 1).end
    val stop = end != "" and end != s and not(FAULT == "write-over-live" and end != t and o.live.get(end))
    all {
      o.procSt.get((t, s)) == "lnoted",
      o' = if (stop) { ...o, procSt: o.procSt.set((t, s), "idle") }
        else { ...o, procSt: o.procSt.set((t, s), "lchecked"), procAt: o.procAt.set((t, s), o.last) },
    }




  action lWrite(t: str, s: str): bool =
    val ok = FAULT == "write-without-condition" or lastOf(o, s, o.last + 1) == o.procRead.get((t, s))
    val y = appended(o, hnd(s, t))
    val w0 = { ...y, procSt: o.procSt.set((t, s), "idle"), procAt: o.procAt.set((t, s), 0),
      badWrite: if (badW(o, t, s)) o.badWrite.union(Set((t, s))) else o.badWrite,
      resigned: o.resigned.filter(r => r._1 != s or not(takenAbove(y, s, r._3))) }
    val w = if (FAULT == "look-done-with-write" and tookFrom(o, w0) != Set())
      { ...w0, lk: w0.lk.set(s, []), lkFormer: w0.lkFormer.set(s, false) } else w0
    all {
      o.procSt.get((t, s)) == "lchecked", roomFor(o) or not(ok),
      o' = if (ok) changed(o, nwCount(p3Take(o, w, o.procAt.get((t, s))), s))
        else { ...o, procSt: o.procSt.set((t, s), "idle"), procAt: o.procAt.set((t, s), 0) },
    }





  action leRead(s: str): bool =
    val w = if (onOldPath(o, s)) "old" else leadW(o, s)
    all {
      listOn(o), endable(o, s),
      o' = { ...o, le: o.le.set(s, (if (w == "old") "gap" else "rec", w, o.lkVer.get(s))) },
    }
  action leRec(s: str): bool =
    val e = o.le.get(s)
    val add = if (e._2 == "") Set() else Set(s).union(o.rec.names.get(s)).exclude(o.rec.names.get(e._2))
    all {
      e._1 == "rec",
      o' = if (FAULT == "no-reader-record" or add == Set()) { ...o, le: o.le.set(s, ("unf", e._2, e._3)) }
        else if (o.rec.closed.get(e._2)) { ...o, le: o.le.set(s, ("", "", 0)) }
        else withRec({ ...o, le: o.le.set(s, ("unf", e._2, e._3)) },
          { ...o.rec, names: o.rec.names.set(e._2, o.rec.names.get(e._2).union(add)) }),
    }
  action leUnf(s: str): bool =
    val e = o.le.get(s)
    val add = if (e._2 == "") Set() else Set(s).union(o.rec.names.get(s))
    val skip = e._2 == "" or FAULT == "unf-before-hand"
      or (FAULT == "unf-write-skipped" and add.subseteq(o.unf.get(e._2)))
    all {
      e._1 == "unf",
      o' = { ...o, le: o.le.set(s, ("gap", e._2, e._3)),
        unf: if (skip) o.unf else o.unf.set(e._2, o.unf.get(e._2).union(add)),
        unfVer: if (skip) o.unfVer else o.unfVer.set(e._2, o.unfVer.get(e._2) + 1) },
    }



  action leDel(s: str): bool =
    val e = o.le.get(s)
    val w = e._2
    val gaps = if (FAULT == "look-end-silent") Set()
      else o.lk.get(s).foldl(Set(), (g, a) => if (w != "old" and walk(o, a, o.last + 1).end == w) g
        else g.union(Set((a, s, w, not(Set("", "old").contains(w)) and o.live.get(w)))))
    all {
      e._1 == "gap",
      o' = if (o.lkVer.get(s) == e._3) withRec({ ...o, le: o.le.set(s, ("", "", 0)), notices: o.notices.union(gaps),
          lk: o.lk.set(s, []), lkFormer: o.lkFormer.set(s, false), lkVer: o.lkVer.set(s, o.lkVer.get(s) + 1),
          resigned: o.resigned.filter(r => r._1 != s or (w != "old" and not(takenAbove(o, s, r._3)))) },
          gaps.fold(o.rec, (q, g) => endMark(o, q, s, g._1)))
        else { ...o, le: o.le.set(s, ("", "", 0)) },
    }




  pure def endMark(x: OB, q: ORec, s: str, a: str): ORec =
    val e = walk(x, a, x.last + 1).end
    markAt(x, q, s, if (e != "") e else a)
  pure def markAt(x: OB, q: ORec, s: str, h: str): ORec =
    val own = q.own.get(h).exclude(Set(s))
    val also = own.union(own.map(m => q.names.get(m)).flatten())
    val mk = Set(s).union(q.names.get(s)).intersect(q.names.get(h)).filter(n => walk(x, n, x.last + 1).end != h)
      .exclude(also)
    { ...q, marks: q.marks.set(h, q.marks.get(h).union(mk)) }




  action hbRead(r: str): bool =
    val out = o.unf.get(r).filter(y => walk(o, y, o.last + 1).end != r or finishedL(o, r, y))
    all {
      listOn(o), o.hb.get(r)._1 < 0, out != Set(),
      o.live.get(r) or kindAt(o, lastOf(o, r, o.last + 1)) == "hand",
      FAULT == "out-over-hand" or kindAt(o, lastOf(o, r, o.last + 1)) == "list",
      o' = { ...o, hb: o.hb.set(r, (o.unfVer.get(r), out)) },
    }
  action hbWrite(r: str): bool =
    val h = o.hb.get(r)
    all {
      h._1 >= 0,
      o' = if (o.unfVer.get(r) == h._1) { ...o, unf: o.unf.set(r, o.unf.get(r).exclude(h._2)),
          unfVer: o.unfVer.set(r, h._1 + 1), hb: o.hb.set(r, (-1, Set())) }
        else { ...o, hb: o.hb.set(r, (-1, Set())) },
    }

  action ofive(s: str): bool = all { listOn(o), fiveDue(o, s), o' = { ...o, gone5: o.gone5.union(Set(s)) } }



  pure def strandedL(x: OB, p: int): bool =
    val c = x.copies.get(p)
    val e = if (c.box == "old") "" else walk(x, c.box, x.last + 1).end
    and {
      e != "", e != c.box, isReader(x, e), not(reached(x, p)), not(held(x, p)), not(toldOf(x, p)),
      not(x.conf.contains(p)),
      not(x.rec.names.get(e).contains(c.box) and x.unf.get(e).contains(c.box)),
      not(OS.exists(m => m != e and x.lk.get(m) != [] and (m == c.box or ledThrough(x, c.box, m, x.last + 1)))),
    }
  val NoStrandedL: bool = o.copies.keys().forall(p => not(strandedL(o, p)))


  pure def someThere(x: OB, s: str): bool = turnList(x, s).foldl(false, (b, a) => b or readerThere(x, a) != "")
  val VP3L: bool = not(lIdle(o))
    or OS.forall(s => o.lk.get(s) == [] or o.live.get(s) or lCan(o, s) or not(someThere(o, s)))
  val ResignedLookKeptL: bool = o.resigned.forall(r => o.lk.get(r._1) != [])


  val FiveComes: bool = OS.forall(s => not(waits5(o, s)) or fiveDue(o, s))




  pure def rawEnd(x: OB, n: str): str =
    val e0 = lastOf(x, n, x.last + 1)
    val t1 = toAt(x, e0, n)
    val e1 = lastOf(x, t1, x.last + 1)
    val t2 = toAt(x, e1, t1)
    val e2 = lastOf(x, t2, x.last + 1)
    val t3 = toAt(x, e2, t2)
    val e3 = lastOf(x, t3, x.last + 1)
    if (kindAt(x, e0) != "hand") n else if (kindAt(x, e1) != "hand") t1 else if (kindAt(x, e2) != "hand") t2
    else if (kindAt(x, e3) != "hand") t3 else ""
  val LateLookOpen: bool = o.lateNames.forall(n => not(walk(o, n, o.last + 1).dead)
    or o.lk.get(n).foldl(false, (b, a) => b or o.live.get(a) or replacedName(o, a)))
  val LateLeadsLive: bool = not(quiet(o) and roomFor(o)) or o.lateNames.forall(n => not(walk(o, n, o.last + 1).dead)
    or not(rawEnd(o, n) != "" and isReader(o, rawEnd(o, n))))


  val noLate1: bool = o.lateMax < 1
  val noLate2: bool = o.lateMax < 2
  val noRecordLacks: bool = not(OS.exists(s => o.le.get(s)._1 == "rec" and not(Set("", "old").contains(o.le.get(s)._2))
    and not(o.rec.names.get(o.le.get(s)._2).contains(s))))
  val listChecks: bool = VP1R and VP2R and VP3L and LateWriteRepaired and ResignedLookKeptL and NoTakeLive
    and NoStrandedL and LateLookOpen and LateLeadsLive and FiveComes and noLate1 and noLate2 and noRecordLacks
    and noLimit and noLimitTold
  action ostep: bool = any {
    nondet n = OS.oneOf()
      if (listOn(o)) any { oend(n), omsg("A"), osignin("B"), ofive(n), hbRead(n), hbWrite(n), leRead(n), leRec(n),
        leUnf(n), leDel(n) }
      else if (varOn(o)) any { oend(n), omsg("A"), all { Set("pmD", "pmhD", "pmhDC").contains(o.prof), osignin("B") },
        all { o.prof == "pmhDC", osignin("C") } }
      else any { omsg(n), osignin(n), oback(n), oend(n), renRead(n), renWrite(n) },
    nondet t = OS.oneOf() nondet s = OS.oneOf()
      any { otake(t, s), tStart(t, s), tNote(t, s), tHeld(t, s), tOut(t, s), tWrite(t, s), tRetry(t, s), tStop(t, s),
        tCheck(t, s), tDelete(t, s), pStart(t, s), obeat(t, s), nondet r = Set(1, 2).oneOf() pMove1(r, t, s),
        lAsk(t, s), lPass(t, s), lNote(t, s), lHeld(t, s), lWrite(t, s) },
    nondet r = Set(1, 2).oneOf() any { pMove2(r), mStop(r) },
    nondet k = 3.to(o.last).oneOf() nondet j = 3.to(o.last).oneOf() orestore(k, j),
    ofan,
    nondet r = OS.oneOf() nondet y = OS.oneOf() ofinish(r, y),
    nondet r = OS.oneOf() nondet p = (o.base + 1).to(o.base + APPEND).oneOf()
      any { ofetch(r, p), ogive(r, p), orcpt(r, p), odrop(r, p), olook(r, p), opage(r, p) },
  }
}


module wayAOpenBothSim {
  import wayAOpenBoth.*
  action init = oinit
  action step = ostep

  val checks: bool = allChecks
}


module wayAWayCSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayC")
  action step = ostep
  val checks: bool = allChecks
}
module wayAWayRetrySim {
  import wayAOpenBoth.*
  action init = oinitWay("wayRetry")
  action step = ostep
  val checks: bool = allChecks and noRetryOlder
}
module wayAWayRenewSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayRenew")
  action step = ostep
  val checks: bool = allChecks
}
module wayAWayRestoreSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayRestore")
  action step = ostep
  val checks: bool = allChecks
}
module wayAWayAllSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayAll")
  action step = ostep
  val checks: bool = allChecks
}

module wayAPmSim {
  import wayAOpenBoth.*
  action init = oinitWay("pm")
  action step = ostep
  val checks: bool = varChecks
}
module wayAPmDSim {
  import wayAOpenBoth.*
  action init = oinitWay("pmD")
  action step = ostep
  val checks: bool = varChecks
}


module wayAPmhSim {
  import wayAOpenBoth.*
  action init = oinitWay("pmh")
  action step = ostep
  val checks: bool = heldChecks
}


module wayAPmhDWSim {
  import wayAOpenBoth.*
  action init = oinitHeld(true)
  action step = any { ostep, ologLoss }
  val checks: bool = heldChecks
}

module wayAPmhDCSim {
  import wayAOpenBoth.*
  action init = nondet chain = Set(true, false).oneOf() oinitHeldP("pmhDC", chain)
  action step = ostep
  val checks: bool = heldChecks
}
module wayAPmhDSim {
  import wayAOpenBoth.*
  action init = oinitHeldD
  action step = ostep
  val checks: bool = heldChecks
}


module wayAPlDSim {
  import wayAOpenBoth.*
  action init = oinitList
  action step = ostep
  val checks: bool = listChecks
}

module wayAOpenBothRuns {
  import wayAOpenBoth.*
  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  action chain: bool = oinitWith(false)

  action afterEnd: bool = chain.then(oback("C")).then(omsg("A")).then(ofan).then(ofan)

  run aFirstCaseTest = afterEnd.then(osignin("A")).then(oread("A", 7)).then(osignin("B"))
    .expect(OpenBothCheck and NamedSessionRule and o.copies.get(7).box == "A" and o.dlv == Set((7, "A", "turn"))
      and not(canRead(o, "B", 7)))

  run bFirstCaseTest = afterEnd.then(osignin("B")).then(oread("B", 7)).then(osignin("A")).then(ofetch("A", 7))
    .expect(OpenBothCheck and o.dlv == Set((7, "B", "turn"), (7, "A", "card")))

  run bothCaseTest = afterEnd.then(osignin("B")).then(ofetch("B", 7)).then(ogive("B", 7)).then(osignin("A"))
    .then(orcpt("B", 7)).then(oread("A", 7))
    .expect(OpenBothCheck and not(noBoth) and o.openAtChange == Set((7, "B")) and o.conf == Set(7))

  run libraryDropCaseTest = afterEnd.then(osignin("B")).then(ofetch("B", 7)).then(osignin("A")).then(odrop("B", 7))
    .then(oread("A", 7)).expect(OpenBothCheck and o.dlv == Set((7, "A", "turn")))


  action overAgain: bool = chain.then(ofinish("C", "A")).then(ofinish("C", "B")).then(oback("C")).then(omsg("A"))
    .then(omsg("B")).then(ofan).then(ofan).then(ofan).then(osignin("C"))
  run overAgainCaseTest = overAgain.then(oread("C", 7)).then(oread("C", 8))
    .expect(OpenBothCheck and not(noOverAgain) and o.dlv == Set((7, "C", "turn"), (8, "C", "turn")))

  run finishedKeptTest = overAgain.expect(not(NoStranded))


  action linkAgain: bool = chain.then(ofinish("C", "A")).then(osignin("B")).then(oback("B")).then(omsg("A")).then(ofan)
    .then(ofan).then(ofan).then(osignin("B")).then(oend("B")).then(otake("C", "B"))
  run linkAgainCaseTest = linkAgain.then(oread("C", 8))
    .expect(OpenBothCheck and not(noLinkAgain) and o.copies.get(8).box == "A" and o.dlv == Set((8, "C", "turn")))

  run laterLinkIgnoredTest = linkAgain.expect(not(NoStranded))

  action olderMsg: bool = oinitWith(true).then(omsg("A")).then(ofan)
  run olderBStartsCaseTest = olderMsg.then(osignin("B")).then(oread("B", 6))
    .expect(OpenBothCheck and o.copies.get(6) == { name: "A", box: "A", dead: true } and not(noOlderB))
  run olderAStartsCaseTest = olderMsg.then(osignin("A")).then(oread("A", 6)).expect(OpenBothCheck and not(noOlderA))

  run linkBeforeDeadTest = afterEnd.then(osignin("A")).expect(not(NoStranded) and not(NamedSessionRule))

  run handoverOnlyTest = afterEnd.then(osignin("A")).expect(not(NoStranded))



  action pageForB: bool = oinitWith(true).then(oback("C")).then(ofan).then(osignin("C")).then(ofan)
    .then(ofinish("C", "B")).then(omsg("A")).then(osignin("B")).then(ofan)
  run pageAtChangeCaseTest = pageForB.then(olook("B", 8)).then(osignin("A")).then(ofan).then(opage("B", 8))
    .then(olook("A", 8)).then(ogive("B", 8)).then(oend("B")).then(opage("A", 8)).then(ogive("A", 8))
    .expect(OpenBothCheck and o.openAtChange.contains((8, "B")) and o.dlv == Set((8, "A", "turn"), (8, "B", "turn")))


  run pageAtChangeConfirmedCaseTest = pageForB.then(olook("B", 8)).then(osignin("A")).then(ofan).then(olook("A", 8))
    .then(opage("A", 8)).then(ogive("A", 8)).then(orcpt("A", 8)).then(opage("B", 8)).then(ogive("B", 8))
    .expect(OpenBothCheck and o.conf.contains(8) and o.dlv == Set((8, "A", "turn"), (8, "B", "turn")))

  run lookAfterChangeRefusedCaseTest = pageForB.then(osignin("A")).then(olook("B", 8).fail())




  action wayCInflight: bool = oinitWay("wayC").then(tStart("B", "A")).then(tNote("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tWrite("B", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan)
  run wayCInflightFinding = wayCInflight.expect(not(noOlderTarget) and not(noOrphan) and OpenBothCheck
    and NamedSessionRule and o.copies.get(6) == { name: "A", box: "A", dead: true } and o.rec.names.get("C") == Set("B", "A"))

  run wayCBStartsCaseTest = wayCInflight.then(osignin("B")).then(oread("B", 6))
    .expect(OpenBothCheck and o.dlv == Set((6, "B", "turn")))
  run wayCAStartsCaseTest = wayCInflight.then(osignin("A")).then(oread("A", 6))
    .expect(OpenBothCheck and o.dlv == Set((6, "A", "turn")))

  run wayCClosedCaseTest = oinitWay("wayC").then(tStart("B", "A")).then(oend("B")).then(tStart("C", "B"))
    .then(tNote("B", "A").fail())


  run wayRetryFinding = oinitWay("wayRetry").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A"))
    .then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tRetry("B", "A"))
    .then(tNote("B", "A")).then(tWrite("B", "A")).expect(not(noOlderTarget))

  action renewA: bool = oinitWay("wayRenew").then(otake("B", "A")).then(oend("B")).then(otake("C", "B"))
    .then(renRead("A")).then(renWrite("A"))
  run wayRenewCaseTest = renewA.expect(noOlderTarget and walk(o, "A", o.last + 1).end == "C")

  run renewalNewNumberTest = renewA.expect(not(noOlderTarget))
}


module wayAVariantRuns {
  import wayAOpenBoth.*
  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))


  action vA: bool = oinitWay("pm").then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
    .then(tWrite("B", "A")).then(tCheck("B", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
  run vAOrphanCaseTest = vA.expect(not(noOlderTarget) and o.rec.looks == Set(("B", "A")) and VP3
    and o.copies.get(6) == { name: "A", box: "A", dead: true })
  run vACaseTest = vA.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tStop("C", "A")).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A")).then(tCheck("C", "A"))
    .then(oread("C", 6)).expect(VP1 and VP2 and VP2Literal and VP3 and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))


  run vBCaseTest = oinitWay("pm").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A"))
    .then(tCheck("C", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 6))
    .expect(VP1 and VP2 and noRetryOlder and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))


  action vC: bool = oinitWay("pm").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
  run vCLateCaseTest = vC.expect(not(noLateLook) and o.rec.looks == Set(("B", "A")) and VP3)
  run vCCaseTest = vC.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tWrite("C", "A")).then(tCheck("C", "A"))
    .expect(VP1 and VP2 and o.rec.looks == Set() and walk(o, "A", o.last + 1).end == "C"
      and o.rec.names.get("C").contains("A"))


  action vD: bool = oinitWay("pmD").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B")).then(pMove1(1, "B", "A"))
    .then(pMove1(2, "B", "A")).then(pMove2(1)).then(osignin("B")).then(tStart("B", "A"))
  run vDCaseTest = vD.then(pMove2(2)).expect(o.rec.looks.contains(("B", "A")))

  run vDEndFinding = vD.then(pMove2(2)).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A"))
    .then(tCheck("C", "A")).then(tNote("B", "A")).then(tWrite("B", "A")).then(pStart("B", "A")).then(tNote("B", "A"))
    .then(tWrite("B", "A")).then(tCheck("B", "A")).expect(quiet(o) and not(VP2) and walk(o, "A", o.last + 1).end == "B"
      and VP2R and not(NoTakeLive))

  run doneAtWriteTest = oinitWay("pm").then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tWrite("B", "A")).then(omsg("A"))
    .then(ofan).then(ofan).then(ofan).expect(not(VP1) and not(VP2))

  run chainBeforeWriteTest = vA.expect(not(VP1) and not(VP2))

  run replacedLeftAloneTest = vA.expect(not(VP3))

  run deleteBeforeWriteTest = vA.then(pMove1(1, "B", "A")).then(mStop(1)).expect(not(VP1) and not(VP2))

  run unversionedDeleteTest = vD.then(pMove2(2)).expect(not(o.rec.looks.contains(("B", "A"))))




  action doneAnybodyOrder: bool = oinitWay("pm").then(tStart("B", "A")).then(tNote("B", "A")).then(tWrite("B", "A"))
    .then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
    .then(tCheck("B", "A"))
  run doneAnybodyLookCaseTest =
    doneAnybodyOrder.expect(o.rec.looks.contains(("B", "A")) and walk(o, "A", o.last + 1).end == "C")
  run doneAnybodyHeldTest = doneAnybodyOrder.then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 6))
    .expect(quiet(o) and VP1 and VP2 and VP3 and o.rec.names.get("C").contains("A") and o.dlv == Set((6, "C", "turn")))
}




module wayAHeldRuns {
  import wayAOpenBoth.*
  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))

  action tDone(t: str, s: str): bool = tCheck(t, s).then(any { tDelete(t, s), all { o.procSt.get((t, s)) == "idle", o' = o } })

  action otry(t: str, s: str): bool = tHeld(t, s).then(tWrite(t, s)).then(tDone(t, s))
  val hProps: bool = VP1R and VP2R and VP3 and LateWriteRepaired and ResignedLookKept and NoTakeLive






  action hKept: bool = oinitHeld(true).then(omsg("A")).then(oend("C")).then(tStart("D", "B")).then(tNote("D", "B"))
    .then(tHeld("D", "B")).then(tOut("D", "B")).then(ofan)
  run keptNameCaseTest = hKept.expect(hProps and o.rec.marks.get("D") == Set("A") and not(canRead(o, "D", 7)))
  run outUnansweredFaultTest = hKept.expect(not(VP1R))
  run readNamedMailFaultTest = hKept.then(ofetch("D", 7)).expect(not(VP2R))
  run replacerReadsCaseTest = hKept.then(tStart("D", "C")).then(tNote("D", "C")).then(otry("D", "C")).then(oread("D", 7))
    .expect(hProps and reached(o, 7))
  run signedInAgainCaseTest = hKept.then(osignin("B")).expect(VP2R and toldOf(o, 7) and not(canRead(o, "D", 7)))
  run signedInAgainReadsCaseTest =
    oinitHeld(true).then(oend("C")).then(tStart("D", "B")).then(tNote("D", "B")).then(tHeld("D", "B")).then(tOut("D", "B"))
      .then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(oread("B", 8))
      .expect(VP2R and reached(o, 8) and not(OS.exclude(Set("B")).exists(r => handledBy(o, 8, r))) and not(canRead(o, "D", 8)))


  run judgeByNamesFaultTest = oinitHeld(true).then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(ofetch("C", 8))
    .expect(not(VP2R))


  run lookThenMoveBackCaseTest = oinitHeld(true).then(omsg("A")).then(ofan).then(olook("C", 7)).then(oback("C"))
    .then(opage("C", 7)).then(ogive("C", 7)).then(orcpt("C", 7)).expect(hProps and not(o.conf.contains(7)) and toldOf(o, 7))






  action hResigned: bool = oinitHeld(false).then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B"))
    .then(tHeld("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B")).then(osignin("B")).then(tDelete("C", "B"))
  run resignedLookKeptCaseTest = hResigned.then(oend("B")).then(omsg("B")).then(ofan).then(ofan).then(ofan)
    .then(pStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B")).then(oread("C", 7))
    .expect(hProps and o.rec.looks == Set() and reached(o, 7))
  run unversionedDeleteHeldTest = hResigned.then(oend("B")).then(omsg("B")).then(ofan).then(ofan).then(ofan)
    .expect(o.rec.looks == Set() and not(ResignedLookKept))



  run resignedReplacedReaderCaseTest = hResigned.then(oend("C")).then(tStart("D", "C")).then(tNote("D", "C"))
    .then(otry("D", "C")).then(pMove1(1, "C", "B")).then(pMove2(1))
    .expect(hProps and o.rec.looks == Set(("D", "B")) and o.resigned == Set(("B", "C", 6)))
  run resignedTakenAboveCaseTest = hResigned.then(oend("B")).then(tStart("D", "B")).then(tNote("D", "B"))
    .then(otry("D", "B")).then(pStart("C", "B")).then(tNote("C", "B")).then(tHeld("C", "B")).then(tOut("C", "B"))
    .expect(hProps and o.rec.looks == Set() and o.resigned == Set())


  action hGoneReader(p: str): bool = oinitHeldP(p, true).then(osignin("B")).then(oend("B")).then(oend("C"))
    .then(pStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B")).then(omsg("B")).then(ofan).then(ofan).then(ofan)
  run resignedGoneReaderCaseTest = hGoneReader("pmhD")
    .expect(hProps and o.rec.looks == Set() and o.resigned == Set() and walk(o, "B", o.last + 1).end == "C")


  run resignedGoneReaderBackCaseTest = hGoneReader("pmhDC").then(osignin("C")).then(oread("C", 9))
    .expect(hProps and reached(o, 9))
  run resignedGoneReaderReplacedCaseTest = hGoneReader("pmhD").then(tStart("D", "C")).then(tNote("D", "C"))
    .then(otry("D", "C")).then(oread("D", 9)).expect(hProps and reached(o, 9))





  action hOwnList: bool = oinitHeld(true).then(osignin("B")).then(omsg("A")).then(oend("B")).then(oend("C"))
    .then(pStart("C", "B")).then(tNote("C", "B")).then(tHeld("C", "B")).then(tStart("D", "C")).then(tNote("D", "C"))
    .then(tHeld("D", "C")).then(tWrite("D", "C")).then(tWrite("C", "B")).then(osignin("B")).then(oend("B"))
    .then(tDone("C", "B")).then(tDone("D", "C"))




  action roomOne: bool = o' = { ...o, base: o.base + 1 }
  run ownListKeepsLookCaseTest = hOwnList.then(ofan).then(ofan).then(pMove1(1, "C", "B")).then(pMove2(1))
    .then(pStart("D", "B")).then(tNote("D", "B")).then(tHeld("D", "B")).then(roomOne).then(tWrite("D", "B"))
    .then(tDone("D", "B")).then(oread("D", 8))
    .expect(hProps and o.rec.looks == Set() and o.resigned == Set() and reached(o, 8))

  run ownListEndsLookTest = hOwnList.expect(o.rec.looks == Set() and not(ResignedLookKept))




  action hGoneEndIn(p: str): bool = oinitHeldP(p, false).then(oend("B")).then(oend("C")).then(tStart("B", "A"))
    .then(tStop("B", "A")).then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
  action hGoneEnd: bool = hGoneEndIn("pmhD")
  run goneEndWaitsCaseTest = hGoneEnd.expect(hProps and o.rec.looks == Set(("B", "A")))
  run goneEndReplacedCaseTest = hGoneEnd.then(tStart("D", "C")).then(tNote("D", "C")).then(otry("D", "C"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("D", "A")).then(tNote("D", "A")).then(otry("D", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("D", 8))
    .expect(hProps and o.rec.looks == Set() and reached(o, 8))


  run goneEndComesBackCaseTest = hGoneEndIn("pmhDC").then(osignin("C")).then(pMove1(1, "B", "A")).then(pMove2(1))
    .then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("C", 8))
    .expect(hProps and o.rec.looks == Set() and reached(o, 8))




  action hWritten: bool =
    oinitHeld(true).then(ologLoss).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(ofan)
  run writtenBackCaseTest = hWritten.then(oread("C", 11))
    .expect(hProps and reached(o, 11) and walk(o, "A", o.last + 1).end == "C"
      and o.log.get(7) == { kind: "list", sess: "C", to: "", num: 7 } and o.log.get(8) == { kind: "list", sess: "D", to: "", num: 8 }
      and o.log.get(9) == { kind: "hand", sess: "A", to: "B", num: 5 } and o.log.get(10) == { kind: "hand", sess: "B", to: "C", num: 6 })






  action hTail: bool = oinitHeld(true).then(olose(4)).then(omsg("A")).then(ofan).then(owriteBack).then(ofan).then(ofan)
  run tailWrittenBackCaseTest = hTail.then(oread("C", 5))
    .expect(hProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "C"
      and o.log.get(6) == { kind: "hand", sess: "A", to: "B", num: 6 } and o.log.get(7) == { kind: "hand", sess: "B", to: "C", num: 7 })
  run writebackOrderFaultTest = hTail.expect(not(VP1R) and walk(o, "A", o.last + 1).end == "")
  run writebackNumberFaultTest = hTail.then(oread("C", 5))
    .expect(hProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "C" and o.log.get(5).num == 5
      and o.log.get(6) == { kind: "hand", sess: "A", to: "B", num: 5 } and o.log.get(7) == { kind: "hand", sess: "B", to: "C", num: 6 })


  run writebackLeftOutFaultTest = oinitHeld(true).then(olose(4)).then(omsg("A")).then(ofan).then(owriteBack)
    .expect(not(VP1R) and o.copies.get(5).box == "A" and walk(o, "A", o.last + 1).end == "A")




  action hLateWrite: bool = oinitHeld(false).then(oend("B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tHeld("B", "A")).then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(tWrite("B", "A")).then(tDone("B", "A"))
    .then(pStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A"))
  run lateWriteRepairedCaseTest = hLateWrite.then(tWrite("C", "A")).then(tDone("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("C", 8))
    .expect(hProps and o.rec.looks == Set() and reached(o, 8) and walk(o, "A", o.last + 1).end == "C")
  run olderLeftFaultTest = hLateWrite.then(omsg("A")).then(ofan).then(ofan).then(ofan)
    .expect(o.rec.looks == Set() and not(VP1R) and not(LateWriteRepaired))


  action hA: bool = oinitWay("pmh").then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A")).then(tHeld("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(tWrite("B", "A")).then(tDone("B", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
  run hAWaitCaseTest = hA.expect(hProps and not(noOlderTarget) and o.rec.looks == Set(("B", "A")))
  run hACaseTest = hA.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tStop("C", "A")).then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(oread("C", 6)).expect(hProps and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))

  run hBCaseTest = oinitWay("pmh").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 6))
    .expect(hProps and noRetryOlder and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))


  action hC: bool = oinitWay("pmh").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(otry("C", "B"))
  run hCLateCaseTest = hC.expect(hProps and not(noLateLook) and o.rec.looks == Set(("B", "A")))
  run hCCaseTest = hC.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(otry("C", "A"))
    .expect(hProps and o.rec.looks == Set() and walk(o, "A", o.last + 1).end == "C" and o.rec.names.get("C").contains("A"))


  action hD: bool = oinitHeld(false).then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(otry("C", "B")).then(pMove1(1, "B", "A"))
    .then(pMove1(2, "B", "A")).then(pMove2(1)).then(osignin("B")).then(tStart("B", "A")).then(pMove2(2))
  run hDCaseTest = hD.expect(hProps and o.rec.looks == Set(("B", "A"), ("C", "A"), ("C", "B")))


  run hDCFirstCaseTest = hD.then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(tNote("B", "A")).then(tHeld("B", "A")).then(tOut("B", "A"))
    .expect(hProps and not(noHeldB) and o.rec.looks == Set(("C", "B")) and walk(o, "A", o.last + 1).end == "C"
      and not(o.rec.names.get("B").contains("A")) and o.notices == Set(("B", "A", "C", true)))


  action hDB: bool = hD.then(tNote("B", "A")).then(otry("B", "A")).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tHeld("C", "A"))
  run hDBFirstCaseTest = hDB.expect(hProps and walk(o, "A", o.last + 1).end == "B" and o.rec.names.get("C").contains("A")
    and o.rec.looks == Set(("C", "A"), ("C", "B")) and activeLooks(o) == Set() and o.notices == Set())


  run hECaseTest = hDB.then(oend("B")).then(pStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(pStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("C", 9))
    .expect(hProps and not(noE) and o.rec.looks == Set() and o.dlv == Set((9, "C", "turn")))

  run hE2CaseTest = oinitHeld(true).then(osignin("B")).then(oend("B")).then(pStart("C", "B")).then(tNote("C", "B"))
    .then(otry("C", "B")).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 9))
    .expect(hProps and not(noE) and o.dlv == Set((9, "C", "turn")))


  action hF: bool = oinitHeld(true).then(osignin("B")).then(oend("C")).then(tStart("D", "C")).then(tNote("D", "C"))
    .then(otry("D", "C")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
  run hFHoldCaseTest = hF.expect(hProps and o.rec.names.get("D").contains("A") and walk(o, "A", o.last + 1).end == "B"
    and not(canRead(o, "D", 9)) and o.copies.get(9).box == "B")

  run hFCaseTest = hF.then(oend("B")).then(pMove1(1, "C", "B")).then(pMove2(1)).then(pStart("D", "B"))
    .then(tNote("D", "B")).then(otry("D", "B")).then(ofan).then(oread("D", 9))
    .expect(hProps and not(noF) and o.rec.looks == Set() and o.dlv == Set((9, "D", "turn")))


  action hG: bool = oinitHeld(false).then(tStart("B", "A")).then(tNote("B", "A")).then(otry("B", "A")).then(oend("B"))
    .then(tStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A")).then(tOut("C", "A"))
  run hGCaseTest = hG.expect(hProps and not(noG) and o.rec.looks == Set() and not(o.rec.names.get("C").contains("A"))
    and o.notices == Set(("C", "A", "B", false)) and o.last == 5)
  run hGLaterCaseTest = hG.then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 7))
    .expect(hProps and walk(o, "A", o.last + 1).end == "C" and o.dlv == Set((7, "C", "turn")))




  action hH: bool = oinitHeld(false).then(omsg("A")).then(ofan).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(otry("B", "A")).then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B")).then(tStart("C", "A"))
    .then(tNote("C", "A")).then(tHeld("C", "A"))
  run hHStayCaseTest = hH.expect(hProps and not(noHStay) and o.rec.names.get("C").contains("A"))
  run hHCaseTest = hH.then(otry("C", "B")).then(pStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A"))
    .then(ofan).then(ofan).then(oread("C", 5))
    .expect(hProps and o.rec.looks == Set() and o.rec.names.get("C").contains("A") and o.dlv == Set((5, "C", "turn")))



  run outWhateverTest = hH.then(tOut("C", "A")).then(otry("C", "B")).then(ofan).then(ofan)
    .expect(VP1 and not(VP1R) and quiet(o) and not(o.rec.names.get("C").contains("A")))



  action hH2: bool = oinitHeld(false).then(tStart("B", "A")).then(tNote("B", "A")).then(otry("B", "A")).then(oend("B"))
    .then(tStart("C", "A")).then(tNote("C", "A")).then(tStart("C", "B")).then(tNote("C", "B")).then(tStart("D", "B"))
    .then(tNote("D", "B")).then(tHeld("C", "A"))
  run hH2CaseTest = hH2.then(otry("D", "B")).then(tHeld("C", "B")).then(tOut("C", "B")).then(pStart("C", "A"))
    .then(tNote("C", "A")).then(tHeld("C", "A")).then(tOut("C", "A")).then(oend("D"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan)
    .expect(hProps and VP1R and not(noH2) and o.rec.looks == Set() and not(o.rec.names.get("C").contains("A")))



  run doneWhileNamedTest = hH2.then(otry("D", "B")).then(tHeld("C", "B")).then(tOut("C", "B")).then(oend("D"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan)
    .expect(quiet(o) and not(VP1R))





  action hI: bool = oinitHeld(false).then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A")).then(tHeld("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(tWrite("B", "A")).then(tDone("B", "A")).then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A"))
    .then(tNote("C", "A")).then(tHeld("C", "A")).then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
    .then(ofan).then(tWrite("C", "A"))
  run hILimitCaseTest = hI.expect(NoTakeLive and o.took == Set() and o.limit == Set(("B", "A"))
    and walk(o, "A", o.last + 1).end == "C")
  run hICaseTest = hI.then(tDone("C", "A")).then(obeat("B", "A")).then(ofan).then(oread("B", 8))
    .expect(hProps and quiet(o) and o.notices == Set(("B", "A", "C", true)) and o.dlv == Set((8, "B", "turn")))


  run writeOverLiveTest = hD.then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(tNote("B", "A")).then(tHeld("B", "A")).then(tWrite("B", "A")).then(pStart("B", "A")).then(tNote("B", "A"))
    .then(tHeld("B", "A")).then(tWrite("B", "A")).expect(not(NoTakeLive))


  action endSelf: bool = oinitHeld(false).then(omsg("A")).then(ofan)
  run p1EndSelfStateCaseTest = endSelf.expect(hProps and quiet(o) and placedBy(o, 5, 2)
    and walk(o, "A", o.last + 1).end == "A")
  run p1EndSelfCaseTest = endSelf.then(tStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A")).then(ofan)
    .then(oread("C", 5)).expect(hProps and o.dlv == Set((5, "C", "turn")))


  action endGone: bool = oinitHeld(false).then(omsg("A")).then(ofan).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(otry("B", "A")).then(oend("B"))
  run p1EndGoneStateCaseTest = endGone.expect(hProps and quiet(o) and placedBy(o, 5, 2)
    and walk(o, "A", o.last + 1).end == "B")
  run p1EndGoneCaseTest = endGone.then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B")).then(ofan)
    .then(ofan).then(oread("C", 5)).expect(hProps and o.rec.names.get("C").contains("A") and o.dlv == Set((5, "C", "turn")))




  action hLate: bool = oinitHeld(true).then(osignin("B")).then(oend("B")).then(oend("C")).then(tStart("C", "A"))
    .then(tNote("C", "A")).then(pStart("C", "B")).then(tNote("C", "B")).then(tHeld("C", "B")).then(tStart("D", "C"))
    .then(tNote("D", "C")).then(tHeld("D", "C")).then(tWrite("D", "C")).then(tWrite("C", "B")).then(tHeld("C", "A"))
    .then(tStart("D", "B")).then(tNote("D", "B")).then(tHeld("D", "B")).then(tWrite("D", "B")).then(tWrite("C", "A"))
  run lateHandoverExceptionCaseTest = hLate.expect(NoTakeLive and o.limit == Set(("D", "A"))
    and o.pend == Set(("D", "A")) and o.lateMax == 1 and walk(o, "A", o.last + 1).dead)
  run exceptionSigninOnlyFaultTest = hLate.expect(not(NoTakeLive))
}



module wayAListRuns {
  import wayAOpenBoth.*
  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  val lProps: bool = VP1R and VP2R and VP3L and LateWriteRepaired and ResignedLookKeptL and NoTakeLive and NoStrandedL
    and LateLookOpen and LateLeadsLive and FiveComes

  action lEnd(s: str): bool = leRead(s).then(leRec(s)).then(leUnf(s)).then(leDel(s))
  action lTry(t: str, s: str): bool = lNote(t, s).then(lHeld(t, s)).then(lWrite(t, s))

  action roomOne: bool = o' = { ...o, base: o.base + 1 }


  action lRace: bool = oinitListP(false).then(omsg("A")).then(ofan).then(lAsk("B", "A")).then(lNote("B", "A"))
  run unfAfterHandCaseTest = lRace.then(lHeld("B", "A")).then(lWrite("B", "A")).then(lEnd("A")).then(oread("B", 5))
    .expect(lProps and reached(o, 5) and o.unf.get("B") == Set("A"))



  run unfBeforeHandFaultTest = lRace.then(hbRead("B")).then(lHeld("B", "A")).then(lWrite("B", "A")).then(hbWrite("B"))
    .then(lEnd("A")).expect(not(NoStrandedL))




  action lStale: bool = oinitListP(true).then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(oend("B"))
    .then(hbRead("C")).then(ofive("B")).then(lPass("C", "B")).then(lTry("C", "B")).then(lEnd("B")).then(hbWrite("C"))
  run unfWrittenAgainCaseTest = lStale.then(oread("C", 8))
    .expect(lProps and reached(o, 8) and o.unf.get("C") == Set("A", "B"))
  run unfWriteSkippedFaultTest = lStale.expect(not(NoStrandedL))





  action lOver: bool = oinitListP(false).then(omsg("A")).then(ofan).then(lAsk("B", "A")).then(lTry("B", "A"))
    .then(lEnd("A")).then(oend("B")).then(lAsk("C", "B")).then(lTry("C", "B")).then(lEnd("B"))
  run signinOverHandCaseTest = lOver.then(osignin("B")).then(oread("B", 5)).expect(lProps and reached(o, 5))
  run outOverHandFaultTest = lOver.then(hbRead("B")).then(osignin("B")).then(hbWrite("B")).expect(not(NoStrandedL))



  action lNowhere: bool = oinitListP(false).then(lAsk("B", "A")).then(lNote("B", "A")).then(lHeld("B", "A"))
    .then(oend("B")).then(lAsk("D", "B")).then(lTry("D", "B")).then(lEnd("B")).then(lWrite("B", "A"))
  run nowhereKeepsLookCaseTest = lNowhere.then(lPass("D", "A")).then(lTry("D", "A")).then(lEnd("A"))
    .expect(lProps and walk(o, "A", o.last + 1).end == "D" and o.unf.get("D").contains("A"))
  run lookEndsNowhereFaultTest = lNowhere.then(lEnd("A")).expect(not(LateWriteRepaired))



  action lFirstGone: bool = oinitListP(false).then(lAsk("B", "A")).then(tStop("B", "A")).then(oend("B"))
    .then(lAsk("C", "A"))
  run firstGoneCaseTest = lFirstGone.then(lPass("C", "A")).then(lTry("C", "A")).then(lEnd("A"))
    .expect(lProps and o.lk.get("A") == [] and o.notices.contains(("B", "A", "C", true))
      and walk(o, "A", o.last + 1).end == "C")
  run walkStopsFirstFaultTest = lFirstGone.expect(not(VP3L))

  run firstReplacedCaseTest = lFirstGone.then(lAsk("D", "B")).then(lTry("D", "B")).then(lEnd("B")).then(lPass("D", "A"))
    .then(lTry("D", "A")).then(lEnd("A"))
    .expect(lProps and walk(o, "A", o.last + 1).end == "D" and o.notices.contains(("C", "A", "D", true)))




  action lNoRecord: bool = oinitNoRecord.then(ofan).then(ofan).then(lEnd("A"))
  run readerRecordCaseTest = lNoRecord.then(oread("B", 5))
    .expect(lProps and reached(o, 5) and o.rec.names.get("B").contains("A"))
  run noReaderRecordFaultTest = lNoRecord.expect(not(NoStrandedL))
  run noReaderRecordReplacedFaultTest = lNoRecord.then(oend("B")).then(lAsk("C", "B")).then(lTry("C", "B"))
    .then(lEnd("B")).expect(not(NoStrandedL) and not(o.rec.names.get("C").contains("A")))






  action lLate: bool = oinitListP(true).then(osignin("B")).then(oend("B")).then(ofive("B")).then(lPass("C", "B"))
    .then(lNote("C", "B")).then(lHeld("C", "B")).then(lAsk("C", "A")).then(lNote("C", "A")).then(oend("C"))
    .then(lAsk("D", "C")).then(lTry("D", "C")).then(lWrite("C", "B")).then(lHeld("C", "A")).then(lPass("D", "B"))
    .then(lTry("D", "B")).then(lWrite("C", "A"))



  run lateWriteToEndCaseTest = lLate.then(roomOne).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan)
    .then(ofan).then(ofan).then(lPass("D", "A")).then(lNote("D", "A")).then(lHeld("D", "A")).then(roomOne)
    .then(lWrite("D", "A")).then(lEnd("A")).then(lEnd("B")).then(lEnd("C")).then(oread("D", 12)).then(obeat("D", "A"))
    .expect(lProps and quiet(o) and o.dlv == Set((12, "D", "turn"))
      and o.notices.exists(m => m._1 == "D" and m._2 == "A") and o.lateMax == 1 and o.took == Set())
  run lateWriteStateCaseTest = lLate.expect(lProps and o.limit == Set(("D", "A")) and o.lateNames == Set("A")
    and walk(o, "A", o.last + 1).dead and o.lk.get("A") == ["C"])

  run lookDoneWithWriteFaultTest = lLate.expect(not(LateLookOpen))
  run listExceptionSigninOnlyFaultTest = lLate.expect(not(NoTakeLive))



  action lWait: bool = oinitListP(true).then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(oend("B"))
  run fiveWaitCaseTest = lWait.expect(lProps and wait5(o) and not(quiet(o)) and fiveDue(o, "B"))
  run fivePassCaseTest = lWait.then(ofive("B"))
    .expect(lProps and not(wait5(o)) and passable(o, "B") and passTo(o, "B") == "C")


  run fiveReaderGoneCaseTest = lWait.then(oend("C")).then(ofive("B"))
    .expect(lProps and quiet(o) and o.lk.get("B") == ["C"] and placedBy(o, 8, 2))

  run fiveNeverFaultTest = lWait.expect(not(FiveComes))


  action scriptReturn(s: str): bool = all { not(o.live.get(s)), o' = signedIn(o, s) }
  action scriptMsg(n: str): bool = o' = appended(o, { kind: "msg", sess: n, to: "", num: 0 })




  action lGone1: bool = oinitListP(false).then(lAsk("C", "A")).then(lNote("C", "A")).then(oend("D"))
    .then(lAsk("B", "A")).then(tStop("C", "A")).then(lPass("C", "A")).then(tStop("C", "A")).then(lPass("C", "A"))
    .then(omsg("A")).then(lNote("C", "A")).then(oend("C")).then(ofan).then(lHeld("C", "A")).then(oend("B"))
    .then(lAsk("D", "B")).then(osignin("B")).then(ofan).then(oend("B")).then(lAsk("D", "C")).then(tStop("D", "B"))
    .then(osignin("B")).then(ofan).then(lNote("D", "C")).then(lHeld("D", "C")).then(oend("B")).then(lWrite("D", "C"))
    .then(lWrite("C", "A")).then(ofan).then(leRead("C")).then(ofan).then(leRec("C")).then(leUnf("C")).then(leDel("C"))
  run gone1StateCaseTest = lGone1.expect(lProps and quiet(o) and placedBy(o, 5, 2) and walk(o, "A", o.last + 1).dead
    and o.lk.get("A") == ["C", "B"] and OS.forall(s => not(o.live.get(s))) and o.nwMax == 1)



  run gone1BackBCaseTest = lGone1.then(roomOne).then(scriptReturn("B")).then(lPass("B", "A")).then(lNote("B", "A"))
    .then(lHeld("B", "A")).then(roomOne).then(lWrite("B", "A")).then(lEnd("A")).then(oread("B", 5))
    .expect(lProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "B" and o.lk.get("A") == []
      and o.nwRun.get("A") == 0)
  run gone1BackCCaseTest = lGone1.then(roomOne).then(scriptReturn("C")).then(lEnd("A")).then(oread("C", 5))
    .expect(lProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "C" and o.lk.get("A") == [])
  run gone1BackDCaseTest = lGone1.then(roomOne).then(scriptReturn("D")).then(lPass("D", "A")).then(lNote("D", "A"))
    .then(lHeld("D", "A")).then(roomOne).then(lWrite("D", "A")).then(lEnd("A")).then(oread("D", 5))
    .expect(lProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "D" and o.lk.get("A") == [])





  action lGone2: bool = oinitListP(true).then(lAsk("D", "B")).then(hbRead("C")).then(omsg("A")).then(lNote("D", "B"))
    .then(osignin("B")).then(oend("D")).then(ofan).then(oend("B")).then(ofan).then(ofetch("C", 7)).then(ogive("C", 7))
    .then(osignin("B")).then(oend("B")).then(orcpt("C", 7)).then(ofive("B")).then(lPass("C", "B"))
    .then(lHeld("D", "B")).then(tStop("D", "B")).then(lNote("C", "B")).then(hbWrite("C")).then(lHeld("C", "B"))
    .then(ofan).then(oend("C")).then(lAsk("D", "C")).then(lNote("D", "C")).then(lHeld("D", "C")).then(lWrite("D", "C"))
    .then(leRead("C")).then(lWrite("C", "B")).then(ofan).then(ofan).then(leRec("C")).then(leUnf("C")).then(leDel("C"))
  run gone2StateCaseTest = lGone2.expect(lProps and quiet(o) and walk(o, "A", o.last + 1).dead
    and walk(o, "B", o.last + 1).dead and o.lk.get("A") == [] and o.lk.get("B") == ["D", "C"]
    and OS.forall(s => not(o.live.get(s))) and o.nwMax == 1)



  action lGone2Mail: bool = lGone2.then(roomOne).then(scriptMsg("A")).then(roomOne).then(omsg("B")).then(ofan)
    .then(ofan)
  run gone2BackDCaseTest = lGone2Mail.then(roomOne).then(scriptReturn("D")).then(lPass("D", "B"))
    .then(lNote("D", "B")).then(lHeld("D", "B")).then(roomOne).then(lWrite("D", "B")).then(lEnd("B"))
    .then(oread("D", 12)).then(oread("D", 13))
    .expect(lProps and reached(o, 12) and reached(o, 13) and walk(o, "A", o.last + 1).end == "D"
      and o.lk.get("B") == [])
  run gone2BackCCaseTest = lGone2Mail.then(roomOne).then(scriptReturn("C")).then(lEnd("B"))
    .then(oread("C", 12)).then(oread("C", 13))
    .expect(lProps and reached(o, 12) and reached(o, 13) and walk(o, "A", o.last + 1).end == "C"
      and o.lk.get("B") == [])



  run gone1BackBNoPassFaultTest = lGone1.then(roomOne).then(scriptReturn("B")).expect(not(VP3L))
  run gone1BackDNoPassFaultTest = lGone1.then(roomOne).then(scriptReturn("D")).expect(not(VP3L))
  run gone2BackDNoPassFaultTest = lGone2.then(roomOne).then(scriptReturn("D")).expect(not(VP3L))




  action lMark: bool = oinitListP(false).then(lAsk("C", "A")).then(oend("D")).then(omsg("A")).then(ofan)
    .then(lNote("C", "A")).then(tStop("C", "A")).then(lPass("C", "A")).then(lAsk("B", "A")).then(tStop("C", "A"))
    .then(lPass("C", "A")).then(tStop("C", "A")).then(lPass("C", "A")).then(lNote("C", "A")).then(oend("C"))
    .then(lPass("B", "A")).then(lNote("B", "A")).then(oend("B")).then(lAsk("C", "B")).then(lHeld("C", "A"))
    .then(tStop("B", "A")).then(tStop("C", "B")).then(lWrite("C", "A")).then(ofan).then(leRead("A"))
    .then(osignin("B")).then(leRec("A")).then(ofan).then(leUnf("A")).then(leDel("A"))
  run markAtNoticeCaseTest = lMark.expect(lProps and quiet(o) and o.rec.marks.get("B") == Set("A")
    and o.notices.contains(("B", "A", "C", false)))

  run lookEndSilentFaultTest = lMark.expect(not(VP1R))




  action lNoteLate: bool = oinitListP(true).then(omsg("A")).then(oend("C")).then(lAsk("D", "B")).then(lEnd("B"))
    .then(ofan).then(lNote("D", "B")).then(tStop("D", "B"))
  run noteAfterNoticeCaseTest = lNoteLate.expect(lProps and quiet(o) and o.rec.marks.get("D") == Set("A", "B")
    and o.notices.contains(("D", "B", "C", false)))
  run noteAfterNoticeSilentFaultTest = lNoteLate.expect(quiet(o) and not(VP1R))





  action lTwoTries: bool = oinitListP(false).then(lAsk("C", "A")).then(lNote("C", "A")).then(lHeld("C", "A"))
    .then(lAsk("B", "A")).then(oend("C")).then(lPass("B", "A")).then(lNote("B", "A")).then(lHeld("B", "A"))
    .then(lAsk("D", "C")).then(lTry("D", "C")).then(oend("B")).then(lAsk("D", "B")).then(lTry("D", "B"))
    .then(lWrite("C", "A")).then(lWrite("B", "A"))
  run twoTriesOneStallCaseTest = lTwoTries.expect(lProps and o.nwMax == 1 and o.last == 7
    and walk(o, "A", o.last + 1).dead and o.procSt.get(("B", "A")) == "idle")
  run writeWithoutConditionFaultTest = lTwoTries.expect(o.nwMax == 2 and o.last == 8)



  run secondTryAfterWriteCaseTest = oinitListP(false).then(lAsk("C", "A")).then(lNote("C", "A")).then(lHeld("C", "A"))
    .then(lAsk("B", "A")).then(oend("C")).then(lAsk("D", "C")).then(lTry("D", "C")).then(lWrite("C", "A"))
    .then(oend("D")).then(lPass("B", "A")).then(lNote("B", "A")).then(lHeld("B", "A")).then(oend("B"))
    .then(lAsk("D", "B")).then(lTry("D", "B")).then(lWrite("B", "A"))
    .expect(lProps and o.nwMax == 2 and o.last == 8 and walk(o, "A", o.last + 1).dead
      and OS.forall(s => not(o.live.get(s))))
}























module wayABehind {
  import waFault.*

  pure val N = 5
  pure val L0 = Set("A")
  pure val STOPS = 2
  pure val AGES = 3

  type LEnt = { kind: str, topics: Set[str] }


  type Row = { num: int, place: int }
  type Mark = { on: bool, place: int, list: Set[str] }




  type Rd = { up: bool, pos: int, list: Set[str], buf: List[int], known: int, seen: int, top: int }

  var log: List[LEnt]


  var mbox: List[int]
  var row: Row
  var mark: Mark
  var rd: Rd
  var stops: int

  var first: int

  var fresh: bool


  var waited: bool


  var lost: bool

  var signed: bool

  var aged: int
  var pre: int

  pure val ENTS: Set[LEnt] = Set(
    { kind: "msg", topics: Set("A") }, { kind: "msg", topics: Set("B") },
    { kind: "list", topics: Set("A", "B") }, { kind: "list", topics: Set("A") },
  )
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def pl(x: int): int = if (x < 0) 0 - x else x

  pure def listAt(l: List[LEnt], p: int): Set[str] =
    range(0, p).foldl(L0, (acc, i) => if (l[i].kind == "list") l[i].topics else acc)

  pure def owed(l: List[LEnt], p: int): bool = l[p - 1].kind == "msg" and l[p - 1].topics.subseteq(listAt(l, p))
  pure def inList(xs: List[int], p: int): bool = xs.indices().exists(i => xs[i] == p)

  pure def tells(xs: List[int], p: int): bool = xs.indices().exists(i => xs[i] < 0 and p <= 0 - xs[i])
  def copied(p: int): bool = inList(mbox, p)
  def lastPlace: int = if (mbox.length() == 0) 0 else pl(mbox[mbox.length() - 1])

  def startAt: int = if (FAULT == "start-at-row") row.place else mark.place

  action unchangedAll = all {
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, first' = first, fresh' = fresh,
    waited' = waited, lost' = lost, signed' = signed, aged' = aged, pre' = pre,
  }
  action keepWorld = all { log' = log, first' = first, fresh' = fresh, waited' = waited, lost' = lost, aged' = aged, pre' = pre }

  action initWith(l: List[LEnt], f: bool): bool = all {
    log' = l, mbox' = [], row' = { num: 0, place: 0 }, mark' = { on: true, place: 0, list: L0 },
    rd' = { up: true, pos: 0, list: L0, buf: [], known: 0, seen: 0, top: 0 }, stops' = 0, first' = 1, fresh' = f,
    waited' = false, lost' = false, signed' = false, aged' = 1, pre' = 0,
  }
  action init =
    nondet es = 1.to(N).setOfMaps(ENTS).oneOf()
    nondet f = Set(false, true).oneOf()
    initWith(range(1, N + 1).foldl([], (acc, i) => acc.append(es.get(i))), f)


  action age: bool = all {
    aged <= AGES, aged' = aged + 1, first' = max2(first, aged + 1),
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, fresh' = fresh, waited' = waited,
    lost' = lost, signed' = signed, pre' = pre,
  }

  action lose: bool = all {
    not(lost), first' = N + 1, lost' = true,
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, fresh' = fresh, waited' = waited,
    signed' = signed, aged' = aged, pre' = pre,
  }

  action tenMinutes: bool = all {
    fresh, not(waited), waited' = true, pre' = aged,
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, first' = first, fresh' = fresh,
    lost' = lost, signed' = signed, aged' = aged,
  }




  def isNew: bool = fresh and row.num == 0
  def onAt(f: int): Rd =
    val g = f - 1
    val tell = (not(isNew) or (waited and FAULT != "new-never-told")) and row.place < g and FAULT != "mark-not-compared"
    { ...rd, pos: g, list: listAt(log, g), buf: if (tell) rd.buf.append(0 - g) else rd.buf, seen: 0 }



  action read: bool =
    val p = rd.pos + 1
    val e = log[p - 1]
    val adds = e.kind == "msg" and e.topics.subseteq(rd.list) and p > row.place
      and (FAULT == "refusal-drops-first-only" or p > rd.top)
    all {
      rd.up, not(signed), rd.seen == 0, rd.pos < N,
      rd' =
        if (p < first) (if (FAULT == "gap-without-look") onAt(first) else { ...rd, seen: first })
        else { ...rd, pos: p, list: if (e.kind == "list") e.topics else rd.list, buf: if (adds) rd.buf.append(p) else rd.buf },
      mbox' = mbox, row' = row, mark' = mark, stops' = stops, signed' = signed, keepWorld,
    }

  action look: bool = all {
    rd.up, not(signed), rd.seen > 0,
    if (lost) all { signed' = true, rd' = rd } else all { signed' = false, rd' = onAt(rd.seen) },
    mbox' = mbox, row' = row, mark' = mark, stops' = stops, keepWorld,
  }




  pure def notAbove(buf: List[int], top: int): List[int] = buf.select(x => pl(x) > top)
  action writeCopy: bool =
    val p = rd.buf.head()
    all {
      rd.up, not(signed), rd.buf.length() > 0,
      if (mbox.length() == rd.known) all { mbox' = mbox.append(p), rd' = { ...rd, buf: rd.buf.tail(), known: rd.known + 1 } }
      else all { mbox' = mbox, rd' = { ...rd, known: mbox.length(), top: max2(rd.top, lastPlace),
        buf: if (FAULT == "refusal-drops-first-only") (if (lastPlace >= pl(p)) rd.buf.tail() else rd.buf)
          else notAbove(rd.buf, lastPlace) } },
      row' = row, mark' = mark, stops' = stops, signed' = signed, keepWorld,
    }

  action writeRow: bool = all {
    rd.up, not(signed), rd.known > row.num, rd.known <= mbox.length(),
    row' = { num: rd.known, place: pl(mbox[rd.known - 1]) },
    mbox' = mbox, mark' = mark, rd' = rd, stops' = stops, signed' = signed, keepWorld,
  }


  action rewriteMark: bool =
    val nm = if (FAULT == "mark-to-read-place") { ...mark, place: rd.pos, list: rd.list }
      else { ...mark, place: row.place, list: listAt(log, row.place) }
    all {
      rd.up, not(signed), mark.on, nm != mark, mark' = nm,
      mbox' = mbox, row' = row, rd' = rd, stops' = stops, signed' = signed, keepWorld,
    }
  action stop: bool = all {
    rd.up, stops < STOPS, rd' = { ...rd, up: false }, stops' = stops + 1,
    mbox' = mbox, row' = row, mark' = mark, signed' = signed, keepWorld,
  }

  action start: bool = all {
    not(rd.up), mark.on, rd' = { up: true, pos: startAt, list: mark.list, buf: [], known: row.num, seen: 0, top: 0 },
    mbox' = mbox, row' = row, mark' = mark, stops' = stops, signed' = signed, keepWorld,
  }

  action catchUp: bool = all {
    rd.up, not(signed), mark.on, rd.pos == N, rd.buf.length() == 0, row.num == mbox.length(),
    mark' = { ...mark, on: false },
    mbox' = mbox, row' = row, rd' = rd, stops' = stops, signed' = signed, keepWorld,
  }
  action idle: bool = all { not(mark.on) or signed, unchangedAll }
  action step = any { read, look, writeCopy, writeRow, rewriteMark, stop, start, catchUp, age, lose, tenMinutes, idle }





  val BehindNoLoss: bool = 1.to(N).forall(p => not(owed(log, p)) or copied(p) or tells(mbox, p) or signed
    or (fresh and p < (if (waited) pre else aged)) or (
      if (not(mark.on)) false
      else if (rd.up) inList(rd.buf, p) or tells(rd.buf, p) or p > rd.pos
      else p > max2(startAt, row.place)))
  val BehindNoRepeat: bool = mbox.indices().forall(i => mbox.indices().forall(j => i == j or mbox[i] != mbox[j]))
  val BehindOrder: bool = mbox.indices().forall(i => mbox.indices().forall(j => i >= j or pl(mbox[i]) < pl(mbox[j])))

  val BehindNoEarlyGap: bool = not(fresh) or waited or mbox.indices().forall(i =>
    mbox[i] >= 0 or mbox.indices().exists(j => j < i and mbox[j] >= 0))

  val BehindNoGapForLoss: bool = mbox.indices().forall(i => mbox[i] >= 0 or 0 - mbox[i] < aged)
  val behindChecks: bool = BehindNoLoss and BehindNoRepeat and BehindOrder and BehindNoEarlyGap and BehindNoGapForLoss



  val movedStopSeen: bool = not(rd.up) and mark.place > 0
  val copyRowStopSeen: bool = not(rd.up) and mbox.length() > row.num
  val addedBetweenSeen: bool = not(rd.up) and range(mark.place, row.place).foldl(false, (acc, i) =>
    acc or (log[i].kind == "list" and log[i].topics != mark.list))
  val caughtUpSeen: bool = not(mark.on) and stops > 0
  val agedGapSeen: bool = mbox.indices().exists(i => mbox[i] < 0)
  val lostSignSeen: bool = signed
  val noMovedStop: bool = not(movedStopSeen)
  val noCopyRowStop: bool = not(copyRowStopSeen)
  val noAddedBetween: bool = not(addedBetweenSeen)
  val noCaughtUp: bool = not(caughtUpSeen)
  val noAgedGap: bool = not(agedGapSeen)
  val noLostSign: bool = not(lostSignSeen)
}



module wayABehindRuns {
  import wayABehind.*

  pure val mA: LEnt = { kind: "msg", topics: Set("A") }
  pure val mB: LEnt = { kind: "msg", topics: Set("B") }
  pure val lAB: LEnt = { kind: "list", topics: Set("A", "B") }

  run copyRowStopCaseBehind =
    initWith([mA, mA, mB, mA, mA], false).then(read).then(writeCopy).then(writeRow).then(rewriteMark)
      .then(read).then(writeCopy).then(stop).then(start).then(read).then(writeCopy).then(writeRow)
      .then(read).then(read).then(writeCopy).then(writeRow).then(read).then(writeCopy).then(writeRow).then(catchUp)
      .expect(behindChecks and not(mark.on) and mbox == [1, 2, 4, 5])


  action addedBefore: bool =
    initWith([mA, lAB, mB, mA, mB], false).then(read).then(writeCopy).then(writeRow).then(rewriteMark)
      .then(read).then(read).then(writeCopy).then(writeRow).then(stop).then(start)
  run addedBetweenCaseBehind =
    addedBefore.then(read).then(read).then(read).then(read).then(writeCopy).then(writeRow).then(writeCopy)
      .then(writeRow).then(catchUp).expect(behindChecks and not(mark.on) and mbox == [1, 3, 4, 5])

  run startAtRowFaultBehind = addedBefore.then(read).then(read).expect(not(BehindNoLoss))


  run readPlaceFaultBehind =
    initWith([mA, mA, mA, mA, mA], false).then(read).then(read).then(writeCopy).then(writeRow).then(rewriteMark).then(stop)
      .expect(not(BehindNoLoss))

  run readPlaceCaseBehind =
    initWith([mA, mA, mA, mA, mA], false).then(read).then(read).then(writeCopy).then(writeRow).then(rewriteMark).then(stop)
      .then(start).then(read).then(writeCopy).then(writeRow).expect(behindChecks and mbox == [1, 2])



  action agedMark: bool = initWith([mA, mA, mA, mA, mA], false).then(age).then(age).then(read).then(look)
  run agedMarkCaseBehind =
    agedMark.then(writeCopy).then(writeRow).then(read).then(writeCopy).then(writeRow).then(read).then(writeCopy)
      .then(writeRow).then(read).then(writeCopy).then(writeRow).then(catchUp)
      .expect(behindChecks and not(mark.on) and mbox == [-2, 3, 4, 5])

  run agedMarkFaultBehind = agedMark.expect(not(BehindNoLoss))


  run lostMarkCaseBehind =
    initWith([mA, mA, mA, mA, mA], false).then(lose).then(read).then(look).expect(behindChecks and signed and mbox == [])


  run lostMarkFaultBehind =
    initWith([mA, mA, mA, mA, mA], false).then(lose).then(read).then(writeCopy).expect(not(BehindNoGapForLoss))


  run newSessionCaseBehind =
    initWith([mA, mA, mA, mA, mA], true).then(age).then(age).then(read).then(look).then(read).then(writeCopy)
      .then(writeRow).then(read).then(writeCopy).then(writeRow).then(read).then(writeCopy).then(writeRow).then(catchUp)
      .expect(behindChecks and not(mark.on) and mbox == [3, 4, 5])


  action lateNew: bool = initWith([mA, mA, mA, mA, mA], true).then(tenMinutes).then(age).then(age).then(read).then(look)
  run lateNewCaseBehind = lateNew.then(writeCopy).then(writeRow).expect(behindChecks and mbox == [-2])

  run lateNewFaultBehind = lateNew.expect(not(BehindNoLoss))




  action refusedRestart: bool = initWith([mA, mA, mA, mA, mA], false).then(read).then(writeCopy).then(read)
    .then(writeCopy).then(stop).then(start).then(read).then(read).then(writeCopy)
  run refusedRestartCaseBehind = refusedRestart.expect(behindChecks and mbox == [1, 2] and rd.buf == [])
  run refusalDropsFirstOnlyFaultBehind = refusedRestart.then(writeCopy).expect(not(BehindNoRepeat))


  action refusedEarly: bool = initWith([mA, mA, mA, mA, mA], false).then(read).then(writeCopy).then(read)
    .then(writeCopy).then(stop).then(start).then(read).then(writeCopy).then(read)
  run refusedEarlyCaseBehind = refusedEarly.expect(behindChecks and mbox == [1, 2] and rd.buf == [])
  run refusedEarlyFaultBehind = refusedEarly.then(writeCopy).expect(not(BehindNoRepeat))
}















module wayARow {
  import waFault.*

  pure val AGE = 72
  pure val AGE71 = 71
  pure val ROWLIFE = if (FAULT == "row-lives-72") 72 else 144

  type RItem = { t: int, gap: bool }




  type RState = {
    now: int, items: List[RItem], first: int, row: { on: bool, num: int, ct: int, at: int }, present: bool,
    still: bool, listAt: int, place: int, answer: str, signed: bool,
  }
  var rs: RState


  action rinit: bool = rs' = {
    now: 0, items: [], first: 1, row: { on: true, num: 0, ct: 0, at: 0 }, present: true, still: false, listAt: 0,
    place: 0, answer: "", signed: false,
  }

  action rpass(h: int): bool =
    val t = rs.now + h
    rs' = {
      ...rs, now: t, first: rs.items.indices().fold(1, (f, i) => if (rs.items[i].t + AGE <= t) f + 1 else f),
      row: { ...rs.row, on: rs.row.on and t < rs.row.at + ROWLIFE },
    }


  def met(s: RState): RState =
    if (s.row.on) { ...s, row: { ...s.row, at: s.now, ct: if (FAULT == "renewal-time-as-copy") s.now else s.row.ct } }
    else {
      ...s, items: s.items.append({ t: s.now, gap: true }),
      row: { on: true, num: s.items.length() + 1, ct: s.now, at: s.now },
    }


  def listed(s: RState): RState = if (s.still) { ...s, listAt: s.now } else met({ ...s, listAt: s.now })
  action rrenew: bool = all { rs.present, rs' = listed(rs) }
  action rleave: bool = all { rs.present, rs' = { ...rs, present: false } }
  action rback: bool = all { not(rs.present), rs' = listed({ ...rs, present: true }) }
  action rstill: bool = all { not(rs.still), rs' = { ...rs, still: true } }

  action rgo: bool = all {
    rs.still, rs' = if (rs.now < rs.listAt + AGE) met({ ...rs, still: false }) else { ...rs, still: false },
  }


  action rcopy: bool = all {
    rs.row.on, not(rs.still), not(rs.signed),
    rs' =
      if (rs.row.num == 0 or rs.row.num >= rs.first or rs.row.ct + AGE71 <= rs.now)
        { ...rs, items: rs.items.append({ t: rs.now, gap: false }), row: { on: true, num: rs.items.length() + 1, ct: rs.now, at: rs.now } }
      else { ...rs, signed: true },
  }

  action rread: bool = all {
    rs.place < rs.items.length(), rs.place + 1 >= rs.first, rs' = { ...rs, place: rs.place + 1 },
  }

  action rask: bool =
    val a =
      if (rs.place < rs.items.length() and rs.place + 1 >= rs.first) (if (rs.items[rs.place].gap) "gap" else "copy")
      else if (rs.row.on) (if (rs.row.num > rs.place) "gap" else "nothing")
      else "unknown"
    rs' = { ...rs, answer: a }


  def unreadEnded: bool = rs.items.indices().exists(i => i >= rs.place and not(rs.items[i].gap) and i + 1 < rs.first)

  val RowNoSilentLoss: bool = rs.answer != "nothing" or rs.items.indices().forall(i => i < rs.place or rs.items[i].gap)

  val RowNoFalseGap: bool = not(rs.answer == "gap" or rs.answer == "unknown") or unreadEnded

  val RowNoFalseSign: bool = not(rs.signed)
  val rowChecks: bool = RowNoSilentLoss and RowNoFalseGap and RowNoFalseSign
}




module wayARowRuns {
  import wayARow.*

  action six: bool = rpass(6).then(rrenew)
  action day: bool = six.then(six).then(six).then(six)
  action fiveDays: bool = day.then(day).then(day).then(day).then(day)
  action away72: bool = rpass(6).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6))
    .then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6))
  run quietCaseRow = rinit.then(fiveDays).then(rask).expect(rowChecks and rs.answer == "nothing")

  run suspendedCaseRow = rinit.then(rcopy).then(fiveDays).then(rask).expect(rowChecks and rs.answer == "gap")

  run readCaseRow = rinit.then(rcopy).then(rread).then(fiveDays).then(rask).expect(rowChecks and rs.answer == "nothing")


  action away: bool = rinit.then(rleave).then(away72).then(rback).then(rask)
  run awayCaseRow = away.expect(rowChecks and rs.answer == "nothing")

  run awayFaultRow = away.expect(not(RowNoFalseGap))

  action stillOn: bool = rinit.then(six).then(rstill).then(day).then(day).then(day).then(rgo).then(rask)
  run stillCaseRow = stillOn.expect(rowChecks and rs.answer == "nothing")
  run stillFaultRow = stillOn.expect(not(RowNoFalseGap))


  action oldCopy: bool =
    rinit.then(rcopy).then(day).then(day).then(day).then(six).then(rpass(1)).then(rrenew).then(rpass(1)).then(rcopy)
  run oldCopyCaseRow = oldCopy.expect(rowChecks and rs.items.length() == 2)

  run oldCopyFaultRow = oldCopy.expect(not(RowNoFalseSign))
}









module wayAMovesTlc {
  import wayAMoves.*
  var b: { msg: int, st: int, rss: int, stop: int, loss: int, hours: int, away: int, backup: int }
  def caughtUp: bool = v.own.on and v.own.todo == [] and v.slice == v.last and not(v.fan.behind)
  action init = all {
    vinitWith(Set("A")),
    b' = { msg: 0, st: 0, rss: 0, stop: 0, loss: 0, hours: 0, away: 0, backup: 0 },
  }
  action step = any {
    all { b.msg < 3, nondet tp = Set("A", "B").oneOf() vpublishOn(tp), b' = { ...b, msg: b.msg + 1 } },
    all { vdeliverOld, b' = b },
    all { v.mv < 1, vmove, b' = b },
    all { b.st < 2, nondet t = Set(Set("A"), Set("A", "B")).oneOf() vstate(t), b' = { ...b, st: b.st + 1 } },
    all { vrsDecide, b' = b },
    all { vrsList, b' = b },
    all { b.rss < 1, vrsStop, b' = { ...b, rss: b.rss + 1 } },
    all { vrsClose, b' = b },
    all { vsave, b' = b },
    all { vsliceStep, b' = b },
    all { vfollowStep, b' = b },
    all { vbackStep, b' = b },
    all { b.stop < 1, vstop, b' = { ...b, stop: b.stop + 1 } },
    all { vtakeover, b' = b },
    all { b.loss < 1, v.slice == v.last, vbucketLost, b' = { ...b, loss: b.loss + 1 } },
    all { b.hours < 3, caughtUp, vhours(40), b' = { ...b, hours: b.hours + 1 } },
    all { b.away < 1, vleave, b' = { ...b, away: b.away + 1 } },
    all { vreturn, b' = b },
    all { b.backup < 1, vbackup, b' = { ...b, backup: b.backup + 1 } },
    all { vrestore, b' = b },
  }
  val checks: bool = movedChecks
}



module wayAMovesNoRestoreTlc {
  import wayAMoves.*
  var b: { msg: int, st: int, rss: int, stop: int, loss: int, hours: int, away: int, backup: int }
  def caughtUp: bool = v.own.on and v.own.todo == [] and v.slice == v.last and not(v.fan.behind)
  action init = all {
    vinitWith(Set("A")),
    b' = { msg: 0, st: 0, rss: 0, stop: 0, loss: 0, hours: 0, away: 0, backup: 1 },
  }
  action step = any {
    all { b.msg < 3, nondet tp = Set("A", "B").oneOf() vpublishOn(tp), b' = { ...b, msg: b.msg + 1 } },
    all { vdeliverOld, b' = b },
    all { v.mv < 1, vmove, b' = b },
    all { b.st < 2, nondet t = Set(Set("A"), Set("A", "B")).oneOf() vstate(t), b' = { ...b, st: b.st + 1 } },
    all { vrsDecide, b' = b },
    all { vrsList, b' = b },
    all { b.rss < 1, vrsStop, b' = { ...b, rss: b.rss + 1 } },
    all { vrsClose, b' = b },
    all { vsave, b' = b },
    all { vsliceStep, b' = b },
    all { vfollowStep, b' = b },
    all { vbackStep, b' = b },
    all { b.stop < 1, vstop, b' = { ...b, stop: b.stop + 1 } },
    all { vtakeover, b' = b },
    all { b.loss < 1, v.slice == v.last, vbucketLost, b' = { ...b, loss: b.loss + 1 } },
    all { b.hours < 3, caughtUp, vhours(40), b' = { ...b, hours: b.hours + 1 } },
    all { b.away < 1, vleave, b' = { ...b, away: b.away + 1 } },
    all { vreturn, b' = b },
    all { b.backup < 1, vbackup, b' = { ...b, backup: b.backup + 1 } },
    all { vrestore, b' = b },
  }
  val checks: bool = movedChecks
}






module wayAMovesNearSim {
  import wayAMoves.*
  var b: { msg: int, st: int, rss: int, stop: int, hours: int }
  def caughtUp: bool = v.own.on and v.own.todo == [] and v.slice == v.last and not(v.fan.behind)
  pure val LISTA: VEnt = {
    kind: "list", cw: 1, tp: "", tps: Set("A"), from: 0, flid: 1, gone: false, el: 1, t: 0, lt: -1, gb: false,
    r3: false,
  }
  pure val MSGB: VEnt = {
    kind: "msg", cw: 0, tp: "B", tps: Set(), from: -1, flid: 0, gone: false, el: 1, t: 80, lt: 0, gb: false,
    r3: false,
  }
  pure val MOVED: VPlace = { mv: 1, num: 0, lid: 1 }
  pure val NOLISTSTANDS: V = {
    ...vstartOf(Set("A", "B")), log: Map(1 -> LISTA), last: 1, now: 80, own: NOOWN, path: "new", newConn: true,
    rec: { ...NOREC, cw: 1, open: true, slid: 1, rlid: 1, wopen: true }, cons: { on: false, pos: 0 },
    rq: { on: true, from: 0, flid: 1, tps: Set("A", "B"), away: false, r3: false }, mv: 1, pc: MOVED, mvAt: MOVED,
    present: false, oldTps: Set("A"), req: { on: true, tps: Set("A", "B") },
    ans: { on: true, mv: 1, lid: 1, tps: Set() }, gfl: true, gloss: Set(1),
  }
  action startNoList: bool = all { v' = NOLISTSTANDS, b' = { msg: 0, st: 1, rss: 0, stop: 0, hours: 2 } }
  action startListStands: bool = all {
    v' = {
      ...NOLISTSTANDS, last: 3, rq: NORQ, req: { on: false, tps: Set("A", "B") }, gstood: true,
      log: Map(1 -> { ...LISTA, gone: true }, 2 -> MSGB, 3 -> { ...LISTA, tps: Set("A", "B"), t: 80 }),
    },
    b' = { msg: 1, st: 1, rss: 0, stop: 0, hours: 2 },
  }
  action step = any {
    all { b.msg < 3, nondet tp = Set("A", "B").oneOf() vpublishOn(tp), b' = { ...b, msg: b.msg + 1 } },
    all { b.st < 2, nondet x = Set(Set("A"), Set("A", "B")).oneOf() vstate(x), b' = { ...b, st: b.st + 1 } },
    all { vrsDecide, b' = b },
    all { vrsList, b' = b },
    all { b.rss < 1, vrsStop, b' = { ...b, rss: b.rss + 1 } },
    all { vrsClose, b' = b },
    all { vsave, b' = b },
    all { vsliceStep, b' = b },
    all { vfollowStep, b' = b },
    all { vbackStep, b' = b },
    all { b.stop < 1, vstop, b' = { ...b, stop: b.stop + 1 } },
    all { vtakeover, b' = b },
    all { b.hours < 3, caughtUp, vhours(40), b' = { ...b, hours: b.hours + 1 } },
    all { vreturn, b' = b },
  }
}



module wayAWrittenHangsSim {
  import wayAWritten.*
  action init = winitRule("threeHangs", true)
  action initTwo = winitRule("twoHangs", false)
  action initThree = winitRule("threeHangs", false)
  action initThree480 = winitRule("threeHangs480", false)
  action initRule = winitRule("threeHangs", true)
  action initRule480 = winitRule("threeHangs480", true)
  action initShort = winitRule("hangsShort", true)
  action step = wstepHangs
}

module wayAWrittenTwoTlc {
  import wayAWritten.*
  action init = winitRule("twoHangs", false)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
module wayAWrittenThreeTlc {
  import wayAWritten.*
  action init = winitRule("threeHangs", false)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
module wayAWrittenThree480Tlc {
  import wayAWritten.*
  action init = winitRule("threeHangs480", false)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
module wayAWrittenRuleTlc {
  import wayAWritten.*
  action init = winitRule("threeHangs", true)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
module wayAWrittenRule480Tlc {
  import wayAWritten.*
  action init = winitRule("threeHangs480", true)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
module wayAWrittenShortTlc {
  import wayAWritten.*
  action init = winitRule("hangsShort", true)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}



module wayAWrittenHangsRuns {
  import wayAWritten.*
  pure val C = 100
  pure val TWOCLOSE = LAST + LISTSTILL + STALE
  action wsame: bool = all { wenv' = wenv, wkeepJudges, wkeepGhost }
  action noticeIf(s: str): bool = if (wenv.rule) notice(s) else wsame


  action hangFor(s: str, d: int): bool =
    if (d > unseenLimit) wtick(NOTE + 1).then(noticeIf(s)).then(wtick(d - NOTE - 1)) else wtick(d)

  action closingHang(p: str, r: bool): bool =
    winitRule(p, r).then(wtick(C)).then(listStill).then(wclose).then(hangFor(LIST, LISTSTILL)).then(listWake)
      .then(wtick(STALE))

  action lateHang(p: str, r: bool): bool =
    winitRule(p, r).then(wtick(C)).then(wclose).then(wtick(STALE)).then(listStill)
      .then(hangFor(LIST, LISTSTILL)).then(listWake).then(wtick(STALE))

  action leaderAgain(k: str, d: int): bool = listStillFor(k).then(hangFor(LIST, d)).then(listWake).then(wtick(STALE))

  action signInOld: bool = connect("r1", "h1", CLOCK).then(readListAs("r1", "public")).then(standStill("r1"))

  action lastSecond: bool =
    wtick(LIFE + CLOCK + CLOSING - 1).then(wpublish).then(deliver("r1")).then(comeBack("r1")).then(judgeMsg("r1", 0))

  action hubAtEnd(hh: int): bool = wtick(LIFE + CLOCK + CLOSING - 1).then(hubStill("h1")).then(hangFor("h1", hh))

  action atResume: bool = wpublish.then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))





  action orderOne(p: str, r: bool, hh: int): bool =
    closingHang(p, r).then(leaderAgain("still", LISTSTILL)).then(signInOld).then(hubAtEnd(hh)).then(atResume)
  run orderOneCaseTest = orderOne("threeHangs", false, HOLD).expect(not(WrittenSecrecy) and oldLatest == TWOCLOSE + HOLD)
  run orderOne480CaseTest =
    orderOne("threeHangs480", false, HOLDLONG).expect(not(WrittenSecrecy) and oldLatest == TWOCLOSE + HOLDLONG)
  run orderOneRuleCaseTest = orderOne("threeHangs", true, HOLD)
    .expect(WrittenSecrecy and oldLatest == TWOCLOSE + HOLD and wenv.restartAt == C + TWOCLOSE + NOTE + 1)
  run orderOneRule480CaseTest = orderOne("threeHangs480", true, HOLDLONG)
    .expect(WrittenSecrecy and oldLatest == TWOCLOSE + HOLDLONG and wenv.restartAt == C + TWOCLOSE + NOTE + 1)




  action orderTwo(p: str, r: bool, hh: int): bool =
    closingHang(p, r).then(signInOld).then(hubAtEnd(hh)).then(hubResume("h1")).then(hubStill("h1"))
      .then(hangFor("h1", hh)).then(atResume)
  run orderTwoCaseTest = orderTwo("threeHangs", false, HOLD).expect(not(WrittenSecrecy) and oldLatest == LAST + 2 * HOLD)
  run orderTwo480CaseTest =
    orderTwo("threeHangs480", false, HOLDLONG).expect(not(WrittenSecrecy) and oldLatest == LAST + 2 * HOLDLONG)
  run orderTwoRuleCaseTest = orderTwo("threeHangs", true, HOLD)
    .expect(WrittenSecrecy and oldLatest == LAST + 2 * HOLD and wenv.restartAt == C + LAST + HOLD + NOTE + 1)


  run leaderTwiceCaseTest =
    lateHang("twoHangs", false).then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == TWOLAST)
  action leaderThrice(r: bool): bool =
    lateHang("threeHangs", r).then(leaderAgain("still", LISTSTILL)).then(leaderAgain("still", LISTSTILL))
      .then(signInOld).then(lastSecond)
  run leaderThriceCaseTest = leaderThrice(false).expect(not(WrittenSecrecy) and oldLatest == THREELAST)
  run leaderThriceRuleCaseTest =
    leaderThrice(true).expect(WrittenSecrecy and oldLatest == THREELAST and wenv.restartAt == C + STALE + 2 * (LISTSTILL + STALE) + NOTE + 1)

  run unseenShortCaseTest =
    lateHang("hangsShort", true).then(leaderAgain("short", SHORT)).then(leaderAgain("short", SHORT))
      .then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == UNSEENLAST and wenv.restartAt == -1 and wenv.hangs == 2)

  run unseenTwentyCaseTest =
    lateHang("hangsShort20", true).then(leaderAgain("short", 20)).then(leaderAgain("short", 20))
      .then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == 1784 and oldSlack == 16 and wenv.restartAt == -1 and wenv.hangs == 2)


  run serversNotHangsTest = orderOne("threeHangs", true, HOLD).expect(not(WrittenSecrecy))




  run ongoingNotCountedTest =
    winitRule("threeHangs", true).then(wtick(C - NOTE - 2)).then(listStill).then(wtick(NOTE + 1)).then(notice(LIST))
      .then(wtick(1)).then(wclose).then(wtick(LISTSTILL - NOTE - 2)).then(listWake).then(wtick(STALE))
      .then(leaderAgain("still", LISTSTILL)).then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(not(WrittenSecrecy) and oldLatest == THREELAST - STALE - NOTE - 2)

  run lateNoteMarginTest =
    lateHang("threeHangs", true).then(leaderAgain("still", LISTSTILL)).then(leaderAgain("still", 62))
      .then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == TWOLAST + 62 + STALE and oldSlack == 14 and wenv.restartAt == -1)
}



















module wayAStays {
  import waFault.*

  pure val N = 5
  pure val K = 4
  pure val SP = 2


  type MEnt = { kind: str, src: int, stay: int }

  type Wr = { pos: int, buf: List[int], known: int, top: int }
  var mbox: List[MEnt]
  var wr: Wr
  var subbed: bool
  var lates: int
  var stops: int

  pure val FRESH: Wr = { pos: SP, buf: [], known: 0, top: 0 }
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def gives(e: MEnt): bool =
    e.kind == "copy" or (e.kind == "gap" and e.src > 0) or (e.kind == "sub" and FAULT == "subagent-gap-number")
  pure def floorOf(mb: List[MEnt]): int =
    mb.foldl(0, (f, e) => if (gives(e) and (e.stay == 2 or FAULT == "floor-from-earlier-stay")) e.src else f)
  pure def stayCopies(mb: List[MEnt]): Set[int] =
    mb.indices().filter(i => mb[i].kind == "copy" and mb[i].stay == 2).map(i => mb[i].src)

  def nextOwn: int = stayCopies(mbox).fold(SP, (a, x) => max2(a, x)) + 1

  def nextOwed: int = (SP + 1).to(N).filter(p => not(stayCopies(mbox).contains(p))).fold(N, (a, p) => if (p < a) p else a)

  action initWith(mb: List[MEnt]): bool = all { mbox' = mb, wr' = FRESH, subbed' = false, lates' = 0, stops' = 0 }
  action init = initWith(range(1, K + 1).foldl([], (l, p) => l.append({ kind: "copy", src: p, stay: 1 })))
  action read: bool =
    val p = wr.pos + 1
    all {
      wr.pos < N, wr' = { ...wr, pos: p, buf: if (p > wr.top) wr.buf.append(p) else wr.buf },
      mbox' = mbox, subbed' = subbed, lates' = lates, stops' = stops,
    }
  action writeCopy: bool =
    val p = wr.buf.head()
    val t = max2(wr.top, floorOf(mbox))
    all {
      wr.buf.length() > 0,
      if (mbox.length() == wr.known)
        all { mbox' = mbox.append({ kind: "copy", src: p, stay: 2 }), wr' = { ...wr, buf: wr.buf.tail(), known: wr.known + 1 } }
      else all { mbox' = mbox, wr' = { ...wr, known: mbox.length(), top: t, buf: wr.buf.select(x => x > t) } },
      subbed' = subbed, lates' = lates, stops' = stops,
    }
  action restart: bool = all { stops < 1, stops' = stops + 1, wr' = FRESH, mbox' = mbox, subbed' = subbed, lates' = lates }
  action lateCopy: bool = all {
    lates < 2, nextOwn <= N, mbox' = mbox.append({ kind: "copy", src: nextOwn, stay: 2 }), lates' = lates + 1,
    wr' = wr, subbed' = subbed, stops' = stops,
  }
  action lateGap: bool = all {
    lates < 2, mbox' = mbox.append({ kind: "gap", src: 0, stay: 2 }), lates' = lates + 1, wr' = wr, subbed' = subbed,
    stops' = stops,
  }
  action subGap: bool = all {
    not(subbed), subbed' = true,
    mbox' = mbox.append({ kind: "sub", src: if (FAULT == "subagent-gap-number") nextOwed else 0, stay: 2 }),
    wr' = wr, lates' = lates, stops' = stops,
  }
  action step = any { read, writeCopy, restart, lateCopy, lateGap, subGap }



  val BehindNoLossInStay: bool =
    (SP + 1).to(N).forall(p => p > wr.pos or wr.buf.indices().exists(i => wr.buf[i] == p) or stayCopies(mbox).contains(p))
}



module wayAStaysRuns {
  import wayAStays.*





  action staysRun: bool = init.then(read).then(read).then(writeCopy).then(writeCopy)
    .then(subGap).then(writeCopy).then(writeCopy).then(lateGap).then(read).then(writeCopy).then(writeCopy)
  run staysCaseStays = staysRun.expect(BehindNoLossInStay and stayCopies(mbox) == Set(3, 4, 5) and wr.top == 4)



  run singleStayCaseStays = initWith([]).then(read).then(writeCopy).then(read).then(writeCopy).then(restart)
    .then(read).then(writeCopy).then(read)
    .expect(BehindNoLossInStay and mbox == [{ kind: "copy", src: 3, stay: 2 }, { kind: "copy", src: 4, stay: 2 }]
      and wr.buf == [] and wr.top == 4)

  run floorFromEarlierStayFaultStays = init.then(read).then(read).then(writeCopy).expect(not(BehindNoLossInStay))


  run subagentGapNumberFaultStays = init.then(read).then(read).then(writeCopy).then(writeCopy).then(subGap)
    .then(writeCopy).expect(not(BehindNoLossInStay))
}




































module wayARecovery {
  import waFault.*

  pure val THROUGH = 6
  pure val R = 3

  type Ent = { kind: str, sess: str, tps: Set[str], lid: int, cnt: int, first: int, ren: bool, to: Set[str] }


  type Ref = { num: int, lid: int, cnt: int, first: int, ren: bool, tps: Set[str] }
  type Row = { newest: Ref, prev: Ref }
  type MarkM = { owed: int, olid: int, lst: Ref }
  type RS = {
    log: int -> Ent, lo: int, last: int, lid: int, recovered: bool,
    prep: bool,
    rows: str -> Row, mark: MarkM,
    mbox: str -> Set[(int, int)],
    sl: int,
    noted: Set[str],
    heldAt: str -> int,
    pp: int,
    pubs: int, wb: bool, tk: int,
    ans: (str, str, bool),
    picks: Set[(int, Ref)],
  }
  var x: RS

  pure val NOREF: Ref = { num: 0, lid: 0, cnt: 0, first: 0, ren: false, tps: Set() }
  pure def lent(s: str, tps: Set[str], cnt: int, first: int): Ent =
    { kind: "list", sess: s, tps: tps, lid: 1, cnt: cnt, first: first, ren: false, to: Set() }
  pure def ment(tp: str, p: int, owed: Set[str]): Ent =
    { kind: "msg", sess: "", tps: Set(tp), lid: 1, cnt: p, first: p, ren: false, to: owed }
  pure val LOG0: int -> Ent = Map(
    1 -> ment("dU", 1, Set("U")), 2 -> lent("M", Set("T", "dM"), 0, 2), 3 -> lent("U", Set("dU"), 1, 3),
    4 -> ment("T", 4, Set("M")), 5 -> lent("U", Set("T", "dU"), 5, 5), 6 -> lent("M", Set("dM"), 6, 6),
    7 -> lent("U", Set("dU"), 7, 7), 8 -> { ...lent("M", Set("dM"), 6, 6), ren: true })
  pure val LOGAGED: int -> Ent = Map(
    2 -> ment("T", 2, Set("U")), 3 -> { ...lent("U", Set("T", "dU"), 1, 1), ren: true }, 4 -> lent("M", Set("dM"), 4, 4))
  pure def refIn(l: int -> Ent, p: int): Ref =
    { num: p, lid: l.get(p).lid, cnt: l.get(p).cnt, first: l.get(p).first, ren: l.get(p).ren, tps: l.get(p).tps }
  pure def ord(r: Ref): int = r.lid * 100 + r.num
  pure def ancestry(r: Ref, cur: int): bool = r.lid == cur or (r.lid == 1 and r.num <= THROUGH)
  pure def standingIn(l: int -> Ent, lo: int, n: int, s: str): Set[Ref] =
    lo.to(n).filter(p => l.get(p).kind == "list" and l.get(p).sess == s).map(p => refIn(l, p))
  pure def newestOf(rs: Set[Ref]): Ref = rs.fold(NOREF, (a, r) => if (ord(r) > ord(a)) r else a)

  pure def owedSet(l: int -> Ent, lo: int, n: int, tp: str, p: int): Set[str] =
    Set("U", "M").filter(s => newestOf(standingIn(l, lo, n, s).filter(r => r.cnt <= p)).tps.contains(tp))
  pure def applies(y: RS, r: Ref): bool = r.num > 0 and (ancestry(r, y.lid) or FAULT == "plain-number")
  pure def candidates(y: RS, s: str): Set[Ref] =
    Set(y.rows.get(s).newest, y.rows.get(s).prev).union(if (s == "M") Set(y.mark.lst) else Set())
  pure def countsFrom(r: Ref): int = if (r.ren and FAULT == "renewal-by-own-number") r.num else r.cnt
  pure def listAt(y: RS, s: str, p: int): Ref =
    val rs = candidates(y, s).union(standingIn(y.log, y.lo, y.last, s)).filter(r => applies(y, r))
    val r = newestOf(rs.filter(q => countsFrom(q) <= p))
    if (FAULT == "union-of-candidate-lists") { ...r, tps: rs.fold(Set(), (a, q) => a.union(q.tps)) } else r
  pure def effOwed(m: MarkM, cur: int): int =
    if (FAULT == "literal-old-mark-position") m.owed
    else if (ancestry({ ...NOREF, num: m.owed, lid: m.olid }, cur) and m.owed <= R) m.owed else R
  pure def notedOf(y: RS): Set[str] =
    val r = y.rows.get("U").newest
    if ((r.lid < y.lid and r.num > R) or (r.lid == y.lid and r.num > y.sl)) Set("U") else Set()
  pure def wbOne(y: RS, s: str): RS =
    val r = y.rows.get(s).newest
    val n = y.last + 1
    { ...y, last: n, log: y.log.put(n, { kind: "list", sess: s, tps: r.tps, lid: y.lid, first: r.first, ren: r.ren,
      cnt: n, to: Set() }) }

  action initMain = x' = {
    log: LOG0, lo: 1, last: 8, lid: 1, recovered: false, prep: false,
    rows: Map("U" -> { newest: refIn(LOG0, 7), prev: refIn(LOG0, 5) }, "M" -> { newest: refIn(LOG0, 8), prev: refIn(LOG0, 6) }),
    mark: { owed: 8, olid: 1, lst: refIn(LOG0, 8) },
    mbox: Map("U" -> Set((1, 1)), "M" -> Set((1, 4))), sl: 8, noted: Set(), heldAt: Map("U" -> 0, "M" -> 0), pp: 8,
    pubs: 0, wb: false, tk: 0, ans: ("", "none", false), picks: Set(),
  }
  action initAged = x' = {
    log: LOGAGED, lo: 2, last: 4, lid: 1, recovered: false, prep: false,
    rows: Map("U" -> { newest: refIn(LOGAGED, 3), prev: NOREF }, "M" -> { newest: refIn(LOGAGED, 4), prev: NOREF }),
    mark: { owed: 4, olid: 1, lst: refIn(LOGAGED, 4) },
    mbox: Map("U" -> Set(), "M" -> Set()), sl: 1, noted: Set(), heldAt: Map("U" -> 0, "M" -> 0), pp: 4,
    pubs: 0, wb: false, tk: 0, ans: ("", "none", false), picks: Set(),
  }
  action init = any { initMain, initAged }
  action recover: bool =
    val eager = FAULT == "eager-cap-list"
    all {
      not(x.recovered), x.lo == 1,
      x' = { ...x, recovered: true, prep: true, lid: 2, log: x.lo.to(THROUGH).mapBy(p => x.log.get(p)), last: THROUGH,
        mbox: x.mbox.keys().mapBy(s => x.mbox.get(s).filter(c => c._2 <= R)),
        mark: if (eager) { owed: R, olid: 2, lst: { ...x.mark.lst, lid: 2, cnt: 0 } } else x.mark,
        pp: if (eager) R else effOwed(x.mark, 2), noted: Set(), heldAt: Map("U" -> 0, "M" -> 0) },
    }
  action placeWrite: bool = all { x.prep, x' = { ...x, prep: false, sl: R, noted: notedOf({ ...x, sl: R }) } }
  action takeover: bool = all {
    x.recovered, not(x.prep), x.tk < 1,
    x' = { ...x, tk: x.tk + 1, noted: notedOf(x), heldAt: Map("U" -> 0, "M" -> 0), pp: effOwed(x.mark, x.lid) },
  }
  action publish: bool =
    val n = x.last + 1
    all {
      x.recovered, x.pubs < 1,
      x' = { ...x, pubs: x.pubs + 1, last: n,
        log: x.log.put(n, { ...ment("T", n, owedSet(x.log, x.lo, x.last, "T", n)), lid: x.lid }) },
    }
  action writeBack: bool =
    val lost = Set("M", "U").filter(s => x.rows.get(s).newest.lid < x.lid and x.rows.get(s).newest.num > THROUGH)
    val order = if (x.rows.get("M").newest.first <= x.rows.get("U").newest.first) ["M", "U"] else ["U", "M"]
    all { x.recovered, not(x.wb), x' = order.select(s => lost.contains(s)).foldl({ ...x, wb: true }, (y, s) => wbOne(y, s)) }
  action resolve: bool =
    val q = x.sl + 1
    all {
      x.recovered, not(x.prep), q <= x.last, x.noted.contains("U"), x.heldAt.get("U") != q,
      x' = { ...x, heldAt: x.heldAt.set("U", q), picks: x.picks.union(Set((x.lid, listAt(x, "U", q)))) },
    }
  action sliceStep: bool =
    val q = x.sl + 1
    val e = x.log.get(q)
    val r = listAt(x, "U", q)
    val passes = e.kind == "list" and e.sess == "U" and ord(refIn(x.log, q)) > ord(x.rows.get("U").newest)
    all {
      not(x.prep), q <= x.last, not(x.noted.contains("U")) or x.heldAt.get("U") == q,
      x' = { ...x, sl: q,
        mbox: if (e.kind == "msg" and e.tps.subseteq(r.tps)) x.mbox.set("U", x.mbox.get("U").union(Set((e.lid, q)))) else x.mbox,
        rows: if (passes) x.rows.set("U", { newest: refIn(x.log, q), prev: x.rows.get("U").newest }) else x.rows,
        noted: if (passes) x.noted.exclude(Set("U")) else x.noted,
        picks: x.picks.union(Set((x.lid, r))) },
    }
  action passStep: bool =
    val q = x.pp + 1
    val e = x.log.get(q)
    val r = listAt(x, "M", q)
    all {
      not(x.prep), q <= x.last,
      x' = { ...x, pp: q,
        mbox: if (e.kind == "msg" and e.tps.subseteq(r.tps)) x.mbox.set("M", x.mbox.get("M").union(Set((e.lid, q)))) else x.mbox,
        picks: x.picks.union(Set((x.lid, r))) },
    }
  action answer: bool =
    val open = x.noted.contains("U") and x.heldAt.get("U") != x.sl + 1
    x' = { ...x, ans: ("U", if (open and FAULT != "answer-from-unresolved-list") "withheld" else "list", open) }
  action step = any { recover, placeWrite, takeover, publish, writeBack, resolve, sliceStep, passStep, answer }

  def passedBy(s: str): int = if (s == "M") x.pp else if (x.prep) R else x.sl


  val RecOwedCopied: bool = x.lo.to(x.last).forall(p => x.log.get(p).kind != "msg" or
    x.log.get(p).to.forall(s => p > passedBy(s) or x.mbox.get(s).contains((x.log.get(p).lid, p))))


  val RecNoUnaskedCopy: bool = Set("U", "M").forall(s => x.mbox.get(s).forall(c =>
    not(c._2 >= x.lo and c._2 <= x.last and x.log.get(c._2).lid == c._1 and x.log.get(c._2).kind == "msg")
      or x.log.get(c._2).to.contains(s)))

  val RecListApplies: bool = x.picks.forall(pk => pk._2.num == 0 or ancestry(pk._2, pk._1))

  val RecWithheld: bool = not(x.ans._3) or x.ans._2 == "withheld"
  val recChecks: bool = RecOwedCopied and RecNoUnaskedCopy and RecListApplies and RecWithheld
}



module wayARecoveryRuns {
  import wayARecovery.*


  action recovered: bool = initMain.then(recover).then(placeWrite).then(takeover)
  run withheldCaseRec = recovered.then(answer).expect(recChecks and x.ans == ("U", "withheld", true))

  run answerFromUnresolvedListFaultRec = recovered.then(answer).expect(not(RecWithheld))





  action routed: bool = recovered.then(answer).then(resolve).then(answer).then(sliceStep)
    .then(resolve).then(sliceStep).then(resolve).then(sliceStep)
    .then(passStep).then(passStep).then(passStep)
    .then(publish).then(resolve).then(sliceStep).then(passStep)
    .then(writeBack).then(resolve).then(sliceStep).then(resolve).then(sliceStep)
  run recoveryCaseRec = routed.expect(recChecks and x.mbox.get("U") == Set((1, 1), (2, 7)) and x.mbox.get("M") == Set((1, 4))
    and x.noted == Set() and x.log.get(8).cnt == 8 and x.log.get(9).cnt == 9 and x.ans == ("U", "list", false))

  run plainNumberFaultRec = recovered.then(resolve).then(sliceStep).then(resolve).then(sliceStep).then(resolve)
    .then(sliceStep).then(publish).then(resolve).then(sliceStep).expect(not(RecListApplies) and not(RecOwedCopied))


  run eagerCapListFaultRec = initMain.then(recover).then(placeWrite).then(passStep).expect(not(RecOwedCopied))


  run agedRenewalCaseRec = initAged.then(sliceStep).expect(recChecks and x.mbox.get("U") == Set((1, 2)))
  run renewalByOwnNumberFaultRec = initAged.then(sliceStep).expect(not(RecOwedCopied))

  run unionOfCandidateListsFaultRec = initMain.then(recover).then(placeWrite).then(resolve).then(sliceStep)
    .expect(not(RecNoUnaskedCopy))

  run markOwedCaseRec = initMain.then(recover).then(placeWrite).then(passStep)
    .expect(recChecks and x.pp == 4 and x.mbox.get("M") == Set((1, 4)))

  run literalOldMarkPositionFaultRec = initMain.then(recover).then(placeWrite).expect(not(RecOwedCopied))
}




module wayAReadService {
  import wayA.*
  import wayARuns.*

  def rsCauses(g: RSGap): Set[(str, int)] = rsg.tells.get(g.gapId).causes
  def rsNumbers(g: RSGap): Set[int] = rsg.tells.get(g.gapId).numbers
  action rsTake(r: str, p: str, verb: str): bool = all {
    rs.pending.exists(x => x.program == p and x.verb == verb),
    nondet x = rs.pending.filter(y => y.program == p and y.verb == verb).oneOf()
    rsTakeOn(r, rs.replicas.get(r).connection, x),
  }
  action rsReceiptRequest(r: str, p: str, id: int, mailboxId: int, places: str -> RSPlace, handled: RSHandled,
      gaps: Set[RSGapAck], given: Set[RSGivenAck]): bool =
    rsReceiptPublish(p, id, mailboxId, log.id, places, handled, gaps, given).then(rsTake(r, p, "receipt"))
  action rsSettleRecord(r: str, p: str, verb: str, s: str): bool =
    if (rs.calls.get((r, p, verb)).todo.contains(s)) rsCommit(r, p, verb, s) else unchangedAll
  action rsSettle(r: str, p: str, verb: str): bool =
    rsRead(r, p, verb).then(rsSettleRecord(r, p, verb, "s1")).then(rsSettleRecord(r, p, verb, "s2"))
      .then(if (rs.calls.get((r, p, verb)).stage == "read") rsNoWrite(r, p, verb) else unchangedAll)

  def rsAwaited(p: str, verb: str, stage: str): Set[RSOutbound] = rs.outbox.filter(x =>
    x.program == p and x.verb == verb and x.stage == stage
      and x.answer.requestId == rs.programs.get(p).waits.get(verb))
  action rsReply(p: str, verb: str): bool =
    all { rsAwaited(p, verb, "made") != Set(), nondet x = rsAwaited(p, verb, "made").oneOf() rsSend(x) }
      .then(all { rsAwaited(p, verb, "sent") != Set(), nondet x = rsAwaited(p, verb, "sent").oneOf() rsDeliver(x) })
  action rsAnswer(r: str, p: str, verb: str): bool =
    rsSettle(r, p, verb).then(rsMake(r, p, verb)).then(rsReply(p, verb))
  action rsMail(r: str, p: str, id: int): bool =
    rsMailPublish(p, id, 0, Map(), 0).then(rsTake(r, p, "mail")).then(rsAnswer(r, p, "mail"))
  action rsReceipt(r: str, p: str, id: int, places: str -> RSPlace): bool =
    rsReceiptRequest(r, p, id, mbox.id, places, RSHANDLED, Set(), Set()).then(rsAnswer(r, p, "receipt"))

  action rsMailOn(r: str, p: str, id: int): bool =
    val pg = rs.programs.get(p)
    rsMailPublish(p, id, pg.mailboxId, pg.places.keys().mapBy(s => pg.places.get(s).seq), 0)
      .then(rsTake(r, p, "mail")).then(rsAnswer(r, p, "mail"))

  action rsConfirmLast(r: str, p: str, id: int): bool =
    rsReceiptRequest(r, p, id, mbox.id, Map(), RSHANDLED, rs.last.answer.gaps.map(rsGapAck), Set())
      .then(rsAnswer(r, p, "receipt"))


  action rsPass(s: str): bool = handle("r1", s, false)
  action rsCopy(s: str): bool = rsPass(s).then(pushAny).then(storeAny)

  action rsTwoCopiesIn(p: str): bool =
    initProfile(p).then(publish("B")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1"))
  action rsTwoCopies: bool = rsTwoCopiesIn("readMail")
  action rsBothCopiesIn(p: str): bool =
    rsTwoCopiesIn(p).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(wk("r1"))
  action rsBothCopies: bool = rsBothCopiesIn("readMail")
  action rsAdoptS1: bool = rsProgramStops("s1a").then(rsProgramStops("s1b")).then(rsAdopt("s1", "s2"))

  action rsConfirmRecovery: bool =
    all { not(rsSettled), if (rs.mailboxRecovery.ready) unchangedAll else rsConfirmMailboxes }
      .then(if (rs.logRecovery.ready) unchangedAll else rsConfirmLog)
  action rsRestoreMailbox: bool = mboxRestore.then(rsConfirmRecovery)

  action rsCopyAfterBackup: bool =
    initProfile("readMail").then(takeBackup).then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))

  run rsConcurrentReceiptCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsMail("r2", "s1b", 2))
      .then(rsReceiptRequest("r1", "s1a", 3, mbox.id, Map("s1" -> rsPlaceOf(copyAt(1))), RSHANDLED, Set(), Set()))
      .then(rsRead("r1", "s1a", "receipt"))
      .then(rsReceipt("r2", "s1b", 4, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsCommit("r1", "s1a", "receipt", "s1"))
      .expect(RSPlaceNeverBack and rs.records.get("s1").place.seq == 2)


  run rsLostReceiptAnswerCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map("s1" -> rsPlaceOf(copyAt(2))), RSHANDLED, Set(), Set()))
      .then(rsSettle("r1", "s1a", "receipt")).then(rsCrash("r1")).then(rsGiveUp("s1a", "receipt"))
      .then(rsReceipt("r2", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .expect(RSPlaceNeverBack and rs.records.get("s1").place.seq == 2 and rs.last.answer.status == "success")

  run rsWrongMailboxCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1))
      .then(rsReceiptRequest("r1", "s1a", 2, 999, Map("s1" -> rsPlaceOf(copyAt(2))), RSHANDLED, Set(), Set()))
      .then(rsAnswer("r1", "s1a", "receipt"))
      .expect(rs.last.answer.status == "other_mailbox" and rs.records.get("s1").place.seq == 0)

  action rsHandledThenRestored: bool =
    rsCopyAfterBackup.then(wk("r1")).then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1))))).then(mboxRestore)
  run rsRestoreCutsPlaceCaseTest =
    rsHandledThenRestored.then(rsConfirmRecovery).then(rsMail("r2", "s1a", 3))
      .expect(RSPlaceFitsRestore and rs.records.get("s1").mailboxId == mbox.id and rs.records.get("s1").place.seq == 0)

  run rsUnsettledRecoveryCaseTest =
    rsHandledThenRestored.then(rsMail("r2", "s1a", 3))
      .expect(rs.last.answer.status == "unavailable" and rs.last.answer.retryAfterMs > 0
        and rs.records.get("s1").place.seq == 1 and rs.records.get("s1").gaps == Set())

  run rsOwnWaitsCaseTest =
    rsBothCopies.then(rsAdoptS1).then(rsMail("r2", "s2a", 1))
      .expect(RSPredecessorBeforeOwn and not(rs.last.answer.through.keys().contains("s2"))
        and rs.last.answer.retryAfterMs > 0)
  run rsOwnAfterMinuteCaseTest =
    rsBothCopies.then(rsAdoptS1).then(tick(MIN)).then(rsMail("r2", "s2a", 1))
      .then(rsMailPublish("s2a", 2, mbox.id, Map("s1" -> 2), 0)).then(rsTake("r2", "s2a", "mail"))
      .then(rsAnswer("r2", "s2a", "mail"))
      .expect(RSPredecessorBeforeOwn and rs.last.answer.through.keys().contains("s2"))


  run rsRenewedHandoverMinuteCaseTest =
    rsBothCopiesIn("readAge").then(rsAdoptS1).then(tick(MIN - 1)).then(rewrite("s1")).then(tick(1))
      .then(rsMail("r2", "s2a", 1))
      .expect(RSPredecessorBeforeOwn and rs.last.answer.through.keys().contains("s2"))


  action rsLogRestored: bool = initProfile("readLog").then(logRestore(2)).then(rsConfirmRecovery)
  run rsLogLossWithoutRowCaseTest =
    rsLogRestored.then(rsMail("r2", "s2a", 1))
      .expect(RSLossEachSession and rs.last.answer.gaps.exists(g => rsCauses(g) == Set(("log", 2))))
  run rsGapReceiptCaseTest =
    rsLogRestored.then(rsMail("r2", "s1a", 1))
      .then(rsReceiptRequest("r2", "s1a", 2, mbox.id, Map(), RSHANDLED, rs.last.answer.gaps.map(rsGapAck), Set()))
      .then(rsAnswer("r2", "s1a", "receipt"))
      .expect(RSGapUntilReceipt and rs.records.get("s1").gaps == Set() and rsg.confirmed.size() == 1)


  run rsExpiryReplacedMailboxCaseTest =
    initProfile("readAge").then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rewrite("s1")).then(rewrite("s2")).then(rsPass("s1")).then(rsPass("s1"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .then(expire).then(expire).then(expire).then(expireCopy).then(rsAdoptS1).then(rsMail("r2", "s2a", 1))
      .expect(RSExpiryEachMailbox and rs.last.answer.gaps.exists(g =>
        g.session == "s1" and g.lastLost == 1))


  run rsRecopyReopensMailboxCaseTest =
    rsCopyAfterBackup.then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(rsAdoptS1).then(rsPass("s1")).then(rsPass("s2")).then(wk("r1")).then(rsMail("r2", "s2a", 1))
      .then(rsReceipt("r2", "s2a", 2, Map("s1" -> rsPlaceOf(copyAt(1))))).then(rsFinish("s1", "s2"))
      .then(rsRestoreMailbox).then(rsMail("r2", "s2a", 3))
      .then(rsReceiptRequest("r2", "s2a", 4, mbox.id, Map(), RSHANDLED, rs.last.answer.gaps.map(rsGapAck), Set()))
      .then(rsAnswer("r2", "s2a", "receipt"))
      .then(reconnect("r1")).then(readIds("r1"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1")).then(rsMail("r2", "s2a", 5))
      .expect(RSRestoredPredecessorRead and rs.last.answer.through.keys().contains("s1"))


  run rsLateAnswerCaseTest =
    rsTwoCopies.then(rsMailPublish("s1a", 1, 0, Map(), 0)).then(rsTake("r1", "s1a", "mail"))
      .then(rsSettle("r1", "s1a", "mail")).then(rsMake("r1", "s1a", "mail"))
      .then(rsGiveUp("s1a", "mail")).then(rsMail("r2", "s1a", 2)).then(sendAny)
      .then(rsMailPublish("s1a", 3, 0, Map(), 0)).then(deliverAny)
      .expect(rs.programs.get("s1a").firstPage and rs.programs.get("s1a").waits.get("mail") == 3 and rs.outbox == Set())

  run rsWrongContextCaseTest =
    rsTwoCopiesIn("readRights").then(rsMail("r1", "s1a", 1))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map("s1" -> rsPlaceOf(copyAt(2))),
        { logId: 1, logSeq: 4, messageId: 4 }, Set(), Set()))
      .then(rehash("s1")).then(rsContext("s1")).then(rsAnswer("r1", "s1a", "receipt"))
      .expect(RSWrongContextMovesNoPlace and rs.records.get("s1").place.seq == 0
        and rs.records.get("s1").handled.messageId == 4)

  run rsReceiptContextRaceCaseTest =
    rsTwoCopiesIn("readRights").then(rsMail("r1", "s1a", 1))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map("s1" -> rsPlaceOf(copyAt(2))), RSHANDLED, Set(), Set()))
      .then(rsRead("r1", "s1a", "receipt")).then(rehash("s1")).then(rsContext("s1"))
      .then(rsCommit("r1", "s1a", "receipt", "s1"))
      .expect(RSWrongContextMovesNoPlace and rs.records.get("s1").place.seq == 0
        and rs.calls.get(("r1", "s1a", "receipt")).stage == "requested")

  run rsGivenAgainMovesNoPlaceCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsGiveAgain("s1", 3)).then(rsMail("r2", "s1a", 4))
      .then(rsReceiptRequest("r2", "s1a", 5, mbox.id, Map(), RSHANDLED, Set(), rs.programs.get("s1a").given))
      .then(rsAnswer("r2", "s1a", "receipt"))
      .expect(RSGivenMovesNoPlace and rs.records.get("s1").place.seq == 2
        and rs.records.get("s1").givenAgain.next == 2)

  run rsOldMailIdentityCaseTest =
    initProfile("readMail").then(takeBackup).then(rsRestoreMailbox)
      .then(rsMailPublish("s1a", 1, 1, Map("s1" -> 1), 1)).then(rsTake("r2", "s1a", "mail"))
      .then(rsAnswer("r2", "s1a", "mail"))
      .expect(rs.last.answer.status == "other_mailbox" and rs.records.get("s1").mailboxId == 1)


  run rsTwoListsCaseTest =
    initProfile("readAnswers").then(rsListRead("r1", "s1a", Set("A"))).then(rsListRead("r2", "s1b", Set("B")))
      .then(rsListStore("r2", "s1b")).then(rsListStore("r1", "s1a"))
      .expect(RSListRestsOnNewest and rsLastEntry("s1").topics == Set("B"))

  run rsPageAfterBucketLossCaseTest =
    initProfile("readAnswers").then(bucketLoss).then(rsMail("r1", "s1a", 1))
      .expect(RSLossEachSession and ServiceGapFirst and RecordKeepsGap
        and rs.last.answer.gaps.exists(g => rsCauses(g) == Set(("fanout", 2))))


  action rsAlone: bool = initProfile("readAnswers").then(rsCrash("r1")).then(rsRestart("r1", true))


  run rsRenewalAnswersCaseTest =
    rsAlone.then(tick(APART)).then(rsRenewLogin("r1", 0)).then(rsTurn("r1"))
      .then(rsHeartbeat("r1", 2, "s1", true, true)).then(rsHeartbeat("r1", 3, "s1", true, true))
      .then(rsHeartbeat("r1", 3, "s1", false, true))
      .then(all { severalAnswersSeen, rs.beats.size() == 3, nondet x = rs.beats.oneOf() rsBeatAnswer(x) })
      .expect(rs.beats.size() == 2 and rs.beats.forall(x => not(x.awaited)))

  run rsUnavailableBesideStandsCaseTest =
    rsAlone.then(rsHeartbeat("r1", 2, "s1", true, true)).then(rsHeartbeat("r2", 1, "s1", false, false))
      .expect(rs.beats.map(x => (x.maker.replica, x.word)) == Set(("r1", "stands"), ("r2", "unavailable")))


  action rsPassesLost: bool =
    if (bkt.owner == "") takeover("r2")
    else handle(bkt.owner, "s1", false).then(handle(bkt.owner, "s2", false)).then(wk(bkt.owner))

  run rsListLossStartCaseTest =
    initProfile("readAnswers").then(tick(4)).then(loseStart).then(rsPassesLost)
      .then(rsHeartbeat("r1", 1, "s1", false, true))
      .expect(RSGapStart and rs.records.get("s1").gaps.map(g => (rsCauses(g), g.since, g.openStart))
        == Set((Set(("list", 2)), (4 - MAXAGE) * 5000, true)))
  action rsBeatArrives: bool = all { rs.beats.size() == 1, nondet x = rs.beats.oneOf() rsBeatAnswer(x) }



  action rsAnswerBeforePassed: bool =
    initProfile("readAnswers").then(loseStart).then(rsHeartbeat("r1", 1, "s1", false, true)).then(rsBeatArrives)
      .then(publish("B")).then(rsPassesLost).then(rsPassesLost)
  run rsListNotMissedYetCaseTest =
    rsAnswerBeforePassed.expect(AtLeastOnce and bkt.pseq == 3 and log.last == 3 and toGet("s1", ent(3).uid)
      and not(held("s1", ent(3).uid)) and rs.records.get("s1").gaps == Set() and ghost.unanswered.contains("s1"))

  run rsListMissedOncePassedCaseTest =
    rsAnswerBeforePassed.then(rsHeartbeat("r1", 1, "s1", false, true)).then(rsBeatArrives)
      .expect(AtLeastOnce and RSGapStart and RSGapHasCause and rsLast("s1").seq == 4
        and rs.records.get("s1").gaps.map(rsCauses) == Set(Set(("list", 3)))
        and ghost.told.contains(("s1", 1, 3)) and not(ghost.unanswered.contains("s1")))
  run rsAnswerHidesLossFaultControl = rsAnswerBeforePassed.expect(not(AtLeastOnce))
  run rsGoneBeforePlaceFaultControl =
    initProfile("readAnswers").then(loseStart).then(rsHeartbeat("r1", 1, "s1", false, true))
      .expect(not(RSGapHasCause))


  action rsAnswerBeforeStartLoss: bool =
    initProfile("readAnswers").then(bucketLoss).then(rsHeartbeat("r1", 1, "s2", false, true)).then(loseStart)
      .then(publish("B")).then(rsBeatArrives).then(takeover("r2")).then(rsPassesLost)
  run rsAnswerBeforeStartLossCaseTest =
    rsAnswerBeforeStartLoss.expect(AtLeastOnce and bkt.pseq == 3 and ghost.unanswered.contains("s2"))

  run rsAnswerAfterStartLossCaseTest =
    rsAnswerBeforeStartLoss.then(rsHeartbeat("r1", 1, "s2", false, true)).then(rsBeatArrives)
      .expect(AtLeastOnce and not(ghost.unanswered.contains("s2")) and ghost.told.contains(("s2", 1, 3)))

  run rsAnswerBeforeBucketLossCaseTest =
    initProfile("readAnswers").then(loseStart).then(rsPassesLost).then(rsHeartbeat("r1", 1, "s2", false, true))
      .then(bucketLoss).then(rsBeatArrives).expect(ghost.unanswered.contains("s2"))
  run rsOldAnswerCountsFaultControl = rsAnswerBeforeStartLoss.expect(not(AtLeastOnce))


  action rsStartedBehind: bool =
    initProfile("readAnswers").then(loseStart).then(bucketLoss).then(publish("B")).then(takeover("r2"))
      .then(rsPassesLost)


  action rsFirstStart: bool =
    initProfile("readAnswers").then(loseStart).then(bucketLoss).then(publish("B")).then(publish("B"))
      .then(takeover("r2"))
  run rsFirstStartBelowEndCaseTest =
    rsFirstStart.expect(AtLeastOnce and log.first == 3 and log.last == 4 and bkt.pseq == 3 and bkt.began == (1, 3)
      and bkt.pw < 0 and ghost.alerts == 0)

  run rsFirstStartShortLogCaseTest =
    initProfile("readAnswers").then(loseStart).then(bucketLoss).then(takeover("r2"))
      .expect(log.first == 3 and log.last == 2 and bkt.pseq == 2 and bkt.began == (1, 2) and bkt.pw == env.now)
  run rsFirstStartAtEndFaultControl = rsFirstStart.expect(bkt.pseq == 4 and bkt.pw == env.now)
  run rsNoListBesideLostCaseTest = rsStartedBehind.then(follow("s1", Set("A")).fail())

  run rsLostListBackFirstCaseTest =
    rsStartedBehind.then(rsHeartbeat("r1", 1, "s1", false, true)).then(follow("s1", Set("A"))).then(rsBeatArrives)
      .expect(AtLeastOnce and bkt.pseq == 3 and log.last == 5 and not(ghost.unanswered.contains("s1"))
        and ghost.told.contains(("s1", 1, 3)))


  run rsNoListAfterLogBackCaseTest =
    initProfile("repairLists").then(logRestore(1)).then(rsConfirmRecovery).then(follow("s2", Set("A")).fail())
  run rsListBesideLostFaultControl =
    rsStartedBehind.then(follow("s1", Set("A", "B"))).then(rsHeartbeat("r1", 1, "s1", false, true)).then(rsBeatArrives)
      .expect(not(AtLeastOnce))

  run rsRecoveryStartCaseTest =
    initProfile("readLog").then(tick(4)).then(publish("B")).then(tick(4)).then(logRestore(3)).then(rsConfirmRecovery)
      .then(tick(4)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.gaps.map(g => (rsCauses(g), g.since, g.openStart))
        == Set((Set(("log", 2)), 4 * 5000, false)))

  run rsEmptyMailboxStartCaseTest =
    initProfile("readMail").then(tick(4)).then(takeBackup).then(rsRestoreMailbox).then(rsMail("r1", "s1a", 1))
      .then(tick(4)).then(rsMail("r1", "s2a", 2))
      .expect(RSGapStart and SESSIONS.forall(s => rs.records.get(s).gaps
        .map(g => (rsCauses(g), g.since, g.openStart)) == Set((Set(("mailbox", 2)), (4 - 2 * MAXAGE) * 5000, false))))

  run rsSleptTwoCaseTest =
    initProfile("readTwice").then(tick(4)).then(logRestore(2)).then(logRestore(2)).then(rsConfirmRecovery)
      .then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.gaps.map(g => (rsCauses(g), g.since, g.openStart))
        == Set((Set(("log", 3)), (4 - MAXAGE) * 5000, true)))



  run rsSecondPageCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1))
      .then(rsMailPublish("s1a", 2, mbox.id, Map("s1" -> 2), 2)).then(rsTake("r1", "s1a", "mail"))
      .then(rsAnswer("r1", "s1a", "mail")).then(rsReceipt("r1", "s1a", 3, rs.programs.get("s1a").places))
      .expect(RSThroughOwnNumber and rs.records.get("s1").place == rsPlaceOf(copyAt(2)))



  action rsEntryBehindCopy: bool =
    initProfile("readGap").then(rsPass("s1")).then(rsPass("s1")).then(publish("B")).then(publish("B"))
      .then(tick(LIFE)).then(rewrite("s1")).then(rewrite("s2")).then(tick(MAXAGE - LIFE - MIN))
      .then(r1Again).then(rsCopy("s1")).then(tick(MIN))
      .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(rsCopy("s1"))
  run rsLossBelowConfirmedCaseTest =
    rsEntryBehindCopy.then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .then(rsConfirmLast("r1", "s1a", 2))
      .then(tick(MAXAGE - MIN)).then(expireCopy).then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 3))
      .expect(RSExpiryEachMailbox and RSEntryEachGap and RSGapStart
        and rsg.confirmed.map(t => (t.numbers, t.gap.lastLost)) == Set((Set(2), 2))
        and rs.last.answer.gaps.map(g => (rsNumbers(g), g.lastLost)) == Set((Set(1), 1))
        and rs.records.get("s1").notedLost == [{ lo: 1, hi: 2 }])


  run rsListTakenCaseTest =
    initProfile("readLogList").then(logRestore(1)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .then(rsHeartbeat("r1", 1, "s2", false, true))
      .expect(RSOneGapEachLoss and rs.records.get("s2").gaps.map(rsCauses) == Set(Set(("log", 2)))
        and rsLastEntry("s2").topics == Set("A", "B"))


  run rsLossBelowOpenCaseTest =
    rsEntryBehindCopy.then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .then(tick(MAXAGE - MIN)).then(expireCopy).then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 2))
      .expect(RSExpiryEachMailbox and RSEntryEachGap
        and rs.last.answer.gaps.map(g => (rsNumbers(g), g.lastLost)) == Set((Set(2), 2), (Set(1), 1)))

  run rsEntryReceiptKeepsRangeCaseTest =
    rsEntryBehindCopy.then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .then(rsConfirmLast("r1", "s1a", 2)).then(rsMail("r1", "s1a", 3))
      .expect(RSNotedRangesDurable and RSGapHasCause and rs.last.answer.gaps == Set()
        and rs.records.get("s1").notedLost == [{ lo: 2, hi: 2 }])

  run rsPlacePassesRangeCaseTest =
    rsEntryBehindCopy.then(wk("r1")).then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map("s1" -> rsPlaceOf(copyAt(2))), RSHANDLED,
        rs.last.answer.gaps.map(rsGapAck), Set()))
      .then(rsAnswer("r1", "s1a", "receipt"))
      .expect(RSNotedRangesDurable and rs.records.get("s1").notedLost == [])

  run rsRangeWrittenWithGapCaseTest =
    rsEntryBehindCopy.then(rsConnectAt("r1", true, 0))
      .then(rsMailPublish("s1a", 1, 0, Map(), 0)).then(rsTake("r1", "s1a", "mail"))
      .then(rsRead("r1", "s1a", "mail")).then(rsCommit("r1", "s1a", "mail", "s1"))
      .expect(RSNotedRangesDurable and rs.records.get("s1").notedLost == [{ lo: 2, hi: 2 }]
        and rs.records.get("s1").gaps.size() == 1)

  run rsEntrySinceLiteralCaseTest =
    rsEntryBehindCopy.then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.gaps.map(g => (g.since, g.openStart)) == Set((0, true)))



  action rsFourMessages: bool = publish("B").then(publish("B")).then(publish("B")).then(publish("B"))
  action rsFourCopies: bool = rsCopy("s1").then(rsCopy("s1")).then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1"))
  action rsFourAged: bool = ageLog.then(ageLog).then(ageLog).then(ageLog)
  action rsSevenLost: bool =
    initProfile("readRanges").then(rsFourMessages).then(rsFourMessages)
      .then(rsPass("s1")).then(rsPass("s1")).then(rsFourCopies)
      .then(rsMail("r1", "s1a", 1)).then(rsMailOn("r1", "s1a", 2))
      .then(rsReceipt("r1", "s1a", 3, rs.programs.get("s1a").places))
      .then(rsFourCopies).then(loseCopy(7)).then(rsMail("r1", "s1a", 4))
  action rsFiveSixEnded: bool =
    tick(LIFE).then(rewrite("s1")).then(rewrite("s2")).then(tick(MAXAGE - LIFE + MIN))
      .then(rsFourAged).then(rsFourAged).then(expireCopy).then(expireCopy).then(expireCopy)
      .then(expireCopy).then(expireCopy).then(expireCopy).then(rsConnectAt("r1", true, 0))
  run rsLostCopySinceCaseTest =
    rsSevenLost
      .expect(RSGapStart and rs.records.get("s1").place.seq == 4
        and rs.last.answer.gaps.map(g => (g.lastLost, g.since, g.openStart, rsNumbers(g))) == Set((7, 0, false, Set(7)))
        and rs.records.get("s1").notedLost == [{ lo: 7, hi: 7 }])
  run rsLostReceiptKeepsRangeCaseTest =
    rsSevenLost.then(rsConfirmLast("r1", "s1a", 5)).then(rsMail("r1", "s1a", 6))
      .expect(RSNotedRangesDurable and RSGapHasCause and rs.last.answer.gaps == Set()
        and rs.records.get("s1").notedLost == [{ lo: 7, hi: 7 }])

  run rsHigherLossBeforeLowerOpenCaseTest =
    rsSevenLost.then(rsFiveSixEnded).then(rsMail("r1", "s1a", 5))
      .expect(RSExpiryEachMailbox and RSGapStart and RSGapHasCause
        and rs.last.answer.gaps.map(g => (g.lastLost, g.since, g.openStart, rsNumbers(g)))
          == Set((7, 0, false, Set(7)), (7, MIN * 5000, true, Set(5, 6)))
        and rs.records.get("s1").notedLost == [{ lo: 5, hi: 7 }])
  run rsReceiptCutsRangeCaseTest =
    rsSevenLost.then(rsFiveSixEnded).then(rsMail("r1", "s1a", 5))
      .then(rsReceipt("r1", "s1a", 6, Map("s1" -> rsPlaceOf(copyAt(5)))))
      .expect(RSNotedRangesDurable and rs.records.get("s1").place.seq == 5
        and rs.records.get("s1").notedLost == [{ lo: 6, hi: 7 }])

  run rsHigherLossBeforeLowerConfirmedCaseTest =
    rsSevenLost.then(rsConfirmLast("r1", "s1a", 5)).then(rsFiveSixEnded).then(rsMail("r1", "s1a", 6))
      .expect(RSExpiryEachMailbox and RSGapStart and RSGapHasCause
        and rs.last.answer.gaps.map(g => (g.lastLost, g.since, g.openStart, rsNumbers(g)))
          == Set((7, MIN * 5000, true, Set(5, 6)))
        and rs.records.get("s1").notedLost == [{ lo: 5, hi: 7 }])

  run rsRangePrecisionLimitCaseTest =
    initProfile("readMail").expect(RSRANGE_LIMIT == 256
      and rsRangeUnion([{ lo: 1, hi: 1 }, { lo: 3, hi: 3 }], { lo: 5, hi: 5 }, 2)
        == [{ lo: 1, hi: 3 }, { lo: 5, hi: 5 }]
      and rsRangeUnion([{ lo: 1, hi: 1 }, { lo: 3, hi: 3 }], { lo: 5, hi: 5 }, 3)
        == [{ lo: 1, hi: 1 }, { lo: 3, hi: 3 }, { lo: 5, hi: 5 }]
      and rsRangeUnion([{ lo: 1, hi: 1 }, { lo: 7, hi: 8 }], { lo: 2, hi: 6 }, 3) == [{ lo: 1, hi: 8 }])



  action rsTwoRestoresFirstConfirmed: bool =
    initProfile("readTwice").then(logRestore(2)).then(rsConfirmRecovery)
      .then(rsMail("r1", "s1a", 1)).then(rsMail("r1", "s1b", 2))
      .then(rsConfirmLast("r1", "s1a", 3)).then(logRestore(2)).then(rsConfirmRecovery)
  action rsLateReceipt(id: int): bool =
    rsReceiptPublish("s1b", id, mbox.id, rs.programs.get("s1b").logId, Map(), RSHANDLED,
        rs.programs.get("s1b").gaps, Set())
      .then(rsTake("r1", "s1b", "receipt")).then(rsAnswer("r1", "s1b", "receipt"))

  run rsStaleReceiptNameCaseTest =
    rsTwoRestoresFirstConfirmed.then(rsLateReceipt(4)).then(rsMail("r1", "s1a", 5))
      .expect(RSLossEachSession and RSGapIdsFresh and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 3))))

  run rsStaleReceiptAfterSecondPageCaseTest =
    rsTwoRestoresFirstConfirmed.then(rsMail("r1", "s1a", 4)).then(rsLateReceipt(5)).then(rsMail("r1", "s1a", 6))
      .expect(RSLossEachSession and RSGapIdsFresh and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 3))))

  run rsSecondLossHostToldCaseTest =
    rsTwoRestoresFirstConfirmed.then(rsMail("r1", "s1a", 4))
      .expect(RSGapIdsFresh and RSHostTellsEachLoss
        and rsg.told.filter(t => t._1 == "s1a").map(t => t._2.gap.gapId).size() == 2
        and rsg.told.filter(t => t._1 == "s1a").map(t => (t._2.gap.lastLost, t._2.gap.since, t._2.gap.openStart))
          == Set((0, 0, false)))

  run rsOpenGapIdsUniqueCaseTest =
    initProfile("readTwice").then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))
      .expect(RSUniqueOpenGapIds and RSGapIdsFresh and rs.last.answer.gaps.size() == 2
        and rs.last.answer.gaps.map(g => (g.lastLost, g.since, g.openStart)).size() == 1)

  run rsLostListJoinsFreshIdCaseTest =
    initProfile("readAnswers").then(bucketLoss).then(rsMail("r1", "s1a", 1)).then(loseStart).then(rsPassesLost)
      .then(rsHeartbeat("r1", 1, "s1", false, true))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map(), RSHANDLED, rs.programs.get("s1a").gaps, Set()))
      .then(rsAnswer("r1", "s1a", "receipt")).then(rsMail("r1", "s1a", 3))
      .expect(RSGapIdsFresh and RSGapUntilReceipt and RSGapStart
        and rs.last.answer.gaps.map(rsCauses) == Set(Set(("fanout", 2), ("list", 2))))

  run rsOneCallOneMailboxGapCaseTest =
    initProfile("readTwice").then(takeBackup).then(logRestore(2)).then(mboxRestore).then(rsConfirmRecovery)
      .then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.gaps.map(g => (rsCauses(g), g.since, g.openStart))
        == Set((Set(("mailbox", 2), ("log", 2)), (0 - 2 * MAXAGE) * 5000, false)))



  action rsBothRestored: bool = initProfile("readTwice").then(takeBackup).then(logRestore(2)).then(mboxRestore)
  action rsTriesAgain: bool = all {
    rs.last.answer.status == "unavailable", rs.last.answer.gaps == Set(), rs.records.get("s1").gaps == Set(),
    rs.records.get("s1").mailboxId == 1, rs.records.get("s1").logId == 1, unchangedAll,
  }
  run rsMailboxesConfirmedFirstCaseTest =
    rsBothRestored.then(rsConfirmMailboxes).then(rsMail("r1", "s1a", 1)).then(rsTriesAgain)
      .then(rsConfirmLog).then(rsMail("r1", "s1a", 2))
      .expect(RSGapStart and rs.last.answer.gaps.map(rsCauses) == Set(Set(("mailbox", 2), ("log", 2))))
  run rsLogConfirmedFirstCaseTest =
    rsBothRestored.then(rsConfirmLog).then(rsMail("r1", "s1a", 1)).then(rsTriesAgain)
      .then(rsConfirmMailboxes).then(rsMail("r1", "s1a", 2))
      .expect(RSGapStart and rs.last.answer.gaps.map(rsCauses) == Set(Set(("mailbox", 2), ("log", 2))))




  action rsListLostAgain(r: str): bool =
    loseStart.then(rsPassesLost).then(rsHeartbeat(r, 1, "s1", false, true))
      .then(all { rs.beats.size() == 1, nondet x = rs.beats.oneOf() rsBeatAnswer(x) })
  run rsThreeNoticesTwoJoinsCaseTest =
    initProfile("readJoins").then(bucketLoss).then(rsMail("r1", "s1a", 1))
      .then(rsListLostAgain("r1")).then(rsMail("r1", "s1a", 2)).then(rsListLostAgain("r2")).then(rsMail("r1", "s1a", 3))
      .then(rsReceiptRequest("r1", "s1a", 4, mbox.id, Map(), RSHANDLED,
        rs.programs.get("s1a").gaps.exclude(rs.last.answer.gaps.map(rsGapAck)), Set()))
      .then(rsAnswer("r1", "s1a", "receipt"))
      .expect(RSGapHasCause and RSLossKept and RSGapUntilReceipt and RSPageGapOnce
        and rs.records.get("s1").gaps.map(rsCauses) == Set(Set(("fanout", 2), ("list", 2), ("list", 3)))
        and rsg.told.filter(x => x._1 == "s1a").map(x => x._2.causes) == Set(
          Set(("fanout", 2)), Set(("fanout", 2), ("list", 2)), Set(("fanout", 2), ("list", 2), ("list", 3))))

  action rsStandingList: bool =
    initProfile("readJoins").then(bucketLoss).then(rsMail("r1", "s1a", 1)).then(rsHeartbeat("r1", 1, "s1", false, true))
  run rsStandingListDrawsNoGapCaseTest =
    rsStandingList
      .expect(RSGapHasCause and rs.records.get("s1").gaps == rs.last.answer.gaps and rs.last.answer.gaps.size() == 1)

  run rsGapWithoutCauseFaultControl =
    rsStandingList.expect(not(RSGapHasCause) and RSLossKept and RSPageGapOnce and RSHostNotices)

  run rsStandingListGoneFaultControl = rsStandingList.expect(not(RSGapHasCause))


  action rsJoinedUntold: bool =
    initProfile("readJoins").then(bucketLoss).then(rsHeartbeat("r1", 1, "s1", false, true))
      .then(all { rs.beats.size() == 1, nondet x = rs.beats.oneOf() rsBeatAnswer(x) })
      .then(tick(MIN)).then(rsListLostAgain("r2"))
  run rsJoinKeepsOlderLossCaseTest =
    rsJoinedUntold
      .expect(RSLossKept and RSGapStart and RSGapUntilReceipt and RSGapHasCause and rsg.told == Set()
        and rs.records.get("s1").gaps.map(g => (rsCauses(g), g.since))
          == Set((Set(("fanout", 2), ("list", 2)), (0 - MAXAGE) * 5000)))
  run rsForgottenLossFaultControl = rsJoinedUntold.expect(not(RSLossKept))

  run rsGapAgainAfterReconnectCaseTest =
    rsLogRestored.then(rsMail("r1", "s1a", 1)).then(rsReconnect("s1a")).then(rsMail("r1", "s1a", 2))
      .expect(RSPageGapOnce and rs.last.answer.gaps.size() == 1
        and rs.programs.get("s1a").saved == rs.last.answer.gaps.map(g => g.gapId))



  def rsListNow(s: str): RSListId =
    val n = listNum(s, log.last + 1)
    { logId: log.id, seq: n, write: ent(n).uid }
  action rsListBrings(p: str): bool =
    rsListAnswer(p, rsListNow(rsSession(p)), rs.records.get(rsSession(p)).gaps)
  def rsSaid(p: str): Set[int] = rs.programs.get(p).said.keys().map(id => rs.programs.get(p).said.get(id))
  action rsListLost: bool = initProfile("readJoins").then(rsListLostAgain("r1"))

  run rsPageThenListTellsTwiceCaseTest =
    rsListLost.then(rsMail("r1", "s1a", 1)).then(rsListBrings("s1a"))
      .expect(RSHostNotices and RSPageGapOnce and rs.records.get("s1").gaps.size() == 1 and rsSaid("s1a") == Set(2))

  run rsListThenPageTellsOnceCaseTest =
    rsListLost.then(rsListBrings("s1a")).then(rsMail("r1", "s1a", 1))
      .expect(RSHostNotices and rs.last.answer.gaps.size() == 1 and rs.last.answer.gaps == rs.records.get("s1").gaps
        and rsSaid("s1a") == Set(1))

  run rsSameListAgainTellsNothingCaseTest =
    rsListLost.then(rsListBrings("s1a")).then(rsListBrings("s1a"))
      .expect(RSHostNotices and rsg.heard.length() == 2 and rsSaid("s1a") == Set(1))

  run rsPageListTwicePageCaseTest =
    rsListLost.then(rsMail("r1", "s1a", 1)).then(rsListBrings("s1a")).then(rsListBrings("s1a"))
      .then(rsReconnect("s1a")).then(rsMail("r1", "s1a", 2))
      .expect(RSHostNotices and rs.last.answer.gaps.size() == 1 and rsSaid("s1a") == Set(2))

  run rsNextLostListTellsJoinedCaseTest =
    rsListLost.then(rsListBrings("s1a")).then(rsListLostAgain("r2")).then(rsListBrings("s1a"))
      .expect(RSHostNotices and RSGapHasCause and rs.records.get("s1").gaps.size() == 1
        and rs.programs.get("s1a").said.keys().size() == 2 and rsSaid("s1a") == Set(1))

  run rsListGapConfirmedCaseTest =
    initProfile("readJoins").then(rsMail("r1", "s1a", 1)).then(rsListLostAgain("r1")).then(rsListBrings("s1a"))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map(), RSHANDLED, rs.programs.get("s1a").gaps, Set()))
      .then(rsAnswer("r1", "s1a", "receipt"))
      .expect(RSHostNotices and RSGapUntilReceipt and RSLossKept and rs.last.answer.status == "success"
        and rs.records.get("s1").gaps == Set() and rsSaid("s1a") == Set(1))



  action rsFullRecord: bool =
    initProfile("readFull").then(takeBackup)
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))

  run rsFullRecordJoinsCaseTest =
    rsFullRecord.then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .expect(RSGapLimit and RSGapIdsFresh and RSGapUntilReceipt and RSHostTellsEachLoss
        and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 2)), Set(("log", 3), ("log", 4))))


  action rsFullRecordNewMailbox: bool =
    rsFullRecord.then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
  def rsGapsBy: Set[(int, Set[(str, int)])] = rs.last.answer.gaps.map(g => (g.mailboxId, rsCauses(g)))
  run rsFullRecordPairMakesRoomCaseTest =
    rsFullRecordNewMailbox.expect(RSGapLimit and RSRoomByRightPair and RSGapIdsFresh and RSGapHasCause and RSLossKept
      and RSGapStart and RSHostTellsEachLoss and not(rs.last.answer.gapsFull)
      and rsGapsBy == Set((1, Set(("log", 2), ("log", 3))), (2, Set(("mailbox", 2)))))


  run rsPairReceiptEndsNothingCaseTest =
    rsFullRecord.then(mboxRestore).then(rsConfirmRecovery)
      .then(rsReceiptPublish("s1a", 3, mbox.id, log.id, Map(), RSHANDLED, rs.programs.get("s1a").gaps, Set()))
      .then(rsMail("r2", "s1b", 4)).then(rsTake("r1", "s1a", "receipt")).then(rsAnswer("r1", "s1a", "receipt"))
      .expect(rs.last.answer.status == "success" and RSGapUntilReceipt and RSLossKept
        and rs.records.get("s1").gaps.map(rsCauses) == Set(Set(("log", 2), ("log", 3)), Set(("mailbox", 2))))


  action rsFourGaps: bool =
    initProfile("readRoom").then(takeBackup)
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 4))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 5))
  run rsNewestPairMakesRoomCaseTest =
    rsFourGaps.expect(RSGapLimit and RSRoomByRightPair and RSGapStart and RSLossKept and rsGapsBy == Set(
      (1, Set(("log", 2))), (1, Set(("log", 3))), (2, Set(("mailbox", 2), ("log", 4))), (3, Set(("mailbox", 3)))))

  action rsThreeOfOne: bool =
    initProfile("readRoom").then(takeBackup)
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 4))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 5))
  run rsNewestMateMakesRoomCaseTest =
    rsThreeOfOne.expect(RSGapLimit and RSRoomByRightPair and RSGapStart and RSLossKept and rsGapsBy == Set(
      (1, Set(("log", 2))), (1, Set(("log", 3), ("log", 4))), (2, Set(("mailbox", 2))), (3, Set(("mailbox", 3)))))
  run rsFullJoinsOwnOnlyFaultControl =
    rsFullRecordNewMailbox.expect(rs.last.answer.gapsFull and not(RSRoomByRightPair))
  run rsOldestPairFaultControl = rsFourGaps.expect(not(RSRoomByRightPair))
  run rsOldestMateFaultControl = rsThreeOfOne.expect(not(RSRoomByRightPair))
  run rsJoinedPairLastFaultControl = rsFourGaps.expect(not(RSRoomByRightPair))


  action rsNoteAfterRestore: bool =
    rsListOpen("r1", "s1", false).then(rsListLook("r1", "s1")).then(rsRestoreMailbox).then(rsListNote("r1", "s1"))
      .then(rsListGiveUp("r1", "s1"))


  action rsGapNotedAfterRestore: bool =
    initProfile("readFull").then(takeBackup).then(logRestore(2)).then(rsConfirmRecovery).then(rsNoteAfterRestore)
  run rsGapNotedAfterRestoreCaseTest =
    rsGapNotedAfterRestore.then(rsMail("r1", "s1a", 1))
      .expect(RSRoomByRightPair and RSGapHasCause and RSGapStart and RSLossKept
        and rsGapsBy == Set((1, Set(("log", 2))), (2, Set(("mailbox", 2)))))

  action rsMailAfterRestore: bool =
    initProfile("readFull").then(takeBackup).then(rsRestoreMailbox).then(rsMail("r1", "s1a", 1))
  run rsRecordNamesNewMailboxCaseTest =
    rsMailAfterRestore.expect(RSRoomByRightPair and rs.records.get("s1").mailboxId == 2
      and rs.records.get("s1").gaps.map(g => g.mailboxId) == Set(2))

  run rsOldMailboxIdKeptFaultControl =
    initProfile("readFull").then(takeBackup).then(rsRestoreMailbox).then(rsMailPublish("s1a", 1, 0, Map(), 0))
      .then(rsTake("r1", "s1a", "mail")).then(rsSettle("r1", "s1a", "mail"))
      .expect(not(RSRoomByRightPair) and rs.records.get("s1").mailboxId == 1)


  run rsRoomMadeBeforeRestoreCaseTest =
    rsFullRecord.then(rsRestoreMailbox).then(logRestore(2)).then(rsConfirmRecovery).then(rsNoteAfterRestore)
      .expect(RSGapLimit and RSRoomByRightPair and RSGapHasCause and RSLossKept
        and rs.records.get("s1").gaps.map(g => (g.mailboxId, rsCauses(g)))
          == Set((1, Set(("log", 2), ("log", 3))), (2, Set(("mailbox", 2), ("log", 4)))))
  run rsPresentMailboxJudgedFaultControl = rsGapNotedAfterRestore.expect(not(RSRoomByRightPair))


  action rsFullApart: bool =
    initProfile("readFull").then(takeBackup)
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))


  action rsFullRecordAlone: bool =
    rsFullApart.then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
  run rsFullRecordAloneCaseTest =
    rsFullRecordAlone
      .expect(RSGapLimit and rs.last.answer.status == "page" and rs.last.answer.through == Map()
        and rs.last.answer.copies == [] and rs.last.answer.retryAfterMs > 0
        and RSRoomByRightPair and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 2)), Set(("mailbox", 2)))
        and rs.last.answer.gaps == rs.records.get("s1").gaps and rs.records.get("s1").mailboxId == 2)

  run rsFullRecordMakesRoomCaseTest =
    rsFullRecordAlone.then(rsConfirmLast("r1", "s1a", 4)).then(rsMail("r1", "s1a", 5))
      .expect(RSGapLimit and RSLossEachSession and RSGapUntilReceipt and rs.records.get("s1").mailboxId == 3
        and rs.last.answer.gaps.map(rsCauses) == Set(Set(("mailbox", 3))))



  action rsFullForReader: bool = rsFullRecord.then(rsAdoptS1).then(rsMail("r1", "s2a", 3))
  run rsPageGapLimitCaseTest =
    rsFullForReader
      .expect(RSGapLimit and RSPageEnds and rs.last.answer.gaps == rs.records.get("s1").gaps
        and rs.last.answer.gaps.size() == 2 and rs.records.get("s2").gaps.map(rsCauses) == Set(Set(("log", 3)))
        and rs.last.answer.through.keys() == Set("s1") and rs.last.answer.retryAfterMs > 0)

  run rsPageGapLimitThenRoomCaseTest =
    rsFullForReader.then(rsConfirmLast("r1", "s2a", 4)).then(rsMail("r1", "s2a", 5))
      .expect(RSGapLimit and RSLossEachSession and RSGapUntilReceipt and RSPageCut
        and rs.records.get("s1").gaps == Set() and rs.last.answer.gaps == Set()
        and rs.records.get("s2").gaps.size() == 1
        and rs.last.answer.through.keys() == Set("s1") and rs.last.answer.retryAfterMs > 0)
  run rsOwnGapAfterMinuteCaseTest =
    rsFullForReader.then(rsConfirmLast("r1", "s2a", 4)).then(tick(MIN)).then(rsMail("r1", "s2a", 5))
      .expect(RSPageCut and RSPageEnds and rs.last.answer.gaps == rs.records.get("s2").gaps
        and rs.last.answer.gaps.size() == 1 and rs.last.answer.through.keys() == Set("s1", "s2"))

  run rsPageGapLimitMoreCaseTest =
    initProfile("readFull").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 3))
      .expect(RSGapLimit and RSPageEnds and RSPageCut and rs.last.answer.gaps == rs.records.get("s1").gaps
        and rs.last.answer.copies.length() == 1 and rs.last.answer.through.keys() == Set("s1", "s2")
        and rs.last.answer.through.get("s2") == RSZERO and rs.last.answer.more and rs.last.answer.retryAfterMs == 0)



  action rsPageCutOwnGap: bool =
    initProfile("readFull").then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(wk("r1"))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 2))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 3))
  run rsPageCutOwnGapCaseTest =
    rsPageCutOwnGap
      .expect(RSGapLimit and RSPageCut and RSPageEnds
        and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 3)), Set(("log", 2)))
        and rs.last.answer.copies.length() == 1 and rs.last.answer.copies[0].session == "s1"
        and rs.last.answer.through.keys() == Set("s1", "s2") and rs.last.answer.through.get("s2") == RSZERO
        and rs.last.answer.more and rs.last.answer.retryAfterMs == 0)

  run rsPageCutThenRestCaseTest =
    rsPageCutOwnGap.then(rsConfirmLast("r1", "s2a", 4)).then(rsMail("r1", "s2a", 5))
      .expect(RSPageCut and RSGapUntilReceipt and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 3)))
        and rs.last.answer.copies.length() == 2 and rs.last.answer.through.get("s2").seq == 2)

  run rsPageCutWaitsCaseTest =
    initProfile("readFull")
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 2))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 3))
      .expect(RSPageCut and RSPageEnds and rs.last.answer.gaps.size() == 2
        and rs.last.answer.through == Map("s1" -> RSZERO, "s2" -> RSZERO)
        and not(rs.last.answer.more) and rs.last.answer.retryAfterMs > 0)


  run rsPageCutFoundGapCaseTest =
    initProfile("readFull").then(publish("B")).then(publish("B")).then(publish("B"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(wk("r1"))
      .then(logRestore(5)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1)).then(loseCopy(2))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 2))
      .expect(RSGapLimit and RSPageCut and RSPageEnds and rs.records.get("s2").gaps.exists(g => g.lastLost == 2)
        and rs.last.answer.gaps.size() == 2 and rs.last.answer.gaps.forall(g => g.lastLost == 0)
        and rs.last.answer.copies.length() == 1 and rs.last.answer.copies[0].seq == 1
        and rs.last.answer.through.get("s2") == rsPlaceOf(copyAt(1)) and rs.last.answer.more)




  run rsPageCutJoinedGapCaseTest =
    initProfile("readFull").then(publish("B")).then(publish("B")).then(publish("B"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(wk("r1"))
      .then(logRestore(5)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .then(logRestore(5)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 2)).then(loseCopy(2))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 3))
      .expect(RSGapLimit and RSPageCut and RSPageEnds and RSLossKept
        and rs.records.get("s2").gaps.map(g => (rsCauses(g), g.lastLost))
          == Set((Set(("log", 2)), 0), (Set(("log", 3)), 2))
        and rs.last.answer.gaps.size() == 2 and rs.last.answer.gaps.forall(g => g.lastLost == 0)
        and rs.last.answer.copies == [] and rs.last.answer.through.get("s2") == RSZERO
        and not(rs.last.answer.more) and rs.last.answer.retryAfterMs > 0)

  run rsWaitWithoutEndFaultControl =
    rsBothCopies.then(rsAdoptS1).then(tick(MIN)).then(rsMail("r2", "s2a", 1)).expect(not(RSPageCut))



  run rsFullPageFirstCaseTest =
    rsFullApart.then(rsReconnect("s1a")).then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .expect(RSGapLimit and rs.last.answer.gapsFull and not(rs.programs.get("s1a").firstPage)
        and rs.programs.get("s1a").places == Map()
        and rs.programs.get("s1a").full == rs.last.answer.gaps.map(rsGapAck))
  run rsFullPageFirstConfirmedCaseTest =
    rsFullApart.then(rsReconnect("s1a")).then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .then(rsConfirmLast("r1", "s1a", 4))
      .expect(rs.last.answer.status == "success" and rs.records.get("s1").mailboxId == 3
        and rs.records.get("s1").gaps.map(rsCauses) == Set(Set(("mailbox", 3))))

  run rsFullReceiptSaysSoCaseTest =
    rsFullApart.then(mboxRestore).then(rsConfirmRecovery)
      .then(rsReceiptRequest("r1", "s1a", 3, mbox.id, Map(), RSHANDLED, Set(), Set()))
      .then(rsAnswer("r1", "s1a", "receipt"))
      .expect(rs.last.answer.status == "unavailable" and rs.last.answer.gapsFull and RSRoomByRightPair
        and rs.records.get("s1").mailboxId == 2)


  action rsFullWhileWaiting: bool =
    initProfile("readFull").then(takeBackup)
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 2))
      .then(rsAdoptS1).then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 3))
  run rsFullPageWhileOwnWaitsCaseTest =
    rsFullWhileWaiting
      .expect(RSGapLimit and RSPredecessorBeforeOwn and rsOwnWaits(rs.last.request, rs.last.answer)
        and rs.last.answer.gapsFull and rs.last.answer.through == Map() and rs.last.answer.copies == []
        and rs.last.answer.gaps == rs.records.get("s2").gaps and rs.last.answer.gaps.size() == 2
        and rs.records.get("s2").mailboxId == 2)

  run rsFullWhileWaitingMakesRoomCaseTest =
    rsFullWhileWaiting.then(rsConfirmLast("r1", "s2a", 4)).then(rsMail("r1", "s2a", 5))
      .expect(RSGapLimit and RSPageCut and RSPageEnds and RSLossEachSession and not(rs.last.answer.gapsFull)
        and rs.last.answer.gaps == rs.records.get("s1").gaps and rs.last.answer.gaps.size() == 1
        and rs.last.answer.through.keys() == Set("s1") and rs.last.answer.retryAfterMs > 0
        and rs.records.get("s2").gaps.map(rsCauses) == Set(Set(("mailbox", 3))))


  run rsReceiptOtherSessionCaseTest =
    rsLogRestored.then(rsMail("r2", "s1a", 1))
      .then(rsReceiptRequest("r2", "s1a", 2, mbox.id, Map(), RSHANDLED,
        rs.last.answer.gaps.map(g => { session: "s2", gapId: g.gapId }), Set()))
      .then(rsAnswer("r2", "s1a", "receipt"))
      .expect(RSGapUntilReceipt and rs.last.answer.status == "success" and rs.records.get("s1").gaps == Set())


  run rsReceiptUnknownIdCaseTest =
    rsLogRestored.then(rsMail("r2", "s1a", 1)).then(rsMail("r2", "s2a", 2))
      .then(rsReceiptRequest("r2", "s2a", 3, mbox.id, Map(), RSHANDLED,
        rs.records.get("s1").gaps.map(rsGapAck).union(Set({ session: "s2", gapId: 1000 })), Set()))
      .then(rsAnswer("r2", "s2a", "receipt"))
      .expect(rs.last.answer.status == "success" and SESSIONS.forall(s => rs.records.get(s).gaps.size() == 1))



  action rsEntryAboveOther: bool =
    initProfile("readGap").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2"))
      .then(publish("B")).then(publish("B")).then(tick(LIFE)).then(rewrite("s1")).then(rewrite("s2"))
      .then(tick(MAXAGE - LIFE - MIN)).then(r1Again).then(rsCopy("s1")).then(tick(MIN))
      .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(rsCopy("s2")).then(wk("r1"))
      .then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s2a", 1))
  action rsBothEnded: bool = tick(MAXAGE).then(expireCopy).then(expireCopy).then(rsConnectAt("r1", true, 0))
  run rsEntryEndsToldAgainCaseTest =
    rsEntryAboveOther.then(rsBothEnded).then(rsMail("r1", "s2a", 2))
      .expect(RSExpiryEachMailbox and RSGapStart and RSGapHasCause
        and rs.last.answer.gaps.map(g => (g.lastLost, g.openStart, rsNumbers(g)))
          == Set((2, true, Set(2)), (2, true, Set()))
        and rs.records.get("s2").notedLost == [{ lo: 1, hi: 2 }])

  run rsEntryEndsNoThirdGapCaseTest =
    rsEntryAboveOther.then(rsBothEnded)
      .then(rsMailPublish("s2a", 2, 0, Map(), 0)).then(rsTake("r1", "s2a", "mail"))
      .then(rsSettle("r1", "s2a", "mail")).then(rsMake("r1", "s2a", "mail"))
      .then(if (rs.calls.get(("r1", "s2a", "mail")).stage == "requested") rsSettle("r1", "s2a", "mail")
        else unchangedAll)
      .expect(RSGapHasCause and RSNotedRangesDurable and rs.records.get("s2").gaps.size() == 2)


  run rsEntryEndsAfterGapReceiptCaseTest =
    rsEntryAboveOther.then(rsConfirmLast("r1", "s2a", 2)).then(rsBothEnded).then(rsMail("r1", "s2a", 3))
      .expect(RSGapHasCause and rsg.confirmed.size() == 1 and rs.records.get("s2").place.seq == 0
        and rs.last.answer.gaps.map(g => (g.lastLost, g.openStart, rsNumbers(g))) == Set((2, true, Set()))
        and rs.records.get("s2").notedLost == [{ lo: 1, hi: 2 }])


  run rsEmptyLogSinceLiteralCaseTest =
    initProfile("readLog").then(tick(4)).then(logRestore(0)).then(rsConfirmRecovery)
      .then(tick(4)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart
        and rs.last.answer.gaps.map(g => (g.since, g.openStart)) == Set(((4 - 2 * MAXAGE) * 5000, true)))



  action rsHears(s: str): bool =
    rsConnectAt("r1", true, 0).then(rsMail("r1", if (s == "s1") "s1a" else "s2a", rs.nextRequestId))
  def rsHeardStart(s: str): Set[(Set[(str, int)], int, bool)] =
    rs.records.get(s).gaps.map(g => (rsCauses(g), g.since, g.openStart))

  run rsDrawnLateLogCaseTest =
    initProfile("readLog").then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(wk("r1")).then(tick(AGE71)).then(logRestore(0)).then(tick(2 * HOUR)).then(rsConfirmRecovery)
      .then(rsHears("s1"))
      .expect(RSRecoveryStart and RSGapStart and bkt.pat == AGE71 and bkt.logAt == 0
        and rsHeardStart("s1") == Set((Set(("log", 2)), (0 - MAXAGE) * 5000, true)))

  run rsDrawnLateMailboxCaseTest =
    initProfile("readMail").then(takeBackup).then(tick(4)).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(tick(AGE71 - 4)).then(mboxRestore).then(tick(2 * HOUR)).then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSRecoveryStart and RSGapStart
        and rsHeardStart("s1") == Set((Set(("mailbox", 2)), (AGE71 + 2 * HOUR - 2 * MAXAGE) * 5000, false)))



  action rsMailboxOutage: bool =
    initProfile("readDraw").then(takeBackup).then(tick(4)).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(wk("r1")).then(tick(AGE71 - 4)).then(tick(96 * HOUR)).then(mailboxesBack(bkt, AGE71))
      .then(rsConfirmRecovery)
  run rsMailboxOutageStartCaseTest =
    rsMailboxOutage.expect(RSRecoveryStart and bkt.pat == AGE71 + 96 * HOUR and rs.mailboxRecovery.at == 4 - MAXAGE)


  run rsPlaceKeyTimeFaultControl = rsMailboxOutage.expect(not(RSRecoveryStart) and rs.mailboxRecovery.at > 4)


  action rsPlaceThenLogLost: bool =
    initProfile("readDraw").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .then(tick(4)).then(publish("B")).then(tick(AGE71 - 4)).then(logRestore(0)).then(tick(100 * HOUR))
  run rsStoodStillCaseTest =
    rsPlaceThenLogLost.then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSRecoveryStart and RSGapStart
        and rsHeardStart("s1") == Set((Set(("log", 2)), (0 - MAXAGE) * 5000, true)))


  run rsKeptEntryEndsLogCaseTest =
    initProfile("readDraw").then(tick(4)).then(publish("B")).then(rewrite("s1")).then(rewrite("s2"))
      .then(tick(MAXAGE - 4)).then(ageLog).then(ageLog).then(logRestore(3))
      .then(tick(HOUR)).then(ageLog).then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSRecoveryStart and RSGapStart and log.first > rs.logRecovery.through
        and rsHeardStart("s1") == Set((Set(("log", 2)), (HOUR - MAXAGE) * 5000, true)))

  run rsKeptEntryEndsMailboxCaseTest =
    initProfile("readDraw").then(tick(4)).then(publish("B")).then(rewrite("s1")).then(rewrite("s2"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(takeBackup)
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(tick(AGE71 - 4)).then(mboxRestore).then(tick(2 * HOUR))
      .then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(rsConfirmRecovery).then(rsHears("s2"))
      .expect(RSRecoveryStart and RSGapStart and mbox.first > rs.mailboxRecovery.through
        and rsHeardStart("s2") == Set((Set(("mailbox", 2)), (AGE71 + 2 * HOUR - 2 * MAXAGE) * 5000, false)))


  run rsNoPlaceTwoGapsCaseTest =
    initProfile("readDraw").then(tick(AGE71)).then(bucketLoss).then(rsHears("s1"))
      .then(logRestore(0)).then(tick(2 * HOUR)).then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSGapStart and bkt.pat < 0 and rsHeardStart("s1") == Set(
        (Set(("fanout", 2)), (AGE71 - MAXAGE) * 5000, true),
        (Set(("log", 2)), (AGE71 + 2 * HOUR - 2 * MAXAGE) * 5000, true)))

  run rsNoPlaceOneGapCaseTest =
    initProfile("readDraw").then(tick(AGE71)).then(bucketLoss).then(logRestore(0))
      .then(tick(2 * HOUR)).then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSGapStart and rsHeardStart("s1") == Set(
        (Set(("fanout", 2), ("log", 2)), (AGE71 + 2 * HOUR - 2 * MAXAGE) * 5000, true)))



  run rsNoPlaceStoodStillCaseTest =
    initProfile("readDraw").then(tick(AGE71)).then(bucketLoss).then(logRestore(0))
      .then(tick(100 * HOUR)).then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSRecoveryStart and RSGapStart and rs.logRecovery.at > 0 and rsHeardStart("s1") == Set(
        (Set(("fanout", 2), ("log", 2)), (AGE71 + 100 * HOUR - 2 * MAXAGE) * 5000, true)))



  action rsNewEntryAtThrough: bool =
    initProfile("listRestore").then(logRestore(1)).then(tick(1)).then(logCut(0)).then(publish("A")).then(tick(1))
      .then(rsConfirmRecovery)


  action rsNewEntryBelowThrough: bool =
    initProfile("listRestore").then(publish("B")).then(logRestore(2)).then(tick(1)).then(logCut(0)).then(publish("A"))
      .then(tick(1)).then(rsConfirmRecovery)

  action rsS2Hears: bool =
    r1Again.then(wk("r1")).then(rsListCall("r1", "s2a", 1, rsSignsOn("s2a"))).then(rsMail("r1", "s2a", 2))

  def rsNewEntryHeard: bool = RSRecoveryStart and RSGapStart and rs.logRecovery.through == 0
    and rs.logRecovery.at == 2 - 2 * MAXAGE and rsg.oldestLost == Set(("log", 2, 0, 0), ("log", 2, 0, 1))
    and rs.last.answer.status == "page" and rs.last.answer.gaps.map(g => (rsCauses(g), g.since, g.openStart))
      == Set((Set(("log", 2)), (2 - 2 * MAXAGE) * 5000, true))
    and rsSaid("s2a") == Set(1)
  run rsNewEntryAtThroughCaseTest = rsNewEntryAtThrough.then(rsS2Hears).expect(rsNewEntryHeard)
  run rsNewEntryBelowThroughCaseTest = rsNewEntryBelowThrough.then(rsS2Hears).expect(rsNewEntryHeard)


  action rsOneLossNewEntry: bool =
    initProfile("listRestore").then(logRestore(0)).then(tick(1)).then(publish("A")).then(tick(1))
      .then(rsConfirmRecovery)
  run rsOneLossNewEntryCaseTest =
    rsOneLossNewEntry.expect(RSRecoveryStart and log.last == 1 and rs.logRecovery.at == 2 - 2 * MAXAGE)

  run rsOneLossNewEntryFaultControl = rsOneLossNewEntry.expect(not(RSRecoveryStart) and rs.logRecovery.at == 1)
  run rsTwoLossesLaterStartFaultControl = rsNewEntryAtThrough.expect(not(RSRecoveryStart) and rs.logRecovery.at == 2)

  run rsMailboxIdentityWaitsForDrawCaseTest =
    initProfile("readDraw").then(takeBackup).then(mboxRestore).then(reconnect("r1")).then(readIds("r1").fail())
  run rsLogIdentityWaitsForDrawCaseTest =
    initProfile("readDraw").then(logRestore(2)).then(reconnect("r1")).then(readIds("r1").fail())

  action rsRestingOwner: bool =
    initProfile("readDraw").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .then(tick(HOUR)).then(takeBackup).then(mboxRestore).then(tick(2 * HOUR))
  run rsRestingOwnerWaitsForDrawCaseTest = rsRestingOwner.expect(RSDrawFirst and bkt.pat == HOUR)
  run rsRestingOwnerAfterDrawCaseTest =
    rsRestingOwner.then(rsConfirmRecovery).then(tick(HOUR)).expect(RSDrawFirst and bkt.pat == 4 * HOUR)



  run rsTailLossLateStartCounterexample =
    initProfile("readDraw").then(tick(100 * HOUR))
      .expect(lostSince(Set(), Set(69 * HOUR)) <= 10 * HOUR and lostSince(Set(), Set(69 * HOUR, 99 * HOUR)) > 10 * HOUR)

  run rsDrawThenPlaceCaseTest =
    rsPlaceThenLogLost.then(rsConfirmRecovery).then(r1Again).then(wk("r1")).then(rsHears("s1"))
      .expect(RSDrawFirst and RSRecoveryStart and RSGapStart and bkt.plog == log.id and bkt.pat == AGE71 + 100 * HOUR
        and rsHeardStart("s1") == Set((Set(("log", 2)), (0 - MAXAGE) * 5000, true)))

  run rsDrawAfterPlaceMovedFaultControl =
    rsPlaceThenLogLost.then(r1Again).then(wk("r1")).then(rsConfirmRecovery)
      .expect(not(RSRecoveryStart) and rs.logRecovery.at > 4)
  run rsRestingPlaceFaultControl = rsRestingOwner.expect(not(RSDrawFirst))
  run rsCopyBeforeDrawFaultControl =
    initProfile("readDraw").then(takeBackup).then(publish("B")).then(mboxRestore).then(r1Again)
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).expect(not(RSDrawFirst))
  run rsLogPlaceBeforeDrawFaultControl =
    initProfile("readDraw").then(logRestore(2)).then(r1Again)
      .then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .expect(not(RSDrawFirst))

  run rsPlaceBeforeLossDrawFaultControl =
    initProfile("readDraw").then(takeBackup).then(tick(4)).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))
      .then(tick(AGE71 - 4)).then(mboxRestore).then(bucketLoss).then(tick(100 * HOUR))
      .then(reconnect("r1")).then(readIds("r1")).then(takeover("r1")).then(rsConfirmRecovery)
      .expect(not(RSRecoveryStart))

  action rsNonemptyBackup: bool =
    initProfile("readClip").then(tick(4)).then(publish("B")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(wk("r1")).then(takeBackup)
  run rsNonemptyMailboxSinceLiteralCaseTest =
    rsNonemptyBackup.then(tick(4)).then(rsRestoreMailbox).then(tick(4)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.gaps.map(g => (g.since, g.openStart)) == Set((4 * 5000, false)))

  run rsClipKeepsOldLogCaseTest =
    rsNonemptyBackup.then(rsCopy("s1")).then(wk("r1")).then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(3)))))
      .then(rsRestoreMailbox).then(rsMail("r1", "s1a", 3))
      .expect(RSClipKeepsLog and RSThroughOwnNumber
        and rs.records.get("s1").place == { seq: 2, logId: 1, logSeq: 4 }
        and rs.last.answer.through.get("s1") == { seq: 2, logId: 1, logSeq: 4 })

  run rsClipKeepsOthersLogCaseTest =
    rsNonemptyBackup.then(rsCopy("s1")).then(wk("r1")).then(rsAdoptS1).then(rsMail("r1", "s2a", 1))
      .then(rsReceipt("r1", "s2a", 2, Map("s1" -> rsPlaceOf(copyAt(3)))))
      .then(rsRestoreMailbox).then(rsMail("r1", "s2a", 3))
      .expect(RSClipKeepsLog and RSThroughOwnNumber
        and rs.records.get("s1").othersPlace == { seq: 2, logId: 1, logSeq: 4 }
        and rs.last.answer.through.get("s1") == { seq: 2, logId: 1, logSeq: 4 })


  run rsFirstReaderHighestCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsAdoptS1).then(rsMail("r1", "s2a", 3))
      .then(rsReceipt("r1", "s2a", 4, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .expect(RSReaderStartsAtHighest and rs.records.get("s1").othersPlace == rsPlaceOf(copyAt(2)))



  action rsReadBeforeRow: bool =
    initProfile("readMail").then(takeBackup).then(rsRestoreMailbox).then(r1Again)
      .then(publish("B")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsCopy("s1"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(wk("r1"))
      .then(rsAdoptS1).then(publish("B")).then(rsPass("s2")).then(rsCopy("s2")).then(tick(MIN))
      .then(rsMail("r2", "s2a", 1)).then(rsMailOn("r2", "s2a", 2)).then(rsMailOn("r2", "s2a", 3))
  action rsEarlyReceipt: bool =
    rsReceiptRequest("r2", "s2a", 4, mbox.id, rs.programs.get("s2a").places, { logId: 1, logSeq: 6, messageId: 6 },
      rs.programs.get("s2a").gaps, Set()).then(rsAnswer("r2", "s2a", "receipt"))
  run rsAboveRowWritesNothingCaseTest =
    rsReadBeforeRow.then(rsEarlyReceipt)
      .expect(RSAboveRowWritesNothing and rs.last.answer.status == "unavailable" and rs.last.answer.retryAfterMs > 0
        and rs.last.request.places.get("s2").seq == 5 and rs.last.request.gaps.size() == 2
        and rs.records.get("s2").handled == RSHANDLED
        and SESSIONS.forall(s => rs.records.get(s).place == RSZERO and rs.records.get(s).othersPlace == RSZERO
          and rs.records.get(s).gaps.size() == 1))

  run rsAboveRowThenWrittenCaseTest =
    rsReadBeforeRow.then(rsEarlyReceipt).then(wk("r1")).then(rsEarlyReceipt)
      .expect(rs.last.answer.status == "success" and rs.records.get("s2").handled.messageId == 6
        and rs.records.get("s2").place == rsPlaceOf(copyAt(5))
        and rs.records.get("s1").othersPlace == rsPlaceOf(copyAt(2))
        and SESSIONS.forall(s => rs.records.get(s).gaps == Set()))


  run rsRestoredHandoverStillReadCaseTest =
    rsTwoCopiesIn("readLog").then(rsAdoptS1).then(logRestore(4)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .expect(RSRestoredPredecessorRead and rs.last.answer.through.keys().contains("s1"))
  run rsRefusedMailKeepsGapCounterCaseTest =
    rsBothRestored.then(rsConfirmMailboxes).then(rsMail("r1", "s1a", 1))
      .expect(rs.last.answer.status == "unavailable" and rs.nextGapId == 1
        and rs.records.get("s1") == rsRecordAt(1))
  run rsRefusedReceiptKeepsGapCounterCaseTest =
    rsTwoCopiesIn("readTwice").then(rsMail("r1", "s1a", 1)).then(takeBackup)
      .then(logRestore(4)).then(mboxRestore).then(rsConfirmLog)
      .then(rsReceipt("r2", "s1a", 2, Map()))
      .expect(rs.last.answer.status == "unavailable" and rs.nextGapId == 1
        and rs.records.get("s1") == rsRecordAt(1))
  run rsUnsettledHeartbeatKeepsGapCounterCaseTest =
    initProfile("readLogList").then(logRestore(1))
      .then(rsHeartbeat("r1", 1, "s2", false, true))
      .expect(rs.nextGapId == 1 and rs.records.get("s2") == rsRecordAt(1)
        and rs.beats.forall(x => x.word == "stands" and not(x.mail) and not(x.gaps)))
  run rsOnlyLogConfirmationAllowsListCaseTest =
    initProfile("repairLists").then(takeBackup).then(mboxRestore)
      .then(rsListRead("r1", "s1a", Set("A"))).then(rsListStore("r1", "s1a"))
      .expect(rsLastEntry("s1").topics == Set("A") and RSListRestsOnNewest)


  action rsMailRead(r: str, p: str, id: int): bool =
    rsMailPublish(p, id, 0, Map(), 0).then(rsTake(r, p, "mail")).then(rsRead(r, p, "mail"))
  run rsRefusedReadKeepsNoProposalCaseTest =
    rsBothRestored.then(rsConfirmMailboxes).then(rsMailRead("r1", "s1a", 1))
      .expect(rs.calls.get(("r1", "s1a", "mail")).answer.status == "unavailable"
        and rs.calls.get(("r1", "s1a", "mail")).snapshots.keys() == Set("s1")
        and rs.calls.get(("r1", "s1a", "mail")).proposals == Map())
  run rsFullPageKeepsNoProposalCaseTest =
    rsFullApart.then(mboxRestore).then(rsConfirmRecovery).then(rsMailRead("r1", "s1a", 3))
      .expect(rs.calls.get(("r1", "s1a", "mail")).answer.status == "page"
        and rs.calls.get(("r1", "s1a", "mail")).proposals == Map())


  action rsLogUnconfirmed: bool = initProfile("repairLists").then(logRestore(2))
  run rsListReadWaitsForLogCaseTest = rsLogUnconfirmed.then(rsListRead("r1", "s1a", Set("A")).fail())
  run rsListStoreWaitsForLogCaseTest =
    initProfile("repairLists").then(rsListRead("r1", "s1a", Set("A"))).then(logRestore(2))
      .then(rsListStore("r1", "s1a").fail())
  run rsFollowWaitsForLogCaseTest = rsLogUnconfirmed.then(follow("s1", Set("A")).fail())
  run rsHandoverWaitsForLogCaseTest =
    rsLogUnconfirmed.then(rsProgramStops("s1a")).then(rsProgramStops("s1b")).then(rsAdopt("s1", "s2").fail())
  run rsListWritesAfterConfirmationCaseTest =
    rsLogUnconfirmed.then(rsConfirmLog).then(rsListRead("r1", "s1a", Set("A"))).then(rsListStore("r1", "s1a"))
      .then(follow("s1", Set("B"))).then(rsAdoptS1)
      .expect(rsLastEntry("s1").topic == "s2" and rsLastEntry("s1").topics == Set("B"))

  run rsGiveAgainWaitsForMailboxCaseTest = rsHandledThenRestored.then(rsGiveAgain("s1", 3).fail())

  run rsGiveAgainAfterConfirmationCaseTest =
    initProfile("readMail").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(takeBackup).then(mboxRestore).then(rsConfirmMailboxes).then(rsMail("r2", "s1a", 3))
      .then(rsGiveAgain("s1", 4))
      .expect(rs.records.get("s1").mailboxId == mbox.id and rs.records.get("s1").place.seq == 1
        and rs.records.get("s1").givenAgain.mailboxId == mbox.id and rs.records.get("s1").givenAgain.to == 1)


  run rsGiveAgainCutsOldRecordCaseTest =
    initProfile("readMail").then(publish("B")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1")).then(takeBackup)
      .then(rsCopy("s1")).then(wk("r1")).then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2))))).then(mboxRestore).then(rsConfirmRecovery)
      .then(rsGiveAgain("s1", 3))
      .expect(RSGivenAgainFits and RSGapStart and rs.records.get("s1").mailboxId == mbox.id
        and rs.records.get("s1").place.seq == 1 and rs.records.get("s1").givenAgain.to == 1
        and rs.records.get("s1").gaps.map(rsCauses) == Set(Set(("mailbox", 2))))

  run rsGiveAgainNothingLeftCaseTest =
    rsHandledThenRestored.then(rsConfirmRecovery)
      .expect(rsGiveAgainAnswer("s1", 3) == "nothing" and rs.records.get("s1").mailboxId == 1)
  run rsGiveAgainNothingWritesNothingCaseTest =
    rsHandledThenRestored.then(rsConfirmRecovery).then(rsGiveAgain("s1", 3).fail())

  action rsHandledInFullRecord: bool =
    initProfile("readFull").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(takeBackup)
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 4))
      .then(mboxRestore).then(rsConfirmRecovery)
  run rsGiveAgainNoRoomCaseTest =
    rsHandledInFullRecord
      .expect(rsGiveAgainAnswer("s1", 9) == "unavailable" and rs.records.get("s1").place.seq == 1
        and allowed("giveAgain"))
  run rsGiveAgainNoRoomWritesNothingCaseTest = rsHandledInFullRecord.then(rsGiveAgain("s1", 9).fail())

  run rsGiveAgainNothingWithoutRoomCaseTest =
    rsFullApart.then(mboxRestore).then(rsConfirmRecovery).expect(rsGiveAgainAnswer("s1", 9) == "nothing")

  action rsHandledThenReplaced: bool =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsAdoptS1)
  run rsGiveAgainOfReplacedCaseTest =
    rsHandledThenReplaced
      .expect(rsGiveAgainAnswer("s1", 3) == "replaced" and rs.records.get("s1").place.seq == 2
        and allowed("giveAgain"))
  run rsGiveAgainOfReplacedWritesNothingCaseTest = rsHandledThenReplaced.then(rsGiveAgain("s1", 3).fail())


  action rsGivenAgainWithGap: bool =
    initProfile("readMail").then(publish("B")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(wk("r1"))
      .then(rsMail("r1", "s2a", 1)).then(rsReceipt("r1", "s2a", 2, Map("s2" -> rsPlaceOf(copyAt(1)))))
      .then(takeBackup).then(rsAdoptS1).then(rsRestoreMailbox).then(rsGiveAgain("s2", 3))

  run rsGivenAgainPassesWaitingGapCaseTest =
    rsGivenAgainWithGap.then(rsMail("r2", "s2a", 4))
      .expect(RSPageCut and RSGivenAgainGoesOut and RSPredecessorBeforeOwn and rs.records.get("s2").gaps.size() == 1
        and rs.last.answer.gaps == rs.records.get("s1").gaps
        and not(rs.last.answer.through.keys().contains("s2")) and rs.last.answer.retryAfterMs > 0
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].session == "s2")
  run rsGivenAgainAfterMinuteCaseTest =
    rsGivenAgainWithGap.then(tick(MIN)).then(rsMail("r2", "s2a", 4))
      .expect(RSPageCut and rs.records.get("s2").gaps.subseteq(rs.last.answer.gaps)
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].session == "s2")

  run rsGivenAgainPassesCutGapCaseTest =
    initProfile("readFull").then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(wk("r1")).then(rsMail("r1", "s2a", 1)).then(rsReceipt("r1", "s2a", 2, Map("s2" -> rsPlaceOf(copyAt(2)))))
      .then(rsGiveAgain("s2", 3))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 4))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 5))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 6))
      .expect(RSGapLimit and RSPageCut and RSPageEnds and RSGivenAgainGoesOut and rs.last.answer.gaps.size() == 2
        and rsGapsLeft(rs.last.answer, "s2").size() == 1
        and rs.last.answer.copies.length() == 1 and rs.last.answer.copies[0].session == "s1"
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].seq == 2)

  run rsFullPageGivesNothingAgainCaseTest =
    initProfile("readFull").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(rsGiveAgain("s1", 3)).then(takeBackup)
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 4))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 5))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 6))
      .expect(RSGapLimit and rs.last.answer.gapsFull and rs.last.answer.through == Map()
        and rs.last.answer.gaps.size() == 2 and rs.records.get("s1").givenAgain.givenAt > 0
        and rs.last.answer.givenAgain == [])

  run rsGivenAgainLowestFirstCaseTest =
    initProfile("readFull").then(publish("B"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))
      .then(wk("r1")).then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsMail("r1", "s2a", 3)).then(rsReceipt("r1", "s2a", 4, Map("s2" -> rsPlaceOf(copyAt(1)))))
      .then(rsGiveAgain("s1", 5)).then(rsGiveAgain("s2", 6)).then(rsAdoptS1).then(rsMail("r1", "s2a", 7))
      .expect(RSGivenAgainGoesOut and rs.records.get("s1").givenAgain.givenAt > 0
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].seq == 1)

  run rsGivenAgainLimitCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsGiveAgain("s1", 3)).then(rsMail("r2", "s1a", 4))
      .expect(RSGivenAgainGoesOut and rs.records.get("s1").givenAgain.to == 2
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].seq == 1)

  action rsGivenAgainBesideTwo: bool =
    initProfile("readMail").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(rsGiveAgain("s1", 3)).then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1"))
      .then(wk("r1")).then(rsMail("r1", "s1a", 4))
  run rsGivenAgainNoRoomCaseTest =
    rsGivenAgainBesideTwo
      .expect(RSGivenAgainGoesOut and rs.last.answer.copies.length() == 2 and rs.last.answer.givenAgain == [])
  run rsGivenAgainThenRoomCaseTest =
    rsGivenAgainBesideTwo.then(rsReceipt("r1", "s1a", 5, Map("s1" -> rsPlaceOf(copyAt(3)))))
      .then(rsMail("r1", "s1a", 6))
      .expect(RSGivenAgainGoesOut and rs.last.answer.copies == [] and rs.last.answer.givenAgain.length() == 1
        and rs.last.answer.givenAgain[0].seq == 1)

  run rsGivenAgainStopsAtUnjudgedCaseTest =
    initProfile("readMail").then(publish("A")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsGiveAgain("s1", 3)).then(rsCrash("r1")).then(rsRestart("r1", true)).then(rsMail("r1", "s1a", 4))
      .expect(RSGivenAgainGoesOut and rs.last.answer.status == "page"
        and rs.records.get("s1").givenAgain.givenAt > 0 and rs.last.answer.givenAgain == [])

  run rsGivenAgainPassesLostCopyCaseTest =
    rsTwoCopiesIn("readFull").then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2))))).then(rsGiveAgain("s1", 3)).then(loseCopy(1))
      .then(rsMail("r1", "s1a", 4))
      .expect(RSGivenAgainGoesOut and rs.last.answer.givenAgain.length() == 1
        and rs.last.answer.givenAgain[0].seq == 2)


  action rsStartAfterBucketLoss: bool =
    initProfile("readBucket").then(publish("A")).then(follow("s1", Set("A"))).then(tick(MAXAGE)).then(ageLog)
      .then(bucketLoss).then(reconnect("r1")).then(readIds("r1")).then(readList("r1", false)).then(takeover("r1"))



  run rsListMissingAfterBucketLossCaseTest =
    rsStartAfterBucketLoss.then(rsCopy("s1")).then(rsPass("s2")).then(rsCopy("s2"))
      .expect(GapEntryCaused and bkt.bid == 2 and bkt.began == (1, 1)
        and copiesOf("s1").map(c => (c.reason, c.gapTo)) == Set(("list_missing", 3))
        and copiesOf("s2").map(c => (c.seq, c.gapTo)) == Set((3, 0)))

  run rsNoTimeOfEndedEntryCaseTest = rsStartAfterBucketLoss.expect(bkt.pseq == 1 and bkt.logAt == -1)
  run rsTimeOfEndedEntryFaultControl = rsStartAfterBucketLoss.expect(bkt.logAt >= 0)

  run rsEntryAfterBucketLossFaultControl =
    rsStartAfterBucketLoss.then(rsCopy("s2")).expect(not(GapEntryCaused))

  run rsSkippedMessageStaysToldCaseTest =
    initProfile("readBucket").then(publish("B")).then(follow("s1", Set("A"))).then(tick(MAXAGE)).then(ageLog)
      .then(bucketLoss).then(reconnect("r1")).then(readIds("r1")).then(readList("r1", false)).then(takeover("r1"))
      .then(rsCopy("s1")).then(rsPass("s1"))
      .then(rsPass("s2")).then(rsCopy("s2")).then(rsPass("s2")).then(wk("r1")).then(rsConnectAt("r1", true, 0))
      .then(rsHeartbeat("r1", rs.replicas.get("r1").connection, "s1", true, true))
      .then(all { rs.beats.size() == 1, nondet x = rs.beats.oneOf() rsBeatAnswer(x) })
      .expect(AtLeastOnce and GapEntryCaused and bkt.pseq == 4 and not(ghost.unanswered.contains("s1")))

  run rsListMissingAtLookCaseTest =
    initProfile("readBucket").then(publish("B")).then(follow("s1", Set("A"))).then(tick(MAXAGE)).then(ageLog)
      .then(reconnect("r1")).then(readIds("r1")).then(rsCopy("s1"))
      .expect(GapEntryCaused and copiesOf("s1").map(c => (c.reason, c.gapTo)) == Set(("list_missing", 3)))

  run rsCutStretchEndsCaseTest =
    rsCopyAfterBackup.then(wk("r1")).then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1))))).then(rsGiveAgain("s1", 3))
      .then(rsRestoreMailbox).then(rsMail("r1", "s1a", 4))
      .expect(rs.records.get("s1").mailboxId == mbox.id and rs.records.get("s1").givenAgain == RSGIVEN)

  run rsEmptyGivenAgainEndsNothingCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsGiveAgain("s1", 3)).then(rsMail("r2", "s1a", 4))
      .then(rsReceiptRequest("r2", "s1a", 5, mbox.id, Map(), RSHANDLED, Set(), Set()))
      .then(rsAnswer("r2", "s1a", "receipt"))
      .expect(rs.last.answer.status == "success" and rs.records.get("s1").givenAgain.givenAt > 0
        and rs.records.get("s1").givenAgain.next == 1)

  run rsUnsettledListReadFaultControl =
    initProfile("repairLists").then(logRestore(2))
      .then(rsListRead("r1", "s1a", Set("A")))
      .expect(not(rs.logRecovery.ready))
  run rsUnsettledListStoreFaultControl =
    initProfile("repairLists").then(rsListRead("r1", "s1a", Set("A"))).then(logRestore(2))
      .then(rsListStore("r1", "s1a"))
      .expect(not(rs.logRecovery.ready))
  run rsUnsettledHandoverFaultControl =
    initProfile("readLog").then(logRestore(2)).then(rsAdoptS1)
      .expect(not(rs.logRecovery.ready) and rsLastEntry("s1").topic == "s2")
  run rsUnsettledFollowFaultControl =
    rsLogUnconfirmed.then(follow("s1", Set("A")))
      .expect(not(rs.logRecovery.ready) and rsLastEntry("s1").topics == Set("A"))

  run rsUnsettledGiveAgainFaultControl =
    rsHandledThenRestored.then(rsGiveAgain("s1", 3))
      .expect(not(rs.mailboxRecovery.ready) and rs.records.get("s1").givenAgain.mailboxId == mbox.id
        and rs.records.get("s1").givenAgain.to > rs.mailboxRecovery.through)




  action rsListStep(r: str, k: str): bool =
    val stage = rs.lists.get((r, k)).stage
    if (stage == "look") rsListLook(r, k)
    else if (stage == "note") rsListNote(r, k)
    else if (stage == "presence") rsListPresence(r, k, true)
    else if (stage == "put") rsListPut(r, k)
    else if (stage == "send") rsListSend(r, k)
    else if (stage == "sent") all {
      rs.sends.filter(x => x.key == k and x.replica == r) != Set(),
      nondet x = rs.sends.filter(x => x.key == k and x.replica == r).oneOf()
      if (x.stage == "out") rsListLand(x) else rsListHear(x),
    }
    else unchangedAll
  action rsListFour(r: str, k: str): bool =
    rsListStep(r, k).then(rsListStep(r, k)).then(rsListStep(r, k)).then(rsListStep(r, k))
  action rsListEight(r: str, k: str): bool = rsListFour(r, k).then(rsListFour(r, k))
  action rsListWork(r: str, k: str): bool =
    rsListEight(r, k).then(rsListEight(r, k)).then(rsListEight(r, k)).then(rsListFour(r, k))
  action rsListBegins(r: str, p: str, id: int, ask: RSListAsk): bool =
    rsListAsk(p, id, ask).then(rsTake(r, p, "list")).then(rsListLook(r, p))
  action rsListMade(r: str, p: str, id: int, ask: RSListAsk): bool =
    rsListBegins(r, p, id, ask).then(rsListWork(r, p)).then(rsListMake(r, p))
  action rsListCall(r: str, p: str, id: int, ask: RSListAsk): bool = rsListMade(r, p, id, ask).then(rsReply(p, "list"))
  def rsHostOf(p: str): RSHost = rs.programs.get(p).host
  def rsLeavesOut(p: str, topic: str): RSListAsk = { ...NOASK, base: rsHostOf(p).base, remove: Set(topic) }
  def rsSignsOn(p: str): RSListAsk = { ...NOASK, start: true, base: rsHostOf(p).base }
  def rsSendsWhole(p: str): RSListAsk =
    { ...NOASK, start: true, whole: true, base: rsHostOf(p).base, add: rsWholeTopics(rsHostOf(p)),
      lastWrite: rs.programs.get(p).lastWrite }
  def rsEndsItself(p: str): RSListAsk = { ...NOASK, ends: true, base: rsHostOf(p).base }

  action rsListAtThree(profile: str): bool =
    initProfile(profile)
      .then(rsListCall("r1", "s1a", 1, { ...NOASK, base: { logId: 1, seq: 1, write: 1 }, remove: Set("B") }))
  run rsListStoredCaseTest =
    rsListAtThree("listChange").expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 3
      and rsLastEntry("s1").topics == Set("A") and rsHostOf("s1a").base.seq == 3
      and rs.copies.get("s1").writing.why == "" and rs.last.answer.gaps == Set())
  run rsListWhileWritingCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B"))).then(rsListStep("r1", "s1a"))
      .then(rsListCall("r2", "s1b", 2, rsLeavesOut("s1b", "A")))
      .expect(rsListChecks and rs.last.answer.status == "unavailable" and log.last == 2)

  run rsListTakenUpCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B"))).then(rsListFour("r1", "s1a"))
      .then(rsCrash("r1")).then(tick(RSTAKEUP)).then(rsListCall("r2", "s1b", 2, rsLeavesOut("s1b", "A")))
      .expect(rsListChecks and rs.last.answer.status == "changed" and rs.last.answer.list.entry.topics == Set("A")
        and log.last == 3 and rs.copies.get("s1").newest.seq == 3)

  run rsListUnheardCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B"))).then(rsListFour("r1", "s1a"))
      .then(all { rs.sends.size() == 1, nondet x = rs.sends.oneOf() rsListUnheard(x) })
      .then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
      .expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 3)
  run rsListCopyConditionCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B")))
      .then(rsListBegins("r2", "s1b", 2, rsLeavesOut("s1b", "A")))
      .then(rsListStep("r1", "s1a")).then(rsListStep("r2", "s1b"))
      .expect(rs.copies.get("s1").writing.entry.topics == Set("A") and rs.lists.get(("r2", "s1b")).owns == 0)

  run rsMailWaitsForListCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B"))).then(rsListStep("r1", "s1a"))
      .then(rsMail("r2", "s1b", 2)).expect(rs.last.answer.status == "unavailable")
  run rsReceiptPassesListCaseTest =
    initProfile("listChange").then(rsMail("r2", "s1b", 1))
      .then(rsListBegins("r1", "s1a", 2, rsLeavesOut("s1a", "B"))).then(rsListStep("r1", "s1a"))
      .then(rsReceipt("r2", "s1b", 3, Map())).expect(rs.last.answer.status == "success")

  action rsSignsOnAfterRenewal: bool =
    rsListAtThree("listChange").then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1"))
      .then(rsListGiveUp("r1", "s1")).then(rsListCall("r1", "s1b", 2, rsSignsOn("s1a")))
  run rsListRenewedCaseTest =
    rsSignsOnAfterRenewal.expect(rsListChecks and rs.last.answer.status == "stored"
      and log.last == 5 and rs.last.answer.gaps == Set())


  action rsRestsOnRenewed: bool =
    rsListAtThree("listChange").then(rsRenewed)
      .then(rsListCall("r1", "s1a", 2, { ...NOASK, base: rsHostOf("s1a").base, add: Set("B") }))
  run rsRestsOnFirstWritingCaseTest =
    rsRestsOnRenewed.expect(rsListChecks and RSListRestsOnNewest and rs.last.answer.status == "stored" and log.last == 5
      and ent(4).fw == 3 and ent(4).ro == 1 and ent(5).ro == 3 and ent(5).before == 4)
  run rsRestsOnNewestFaultControl = rsRestsOnRenewed.expect(ent(5).ro == 4)

  action rsListEndLost: bool = rsListAtThree("listLoss").then(logCut(2))
  run rsListWaitsForLogCaseTest =
    rsListEndLost.then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
      .expect(rsListChecks and rs.last.answer.status == "unavailable" and log.last == 2)

  action rsListCutInRenewal: bool =
    rsListAtThree("listLoss").then(rsListOpen("r1", "s1", true))
      .then(rsListStep("r1", "s1")).then(rsListStep("r1", "s1")).then(logCut(2)).then(rsListWork("r1", "s1"))
  run rsListBackAboveCopyCaseTest =
    rsListCutInRenewal.expect(log.last == 2 and rs.copies.get("s1").newest.seq == 3)


  action rsListBack: bool =
    rsListEndLost.then(publish("A")).then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
  run rsListGoesBackCaseTest =
    rsListBack.expect(rsListChecks and RSGapHasCause and RSGapStart and rs.last.answer.status == "unavailable"
      and rs.copies.get("s1").newest.seq == 4 and rsLastEntry("s1").topics == Set("A")
      and rs.records.get("s1").gaps.size() == 1)


  action rsRenewalLost: bool =
    rsListAtThree("listLoss").then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1"))
      .then(rsListGiveUp("r1", "s1")).then(logCut(3)).then(publish("A"))
      .then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
  run rsRenewedListBackCaseTest =
    rsRenewalLost.then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a")))
      .expect(rsListChecks and ent(5).fw == 5 and ent(5).firstWrite == ent(3).write
        and rs.last.answer.status == "changed" and rsHostOf("s1a").base.seq == 5
        and rsHostOf("s1a").base.write == ent(3).write)



  action rsPageBeforeListAnswer: bool =
    rsListBack.then(rsListBegins("r1", "s1a", 3, rsSignsOn("s1a"))).then(rsListStep("r1", "s1a"))
      .then(rsMail("r2", "s1a", 4)).then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
      .then(rsReply("s1a", "list"))
  run rsHostPageThenListCaseTest =
    rsPageBeforeListAnswer.expect(rsListChecks and RSHostNotices and RSPageGapOnce
      and rs.last.answer.status == "changed" and rs.last.answer.gaps.size() == 1 and rsSaid("s1a") == Set(2))


  run rsHostPageThenNewGapCaseTest =
    rsListBack.then(rsMail("r1", "s1a", 3)).then(rsListCall("r1", "s1a", 4, rsSignsOn("s1a")))
      .expect(rsListChecks and RSHostNotices and RSGapHasCause and rs.last.answer.status == "changed"
        and rs.last.answer.gaps.size() == 1 and rsSaid("s1a") == Set(1) and rsg.heard.length() == 2)

  action rsListThenPage: bool =
    rsListBack.then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a"))).then(rsMail("r1", "s1a", 4))
  run rsHostListThenPageCaseTest =
    rsListThenPage.expect(rsListChecks and RSHostNotices and RSPageGapOnce and rsHostOf("s1a").base.seq == 4
        and rs.last.answer.gaps == rs.records.get("s1").gaps and rsSaid("s1a") == Set(1))

  run rsHostAnswerLostThenAgainCaseTest =
    rsListBack.then(rsListMade("r1", "s1a", 3, rsSignsOn("s1a"))).then(rsGiveUp("s1a", "list"))
      .then(rsMail("r1", "s1a", 4)).then(rsListCall("r1", "s1a", 5, rsSignsOn("s1a")))
      .expect(rsListChecks and RSHostNotices and RSGapHasCause and RSLossKept and rsHostOf("s1a").base.seq == 4
        and rs.last.answer.gaps.size() == 1 and rsg.heard.length() == 2)

  action rsListLostInBoth: bool = rsListAtThree("listLoss").then(rsRecordCut(0)).then(logCut(2)).then(publish("A"))
  action rsWholeWanted: bool = rsListLostInBoth.then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
  run rsWholeWantedCaseTest =
    rsWholeWanted.expect(rsListChecks and rs.last.answer.status == "no_list" and rs.copies.get("s1").whole.on
      and rs.copies.get("s1").whole.above == 3 and rs.records.get("s1").gaps.size() == 1 and log.last == 3)
  run rsWholeStoredCaseTest =
    rsWholeWanted.then(rsListCall("r1", "s1a", 3, rsSendsWhole("s1a")))
      .expect(rsListChecks and RSGapHasCause and rs.last.answer.status == "stored"
        and rsLastEntry("s1").topics == Set("A") and rs.last.answer.gaps.size() == 1
        and not(rs.copies.get("s1").whole.on))

  action rsWholeAcrossLogs: bool =
    rsListAtThree("listRestore").then(rsRecordCut(0)).then(logCut(2)).then(publish("A"))
      .then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
      .then(logRestore(2)).then(rsConfirmRecovery).then(r1Again).then(wk("r1"))
      .then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a")))
  run rsWholeAcrossLogsCaseTest =
    rsWholeAcrossLogs.expect(RSWholeGapBeforeClear and rs.last.answer.status == "no_list"
      and rs.copies.get("s1").whole.on and rs.copies.get("s1").whole.every and rs.copies.get("s1").whole.above == 0)

  action rsHigherNumber: bool =
    rsListAtThree("listLoss").then(rsRecordCut(0)).then(logCut(2))
      .then(rsListCall("r1", "s1b", 2, rsLeavesOut("s1b", "A")))
      .then(rsListCall("r1", "s1b", 3, { ...NOASK, base: rsHostOf("s1b").base, add: Set("A") }))
      .then(rsListCall("r1", "s1a", 4, rsSignsOn("s1a")))
  run rsListHigherNumberCaseTest =
    rsHigherNumber.expect(rsListChecks and rs.last.answer.status == "changed" and rs.last.answer.gaps.size() == 1
      and rs.copies.get("s1").newest.seq == 4)

  action rsEndedAfterLoss: bool =
    rsListAtThree("listLoss").then(rsRecordCut(0)).then(logCut(2))
      .then(rsListCall("r1", "s1b", 2, { ...NOASK, ends: true, base: rsHostOf("s1b").base }))
      .then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a")))
  run rsEndedAfterLossCaseTest =
    rsEndedAfterLoss.expect(rs.last.answer.status == "no_list" and rs.records.get("s1").gaps.size() == 1)


  action rsLandsSentAt(at: int): bool = all {
    rs.sends.exists(x => x.sentAt == at and x.stage == "out"),
    nondet x = rs.sends.filter(y => y.sentAt == at and y.stage == "out").oneOf() rsListLand(x),
  }
  action rsHearsSentAt(at: int): bool = all {
    rs.sends.exists(x => x.sentAt == at and x.stage == "stored"),
    nondet x = rs.sends.filter(y => y.sentAt == at and y.stage == "stored").oneOf() rsListHear(x),
  }
  action rsOldSendLands: bool =
    initProfile("listLoss").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B")))
      .then(rsListStep("r1", "s1a")).then(rsListStep("r1", "s1a")).then(rsListStep("r1", "s1a"))
      .then(all { rs.sends.size() == 1, nondet x = rs.sends.oneOf() rsListUnheard(x) }).then(tick(1))
      .then(rsListStep("r1", "s1a")).then(rsListStep("r1", "s1a")).then(rsLandsSentAt(1)).then(rsHearsSentAt(1))
      .then(rsListStep("r1", "s1a")).then(rsListStep("r1", "s1a")).then(rsListMake("r1", "s1a"))
      .then(rsReply("s1a", "list"))
      .then(rsListCall("r2", "s1a", 2, { ...NOASK, base: rsHostOf("s1a").base, add: Set("B") }))
      .then(logCut(2)).then(publish("A")).then(publish("A")).then(rsLandsSentAt(0))
      .then(rsListCall("r2", "s1a", 3, rsSignsOn("s1a")))
  run rsOldSendDisplacesNothingCaseTest =
    rsOldSendLands.expect(RSListKeepsAnswered and ent(5).topics == Set("A")
      and rsLastEntry("s1").topics == Set("A", "B"))

  run rsRenewalKeepsWholeCaseTest =
    rsWholeWanted.then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1"))
      .expect(rsListChecks and rs.copies.get("s1").whole.on and log.last == 4)

  action rsSameNumber: bool =
    rsListAtThree("listLoss").then(rsRecordCut(0)).then(logCut(2))
      .then(rsListCall("r1", "s1b", 2, rsLeavesOut("s1b", "A"))).then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a")))
  run rsListSameNumberCaseTest =
    rsSameNumber.expect(rsListChecks and rs.last.answer.status == "changed" and rs.last.answer.gaps.size() == 1
        and rs.last.answer.list.entry.topics == Set("B"))


  action rsBaseLostAfterLook: bool =
    rsListAtThree("listLoss").then(rsListBegins("r1", "s1b", 2, rsSignsOn("s1b"))).then(logCut(0))
      .then(rsListMake("r1", "s1b"))
  run rsBaseLostAfterLookCaseTest =
    rsBaseLostAfterLook.expect(rsListChecks and rs.last.answer.status == "changed" and rs.last.answer.gaps == Set())
  run rsBaseLostNextCallCaseTest =
    rsBaseLostAfterLook.then(rsReply("s1b", "list")).then(publish("A")).then(publish("A")).then(publish("A"))
      .then(rsListCall("r1", "s1b", 3, rsSignsOn("s1b")))
      .expect(rsListChecks and RSGapHasCause and RSGapStart and rs.last.answer.status == "unavailable"
        and rs.records.get("s1").gaps.size() == 1 and rsLastEntry("s1").topics == Set("A"))

  action rsMovedBack: bool =
    initProfile("listStay").then(rsReturns("s1", Set("B"))).then(rsListCall("r1", "s1a", 1, rsSignsOn("s1a")))
  run rsListAfterMoveCaseTest =
    rsMovedBack.expect(rs.last.answer.status == "no_list" and rs.last.answer.gaps == Set() and log.last == 2)
  run rsWholeAfterMoveCaseTest =
    rsMovedBack.then(rsListCall("r1", "s1a", 2, rsSendsWhole("s1a")))
      .expect(rsListChecks and rs.last.answer.status == "stored" and rsLastEntry("s1").topics == Set("B")
        and rsLastEntry("s1").stay == 1)


  run rsListAfterBackupWaitsCaseTest =
    rsListAtThree("listRestore").then(rsRecordsRestore(0)).then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
      .expect(rs.last.answer.status == "unavailable" and rs.copies.get("s1").recordsId == 1 and log.last == 3)

  run rsBaseByNewestWritingFaultControl =
    rsSignsOnAfterRenewal.expect(rs.last.answer.status == "changed" and log.last == 4)
  run rsListGapByIdFaultControl = rsPageBeforeListAnswer.expect(not(RSHostNotices))
  run rsListGapNotSavedFaultControl = rsListThenPage.expect(not(RSHostNotices))
  run rsListNumberOnlyFaultControl = rsSameNumber.expect(not(RSListGapWithBase))
  run rsBaseJudgedAtAnswerFaultControl = rsBaseLostAfterLook.expect(not(RSListGapWithBase))
  run rsHigherListUncheckedFaultControl = rsHigherNumber.expect(not(RSListGapWithBase))
  run rsReadAfterNoListFaultControl =
    rsEndedAfterLoss.expect(rs.last.answer.status == "no_list" and rs.records.get("s1").gaps == Set())
  run rsEveryLostFaultControl = rsWholeAcrossLogs.expect(rs.copies.get("s1").whole.above == 3)
  run rsNewerByPlaceFaultControl = rsOldSendLands.expect(not(RSListKeepsAnswered))
  run rsListBackTooEarlyFaultControl = rsListCutInRenewal.expect(log.last == 3)
  run rsWholeFromSavedFaultControl =
    rsMovedBack.then(rsListCall("r1", "s1a", 2, rsSendsWhole("s1a")))
      .expect(rsLastEntry("s1").topics == Set("A", "B"))
  run rsMailWhileWritingFaultControl =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B"))).then(rsListStep("r1", "s1a"))
      .then(rsMail("r2", "s1b", 2)).expect(rs.last.answer.status == "page")
  run rsListWithoutGapFaultControl =
    rsListBack.then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a"))).expect(not(RSListGapWithBase))
  run rsHostSavesAloneFaultControl =
    rsListBack.then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a"))).expect(not(RSHostSavesListAndGap))
  run rsWholeClearedFaultControl =
    rsWholeWanted.then(rsListCall("r1", "s1a", 3, rsSendsWhole("s1a"))).expect(not(RSWholeGapBeforeClear))
  run rsRenewalClearsFaultControl =
    rsWholeWanted.then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1")).expect(not(RSWholeGapBeforeClear))




  action rsEndedThenStarts: bool =
    initProfile("listLate").then(rsListCall("r1", "s1a", 1, rsEndsItself("s1a")))
      .then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))


  action rsWholeOverEnd: bool = rsEndedThenStarts.then(rsListCall("r1", "s1a", 3, rsSendsWhole("s1a")))
  run rsWholeRestsOnNoneCaseTest =
    rsWholeOverEnd.expect(rsListChecks and RSListRestsOnNewest and rs.last.answer.status == "stored" and log.last == 4
      and rsOwnEnd(ent(3)) and ent(3).ro == ent(1).ro and restsOnOther(ent(3)) and ent(4).before == 3
      and not(restsOnOther(ent(4))))
  run rsWholeRestsOnEndFaultControl = rsWholeOverEnd.expect(ent(4).ro == 3)

  action rsWholeHangs: bool =
    rsEndedThenStarts.then(rsListAsk("s1a", 3, rsSendsWhole("s1a"))).then(rsTake("r2", "s1a", "list"))
      .then(rsGiveUp("s1a", "list"))

  action rsEndedAgain: bool =
    rsWholeHangs.then(rsListCall("r1", "s1a", 4, rsSendsWhole("s1a")))
      .then(rsListCall("r1", "s1a", 5, rsEndsItself("s1a")))
  action rsHangEnds: bool =
    rsListLook("r2", "s1a").then(rsListWork("r2", "s1a")).then(rsListMake("r2", "s1a"))
  action rsLateAfterEnd: bool = rsEndedAgain.then(rsHangEnds)
  run rsLateWholeAfterEndCaseTest =
    rsLateAfterEnd.expect(rsListChecks and rs.last.answer.status == "no_list" and log.last == 5
      and rs.last.answer.lastWrite == rsLastEntry("s1").firstWrite and rsLastEntry("s1").ended
      and rs.copies.get("s1").writing.why == "")

  run rsLateWholeThenBackCaseTest =
    rsLateAfterEnd.then(rsReconnect("s1a")).then(rsListCall("r1", "s1a", 6, rsSignsOn("s1a")))
      .then(rsListCall("r1", "s1a", 7, rsSendsWhole("s1a")))
      .expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 6
        and rsLastEntry("s1").topics == Set("A", "B"))

  action rsLateOverHandover: bool = rsEndedAgain.then(rsAdoptS1).then(rsHangEnds)
  run rsLateWholeOverHandoverCaseTest =
    rsLateOverHandover.expect(rsListChecks and rs.last.answer.status == "no_list" and log.last == 6
      and rs.last.answer.lastWrite == rsLastEntry("s1").firstWrite and rsLastEntry("s1").topic == "s2")

  action rsHandoverOfNamedEnd: bool = rsWholeHangs.then(rsAdoptS1).then(rsHangEnds)
  run rsWholeBeforeHandoverCaseTest =
    rsHandoverOfNamedEnd.expect(rsListChecks and rs.last.answer.status == "no_list" and log.last == 4
      and rs.last.answer.lastWrite == rsLastEntry("s1").firstWrite and rsLastEntry("s1").topic == "s2")

  action rsOtherListFirst: bool =
    rsEndedThenStarts.then(rsListCall("r1", "s1b", 3, rsSignsOn("s1b")))
      .then(rsListCall("r1", "s1b", 4, rsSendsWhole("s1b")))
  run rsWholeAfterOtherListCaseTest =
    rsOtherListFirst.then(rsListCall("r1", "s1a", 5, rsSendsWhole("s1a")))
      .expect(rsListChecks and rs.last.answer.status == "changed" and log.last == 4
        and rsHostOf("s1a").base.seq == 4)

  action rsNoListTwice: bool =
    rsOtherListFirst.then(rsListCall("r1", "s1b", 5, rsEndsItself("s1b")))
      .then(rsListCall("r1", "s1a", 6, rsSendsWhole("s1a"))).then(rsListCall("r1", "s1a", 7, rsSendsWhole("s1a")))
  run rsWholeHearsNewLastCaseTest =
    rsNoListTwice.expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 6)

  action rsRenewedThenWhole: bool =
    rsWholeWanted.then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1")).then(rsListGiveUp("r1", "s1"))
      .then(rsListCall("r1", "s1a", 3, rsSendsWhole("s1a")))
  run rsWholeAfterRenewalCaseTest =
    rsRenewedThenWhole.expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 5)

  action rsNoEntryStands: bool =
    rsListAtThree("listRestore").then(logRestore(0)).then(rsConfirmRecovery).then(r1Again).then(wk("r1"))
      .then(rsRecordsRestore(0)).then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
      .then(rsListCall("r1", "s1a", 3, rsSendsWhole("s1a")))
  run rsWholeWithNullCaseTest =
    rsNoEntryStands.expect(RSWholeUndoesNothing and RSLastWriteWhileOwed and rs.last.request.ask.lastWrite == 0
      and rs.last.answer.status == "stored" and log.last == 1)
  action rsWholeWithoutField: bool =
    rsEndedThenStarts.then(rsListCall("r1", "s1a", 3, { ...rsSendsWhole("s1a"), lastWrite: -1 }))
  run rsWholeWithoutFieldCaseTest =
    rsWholeWithoutField.expect(rsListChecks and rs.last.answer.status == "bad_request" and log.last == 3
      and rs.programs.get("s1a").waits.get("list") == 0)
  action rsStartsAnew: bool = rsEndedThenStarts.then(rsProgramStops("s1a")).then(rsReconnect("s1a"))
  run rsLastWriteNotSavedCaseTest =
    rsStartsAnew.expect(rsListChecks and rs.programs.get("s1a").lastWrite == -1)

  run rsLateWholeTakenFaultControl =
    rsLateAfterEnd.expect(not(RSWholeUndoesNothing) and log.last == 6 and not(rsLastEntry("s1").ended))
  run rsLateWholeTakesMailboxFaultControl =
    rsLateOverHandover.expect(not(RSWholeUndoesNothing) and rsLastEntry("s1").topic == "")
  run rsHandoverNamesItsListFaultControl =
    rsHandoverOfNamedEnd.expect(not(RSWholeUndoesNothing) and rsLastEntry("s1").topic == "")
  run rsFirstLastWriteKeptFaultControl = rsNoListTwice.expect(rs.last.answer.status == "no_list" and log.last == 5)
  run rsLastWriteByWritingFaultControl =
    rsRenewedThenWhole.expect(rs.last.answer.status == "no_list" and log.last == 4)
  run rsNullLeftOutFaultControl = rsNoEntryStands.expect(rs.last.answer.status == "bad_request" and log.last == 0)
  run rsWholeWithoutFieldFaultControl = rsWholeWithoutField.expect(rs.last.answer.status == "stored")
  run rsLastWriteSavedFaultControl = rsStartsAnew.expect(not(RSLastWriteWhileOwed))



  run rsSignInPresenceFirstCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsSignsOn("s1a"))).then(rsListStep("r1", "s1a"))
      .expect(rs.presence.get("s1") == 1 and rs.copies.get("s1").writing.why == "" and log.last == 2)
  action rsSignInTaken: bool = initProfile("listChange").then(rsListCall("r1", "s1a", 1, rsSignsOn("s1a")))
  run rsSignInStoredCaseTest =
    rsSignInTaken.expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 3
      and rs.presence.get("s1") == 1)

  action rsSignInOverChange: bool =
    initProfile("listChange").then(rsListCall("r1", "s1b", 1, rsLeavesOut("s1b", "B")))
      .then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
  run rsSignInChangedNoPresenceCaseTest =
    rsSignInOverChange.expect(rsListChecks and rs.last.answer.status == "changed" and log.last == 3
      and rs.presence.get("s1") == 0)

  action rsSignInAfterEnd: bool =
    initProfile("listChange").then(rsListAsk("s1a", 1, rsSignsOn("s1a"))).then(rsTake("r2", "s1a", "list"))
      .then(rsGiveUp("s1a", "list")).then(rsListCall("r1", "s1a", 2, rsEndsItself("s1a"))).then(rsHangEnds)
  run rsLateSignInAfterEndCaseTest =
    rsSignInAfterEnd.expect(rsListChecks and rs.last.answer.status == "no_list" and log.last == 3
      and rsLastEntry("s1").ended and rs.presence.get("s1") == 0)

  action rsListBetweenWrites: bool =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsSignsOn("s1a"))).then(rsListStep("r1", "s1a"))
      .then(rsListCall("r2", "s1b", 2, rsLeavesOut("s1b", "B")))
      .then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
  run rsListBetweenPresenceCaseTest =
    rsListBetweenWrites.expect(rsListChecks and rs.last.answer.status == "changed"
      and rs.last.answer.list.entry.topics == Set("A") and log.last == 3 and rs.presence.get("s1") == 1)

  action rsPresenceWritten(profile: str): bool =
    initProfile(profile).then(rsListBegins("r1", "s1a", 1, rsSignsOn("s1a"))).then(rsListStep("r1", "s1a"))
  run rsEndBesidePresenceCaseTest =
    rsPresenceWritten("listChange").then(rsListCall("r2", "s1b", 2, rsEndsItself("s1b")))
      .then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
      .expect(rsListChecks and rs.last.answer.status == "no_list" and log.last == 3 and rsLastEntry("s1").ended
        and rs.presence.get("s1") == 1)

  run rsNewLogBesidePresenceCaseTest =
    rsPresenceWritten("listRestore").then(logRestore(2)).then(rsConfirmRecovery).then(r1Again).then(wk("r1"))
      .then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
      .expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 3 and rsLastEntry("s1").write
        == ent(3).write and rs.copies.get("s1").logId == 2 and rs.presence.get("s1") == 1)

  run rsTakenUpBesidePresenceCaseTest =
    rsPresenceWritten("listChange").then(rsListStep("r1", "s1a")).then(rsCrash("r1")).then(tick(RSTAKEUP))
      .then(rsListCall("r2", "s1b", 2, rsLeavesOut("s1b", "B")))
      .expect(rsListChecks and rs.last.answer.status == "changed" and log.last == 3
        and rsLastEntry("s1").topics == Set("A", "B") and rs.presence.get("s1") == 1)

  run rsStopAfterPresenceCaseTest =
    rsPresenceWritten("listChange").then(rsCrash("r1")).then(rsGiveUp("s1a", "list"))
      .then(rsListCall("r2", "s1a", 2, rsSignsOn("s1a")))
      .expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 3 and rs.presence.get("s1") == 2)
  action rsPresenceUnheard: bool =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsSignsOn("s1a")))
      .then(rsListPresence("r1", "s1a", false)).then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
  run rsPresenceNotConfirmedCaseTest =
    rsPresenceUnheard.expect(rsListChecks and rs.last.answer.status == "unavailable"
      and rs.last.answer.retryAfterMs > 0 and log.last == 2 and rs.presence.get("s1") == 0
      and rs.copies.get("s1").writing.why == "")

  run rsListBeforePresenceFaultControl = rsSignInTaken.expect(not(RSPresenceBeforeList) and log.last == 3)
  run rsPresenceAtEachStartFaultControl =
    rsSignInAfterEnd.expect(not(RSPresenceOnlyToStore) and rs.last.answer.status == "no_list")
  run rsPresenceWithdrawnFaultControl =
    rsListBetweenWrites.expect(rs.last.answer.status == "changed" and rs.presence.get("s1") == 0)
  run rsUnconfirmedPresenceFaultControl =
    rsPresenceUnheard.expect(not(RSPresenceBeforeList) and rs.last.answer.status == "stored")



  action rsEndDueForRenewal: bool =
    initProfile("listChange").then(rsListCall("r1", "s1a", 1, rsEndsItself("s1a")))
      .then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1"))
  run rsEndNotRenewedCaseTest =
    rsEndDueForRenewal.expect(rsListChecks and log.last == 3 and rsOwnEnd(ent(3)))

  action rsEndGoesBack: bool =
    initProfile("listLoss").then(rsListCall("r1", "s1a", 1, rsEndsItself("s1a"))).then(logCut(2)).then(publish("A"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2"))
      .then(rsCopy("s2")).then(wk("r1")).then(rsListOpen("r1", "s1", false)).then(rsListWork("r1", "s1"))
  run rsEndGoesBackCaseTest =
    rsEndGoesBack.expect(rsListChecks and log.last == 4 and rsOwnEnd(ent(4)) and ent(4).fw == 4)
  run rsListKeepsFirstFaultControl = rsEndGoesBack.expect(not(RSEndIsFirstWriting) and ent(4).fw == 3)
  run rsOwnEndRenewedFaultControl = rsEndDueForRenewal.expect(not(RSEndIsFirstWriting) and log.last == 4)



  action rsLogDrawUnheard: bool = initProfile("readLog").then(logRestore(2)).then(rsDrawLog(false))
  run rsUnheardDrawReadBackCaseTest =
    rsLogDrawUnheard.then(rsDrawReadBack).expect(RSOneDraw and lossesDrawn and rs.logRecovery.draws == 1)
  run rsUnheardDrawNotRepeatedCaseTest = rsLogDrawUnheard.then(rsConfirmLog.fail())

  run rsUnheardDrawTellsCaseTest =
    rsLogDrawUnheard.then(rsMail("r1", "s1a", 1)).expect(RSDrawFirst and not(fanoutMayWrite)
      and rs.last.answer.gaps.exists(g => rsCauses(g) == Set(("log", 2))))
  run rsUnheardDrawLostWithBucketCaseTest =
    initProfile("readDraw").then(logRestore(2)).then(rsDrawLog(false)).then(bucketLoss).then(rsConfirmLog)
      .expect(RSOneDraw and lossesDrawn)
  run rsUnansweredDrawEndsFaultControl = rsLogDrawUnheard.then(rsDrawReadBack.fail())
  run rsSecondDrawFaultControl = rsLogDrawUnheard.then(rsConfirmLog).expect(not(RSOneDraw))




  action rsPlaceUnderWay: bool =
    initProfile("readDraw").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .then(tick(4)).then(logRestore(2))

  run rsOldPlaceBeforeDrawCaseTest =
    rsPlaceUnderWay.then(rsOldPlaceLands).expect(RSDrawFirst and not(lossesDrawn) and bkt.plog == 1 and bkt.pat == 4)
  run rsOldPlaceAfterDrawCaseTest =
    rsPlaceUnderWay.then(rsConfirmRecovery).then(rsOldPlaceLands).then(r1Again).then(wk("r1"))
      .expect(RSDrawFirst and RSRecoveryStart and bkt.plog == log.id)
  run rsOldPlaceRefusedCaseTest =
    rsPlaceUnderWay.then(rsConfirmRecovery).then(bucketLoss).then(rsOldPlaceLands).expect(bkt.plog == 0)


  run rsOldPlaceOverNewCounterexample =
    rsPlaceUnderWay.then(rsConfirmRecovery).then(r1Again).then(wk("r1")).then(rsOldPlaceLands).expect(bkt.plog == 1)
  run rsOldPlaceNoOwnerFaultControl =
    rsPlaceUnderWay.then(rsConfirmRecovery).then(bucketLoss).then(rsOldPlaceLands).expect(bkt.plog == 1)
  run rsOldPlaceNamesNewFaultControl = rsPlaceUnderWay.then(rsOldPlaceLands).expect(not(RSDrawFirst))





  action rsTailLost: bool =
    initProfile("readTail").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .then(tick(10 * HOUR)).then(publish("B")).then(tick(59 * HOUR)).then(publish("B")).then(r1Again)
      .then(rsCopy("s1")).then(rsCopy("s1")).then(rsCopy("s2")).then(rsCopy("s2")).then(wk("r1"))
      .then(tick(HOUR)).then(logCut(2)).then(tick(29 * HOUR)).then(rewrite("s1")).then(rewrite("s2"))
  action rsTailDrawn: bool =
    tick(HOUR).then(ageLog).then(ageLog).then(rsTailNoticed).then(rsConfirmRecovery).then(rsHears("s1"))
  run rsTailOneSliceCaseTest =
    rsTailLost.then(rsTailDrawn).expect(RSRecoveryStart and RSGapStart and rs.logRecovery.at <= 10 * HOUR
      and rsHeardStart("s1").exists(x => x._1 == Set(("log", 2))))

  run rsTailSecondSliceCaseTest =
    rsTailLost.then(rsOtherPasses(4)).then(rsTailDrawn)
      .expect(RSRecoveryStart and RSGapStart and rs.logRecovery.at == 27 * HOUR
        and rsHeardStart("s1").exists(x => x._1 == Set(("log", 2))))




  action rsLaterEntry(word: str): bool = rsFanoutStores("r1", "s1", rsEntryWith("r1", "s1", word, 1))
  action rsEntryRead(word: str): bool = initProfile("readMail").then(rsLaterEntry(word)).then(rsMail("r1", "s1a", 1))
  def rsStarts: Set[(int, bool)] = rs.last.answer.gaps.map(g => (g.since, g.openStart))
  run rsSureReasonCaseTest = rsEntryRead(RSSURE).expect(RSGapStart and rsStarts == Set((0, false)))
  run rsRowLostOpenCaseTest =
    rsEntryRead("row_lost").expect(RSGapStart and rsStarts == Set(((0 - MAXAGE) * 5000, true)))
  run rsUnknownReasonOpenCaseTest = rsEntryRead("a_later_word").expect(RSGapStart and rsStarts == Set((0, true)))
  run rsUnknownReasonNotWrittenCaseTest =
    initProfile("readMail").then(rsFanoutEntry("r1", "s1", "a_later_word", 1).fail())

  action rsNoNumberBehindCopy: bool =
    initProfile("readMail").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))
      .then(rsLaterEntry("row_lost")).then(wk("r1")).then(rsMail("r1", "s1a", 1))
  run rsEntryKeepsLogNumberCaseTest =
    rsNoNumberBehindCopy.expect(RSThroughOwnNumber
      and rs.last.answer.through.get("s1") == { seq: 2, logId: 1, logSeq: 3 })
  run rsEntryTakesLogNumberFaultControl = rsNoNumberBehindCopy.expect(not(RSThroughOwnNumber))


  action rsBeginsBehindEntry: bool =
    rsNoNumberBehindCopy
      .then(rsMailPublish("s1a", 2, mbox.id, Map("s1" -> 2), 2)).then(rsTake("r1", "s1a", "mail"))
      .then(rsAnswer("r1", "s1a", "mail")).then(rsReceipt("r1", "s1a", 3, rs.programs.get("s1a").places))
  run rsBeginsBehindEntryCaseTest =
    rsBeginsBehindEntry.expect(RSThroughOwnNumber and RSPlaceNeverBack
      and rs.records.get("s1").place == { seq: 2, logId: 0, logSeq: 0 })
  run rsNumberBackWithNextCopyCaseTest =
    rsBeginsBehindEntry.then(publish("B")).then(rsCopy("s1")).then(wk("r1")).then(rsMail("r1", "s1a", 4))
      .expect(RSThroughOwnNumber and rs.last.answer.copies.length() == 1 and rs.last.answer.copies[0].seq == 3
        and rs.last.answer.through.get("s1") == { seq: 3, logId: 1, logSeq: 4 })
  action rsTwoReasons: bool =
    initProfile("readMail").then(rsLaterEntry("stood_still")).then(rsLaterEntry(RSSURE)).then(rsMail("r1", "s1a", 1))
  run rsJoinKeepsOpenStartCaseTest = rsTwoReasons.expect(RSGapStart and rsStarts == Set((0, true)))
  run rsRowLostClosedFaultControl = rsEntryRead("row_lost").expect(not(RSGapStart))
  run rsUnknownReasonClosedFaultControl = rsEntryRead("a_later_word").expect(not(RSGapStart))
  run rsJoinLosesOpenStartFaultControl = rsTwoReasons.expect(not(RSGapStart))



  action rsThreePassed: bool =
    rsPass("s1").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsPass("s2"))

  action rsRowListLost: bool =
    rsListAtThree("listLoss").then(rsThreePassed).then(wk("r1"))
      .then(rsRecordCut(0)).then(logCut(2)).then(publish("A"))
      .then(rsListCall("r1", "s1b", 2, rsLeavesOut("s1b", "A")))
  run rsListRowLossCaseTest =
    rsRowListLost.expect(rsListChecks and RSGapHasCause and rs.last.answer.status == "stored"
      and rs.last.answer.gaps.size() == 1 and rs.copies.get("s1").newest.seq == 4)
  run rsRowLossIgnoredFaultControl =
    rsRowListLost.expect(rs.last.answer.status == "stored" and rs.last.answer.gaps == Set())
  run rsChainGapFirstCaseTest = rsRowListLost.then(rsPass("s1").fail())
  run rsChainGapStoredCaseTest =
    rsRowListLost.then(rsRowGap("r1", "s1")).then(rsPass("s1")).then(rsMail("r1", "s1b", 3))
      .expect(RSGapStart and GapEntryCaused and copiesOf("s1").map(c => c.reason) == Set("list_chain_broken")
        and rs.last.answer.gaps.exists(g => g.lastLost == 1 and g.openStart))

  action rsBeganAt(l: int, n: int): bool = all {
    bkt' = { ...bkt, began: (l, n) },
    env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action rsRowStored(l: int, n: int): bool =
    rsListAtThree("listRows").then(rsThreePassed).then(wk("r1")).then(rsBeganAt(l, n))
  action rsNewOwner(l: int, n: int): bool =
    rsRowStored(l, n).then(rsRowGone("s1")).then(takeover("r2")).then(publish("A"))
  def rsRowReasons: Set[str] = copiesOf("s1").filter(c => c.gapTo > 0).map(c => c.reason)
  run rsRowLostFirstCaseTest = rsNewOwner(1, 0).then(handle("r2", "s1", false).fail())
  run rsRowLostToldCaseTest =
    rsNewOwner(1, 0).then(rsRowGap("r2", "s1")).then(rsRowAnew("r2", "s1")).then(handle("r2", "s1", false))
      .expect(GapEntryCaused and rsRowReasons == Set("row_lost") and bkt.lists.get("s1").seq == 3)

  run rsSecondEntryHasNoCauseCaseTest =
    rsNewOwner(1, 0).then(rsFanoutEntry("r2", "s1", "row_lost", 3)).then(rsFanoutEntry("r2", "s1", "row_lost", 3))
      .expect(not(GapEntryCaused))

  action rsRowAbsent(l: int, n: int): bool =
    rsListAtThree("listRows").then(rsThreePassed).then(wk("r1")).then(all {
      bkt' = {
        ...bkt, began: (l, n), lists: bkt.lists.set("s1", NOROW), keys: bkt.keys.set("s1", ZERO),
      },
      env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    })
  run rsRowNeverWrittenCaseTest =
    rsRowAbsent(1, 4).then(takeover("r2")).then(publish("A"))
      .then(rsRowAnew("r2", "s1")).then(handle("r2", "s1", false))
      .expect(GapEntryCaused and RSRowLossTold and rsRowReasons == Set() and bkt.lists.get("s1").seq == 3)

  run rsRowLostAcrossLogsCaseTest = rsNewOwner(9, 100).expect(rsRowWord("r2", "s1") == "row_lost")


  action rsRenewed: bool = rsListOpen("r1", "s1", true).then(rsListWork("r1", "s1")).then(rsListGiveUp("r1", "s1"))
  run rsRowLostAfterRenewalCaseTest =
    rsListAtThree("listRows").then(rsRenewed).then(rsThreePassed).then(rsPass("s1")).then(rsPass("s2")).then(wk("r1"))
      .then(rsBeganAt(1, 4)).then(rsRowGone("s1")).then(takeover("r2")).then(rsRenewed)
      .expect(ent(5).fw == 3 and rsRowWord("r2", "s1") == "row_lost")


  action rsRunningOwnerRefused: bool =
    rsRowStored(1, 0).then(rsRowGone("s1")).then(publish("A")).then(rsRowRefused("r1", "s1"))
  run rsRunningOwnerWritesRowCaseTest =
    rsRunningOwnerRefused.then(rsRowRead("r1", "s1")).then(rsRowAgain("r1", "s1")).then(rsPass("s1"))
      .expect(GapEntryCaused and RSRowLossTold and rsRowReasons == Set() and bkt.lists.get("s1").seq == 3)
  run rsRunningOwnerReadsFirstCaseTest = rsRunningOwnerRefused.then(rsRowAgain("r1", "s1").fail())
  run rsRunningOwnerNoGapCaseTest =
    rsRowStored(1, 0).then(rsRowGone("s1")).then(publish("A")).then(rsRowGap("r1", "s1").fail())

  run rsNewOwnerHoldsNoRowCaseTest = rsNewOwner(1, 0).then(rsRowRefused("r2", "s1").fail())
  run rsRowLostUntoldFaultControl = rsNewOwner(1, 0).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))

  run rsMissingRowLostFaultControl =
    rsRowAbsent(1, 4).then(rsRowGone("s2")).then(takeover("r2")).then(publish("A")).then(rsRowGap("r2", "s1"))
      .expect(not(GapEntryCaused))
  run rsChainGapEachListFaultControl =
    rsRowStored(1, 0).then(rsRowGone("s2")).then(rsRenewed).then(rsRowGap("r1", "s1")).expect(not(GapEntryCaused))
  run rsStandingRowLostFaultControl =
    rsRowStored(1, 0).then(rsRowGone("s2")).then(takeover("r2")).then(publish("A")).then(rsRowGap("r2", "s1"))
      .expect(not(GapEntryCaused))
  run rsRunningOwnerGapFaultControl =
    rsRowStored(1, 0).then(rsRowGone("s1")).then(publish("A")).then(rsRowGap("r1", "s1"))
      .expect(rsRowReasons == Set("row_lost"))



  action rsLogNinety(l: int, n: int): bool =
    initProfile("listRows").then(all {
      log' = { ...log, first: 90, last: 120, ents: 1.to(130).mapBy(q =>
        if (q == 90) { ...ent(1), uid: q, fw: 90, ro: 0, before: 0, built: 0, write: 90, firstWrite: 90 }
        else if (q == 91) { ...ent(2), uid: q, fw: 91, ro: 0, before: 0, built: 0, write: 91, firstWrite: 91 }
        else if (q == 120) { ...ent(1), uid: q, fw: 90, ro: 0, before: 90, built: 90, write: 120, firstWrite: 90 }
        else msgEntry(q, if (q == 110) "B" else "C")) },
      bkt' = {
        ...bkt, pseq: 120, m: 1, began: (l, n),
        keys: bkt.keys.set("s1", { num: 1, mlog: 1, mseq: 110, muid: 110, e: 0 }),
        lists: bkt.lists.set("s1", { logId: 1, seq: 120, write: 120 }).set("s2", { logId: 1, seq: 91, write: 91 }),
      },
      mbox' = { ...mbox, first: 2, last: 1, lead: 1, copies: Set(
        { ...NOCOPY, at: 1, sess: "s1", gen: 1, logId: 1, seq: 110, uid: 110, prev: 0, st: 0, topic: "B" }) },
      env' = { ...env, uid: 130 }, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    })
  action rsNinetyRowGone(l: int, n: int): bool = rsLogNinety(l, n).then(rsRowGone("s1")).then(takeover("r2"))
  def rsRowEntries: Set[(str, int)] = copiesOf("s1").filter(c => c.gapTo > 0).map(c => (c.reason, c.gapTo))


  run rsNinetyRowLostCaseTest =
    rsNinetyRowGone(1, 100).then(rsRowGap("r2", "s1")).then(rsRowAnew("r2", "s1"))
      .expect(GapEntryCaused and RSRowLossTold and rsRowEntries == Set(("row_lost", 120))
        and bkt.lists.get("s1").seq == 120)
  run rsNinetyOtherLogCaseTest = rsNinetyRowGone(9, 130).expect(rsRowWord("r2", "s1") == "row_lost")
  run rsNinetyBeganMissingCaseTest = rsNinetyRowGone(0, 0).expect(rsRowWord("r2", "s1") == "row_lost")
  run rsNinetyBeganUnreadableCaseTest = rsNinetyRowGone(-1, 0).expect(rsRowWord("r2", "s1") == "row_lost")
  run rsNinetyBeganLaterCaseTest =
    rsNinetyRowGone(1, 121).expect(rsRowWord("r2", "s1") == "" and rsRowOpen("r2", "s1"))

  action rsNinetyNextList: bool =
    rsNinetyRowGone(1, 100).then(all {
      log' = { ...log, first: 121, last: 121, ents: log.ents.put(121, {
        ...ent(120), uid: 121, fw: 121, ro: 90, before: 120, built: 120, write: 121, firstWrite: 121 }) },
      env' = env, bkt' = bkt, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    })
  action rsNinetyListPassed: bool =
    handle("r2", "s1", false).then(handle("r2", "s2", false)).then(wk("r2"))
  run rsNinetyHeaderNamesLostRowCaseTest =
    rsNinetyNextList.then(rsRowGap("r2", "s1")).then(rsNinetyListPassed)
      .expect(GapEntryCaused and RSRowLossTold and rsRowEntries == Set(("row_lost", 120))
        and bkt.lists.get("s1").seq == 121)
  run rsBeganByRestsOnFaultControl =
    rsNinetyRowGone(1, 100).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))
  run rsBeganByFirstSeqFaultControl =
    rsNinetyRowGone(1, 100).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))
  run rsBeganOtherLogFaultControl = rsNinetyRowGone(9, 130).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))
  run rsBeganMissingFaultControl = rsNinetyRowGone(0, 0).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))
  run rsBeganUnreadableFaultControl = rsNinetyRowGone(-1, 0).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))
  run rsBeganFromLogFaultControl = rsNinetyNextList.then(rsNinetyListPassed).expect(not(RSRowLossTold))



  action rsSecondPasses: bool = handle("r2", "s1", false).then(handle("r2", "s2", false))
  action rsPlaceLost: bool = rsListAtThree("listRows").then(rsThreePassed).then(wk("r1")).then(rsPlaceGone)

  action rsPlaceLostNewOwner: bool = rsPlaceLost.then(takeover("r2")).then(rsSecondPasses).then(wk("r2"))
  run rsPlaceLostKeepsRowsCaseTest =
    rsPlaceLostNewOwner.expect(rsListChecks and GapEntryCaused and bkt.pseq == 1 and bkt.began == (1, 0)
      and bkt.lists.get("s1").seq == 3 and bkt.lists.get("s2").seq == 2 and mbox.last == 0)
  run rsRowGoesBackFaultControl = rsPlaceLostNewOwner.expect(bkt.lists.get("s1").seq == 1)

  run rsPlaceLostRunningOwnerCaseTest =
    rsPlaceLost.then(wk("r1")).expect(rsListChecks and bkt.pseq == 3 and bkt.began == (1, 0) and ghost.beganNew)

  action rsFirstRows: bool =
    initProfile("listRows").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
  action rsFirstRowsAndMail: bool =
    rsFirstRows.then(publish("A")).then(rsCopy("s1")).then(rsCopy("s2")).then(wk("r1"))
  run rsPlaceLostNoCopyTwiceCaseTest =
    rsFirstRowsAndMail.then(rsPlaceGone).then(takeover("r2")).then(rsSecondPasses).then(rsSecondPasses)
      .then(rsSecondPasses).then(wk("r2"))
      .expect(rsListChecks and AtLeastOnce and GapEntryCaused and bkt.pseq == 3 and mbox.last == 2)



  action rsRowAndPlaceGone: bool = rsRowGone("s1").then(rsPlaceGone).then(takeover("r2"))
  action rsSecondCopies: bool = handle("r2", "s1", false).then(pushAny).then(storeAny)
    .then(handle("r2", "s2", false)).then(pushAny).then(storeAny).then(wk("r2"))
  action rsRowAndPlaceLost: bool =
    rsFirstRowsAndMail.then(rsRowAndPlaceGone).then(rsSecondPasses).then(rsSecondPasses).then(rsSecondPasses)
      .then(wk("r2"))
  run rsRowAndPlaceLostCaseTest =
    rsRowAndPlaceLost.expect(wayAChecks and rsChecks and rsRowEntries == Set() and bkt.lists.get("s1").seq == 1
      and bkt.lists.get("s2").seq == 2 and bkt.keys.get("s1").num == 1 and mbox.last == 2 and ghost.noGapDue == Set(1))
  run rsRowAndPlaceLostNextCopyCaseTest =
    rsRowAndPlaceLost.then(publish("A")).then(rsSecondCopies).then(rsMail("r1", "s1a", 1))
      .expect(wayAChecks and rsChecks and rsRowEntries == Set() and mbox.last == 4 and copyAt(3).sess == "s1"
        and copyAt(3).prev == 1 and rsSeqs == [1, 3] and rs.last.answer.gaps == Set())


  run rsRowLostBelowListCaseTest =
    rsFirstRowsAndMail.then(rsPlaceGone).then(takeover("r2")).then(rsRowGone("s1")).then(rsSecondPasses)
      .then(rsRowAnew("r2", "s1")).then(wk("r2"))
      .expect(wayAChecks and rsChecks and rsRowEntries == Set() and bkt.pseq == 1 and bkt.lists.get("s1").seq == 1
        and bkt.keys.get("s1").num == 1 and ghost.noGapDue == Set(1))

  run rsRowAndPlaceLostNewCaseTest =
    rsFirstRows.then(rsRowAndPlaceGone).then(rsSecondPasses).then(wk("r2"))
      .expect(rsListChecks and GapEntryCaused and mbox.last == 0 and bkt.lists.get("s1").seq == 1
        and ghost.noGapDue == Set(1))


  action rsBucketEmptied: bool =
    rsFirstRowsAndMail.then(all {
      bkt' = {
        ...bkt, rev: bkt.rev + 1, owner: "", keys: SESSIONS.mapBy(s => ZERO), lists: SESSIONS.mapBy(s => NOROW),
        krev: SESSIONS.mapBy(s => bkt.krev.get(s) + 1), m: 0, plog: 0, pseq: 0, pw: -1, hi: NOREC, bid: bkt.bid + 1,
        pat: -1, logAt: -1, mid: 0, began: (0, 0), entry: 0,
      },
      env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }).then(takeover("r2"))
  run rsBucketEmptiedNoGapCaseTest =
    rsBucketEmptied.then(rsSecondPasses).then(wk("r2"))
      .expect(rsListChecks and GapEntryCaused and bkt.began == (1, 0) and rsRowEntries == Set()
        and bkt.lists.get("s1").seq == 1 and bkt.keys.get("s1").num == 1)
  run rsCountsAtZeroFaultControl = rsBucketEmptied.then(rsRowGap("r2", "s1")).expect(not(GapEntryCaused))

  action rsNoneBeforeOtherLog: bool = rsFirstRowsAndMail.then(rsRowAndPlaceGone).then(rsBeganAt(9, 7))
  run rsNoneBeforeOtherLogCaseTest =
    rsNoneBeforeOtherLog.expect(rsRowWord("r2", "s1") == "row_lost" and rsRowLostAt("s1", 1, true) == 1)
  run rsNewDespiteMailboxFaultControl = rsNoneBeforeOtherLog.expect(rsRowWord("r2", "s1") == "")


  action rsNinetyPlaceLost: bool =
    rsLogNinety(1, 100).then(rsRowGone("s1")).then(rsPlaceGone).then(all {
      log' = { ...log, first: 121, last: 121, ents: log.ents.put(121, {
        ...ent(120), uid: 121, fw: 121, ro: 90, before: 90, built: 90, write: 121, firstWrite: 121 }) },
      env' = env, bkt' = bkt, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }).then(takeover("r2"))
  run rsNinetyPlaceLostCaseTest =
    rsNinetyPlaceLost.expect(bkt.pseq == 120 and bkt.began == (1, 0) and rsRowWord("r2", "s1") == "row_lost"
      and rsRowLostAt("s1", 121, true) == 90)
  run rsBeganFromNewPlaceFaultControl =
    rsNinetyPlaceLost.then(rsNinetyListPassed).expect(not(RSRowLossTold) and bkt.began == (1, 120))



  action rsBeganSetAnew: bool = publish("B").then(rsPass("s1")).then(rsCopy("s2")).then(wk("r1"))
  action rsBeganResetThenRowLost: bool =
    rsRowStored(0, 0).then(rsBeganSetAnew).then(rsRowGone("s1")).then(takeover("r2"))
  run rsBeganResetToZeroCaseTest =
    rsBeganResetThenRowLost.expect(bkt.began == (1, 0) and bkt.pseq == 4 and rsRowWord("r2", "s1") == "row_lost")
  run rsBeganResetEachHourCaseTest =
    rsRowStored(-1, 0).then(tick(HOUR)).expect(bkt.began == (1, 0) and ghost.beganNew and bkt.pseq == 3)

  run rsBeganSetAnewIsCauseCaseTest =
    rsRowAbsent(0, 0).then(rsBeganSetAnew).then(takeover("r2")).then(rsRowGap("r2", "s1")).then(rsRowAnew("r2", "s1"))
      .expect(GapEntryCaused and bkt.began == (1, 0) and rsRowReasons == Set("row_lost"))
  run rsBeganResetToPlaceFaultControl =
    rsBeganResetThenRowLost.then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold) and bkt.began == (1, 4))




  action rsBackInEmptyLog: bool =
    logRestore(0).then(rsConfirmRecovery).then(r1Again).then(wk("r1")).then(rsListOpen("r1", "s1", false))
      .then(rsListWork("r1", "s1"))

  action rsRenewedBackInEmptyLog: bool = initProfile("listHandover").then(rsRenewed).then(rsBackInEmptyLog)
  run rsRenewedBackNotNewCaseTest =
    rsRenewedBackInEmptyLog.expect(rsListChecks and log.last == 1 and ent(1).before == 0 and ent(1).fw == 1
      and ent(1).firstWrite != ent(1).write and rsRowWord("r1", "s1") == "row_lost")
  run rsWrittenBackIsNewFaultControl = rsRenewedBackInEmptyLog.expect(log.last == 1 and rsRowWord("r1", "s1") == "")

  run rsFirstListBackIsNewCaseTest =
    initProfile("listHandover").then(rsBackInEmptyLog)
      .expect(rsListChecks and log.last == 1 and ent(1).firstWrite == ent(1).write and rsRowWord("r1", "s1") == "")

  action rsChangedBackInEmptyLog: bool = rsListAtThree("listRestore").then(rsBackInEmptyLog)
  run rsChangedBackNotNewCaseTest =
    rsChangedBackInEmptyLog.expect(rsListChecks and log.last == 1 and ent(1).ro == 1 and ent(1).before == 0
      and ent(1).firstWrite == ent(1).write and rsRowWord("r1", "s1") == "row_lost")
  run rsBackRestsOnNoneFaultControl =
    rsChangedBackInEmptyLog.expect(log.last == 1 and ent(1).ro == 0 and rsRowWord("r1", "s1") == "")
  action rsEndBackInEmptyLog: bool =
    initProfile("listRestore").then(rsListCall("r1", "s1a", 1, rsEndsItself("s1a"))).then(rsBackInEmptyLog)
  run rsEndBackNotNewCaseTest =
    rsEndBackInEmptyLog.expect(rsListChecks and log.last == 1 and rsOwnEnd(ent(1))
      and rsRowWord("r1", "s1") == "row_lost")
  run rsEndCountsAsNewFaultControl = rsEndBackInEmptyLog.expect(rsOwnEnd(ent(1)) and rsRowWord("r1", "s1") == "")




  action rsCopyFor(s: str, q: int, prev: int): bool = tick(1).then(rsFanoutStores("r1", s,
    { ...NOCOPY, logId: log.id, seq: q, uid: ent(q).uid, topic: "B", prev: prev }))
  action rsCopyNaming(q: int, prev: int): bool = rsCopyFor("s1", q, prev)
  action rsSixMessages: bool =
    initProfile("readSide").then(publish("B")).then(publish("B")).then(publish("B"))
      .then(publish("B")).then(publish("B")).then(publish("B"))

  action rsOneBeside: bool =
    rsSixMessages.then(rsCopyNaming(3, 0)).then(rsCopyNaming(4, 1)).then(rsCopyNaming(5, 1))
      .then(rsCopyNaming(6, 2)).then(rsCopyNaming(7, 4)).then(wk("r1"))
  def rsLostStarts: Set[(int, int, bool)] = rs.last.answer.gaps.map(g => (g.lastLost, g.since, g.openStart))
  run rsLossBehindNamedCaseTest =
    rsOneBeside.then(loseCopy(2)).then(loseCopy(4)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and RSLostStart and rsLostStarts == Set((4, 1 * 5000, false)))

  action rsBesideHandled: bool =
    rsOneBeside.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsMail("r1", "s1a", 3)).then(rsReceipt("r1", "s1a", 4, Map("s1" -> rsPlaceOf(copyAt(3)))))
  run rsLossBehindReceiptCaseTest =
    rsBesideHandled.then(loseCopy(2)).then(loseCopy(4)).then(rsMail("r1", "s1a", 5))
      .expect(RSGapStart and RSLostStart and rsLostStarts == Set((4, 1 * 5000, false))
        and rs.records.get("s1").notedLost == [{ lo: 4, hi: 4 }])

  run rsLossBehindNothingCaseTest =
    rsBesideHandled.then(loseCopy(1)).then(loseCopy(2)).then(loseCopy(4)).then(rsMail("r1", "s1a", 5))
      .expect(RSGapStart and RSLostStart and rsLostStarts == Set((4, (5 - MAXAGE) * 5000, true)))
  action rsTwoBeside: bool =
    rsSixMessages.then(rsCopyNaming(3, 0)).then(rsCopyNaming(4, 1)).then(rsCopyNaming(5, 1))
      .then(rsCopyNaming(6, 3)).then(rsCopyNaming(7, 2)).then(rsCopyNaming(8, 5)).then(wk("r1"))


  run rsTwoBesideLateStartCaseTest =
    rsTwoBeside.then(loseCopy(2)).then(loseCopy(5)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and RSLostStart and rsLostStarts == Set((5, 3 * 5000, false)) and copyAt(2).st == 2)
  run rsStartAtLastOutputFaultControl =
    rsOneBeside.then(loseCopy(2)).then(loseCopy(4)).then(rsMail("r1", "s1a", 1))
      .expect(not(RSLostStart) and not(RSGapStart))





  action rsReadingBegins(p: str, id: int, list: Set[int], leaves: Set[int]): bool =
    rsMailPublish(p, id, 0, Map(), 0).then(rsTake("r1", p, "mail")).then(rsSettle("r1", p, "mail"))
      .then(rsReadingStart("r1", p, rsSession(p), list, leaves)).then(rsReadingSweeps).then(rsReadingSweeps)
  action rsReadingAsksNext: bool =
    if (rsReadingOpen(rs.reading) == Set()) unchangedAll
    else rsReadingAsks(rsReadingOpen(rs.reading).fold(mbox.last, (m, n) => min2(m, n)))
  action rsReadingAsksAll: bool =
    rsReadingAsksNext.then(rsReadingAsksNext).then(rsReadingAsksNext).then(rsReadingAsksNext)
  action rsReadingMail(p: str, id: int, list: Set[int], leaves: Set[int]): bool =
    rsReadingBegins(p, id, list, leaves).then(rsReadingAsksAll).then(rsReadingDecides).then(rsReadingNotes)
      .then(rsMake("r1", p, "mail")).then(rsReply(p, "mail"))
  def rsSeqs: List[int] = rs.last.answer.copies.foldl([], (l, c) => l.append(c.seq))


  action rsSevenOfTwo: bool =
    rsSixMessages.then(rsCopyFor("s2", 3, 0)).then(rsCopyFor("s2", 4, 1)).then(rsCopyFor("s1", 3, 0))
      .then(rsCopyFor("s2", 5, 2)).then(rsCopyFor("s1", 4, 3)).then(rsCopyFor("s1", 5, 3)).then(rsCopyFor("s2", 6, 4))
      .then(wk("r1"))
  action rsEightStored: bool = rsCopyFor("s1", 6, 5).then(wk("r1"))
  action rsEightDamaged: bool = rsSevenOfTwo.then(rsEightStored).then(damage("s1"))

  run rsReaderDamagedCaseTest =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5)))
      .expect(rsReaderChecks and RSGapStart and RSLostStart and RSThroughOwnNumber and rsSeqs == [3, 6]
        and rsLostStarts == Set((8, 3 * 5000, false)) and rs.last.answer.through.get("s1").seq == 8)

  action rsSixConfirmed: bool =
    rsSevenOfTwo.then(rsReadingMail("s1a", 1, Set(3, 6), Set(5)))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(6))))).then(rsEightStored).then(damage("s1"))
      .then(rsReadingMail("s1a", 3, Set(6, 8), Set(5)))
  run rsReaderAfterReceiptCaseTest =
    rsSixConfirmed.expect(rsReaderChecks and RSGapStart and rsSeqs == [] and rs.records.get("s1").place.seq == 6
      and rsLostStarts == Set((8, 3 * 5000, false)))

  run rsReaderNothingBeforeCaseTest =
    rsEightDamaged.then(loseCopy(3)).then(rsReadingMail("s1a", 1, Set(6, 8), Set(5)))
      .expect(rsReaderChecks and RSGapStart and rsSeqs == [6] and rsLostStarts == Set((8, (8 - MAXAGE) * 5000, true)))

  run rsReaderAsksForListedCaseTest =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 5, 6, 8), Set(5)))
      .expect(rsReaderChecks and RSGapStart and rsSeqs == [3, 5] and rsLostStarts == Set((8, 3 * 5000, false))
        and rs.records.get("s1").notedLost == [{ lo: 6, hi: 8 }])

  action rsEightReadable: bool = rsSevenOfTwo.then(rsEightStored)
  run rsReaderChainNamesMissedCaseTest =
    rsEightReadable.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5)))
      .expect(rsReaderChecks and RSGapStart and RSPageEnds and rsSeqs == [3, 5] and rs.last.answer.more
        and rs.last.answer.through.get("s1") == rsPlaceOf(copyAt(6)) and rsLostStarts == Set((6, 3 * 5000, false)))
  run rsReaderSecondPageCaseTest =
    rsEightReadable.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5)))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(6)))))
      .then(rsReadingMail("s1a", 3, Set(8), Set()))
      .expect(rsReaderChecks and rsSeqs == [8] and rs.records.get("s1").gaps.size() == 1
        and rs.records.get("s1").notedLost == [])

  run rsReaderTwoBesideCaseTest =
    rsTwoBeside.then(damage("s1")).then(rsReadingMail("s1a", 1, Set(1, 3, 4, 6), Set(2, 5)))
      .expect(rsReaderChecks and RSGapStart and rsSeqs == [1, 3] and rs.last.answer.more
        and rsLostStarts == Set((6, 3 * 5000, false)) and copyAt(2).st == 2)
  run rsReaderHoldsEachOnceCaseTest =
    rsEightDamaged.then(rsReadingBegins("s1a", 1, Set(3, 6, 8), Set(5)))
      .expect(RSHeldOnce and rs.reading.held == 2 and rs.reading.bad == Set(8))

  run rsPageWaitsForReadingCaseTest =
    rsEightDamaged.then(rsReadingBegins("s1a", 1, Set(3, 6, 8), Set(5))).then(rsMake("r1", "s1a", "mail").fail())
  run rsMemoryKeepsPageCaseTest =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5))).then(rsReadingFrees.fail())
  run rsMemoryFreedCaseTest =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5))).then(tick(RSPAGEKEPT)).then(rsReadingFrees)
      .expect(RSHeldOnce and rs.reading == RSNOREADING)
  run rsReaderNamesLossFirstFaultControl =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 5, 6, 8), Set(5))).expect(not(RSReaderUsesLeader))
  run rsReaderDropsLeaderCopyFaultControl =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 5, 6, 8), Set(5))).expect(not(RSReaderUsesLeader))
  run rsReaderCountsTwiceFaultControl =
    rsEightDamaged.then(rsReadingBegins("s1a", 1, Set(3, 6, 8), Set(5))).expect(not(RSHeldOnce))
  run rsReaderStartsAtLastFaultControl =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5)))
      .expect(not(RSReaderSkipsNothing) and not(RSGapStart))




  action rsLostInStretch: bool =
    rsTwoCopiesIn("readFull").then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1))))).then(rsGiveAgain("s1", 3)).then(loseCopy(1))
      .then(rsMail("r1", "s1a", 4))
  run rsStretchEndsAtLostCopyCaseTest =
    rsLostInStretch.expect(RSGivenMovesOn and RSGivenAgainGoesOut and rs.records.get("s1").givenAgain == RSGIVEN
        and rs.last.answer.gaps == Set())

  action rsOneSilent: bool =
    rsTwoCopiesIn("readChain").then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2))))).then(rsGiveAgain("s1", 3))
      .then(loseCopy(1)).then(rsServerSilent(1)).then(tick(11 * MIN)).then(rsConnectAt("r1", true, 0))
  run rsStretchWaitsForServerCaseTest =
    rsOneSilent.then(rsMail("r1", "s1a", 4))
      .expect(RSGivenMovesOn and RSGivenAgainGoesOut and rs.last.answer.status == "page"
        and rs.last.answer.givenAgain == [] and rs.last.answer.gaps == Set()
        and rs.records.get("s1").givenAgain.next == 1)
  run rsStretchGoesOnAfterAnswerCaseTest =
    rsOneSilent.then(rsServerAnswers(1)).then(rsMail("r1", "s1a", 4))
      .expect(RSGivenMovesOn and RSGivenAgainGoesOut and rs.records.get("s1").givenAgain.next == 2
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].seq == 2)

  action rsOldMessageAgain: bool =
    initProfile("readMail").then(publish("B")).then(tick(2 * HOUR)).then(r1Again)
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1))))).then(tick(71 * HOUR))
      .then(rsGiveAgain("s1", 3)).then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 4))
  run rsOldMessageNotGivenCaseTest =
    rsOldMessageAgain.expect(RSGivenMovesOn and RSGivenAgainGoesOut and rs.last.answer.givenAgain == []
        and rs.records.get("s1").givenAgain == RSGIVEN)

  run rsStretchStaysFaultControl = rsLostInStretch.expect(not(RSGivenMovesOn))
  run rsStretchPassesSilentFaultControl = rsOneSilent.then(rsMail("r1", "s1a", 4)).expect(not(RSGivenMovesOn))
  run rsGivenByCopyTimeFaultControl = rsOldMessageAgain.expect(not(RSGivenAgainGoesOut))



  action rsNamedThenLost: bool =
    initProfile("readDraw").then(takeBackup).then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))
      .then(wk("r1")).then(logRestore(3)).then(rsConfirmRecovery).then(r1Again).then(wk("r1")).then(tick(AGE71))
      .then(mailboxesBack({ ...bkt, m: 0 }, env.now)).then(rsConfirmRecovery)
  run rsNamedTimeOutlivesLogCaseTest =
    rsNamedThenLost.expect(RSRecoveryStart and bkt.plog == 2 and rs.mailboxRecovery.at == 0 - MAXAGE)
  run rsNamedTimeClearedFaultControl = rsNamedThenLost.expect(rs.mailboxRecovery.at != 0 - MAXAGE)



  action rsHandoverLost: bool =
    initProfile("listHandover").then(rsAdoptS1).then(rsThreePassed).then(wk("r1"))
      .then(logRestore(2)).then(rsConfirmRecovery).then(r1Again).then(wk("r1"))
      .then(tick(4)).then(rsListOpen("r1", "s1", false)).then(rsListWork("r1", "s1"))
  run rsHandoverGoesBackCaseTest =
    rsHandoverLost.expect(rsListChecks and log.last == 3 and ent(3).topic == "s2" and rsLastEntry("s1").since == 0
      and rs.records.get("s1").logId == 2 and rs.records.get("s1").gaps.size() == 1)


  action rsHandoverTwice(profile: str): bool =
    initProfile(profile).then(rsAdoptS1).then(rsThreePassed).then(wk("r1")).then(rsRenewed)
  action rsHandoverBack: bool = tick(4).then(rsListOpen("r1", "s1", false)).then(rsListWork("r1", "s1"))
  action rsHandoverBackNewLog: bool =
    rsHandoverTwice("listHandover").then(logRestore(3)).then(rsConfirmRecovery).then(r1Again).then(wk("r1"))
      .then(rsHandoverBack)
  run rsHandoverKeepsNumberNewLogCaseTest =
    rsHandoverBackNewLog.expect(rsListChecks and log.id == 2 and log.last == 4 and ent(4).topic == "s2"
      and ent(4).fw == 3 and ent(4).ofSeq == 3)

  action rsHandoverBackSameLog: bool =
    rsHandoverTwice("listHandoverCut").then(logCut(3)).then(publish("A")).then(rsPass("s1")).then(rsCopy("s2"))
      .then(wk("r1")).then(rsHandoverBack)
  run rsHandoverKeepsNumberSameLogCaseTest =
    rsHandoverBackSameLog.expect(rsListChecks and log.last == 5 and ent(5).topic == "s2" and ent(5).fw == 3
      and ent(5).ofSeq == 1)

  action rsHandoverNumberTaken: bool =
    initProfile("listHandoverCut").then(rsAdoptS1).then(logCut(2)).then(publish("A")).then(rsBothPassAndCopy)
      .then(rsHandoverBack)
  run rsHandoverNumberTakenCaseTest =
    rsHandoverNumberTaken.expect(rsListChecks and log.last == 4 and ent(4).topic == "s2" and ent(4).fw == 4
      and ent(4).ofSeq == 1)
  run rsHandoverLosesNumberFaultControl = rsHandoverBackNewLog.expect(ent(4).topic == "s2" and ent(4).fw == 4)
  run rsHandoverTakenNumberFaultControl =
    rsHandoverNumberTaken.expect(ent(3).kind == "msg" and ent(4).topic == "s2" and ent(4).fw == 3)

  action rsBothPassAndCopy: bool =
    rsPass("s1").then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(wk("r1"))



  action rsLostHandoverRead: bool =
    initProfile("listHandoverCut").then(rsAdoptS1).then(logCut(2)).then(publish("A")).then(rsBothPassAndCopy)
      .then(rsMail("r1", "s2a", 1)).then(rsReceipt("r1", "s2a", 2, rs.programs.get("s2a").places))
      .then(rsFinish("s1", "s2")).then(publish("A")).then(rsCopy("s1")).then(rsCopy("s2")).then(wk("r1"))
      .then(rsListOpen("r1", "s1", false)).then(rsListWork("r1", "s1")).then(rsMail("r1", "s2a", 3))
  run rsLostHandoverReadCounterexample =
    rsLostHandoverRead.expect(not(RSRestoredPredecessorRead) and log.last == 5 and ent(5).topic == "s2"
      and copiesOf("s1").size() == 2 and rs.records.get("s2").unfinished == Set())
  run rsHandoverNotBackFaultControl = rsHandoverLost.expect(log.last == 2)
  run rsHandoverBackAsListFaultControl = rsHandoverLost.expect(log.last == 3 and ent(3).topic == "")
  run rsCopyBeforeGapFaultControl =
    rsHandoverLost.expect(rs.copies.get("s1").logId == 2 and rs.records.get("s1").logId == 1)
  run rsHandoverNewTimeFaultControl = rsHandoverLost.expect(not(RSHandoverKeepsTime))



  action rsListsPassed(profile: str): bool =
    initProfile(profile).then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
  action rsNextForBoth(t: str): bool = publish(t).then(rsCopy("s1")).then(rsCopy("s2"))

  action rsPlaceTakenAnew(profile: str): bool =
    rsListsPassed(profile).then(rsNextForBoth("B")).then(wk("r1")).then(logCut(2)).then(publish("A"))
  action rsNextRound(profile: str): bool = rsPlaceTakenAnew(profile).then(rsNextForBoth("B"))
  run rsPlaceShowsLossCaseTest =
    rsPlaceTakenAnew("listLoss").expect(AtLeastOnce and not(heldOrTold(3)) and rsPlaceTaken and bkt.pseq == 3
      and not(bkt.sign))
  run rsLookFindsLossCaseTest =
    rsNextRound("listLoss").then(wk("r1"))
      .expect(AtLeastOnce and RSSignHoldsPlace and SignOnlyAfterLoss and bkt.sign and bkt.pseq == 3)
  run rsNoPlaceBeforeLookCaseTest = rsNextRound("listLoss").then(writeKeys("r1").fail())
  run rsPlaceWithoutLookFaultControl =
    rsNextRound("listLoss").then(wk("r1")).expect(not(AtLeastOnce) and not(AtLeastOnceButHidden) and bkt.pseq == 4)
  run rsPlaceBeforeLookFaultControl =
    rsNextRound("listLoss").then(writeKeys("r1")).then(rsLookOr("r1"))
      .expect(not(AtLeastOnce) and not(AtLeastOnceButHidden) and not(bkt.sign) and bkt.pseq == 4)


  action rsLossDealt: bool =
    rsNextRound("listSign").then(wk("r1")).then(rsLossDealtWith).then(rsConfirmRecovery)

  run rsPageBeforeDrawCaseTest =
    rsNextRound("listSign").then(wk("r1")).then(rsLossDealtWith).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.status == "unavailable" and rs.records.get("s1").gaps == Set())
  action rsListSeen(s: str): bool = rsListOpen("r1", s, false).then(rsListWork("r1", s))
  action rsReadAgain: bool =
    rsLossDealt.then(r1Again).then(readList("r1", false)).then(rsCopy("s1")).then(rsCopy("s1")).then(rsCopy("s2"))
      .then(rsCopy("s2")).then(wk("r1"))
  run rsLossDealtReadAgainCaseTest =
    rsReadAgain.expect(wayAChecks and rsChecks and bkt.plog == 2 and bkt.pseq == 4 and not(bkt.sign)
      and SESSIONS.forall(s => held(s, ent(3).uid)))
  action rsLossDealtRead: bool =
    rsReadAgain.then(tick(4)).then(rsListSeen("s1")).then(rsListSeen("s2")).then(rsMail("r1", "s1a", 1))
      .then(rsMail("r1", "s2a", 2))
  run rsLossDealtToldOnceCaseTest =
    rsLossDealtRead.expect(wayAChecks and rsChecks and rs.last.answer.status == "page"
      and SESSIONS.forall(s => rs.records.get(s).gaps.map(rsCauses) == Set(Set(("log", 2)))))
  run rsSignEndsInSilenceFaultControl = rsLossDealt.then(rsMail("r1", "s1a", 1)).expect(not(RSLookToldOnce))


  action rsLossInRound(profile: str): bool =
    rsListsPassed(profile).then(rsNextForBoth("B")).then(logCut(2)).then(publish("A")).then(rsNextForBoth("B"))
      .then(wk("r1"))


  val rsLossSigned: bool = AtLeastOnce and SignOnlyAfterLoss and bkt.sign and bkt.pseq == 2
  val rsLossUnseen: bool = not(AtLeastOnce) and not(bkt.sign) and bkt.pseq == 4
  run rsLeadLossListSignedSwitch = rsLossInRound("listLoss").expect(rsLossSigned)
  run rsLeadLossCutSignedSwitch = rsLossInRound("cutCases").expect(rsLossSigned)
  run rsLeadLossUnseenSwitch = rsLossInRound("listLoss").expect(rsLossUnseen)


  action rsOldDelivered(profile: str, later: int): bool =
    rsListsPassed(profile).then(publish("B")).then(logCut(2)).then(publish("A")).then(rsLookAgain("r1"))
      .then(rsReadsOld("r1", "s1")).then(rsReadsOld("r1", "s2")).then(rsNextForBoth("B"))
      .then(tick(later)).then(wk("r1"))
  run rsOldDeliveredListSignedSwitch = rsOldDelivered("listLoss", 1).expect(rsLossSigned)
  run rsOldDeliveredCutSignedSwitch = rsOldDelivered("cutCases", 1).expect(rsLossSigned)
  run rsOldDeliveredUnseenSwitch = rsOldDelivered("listLoss", 1).expect(rsLossUnseen)

  run rsLateLookSignedSwitch = rsOldDelivered("listLoss", MIN).expect(rsLossSigned)
  run rsLateLookUnseenSwitch = rsOldDelivered("listLoss", MIN).expect(rsLossUnseen)



  action rsRoundUnlooked: bool =
    rsListsPassed("cutCases").then(rsNextForBoth("B")).then(logCut(2)).then(publish("A")).then(rsNextForBoth("B"))
  action rsHandled(r: str, s: str): bool = handle(r, s, false).then(
    if (wire.exists(w => w.rep == r and w.stage == "client")) pushFrom(r).then(storeFrom(r)) else unchangedAll)

  action rsRoundOf(r: str): bool = if (bkt.sign) unchangedAll else
    rsHandled(r, "s1").then(rsHandled(r, "s1")).then(rsHandled(r, "s2")).then(rsHandled(r, "s2")).then(wk(r))
  action rsNewOwnerRound: bool = rsRoundOf("r2")

  action rsAgainOr(r: str): bool = if (rsCompared(nodes.get(r))) unchangedAll else rsLookAgain(r)
  action rsTakenOverUnlooked: bool = rsRoundUnlooked.then(r2Takes).then(rsNewOwnerRound)
  run rsTakeoverUnseenSwitch = rsTakenOverUnlooked.expect(rsLossUnseen)
  run rsTakeoverEachCopySwitch = rsRoundUnlooked.then(r2Takes).expect(rsLossSigned)
  run rsTakeoverOwnCopySwitch = rsTakenOverUnlooked.expect(rsLossSigned)


  action rsTakenOverPastM: bool =
    rsRoundUnlooked.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(r2Takes)
      .then(rsNewOwnerRound)
  run rsTakeoverPastMUnseenSwitch = rsTakenOverPastM.expect(rsLossUnseen)
  run rsTakeoverPastMOwnCopySwitch = rsTakenOverPastM.expect(rsLossSigned)



  action rsCopiesOf(r: str, s: str): bool = handle(r, s, false).then(pushAny).then(storeAny)
  action rsTakenOverOnTheWay: bool =
    rsListsPassed("cutCases").then(publish("B")).then(rsPass("s1")).then(rsPass("s2")).then(pushAny).then(pushAny)
      .then(logCut(2)).then(publish("A")).then(publish("B")).then(r2Takes).then(storeAny).then(storeAny)
      .then(followTail("r2")).then(if (bkt.sign) unchangedAll else
        handle("r2", "s1", false).then(rsCopiesOf("r2", "s1"))
          .then(handle("r2", "s2", false)).then(rsCopiesOf("r2", "s2")).then(wk("r2")))
  run rsTakeoverOnTheWayUnseenSwitch = rsTakenOverOnTheWay.expect(rsLossUnseen)
  run rsTakeoverOnTheWayOwnCopySwitch = rsTakenOverOnTheWay.expect(rsLossSigned)



  action rsStoreSession(r: str, s: str): bool = all {
    wire.exists(w => w.rep == r and w.sess == s and w.stage == "hub"),
    nondet w = wire.filter(x => x.rep == r and x.sess == s and x.stage == "hub").oneOf()
      storeApply(w, true, false, false),
  }
  action rsRefusedFor(s: str): bool =
    handle("r2", s, false).then(pushFrom("r2")).then(rsStoreSession("r1", s)).then(rsStoreSession("r2", s))
      .then(check("r2", s)).then(if (nodes.get("r2").sc.get(s) == 3) rsHandled("r2", s) else unchangedAll)
  action rsTakenOverRefused: bool =
    rsListsPassed("cutCases").then(publish("B")).then(rsPass("s1")).then(rsPass("s2")).then(pushAny).then(pushAny)
      .then(logCut(2)).then(publish("A")).then(publish("B")).then(r2Takes)
      .then(rsRefusedFor("s1")).then(rsRefusedFor("s2")).then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2"))
      .then(wk("r2"))
  run rsTakeoverRefusedUnseenSwitch = rsTakenOverRefused.expect(rsLossUnseen)
  run rsTakeoverRefusedSignedSwitch = rsTakenOverRefused.expect(rsLossSigned)


  action rsLossAfterTakeover: bool =
    r2Takes.then(logCut(2)).then(publish("A")).then(publish("B")).then(rsAgainOr("r2")).then(rsNewOwnerRound)
  action rsTakenOverThenLoss: bool =
    rsListsPassed("cutCases").then(rsNextForBoth("B")).then(rsLossAfterTakeover)
  run rsTakeoverThenLossUnseenSwitch = rsTakenOverThenLoss.expect(rsLossUnseen)
  run rsTakeoverThenLossSignedSwitch = rsTakenOverThenLoss.expect(rsLossSigned)


  action rsTakenOverRecordThenLoss: bool =
    rsListsPassed("cutCases").then(rsNextForBoth("B")).then(rsLookAgain("r1")).then(writeRow("r1", "s1"))
      .then(writeRow("r1", "s2")).then(writeM("r1")).then(rsLossAfterTakeover)
  run rsTakeoverRecordThenLossUnseenSwitch = rsTakenOverRecordThenLoss.expect(rsLossUnseen)
  run rsTakeoverRecordThenLossSignedSwitch = rsTakenOverRecordThenLoss.expect(rsLossSigned)



  action rsNoLostReadyIn(profile: str): bool =
    rsListsPassed(profile).then(rewrite("s1")).then(rsPass("s1")).then(rsPass("s2")).then(logCut(2))
      .then(publish("A")).then(rsNextForBoth("B")).then(r2Takes)
  action rsNoLostReady: bool = rsNoLostReadyIn("cutCases")
  action rsTakenOverNoLostCopy: bool = rsNoLostReady.then(rsNewOwnerRound)
  run rsTakeoverNoLostCopyUnseenSwitch = rsTakenOverNoLostCopy.expect(rsLossUnseen)
  run rsTakeoverNoLostCopySignedSwitch = rsTakenOverNoLostCopy.expect(rsLossSigned)


  val rsNoGaps: bool = not(mbox.copies.exists(c => c.gapTo > 0))
  val rsNoStop: bool = AtLeastOnce and SignOnlyAfterLoss and not(bkt.sign)
  val rsNeedlessStop: bool = not(SignOnlyAfterLoss) and bkt.sign



  action rsRestoredWhole: bool =
    rsListsPassed("cutCases").then(publish("B")).then(rsCopy("s1")).then(logRestore(3)).then(r1Again).then(wk("r1"))
  action rsRestoredLook: bool = rsRestoredWhole.then(rsLookAgain("r1"))
  run rsRestoredLookStopSwitch = rsRestoredLook.expect(rsNeedlessStop)
  run rsRestoredLookNoStopSwitch =
    rsRestoredLook.then(rsCopy("s1")).then(rsCopy("s2")).then(wk("r1"))
      .expect(rsNoStop and rsNoGaps and bkt.plog == 2 and bkt.pseq == 3)

  action rsRestoredTaken: bool =
    rsRestoredWhole.then(reconnect("r2")).then(readIds("r2")).then(r2Takes).then(rsCopiesOf("r2", "s1"))
      .then(rsCopiesOf("r2", "s2")).then(wk("r2"))
  run rsRestoredTakeoverStopSwitch = rsRestoredTaken.expect(rsNeedlessStop)
  run rsRestoredTakeoverNoStopSwitch = rsRestoredTaken.expect(rsNoStop and rsNoGaps and bkt.plog == 2 and bkt.pseq == 3)


  action rsClosedOlderList: bool =
    rsListsPassed("closeCases").then(close).then(readList("r1", false)).then(publish("A")).then(publish("B"))
      .then(rsCopy("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsCopy("s2")).then(readList("r2", true))
      .then(r2Takes).then(rsNewOwnerRound)
  run rsClosedOlderListStopSwitch = rsClosedOlderList.expect(rsNeedlessStop)
  run rsClosedOlderListNoStopSwitch = rsClosedOlderList.expect(rsNoStop and bkt.pseq == 4)

  def rsGapsOf(s: str): Set[Copy] = copiesOf(s).filter(c => c.reason == RSNOCOPY)
  def rsOneGapAt(s: str, p: int): bool = rsGapsOf(s).size() == 1 and rsGapsOf(s).forall(c =>
    c.forLog == log.id and c.gapTo == p and c.forUid == ent(p).uid)
  val rsOneGapEach: bool = SESSIONS.forall(s => rsOneGapAt(s, 3))
  val rsGapTold: bool = rsNoStop and GapEntryCaused and GapOnce and NoRepeat and rsOneGapEach
  val rsReported: bool = AtLeastOnce and SignOnlyAfterLoss and (bkt.sign or not(rsNoGaps))
  run rsTakeoverToldGapOrder = rsTakenOverUnlooked.expect(rsReported)
  run rsTakeoverNoLostCopyToldGapOrder = rsTakenOverNoLostCopy.expect(rsGapTold and bkt.pseq == 4)
  run rsTakeoverOnTheWayToldGapOrder = rsTakenOverOnTheWay.expect(rsReported)
  run rsTakeoverThenLossToldGapOrder = rsTakenOverThenLoss.expect(rsReported)
  run rsClosedOlderListGapOrder = rsClosedOlderList.expect(rsNoStop and GapEntryCaused and GapOnce and NoRepeat
    and rsOneGapAt("s2", 3) and rsGapsOf("s1") == Set() and bkt.pseq == 4)


  action rsPastMBound: bool = rsRoundUnlooked.then(writeRow("r1", "s1")).then(writeRow("r1", "s2"))
    .then(mOr("r1")).then(r2Takes).then(rsNewOwnerRound)
  run rsPastMBoundSignedGapOrder = rsPastMBound.expect(rsLossSigned)
  run rsPastMBoundUnseenGapOrder = rsPastMBound.expect(rsLossUnseen)
  action rsRecordBound: bool = rsListsPassed("cutCases").then(rsNextForBoth("B")).then(rsLookAgain("r1"))
    .then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(mOr("r1")).then(rsLossAfterTakeover)
  run rsRecordBoundSignedGapOrder = rsRecordBound.expect(rsLossSigned)
  run rsRecordBoundUnseenGapOrder = rsRecordBound.expect(rsLossUnseen)



  action rsNoLostCopyOnTheWay: bool = rsListsPassed("cutCases").then(rewrite("s1"))
    .then(rsPass("s1")).then(rsPass("s2")).then(logCut(2)).then(publish("A")).then(publish("B"))
    .then(rsPass("s1")).then(rsPass("s2")).then(pushAny).then(pushAny).then(r2Takes)
    .then(rsRefusedFor("s1")).then(rsRefusedFor("s2"))
    .then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(wk("r2"))
  run rsNoLostCopyOnTheWayToldGapOrder = rsNoLostCopyOnTheWay.expect(rsGapTold and bkt.pseq == 4)
  run rsNoLostCopyOnTheWaySignedGapOrder = rsNoLostCopyOnTheWay.expect(rsLossSigned)
  run rsNoLostCopyOnTheWayUnseenGapOrder = rsNoLostCopyOnTheWay.expect(rsLossUnseen)


  action rsHalfRound: bool = rsListsPassed("cutCases").then(publish("B")).then(rsCopy("s1"))
    .then(wk("r1")).then(r2Takes).then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(wk("r2"))
  run rsHalfRoundNoGapOrder = rsHalfRound.expect(rsNoStop and rsNoGaps and bkt.pseq == 3)
  run rsHalfRoundNeedlessGapOrder = rsHalfRound.expect(rsNoStop and not(GapEntryCaused)
    and rsOneGapAt("s1", 3) and rsGapsOf("s2") == Set() and bkt.pseq == 3)
  action rsHalfRoundThenLoss: bool = rsListsPassed("cutCases").then(publish("B")).then(publish("B"))
    .then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1")).then(r2Takes).then(logCut(2)).then(publish("A"))
    .then(rsAgainOr("r2")).then(if (bkt.sign) unchangedAll else
      rsHandled("r2", "s1").then(rsHandled("r2", "s2")).then(wk("r2")))
  run rsHalfRoundThenLossSignedGapOrder = rsHalfRoundThenLoss.expect(rsLossSigned)
  run rsHalfRoundThenLossUnseenGapOrder = rsHalfRoundThenLoss.expect(not(AtLeastOnce) and not(bkt.sign)
    and bkt.pseq == 3)
  run rsHalfRoundThenLossToldGapOrder = rsHalfRoundThenLoss.expect(rsNoStop and not(GapEntryCaused)
    and NoRepeat and rsOneGapAt("s1", 3) and rsGapsOf("s2") == Set() and bkt.pseq == 3)



  action rsGapThenTakeover: bool = rsNoLostReady.then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2"))
    .then(secondTakeover).then(readList("r1", false)).then(rsRoundOf("r1"))
  run rsGapThenTakeoverGapOrder = rsGapThenTakeover.expect(rsGapTold and bkt.pseq == 4)

  action rsTwoOwnersGapIn(profile: str): bool = rsNoLostReadyIn(profile).then(handle("r2", "s1", false))
    .then(pushFrom("r2"))
    .then(pause("r2")).then(resume("r1")).then(rsFormerLearns("r1")).then(takeover("r1"))
    .then(handle("r1", "s1", false)).then(pushFrom("r1")).then(storeFrom("r2")).then(storeFrom("r1"))
    .then(check("r1", "s1")).then(rsHandled("r1", "s1")).then(rsHandled("r1", "s1"))
    .then(rsHandled("r1", "s2")).then(rsHandled("r1", "s2")).then(wk("r1"))
  run rsTwoOwnersGapOrder = rsTwoOwnersGapIn("cutCases").expect(rsGapTold and bkt.pseq == 4)
  action rsGapAnswerLost: bool = rsNoLostReady.then(handle("r2", "s1", false)).then(pushFrom("r2"))
    .then(storeLost).then(resolve("r2", "s1")).then(rsHandled("r2", "s1")).then(rsHandled("r2", "s1"))
    .then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2")).then(wk("r2"))
  run rsGapAnswerLostGapOrder = rsGapAnswerLost.expect(rsGapTold and bkt.pseq == 4)
  action rsGapNeverLands: bool = rsNoLostReady.then(handle("r2", "s1", false)).then(pushFrom("r2"))
    .then(tick(HOLD + 1)).then(readList("r2", false)).then(resolve("r2", "s1"))
    .then(rsHandled("r2", "s1")).then(rsHandled("r2", "s1"))
    .then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2")).then(wk("r2"))
  run rsGapNeverLandsGapOrder = rsGapNeverLands.expect(rsGapTold and bkt.pseq == 4)


  action rsGapAndLateCopy: bool = rsNoLostReady.then(resume("r1")).then(publish("B"))
    .then(handle("r1", "s1", false)).then(pushFrom("r1"))
    .then(handle("r1", "s2", false)).then(pushFrom("r1"))
  action rsCopyAfterGapFor(s: str): bool = rsHandled("r2", s).then(rsStoreSession("r1", s))
    .then(rsHandled("r2", s)).then(rsHandled("r2", s))
  action rsCopyAfterGap: bool = rsGapAndLateCopy.then(rsCopyAfterGapFor("s1"))
    .then(rsCopyAfterGapFor("s2")).then(wk("r2"))
  run rsCopyAfterGapOrder = rsCopyAfterGap.expect(rsGapTold and bkt.pseq == 5)
  action rsCopyBeforeGapFor(s: str): bool = handle("r2", s, false).then(pushFrom("r2"))
    .then(rsStoreSession("r1", s)).then(rsStoreSession("r2", s)).then(check("r2", s))
    .then(rsHandled("r2", s)).then(rsHandled("r2", s)).then(rsHandled("r2", s))
  action rsCopyBeforeGap: bool = rsGapAndLateCopy.then(rsCopyBeforeGapFor("s1"))
    .then(rsCopyBeforeGapFor("s2")).then(wk("r2"))
  run rsCopyBeforeGapOrder = rsCopyBeforeGap.expect(rsGapTold and bkt.pseq == 5)



  action rsHandledIfAny(r: str, s: str): bool =
    if (nodes.get(r).sc.get(s) <= log.last) rsHandled(r, s) else unchangedAll
  action rsBatchHalfThere: bool = rsListsPassed("cutCases").then(publish("B")).then(publish("B"))
    .then(rsPass("s1")).then(pushFrom("r1")).then(r2Takes).then(handle("r2", "s1", true)).then(pushFrom("r2"))
    .then(storeFrom("r1")).then(storeLost).then(resolve("r2", "s1"))
    .then(if (nodes.get("r2").pend.get("s1").st == "retry")
      resend("r2", "s1").then(pushFrom("r2")).then(storeFrom("r2")) else rsHandledIfAny("r2", "s1"))
    .then(rsHandledIfAny("r2", "s1"))
  run rsBatchHalfThereTwiceGapOrder = rsBatchHalfThere.expect(not(NoRepeat) and copiesOf("s1").size() == 3)
  run rsBatchHalfThereOnceGapOrder = rsBatchHalfThere.expect(NoRepeat and AtLeastOnce and rsNoGaps
    and copiesOf("s1").map(c => (c.at, c.seq)) == Set((1, 3), (2, 4)))


  action rsBatchThenLoss: bool =
    rsListsPassed("listLoss").then(publish("B")).then(publish("B"))
      .then(handle("r1", "s1", true)).then(pushAny).then(storeAny).then(handle("r1", "s2", true)).then(pushAny)
      .then(storeAny).then(wk("r1")).then(logCut(3)).then(publish("A")).then(publish("B"))
  run rsLookAfterBatchCaseTest =
    rsBatchThenLoss.then(rsCopy("s1")).then(rsCopy("s2")).then(wk("r1"))
      .expect(AtLeastOnce and bkt.sign and bkt.pseq == 4)
  run rsLossHiddenInRoundCounterexample =
    rsLossInRound("listLoss").then(rsLookAgain("r1"))
      .expect(not(AtLeastOnce) and AtLeastOnceButHidden and not(bkt.sign) and bkt.pseq == 4
      and ent(3).kind == "msg" and SESSIONS.forall(s => toGet(s, ent(3).uid) and not(held(s, ent(3).uid))))




  action rsHalfHandledThenReplaced: bool =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(rsAdoptS1).then(rsMail("r1", "s2a", 3)).then(rsReceipt("r1", "s2a", 4, Map("s1" -> rsPlaceOf(copyAt(2)))))
  run rsGiveAgainInReplacedCaseTest =
    rsHalfHandledThenReplaced.then(rsGiveAgainIn("s1", "s2", 5)).then(rsMail("r1", "s2a", 6))
      .expect(RSGivenAgainGoesOut and rs.last.answer.givenAgain.length() == 1
        and rs.last.answer.givenAgain[0].session == "s1" and rs.last.answer.givenAgain[0].seq == 2
        and rs.records.get("s1").givenAgain.next == 2 and rs.records.get("s1").givenAgain.to == 2)
  run rsGiveAgainNotReplacedCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .expect(rsGiveAgainAnswerIn("s1", "s2", 3) == "not_replaced" and rsGiveAgainAnswer("s1", 3) == "marked")
  run rsGiveAgainFromStartFaultControl =
    rsHalfHandledThenReplaced.then(rsGiveAgainIn("s1", "s2", 5)).expect(rs.records.get("s1").givenAgain.next == 1)
  run rsGiveAgainToOwnPlaceFaultControl =
    rsHalfHandledThenReplaced.expect(rsGiveAgainAnswerIn("s1", "s2", 5) == "nothing")

  action rsReplacedFinished: bool =
    rsBothCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(rsAdoptS1).then(rsPass("s1")).then(rsPass("s2")).then(wk("r1")).then(rsMail("r1", "s2a", 3))
      .then(rsReceipt("r1", "s2a", 4, Map("s1" -> rsPlaceOf(copyAt(2)), "s2" -> rsPlaceOf(copyAt(3)))))
      .then(rsMail("r1", "s2a", 5))
      .then(rsReceipt("r1", "s2a", 6, Map("s1" -> rsPlaceOf(copyAt(2)), "s2" -> rsPlaceOf(copyAt(4)))))
      .then(rsFinish("s1", "s2"))
  run rsGiveAgainNeedsNameCaseTest = rsReplacedFinished.then(rsGiveAgainIn("s1", "s2", 7).fail())
  run rsGiveAgainNoReopenFaultControl =
    rsReplacedFinished.then(rsGiveAgainIn("s1", "s2", 7)).then(rsMail("r1", "s2a", 8))
      .expect(rs.last.answer.givenAgain == [])
  run rsGiveAgainAfterFinishCaseTest =
    rsReplacedFinished.then(rsReopens("s1", "s2")).then(rsGiveAgainIn("s1", "s2", 7)).then(rsMail("r1", "s2a", 8))
      .expect(RSGivenAgainGoesOut and rs.last.answer.givenAgain.length() == 1
        and rs.last.answer.givenAgain[0].session == "s1" and rs.last.answer.givenAgain[0].seq == 2)
}

module wayAReadServiceSim {
  import wayA.*
  action init = nondet p = RSPROFILES.oneOf() initProfile(p)
  action step = systemStep
  val checks: bool = wayAChecks and rsChecks
}


module wayAListSim {
  import wayA.*
  action init = nondet p = RSLISTSEARCHED.oneOf() initProfile(p)
  action step = systemStep
  val checks: bool = AtLeastOnceButHidden and wayAOtherChecks and rsChecks
}
