import assert from "node:assert/strict";
import { createHash, randomUUID } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  readFileSync,
  readlinkSync,
  renameSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, isAbsolute, join, relative, resolve } from "node:path";
import { renderInbound } from "../../../packages/envoy-client/src/delivery";
import { frameIdentity } from "../../../packages/envoy-client/src/host/frame-identity";
import { CodexHost, type CodexInstall, marker } from "./host-records-codex-host";
import { CodexModel } from "./host-records-codex-model";
import { readRollouts, shownRows } from "./host-records-codex-rollout";
import type { Rig } from "./host-records-host";
import { Relay } from "./host-records-relay-wire";
import { type Json, until } from "./host-records-runtime";

type Layout = {
  root: string;
  home: string;
  codexHome: string;
  cwd: string;
  tmp: string;
  proofDir: string;
  restore: boolean;
};
type Config = {
  rigFile: string;
  installFile: string;
  layoutFile: string;
  manifestFile: string;
  evidenceDir: string;
  sessionId: string;
  finishFile?: string;
  offlineFile?: string;
  expectationFile?: string;
  finishTimeoutMs?: number;
};
type Mail = {
  kind: "direct" | "topic" | "person";
  words: string;
  id: string;
  delivery: Json;
  completionId: string;
};
type FilePrefix = { path: string; bytes: number; sha256: string; device: string; inode: string };
type Manifest = {
  version: 1;
  state: "ready-for-removal" | "stopped-preserving-issue-volume";
  id: string;
  thread: string;
  market: string;
  layout: Layout;
  install: CodexInstall;
  topics: { t: string; w: string; u: string };
  baseline: Mail[];
  offline: Array<{ kind: Mail["kind"]; words: string }>;
  recordsPath: string;
  files: FilePrefix[];
  identity: Json;
};

function json<T>(path: string): T {
  return JSON.parse(readFileSync(path, "utf8")) as T;
}
function save(path: string, value: unknown): void {
  mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
  const temporary = `${path}.${process.pid}.tmp`;
  writeFileSync(temporary, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
  renameSync(temporary, path);
}
function sha256(bytes: Uint8Array): string {
  return createHash("sha256").update(bytes).digest("hex");
}
function under(path: string, root: string): boolean {
  const part = relative(resolve(root), resolve(path));
  return part === "" || (!part.startsWith("../") && part !== ".." && !isAbsolute(part));
}
function prefix(path: string): FilePrefix {
  const bytes = readFileSync(path);
  const stat = statSync(path, { bigint: true });
  return { path, bytes: bytes.length, sha256: sha256(bytes), device: String(stat.dev), inode: String(stat.ino) };
}
function identity(): Json {
  return {
    at: Date.now(),
    pid: process.pid,
    ppid: process.ppid,
    pidNamespace: readlinkSync("/proc/self/ns/pid"),
    mountNamespace: readlinkSync("/proc/self/ns/mnt"),
    home: process.env.HOME,
    codexHome: process.env.CODEX_HOME,
    paths: Object.fromEntries(["/legion", "/home/legion", "/tmp", "/run/legion"].map((path) => {
      const stat = statSync(path, { bigint: true });
      return [path, { device: String(stat.dev), inode: String(stat.ino) }];
    })),
    mountinfo: readFileSync("/proc/self/mountinfo", "utf8"),
  };
}
function names(record: Json, delivery: Json): boolean {
  const held = record.payload?.identity;
  if (!held) return false;
  const envelope = JSON.parse(delivery.data);
  if (held.source !== envelope.source) return false;
  if (held.person) return delivery.data.includes(held.person.id);
  if (held.eventId !== envelope.event_id) return false;
  return held.source !== "agent" || (
    (held.sender === undefined || held.sender === envelope.source_session) &&
    held.wordsDigest === frameIdentity(
      held.sessionId,
      renderInbound(delivery.data, held.sessionId, envelope.topic),
    ).wordsDigest
  );
}
function completion(host: CodexHost, delivery: Json): Json | undefined {
  const rows = host.records().filter((row) => row.kind === "completion" && names(row, delivery));
  assert(rows.length <= 1, "A publication has two completion records");
  return rows[0];
}
function rows(host: CodexHost, words: string): Json[] {
  const found = shownRows(host.allRollouts(), words);
  assert(found.length <= 1, `A message appears in ${found.length} conversation rows: ${words}`);
  return found;
}
async function handled(host: CodexHost, relay: Relay, words: string): Promise<{ delivery: Json; completionId: string }> {
  const delivery = await relay.settled(host.id, words);
  await until(`the durable conversation line for ${words}`, () => rows(host, words).length === 1 ? true : undefined, 120_000);
  const committed = await until(`the completion of ${words}`, () => completion(host, delivery), 120_000);
  relay.assertRecordedFirst(delivery, committed.id);
  await host.idle();
  assert.equal(rows(host, words)[0]!.rollout.thread, host.thread, "Mail reached a different native thread");
  return { delivery, completionId: committed.id };
}
async function followState(host: CodexHost, topics: Manifest["topics"]): Promise<string[]> {
  return until("T and W restored, and U absent", async () => {
    const held = await host.interests();
    return held.includes(topics.t) && held.includes(topics.w) && !held.includes(topics.u) ? held : undefined;
  }, 60_000);
}
function evidence(host: CodexHost, mail: readonly Pick<Mail, "words" | "delivery">[]): Json[] {
  return mail.map(({ words, delivery }) => {
    const found = rows(host, words);
    assert.equal(found.length, 1, `The conversation does not contain exactly one ${words}`);
    const committed = completion(host, delivery);
    assert(committed, `No completion for ${words}`);
    return { words, completionId: committed.id, path: found[0]!.rollout.path, start: found[0]!.start, end: found[0]!.end };
  });
}

const [stage, configPath, ...extra] = process.argv.slice(2);
assert((stage === "a" || stage === "b" || stage === "absent") && configPath && extra.length === 0,
  "Usage: bun host-records-codex-container-stage.ts a|b|absent CONFIG.json");
const config = json<Config>(configPath);
const layout = json<Layout>(config.layoutFile);
assert.equal(layout.restore, stage !== "a", "Layout restore flag disagrees with stage");
assert.equal(resolve(layout.root), "/run/legion/fixture", "Fixture runtime must be ephemeral");
assert.equal(resolve(layout.home), "/home/legion", "Role HOME must be ephemeral");
assert.match(layout.codexHome, /^\/legion\/scratch\/state\/[^/]+\/codex\/[^/]+\/[1-9][0-9]*$/);
assert.equal(resolve(layout.tmp), "/legion/scratch/tmp");
for (const path of [layout.codexHome, layout.cwd, layout.tmp, layout.proofDir, config.manifestFile, config.evidenceDir])
  assert(under(path, "/legion"), `Mutable retained state must be on the issue volume: ${path}`);
assert(!process.env.CODEX_HOME, "Controller must not inherit CODEX_HOME: host.kill owns processes by that environment binding");
if (stage === "b") assert(existsSync(join(layout.codexHome, "config.toml")), "Stage B lost its retained native Codex configuration");
assert(config.sessionId, "A fixed pod session id is required");
process.env.HOST_RECORDS_CODEX_LAYOUT_FILE = resolve(config.layoutFile);
mkdirSync(config.evidenceDir, { recursive: true, mode: 0o700 });
const rig = json<Rig>(config.rigFile);
const install = json<CodexInstall>(config.installFile);
assert.equal(sha256(readFileSync(install.binary)), install.sha256, "Pinned Codex binary bytes differ");
assert.match(install.head.tarballSHA256, /^[0-9a-f]{64}$/);
assert(existsSync(join(install.head.work, "plugin.json")), "Prequalified plugin artifact is missing; no automatic build is allowed");
const packed = json<Json>(join(install.head.work, "plugin.json"));
assert.equal(packed.tarballSHA256, install.head.tarballSHA256, "Packed plugin pin differs");
assert.equal(packed.market, install.head.market, "Marketplace differs from the qualified pack");

if (stage === "absent") {
  assert(config.expectationFile, "Absent arm needs A's manifest as an explicitly read-only expectation input");
  const expected = json<Manifest>(config.expectationFile);
  assert.equal(expected.id, config.sessionId);
  const old = readRollouts(layout.codexHome, (thread) => thread === expected.thread);
  assert.equal(old.length, 0, "Negative-control issue volume still contains A's native thread");
  assert(!existsSync(expected.recordsPath), "Negative-control issue volume still contains A's host records");
  mkdirSync(layout.root, { recursive: true, mode: 0o700 });
  mkdirSync(layout.cwd, { recursive: true, mode: 0o700 });
  mkdirSync(layout.codexHome, { recursive: true, mode: 0o700 });
  const model = new CodexModel(join(config.evidenceDir, "model.jsonl"));
  const relay = await Relay.open(rig, join(config.evidenceDir, "relay.jsonl"));
  const environment: Record<string, string> = { PATH: process.env.PATH ?? "", HOME: layout.home, CODEX_HOME: layout.codexHome, TMPDIR: layout.tmp };
  const replies: Json[] = [];
  const child = Bun.spawn([install.binary, "app-server", "--stdio"], {
    cwd: layout.cwd, env: environment, stdin: "pipe", stdout: "pipe", stderr: "pipe",
    timeout: 45_000, killSignal: "SIGKILL",
  });
  const stderr = new Response(child.stderr).text();
  const reading = (async () => {
    const reader = child.stdout.getReader();
    const decoder = new TextDecoder();
    let pending = "";
    for (;;) {
      const next = await reader.read();
      if (next.done) break;
      pending += decoder.decode(next.value, { stream: true });
      for (let end = pending.indexOf("\n"); end >= 0; end = pending.indexOf("\n")) {
        const line = pending.slice(0, end); pending = pending.slice(end + 1);
        if (line.trim()) replies.push(JSON.parse(line));
      }
    }
  })();
  try {
    child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id: 1, method: "initialize", params: { clientInfo: { name: "new-pod-absent-control", version: "1" }, capabilities: { experimentalApi: true } } })}\n`);
    const initialized = await until("real Codex app-server initialize", () => replies.find((row) => row.id === 1), 20_000);
    assert(!initialized.error, JSON.stringify(initialized));
    child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", method: "initialized" })}\n`);
    child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id: 2, method: "thread/resume", params: { threadId: expected.thread } })}\n`);
    const refusal = await until("real Codex response to the absent thread", () => {
      if (child.exitCode !== null) throw new Error(`Codex exited ${child.exitCode} before its resume answer`);
      return replies.find((row) => row.id === 2);
    }, 20_000);
    assert(refusal.error, `Codex unexpectedly resumed a thread without the issue volume: ${JSON.stringify(refusal)}`);
    assert.match(JSON.stringify(refusal.error), /not found|no .*thread|unknown .*thread|does not exist|unable to find/i,
      "Resume failed for a reason other than naturally missing thread state");
    save(join(config.evidenceDir, "result.json"), { status: "negative-control-observed", control: "issue-volume-absent", thread: expected.thread, refusal, identity: identity(), oldRollouts: old.length, oldRecordsPresent: existsSync(expected.recordsPath) });
  } finally {
    child.stdin.end();
    child.kill("SIGKILL");
    await child.exited;
    await reading;
    writeFileSync(join(config.evidenceDir, "app-server.stderr"), await stderr, { mode: 0o600 });
    model.stop();
    await relay.close();
  }
} else {
  const model = new CodexModel(join(config.evidenceDir, "model.jsonl"));
  const relay = await Relay.open(rig, join(config.evidenceDir, "relay.jsonl"));
  let host: CodexHost | undefined;
  let failed = true;
  try {
    host = new CodexHost(relay, install, model, config.evidenceDir, "no-daemon", undefined, undefined, config.sessionId);
    assert.equal(host.root, layout.root, "Parent layout injection did not take effect");
    assert.equal(host.codexHome, layout.codexHome);
    assert.equal(host.home, layout.home);
    assert.equal(host.cwd, layout.cwd);
    assert.equal(host.tmp, layout.tmp);
    assert.equal(host.proofDir, layout.proofDir);
    relay.recordFiles.push({ session: () => host!.id, path: () => host!.recordsPath });
    if (stage === "a") {
      assert(config.finishFile, "Stage A needs a finish command file");
      assert(!existsSync(config.finishFile), "Finish command already exists before stage A");
      assert.equal(readRollouts(host.codexHome).length, 0, "Stage A is not a new native conversation");
      await host.start();
      const topics = {
        t: `notifications.team.new-pod-t-${randomUUID()}`,
        w: `notifications.team.new-pod-w-${randomUUID()}`,
        u: `notifications.team.new-pod-u-${randomUUID()}`,
      };
      for (const topic of [topics.t, topics.w, topics.u]) await host.follow(topic);
      await host.follow(topics.u, true);
      await followState(host, topics);
      const baseline: Mail[] = [];
      for (const kind of ["direct", "topic", "person"] as const) {
        const words = marker(`new-container-baseline-${kind}`);
        const sent = kind === "person" ? await relay.person(host.id, words) : await relay.publish(host.id, words, {}, kind === "topic" ? topics.t : undefined);
        baseline.push({ kind, words, id: kind === "person" ? sent.id : sent.envelope.event_id, ...await handled(host, relay, words) });
      }
      await host.prompt(marker("new-container-A-persistence-barrier"));
      const state: Manifest = {
        version: 1, state: "ready-for-removal", id: host.id, thread: host.thread, market: host.market,
        layout, install, topics, baseline,
        offline: (["topic", "direct", "person"] as const).map((kind) => ({ kind, words: marker(`new-container-offline-${kind}`) })),
        recordsPath: host.recordsPath,
        files: [host.recordsPath, ...host.rollouts().map(({ path }) => path)].map(prefix),
        identity: identity(),
      };
      await host.capture("stage-a-ready");
      save(config.manifestFile, state);
      save(join(config.evidenceDir, "ready.json"), { status: "awaiting-removal-command", thread: host.thread, id: host.id, topics, baseline: evidence(host, baseline), modelRequests: model.requests.length });
      await until("the parent's stage-A finish command", () => {
        if (!existsSync(config.finishFile!)) return undefined;
        assert.equal(json<Json>(config.finishFile!).operation, "finish", "Invalid stage command");
        return true;
      }, config.finishTimeoutMs ?? 600_000);
      await host.idle();
      await host.capture("stage-a-stopped");
      await host.kill();
      state.state = "stopped-preserving-issue-volume";
      state.files = [host.recordsPath, ...host.rollouts().map(({ path }) => path)].map(prefix);
      save(config.manifestFile, state);
      save(join(config.evidenceDir, "result.json"), { status: "stage-a-prepared", id: state.id, thread: state.thread, follows: await host.interests(), baseline: evidence(host, baseline), stoppedAt: Date.now(), issueFiles: state.files });
    } else {
      assert(config.offlineFile, "Stage B needs the parent's actual offline publication receipts");
      const state = json<Manifest>(config.manifestFile);
      assert.equal(state.version, 1);
      assert.equal(state.state, "stopped-preserving-issue-volume", "Stage A never finished preserving its state");
      assert.equal(state.id, config.sessionId);
      assert.equal(state.layout.codexHome, layout.codexHome);
      assert.equal(state.install.sha256, install.sha256);
      assert.equal(state.install.head.tarballSHA256, install.head.tarballSHA256);
      const current = identity();
      assert.notEqual(current.pidNamespace, state.identity.pidNamespace, "B reused A's PID namespace");
      assert.notEqual(current.mountNamespace, state.identity.mountNamespace, "B reused A's mount namespace");
      for (const held of state.files) {
        assert(under(held.path, "/legion"));
        const now = prefix(held.path);
        assert(now.bytes >= held.bytes, `Retained file shrank: ${held.path}`);
        assert.equal(sha256(readFileSync(held.path).subarray(0, held.bytes)), held.sha256, `Retained file prefix changed: ${held.path}`);
        assert(now.device !== held.device || now.inode !== held.inode, `Retained file kept its old inode: ${held.path}`);
      }
      assert(readRollouts(layout.codexHome).some(({ thread }) => thread === state.thread), "The copied issue volume has no original native thread");
      const offline = json<Array<{ kind: Mail["kind"]; words: string; id: string }>>(config.offlineFile);
      assert.equal(offline.length, state.offline.length, "Offline publication receipt count differs");
      for (const planned of state.offline) assert.equal(offline.filter((mail) => mail.kind === planned.kind && mail.words === planned.words && typeof mail.id === "string" && mail.id.length > 0).length, 1, `Missing actual offline publication receipt: ${planned.words}`);
      host.thread = state.thread;
      host.market = state.market;
      const requestsBefore = model.requests.length;
      await host.resume();
      const delivered: Mail[] = [];
      for (const sent of offline) delivered.push({ ...sent, ...await handled(host, relay, sent.words) });
      const follows = await followState(host, state.topics);
      evidence(host, state.baseline);
      for (const sent of state.baseline) {
        await relay.replay(sent.delivery, host.id);
        const direct = await relay.redeliver(sent.delivery);
        await relay.done(direct);
        assert(completion(host, direct), `Redelivery lost its existing completion: ${sent.words}`);
      }
      await host.prompt(marker("new-container-B-final-barrier"));
      assert(model.requests.length > requestsBefore, "The resumed real Codex made no live scripted-model request");
      const observed = evidence(host, [...state.baseline, ...delivered]);
      await host.capture("stage-b-final");
      save(join(config.evidenceDir, "result.json"), { status: "observed-pass", id: host.id, thread: host.thread, pins: { codex: install.sha256, packedPlugin: install.head.tarballSHA256 }, follows, absentTopic: state.topics.u, mail: observed, modelRequests: model.requests.length - requestsBefore, identity: current, relayDone: delivered.map(({ words }) => ({ words, answers: relay.deliveries.filter((delivery) => delivery.session === host!.id && delivery.data.includes(words)).map((delivery) => ({ delivery, answers: relay.answers(delivery) })) })) });
    }
    failed = false;
  } catch (error) {
    save(join(config.evidenceDir, "failure.json"), { status: "failed", stage, error: error instanceof Error ? error.stack : String(error), at: Date.now() });
    throw error;
  } finally {
    if (host?.active) {
      if (failed) await host.capture("failure").catch((error) => console.error(error));
      await host.kill();
    }
    host?.queues.stop();
    model.stop();
    await relay.close();
  }
}
