// c-output-durability's Load row, part (b), on one real session: the journal's size while one
// delivery stays owed and 200 Sends are taken by their echo.
import { mkdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import type { RowContext } from "./served-rows-run";
import { check, sleep, token, waitFor } from "./served-rows-stack";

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

/**
 * Load (b): F is handed over and the session is killed once the store holds F's handover; the
 * restart keeps F owed, since its recovery read of the restored transcript fails on a directory
 * planted where that read globs a subagent transcript (the item 3 report's Load run did the same).
 * Then 200 Sends go through the live view, each once the turn before has ended, so each is taken by
 * its echo. Every 10 s the run samples the local file, the store row and the bridge's RSS, and every
 * 50 ms the file's inode, which a rewrite replaces. The size stays bounded while F stays owed: after
 * the first rewrite point no rewrite leaves more records than the first left plus one turn's, and
 * F's records are in every sample; the file and the store row hold the same records.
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
  const poison = join(
    session.config,
    "projects",
    "unreadable",
    session.id,
    "subagents",
    "poison.jsonl"
  );
  await session.crash();
  mkdirSync(poison, { recursive: true });
  ctx.provider.release(f);
  const restartedAt = Date.now();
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
      ownedRecords: file.filter((record) => record.id === fId).length,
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
  const sampler = (async () => {
    while (sampling) {
      await sample().catch(() => {});
      await sleep(10_000);
    }
  })();
  const started = Date.now();
  let sent = 0;
  const ended = session.turnsEnded();
  try {
    for (let i = 1; i <= 200 && Date.now() - started < 25 * 60_000; i++) {
      const t = token(`load${i}`);
      await view.send(`Load row Send ${i}: reply with ${t}.`);
      await ctx.answeredAndDrawn(view, t);
      await waitFor(
        `Send ${i}'s turn to end`,
        () => session.turnsEnded() >= ended + i,
        60_000,
        100
      );
      sent = i;
    }
  } finally {
    sampling = false;
    clearInterval(inodes);
    await sampler;
  }
  await sample();
  await view.shot("load-stream");
  const after = (at: number) => samples.find((s) => s.at > at + 1000);
  const postRewrite = rewrites.map(after).filter((s): s is LoadSample => s !== undefined);
  const first = postRewrite[0];
  const last = samples.at(-1);
  ctx.facts.owed = owed;
  ctx.facts.sent = sent;
  ctx.facts.rewrites = rewrites.length;
  ctx.facts.postRewrite = postRewrite;
  ctx.facts.samples = samples;
  check(owed !== undefined, "the restart keeps F owed", { owed });
  check(sent === 200, "200 Sends go through, each taken", { sent });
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
}
