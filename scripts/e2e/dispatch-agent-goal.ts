import assert from "node:assert/strict";
import { mkdtemp, readFile, realpath, stat, writeFile } from "node:fs/promises";
import { dirname, isAbsolute, join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { parseArgs } from "node:util";
import type { Page } from "@playwright/test";
import { withBrowser } from "./lib/live-conversation-browser";
import {
  blocks,
  type Fields,
  fields,
  idle,
  Journal,
  type Rig,
  rpc,
  text,
  textContent,
  waitFor,
} from "./lib/live-conversation-runtime";

const oldPin = "18.18.6-sami.20261221-233719";
const terminalOnly = "/goal runs only in the session's own terminal; nothing was sent.";
const startupPrompt = "Reply CONVERSATION-CLAUDE-READY and call no tools.";
const initialObjective = "Count the three blue paper kites in this fixture.";
const newObjective = "Count the four yellow paper kites in this fixture.";
const queuedObjective = "Count the five green paper kites in this fixture.";
const rejectedObjective = "Count the six orange paper kites in this fixture.";
const holdPrompt =
  "Keep these fixture notes for the compaction check. " +
  "A blue paper kite hangs over the gate. ".repeat(80) +
  "Return a short acknowledgment.";
const summary = "Fixture summary: the paper kites stayed in the garden.";
const restricted = "goal-reader@example.com";
const model = "claude-sonnet-4-6";
const timeout = 30_000;

type ModelRequest = {
  id: string;
  input: string;
  phase: "turn" | "startup" | "compaction" | "unexpected";
};

type ModelFixture = {
  url: string;
  requests: ModelRequest[];
  hold(): void;
  release(): void;
  compact(enabled: boolean): void;
  stop(): void;
};

function modelFixture(): ModelFixture {
  const requests: ModelRequest[] = [];
  const prompts = [startupPrompt, initialObjective, newObjective, holdPrompt, queuedObjective];
  let hold: { promise: Promise<void>; resolve: () => void } | undefined;
  let compacting = false;
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    idleTimeout: 120,
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/messages") {
        return new Response("No fixture route", { status: 404 });
      }
      const data = fields(await request.json());
      if (data.model !== model) return new Response("Unexpected fixture model", { status: 400 });
      const id = `msg_goal_fixture_${requests.length + 1}`;
      const lastUser = blocks(data.messages).findLast(({ role }) => role === "user");
      const input = textContent(lastUser?.content);
      const startupSkill =
        input.startsWith("Compress into one routing hint of at most 12 words:") &&
        input
          .trimEnd()
          .endsWith(
            "Skill: conversation-test-fixture\nDescription: Exercise a native person-typed skill command."
          );
      if (compacting) {
        requests.push({ id, input, phase: "compaction" });
      } else if (startupSkill) {
        requests.push({ id, input, phase: "startup" });
      } else {
        if (!prompts.some((prompt) => input.includes(prompt))) {
          requests.push({ id, input, phase: "unexpected" });
          return new Response("Unexpected fixture prompt", { status: 400 });
        }
        requests.push({ id, input, phase: "turn" });
        if (hold !== undefined && input.includes(holdPrompt)) await hold.promise;
      }
      const reply = compacting
        ? summary
        : startupSkill
          ? "Use when a person invokes the native fixture skill."
          : "Paper kite fixture acknowledgment.";
      const usage = { input_tokens: 16, output_tokens: 5 };
      if (data.stream !== true) {
        return Response.json({
          id,
          type: "message",
          model,
          role: "assistant",
          content: [{ type: "text", text: reply }],
          stop_reason: "end_turn",
          stop_sequence: null,
          usage,
        });
      }
      const events = [
        {
          type: "message_start",
          message: {
            id,
            type: "message",
            model,
            role: "assistant",
            content: [],
            stop_reason: null,
            stop_sequence: null,
            usage,
          },
        },
        { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
        { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: reply } },
        { type: "content_block_stop", index: 0 },
        {
          type: "message_delta",
          delta: { stop_reason: "end_turn", stop_sequence: null },
          usage: { output_tokens: 5 },
        },
        { type: "message_stop" },
      ];
      return new Response(
        events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
        { headers: { "Content-Type": "text/event-stream" } }
      );
    },
  });
  return {
    url: server.url.origin,
    requests,
    hold() {
      hold = Promise.withResolvers<void>();
    },
    release() {
      hold?.resolve();
      hold = undefined;
    },
    compact(enabled) {
      compacting = enabled;
    },
    stop() {
      hold?.resolve();
      server.stop(true);
    },
  };
}

function sessionPath(session: string, suffix: string): string {
  return `/api/v1/agents/${encodeURIComponent(session)}/${suffix}`;
}

type Send = { id: string; url: string; request: Fields; source: string };

async function send(page: Page, origin: string, session: string, command: string): Promise<Send> {
  const composer = page.getByTestId("agent-composer");
  await composer.locator("textarea").fill(command);
  const path = sessionPath(session, "messages");
  const [response] = await Promise.all([
    page.waitForResponse(
      (response) => {
        const url = new URL(response.url());
        return (
          url.origin === origin &&
          response.request().method() === "POST" &&
          (url.pathname === path || url.pathname === path.replace("/v1/", "/v2/"))
        );
      },
      { timeout }
    ),
    composer.getByRole("button", { name: "Send", exact: true }).click(),
  ]);
  const value = fields(await response.json());
  assert.equal(response.status(), 201, `Composer POST ${command}: ${JSON.stringify(value)}`);
  assert.equal(value.body, command, "Dispatch stored the command the composer sent");
  assert.equal(value.target, `session:${session}`);
  assert.ok(typeof value.id === "string" && value.id !== "", "Dispatch returned the message ID");
  const request = fields(response.request().postDataJSON());
  assert.equal(request.body, command);
  assert.equal(request.delivery, "steer");
  const source = response.request().headers()["dispatch-message-source"];
  assert.equal(source, "live-view");
  return { id: value.id, url: response.url(), request, source };
}

async function commandReply(
  page: Page,
  rig: Rig,
  session: string,
  sent: Send,
  outcome: "ran" | "refused"
): Promise<string> {
  const endpoint = rig.url + sessionPath(session, "answers?command_outcomes=true");
  await waitFor(
    `terminal receipt for ${sent.id}`,
    async () => {
      const response = await page.request.get(endpoint, { timeout });
      assert.equal(response.status(), 200, "Read command outcomes as the sending person");
      const answer = fields(await response.json());
      assert.equal(answer.session_id, session);
      const item = blocks(answer.items).find(({ id }) => id === sent.id);
      if (item?.command_outcome === undefined || item.command_outcome === "not_known") {
        return undefined;
      }
      assert.equal(item.command_outcome, outcome);
      return item;
    },
    timeout
  );
  const response = await page.request.get(rig.url + sessionPath(session, "messages"), { timeout });
  assert.equal(response.status(), 200, "Read the stored reply as the sending person");
  const row = blocks(await response.json()).find(({ message }) => fields(message).id === sent.id);
  const reply = blocks(row?.replies).findLast(
    ({ author, body }) =>
      fields(author).kind === "session" &&
      fields(author).id === session &&
      !text(body).endsWith("Its output follows in another reply.")
  );
  const body = text(reply?.body).trim();
  assert.ok(body, `Expected a reply from session ${session} to ${sent.id}`);
  return body;
}

async function seedMembership(dsn: URL, work: string, rig: Rig): Promise<void> {
  const stackLog = await readFile(join(work, "stack.log"), "utf8");
  const database = /^Dispatch database\s+(session_delivery_\d+_[a-f0-9]{6})$/m.exec(stackLog)?.[1];
  assert.ok(
    database?.startsWith(`session_delivery_${rig.stackPid}_`),
    "Use only the database created by this stack"
  );
  const target = new URL(dsn);
  target.pathname = `/${database}`;
  const env = { PATH: process.env.PATH };
  const seed = Bun.spawnSync(
    [
      "psql",
      "-XqAt",
      "--dbname",
      target.href,
      "-v",
      "ON_ERROR_STOP=1",
      "-v",
      `owner=${rig.person}`,
      "-v",
      `pi=${rig.pi.id}`,
      "-v",
      `claude=${rig.cc.id}`,
      "-v",
      `reader=${restricted}`,
    ],
    {
      env,
      stdin: Buffer.from(`
      insert into people(email, member_kind) values (:'reader', 'restricted');
      insert into session_owners(session_id, login) values (:'pi', :'owner'), (:'claude', :'owner');
      select member_kind from people where email = :'reader';
      select count(*) from session_owners where login = :'owner' and session_id in (:'pi', :'claude');
    `),
    }
  );
  assert.equal(seed.exitCode, 0, "Seed fixture membership in the disposable database");
  assert.equal(seed.stdout.toString().trim(), "restricted\n2");
}

async function prove(
  rig: Rig,
  work: string,
  evidence: string,
  dsn: URL,
  chromium: string | undefined,
  baseline: boolean,
  fixture: ModelFixture,
  signal: AbortSignal,
  record: (name: string, details: unknown) => void
): Promise<number> {
  for (const address of [rig.url, rig.listener, fixture.url]) {
    const url = new URL(address);
    assert.equal(url.protocol, "http:");
    assert.equal(url.hostname, "127.0.0.1");
    assert.equal(url.origin, address);
  }
  assert.notEqual(rig.pi.id, rig.cc.id);
  for (const file of [rig.pi.fifo, rig.pi.rpcLog, dirname(rig.pi.transcript)]) {
    assert.ok((await realpath(file)).startsWith(`${work}/`), "Runtime files belong to this run");
  }
  assert.ok((await stat(rig.pi.fifo)).isFIFO());
  const state = () => rpc(rig.pi, { type: "get_state" }, "response", signal);
  const readGoal = async () => {
    const data = await rpc(rig.pi, { type: "goal", op: "get" }, "response", signal);
    assert.ok(Object.hasOwn(data, "goal"), "The runtime returned its goal field");
    return data.goal;
  };
  const activeGoal = async (objective: string) => {
    const goal = fields(await readGoal());
    assert.equal(goal.objective, objective);
    assert.equal(goal.status, "active");
    assert.ok(typeof goal.id === "string" && goal.id !== "", "The runtime assigned a goal ID");
    return { id: goal.id, objective: goal.objective, status: goal.status };
  };
  const seen = (word: string) =>
    fixture.requests.filter(({ phase, input }) => phase === "turn" && input.includes(word));
  const journal = new Journal(rig.pi.transcript);
  const oneTurn = async (objective: string, sent: Send) => {
    const modelRequest = await waitFor(
      `the local model to receive ${objective}`,
      async () => seen(objective)[0],
      timeout,
      signal
    );
    await idle(rig.pi, signal);
    assert.equal(seen(objective).length, 1, "The objective was sent to the model once");
    const row = (await journal.read()).find(({ message }) => {
      const value = fields(message);
      return (
        value.role === "user" && value.tag === sent.id && textContent(value.content) === objective
      );
    });
    assert.ok(row, `The runtime recorded ${sent.id} as the objective's user turn`);
    return { id: modelRequest.id, journalLine: row.line };
  };
  await seedMembership(dsn, work, rig);
  return withBrowser(
    rig.url,
    rig.person,
    chromium,
    join(evidence, "browser.zip"),
    signal,
    async (view) => {
      await view.open(rig.pi.id);
      const page = view.page;
      const thread = page.getByTestId("agent-thread");
      const submit = (command: string) => send(page, rig.url, rig.pi.id, command);
      const reply = (sent: Send, outcome: "ran" | "refused") =>
        commandReply(page, rig, rig.pi.id, sent, outcome);
      const checkModel = async () => {
        const currentModel = await reply(await submit("/model"), "ran");
        const selected = fields((await state()).model);
        assert.equal(selected.id, model);
        assert.equal(selected.provider, "anthropic");
        assert.ok(
          currentModel.includes(`anthropic/${model}`),
          "/model describes the runtime model"
        );
        record("/model uses the command path", { currentModel });
      };
      assert.equal(
        (await state()).sessionId,
        rig.pi.id,
        "Read back the browser's actual target session"
      );
      assert.equal(await readGoal(), null);
      if (baseline) {
        record("initial RPC goal is empty", { session: rig.pi.id, goal: null });
        await checkModel();
        const sent = await submit(`/goal ${initialObjective}`);
        const body = await reply(sent, "refused");
        assert.equal(body, terminalOnly);
        await thread.getByText(body, { exact: true }).waitFor({ timeout });
        assert.equal(await readGoal(), null);
        assert.equal(seen(initialObjective).length, 0);
        assert.deepEqual(
          fixture.requests.filter(({ phase }) => phase === "unexpected"),
          []
        );
        record("baseline typed /goal refused by the previous host", { sent, body, goal: null });
        return 1;
      }
      const advertised = await waitFor(
        "the live session's goal command catalog entry",
        async () =>
          view.frames
            .filter(({ frame }) => frame.kind === "commands")
            .flatMap(({ frame }) => blocks(frame.commands))
            .find(({ name }) => name === "goal"),
        timeout,
        signal
      );
      assert.notEqual(
        advertised.terminalOnly,
        true,
        "The live catalog offers /goal to this composer"
      );
      const empty = await reply(await submit("/goal show"), "ran");
      assert.match(empty, /no goal set/i);
      await thread.getByText(empty, { exact: true }).waitFor({ timeout });
      assert.equal(await readGoal(), null);
      record("initial /goal show reads empty goal", { advertised, empty, goal: null });

      const created = await submit(`/goal ${initialObjective}`);
      const firstTurn = await oneTurn(initialObjective, created);
      const firstGoal = await activeGoal(initialObjective);
      record("bare /goal starts one model turn and remains active", {
        created,
        firstTurn,
        firstGoal,
      });

      const shown = await reply(await submit("/goal show"), "ran");
      assert.ok(shown.includes(initialObjective), "Show reports the active objective");
      assert.deepEqual(await activeGoal(initialObjective), firstGoal);
      assert.equal(seen(initialObjective).length, 1);
      record("/goal show preserves the active goal", { shown, firstGoal });

      const refused = await reply(await submit(`/goal ${rejectedObjective}`), "refused");
      assert.match(refused, /goal mode is already active/i);
      await thread.getByText(refused, { exact: true }).waitFor({ timeout });
      assert.deepEqual(await activeGoal(initialObjective), firstGoal);
      assert.equal(seen(rejectedObjective).length, 0);
      record("bare objective refuses to replace an active goal", { refused, firstGoal });

      const replacement = await submit(`/goal set ${newObjective}`);
      const replacedTurn = await oneTurn(newObjective, replacement);
      const replaced = await activeGoal(newObjective);
      assert.notEqual(replaced.id, firstGoal.id, "The native replacement starts another goal");
      record("/goal set replaces the active goal and starts its first turn", {
        replacement,
        replacedTurn,
        replaced,
      });

      fixture.hold();
      try {
        await submit(holdPrompt);
        await waitFor(
          "the model to hold the fixture turn",
          async () => seen(holdPrompt)[0],
          timeout,
          signal
        );
        assert.equal((await state()).isStreaming, true, "The existing model turn is running");
        const busy = await submit(`/goal set ${queuedObjective}`);
        const steering = await waitFor(
          "the objective in the runtime steering queue",
          async () => {
            const current = await state();
            assert.equal(current.isStreaming, true, "The original model turn is still running");
            const queued = fields(current.queuedMessages).steering;
            return Array.isArray(queued) &&
              queued.some((item) => text(item).includes(queuedObjective))
              ? queued
              : undefined;
          },
          timeout,
          signal
        );
        assert.equal(
          seen(queuedObjective).length,
          0,
          "The queued turn has not reached the model yet"
        );
        fixture.release();
        const queuedTurn = await oneTurn(queuedObjective, busy);
        const queued = await activeGoal(queuedObjective);
        assert.notEqual(queued.id, replaced.id);
        record("busy Send steers the objective after the held model turn", {
          busy,
          steering,
          queuedTurn,
          queued,
        });
      } finally {
        fixture.release();
      }

      const allowed = await submit("/goal show");
      assert.ok((await reply(allowed, "ran")).includes(queuedObjective));
      const beforeDenial = await activeGoal(queuedObjective);
      const modelTurnsBeforeDenial = fixture.requests.length;
      assert.equal(replacement.url, allowed.url);
      const denied = await page.request.post(replacement.url, {
        headers: {
          "X-Dispatch-User": restricted,
          "Dispatch-Message-Source": replacement.source,
          "Idempotency-Key": crypto.randomUUID(),
        },
        data: replacement.request,
        timeout,
      });
      const refusal = fields(await denied.json());
      assert.equal(denied.status(), 403);
      assert.equal(refusal.code, "RESTRICTED_MEMBER");
      assert.deepEqual(await activeGoal(queuedObjective), beforeDenial);
      assert.equal(fixture.requests.length, modelTurnsBeforeDenial);
      record("restricted non-owner cannot send on the same composer route", {
        status: denied.status(),
        refusal,
        goal: beforeDenial,
      });

      await checkModel();

      const beforeCompact = (await journal.read()).length;
      fixture.compact(true);
      try {
        const compact = await submit("/compact");
        const compacted = await waitFor(
          "new native compaction in the session journal",
          async () =>
            (await journal.read())
              .slice(beforeCompact)
              .find((row) => row.type === "compaction" && text(row.summary).includes(summary)),
          timeout,
          signal
        );
        await idle(rig.pi, signal);
        const report = await reply(compact, "ran");
        assert.ok(fixture.requests.some(({ phase }) => phase === "compaction"));
        record("/compact writes the local model's summary in the runtime journal", {
          compact,
          report,
          line: compacted.line,
          summary: compacted.summary,
        });
      } finally {
        fixture.compact(false);
      }

      await view.open(rig.cc.id);
      const requestsBeforeUnsupported = fixture.requests.length;
      const unsupported = await send(page, rig.url, rig.cc.id, "/goal show");
      const unsupportedReply = await commandReply(page, rig, rig.cc.id, unsupported, "refused");
      assert.match(
        unsupportedReply,
        /(?:unknown|unrecognized|unsupported|no such)\s+(?:slash\s+)?command.*\bgoal\b|(?:command\s+)?\/goal\b.*(?:not available|not supported|does not exist)/is
      );
      await thread.getByText(unsupportedReply, { exact: true }).waitFor({ timeout });
      assert.equal(fixture.requests.length, requestsBeforeUnsupported);
      assert.deepEqual(await activeGoal(queuedObjective), beforeDenial);
      record("unsupported Claude Code session refuses /goal explicitly", {
        unsupported,
        unsupportedReply,
      });
      assert.deepEqual(
        fixture.requests.filter(({ phase }) => phase === "unexpected"),
        []
      );
      return 0;
    }
  );
}

async function main(): Promise<number> {
  const { values } = parseArgs({
    options: {
      baseline: { type: "boolean" },
      chromium: { type: "string" },
      evidence: { type: "string" },
      help: { type: "boolean" },
      omp: { type: "string" },
    },
  });
  if (values.help) {
    console.log(
      "bun scripts/e2e/dispatch-agent-goal.ts [--baseline] [--omp PATH] [--chromium PATH] [--evidence DIRECTORY]"
    );
    return 0;
  }
  const omp = values.omp ?? process.env.LEGION_TEST_OMP;
  const tmp = process.env.TMPDIR;
  assert.ok(omp && isAbsolute(omp), "Set --omp or LEGION_TEST_OMP to an absolute executable path");
  assert.ok(tmp && isAbsolute(tmp), "Set TMPDIR to an absolute scratch directory");
  const rawDsn = process.env.LEGION_TEST_PG_DSN;
  assert.ok(rawDsn, "Set LEGION_TEST_PG_DSN to the disposable runner PostgreSQL");
  const dsn = new URL(rawDsn);
  assert.ok(dsn.protocol === "postgres:" || dsn.protocol === "postgresql:");
  assert.ok(
    dsn.hostname === "127.0.0.1" || dsn.hostname === "localhost",
    "The fixture database server must be on loopback"
  );
  for (const name of ["host", "hostaddr", "service"]) assert.ok(!dsn.searchParams.has(name));
  dsn.hostname = "127.0.0.1";
  const root = resolve(import.meta.dir, "../..");
  const baseline = values.baseline ?? false;
  const parent = await realpath(values.evidence ?? tmp);
  const evidence = await mkdtemp(join(parent, "dispatch-agent-goal."));
  const work = await mkdtemp(join(await realpath(tmp), "goal-stack."));
  console.log(`Evidence ${evidence}`);
  const pin = baseline
    ? oldPin
    : (await readFile(join(root, ".omp-pin"), "utf8")).trim().split("@").at(-1);
  assert.ok(pin, "Read the host revision from the release pin");
  const versionRun = Bun.spawnSync([omp, "--version"], {
    env: { HOME: work, PATH: process.env.PATH },
  });
  const version = versionRun.stdout.toString().trim().split("\n")[0];
  assert.equal(versionRun.exitCode, 0, "Read the host version");
  assert.equal(version?.replace(/^omp[ /]/, "").split("-sami.")[0], pin.split("-sami.")[0]);
  if (!baseline) assert.notEqual(pin, oldPin, "The candidate still pins the baseline runtime");
  const executableHash = new Bun.CryptoHasher("sha256");
  for await (const chunk of Bun.file(omp).stream()) executableHash.update(chunk);
  const executableSHA256 = executableHash.digest("hex");
  const key = join(work, "synthetic-key");
  await writeFile(key, "goal-fixture-loopback-only\n", { mode: 0o600 });
  const fixture = modelFixture();
  const env = {
    PATH: process.env.PATH,
    HOME: process.env.HOME,
    TMPDIR: tmp,
    GOCACHE: process.env.GOCACHE,
    GOMODCACHE: process.env.GOMODCACHE,
    GOMAXPROCS: process.env.GOMAXPROCS,
    GOPROXY: process.env.GOPROXY,
    BUN_INSTALL_CACHE_DIR: process.env.BUN_INSTALL_CACHE_DIR,
    LEGION_TEST_PG_DSN: dsn.href,
    ANTHROPIC_BASE_URL: fixture.url,
    SESSION_DELIVERY_EVIDENCE_DIR: work,
    SESSION_DELIVERY_OMP: omp,
    SESSION_DELIVERY_MODEL: model,
    SESSION_DELIVERY_MODEL_KEY_FILE: key,
  };
  const stack = Bun.spawn(
    [
      "bash",
      join(import.meta.dir, "envoy-session-delivery.sh"),
      "--serve",
      "--conversation-fixtures",
    ],
    {
      cwd: root,
      env,
      stdin: "ignore",
      stdout: Bun.file(join(work, "stack.log")),
      stderr: "inherit",
    }
  );
  const cancel = new AbortController();
  let stopping = false;
  void stack.exited.then((status) => {
    if (!stopping)
      cancel.abort(new Error(`The loopback stack exited ${status}. See ${work}/stack.log`));
  });
  const interrupt = () => cancel.abort(new Error("The browser proof was interrupted"));
  process.on("SIGINT", interrupt);
  process.on("SIGTERM", interrupt);
  const expectedCases = baseline ? 3 : 10;
  const cases: { name: string; details: unknown }[] = [];
  const record = (name: string, details: unknown) => {
    cases.push({ name, details });
    console.log(
      `${baseline && cases.length === expectedCases ? "CONTROL CAUGHT" : "PASS"} ${name}`
    );
  };
  let status = 2;
  let failure: string | undefined;
  try {
    const manifest = join(work, "conversation.json");
    const rig = await waitFor(
      "the isolated live-view stack",
      async () => {
        const file = Bun.file(manifest);
        return (await file.exists()) ? ((await file.json()) as Rig) : undefined;
      },
      720_000,
      cancel.signal
    );
    assert.equal(rig.stackPid, stack.pid);
    status = await prove(
      rig,
      work,
      evidence,
      dsn,
      values.chromium,
      baseline,
      fixture,
      cancel.signal,
      record
    );
    assert.equal(cases.length, expectedCases, "The selected run accounted for every case");
  } catch (error) {
    status = 2;
    failure = error instanceof Error ? error.message : String(error);
    console.error(`FAIL ${failure}`);
  } finally {
    stopping = true;
    fixture.release();
    stack.kill("SIGTERM");
    const ended = await Promise.race([stack.exited, sleep(95_000, "timeout", { ref: false })]);
    fixture.stop();
    process.off("SIGINT", interrupt);
    process.off("SIGTERM", interrupt);
    if (ended !== 0 && ended !== 143) {
      if (ended === "timeout") stack.unref();
      failure ??= `Loopback stack cleanup ended with ${ended}. See ${work}/stack.log`;
      status = 2;
    }
    const log = Bun.file(join(work, "stack.log"));
    if (await log.exists()) await Bun.write(join(evidence, "stack.log"), log);
    const report = {
      baseline,
      pin,
      version,
      executableSHA256,
      status,
      cases,
      failure,
      modelRequests: fixture.requests,
    };
    await writeFile(join(evidence, "report.json"), `${JSON.stringify(report, null, 2)}\n`, {
      mode: 0o600,
    });
    console.log(`${cases.length}/${expectedCases} cases recorded, exit ${status}`);
  }
  return status;
}

try {
  process.exitCode = await main();
} catch (error) {
  console.error(error instanceof Error ? error.message : error);
  process.exitCode = 2;
}
