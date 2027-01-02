import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  COLD_PANE_GUARD_MS,
  conversation,
  createControllerFixture,
  newHold,
} from "../test/controller-start-omp-support";

const { skip } = ompNatsGuard();
const { cleanup, startDaemonController } = createControllerFixture();
const privateDirectory = temporaryDirectories("controller-records-model");
afterEach(async () => {
  useRowGuard(COLD_PANE_GUARD_MS);
  const failures: unknown[] = [];
  for (const stop of cleanup.splice(0).reverse()) {
    try {
      await stop();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length !== 0) throw new AggregateError(failures, "controller record fixture teardown");
}, COLD_PANE_GUARD_MS);

test.skipIf(skip)("a claimed controller neither reads nor replays records into its actual model requests, and fetches none", async () => {
  useRowGuard(COLD_PANE_GUARD_MS);
  const unique = randomUUID();
  const open = `Open question ${unique}`;
  const closed = `Recent closure ${unique}`;
  const saved = `Previously saved records ${unique}`;
  const marker = "Legion runtime: your job and your open records";
  const dispatchReads: string[] = [];
  const ownAskReads: string[] = [];
  // The Envoy host (not pi-legion) reads this session's own unsubscribe requests and reports its own held
  // message count (envoy-client host/removals.ts and host/held-messages.ts on main). Like the own-ask probe,
  // these name no board record. Only these two exact shapes are answered here. After the run, a call whose
  // agent id is a claimed controller session counts apart; a call for any other agent id counts as a fetch
  // (TaskE9487C, 2027-01-02 10:07Z).
  const hostAgentCalls: { readonly session: string; readonly route: string }[] = [];
  const unexpected: string[] = [];
  const holders: string[] = [];
  const registrations: string[] = [];
  const readies: number[] = [];
  const at = new Date(Date.now() - 20 * 60_000).toISOString();
  const dispatch = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch(request) {
    const url = new URL(request.url);
    const route = `${request.method} ${url.pathname}${url.search}`;
    const agent = url.pathname.match(/^\/api\/v2\/agents\/([^/]+)(\/unsubscribe-requests)?$/);
    if (agent !== null && request.method === "GET" && agent[2] !== undefined &&
        [...url.searchParams.keys()].every(key => key === "limit" || key === "offset")) {
      hostAgentCalls.push({ session: decodeURIComponent(agent[1]!), route });
      return Response.json({ items: [] });
    }
    if (agent !== null && request.method === "PATCH" && agent[2] === undefined) {
      hostAgentCalls.push({ session: decodeURIComponent(agent[1]!), route });
      return Response.json({});
    }
    if (request.method === "GET") {
      const author = url.searchParams.get("author_session");
      if (url.pathname === "/api/v1/asks/open" && author !== null && [...url.searchParams.keys()].length === 1) {
        ownAskReads.push(author);
        return Response.json({ session_id: author, as_of: new Date().toISOString(), asks: [], count: 0 });
      }
      dispatchReads.push(route);
      if (url.pathname === "/api/v1/issues" && url.searchParams.get("project") === "LEGION" &&
          url.searchParams.get("label") === "person-request") {
        const since = url.searchParams.get("closed_since");
        if (since !== null && Number.isFinite(Date.parse(since))) {
          return Response.json(Date.parse(since) <= Date.parse(at) ? [{ key: "LEGION-18", title: "A recent issue", status: "done", closed_at: at, labels: ["person-request"] }] : []);
        }
        if (url.searchParams.get("open") === "true") {
          return Response.json([{ key: "LEGION-17", title: "An open issue", status: "todo", labels: ["person-request"], last_seq: 17 }]);
        }
      }
      if (url.pathname === "/api/v1/issues/LEGION-17/asks") {
        return Response.json([{ id: "ask-17", state: "open", question: open }]);
      }
      if (url.pathname === "/api/v1/issues/LEGION-18/messages") {
        return Response.json([{ message: { body: closed, created_at: at } }]);
      }
      if (url.pathname === "/api/v1/issues/LEGION-18/comments" || url.pathname === "/api/v1/issues/LEGION-17/events") {
        return Response.json([]);
      }
    }
    unexpected.push(route);
    return new Response(null, { status: 404 });
  }});
  cleanup.push(() => dispatch.stop(true));
  const readyHold = newHold();
  const ready = {
    reached: () => readyHold.reached(),
    release: () => readyHold.release(),
    wait: () => {
      readies.push(Date.now());
      return readyHold.wait();
    },
  };
  const firstInput = `START ${unique}`;
  const extension = path.join(privateDirectory("extensions"), "seed-previous-records.ts");
  await writeFile(extension, `export default function (pi) {
    pi.on("turn_end", (_event, context) => {
      const branch = context.sessionManager.getBranch();
      if (branch.some(entry => entry.customType === "legion-controller-records-reread" && entry.data?.text === ${JSON.stringify(`${marker}. ${saved}`)})) return;
      const anchor = branch.find(entry => entry.type === "message" && entry.message.role === "user" && JSON.stringify(entry.message.content).includes(${JSON.stringify(firstInput)}));
      if (!anchor) return;
      pi.appendEntry("legion-controller-records-reread", {
        after: "user@" + anchor.message.timestamp,
        readAt: ${JSON.stringify(new Date(Date.now() - 40 * 60_000).toISOString())},
        text: ${JSON.stringify(`${marker}. ${saved}`)},
      });
    });
  }`);
  const session = await startDaemonController({
    ready,
    config: ["compaction:", "  keepRecentTokens: 1"],
    register: (body) => {
      registrations.push(JSON.stringify(body).slice(0, 240));
      return undefined;
    },
    listener: (url, body) => {
      if ((url.pathname === "/v1/roles/set" || url.pathname === "/v1/roles/set-if-holder") &&
          body.role === "legion-legion-controller" && typeof body.session_id === "string") {
        holders.push(body.session_id);
      }
      return undefined;
    },
  }, { extensions: [extension], environment: async () => ({ DISPATCH_URL: dispatch.url.href, DISPATCH_TOKEN: "fixture-token" }) });
  await session.until("controller ready", () => ready.reached() ? true : undefined);
  ready.release();
  let witnessedRegistrations = 0;
  let witnessedReadies = 0;
  const claim = async (what: string, after: number) => {
    const current = await session.until(`${what}'s role claim`, () => holders.length > after ? holders.at(-1) : undefined);
    expect((await session.state()).sessionId).toBe(current);
    await session.until(`${what}'s registration and ready receipts`, () =>
      registrations.length > witnessedRegistrations && readies.length > witnessedReadies ? true : undefined);
    witnessedRegistrations = registrations.length;
    witnessedReadies = readies.length;
    console.error(`registration witness ${what}: holder ${current}, registrations ${registrations.length}, ready receipts ${readies.length}`);
    return current;
  };
  const start = await claim("initial controller", 0);
  const capture = async (phase: string, input: string, holder: string) => {
    session.deliver(input);
    const next = await session.nextTurn(`${phase} model request`);
    expect(conversation(next.request)).toContain(input);
    next.reply("Board review complete.");
    await session.until(`${phase} turn to settle`, async () => (await session.state()).isSettled ? true : undefined);
    expect((await session.state()).sessionId).toBe(holder);
    console.error(`model request ${phase} in controller ${holder}`);
  };
  await capture("start", firstInput, start);
  await session.until("the previous process to write the real saved record entry", async () => {
    const lines = (await session.transcriptLines()).filter(line => line.includes(saved) && line.includes('"customType":"legion-controller-records-reread"'));
    return lines.length === 1 ? true : undefined;
  });
  const beforeRestart = holders.length;
  await session.restart(["--resume", start]);
  const resumed = await claim("resumed controller", beforeRestart);
  expect(resumed).toBe(start);
  await capture("restart", `RESTART ${unique}`, resumed);

  const compactionStart = session.turns.length;
  let compacted = false;
  let compactionFault: unknown;
  void session.compact().then(() => { compacted = true; }, error => { compactionFault = error; });
  let nextCompaction = compactionStart;
  const summary = `Board compaction summary ${unique}`;
  await session.until("an actual compaction model request", async () => {
    if (compactionFault !== undefined) throw compactionFault;
    while (nextCompaction < session.turns.length) {
      (await session.nextTurn("compaction model request")).reply(summary);
      nextCompaction++;
    }
    return compacted ? true : undefined;
  });
  expect(nextCompaction).toBeGreaterThan(compactionStart);
  await capture("after compaction", `COMPACTED ${unique}`, resumed);
  expect(conversation(session.turns.at(-1)!.request)).toContain(summary);
  const beforeSwitch = holders.length;
  await session.restart();
  const switched = await claim("new controller session", beforeSwitch);
  expect(switched).not.toBe(resumed);
  await capture("session change", `SWITCH ${unique}`, switched);

  const modelInput = { open: 0, closed: 0, saved: 0, records: 0 };
  for (const { request } of session.turns) {
    const prompt = conversation(request);
    if (prompt.includes(open)) modelInput.open++;
    if (prompt.includes(closed)) modelInput.closed++;
    if (prompt.includes(saved)) modelInput.saved++;
    if (prompt.includes(marker)) modelInput.records++;
  }
  console.error(`no-reread model requests observed ${session.turns.length}`);
  console.error(`no-reread model-input reading ${JSON.stringify(modelInput)}`);
  const ownSessionCalls = hostAgentCalls.filter(call => holders.includes(call.session));
  const foreignSessionCalls = hostAgentCalls.filter(call => !holders.includes(call.session)).map(call => call.route);
  const fetchCount = { reads: dispatchReads.length + foreignSessionCalls.length, unexpected: [...unexpected] };
  console.error(`no-reread fetch-count reading ${JSON.stringify({ ...fetchCount, routes: [...dispatchReads, ...foreignSessionCalls] })}`);
  console.error(`no-reread own-session Envoy host calls ${JSON.stringify(ownSessionCalls.map(call => call.route))}`);
  console.error(`no-reread split ${JSON.stringify({ boardReads: dispatchReads.length, foreignSessionHostCalls: foreignSessionCalls.length, ownSessionHostCalls: ownSessionCalls.length, ownAskProbes: ownAskReads.length, unexpected: unexpected.length })}`);
  expect(ownAskReads.every(author => holders.includes(author))).toBe(true);
  expect(registrations.length).toBeGreaterThanOrEqual(3);
  expect(readies.length).toBeGreaterThanOrEqual(3);
  console.error(`own open-ask probes ${ownAskReads.length}, own-session host calls ${ownSessionCalls.length}, all from the claimed controllers`);
  console.error("no-reread preconditions passed");
  console.error("asserting model-input boundary");
  expect(modelInput).toEqual({ open: 0, closed: 0, saved: 0, records: 0 });
  console.error("model-input boundary passed");
  console.error("asserting fetch-count boundary");
  expect(fetchCount).toEqual({ reads: 0, unexpected: [] });
  console.error("fetch-count boundary passed");
}, COLD_PANE_GUARD_MS);
