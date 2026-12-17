// c-output-durability's Load row, part (b), on one real session: the journal's size while one
// delivery stays owed and 200 Sends are taken by their echo, and the never-written variant.
import { chmodSync, mkdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { UNDECIDED_LINE } from "./served-rows-held";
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
 *  the local file's inode every 50 ms, which each rewrite replaces, until `stop` is called. */
function sampler(session: Session, owned: (record: Record<string, unknown>) => boolean) {
  const samples: LoadSample[] = [];
  const rewrites: number[] = [];
  let inode = 0;
  const sample = async () => {
    const file = session.journalFile();
    const store = await session.journalStore();
    samples.push({
      at: Date.now(),
      fileBytes: statSync(session.journalPath).size,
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
      if (inode !== 0 && now !== inode) rewrites.push(Date.now());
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

/** Sends `count` Sends from the view, each once the turn before has ended, so each is taken by
 *  its echo, and gives how many went through before `until` held or 25 minutes passed. */
async function stream(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  label: string,
  count: number,
  until: () => boolean = () => false
): Promise<number> {
  const started = Date.now();
  const ended = session.turnsEnded();
  let sent = 0;
  for (let i = 1; i <= count && Date.now() - started < 25 * 60_000 && !until(); i++) {
    const t = token(`${label}${i}`);
    await view.send(`Load row ${label} Send ${i}: reply with ${t}.`);
    await ctx.answeredAndDrawn(view, t);
    await waitFor(
      `${label} Send ${i}'s turn to end`,
      () => session.turnsEnded() >= ended + i,
      60_000,
      100
    );
    sent = i;
  }
  return sent;
}

/**
 * Load (b): F is handed over and the session is killed once the store holds F's handover; the
 * restart keeps F owed, since its read of the restored transcript fails: a project directory
 * planted beside the session's that no one may enter, which that read stats and opens as it does
 * every project, makes every read of it fail until the run lifts it. The stand-in still holds the
 * answer of any request that carries F, so F never runs. F stays undecided and held, its row
 * showing the undecided input's line, and the Sends after it go past it at its 30 s bound: 200
 * Sends go through the live view, each once the turn before has ended, so each is taken by its
 * echo. Every 10 s the run samples the local file, the store row and the bridge's RSS, and every
 * 50 ms the file's inode, which a rewrite replaces. The size stays bounded while F stays owed:
 * after the first rewrite point no rewrite leaves more records than the first left plus one turn's,
 * and F's records are in every sample; the file and the store row hold the same records. Then the
 * directory is made readable, and a later read of the restored transcript succeeds and decides F.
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
    const watch = sampler(session, (record) => record.id === fId);
    const streamFrom = Date.now();
    let sent = 0;
    try {
      sent = await stream(ctx, session, view, "load", 200);
    } finally {
      await watch.stop();
    }
    await view.shot("load-stream");
    const firstHanded = session.lines(
      /Envoy delivery \S+ goes to Claude Code once its client records its handoff/,
      streamFrom
    )[0];
    const decidedBefore = session
      .lines(/a read of the restored transcript succeeded/, restartedAt)
      .map((line) => line.line);
    chmodSync(poison, 0o700);
    const liftedAt = Date.now();
    const decided = await waitFor(
      "a read of the restored transcript to succeed once the directory is readable",
      () => session.lines(/a read of the restored transcript succeeded/, liftedAt)[0],
      180_000,
      500
    ).catch(() => undefined);
    const { samples, rewrites } = watch;
    const after = (at: number) => samples.find((s) => s.at > at + 1000);
    const postRewrite = rewrites.map(after).filter((s): s is LoadSample => s !== undefined);
    const first = postRewrite[0];
    const last = samples.at(-1);
    ctx.facts.owed = owed;
    ctx.facts.heldF = heldF;
    ctx.facts.firstHanded = firstHanded;
    ctx.facts.firstHandedAfterMs =
      firstHanded === undefined ? undefined : firstHanded.at - streamFrom;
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
      {
        heldF,
      }
    );
    check(
      decidedBefore.length === 0,
      "F stays owed while the directory is planted: no read of the restored transcript succeeds",
      { decidedBefore }
    );
    check(sent === 200, "200 Sends go through past F at its 30 s bound, each taken", {
      sent,
      firstHandedAfterMs: ctx.facts.firstHandedAfterMs,
    });
    check(rewrites.length >= 4, "the stream crosses the 256-append rewrite points", {
      rewrites: rewrites.length,
    });
    check(
      first !== undefined && postRewrite.every((s) => s.fileRecords <= first.fileRecords + 12),
      "the journal stays bounded while F stays owed: no rewrite leaves more than the first left and one turn's records",
      { first, postRewrite: postRewrite.map((s) => s.fileRecords) }
    );
    check(
      samples.every((s) => s.ownedRecords > 0),
      "F's records are kept in every sample",
      samples.map((s) => s.ownedRecords)
    );
    check(
      last !== undefined && last.fileRecords === last.storeRecords,
      "the local file and the store row hold the same records",
      last
    );
    check(
      decided !== undefined,
      "once the directory is readable, a later read of the restored transcript succeeds and decides F",
      { liftedAt, decided }
    );
  } finally {
    chmodSync(poison, 0o700);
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
 * N's turn runs, so N's take rests on its echo and its row is never written; writes then go on.
 * Sends stream until two periodic rewrites have passed, the session is killed and restarted, and
 * Sends stream again until a periodic rewrite after the restart's own. Appends to the transcript
 * fail again from just before the kill to the end of the run, so the start's repair cannot write
 * N's rows back from the bridge's observed rows and N's row stays never written. At every rewrite
 * N's take, its exact frame and its output records survive, in the local file and in the store
 * row, also after the restart, while the journal stays bounded otherwise before the restart: each
 * later take whose row a read found and synced settles its attempt.
 */
export async function loadNeverWritten(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const n = token("N");
  const kept = session.failTranscriptWrites();
  let handover: Record<string, unknown> | undefined;
  try {
    const sentN = await view.send(`Load never-written row N: reply with ${n}.`);
    await ctx.answeredAndDrawn(view, n);
    await waitFor("N's turn to end", () => session.turnsEnded() >= 2, 60_000, 100);
    await sleep(3000);
    handover = session
      .journalFile()
      .find((record) => record.kind === "handover" && record.message === sentN.id);
  } finally {
    kept();
  }
  check(
    handover !== undefined && session.userRows(n).length === 0,
    "N's take is recorded and its row was never written",
    { handover, rows: session.userRows(n).length }
  );
  const id = String(handover?.id);
  const line = handover?.line;
  const checks: { phase: string; at: number; file: KeptTake; store: KeptTake; records: number }[] =
    [];
  const atRewrite = async (phase: string) => {
    const file = session.journalFile();
    checks.push({
      phase,
      at: Date.now(),
      file: keptOf(file, id, line),
      store: keptOf(await session.journalStore(), id, line),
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
  const counts = checks.filter((c) => c.phase === "before restart").map((c) => c.records);
  check(
    counts.length > 0 && counts.every((count) => count <= (counts[0] as number) + 12),
    "the journal stays bounded otherwise: no rewrite leaves more than the first left and one turn's records",
    counts
  );
}
