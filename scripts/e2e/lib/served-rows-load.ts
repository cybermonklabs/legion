// c-output-durability's Load row, part (b), on one real session: the journal's size while one
// delivery stays owed and 200 Sends are taken by their echo, and the never-written variant.
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { UNDECIDED_LINE } from "./served-rows-held";
import { handoverOf, sendAgentMessage } from "./served-rows-held-kit";
import type { RowContext } from "./served-rows-run";
import type { Session } from "./served-rows-session";
import { check, field, sleep, token, waitFor } from "./served-rows-stack";
import type { LiveView } from "./served-rows-view";

interface LoadSample {
  at: number;
  fileBytes: number;
  fileRecords: number;
  responses: number;
  ownedRecords: number;
  storeRecords: number;
  storeBytes: number;
  rssKiB: number | undefined;
}

function rssKiB(pid: number | undefined): number | undefined {
  if (pid === undefined) return undefined;
  const status = readFileSync(`/proc/${pid}/status`, "utf8");
  const match = /^VmRSS:\s+(\d+) kB/m.exec(status);
  return match ? Number(match[1]) : undefined;
}

/** Samples the session's journal (local file, store row and the bridge's memory) every 10 s, and
 *  the local file's inode every 50 ms, which each rewrite replaces, sampling the journal again at
 *  once at each new inode (`points`), until `stop` is called. */
function sampler(session: Session, owned: (record: Record<string, unknown>) => boolean) {
  const samples: LoadSample[] = [];
  const points: LoadSample[] = [];
  const rewrites: number[] = [];
  let inode = 0;
  const sample = async (into: LoadSample[] = samples) => {
    const at = Date.now();
    const file = session.journalFile();
    const fileBytes = statSync(session.journalPath).size;
    const store = await session.journalStore();
    into.push({
      at,
      fileBytes,
      fileRecords: file.length,
      responses: file.filter((record) => record.kind === "response").length,
      ownedRecords: file.filter(owned).length,
      storeRecords: store.length,
      storeBytes: store.reduce((sum, record) => sum + JSON.stringify(record).length + 1, 0),
      rssKiB: rssKiB(session.bridge?.pid),
    });
  };
  const inodes = setInterval(() => {
    try {
      const now = statSync(session.journalPath).ino;
      if (inode !== 0 && now !== inode) {
        rewrites.push(Date.now());
        sample(points).catch(() => {});
      }
      inode = now;
    } catch {}
  }, 50);
  let sampling = true;
  const running = (async () => {
    while (sampling) {
      await sample().catch(() => {});
      await sleep(10_000);
    }
  })();
  return {
    samples,
    points,
    rewrites,
    sample,
    async stop() {
      sampling = false;
      clearInterval(inodes);
      await running;
      await sample();
    },
  };
}

/** Sends `count` Sends from the view, each once the turn before has ended at the bridge and on the
 *  page, so each is taken by its echo, and gives how many went through before `until` held or 25
 *  minutes passed. `progress` hears the count after each Send, since a failure ends the stream by
 *  its throw. */
async function stream(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  label: string,
  count: number,
  until: () => boolean = () => false,
  progress: (sent: number) => void = () => {}
): Promise<number> {
  const started = Date.now();
  const ended = session.turnsEnded();
  let sent = 0;
  for (let i = 1; i <= count && Date.now() - started < 25 * 60_000 && !until(); i++) {
    const t = token(`${label}${i}`);
    await view.stopGone(`the page to end the turn before ${label} Send ${i}`);
    await view.send(`Load row ${label} Send ${i}: reply with ${t}.`);
    await ctx.answeredAndDrawn(view, t);
    await waitFor(
      `${label} Send ${i}'s turn to end`,
      () => session.turnsEnded() >= ended + i,
      60_000,
      100
    );
    sent = i;
    progress(sent);
  }
  return sent;
}

/** How many Sends phase 1 streams past F. Phase 1 appends fewer records than the journal's
 *  256-append rewrite point, so the journal's first rewrite after the first good read comes in
 *  phase 2, once the plugin has acked the settled lines that read lets go out: a rewrite before
 *  those acks would keep those Sends' records. */
const PAST_F = 5;

/** The limit the unread phase shows, as the row's record states it. */
const UNREAD_LIMIT =
  "While every read of the transcript fails, the journal keeps each Send's records and grows, because no rewrite can tell which rows exist; the growth ends at the first good read.";

/**
 * Load (b): F is handed over and the session is killed once the store holds F's handover; the
 * restart keeps F owed, since its read of the restored transcript fails. The stand-in still holds
 * the answer of any request that carries F, so F never runs, and F stays undecided and held, its
 * row showing the undecided input's line, until the run lifts every plant.
 *
 * Phase 1: a project directory planted beside the session's that no one may enter, which every
 * read of the transcript stats and opens as it does every project, makes each of them fail. Sends
 * go past F at its 30 s bound. Only a Send the journal proves new goes past F, one whose
 * published_at, the envelope's time floored to the second, is more than 2 s after the journal's
 * newest transcript_read record, so the first Send waits until one sent then is. No rewrite can
 * run, so the journal grows (UNREAD_LIMIT).
 *
 * Phase 2: a subagent file of the session that is a directory, which only the read of the
 * restored transcript reads, takes the first plant's place, so that read alone fails and F stays
 * owed while every other read succeeds. The first good read lets the next rewrite bring the
 * journal back within its bound: no more records than it held before the stream and one turn's.
 * 200 Sends go through the live view, each once the turn before has ended, so each is taken by its
 * echo. Every 10 s the run samples the local file, the store row and the bridge's RSS, and every
 * 50 ms the file's inode, which a rewrite replaces, sampling the journal again at each rewrite.
 * The size stays bounded while F stays owed: no rewrite leaves more records than the first after
 * the first good read left plus one turn's, and F's records are in every sample; the file and the
 * store row hold the same records.
 *
 * Then the subagent plant goes too, and a later read of the restored transcript succeeds and
 * decides F.
 */
export async function loadStream(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const f = token("F");
  ctx.provider.plan(f, { kind: "hold" });
  const sentF = await view.send(`Load row F, kept owed: reply with ${f}.`);
  const handover = await waitFor(
    "the store to hold F's handover",
    async () =>
      (await session.journalStore()).find(
        (record) => record.kind === "handover" && record.message === sentF.id
      ),
    60_000,
    250
  );
  const fId = String(handover.id);
  const poison = join(session.config, "projects", "zz-no-entry");
  const sidechains = join(session.config, "projects", "zz-subagents");
  await session.crash();
  mkdirSync(poison, { recursive: true });
  chmodSync(poison, 0);
  const restartedAt = Date.now();
  try {
    session.launch();
    await session.registered(120_000, restartedAt);
    const owed = await waitFor(
      "the restart to keep F owed",
      () =>
        session.lines(
          /the restart keeps attempt \S+ owed: the read of the restored transcript failed/,
          restartedAt
        )[0],
      60_000
    ).catch(() => undefined);
    ctx.facts.owed = owed;
    await view.reload();
    const heldF = await view
      .until(
        "F's row to show the undecided input's line",
        async () => {
          const row = await view.rowOf(sentF.id);
          return row?.notices.some((n) => n.includes(UNDECIDED_LINE)) ? row : undefined;
        },
        60_000
      )
      .catch(() => undefined);
    ctx.facts.heldF = heldF;
    // Dispatch's time of a Send's message reaches the bridge floored to the second, so a Send
    // clicked 3 s after the newest read record is dated more than 2 s after it (goesPastOwed).
    const newestRead = Math.max(
      ...session
        .journalFile()
        .filter((record) => record.kind === "transcript_read")
        .map((record) => Date.parse(String(record.at)))
    );
    ctx.facts.newestRead = newestRead;
    await sleep(Math.max(0, newestRead + 3100 - Date.now()));
    const watch = sampler(session, (record) => record.id === fId);
    const streamFrom = Date.now();
    let pastF = 0;
    let sent = 0;
    let swappedAt = 0;
    let firstGood: { at: number; line: string } | undefined;
    try {
      // A Send that never gets past F ends its wait here, so the claim below is what fails.
      let pastSent = 0;
      pastF = await stream(ctx, session, view, "past", PAST_F, undefined, (sent) => {
        pastSent = sent;
      }).catch((error: unknown) => {
        ctx.facts.pastError = String(error);
        return pastSent;
      });
      const firstHanded = session.lines(
        /Envoy delivery \S+ goes to Claude Code once its client records its handoff/,
        streamFrom
      )[0];
      ctx.facts.pastF = pastF;
      ctx.facts.passed = session.lines(
        /the restart keeps attempt \S+ owed \S+ after its failed read: later deliveries/,
        restartedAt
      )[0];
      ctx.facts.firstHanded = firstHanded;
      ctx.facts.firstHandedAfterMs =
        firstHanded === undefined ? undefined : firstHanded.at - streamFrom;
      check(
        pastF === PAST_F && ctx.facts.passed !== undefined,
        "Sends go past F at its 30 s bound while every read of the transcript fails",
        {
          pastF,
          passed: ctx.facts.passed,
          firstHandedAfterMs: ctx.facts.firstHandedAfterMs,
          pastError: ctx.facts.pastError,
        }
      );
      const fRows = session.userRows(f).length;
      check(
        fRows === 0,
        "F's row is not in the transcript, so only the read of the restored transcript decides F",
        { fRows }
      );
      await watch.sample();
      // Claude Code's retention sweep removes every empty directory under projects/, whatever its
      // age, and keeps a file younger than its retention period, so the plant holds one.
      const poisoned = join(sidechains, session.id, "subagents", "poison.jsonl");
      mkdirSync(poisoned, { recursive: true });
      writeFileSync(join(poisoned, "keep"), "");
      chmodSync(poison, 0o700);
      swappedAt = Date.now();
      firstGood = await waitFor(
        "the first good read of the transcript once only the read of the restored transcript fails",
        () => session.lines(/read \d+ bytes of the native transcript in/, swappedAt)[0],
        30_000,
        100
      ).catch(() => undefined);
      ctx.facts.swappedAt = swappedAt;
      ctx.facts.firstGood = firstGood;
      ctx.facts.unread = {
        limit: UNREAD_LIMIT,
        rewrites: watch.rewrites.filter((at) => at < swappedAt).length,
        samples: watch.samples.filter((s) => s.at <= swappedAt),
      };
      sent = await stream(ctx, session, view, "load", 200);
    } finally {
      await watch.stop();
    }
    await view.shot("load-stream");
    ctx.facts.owedAfterSwap = session
      .lines(/the read of the restored transcript failed again/, swappedAt)
      .map((line) => line.line)
      .slice(0, 3);
    const decidedBefore = session
      .lines(/a read of the restored transcript succeeded/, restartedAt)
      .map((line) => line.line);
    rmSync(sidechains, { recursive: true, force: true });
    const liftedAt = Date.now();
    const decided = await waitFor(
      "a read of the restored transcript to succeed once every plant is lifted",
      () => session.lines(/a read of the restored transcript succeeded/, liftedAt)[0],
      180_000,
      500
    ).catch(() => undefined);
    const { samples, points, rewrites } = watch;
    const goodAt = firstGood?.at ?? Number.POSITIVE_INFINITY;
    const postRewrite = points.filter((s) => s.at > goodAt);
    const first = postRewrite[0];
    const base = samples[0];
    const last = samples.at(-1);
    ctx.facts.sent = sent;
    ctx.facts.rewrites = rewrites.length;
    ctx.facts.postRewrite = postRewrite;
    ctx.facts.samples = samples;
    ctx.facts.decidedBefore = decidedBefore;
    ctx.facts.liftedAt = liftedAt;
    ctx.facts.decided = decided;
    check(owed !== undefined, "the restart keeps F owed", { owed });
    check(
      heldF !== undefined,
      "F stays undecided and held, its row showing the undecided input's line",
      { heldF }
    );
    check(
      decidedBefore.length === 0,
      "F stays owed while a plant stands: no read of the restored transcript succeeds",
      { decidedBefore }
    );
    check(
      first !== undefined && base !== undefined && first.fileRecords <= base.fileRecords + 12,
      "the first good read lets the next rewrite bring the journal back within its bound: no more records than it held before the stream, plus one turn's",
      { firstGood, before: base?.fileRecords, unread: ctx.facts.unread, first }
    );
    check(sent === 200, "200 Sends go through while F stays owed, each taken", { sent });
    check(postRewrite.length >= 4, "the stream crosses the 256-append rewrite points", {
      rewrites: postRewrite.length,
    });
    check(
      first !== undefined && postRewrite.every((s) => s.fileRecords <= first.fileRecords + 12),
      "the journal stays bounded while F stays owed: no rewrite leaves more than the first left and one turn's records",
      { first, postRewrite: postRewrite.map((s) => s.fileRecords) }
    );
    check(
      [...samples, ...points].every((s) => s.ownedRecords > 0),
      "F's records are kept in every sample",
      { samples: samples.map((s) => s.ownedRecords), points: points.map((s) => s.ownedRecords) }
    );
    check(
      last !== undefined && last.fileRecords === last.storeRecords,
      "the local file and the store row hold the same records",
      last
    );
    check(
      decided !== undefined,
      "once every plant is lifted, a later read of the restored transcript succeeds and decides F",
      { liftedAt, decided }
    );
  } finally {
    // Once lifted, the first plant is an empty directory, which Claude Code's sweep may remove.
    if (existsSync(poison)) chmodSync(poison, 0o700);
    rmSync(sidechains, { recursive: true, force: true });
    ctx.provider.release(f);
  }
}

/** What the journal keeps of N's take: its handover with its exact frame, its take (or a
 *  restart's decision of it), and how many output records of its turn. */
interface KeptTake {
  frame: boolean;
  take: boolean;
  output: number;
}

function keptOf(journal: Record<string, unknown>[], id: string, line: unknown): KeptTake {
  const handover = journal.find((record) => record.kind === "handover" && record.id === id);
  return {
    frame: handover !== undefined && JSON.stringify(handover.line) === JSON.stringify(line),
    take: journal.some(
      (record) =>
        record.id === id &&
        (record.kind === "take" || (record.kind === "decided" && record.outcome === "taken"))
    ),
    output: journal.filter(
      (record) =>
        record.kind === "output" &&
        Array.isArray(record.handovers) &&
        record.handovers.some((h) => field(h, "id") === id)
    ).length,
  };
}

/**
 * Load (b)'s never-written variant: every append Claude Code makes to its transcript fails while
 * N's turn runs, and then A's, another agent's message, so each take rests on its echo and its row
 * is never written; writes then go on. Sends stream until two periodic rewrites have passed, the
 * session is killed and restarted, and Sends stream again until a periodic rewrite after the
 * restart's own. Appends to the transcript fail again from just before the kill to the end of the
 * run, so the start's repair cannot write N's or A's rows back from the bridge's observed rows and
 * they stay never written. At every rewrite N's and A's takes, their exact frames and their output
 * records survive, in the local file and in the store row, also after the restart, while the
 * journal stays bounded otherwise before the restart: each later take whose row a read found and
 * synced settles its attempt. N, a person's Send, owes its client a settled line until a sync
 * covers its row, which keeps its records by itself; A owes no receipt, so only its row's absence
 * keeps A's.
 */
export async function loadNeverWritten(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const n = token("N");
  const a = token("A");
  const kept = session.failTranscriptWrites();
  let handover: Record<string, unknown> | undefined;
  let handoverA: Record<string, unknown> | undefined;
  try {
    const sentN = await view.send(`Load never-written row N: reply with ${n}.`);
    await ctx.answeredAndDrawn(view, n);
    await waitFor("N's turn to end", () => session.turnsEnded() >= 2, 60_000, 100);
    const agent = await sendAgentMessage(
      ctx,
      session,
      `Load never-written row A, another agent's message: reply with ${a}.`
    );
    await waitFor("A's turn to end", () => session.turnsEnded() >= 3, 60_000, 100);
    await sleep(3000);
    handover = session
      .journalFile()
      .find((record) => record.kind === "handover" && record.message === sentN.id);
    handoverA = handoverOf(session, agent.eventId);
  } finally {
    kept();
  }
  check(
    handover !== undefined && session.userRows(n).length === 0,
    "N's take is recorded and its row was never written",
    { handover, rows: session.userRows(n).length }
  );
  check(
    handoverA !== undefined && session.userRows(a).length === 0,
    "A's take is recorded and its row was never written",
    { handover: handoverA, rows: session.userRows(a).length }
  );
  const id = String(handover?.id);
  const line = handover?.line;
  const idA = String(handoverA?.id);
  const lineA = handoverA?.line;
  const checks: {
    phase: string;
    at: number;
    file: KeptTake;
    store: KeptTake;
    fileA: KeptTake;
    storeA: KeptTake;
    records: number;
  }[] = [];
  const atRewrite = async (phase: string) => {
    const file = session.journalFile();
    const store = await session.journalStore();
    checks.push({
      phase,
      at: Date.now(),
      file: keptOf(file, id, line),
      store: keptOf(store, id, line),
      fileA: keptOf(file, idA, lineA),
      storeA: keptOf(store, idA, lineA),
      records: file.length,
    });
  };
  const before = sampler(session, (record) => record.id === id);
  let rewritesSeen = 0;
  const followRewrites = async () => {
    while (rewritesSeen < before.rewrites.length) {
      rewritesSeen++;
      await sleep(1500);
      await atRewrite("before restart");
    }
  };
  let sentBefore = 0;
  try {
    // One Send at a time, so the journal is read right after each rewrite that Send caused.
    while (before.rewrites.length < 2 && sentBefore < 80) {
      sentBefore += await stream(ctx, session, view, `nwbefore${sentBefore + 1}x`, 1);
      await followRewrites();
    }
  } finally {
    await before.stop();
  }
  const restartedAt = Date.now();
  const writesKept = session.failTranscriptWrites();
  const after = sampler(session, (record) => record.id === id);
  let sentAfter = 0;
  let openRewriteDone = 0;
  try {
    await session.relaunch("crash");
    await view.reload();
    openRewriteDone = Date.now() + 5000;
    await sleep(5000);
    sentAfter = await stream(ctx, session, view, "nwafter", 60, () =>
      after.rewrites.some((at) => at > openRewriteDone)
    );
    await sleep(1500);
    await atRewrite("after restart");
  } finally {
    await after.stop();
    writesKept();
  }
  // What the start did with N: with appends failing it writes no lost row of N and leaves N's
  // take as it was; where it could append, it wrote N back and settled N's take.
  ctx.facts.restart = session
    .lines(
      /the start writes (no lost row|\d+ lost rows)|the restart (takes|keeps) attempt|the lost rows are repaired/,
      restartedAt
    )
    .map((line) => line.line);
  ctx.facts.sentBefore = sentBefore;
  ctx.facts.sentAfter = sentAfter;
  ctx.facts.rewritesBefore = before.rewrites.length;
  ctx.facts.rewritesAfter = after.rewrites.filter((at) => at > openRewriteDone).length;
  ctx.facts.checks = checks;
  ctx.facts.samples = { before: before.samples, after: after.samples };
  check(session.userRows(n).length === 0, "N's row stays never written across the restart", {
    rows: session.userRows(n).length,
    restart: ctx.facts.restart,
  });
  const keeps = (kept: KeptTake) => kept.frame && kept.take && kept.output > 0;
  const rewritesAfter = after.rewrites.filter((at) => at > openRewriteDone).length;
  check(
    before.rewrites.length >= 2 && rewritesAfter >= 1,
    "the run crosses two periodic rewrites before the restart and one after it",
    { before: before.rewrites.length, after: rewritesAfter }
  );
  check(
    checks.length > 0 && checks.every((c) => keeps(c.file) && keeps(c.store)),
    "N's take, its exact frame and its output records survive every rewrite, in the file and the store, also after the restart",
    checks
  );
  check(
    checks.length > 0 && checks.every((c) => keeps(c.fileA) && keeps(c.storeA)),
    "A's take, its exact frame and its output records survive every rewrite, in the file and the store, also after the restart",
    checks
  );
  const counts = checks.filter((c) => c.phase === "before restart").map((c) => c.records);
  check(
    counts.length > 0 && counts.every((count) => count <= (counts[0] as number) + 12),
    "the journal stays bounded otherwise: no rewrite leaves more than the first left and one turn's records",
    counts
  );
}
