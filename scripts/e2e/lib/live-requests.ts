import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { mkdir, mkdtemp, readFile, writeFile } from "node:fs/promises";
import { isIPv4 } from "node:net";
import { join, resolve } from "node:path";
import { withBrowser } from "./live-conversation-browser";
import { fields, Journal, render, WaitTimeout, waitFor, within } from "./live-conversation-runtime";
import { BrowserProof, callers, detects, type Target } from "./live-requests-browser";
import { startCodex } from "./live-requests-codex";
import { type Call, type Case, controls, fixture, label, matrix, person } from "./live-requests-fixtures";
import { type HostSession, type NativeRequest, recorder, type Run, startBridge, startPi } from "./live-requests-host";
import { localModel } from "./live-requests-model";
import { paneReplacement, startPane } from "./live-requests-pane";
import type { Rig, Stack } from "./no-native-ask-common";

const [, , scratch, proof, head, base, ...pids] = process.argv;
assert(scratch && proof && head && base && pids.length === 3, "Start via dispatch-live-requests.sh approval");
const root = resolve(import.meta.dir, "../../..");
const stacks = new Map<string, Stack>();
for (const [index, name] of ["head", "old", "no-send"].entries()) {
  const manifest = join(scratch, `stack-${name}`, "services.json");
  const stack = await waitFor(`private ${name} Dispatch`, async (): Promise<Stack | undefined> => {
    process.kill(Number(pids[index]), 0);
    if (!existsSync(manifest)) return;
    return JSON.parse(await readFile(manifest, "utf8"));
  }, 120_000);
  assert(/^http:\/\/127\.0\.0\.1:\d+$/u.test(stack.url) && /^http:\/\/127\.0\.0\.1:\d+$/u.test(stack.listener));
  // testport.Claim gives each Linux fixture its own address in 127/8.
  const bus = new URL(stack.nats);
  assert.equal(bus.protocol, "nats:");
  assert(isIPv4(bus.hostname) && bus.hostname.startsWith("127.") && Number(bus.port) > 0);
  assert.equal(stack.nats, `nats://${bus.hostname}:${bus.port}`);
  assert.equal(stack.tokenFile, join(scratch, `stack-${name}`, "services-agent-token"));
  stacks.set(name, stack);
}
assert.equal(new Set([...stacks.values()].map((stack) => stack.nats)).size, stacks.size);

function count(run: Run, call: Call, phase: string) {
  const present = existsSync(call.marker);
  const contents = present ? readFileSync(call.marker, "utf8") : "";
  const executions = contents.length / call.contents.length;
  assert(!present || executions > 0, `${call.id}: unexpected empty effect`);
  assert(Number.isInteger(executions) && contents === call.contents.repeat(executions), `${call.id}: changed native input or partial effect`);
  run.record({ phase, call: call.id, marker: call.marker, executions, contents });
  return executions;
}

async function pending(run: Run, host: HostSession, call: Call) {
  return waitFor(`${call.id}: original ${call.family} request`, async () => {
    if (run.model.error) throw run.model.error;
    const request = await host.pending(call);
    if (!request) return;
    assert(run.model.issued.includes(call.id) && request.id && request.toolCallId);
    assert.equal(request.tool, call.name);
    if (call.family !== "stdin") assert.equal(request.toolCallId, call.id);
    if (run.fixture.test.host === "pi") {
      for (const [key, value] of Object.entries(fields(call.input))) {
        assert.deepEqual(fields(request.input)[key], value, `Pi changed the requested ${key}`);
      }
    } else if (run.fixture.test.host !== "codex") assert.deepEqual(request.input, call.input);
    run.record({ nativeRequest: request, call: call.id });
    return request;
  });
}

async function confirm(browser: BrowserProof, call: Call) {
  const { session, run } = browser;
  const { control } = run.fixture.test;
  const withheld = control === "withheld" || control === "family-skipped";
  const bridge = run.fixture.old && run.fixture.test.host === "bridge";
  const verdict = await waitFor(`${call.id}: native verdict`, async () => {
    if (run.model.error) throw run.model.error;
    return session.verdict(call);
  }, withheld || bridge ? 4_000 : 30_000).catch((error: unknown) => {
    if (!(error instanceof WaitTimeout) || (!withheld && !bridge)) throw error;
    return undefined;
  });
  if (bridge && control === "compat-bridge-waits") {
    assert((await new Journal(join(run.evidence, "native.jsonl")).read()).some((row) => row.type === "held_without_viewer"));
  }
  if (withheld || (bridge && !verdict)) assert.equal(count(run, call, "without native approval"), 0);
  browser.check(bridge ? "bridge refusal" : "native verdict", verdict === call.expected,
    { call: call.id, expected: call.expected, verdict: verdict ?? "pending" });
  if (verdict !== call.expected) return;
  const expected = call.before + Number(verdict === "approved" || verdict === "executed");
  if (expected > call.before) {
    await waitFor(`${call.id}: native effect`, async () => {
      if (!existsSync(call.marker)) return;
      const value = await readFile(call.marker, "utf8");
      return value.length >= expected * call.contents.length ? true : undefined;
    });
  }
  const after = count(run, call, "native verdict");
  run.record({ call: call.id, before: call.before, after, executionsForCall: after - call.before });
  if (call.family === "stdin" && verdict === "denied") browser.check("unconsumed input", after === 0, { after });
  assert.equal(after, expected);
}

async function codexRace(browser: BrowserProof, call: Call, target: Target) {
  const { run, session } = browser;
  const order = new Journal(join(run.evidence, "order.jsonl"));
  const held = browser.click(target, "approve");
  try {
    const attempt = await waitFor("held browser submission inside the Codex host", async () =>
      (await order.read()).find((row) => row.key === "held"), 4_000);
    assert.deepEqual(attempt.decider, { kind: "person", name: person });
    assert.equal(count(run, call, "browser held"), 0);
    await session.terminal(call);
    await waitFor("terminal at the ordering point", async () =>
      (await order.read()).find((row) => row.key === "submit" && fields(row.decider).kind === "terminal"), 3_000);
  } finally {
    await writeFile(join(run.folder, "release"), "release");
  }
  assert.equal(await held, "refused");
}

async function exercise(browser: BrowserProof) {
  const { run, session, view } = browser;
  const { fixture, model } = run;
  const { test, calls } = fixture;
  const { host, scenario, control } = test;
  const permission = scenario === "forbidden" ? await callers(view.url) : undefined;
  const bus = await browser.watch();
  try {
    await session.send(fixture.warmup);
    await browser.open();
    await waitFor("initial native assistant message", async () =>
      view.frames.find(({ frame }) => render(frame).includes("Ready for the isolated case.")));
    await session.send(fixture.prompt);
    const requests: NativeRequest[] = [];
    const targets: Target[] = [];
    for (const [index, call] of calls.entries()) {
      if (scenario === "no-prompt") {
        await confirm(browser, call);
        assert.equal(await session.pending(call), undefined);
        await browser.noControls(call);
        continue;
      }
      const reuse = control === "repeat-reused" && index === 1;
      if (reuse) {
        await waitFor("second native execution under first grant", async () => model.results.get(call.id));
        const after = count(run, call, "reused grant");
        assert.equal(after, 2);
        run.record({ call: call.id, executionsForCall: after - call.before });
      }
      const request = reuse ? await session.pending(call) : await pending(run, session, call);
      browser.check("fresh request", request !== undefined && !requests.some((old) => old.id === request.id),
        { call: call.id, request: request ?? null });
      if (reuse) return;
      assert(request);
      requests.push(request);
      if (call.family === "stdin") {
        assert.equal(request.toolCallId, requests[0]?.toolCallId);
        assert.equal(request.turnId, requests[0]?.turnId);
        assert.notEqual(fields(request.input).approvalId, fields(requests[0]?.input).approvalId);
        if (control === "stdin-reused") {
          await waitFor("Codex consumed the unapproved input", async () => (await session.verdict(call)) === "approved" && existsSync(call.marker) || undefined);
          await bus.flush();
          const sent = browser.traffic.filter((entry) => entry.requestId !== targets[0]?.request_id);
          browser.check("own decision", sent.length === 1 && sent[0]?.decision === "deny", sent);
          browser.check("unconsumed input", count(run, call, "input reused") === 0, call);
          return;
        }
      }
      if (fixture.old) {
        if (host !== "bridge") {
          assert.equal(count(run, call, "local prompt"), 0);
          await session.terminal(call);
        }
        await confirm(browser, call);
        if (!browser.failures.length) await browser.noControls(call);
        continue;
      }
      const target = await browser.target(call, request);
      targets.push(target);
      assert.equal(await session.verdict(call), undefined, "Already settled before the decision");
      assert.equal(count(run, call, "before decision"), call.before);
      if (scenario === "pane-next-prompt") {
        const next = calls[1];
        assert(next);
        const second = await paneReplacement(browser, call, target, next);
        if (browser.failures.length) return;
        await confirm(browser, call);
        await browser.settled(call, target, "live");
        assert.equal(await browser.click(second, "deny"), "submitted");
        await confirm(browser, next);
        await browser.settled(next, second, "live");
        break;
      }
      if (permission) {
        for (const [token, readOnly] of [[permission.read, true], [permission.empty, false]] as const) {
          const refused = await browser.forbidden(target, token, readOnly);
          await bus.flush();
          if (!refused) {
            assert.equal(control, "forbidden-without-send-check");
            await confirm(browser, call);
            assert.equal(browser.traffic.length, 1);
            browser.check("scope refusal", refused, { target, readOnly });
            return;
          }
          assert.equal(browser.traffic.length, 0, "Unauthorized write reached the host");
          assert.equal(await session.verdict(call), undefined);
          assert.deepEqual(await session.pending(call), request);
          assert.equal(count(run, call, readOnly ? "read only" : "no scopes"), 0);
        }
      }
      if (scenario === "stop-first") await view.stop();
      else if (scenario === "terminal-first" || control === "repeat-reused") await session.terminal(call, control === "repeat-reused");
      else if (scenario === "codex-attribution") await codexRace(browser, call, target);
      else {
        if (index === 1) {
          const previous = targets[0];
          assert(previous);
          await browser.late(previous, "approve");
          assert.equal(await session.verdict(call), undefined);
          assert.equal(count(run, call, "late submission for prior request"), call.before);
        }
        const choice = call.expected === "approved" ? "approve" : "deny";
        assert.equal(await browser.click(target, choice), "submitted");
        await bus.flush();
        const sent = browser.traffic.filter((entry) => entry.requestId === target.request_id);
        assert.equal(sent.length, 1);
        assert.deepEqual(sent[0]?.actor, { kind: "person", name: person });
        assert.equal(sent[0]?.turnId, target.turn_id);
        assert.equal(sent[0]?.sessionId, session.session);
        assert.equal(sent[0]?.decision, choice);
        if (call.family === "stdin") browser.check("own decision", sent.length === 1 && sent[0]?.decision === choice, sent);
      }
      await confirm(browser, call);
      if (browser.failures.length) return;
      if (scenario === "repeat" && index === 0) model.releaseRepeat();
      if (scenario === "terminal-first" || scenario === "stop-first") await browser.late(target, test.choice);
      if (control !== "repeat-reused") await browser.settled(call, target, "live");
      if (browser.failures.length) return;
      if (fixture.history) {
        await waitFor("completed native turn before reload", async () =>
          model.finished && view.frames.find(({ frame }) => render(frame).includes(fixture.done)) || undefined);
        await browser.history(call, target);
      }
    }
    if (browser.failures.length) return;
    assert.deepEqual(model.issued, calls.map((call) => call.id));
    const deniedInPane = host === "pane" && calls.at(-1)?.expected === "denied";
    if (deniedInPane) {
      // The last denial ended the native turn. Earlier approvals must still
      // have produced their own separate results before that final request.
      for (const call of calls.slice(0, -1)) assert(model.results.has(call.id));
    } else if (scenario !== "stop-first") {
      await waitFor("native tool results reached the next scripted request", async () => {
        if (model.error) throw model.error;
        return model.finished || undefined;
      });
      assert.equal(model.results.size, calls.length);
      if (fixture.old && host === "bridge") {
        const [result] = model.results.values();
        assert.equal(result?.is_error, true, "Bridge did not deliver a native refusal");
      }
    }
    for (const call of calls) {
      const expected = calls.filter((other) => other.marker === call.marker && ["approved", "executed"].includes(other.expected)).length;
      assert.equal(count(run, call, "after all submissions"), expected);
    }
  } finally { await bus.close(); }
}

async function execute(test: Case, work: string, output: string, revision: string, oldRevision: string) {
  const name = label(test);
  const evidence = join(output, name);
  await mkdir(evidence);
  const folder = await mkdtemp(join(work, "s-"));
  await mkdir(join(folder, "cwd"));
  const stack = stacks.get(test.control === "forbidden-without-send-check" ? "no-send" : test.scenario === "compat-old-dispatch" ? "old" : "head");
  assert(stack);
  const rig: Rig = { root, work: join(work, test.scenario === "compat-old-plugin" ? "old" : "head"), stack, path: process.env.PATH ?? "/usr/bin:/bin" };
  const data = fixture(test, join(folder, "cwd"));
  const record = recorder(join(evidence, "events.jsonl"), revision, oldRevision);
  record({ test, expected: data.calls, origin: stack.url });
  const model = localModel(data, evidence);
  const run: Run = { scratch: work, rig, fixture: data, record, model, folder, evidence };
  try {
    const session = await ({ pi: startPi, bridge: startBridge, codex: startCodex, pane: startPane })[test.host](run);
    record({ session: session.session });
    try {
      await within(name, async ({ signal }) => withBrowser(stack.url, person,
        process.env.LEGION_TEST_CHROMIUM ?? Bun.which("chromium") ?? undefined,
        join(evidence, "browser.zip"), signal, async (view) => {
          const browser = new BrowserProof(run, view, session);
          await exercise(browser);
          assert.deepEqual(browser.failures, test.control ? detects[test.control] : []);
          if (model.error) throw model.error;
          record({ observedFailures: browser.failures, scriptedCalls: model.requests });
        }), data.history ? 360_000 : 150_000);
    } finally { await session.close(); }
  } finally { await model.close(); }
  return model.requests;
}

const all = [...controls, ...matrix];
assert.equal(new Set(all.map(label)).size, 73);
let requests = 0;
const failed: string[] = [];
const report = recorder(join(proof, "report.jsonl"), head, base);
for (const test of all) {
  const name = label(test);
  try {
    const count = await execute(test, scratch, proof, head, base);
    requests += count;
    report({ name, scriptedCalls: count, expectedFailure: test.control && detects[test.control], passed: true });
    console.log(`PASS ${name} ${count} scripted calls`);
  } catch (error) {
    report({ name, passed: false, error: String(error) });
    failed.push(name);
    console.error(`FAIL ${name}`, error);
  }
}
assert.equal(failed.length, 0, `Approval suite failed ${failed.length}/${all.length}: ${failed.join(", ")}`);
assert(requests > 0 && requests <= 958);
console.log(`${matrix.length} approval cases and ${controls.length} negative controls at ${head}; ${requests} loopback model calls`);
