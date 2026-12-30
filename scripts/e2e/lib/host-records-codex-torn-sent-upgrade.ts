import assert from "node:assert/strict";
import { Database } from "bun:sqlite";
import { createHash, randomUUID } from "node:crypto";
import { existsSync, readFileSync, readdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { type CodexHost, marker } from "./host-records-codex-host";
import { inspect, type QueueRun } from "./host-records-codex-process";
import { companionRows } from "./host-records-codex-rollout";
import type { CodexScenarios, Sent } from "./host-records-codex-scenarios";
import { returnAndBack } from "./host-records-return";
import { claimedRole } from "./host-records-role";
import { DeadlineError, type Json, record, Refusal, until } from "./host-records-runtime";

const BASE = "a42a01bc43a6fd2a63a8c226335e6c8e3605a841";
const RED = "A torn sent file prevented valid old history and pending mail from migrating";
type LegacyRun = { sent: Sent; queue: QueueRun; file: string; digest: string; bytes: Buffer; entry: Json; index: number };
type Damaged = { target: LegacyRun; sibling: LegacyRun; after: Buffer };
type LogRow = Json & { file: string; id: number };

const sha256 = (bytes: string | Buffer): string => createHash("sha256").update(bytes).digest("hex");
const bytesOf = (file: string): Json => {
  const bytes = readFileSync(file);
  return { path: file, size: bytes.length, sha256: sha256(bytes), base64: bytes.toString("base64") };
};
const rowEvidence = (host: CodexHost, words: string): Json[] => host.shown(words).map((row) => ({
  path: row.rollout.path, start: row.start, end: row.end, route: row.route, text: row.text,
}));

function logs(host: CodexHost, needle: string): LogRow[] {
  const found: LogRow[] = [];
  for (const name of readdirSync(host.codexHome).filter((name) => /^logs_\d+\.sqlite$/.test(name))) {
    const file = join(host.codexHome, name);
    const database = new Database(file, { readonly: true });
    try {
      database.run("PRAGMA busy_timeout = 2000");
      found.push(...database.query<Json, [string]>(
        "SELECT id, process_uuid, feedback_log_body FROM logs WHERE instr(COALESCE(feedback_log_body, ''), ?) > 0 ORDER BY id"
      ).all(needle).map((row) => ({ ...row, file, id: Number(row.id) })));
    } finally {
      database.close();
    }
  }
  return found;
}

function imported(host: CodexHost, run: LegacyRun): Json[] {
  return host.records().filter((row) => row.kind === "person-row" &&
    row.payload.identity.person?.id === run.sent.id &&
    row.payload.attribution.runId === `legacy:${run.digest}:${run.index}` &&
    row.payload.attribution.contentDigest === run.digest &&
    row.payload.attribution.queueAt === run.entry.at);
}

function readLegacy(host: CodexHost, sent: Sent, queue: QueueRun): LegacyRun {
  assert(queue.message.includes(sent.words), "The observed CLI queued different words");
  const digest = sha256(queue.message);
  const file = join(host.stateDir, "codex-inbox", encodeURIComponent(host.thread), "sent", `${digest}.json`);
  assert(existsSync(file), `The real old queue invocation wrote no ${file}`);
  const bytes = readFileSync(file);
  const value = JSON.parse(bytes.toString("utf8")) as Json;
  assert(Array.isArray(value.sent), `The old release wrote no sent array in ${file}`);
  const index = value.sent.findIndex((entry: Json) =>
    (entry.take?.messageId ?? entry.dispatchMessageId) === sent.id && typeof entry.at === "number");
  assert(index >= 0, `The old queue history does not name real Dispatch message ${sent.id}`);
  const entry = value.sent[index] as Json;
  assert.equal(entry.runId, undefined, "The legacy fixture unexpectedly holds a new writer's run");
  assert.equal(entry.identity, undefined, "The legacy fixture unexpectedly holds a new writer's identity");
  const turns = JSON.parse(readFileSync(join(host.stateDir, "turns", `${encodeURIComponent(host.id)}.json`), "utf8")) as Json;
  assert(turns.handled.includes(`${sent.id}#1`), "The actual old writer saved no attempt for the queue run");
  assert(existsSync(join(host.stateDir, "turns", `${encodeURIComponent(host.id)}.taken`, `${encodeURIComponent(sent.id)}.taken`)),
    "The actual old writer saved no take marker for the native queue input");
  const rows = host.shown(sent.words);
  assert.equal(rows.length, 1, "The old queued person did not show exactly once");
  assert.equal(rows[0]!.route, "user", "The intended queue input arrived through a hook instead");
  assert.equal(rows[0]!.text, queue.message, "The digest does not name the actual native input row");
  const companions = companionRows(host.rollouts(), sent.words);
  assert(companions.length > 0, "Codex wrote no native UserMessage companion for the old queue run");
  return { sent, queue, file, digest, bytes, entry, index };
}

function assertFiles(damaged: readonly Damaged[]): void {
  for (const { target, sibling, after } of damaged) {
    assert(readFileSync(target.file).equals(after), `Another writer changed the deliberately torn ${target.file}`);
    assert(readFileSync(sibling.file).equals(sibling.bytes), `The valid old sibling changed: ${sibling.file}`);
  }
}

async function run(scenarios: CodexScenarios, dir: string, returnsToBase: boolean): Promise<void> {
  const { relay, install } = scenarios;
  const base = install.base;
  if (base === undefined || scenarios.context.selection.base !== BASE)
    throw new Refusal(`The torn-sent upgrade requires --base ${BASE}`);
  if (process.env.HOST_RECORDS_CODEX_LAYOUT_FILE !== undefined)
    throw new Refusal("The torn-sent upgrade uses the ordinary local Codex store, not a replacement-container layout");
  const host = scenarios.host(join(dir, "torn-sent"));
  await host.start(base);
  let current: "base" | "head" = "base";
  let heads = 0;
  const damaged: Damaged[] = [];
  const warnings: { generation: number; read: () => LogRow[]; files: string[] }[] = [];
  const evidence = join(host.dir, "torn-sent-upgrade.jsonl");
  const ownTopic = `notifications.team.torn-sent-${randomUUID()}`;
  await host.follow(ownTopic);
  const role = await claimedRole(host, relay, scenarios.rig.listener);
  const oldRole = await role.send("base-shown");
  await scenarios.shown(host, oldRole);
  await relay.done(await relay.delivery(host.id, oldRole));
  await host.idle();

  const handle = async (label: string, from: "session" | "person"): Promise<Sent> => {
    await host.idle();
    const sent = await scenarios.send(host, marker(label), from === "person" ? "person" : "card");
    await scenarios.shown(host, sent.words);
    await relay.done(sent.delivery);
    if (current === "head") await scenarios.committed(host, sent.delivery);
    await host.idle();
    return sent;
  };
  const queuedOld = async (label: string): Promise<LegacyRun> => {
    const since = host.queues.runs.length;
    const sent = await handle(label, "person");
    const queue = await host.queues.next(sent.words, 1, since);
    await host.queues.ended(queue);
    assert.equal(host.queues.of(sent.words, since).length, 1, "The old release queued the fixture more than once");
    const markerFile = join(host.stateDir, "turns", `${encodeURIComponent(host.id)}.taken`,
      `${encodeURIComponent(sent.id)}.taken`);
    await until(`the old release's take marker for ${sent.id}`, () => (existsSync(markerFile) ? true : undefined), 15_000);
    return readLegacy(host, sent, queue);
  };
  const again = async (sent: Pick<Sent, "words" | "delivery">, expected: number): Promise<void> => {
    await scenarios.repeated(host, sent, expected);
    await scenarios.handed(host, sent.delivery.data, sent.words, expected);
  };
  const changeBuild = async (build: "base" | "head", between?: () => Promise<unknown>): Promise<void> => {
    let pair: { target: LegacyRun; sibling: LegacyRun } | undefined;
    if (build === "head") {
      assert.equal(current, "base");
      heads += 1;
      // Both files are produced by the old packed plugin and real codex queue.
      pair = {
        target: await queuedOld(`torn-target-${heads}`),
        sibling: await queuedOld(`valid-sibling-${heads}`),
      };
      assert.notEqual(pair.target.file, pair.sibling.file);
    }
    await host.capture(`before-${build}-${host.generation}`);
    const oldGeneration = host.generation;
    const oldProcesses = host.pluginProcesses();
    assert(oldProcesses.length > 0, "No actual old plugin process was captured before the stop");
    await host.kill();
    assert(oldProcesses.every(({ pid, started }) => inspect(pid)?.started !== started), "A stopped plugin still runs");
    await between?.();
    if (pair === undefined) {
      assertFiles(damaged);
      await host.installPlugin(base, "upgrade");
      await host.resume();
      current = "base";
      await role.heldBy(host.id);
      await host.idle();
      return;
    }
    const { target, sibling } = pair;
    // Truncate the existing real digest file, after killOwned confirmed all host children ended.
    assert(readFileSync(target.file).equals(target.bytes), "The target changed before fault injection");
    assert(readFileSync(sibling.file).equals(sibling.bytes), "The valid sibling changed before fault injection");
    const legacyFiles = [join(host.stateDir, `replay-${encodeURIComponent(host.id)}.json`),
      join(host.stateDir, "turns", `${encodeURIComponent(host.id)}.json`)];
    const unchanged = legacyFiles.map((file) => ({ file, bytes: readFileSync(file) }));
    const after = target.bytes.subarray(0, target.bytes.length - 1);
    assert.throws(() => JSON.parse(after.toString("utf8")), "The truncated input is still valid JSON");
    writeFileSync(target.file, after);
    damaged.push({ target, sibling, after });
    for (const kept of unchanged) assert(readFileSync(kept.file).equals(kept.bytes));
    assertFiles(damaged);
    const pending = marker(`pending-topic-${heads}`);
    const publication = await relay.publish(host.id, pending, {}, ownTopic);
    const pendingRole = await role.send(`pending-${heads}`);
    assert.equal(host.shown(pending).length, 0, "The stopped host already showed pending topic mail");
    assert.equal(host.shown(pendingRole).length, 0, "The stopped host already showed pending role mail");
    const prefix = "envoy: skipping unreadable Codex queue history ";
    const floors = new Set(logs(host, prefix).map((row) => `${row.file}:${row.id}`));
    record(evidence, {
      stage: "old-release-stopped-and-torn", at: Date.now(), base: BASE, order: returnsToBase ? "base-D-base-D" : "base-D",
      headVisit: heads, oldGeneration, oldProcesses, thread: host.thread, session: host.id,
      target: { path: target.file, digest: target.digest, message: target.sent, queue: target.queue,
        entry: target.entry, index: target.index, before: { size: target.bytes.length, sha256: sha256(target.bytes), base64: target.bytes.toString("base64") }, after: bytesOf(target.file), rows: rowEvidence(host, target.sent.words) },
      validSibling: { ...bytesOf(sibling.file), digest: sibling.digest, message: sibling.sent,
        queue: sibling.queue, entry: sibling.entry, index: sibling.index, rows: rowEvidence(host, sibling.sent.words),
        companions: companionRows(host.rollouts(), sibling.sent.words).map(({ rollout, ...row }) => ({ path: rollout.path, ...row })) },
      untouched: unchanged.map(({ file }) => bytesOf(file)), pending: { words: pending, publication, role: pendingRole },
      observedSentDirectoryOrder: readdirSync(dirname(target.file)),
      takenMarkers: [target, sibling].map(({ sent }) => bytesOf(join(host.stateDir, "turns",
        `${encodeURIComponent(host.id)}.taken`, `${encodeURIComponent(sent.id)}.taken`))),
      intentionalFault: "only the final byte of the actual old target sent/<digest>.json was removed",
    });
    await host.installPlugin(install.head, "upgrade");
    assert.equal(host.stateDir, join(target.file, "..", "..", "..", ".."), "The upgraded pack changed the legacy state directory");
    const observedWarnings = new Map<string, LogRow>();
    const warningRows = (): LogRow[] => {
      for (const row of logs(host, prefix)) {
        const key = `${row.file}:${row.id}`;
        if (!floors.has(key)) observedWarnings.set(key, row);
      }
      return [...observedWarnings.values()];
    };
    try {
      await host.resume();
      current = "head";
      await until("the actual Codex log of the torn history", () =>
        warningRows().some((row) => String(row.feedback_log_body).includes(`${prefix}${target.file} — `))
          ? true : undefined, 30_000);
      await until("the valid old queue run's imported person-row", () => imported(host, sibling)[0], 30_000);
      await scenarios.shown(host, pending);
      await relay.settled(host.id, pending);
      await scenarios.shown(host, pendingRole);
      await relay.settled(host.id, pendingRole);
      for (const prior of damaged) {
        assert(imported(host, prior.sibling).length > 0, "A valid sibling's imported queue run disappeared");
        await again(prior.sibling.sent, 1);
        await again(prior.target.sent, 1);
      }
      await scenarios.shown(host, oldRole, 1);
      await role.heldBy(host.id);
      await handle(`fresh-after-torn-${heads}`, "session");
      await handle(`fresh-person-after-torn-${heads}`, "person");
      const freshTopic = marker(`fresh-topic-${heads}`);
      await relay.publish(host.id, freshTopic, {}, ownTopic);
      await scenarios.shown(host, freshTopic);
      await relay.done(await relay.delivery(host.id, freshTopic));
      const freshRole = await role.send(`fresh-${heads}`);
      await scenarios.shown(host, freshRole);
      await relay.done(await relay.delivery(host.id, freshRole));
      await host.idle();
      await until("the actual Codex log of each torn path", () => {
        const rows = warningRows();
        return damaged.every(({ target }) => rows.some((row) => String(row.feedback_log_body).includes(`${prefix}${target.file} — `))) ? true : undefined;
      }, 30_000);
      const rows = warningRows();
      for (const { target: broken } of damaged) {
        const matching = rows.filter((row) => String(row.feedback_log_body).includes(`${prefix}${broken.file} — `));
        assert.equal(matching.length, 1, `The torn path was not warned once in this Codex generation: ${broken.file}`);
      }
      assertFiles(damaged);
      for (const kept of unchanged)
        assert(readFileSync(kept.file).equals(kept.bytes), `D rewrote the old file ${kept.file}`);
      warnings.push({ generation: host.generation, read: warningRows, files: damaged.map(({ target }) => target.file) });
      record(evidence, { stage: "head-migrated", headVisit: heads, generation: host.generation,
        validImport: imported(host, sibling), warnings: rows, pending: rowEvidence(host, pending),
        pendingRole: rowEvidence(host, pendingRole), siblingRows: rowEvidence(host, sibling.sent.words),
        targetRows: rowEvidence(host, target.sent.words), role: role.name, follows: await host.interests() });
    } catch (error) {
      const rows = warningRows();
      const livePlugins = host.pluginProcesses();
      const resumedPrompt = host.rollouts().flatMap(({ path, rows }) => rows.flatMap((row) =>
        JSON.stringify(row.row).includes(`HOST-RECORDS-CODEX-RESUME-${host.generation}-`)
          ? [{ path, start: row.start, end: row.end }] : []));
      const cause = { validImport: imported(host, sibling), warnings: rows,
        pending: rowEvidence(host, pending), pendingRole: rowEvidence(host, pendingRole),
        target: target.file, sibling: sibling.file, generation: host.generation,
        livePlugins, resumedPrompt, error: String(error), errorName: error instanceof Error ? error.name : null };
      const isolatedFailure = error instanceof DeadlineError && cause.validImport.length === 0 &&
        cause.pending.length === 0 && cause.pendingRole.length === 0 && livePlugins.length > 0 &&
        resumedPrompt.length > 0 &&
        rows.filter((row) => String(row.feedback_log_body).includes(`${prefix}${target.file} — `)).length === 1;
      assertFiles(damaged);
      for (const kept of unchanged)
        assert(readFileSync(kept.file).equals(kept.bytes), `The failing D changed ${kept.file}`);
      record(evidence, { stage: "head-failed", ...cause, isolationCausePresent: isolatedFailure });
      if (isolatedFailure) throw new Error(RED, { cause: error });
      throw error;
    }
  };

  await returnAndBack({
    relay, dir: host.dir, session: () => host.id, handle, changeBuild,
    follow: (topic) => host.follow(topic), unfollow: (topic) => host.follow(topic, true),
    interests: () => host.interests(), shown: (words, expected) => scenarios.shown(host, words, expected),
    rows: async (words) => host.shown(words).length, again,
    ...(returnsToBase ? {} : {
      boundary: async (sent) => {
        await changeBuild("head");
        for (const each of sent) await again(each, 1);
        return true;
      },
    }),
  });
  assert.equal(heads, returnsToBase ? 2 : 1);
  assertFiles(damaged);
  // The warning count is process-local. A new D process may warn once again for the same retained path.
  const final = warnings.at(-1)!;
  const finalRows = final.read();
  for (const file of final.files) assert.equal(finalRows.filter((row) =>
    String(row.feedback_log_body).includes(`envoy: skipping unreadable Codex queue history ${file} — `)).length, 1);
  await host.capture("torn-sent-upgrade-complete");
  record(evidence, { stage: "complete", headVisits: heads, order: returnsToBase ? "base-D-base-D" : "base-D",
    warnings: finalRows, follows: await host.interests(), role: role.name });
}

export async function codexTornSentUpgrade(scenarios: CodexScenarios, dir: string): Promise<void> {
  await run(scenarios, dir, false);
}

export async function codexTornSentReturnAndBack(scenarios: CodexScenarios, dir: string): Promise<void> {
  await run(scenarios, dir, true);
}
