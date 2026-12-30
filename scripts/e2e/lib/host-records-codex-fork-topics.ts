import assert from "node:assert/strict";
import { Database } from "bun:sqlite";
import { spawnSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import {
  createServer,
  type ClientRequest,
  type IncomingMessage,
  request as requestTo,
  type Server,
  type ServerResponse,
} from "node:http";
import type { AddressInfo } from "node:net";
import { join } from "node:path";
import { type CodexHost, marker } from "./host-records-codex-host";
import { inspect, type ProcessInfo } from "./host-records-codex-process";
import type { Rollout } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { registeredProcess } from "./host-records-host";
import { endHost, type Json, jsonl, present, record, Refusal, until } from "./host-records-runtime";

type Topics = { a: string; b: string; c: string };
type Registration = {
  at: number;
  session: string;
  requested: string[];
  saved: string[];
  followRecords: Json[];
  committed: string[];
  recordBytes: number;
  held: boolean;
  forwarded: boolean;
  status?: number;
};
type TopicPost = { topic: string; words: string; sequence: number };

const canonical = (topic: string): string =>
  topic.startsWith("notifications.") ? topic : `notifications.${topic}`;

function ownFollows(host: CodexHost, session = host.id): {
  topics: string[];
  rows: Json[];
  committed: string[];
  bytes: number;
} {
  const raw = present(join(host.stateDir, "codex-host-records", `${session}.jsonl`));
  const rows = jsonl(raw).filter(
    (row) => row.sessionId === session && row.kind === "follow-change"
  );
  let topics = new Set<string>();
  for (const { payload } of rows) {
    if (payload.operation === "replace") topics = new Set((payload.topics ?? []).map(canonical));
    else if (payload.operation === "change") {
      for (const topic of payload.removed?.topics ?? []) topics.delete(canonical(topic));
      for (const topic of payload.added?.topics ?? []) topics.add(canonical(topic));
    }
    else if (payload.operation === "follow") topics.add(canonical(payload.topic));
    else if (payload.operation === "unfollow") topics.delete(canonical(payload.topic));
    else assert.fail(`Unknown follow record operation: ${JSON.stringify(payload)}`);
  }
  const ids = new Set(rows.map(({ id }) => id));
  const committed = jsonl(present(join(host.proofDir, "events.jsonl")))
    .filter(
      (event) => event.operation === "after-append" && event.binding?.sessionId === session
    )
    .flatMap((event) => event.recordIds ?? [])
    .filter((id: string) => ids.has(id));
  return { topics: [...topics].sort(), rows, committed, bytes: Buffer.byteLength(raw) };
}

let nextListenerGateOctet = 1;
class RegistrationGate {
  readonly attempts: Registration[] = [];
  private watch?: { host: CodexHost; source: string; hold: boolean };
  private readonly pending = new Set<ServerResponse>();
  private readonly onward = new Set<ClientRequest>();
  private readonly server: Server;
  private failure?: unknown;
  private address = "";
  private constructor(readonly target: string, readonly evidence: string) {
    this.server = createServer((request, answer) => {
      void this.take(request, answer).catch((error: unknown) => {
        this.failure = error;
        record(this.evidence, { at: Date.now(), kind: "gate-error", error: String(error) });
        answer.destroy(error instanceof Error ? error : undefined);
      });
    });
  }
  static async open(target: string, evidence: string): Promise<RegistrationGate> {
    const gate = new RegistrationGate(target, evidence);
    const ready = Promise.withResolvers<void>();
    gate.server.once("error", ready.reject);
    nextListenerGateOctet += 1;
    assert(nextListenerGateOctet <= 32, "The stack names no further address for a route to the listener");
    const host = `127.0.0.${nextListenerGateOctet}`;
    const port = Number(new URL(target).port);
    gate.server.listen(port, host, ready.resolve);
    await ready.promise;
    gate.server.unref();
    gate.address = `http://${host}:${(gate.server.address() as AddressInfo).port}`;
    return gate;
  }
  route(host: CodexHost): void {
    const path = join(host.home, ".config", "legion", "envoy.json");
    const config = JSON.parse(readFileSync(path, "utf8")) as Json;
    assert.equal(config.envoy.url, this.target, "The gate would replace an unexpected listener");
    config.envoy.url = this.address;
    writeFileSync(path, JSON.stringify(config), { mode: 0o600 });
  }
  arm(host: CodexHost, hold: boolean): number {
    this.watch = { host, source: host.id, hold };
    return this.attempts.length;
  }
  disarm(): void {
    this.watch = undefined;
  }
  discardHeld(): void {
    for (const answer of this.pending) answer.destroy();
    this.pending.clear();
  }
  first(since: number, session: string): Promise<Registration> {
    return until("the fork's first real listener registration request", () => {
      if (this.failure !== undefined) throw this.failure;
      return this.attempts.slice(since).find((attempt) => attempt.session === session);
    }, 90_000);
  }
  assertNoRegistration(since: number, session: string): void {
    if (this.failure !== undefined) throw this.failure;
    assert.equal(this.attempts.slice(since).filter((attempt) => attempt.session === session).length,
      0, "The fork sent a registration before its own list save had completed");
  }
  close(): void {
    this.discardHeld();
    for (const request of this.onward) request.destroy();
    this.server.closeAllConnections();
    this.server.close();
  }
  private async take(request: IncomingMessage, answer: ServerResponse): Promise<void> {
    const target = new URL(request.url ?? "/", this.target);
    assert.equal(target.origin, new URL(this.target).origin);
    const chunks: Buffer[] = [];
    try {
      for await (const chunk of request) chunks.push(Buffer.from(chunk));
    } catch {
      return;
    }
    const body = Buffer.concat(chunks);
    let attempt: Registration | undefined;
    const watch = this.watch;
    if (watch && request.method === "POST" && target.pathname === "/v1/interests/subscribe") {
      const sent = JSON.parse(body.toString("utf8")) as Json;
      if (typeof sent.session_id === "string" && sent.session_id !== watch.source) {
        const saved = ownFollows(watch.host, sent.session_id);
        attempt = {
          at: Date.now(),
          session: sent.session_id,
          requested: (sent.topics as string[]).map(canonical).sort(),
          saved: saved.topics,
          followRecords: saved.rows,
          committed: saved.committed,
          recordBytes: saved.bytes,
          held: watch.hold,
          forwarded: false,
        };
        this.attempts.push(attempt);
        record(this.evidence, { kind: "registration-arrived", ...attempt });
        if (watch.hold) {
          this.pending.add(answer);
          answer.once("close", () => this.pending.delete(answer));
          return;
        }
      }
    }
    if (answer.destroyed) return;
    if (attempt) attempt.forwarded = true;
    const forwarded = attempt;
    const onward = requestTo(target, {
      method: request.method,
      headers: { ...request.headers, host: target.host, "content-length": body.length },
    }, (response) => {
      if (forwarded) {
        forwarded.status = response.statusCode;
        record(this.evidence, { kind: "registration-forwarded", ...forwarded });
      }
      response.on("error", (error) => answer.destroy(error));
      if (answer.destroyed) response.destroy();
      else {
        answer.writeHead(response.statusCode ?? 502, response.headers);
        response.pipe(answer);
      }
    });
    this.onward.add(onward);
    onward.once("close", () => this.onward.delete(onward));
    onward.on("error", (error) => {
      record(this.evidence, { at: Date.now(), kind: "onward-error", path: target.pathname, error: String(error) });
      answer.destroy(error);
    });
    answer.once("close", () => onward.destroy());
    onward.end(body);
  }
}

function processAt(host: CodexHost): ProcessInfo {
  const process = inspect(host.engine());
  assert(process, "The real Codex engine ended before the process comparison");
  return process;
}

function sameProcess(before: ProcessInfo, host: CodexHost, step: string): ProcessInfo {
  const after = processAt(host);
  assert.deepEqual([after.pid, after.started], [before.pid, before.started],
    `${step} launched another Codex process instead of changing the live thread`);
  return after;
}

function lineage(host: CodexHost, source: string, child: Rollout): Json {
  assert.notEqual(child.thread, source, "The fork kept its source's thread id");
  assert.equal(child.meta.forked_from_id, source, "The real rollout names another fork source");
  assert(child.base, "The Codex fork has no genuine history_base");
  const ancestor = host.allRollouts().find((each) => each.rolloutId === child.base!.thread_id);
  assert(ancestor && ancestor.thread === source,
    "The fork history_base names no rollout of its real source");
  assert(Number.isInteger(child.base.end_byte_offset) && child.base.end_byte_offset > 0 &&
    child.base.end_byte_offset <= ancestor.size, "The history_base has no valid source byte bound");
  assert(Number.isInteger(child.base.end_ordinal_exclusive) &&
    child.base.end_ordinal_exclusive > 0, "The history_base has no valid ordinal bound");
  return { source, child: child.thread, childPath: child.path, ancestorPath: ancestor.path,
    historyBase: child.base, forkedFrom: child.meta.forked_from_id };
}

function prepareTerminal(host: CodexHost): void {
  assert(!host.active, "The native fork's terminal preconditions require a stopped host");
  const git = spawnSync("git", ["-C", host.cwd, "rev-parse", "--is-inside-work-tree"], {
    env: host.env(), encoding: "utf8", timeout: 5_000,
  });
  assert(!git.error, `Git could not check the native fork's working directory: ${git.error}`);
  assert(git.status === 0 || git.status === 128,
    `Git could not classify the native fork's working directory: ${git.stderr}`);
  if (git.status === 128)
    assert(git.stderr.includes("not a git repository"),
      `Git failed for a reason other than a non-repository directory: ${git.stderr}`);
  else
    assert.notEqual(git.stdout.trim(), "true",
      "The native /fork working directory is inside a Git worktree and would open a picker");
  record(join(host.dir, "fork-topics.jsonl"), {
    at: Date.now(), step: "terminal-preconditions", cwd: host.cwd,
    gitStatus: git.status, insideWorktree: git.stdout.trim(), gitStderr: git.stderr,
  });
}

function unloadThreadsAfter(host: CodexHost, seconds: number): void {
  assert(!host.active, "The thread-unload setting changes only while the host is down");
  const path = join(host.codexHome, "config.toml");
  const config = readFileSync(path, "utf8").replace(/^thread_unload_delay_secs\s*=.*\n/m, "");
  writeFileSync(path, `thread_unload_delay_secs = ${seconds}\n${config}`, { mode: 0o600 });
  record(join(host.dir, "fork-topics.jsonl"), {
    at: Date.now(), step: "thread-unload-setting", seconds,
  });
}

async function toolsAfterThreadUnload(
  host: CodexHost,
  thread: string,
  previousServers: readonly ProcessInfo[],
  previousRegistration: string
): Promise<void> {
  assert(previousServers.length > 0, "No real old plugin process was captured before /new");
  const line = `thread ${thread} has no subscribers and is idle; shutting down`;
  const log = await until("the previous Codex thread to start its real native unload", () => {
    const file = readdirSync(host.codexHome).find((name) => /^logs_\d+\.sqlite$/.test(name));
    if (file === undefined) return undefined;
    const database = new Database(join(host.codexHome, file), { readonly: true });
    try {
      database.run("PRAGMA busy_timeout = 2000");
      const rows = database.query<Json, [string]>(
        "SELECT id FROM logs WHERE feedback_log_body = ?"
      ).all(line);
      return rows.length > 0 ? rows : undefined;
    } finally {
      database.close();
    }
  }, 120_000);
  await until("every plugin server from before /new to actually exit", () =>
    previousServers.every(({ pid, started }) => inspect(pid)?.started !== started)
      ? true : undefined, 120_000);
  const engine = await until("the live Codex engine after the old plugin servers exited", () => {
    const plugin = host.pluginProcesses()[0];
    return plugin === undefined ? undefined : inspect(plugin.parent);
  }, 120_000);
  const directory = join(host.stateDir, "codex-servers", String(engine.pid));
  const owner = await until("the new thread's real tool server to own the session", () => {
    if (!existsSync(directory)) return undefined;
    const entries = readdirSync(directory).filter((name) => /^\d+\.json$/.test(name))
      .flatMap((name) => {
        const raw = present(join(directory, name));
        if (!raw) return [];
        const entry = JSON.parse(raw) as Json;
        const pid = Number(entry.pid);
        const running = inspect(pid);
        if (running === undefined ||
          (entry.started !== null && entry.started !== running.started)) return [];
        return [{ seq: Number.parseInt(name), pid, started: entry.started, running }];
      }).sort((left, right) => left.seq - right.seq);
    const first = entries[0];
    if (!first || existsSync(join(directory, `${first.seq}.${first.pid}.stopping`))) return undefined;
    return host.pluginProcesses().some((plugin) => plugin.pid === first.pid) ? first : undefined;
  }, 120_000);
  await host.awaitRegistered(previousRegistration);
  record(join(host.dir, "fork-topics.jsonl"), {
    at: Date.now(), step: "new-thread-tools-own-session-after-real-unload",
    previousThread: thread, previousServers, unloadRows: log, owner,
  });
}

async function heldForkListAppend(
  host: CodexHost,
  gate: RegistrationGate,
  since: number,
  topics: Topics
): Promise<void> {
  let cursor = 0;
  for (let batch = 0; batch < 12; batch++) {
    const boundary = await until("the fork's own real append to reach the held boundary", () => {
      gate.assertNoRegistration(since, host.id);
      const events = host.events();
      const index = events.findIndex((event, at) => at >= cursor && event.operation === "append");
      if (index < 0) return undefined;
      const appending = events[index]!;
      const appended = events.slice(index + 1).find((event) => event.operation === "after-append" &&
        JSON.stringify(event.recordIds) === JSON.stringify(appending.recordIds));
      return { appending, appended, index };
    }, 90_000);
    const { appending } = boundary;
    cursor = boundary.index + 1;
    if (boundary.appended !== undefined) {
      const saved = ownFollows(host);
      const newest = saved.rows.at(-1);
      if (saved.topics.includes(topics.b) && !saved.topics.includes(topics.a) &&
        newest && boundary.appended.recordIds?.includes(newest.id))
        throw new Refusal("The fixture missed the fork's own B-list append hold");
      continue;
    }
    gate.assertNoRegistration(since, host.id);
    const beganHolding = Date.now();
    await until("the real append to stay blocked before any registration request", () => {
      gate.assertNoRegistration(since, host.id);
      assert(inspect(appending.pid), "The plugin ended instead of waiting at its append");
      return Date.now() - beganHolding >= 5_000 ? true : undefined;
    }, 10_000);
    record(join(host.dir, "fork-topics.jsonl"), {
      at: Date.now(), step: "real-fork-append-held-with-no-registration",
      appending, observationMs: Date.now() - beganHolding,
      registrationRequests: gate.attempts.slice(since),
    });
    host.control("after-append");
    const appended = await until("the same append to finish its durable write but not return", () => {
      gate.assertNoRegistration(since, host.id);
      return host.events().slice(cursor).find((event) => event.operation === "after-append" &&
        JSON.stringify(event.recordIds) === JSON.stringify(appending.recordIds));
    }, 90_000);
    const saved = ownFollows(host);
    const newest = saved.rows.at(-1);
    if (saved.topics.includes(topics.b) && !saved.topics.includes(topics.a) &&
      newest && appended.recordIds?.includes(newest.id)) {
      const began = Date.now();
      await until("the B-list append to stay held without any registration request", () => {
        gate.assertNoRegistration(since, host.id);
        assert(inspect(appended.pid),
          "The append's actual plugin process ended during the save-order observation");
        return Date.now() - began >= 5_000 ? true : undefined;
      }, 10_000);
      record(join(host.dir, "fork-topics.jsonl"), {
        at: Date.now(), step: "own-B-list-append-held-before-registration",
        appending, appended, saved, observationMs: Date.now() - began,
        registrationRequests: gate.attempts.slice(since),
      });
      return;
    }
    host.control("append");
  }
  assert.fail("No held fork-owned B-list append was reached within twelve real append batches");
}

async function nativeFork(host: CodexHost): Promise<{ source: string; child: Rollout; engine: ProcessInfo }> {
  await host.idle();
  const source = host.id;
  const engine = processAt(host);
  const known = new Set(host.allRollouts().map(({ thread }) => thread));
  await host.type("/fork");
  await until("the native fork to attach its child without another process", async () =>
    (await host.screen()).includes("Fork created. You can continue here.") ? true : undefined,
    90_000);
  const child = await until("the native /fork to materialize its own reference-backed rollout", () =>
    host.allRollouts().find((each) => !known.has(each.thread) &&
      each.meta.thread_source !== "thread_title" && each.meta.forked_from_id === source), 90_000);
  const from = lineage(host, source, child);
  host.thread = child.thread;
  sameProcess(engine, host, "The native /fork");
  record(join(host.dir, "fork-topics.jsonl"), {
    at: Date.now(), step: "native-fork-created", ...from, engine,
  });
  return { source, child, engine };
}

function assertSavedBeforeRegistration(attempt: Registration, topics: Topics): void {
  assert(attempt.saved.includes(topics.b),
    "The same-process fork registered before saving B in its own record");
  assert(!attempt.saved.includes(topics.a), "The fork saved an ended topic A");
  assert(attempt.requested.includes(topics.b), "The fork's first registration omitted B");
  assert(!attempt.requested.includes(topics.a), "The fork registered the ended topic A");
  assert(attempt.followRecords.some((row) => attempt.committed.includes(row.id)),
    "No fork-owned follow record had completed its durable append before registration");
  const last = attempt.followRecords.at(-1);
  assert(last && attempt.committed.includes(last.id),
    "The fork's newest follow record had not completed its durable append before registration");
}

async function topicRound(
  scenarios: CodexScenarios,
  host: CodexHost,
  topics: readonly string[],
  expected: readonly string[],
  label: string
): Promise<string> {
  const { relay } = scenarios;
  const since = relay.deliveries.length;
  const posts: TopicPost[] = [];
  for (const [index, topic] of topics.entries()) {
    const words = marker(`${label}-topic-${index}`);
    const { ack } = await relay.publish(host.id, words, {}, topic);
    posts.push({ topic, words, sequence: ack.seq });
  }
  record(join(host.dir, "fork-topics.jsonl"), {
    at: Date.now(), step: "topics-published", label, session: host.id, expected, posts,
  });
  for (const post of posts.filter(({ topic }) => expected.includes(topic))) {
    await scenarios.shown(host, post.words);
    const delivery = await relay.settled(host.id, post.words, since);
    assert.equal([delivery.headers["Envoy-Subject"]].flat()[0], post.topic,
      "The fork's post arrived by another address instead of the followed topic");
    const completion = await scenarios.committed(host, delivery);
    relay.assertRecordedFirst(delivery, completion.id);
  }
  const barrier = await scenarios.handled(host, marker(`${label}-direct-barrier`));
  const sequence = Number([barrier.delivery.headers["Envoy-Stream-Seq"]].flat()[0]);
  assert(posts.every((post) => sequence > post.sequence),
    "The real direct-mail barrier did not follow every topic post in the stream");
  await Bun.sleep(2_000);
  const interests = await until(`${label}: the expected listener follows after any server handover`,
    async () => {
      const current = (await host.interests()).map(canonical);
      return expected.every((topic) => current.includes(topic)) ? current : undefined;
    });
  for (const { topic, words } of posts) {
    const want = expected.includes(topic) ? 1 : 0;
    assert.equal(host.shown(words).length, want, `${label}: ${topic} showed other than ${want} times`);
    assert.equal(interests.includes(topic), want === 1, `${label}: wrong listener follow for ${topic}`);
    const frames = relay.deliveries.slice(since).filter(
      (delivery) => delivery.session === host.id && delivery.data.includes(words)
    );
    if (want === 0) assert.equal(frames.length, 0, `${label}: an unfollowed topic reached the fork`);
  }
  record(join(host.dir, "fork-topics.jsonl"), {
    at: Date.now(), step: "topic-round", label, session: host.id, expected, interests, posts,
    barrier: { words: barrier.words, sequence },
  });
  await host.capture(label);
  return barrier.words;
}

function teamTopics(): Topics {
  const run = randomUUID();
  return { a: `notifications.team.host-records-fork-a-${run}`,
    b: `notifications.team.host-records-fork-b-${run}`,
    c: `notifications.team.host-records-other-session-${run}` };
}

async function prepareSource(
  scenarios: CodexScenarios, host: CodexHost, topics: Topics
): Promise<string> {
  prepareTerminal(host);
  unloadThreadsAfter(host, 600);
  await host.start();
  for (const topic of [topics.a, topics.b]) await host.follow(topic);
  await host.follow(topics.a, true);
  const saved = await until("the source's saved current list without ended A", () => {
    const own = ownFollows(host);
    return own.topics.includes(topics.b) && !own.topics.includes(topics.a) ? own : undefined;
  });
  record(join(host.dir, "fork-topics.jsonl"), {
    at: Date.now(), step: "source-followed-A-and-B-then-ended-A", session: host.id,
    topics, saved: saved.topics, followRecords: saved.rows,
  });
  return topicRound(scenarios, host,
    [topics.a, topics.b], [topics.b], "source-before-fork");
}

async function nativeResume(
  host: CodexHost, thread: string, anchor: string, leaving: string,
  beforePrompt?: () => Promise<void>
): Promise<void> {
  await host.idle();
  const engine = processAt(host);
  const before = host.id;
  assert((await host.screen()).includes(leaving),
    "The conversation being left does not show its unique latest direct-mail anchor");
  const prompt = marker("after-native-resume");
  const captureResume = async (step: string, failure?: string): Promise<void> => {
    const label = `${step}-${prompt}`;
    try {
      const listenerView = async (session: string, view: "registration" | "interests"): Promise<Json> => {
        const path = view === "registration"
          ? `/v1/registry/${session}?view=registration`
          : `/v1/interests/${session}`;
        try {
          const answer = await fetch(`${host.rig.listener}${path}`, {
            signal: AbortSignal.timeout(3_000),
          });
          if (!answer.ok) return { status: answer.status };
          const body = await answer.json() as Json;
          return view === "registration"
            ? { status: answer.status, client_instance_id: body.client_instance_id ?? null }
            : { status: answer.status, topics: body.topics ?? null };
        } catch (error) {
          return { error: String(error) };
        }
      };
      const sessionFile = join(host.stateDir, "codex-sessions", `${engine.pid}.json`);
      const sessionRaw = present(sessionFile);
      const session = sessionRaw === "" ? undefined : JSON.parse(sessionRaw) as Json;
      const [leftRegistration, resumedRegistration, leftInterests, resumedInterests] = await Promise.all([
        listenerView(before, "registration"),
        listenerView(thread, "registration"),
        listenerView(before, "interests"),
        listenerView(thread, "interests"),
      ]);
      record(join(host.dir, "fork-topics.jsonl"), {
        at: Date.now(), step, capture: label, before, thread, prompt, engine: inspect(engine.pid) ?? null,
        originalEngine: engine,
        ...(failure === undefined ? {} : { failure }),
        sessionRecord: session === undefined ? null : {
          session_id: session.session_id, source: session.source, transcript_path: session.transcript_path,
        },
        handoff: present(join(host.stateDir, "sessions", String(engine.pid), "session-id")).trim(),
        registrations: {
          left: { session: before, ...leftRegistration, interests: leftInterests },
          resumed: { session: thread, ...resumedRegistration, interests: resumedInterests },
        },
        ownRollouts: host.allRollouts().filter((each) => each.thread === thread).map((each) => ({
          thread: each.thread, rolloutId: each.rolloutId, path: each.path, size: each.size,
        })),
      });
      await host.capture(label);
    } catch (diagnosticError) {
      record(join(host.dir, "fork-topics.jsonl"), {
        at: Date.now(), step: "native-resume-diagnostic-failed", capture: label,
        ...(failure === undefined ? {} : { failure }), diagnosticError: String(diagnosticError),
      });
    }
  };
  await captureResume("before-native-resume");
  await host.type(`/resume ${thread}`);
  await until("the native resume to replace the leaving conversation with the requested one",
    async () => {
      const screen = await host.screen();
      return screen.includes(anchor) && !screen.includes(leaving) ? true : undefined;
    }, 60_000);
  host.thread = thread;
  if (beforePrompt) {
    await beforePrompt();
    await captureResume("native-resume-mail-stored-before-first-prompt");
  }
  await host.prompt(prompt);
  await captureResume("native-resume-before-registration");
  try {
    await host.awaitRegistered();
  } catch (error) {
    await captureResume("native-resume-registration-failed", String(error)).catch(() => undefined);
    throw error;
  }
  await captureResume("native-resume-registered");
  sameProcess(engine, host, "The native /resume");
  record(join(host.dir, "fork-topics.jsonl"), {
    at: Date.now(), step: "native-resume", before, thread, anchor, leaving, engine,
  });
}

async function newAndOtherSession(
  scenarios: CodexScenarios,
  host: CodexHost,
  topics: Topics,
  fork: string,
  forkAnchor: string
): Promise<void> {
  const engine = processAt(host);
  const previousServers = host.pluginProcesses();
  const previousRegistration = await registeredProcess(host.rig.listener, host.id);
  assert(previousRegistration, "The fork had no real listener registration before /new");
  const fresh = await host.newSession();
  sameProcess(engine, host, "The native /new");
  assert.notEqual(fresh, fork);
  await topicRound(scenarios, host, [topics.a, topics.b], [], "new-keeps-neither-topic");
  await toolsAfterThreadUnload(host, fork, previousServers, previousRegistration);
  await host.follow(topics.c);
  const otherAnchor = await topicRound(scenarios, host,
    [topics.a, topics.b, topics.c], [topics.c], "new-session-has-only-its-own-C");
  const freshServers = host.pluginProcesses();
  const freshRegistration = await registeredProcess(scenarios.rig.listener, host.id);
  assert(freshRegistration, "The other session had no listener registration before its native resume");
  await nativeResume(host, fork, forkAnchor, otherAnchor);
  await toolsAfterThreadUnload(host, fresh, freshServers, freshRegistration);
  const forkLatest = await topicRound(scenarios, host,
    [topics.a, topics.b, topics.c], [topics.b], "resumed-fork-gets-own-B-not-C");
  await nativeResume(host, fresh, otherAnchor, forkLatest);
  await topicRound(scenarios, host,
    [topics.a, topics.b, topics.c], [topics.c], "resumed-other-session-gets-own-C-not-B");
}

type ResumePost = { words: string; topic?: string; sequence: number; eventId: string; floor: number };

function shownInThread(host: CodexHost, thread: string, words: string): Json[] {
  const previous = host.thread;
  try {
    host.thread = thread;
    return host.shown(words).map((row) => ({
      path: row.rollout.path, start: row.start, end: row.end, text: row.text,
    }));
  } finally {
    host.thread = previous;
  }
}

async function mailBeforeResumePrompt(
  scenarios: CodexScenarios, host: CodexHost, left: string, topic?: string
): Promise<ResumePost[]> {
  const posts: ResumePost[] = [];
  for (const route of topic === undefined ? [undefined] : [undefined, topic]) {
    const words = marker(route === undefined ? "source-direct-before-resume-prompt" : "source-B-before-resume-prompt");
    const floor = scenarios.relay.deliveries.length;
    const { ack, envelope } = await scenarios.relay.publish(host.id, words, {}, route);
    posts.push({ words, ...(route === undefined ? {} : { topic: route }),
      sequence: ack.seq, eventId: envelope.event_id, floor });
  }
  const observedAt = Date.now();
  await Bun.sleep(15_000);
  for (const post of posts) {
    assert.equal(shownInThread(host, host.id, post.words).length, 0,
      "The resumed source read its waiting mail before the first human prompt");
    assert.equal(shownInThread(host, left, post.words).length, 0,
      "Mail for the resumed source appeared in the thread that was left");
  }
  record(join(host.dir, "fork-topics.jsonl"), {
    at: Date.now(), step: "source-mail-stored-before-resume-prompt", source: host.id, left,
    posts, observationMs: Date.now() - observedAt,
    sourceRows: posts.map((post) => shownInThread(host, host.id, post.words)),
    leftRows: posts.map((post) => shownInThread(host, left, post.words)),
  });
  return posts;
}

async function assertResumeMail(
  scenarios: CodexScenarios, host: CodexHost, left: string, posts: ResumePost[]
): Promise<void> {
  for (const post of posts) {
    await scenarios.shown(host, post.words);
    const delivery = await scenarios.relay.settled(host.id, post.words, post.floor);
    assert.equal([delivery.headers["Envoy-Subject"]].flat()[0],
      post.topic ?? `notifications.agent.${host.id}`, "The waiting resume post used the wrong route");
    const completion = await scenarios.committed(host, delivery);
    scenarios.relay.assertRecordedFirst(delivery, completion.id);
    await host.idle();
    assert.equal(shownInThread(host, host.id, post.words).length, 1,
      "The resumed source did not show its pre-prompt mail once");
    assert.equal(shownInThread(host, left, post.words).length, 0,
      "The thread that was left showed mail addressed to the resumed source");
  }
  record(join(host.dir, "fork-topics.jsonl"), {
    at: Date.now(), step: "pre-prompt-mail-shown-on-source-only", source: host.id, left, posts,
    sourceRows: posts.map((post) => shownInThread(host, host.id, post.words)),
    leftRows: posts.map((post) => shownInThread(host, left, post.words)),
  });
}

export async function codexLoadedForkResume(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = scenarios.host(dir);
  let failed = true;
  try {
    const topics = teamTopics();
    const sourceAnchor = await prepareSource(scenarios, host, topics);
    const { source, child, engine } = await nativeFork(host);
    await host.prompt(marker("first-prompt-in-loaded-fork"));
    await host.awaitRegistered();
    sameProcess(engine, host, "The loaded fork's first prompt");
    await topicRound(scenarios, host,
      [topics.a, topics.b], [topics.b], "loaded-fork-keeps-B-not-ended-A");
    await host.follow(topics.b, true);
    await host.follow(topics.c);
    const forkAnchor = await topicRound(scenarios, host,
      [topics.a, topics.b, topics.c], [topics.c], "loaded-fork-now-has-only-C");
    let pending: ResumePost[] = [];
    await nativeResume(host, source, sourceAnchor, forkAnchor, async () => {
      pending = await mailBeforeResumePrompt(scenarios, host, child.thread, topics.b);
    });
    await assertResumeMail(scenarios, host, child.thread, pending);
    await topicRound(scenarios, host,
      [topics.a, topics.b, topics.c], [topics.b], "loaded-resume-source-keeps-own-B-not-A-or-C");
    record(join(host.dir, "fork-topics.jsonl"), {
      at: Date.now(), step: "loaded-fork-resume-complete", source, child: child.thread,
      engine: processAt(host), topics,
    });
    failed = false;
  } finally {
    await endHost(host, failed);
  }
}

export async function codexLoadedNewResume(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = scenarios.host(dir);
  let failed = true;
  try {
    prepareTerminal(host);
    unloadThreadsAfter(host, 600);
    await host.start();
    const source = host.id;
    const engine = processAt(host);
    const original = await scenarios.handled(host, marker("before-loaded-new-resume"));
    const fresh = await host.newSession();
    sameProcess(engine, host, "The loaded /new");
    const leaving = await scenarios.handled(host, marker("fresh-before-loaded-resume"));
    let pending: ResumePost[] = [];
    await nativeResume(host, source, original.words, leaving.words, async () => {
      pending = await mailBeforeResumePrompt(scenarios, host, fresh);
    });
    await assertResumeMail(scenarios, host, fresh, pending);
    const direct = await scenarios.handled(host, marker("direct-after-loaded-new-resume"));
    sameProcess(engine, host, "The resumed source's direct mail");
    await scenarios.repeated(host, direct);
    record(join(host.dir, "fork-topics.jsonl"), {
      at: Date.now(), step: "loaded-new-resume-complete", source, fresh,
      engine: processAt(host), direct: direct.id,
      rows: host.shown(direct.words).map((row) => ({
        path: row.rollout.path, start: row.start, end: row.end, text: row.text,
      })),
    });
    failed = false;
  } finally {
    await endHost(host, failed);
  }
}

export async function codexForkTopics(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = scenarios.host(dir);
  host.requireProofHook();
  const gate = await RegistrationGate.open(scenarios.rig.listener, join(dir, "registration-gate.jsonl"));
  let failed = true;
  try {
    gate.route(host);
    const topics = teamTopics();
    const sourceAnchor = await prepareSource(scenarios, host, topics);
    const since = gate.arm(host, false);
    const { source, child, engine } = await nativeFork(host);
    await host.prompt(marker("first-prompt-in-real-fork"));
    await host.awaitRegistered();
    sameProcess(engine, host, "The fork's first prompt");
    const registration = await gate.first(since, child.thread);
    gate.disarm();
    const forkAnchor = await topicRound(scenarios, host,
      [topics.a, topics.b], [topics.b], "fork-keeps-B-not-ended-A");
    assertSavedBeforeRegistration(registration, topics);
    await nativeResume(host, source, sourceAnchor, forkAnchor);
    const sourceLatest = await topicRound(scenarios, host,
      [topics.a, topics.b], [topics.b], "resumed-original-source-retains-own-B-not-ended-A");
    await nativeResume(host, child.thread, forkAnchor, sourceLatest);
    await topicRound(scenarios, host,
      [topics.a, topics.b], [topics.b], "returned-fork-still-has-own-B");
    await host.kill();
    await scenarios.relay.deleteInterestRow(host.id);
    assert.equal((await host.interests()).length, 0,
      "The listener still holds a fallback list before the fork restart");
    unloadThreadsAfter(host, 5);
    await host.resume();
    const anchor = await topicRound(scenarios, host,
      [topics.a, topics.b], [topics.b], "restarted-fork-retains-own-B");
    await newAndOtherSession(scenarios, host, topics, child.thread, anchor);
    failed = false;
  } finally {
    try { await endHost(host, failed); }
    finally { gate.close(); }
  }
}

export async function codexForkTopicsSaveBeforeRegister(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const host = scenarios.host(dir);
  host.requireProofHook();
  const gate = await RegistrationGate.open(scenarios.rig.listener, join(dir, "registration-gate.jsonl"));
  let failed = true;
  try {
    gate.route(host);
    const topics = teamTopics();
    await prepareSource(scenarios, host, topics);
    const since = gate.arm(host, true);
    const { child, engine } = await nativeFork(host);
    host.control("append");
    await host.type(marker("first-prompt-before-fork-registration"));
    await heldForkListAppend(host, gate, since, topics);
    host.clearControl();
    const first = await gate.first(since, child.thread);
    assert.equal(first.held, true);
    assert.equal(first.forwarded, false, "The gate already registered the fork");
    assertSavedBeforeRegistration(first, topics);
    const stillRunning = inspect(engine.pid);
    assert.equal(stillRunning?.started, engine.started, "The fork replaced its real Codex process");
    await host.kill();
    const attempts = gate.attempts.slice(since).filter(({ session }) => session === child.thread);
    assert(attempts.length > 0 && attempts.every(({ forwarded }) => !forwarded),
      "A fork registration reached the listener before the kill");
    gate.disarm();
    gate.discardHeld();
    const registered = await fetch(`${scenarios.rig.listener}/v1/registry/${child.thread}`, {
      signal: AbortSignal.timeout(5_000),
    });
    assert.equal(registered.status, 404, "The supposedly unregistered fork was already registered");
    const savedAfterKill = ownFollows(host);
    assert(savedAfterKill.topics.includes(topics.b) && !savedAfterKill.topics.includes(topics.a),
      "The killed fork lost its saved own list");
    await scenarios.relay.deleteInterestRow(host.id);
    assert.equal((await host.interests()).length, 0,
      "The held fork has listener follows that could hide a missing save");
    record(join(dir, "fork-topics.jsonl"), {
      at: Date.now(), step: "killed-with-first-registration-unforwarded",
      session: child.thread, first, savedAfterKill,
    });
    await host.resume();
    await topicRound(scenarios, host,
      [topics.a, topics.b], [topics.b], "kill-before-registration-still-restores-B");
    failed = false;
  } finally {
    try { await endHost(host, failed); }
    finally {
      host.clearControl();
      gate.close();
    }
  }
}

export async function codexForkTopicsNewProcess(scenarios: CodexScenarios, dir: string): Promise<void> {
  const source = scenarios.host(join(dir, "source"));
  const topics = teamTopics();
  let fork: CodexHost | undefined;
  let failed = true;
  try {
    await prepareSource(scenarios, source, topics);
    const sourceEngine = processAt(source);
    fork = scenarios.host(join(dir, "fork-in-another-process"), "no-daemon", source);
    await fork.fork(source.id);
    const [child] = fork.rollouts();
    assert(child, "The real CLI fork wrote no own rollout");
    const from = lineage(fork, source.id, child);
    const childEngine = processAt(fork);
    assert.notDeepEqual([childEngine.pid, childEngine.started],
      [sourceEngine.pid, sourceEngine.started], "The new-process fork reused the source process");
    record(join(fork.dir, "fork-topics.jsonl"), {
      at: Date.now(), step: "real-cli-fork-in-another-process", ...from, sourceEngine, childEngine,
    });
    await topicRound(scenarios, fork,
      [topics.a, topics.b], [], "new-process-fork-starts-with-no-topics");
    await topicRound(scenarios, source,
      [topics.a, topics.b], [topics.b], "new-process-fork-leaves-source-B-alone");
    failed = false;
  } finally {
    try { if (fork) await endHost(fork, failed); }
    finally { await endHost(source, failed); }
  }
}
