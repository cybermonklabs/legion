import assert from "node:assert/strict";
import { Database } from "bun:sqlite";
import { randomUUID } from "node:crypto";
import {
  existsSync,
  readdirSync,
  readFileSync,
  statSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { type CodexHost, dispatchDatabase, marker } from "./host-records-codex-host";
import { inspect, type ProcessInfo, signal } from "./host-records-codex-process";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { openDispatchGate } from "./host-records-dispatch-gate";
import { aged, agedRows, command, jsonl, type Json, record, Refusal, until } from "./host-records-runtime";

const HOUR_MS = 60 * 60 * 1000;

/* Registry: host=codex, case=handled, name=queued-before-next, placement=local.
 * Mutation control: restore giftEnd's waits() on an unproved/empty queue look.
 * The first real CLI run, and the rollout, must then be B,A rather than A,B.
 */
export async function codexQueuedOrder(scenarios: CodexScenarios, dir: string): Promise<void> {
  for (const firstLook of ["empty", "unavailable"] as const) {
    const host = await scenarios.started(join(dir, firstLook));
    const a = marker(`queued-order-A-${firstLook}`);
    const b = marker(`queued-order-B-${firstLook}`);
    const eventId = randomUUID();
    let releaseMail: (() => Promise<void>) | undefined;
    const reader = queueReaderHold(host);
    try {
      host.control("after-append", "hold", eventId);
      const first = await scenarios.send(host, a, "card", {
        event_id: eventId,
        source_event_id: eventId,
        source_session: "ses_peer",
      });
      const held = await until("A's genuine queued-input save before any CLI", () => {
        const saved = host.records().find(
          (row) => row.kind === "queued-input" && row.payload.identity.eventId === eventId
        );
        if (saved === undefined) return undefined;
        const point = host.events().find(
          (row) => row.operation === "after-append" && row.recordIds?.includes(saved.id)
        );
        return point === undefined ? undefined : { saved, point };
      });
      assert.equal(held.point.identity.eventId, eventId);
      assert.equal(host.queues.of(a).length, 0, "A reached codex queue before the kill");
      assert.equal(host.shown(a).length, 0, "A reached the rollout before the kill");
      scenarios.relay.assertHeld(first.delivery);
      assertQueueEmpty(host, [a, b]);
      releaseMail = await scenarios.relay.holdMail(host.id);
      await host.kill();
      host.clearControl();

      // Only the time of this genuine saved gift changes. Its identity, digest,
      // process and record id remain the ones the real server committed.
      const before = readFileSync(host.recordsPath, "utf8");
      const after = before.split("\n").map((line) =>
        line.includes(held.saved.id) ? aged(line, 60_000) : line
      ).join("\n");
      assert.notEqual(after, before, "The queued-input save was not aged");
      writeFileSync(host.recordsPath, after);
      record(join(host.dir, "review-order.jsonl"), {
        phase: "killed-before-cli", firstLook, eventId,
        record: held.saved, boundary: held.point, ageMs: 60_000,
      });

      await host.resume();
      reader.arm();
      // Mail stays paused so the driver can put the two *real published*
      // envelopes before the host in their original stream order, without an
      // automatic redelivery racing the controlled queue-reader interruption.
      const recovered = await scenarios.relay.redeliver(first.delivery);
      const blocked = await reader.next();
      const published = await scenarios.relay.publish(host.id, b, { source_session: "ses_peer" });
      const second = await scenarios.relay.deliverDirectly(
        host.id,
        JSON.stringify(published.envelope),
        {
          subject: published.envelope.topic,
          streamId: [first.delivery.headers["Envoy-Stream-Id"]].flat()[0],
          streamSeq: published.ack.seq,
          storedAt: new Date().toISOString(),
        }
      );
      assert(recovered.at <= second.at, "B reached the host before recovered A");
      const secondPoint = await until("B's first genuine host proof identity while A's reader is held", () =>
        host.events().find((point) =>
          point.identity?.eventId === published.envelope.event_id &&
          point.identity.sender === "ses_peer" &&
          typeof point.identity.wordsDigest === "string"
        ), 5_000
      );
      scenarios.relay.assertHeld(second);
      assert.equal(host.shown(b).length, 0, "B showed while A's queue read was held");
      record(join(host.dir, "review-order.jsonl"), {
        phase: "B-waiting-behind-recovered-A", firstLook, reader: blocked,
        recovered, second, secondPoint,
        queuedInputs: host.records().filter((row) =>
          row.kind === "queued-input" &&
          [eventId, published.envelope.event_id].includes(row.payload.identity.eventId)
        ),
      });
      assert.equal(host.queues.of(a).length, 0);
      assert.equal(host.queues.of(b).length, 0, "B ran while A's queue read was held");
      assertQueueEmpty(host, [a, b]);
      host.queues.freezeNext = 1;
      reader.release(firstLook === "unavailable" ? "SIGKILL" : "SIGCONT");
      const firstRun = await until("the first actual recovered codex queue invocation", () =>
        host.queues.runs.find(({ message }) => message.includes(a) || message.includes(b))
      );
      try {
        assert(firstRun.message.includes(a), "B entered the real Codex queue before recovered A");
      } finally {
        if (firstRun.frozen) signal(firstRun.pid, "SIGCONT");
      }
      await host.queues.ended(firstRun);
      await host.queues.ended(await host.queues.next(b));
      for (const [words, delivery] of [[a, recovered], [b, second]] as const) {
        await scenarios.shown(host, words);
        await scenarios.committed(host, delivery);
        await scenarios.relay.done(delivery);
      }
      const releasedFloor = scenarios.relay.deliveries.length;
      await releaseMail();
      releaseMail = undefined;
      await scenarios.relay.settled(host.id, a, releasedFloor);
      await scenarios.relay.settled(host.id, b, releasedFloor);
      await host.idle();
      for (const delivery of [recovered, second])
        await scenarios.relay.done(await scenarios.relay.redeliver(delivery));
      await host.idle();
      const runs = host.queues.runs.filter(({ message }) => message.includes(a) || message.includes(b));
      assert.deepEqual(runs.map(({ message }) => message.includes(a) ? "A" : "B"), ["A", "B"]);
      const rows = host.shown(a).concat(host.shown(b));
      assert.equal(host.shown(a).length, 1);
      assert.equal(host.shown(b).length, 1);
      assert.equal(rows[0]!.rollout.path, rows[1]!.rollout.path);
      assert(rows[0]!.start < rows[1]!.start, "The actual rollout reversed A and B");
      record(join(host.dir, "review-order.jsonl"), {
        phase: "recovered", firstLook, reader: blocked, runs,
        rows: rows.map(({ rollout, start, text }) => ({ file: rollout.path, start, text })),
        deliveries: [recovered, second],
      });
      await host.capture("queued-A-before-B-exactly-once");
    } finally {
      reader.close();
      host.clearControl();
      await host.kill();
      await releaseMail?.();
    }
  }
}

/** Stops only the real app-server child used by codexQueueReader, before it can answer. */
function queueReaderHold(host: CodexHost): {
  arm(): void;
  next(): Promise<ProcessInfo>;
  release(name: "SIGCONT" | "SIGKILL"): void;
  close(): void;
} {
  let armed = false;
  let held: ProcessInfo | undefined;
  let stoppedAt = 0;
  const scan = (): void => {
    if (!armed || held !== undefined) return;
    for (const plugin of host.pluginProcesses()) {
      let tasks: string[];
      try { tasks = readdirSync(`/proc/${plugin.pid}/task`); }
      catch (error) {
        if (["ENOENT", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? "")) continue;
        throw error;
      }
      for (const task of tasks) {
        let children: string;
        try { children = readFileSync(`/proc/${plugin.pid}/task/${task}/children`, "utf8"); }
        catch { continue; }
        for (const child of children.trim().split(/\s+/)) {
          const found = inspect(Number(child));
          if (found?.argv[1] !== "app-server" || !found.argv.includes("--disable")) continue;
          signal(found.pid, "SIGSTOP");
          held = found;
          stoppedAt = Date.now();
          record(join(host.dir, "review-queue-reader.jsonl"), { action: "SIGSTOP", at: stoppedAt, ...found });
          return;
        }
      }
    }
  };
  const timer = setInterval(scan, 2);
  const release = (name: "SIGCONT" | "SIGKILL"): void => {
    assert(held, "No real Codex queue reader was held");
    // A normal empty read must still have time to answer, not accidentally be
    // counted as the separate ten-second unavailable-reader case.
    if (name === "SIGCONT")
      assert(Date.now() - stoppedAt < 8_000, "The empty-read hold reached the queue-read timeout");
    armed = false;
    signal(held.pid, name);
    record(join(host.dir, "review-queue-reader.jsonl"), { action: name, at: Date.now(), ...held });
  };
  return {
    arm: () => { armed = true; },
    next: () => until("the real Codex queue-reader child to stop", () => {
      scan();
      return held !== undefined && inspect(held.pid)?.state === "T" ? held : undefined;
    }, 20_000),
    release,
    close: () => {
      clearInterval(timer);
      if (held !== undefined && inspect(held.pid)?.started === held.started) signal(held.pid, "SIGCONT");
    },
  };
}

function assertQueueEmpty(host: CodexHost, words: readonly string[]): void {
  const file = readdirSync(host.codexHome).find((name) => /^queue_\d+\.sqlite$/.test(name));
  if (file === undefined) throw new Refusal("queued-recovery-order requires Codex's real queue SQLite database");
  const database = new Database(join(host.codexHome, file), { readonly: true });
  try {
    database.run("PRAGMA busy_timeout = 2000");
    const rows = database.query<{ payload_json: string }, [string]>(
      "SELECT payload_json FROM queued_items WHERE thread_id = ?"
    ).all(host.thread);
    assert(!rows.some(({ payload_json }) => words.some((word) => payload_json.includes(word))),
      "The pre-CLI/recovery boundary already has A or B in Codex's real queue");
  } finally { database.close(); }
}

/* Registry: host=codex, case=upgrade, name=attempt-two-after-72h, placement=local, base=true.
 * Requires the wired gate's accepts list and silent state. No generated legacy
 * state or completion is accepted as evidence. Mutation control: assign a
 * message-only take mark / attempt-1 line to every handled attempt at takeover;
 * the assertion requiring a second visible row must fail.
 */
export async function codexRetryAfter72h(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { base, head } = scenarios.install;
  if (base === undefined) throw new Refusal("upgrade/retry-after-72h requires --base <40-hex released commit>");
  const gate = await openDispatchGate(scenarios.rig, "local", dir);
  const host = scenarios.host(dir);
  host.reachDispatchBy(gate);
  const words = marker("old-attempt-one-then-unseen-attempt-two");
  try {
    await host.start(base);
    await scenarios.busyWithTool(host, 8);
    const first = await scenarios.send(host, words, "person");
    await scenarios.shown(host, words);
    assert.equal(host.shown(words)[0]!.route, "hook", "The released attempt did not use the real hook");
    const turns = join(host.stateDir, "turns", encodeURIComponent(host.id));
    const take = join(`${turns}.taken`, `${encodeURIComponent(first.id)}.taken`);
    await until("the released hook's actual take mark", () => existsSync(take) ? true : undefined);
    await scenarios.relay.done(first.delivery);
    await host.idle();
    await host.kill();
    ageLegacyFirst(host, first.id, first.delivery, words, take, 73 * HOUR_MS);
    await host.resume();

    await scenarios.relay.offers(host.id, "aside");
    // silent records the accept request, waits, and then destroys its socket:
    // unlike holds-accepts, opening it after the kill never forwards the take.
    gate.become("silent");
    const acceptFloor = gate.accepts.length;
    const floor = scenarios.relay.deliveries.length;
    // A real other-mode Retry has its own listener key, so the listener can
    // publish attempt two without inventing an event or aging listener state.
    const retry = await scenarios.relay.retryPerson(first.id, "aside");
    assert.equal(retry.attempt, 2, "The real Retry is not attempt two");
    assert.notEqual(retry.duplicate, true, "The listener suppressed the real other-mode Retry");
    const second = await until("the real Retry frame, with its original event and attempt", () =>
      scenarios.relay.deliveries.slice(floor).find((delivery) =>
        delivery.session === host.id && delivery.data.includes(first.id) && attemptOf(delivery) === 2
      )
    );
    await until("the released attempt-two save followed by its unforwarded accept", () =>
      readFileSync(`${turns}.json`, "utf8").includes(`${first.id}#2`) &&
      gate.accepts.slice(acceptFloor).includes(first.id) ? true : undefined
    );
    assert.equal(host.shown(words).length, 1, "The released build showed attempt two before the kill");
    scenarios.relay.assertHeld(second);
    await assertNotAccepted(scenarios, first.id, 2);
    record(join(dir, "review-retry-72h.jsonl"), {
      phase: "base-saved-attempt-two-before-accept", messageId: first.id,
      first: first.delivery, second, turns: JSON.parse(readFileSync(`${turns}.json`, "utf8")),
      take: { file: take, mtime: statSync(take).mtimeMs },
    });
    await host.kill();
    gate.become("open");
    await assertNotAccepted(scenarios, first.id, 2);
    await host.installPlugin(head, "upgrade");
    await host.resume();
    const again = await scenarios.relay.redeliver(second);
    assert.equal(again.data, second.data, "The upgrade changed the Retry's event identity");
    await scenarios.shown(host, words, 2);
    await scenarios.relay.done(again);
    await host.idle();
    const completions = host.records().filter((row) =>
      row.kind === "completion" && row.payload.identity.person?.id === first.id &&
      row.payload.identity.person?.attempt === 2
    );
    assert.equal(completions.length, 1, "Retry two has no unique genuine completion");
    assert.notEqual(completions[0]!.payload.outcome.kind, "legacy-unknown",
      "Attempt one's message-only take mark permanently hid unseen attempt two");
    await host.capture("attempt-two-visible-after-73h-upgrade");
    await host.kill();
    await host.installPlugin(head, "upgrade");
    await host.resume();
    for (const delivery of [first.delivery, second])
      await scenarios.relay.done(await scenarios.relay.redeliver(delivery));
    await host.idle();
    assert.equal(host.shown(words).length, 2, "A second upgrade showed a handled attempt again");
    record(join(dir, "review-retry-72h.jsonl"), {
      phase: "second-upgrade", messageId: first.id, completions,
      rows: host.shown(words).map(({ route, text, start, rollout }) => ({ route, text, start, file: rollout.path })),
    });
  } finally {
    await host.kill();
    gate.close();
  }
}

function attemptOf(delivery: Json): number | undefined {
  const envelope = JSON.parse(delivery.data) as Json;
  const payload = typeof envelope.payload === "string" ? JSON.parse(envelope.payload) : envelope.payload;
  return payload.delivery?.attempt;
}

async function assertNotAccepted(scenarios: CodexScenarios, message: string, attempt: number): Promise<void> {
  const rows = jsonl(await command(
    ["psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-c",
      `SELECT row_to_json(d) FROM message_deliveries d WHERE message_id = '${message.replaceAll("'", "''")}' AND attempt = ${attempt}`],
    undefined, dispatchDatabase(scenarios.rig)
  ));
  assert.equal(rows.length, 1, "Dispatch returned no unique actual attempt row");
  assert.equal(rows[0]!.accepted_at, null, "Dispatch accepted the Retry before the kill boundary");
}

function ageLegacyFirst(
  host: CodexHost, message: string, delivery: Json, words: string, take: string, ms: number
): void {
  assert(!host.active, "Legacy timestamps change only while the real host is down");
  let rows = 0;
  for (const { path } of host.rollouts()) {
    const older = agedRows(readFileSync(path, "utf8"), words, ms);
    if (older.digests.size === 0) continue;
    rows += older.digests.size;
    writeFileSync(path, older.conversation);
  }
  assert(rows > 0, "No actual attempt-one rollout line was aged");
  const stamp = statSync(take);
  utimesSync(take, new Date(stamp.atimeMs - ms), new Date(stamp.mtimeMs - ms));
  const envelope = JSON.parse(delivery.data) as Json;
  let entries = 0;
  const visit = (directory: string): void => {
    for (const entry of readdirSync(directory, { withFileTypes: true })) {
      const path = join(directory, entry.name);
      if (entry.isDirectory()) { visit(path); continue; }
      if (!entry.isFile() || (!entry.name.endsWith(".json") && !entry.name.endsWith(".ledger"))) continue;
      let state: Json;
      try { state = JSON.parse(readFileSync(path, "utf8")) as Json; } catch { continue; }
      if (!Array.isArray(state.ledger)) continue;
      let changed = false;
      for (const held of state.ledger as Json[]) {
        if (held.event_id !== envelope.event_id &&
          (envelope.dedupe_key === undefined || held.dedupe_key !== envelope.dedupe_key)) continue;
        assert.equal(typeof held.at, "number");
        held.at -= ms;
        entries++;
        changed = true;
      }
      if (changed) writeFileSync(path, JSON.stringify(state));
    }
  };
  visit(host.stateDir);
  record(join(host.dir, "review-retry-72h.jsonl"), {
    phase: "aged-only-legacy-first", messageId: message, ageMs: ms, rows, ledgerEntries: entries,
    changed: ["matching rollout timestamps", "message take-mark mtime/atime", "matching legacy ledger at"],
  });
}
