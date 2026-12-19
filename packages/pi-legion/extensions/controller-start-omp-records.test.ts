import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { cp, mkdir, readFile, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  dispatchCliLive,
  useDispatchCliDirectories,
} from "@legion/envoy-client/test/dispatch-cli-live";
import { type DispatchStack, dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import {
  ompNatsGuard,
  ownMessages,
  type Request,
  runLegionPane,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { writtenLines } from "@legion/test-fixtures/transcript-lines";
import { z } from "zod";
import { REREAD_ENTRY } from "../src/controller-open-records";
import type { ControllerHostObservation } from "../test/controller-partial-host-observer";
import {
  type ClosedRequest,
  closeRequest,
  createRecordsFixture,
  DISPATCH_PROJECT,
  expectTheRecords,
  fileRequest,
  PEER_SESSION,
  type PersonRequest,
  placesOutsideTheReread,
  REREAD_OFF_EXTENSION,
  rereadArm,
  rereadIn,
  useControllerDispatchServer,
} from "../test/controller-start-omp-records-support";
import {
  COLD_PANE_GUARD_MS,
  CONTROLLER_EXTENSIONS,
  conversation,
  createControllerFixture,
  newHold,
  PROJECT,
  recordProof,
  START_MESSAGE,
  START_MESSAGE_JSON,
} from "../test/controller-start-omp-support";

const REQUEST_PERSON = "alice";
const { skip, setup } = ompNatsGuard();
const { cleanup, startDaemonController } = createControllerFixture();
const { dispatchListener, startCaseDispatch } = createRecordsFixture({
  cleanup,
  person: REQUEST_PERSON,
  server: () => dispatchServer(),
});
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);
const recordsDirectories = useDispatchCliDirectories();
const dispatchServer = useControllerDispatchServer();

const CONTROLLER_OBSERVER = path.resolve(
  import.meta.dir,
  "../test/controller-partial-host-observer.ts"
);
const CONTROLLER_OBSERVER_ID = "fixture.controller-partial-host";
const CONTROLLER_TRANSCRIPT_MIN_BYTES = 1536 * 1024;
const CONTROLLER_TAIL_WINDOW_BYTES = 512 * 1024;

const RereadDataSchema = z.object({
  after: z.string(),
  text: z.string(),
  readAt: z.string(),
});

function controllerEntries(text: string): Record<string, unknown>[] {
  return writtenLines(text, "gone").map((line) => JSON.parse(line));
}

function controllerRereads(text: string): z.infer<typeof RereadDataSchema>[] {
  return controllerEntries(text)
    .filter((entry) => entry.type === "custom" && entry.customType === REREAD_ENTRY)
    .map((entry) => RereadDataSchema.parse(entry.data));
}

async function controllerHostRows(file: string, arm: string): Promise<ControllerHostObservation[]> {
  return writtenLines(await readFile(file, "utf8"), "alive")
    .map((line): ControllerHostObservation => JSON.parse(line))
    .filter((row) => row.arm === arm);
}

function controllerFullInput(text: string): string {
  return text
    .split("\n")
    .map((line) => {
      if (line === "") return line;
      const entry = JSON.parse(line);
      if (entry.type !== "compaction") return line;
      delete entry.resume;
      return JSON.stringify(entry);
    })
    .join("\n");
}

async function controllerPrivateSnapshot(root: string, transcript: string, copy: string) {
  await mkdir(copy, { recursive: true });
  const parts = [
    ["state", path.join(root, "state")],
    ["user-state", path.join(root, "home/.local/state")],
    ["dispatch", path.join(root, "home/.omp/agent/dispatch")],
    ["artifacts", transcript.slice(0, -".jsonl".length)],
  ] as const;
  for (const [name, live] of parts) {
    try {
      await cp(live, path.join(copy, name), { recursive: true });
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }
  }
  return async () => {
    for (const [name, live] of parts) {
      await rm(live, { recursive: true, force: true });
      try {
        await cp(path.join(copy, name), live, { recursive: true });
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
      }
    }
  };
}

async function controllerResumeRecord(text: string) {
  const entries = controllerEntries(text);
  expect(
    entries.filter((entry) => entry.type === "compaction" && entry.resume !== undefined)
  ).toHaveLength(1);
  const compaction = entries.findLast((entry) => entry.type === "compaction");
  await recordProof({ when: "the newest actual RPC compaction", compaction: compaction ?? null });
  const compact = z
    .looseObject({
      id: z.string(),
      firstKeptEntryId: z.string(),
      resume: z.looseObject({
        builtAt: z.number().int(),
        ids: z.looseObject({}),
        reducers: z.looseObject({
          digest: z.string(),
          states: z.record(z.string(), z.string()),
        }),
      }),
    })
    .parse(compaction);
  const encodedRecord = JSON.stringify(compaction?.resume);
  const ids = Object.keys(compact.resume.reducers.states);
  const families: Record<string, { states: number; encodedStateBytes: number }> = {};
  for (const [name, prefix] of [
    ["core", "core."],
    ["envoy", "pi-envoy."],
    ["legion", "pi-legion."],
    ["observer", CONTROLLER_OBSERVER_ID],
  ] as const) {
    const states = Object.entries(compact.resume.reducers.states).filter(([id]) =>
      id.startsWith(prefix)
    );
    families[name] = {
      states: states.length,
      encodedStateBytes: states.reduce(
        (sum, [, state]) => sum + Buffer.byteLength(state, "utf8"),
        0
      ),
    };
  }
  const cut = compact.firstKeptEntryId || compact.id;
  let offset = 0;
  let cutOffset: number | undefined;
  for (const line of writtenLines(text, "gone")) {
    if (JSON.parse(line).id === cut) cutOffset = offset;
    offset += Buffer.byteLength(line, "utf8") + 1;
  }
  if (cutOffset === undefined) throw new Error("the actual compaction's kept entry is absent");
  return {
    builtAt: compact.resume.builtAt,
    encodedRecord,
    bytes: Buffer.byteLength(encodedRecord, "utf8"),
    ids,
    families,
    tailBytes: Buffer.byteLength(text, "utf8") - cutOffset,
  };
}

async function controllerFirstRequestProof(
  rows: readonly ControllerHostObservation[],
  request: Request,
  controller: string,
  partial: boolean,
  cursor: string,
  now: number
) {
  const observed = rows.filter((row) => row.session === controller);
  const boundary = observed.findIndex((row) => row.phase === "provider.request");
  const window = observed.slice(0, boundary + 1);
  await recordProof({
    when: partial
      ? "the partial controller's first request"
      : "the independent full controller's first request",
    rows,
    providerMessages: ownMessages(request.body),
  });
  expect(boundary, "the actual first provider boundary was not observed").toBeGreaterThanOrEqual(0);
  expect(new Set(rows.map((row) => row.pid)).size).toBe(1);
  expect(
    observed.every(
      (row) =>
        row.agent?.kind === "main" ||
        (row.phase.startsWith("admission.") && row.agent === undefined)
    )
  ).toBe(true);
  expect(rows.filter((row) => row.phase.endsWith(".error"))).toEqual([]);
  const messagesSha256 = createHash("sha256")
    .update(JSON.stringify(request.body.messages))
    .digest("hex");
  expect(window.at(-1)?.messagesSha256).toBe(messagesSha256);
  for (const row of window) {
    expect(row.loaded, `${row.phase}: actual history state`).toBe(!partial);
    expect(row.loads, `${row.phase}: actual manager constructor counters`).toEqual({
      partial: partial ? 1 : 0,
      full: partial ? 0 : 1,
      history: 0,
      recovery: 0,
    });
    expect(row.fences, row.phase).toBe(0);
    expect(row.fenceOperations, row.phase).toEqual({});
    expect(row.fallbacks, row.phase).toEqual({});
  }
  const admitted = window.findIndex((row) => row.phase === "admission.end");
  const firstHook = window.findIndex((row) => row.phase === "hook.begin");
  expect(
    admitted,
    "the SDK's actual admission must finish before plugin hooks"
  ).toBeGreaterThanOrEqual(0);
  expect(admitted).toBeLessThan(firstHook);
  for (const extension of CONTROLLER_EXTENSIONS) {
    for (const hook of ["session_start", "resources_discover", "before_agent_start", "context"]) {
      const begins = window.filter(
        (row) => row.phase === "hook.begin" && row.extension === extension && row.hook === hook
      );
      const ends = window.filter(
        (row) => row.phase === "hook.end" && row.extension === extension && row.hook === hook
      );
      expect(begins.length, `${extension}: actual ${hook} must run`).toBeGreaterThan(0);
      expect(ends.map((row) => row.handler)).toEqual(begins.map((row) => row.handler));
    }
  }
  const reads = window.filter((row) => row.phase === "controller.read");
  expect(reads.length, "the controller must read its actual canonical reducer").toBeGreaterThan(0);
  for (const row of reads) {
    expect(row.canonical, "a lookalike reducer is not the registered controller reader").toBe(true);
    expect(
      z.looseObject({ before: z.boolean(), readAt: z.string() }).parse(row.answer)
    ).toMatchObject({
      before: false,
      readAt: cursor,
    });
  }
  const dispatchReads = window
    .filter((row) => row.phase === "controller.dispatch.read")
    .map((row) => row.url);
  expect(dispatchReads.length).toBe(2);
  expect(
    dispatchReads.some(
      (url) => new URL(url!, "http://proof.invalid").searchParams.get("closed_since") === cursor
    )
  ).toBe(true);
  const writes = window
    .filter((row) => row.phase === "reread.append")
    .map((row) => RereadDataSchema.parse(row.data));
  const newest = rereadIn(request).rereads.at(-1);
  if (newest === undefined) throw new Error("the first request carried no re-read");
  expect(writes).toEqual([
    {
      after: `user@${now}`,
      text: newest,
      readAt: new Date(now).toISOString(),
    },
  ]);
  const context = window
    .filter(
      (row) =>
        row.phase === "hook.end" &&
        row.extension === CONTROLLER_EXTENSIONS[1] &&
        row.hook === "context"
    )
    .map((row) => ({ handler: row.handler, input: row.input, output: row.output }));
  expect(context.at(-1)?.output?.rereads.at(-1)?.after).toBe(writes[0]?.after);
  return {
    messagesSha256,
    reads: reads.map((row) => ({ query: row.query, answer: row.answer, canonical: row.canonical })),
    dispatchReads,
    writes,
    context,
    rereads: rereadIn(request).rereads,
  };
}

async function expectNoControllerReads(rows: readonly ControllerHostObservation[], when: string) {
  await recordProof({ when, rows });
  expect(
    rows.filter(
      (row) =>
        row.phase === "controller.read" ||
        row.phase === "controller.read.error" ||
        row.phase === "controller.dispatch.read" ||
        row.phase === "reread.append"
    )
  ).toEqual([]);
  expect(rows.filter((row) => row.phase.endsWith(".error"))).toEqual([]);
  const contexts = rows.filter((row) => row.phase === "hook.end" && row.hook === "context");
  for (const extension of CONTROLLER_EXTENSIONS) {
    const actual = contexts.filter((row) => row.extension === extension);
    expect(actual.length, `${when}: the actual ${extension} context hook must run`).toBeGreaterThan(
      0
    );
    for (const row of actual) expect(row.output?.rereads).toEqual([]);
  }
  expect(rows.some((row) => row.phase === "provider.request")).toBe(true);
}

test.skipIf(skip || !dispatchStackEnabled)(
  "a person's requests are labelled issues on a real Dispatch, and the first model request after a compaction, a resume and a new session holds the open one and the ones closed since the last read with their outcomes",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let stack: DispatchStack | undefined;
    const running = (): DispatchStack => {
      if (stack === undefined) throw new Error("the Dispatch stack did not start");
      return stack;
    };
    const live = dispatchCliLive({
      stack: () => stack,
      session: PEER_SESSION,
      person: REQUEST_PERSON,
      spec: "",
      directories: recordsDirectories,
    });
    const listener = await dispatchListener(setup().nats);
    const rereadOff = path.join(recordsDirectories.state, "reread-off.ts");
    const rereadOffFrom = path.join(recordsDirectories.state, "reread-off-from");
    if (rereadArm === "off") await writeFile(rereadOff, REREAD_OFF_EXTENSION);
    const proofRoot = path.join(recordsDirectories.state, "controller-partial-host");
    await mkdir(proofRoot, { recursive: true });
    const runtimeRecord =
      process.env.LEGION_TEST_CONTROLLER_RUNTIME_RECORD ?? path.join(proofRoot, "runtime.jsonl");
    await mkdir(path.dirname(runtimeRecord), { recursive: true });
    await writeFile(runtimeRecord, "");
    const observerEnvironment = {
      LEGION_TEST_CONTROLLER_RUNTIME_RECORD: runtimeRecord,
      LEGION_TEST_CONTROLLER_PLUGIN_ENTRIES: JSON.stringify(CONTROLLER_EXTENSIONS),
    };
    await recordProof({
      when: "the actual-host controller observer",
      runtimeRecord,
      observer: CONTROLLER_OBSERVER,
      observerSha256: createHash("sha256")
        .update(await readFile(CONTROLLER_OBSERVER))
        .digest("hex"),
    });
    const ready = newHold();
    let sid: string | undefined;
    const session = await startDaemonController(
      {
        ready,
        onRoleClaim: (claimed) => {
          sid = claimed;
        },
        listener: listener.route,
        fault: listener.fault,
        config: ["compaction:", "  enabled: false", "  keepRecentTokens: 1"],
      },
      {
        extensions: [...(rereadArm === "off" ? [rereadOff] : []), CONTROLLER_OBSERVER],
        environment: async (base) => {
          stack = await startCaseDispatch(recordsDirectories, base);
          cleanup.push(() => running().stop());
          await live.asPerson("POST", "/api/v1/projects", {
            key: DISPATCH_PROJECT,
            name: "Legion open records",
          });
          return {
            LEGION_ROLE_PROFILE: "rebuilt",
            DISPATCH_URL: running().url,
            DISPATCH_TOKEN: running().token,
            LEGION_TEST_REREAD_OFF_FROM: rereadOffFrom,
            ...observerEnvironment,
            LEGION_TEST_CONTROLLER_ARM: "generation",
          };
        },
      }
    );
    const settles = async (what: string, assertWaiting?: () => void): Promise<void> => {
      let pending = false;
      let done = false;
      let failure: { readonly error: unknown } | undefined;
      await session.until(what, () => {
        assertWaiting?.();
        if (failure !== undefined) throw failure.error;
        if (done) return true;
        if (!pending) {
          pending = true;
          void session.state().then(
            (state) => {
              done = state.isSettled;
              pending = false;
            },
            (error: unknown) => {
              failure = { error };
              pending = false;
            }
          );
        }
        return undefined;
      });
    };

    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const controller = await session.until("the controller role's claim", () => sid);
    listener.hold(controller);
    // Send through Dispatch while the daemon still holds the startup sequence.
    const earlyWords = `REQUEST-DONE-${randomUUID().slice(0, 8)}: please look at the board.`;
    const early = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: earlyWords, delivery: "steer" }
    );
    const frame = await session.until(
      "Dispatch's early delivery",
      () => listener.held(controller)[0]
    );
    const afterStart = Promise.withResolvers<void>();
    const delivering = listener.deliverUntilSettled(controller, frame, {
      deliveries: 2,
      before: (delivery) => {
        if (delivery === 2) return afterStart.promise;
      },
    });
    const earlyOutcome = await session.until(
      "the early request to wait in the relay",
      () => delivering.answers[0] ?? (session.turns.length > 0 ? "started a turn" : undefined)
    );
    expect(earlyOutcome).toBe("nak");
    expect(session.turns).toHaveLength(0);
    ready.release();
    await session.state();
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
    // The process's first request reads the records, and the project holds none yet.
    expect(rereadIn(start.request).rereads.at(-1)).toContain("- None is open.");
    start.reply("Start procedure done.");
    await settles("the startup turn to settle");
    afterStart.resolve();

    // Three requests a person sends: each is the turn it starts, and the controller files each as
    // an issue with the label before it ends the turn.
    const requests: PersonRequest[] = [];
    for (const label of ["DONE", "DECLINED", "OPEN"]) {
      const words =
        label === "DONE"
          ? earlyWords
          : `REQUEST-${label}-${randomUUID().slice(0, 8)}: please look at the board.`;
      const sent =
        label === "DONE"
          ? early
          : await live.asPerson<{ readonly id: string }>(
              "POST",
              `/api/v1/agents/${controller}/messages`,
              { body: words, delivery: "steer" }
            );
      const turn = await session.nextTurn(`the model request of the person's ${label} request`);
      await recordProof({
        when: `the model request of the person's ${label} request`,
        message: sent.id,
      });
      expect(rereadIn(turn.request).rest).toContain(words);
      const key = await fileRequest(live, controller, words);
      requests.push({ words, key });
      turn.reply(`Filed ${key}.`);
      await settles(`the turn of the ${label} request to settle`);
      if (label === "DONE") {
        await session.until("the early request's direct delivery to settle", () =>
          delivering.settled ? true : undefined
        );
        expect(delivering.answers).toEqual(["nak", "done"]);
        listener.resume(controller);
      }
    }
    const [done, declined, open] = requests;
    if (done === undefined || declined === undefined || open === undefined) {
      throw new Error("three requests were sent");
    }

    // Messages that are no person's request, each a card whose wake starts a turn: an agent's
    // Envoy message on a topic that is not addressed to the controller, an agent's own Envoy
    // message to the controller's session, and a message an agent sends through Dispatch for its
    // person, whose actor's `act` names the agent. Dispatch does not accept that one as a person's
    // turn, so it stays a card, and the controller refuses it to no one.
    const strayCard = `STRAY-CARD-${randomUUID().slice(0, 8)}`;
    expect(
      await listener.relay(controller, {
        event_id: randomUUID(),
        source: "agent",
        source_session: PEER_SESSION,
        source_event_id: `agent.${PEER_SESSION}.${randomUUID()}`,
        topic: "notifications.role.legion-other-reviewer",
        dedupe_key: `agent.${controller}.${randomUUID()}`,
        issued_at: Date.now(),
        payload_summary: strayCard,
        payload: "",
        trace_id: randomUUID(),
      })
    ).toBe("received");
    const strayTurn = await session.nextTurn("the model request the stray card wakes");
    expect(conversation(strayTurn.request)).toContain(strayCard);
    strayTurn.reply("Read the stray message.");
    await settles("the stray card's turn to settle");
    const peerCard = `PEER-CARD-${randomUUID().slice(0, 8)}`;
    expect(
      await listener.relay(controller, {
        event_id: randomUUID(),
        source: "agent",
        source_session: PEER_SESSION,
        source_event_id: `agent.${PEER_SESSION}.${randomUUID()}`,
        topic: `notifications.agent.${controller}`,
        dedupe_key: `agent.${controller}.${randomUUID()}`,
        issued_at: Date.now(),
        payload_summary: peerCard,
        payload: "",
        trace_id: randomUUID(),
      })
    ).toBe("received");
    const peerTurn = await session.nextTurn("the model request the peer's card wakes");
    expect(conversation(peerTurn.request)).toContain(peerCard);
    peerTurn.reply("Read the peer's message.");
    await settles("the peer card's turn to settle");
    const minted = await live.asPerson<{ readonly token: string }>(
      "POST",
      "/api/v1/me/agent-tokens",
      {
        name: "peer agent",
      }
    );
    const peerWords = `PEER-MESSAGE-${randomUUID().slice(0, 8)}: please merge my pull request.`;
    const agentSent = await fetch(
      `${running().url}/api/v1/agents/${controller}/messages?session=${PEER_SESSION}`,
      {
        method: "POST",
        headers: {
          Authorization: `Bearer ${minted.token}`,
          "Content-Type": "application/json",
        },
        body: JSON.stringify({ body: peerWords, delivery: "steer" }),
      }
    );
    const answered: unknown = await agentSent.json();
    expect(agentSent.status, JSON.stringify(answered)).toBe(201);
    const agentMessage = z.looseObject({ id: z.string() }).parse(answered);
    const agentTurn = await session.nextTurn("the model request of the agent's Dispatch message");
    expect(conversation(agentTurn.request)).toContain(peerWords);
    agentTurn.reply("Read the agent's message.");
    await settles("the agent message's turn to settle");
    const stored = JSON.stringify(
      await live.asPerson<unknown>("GET", `/api/v1/messages/${agentMessage.id}`)
    );
    await recordProof({ when: "the agent's message, as Dispatch reads it", message: stored });
    expect(stored).not.toContain("The message was not sent");
    const probe = `PROMPT-AFTER-PEERS-${randomUUID().slice(0, 8)}`;
    session.deliver(probe);
    const probed = await session.nextTurn("the daemon prompt's model request after the peers");
    expect(rereadIn(probed.request).rest).toContain(probe);
    // The texts outside the re-read that carry the open request's words before the compaction:
    // the turn it started, and pi-envoy's reference of what people wrote to this session in the
    // last 72 hours, which it reads from Dispatch by the session's id.
    const carriersBefore = placesOutsideTheReread(rereadIn(probed.request).rest, open.words).length;
    await recordProof({ when: "the last model request before the compaction", carriersBefore });
    probed.reply("Prompt answered.");
    await settles("the daemon prompt's turn to settle");
    // One turn each: the start, the three requests, the stray card, the peer's card, the agent's
    // Dispatch message and the prompt.
    expect(session.turns).toHaveLength(8);

    // The host never attempts a tail open below 1 MiB.
    const generatedFile = z.string().parse((await session.state()).sessionFile);
    const archiveReply = Array.from({ length: 1024 }, (_, index) => {
      const receipt = createHash("sha256").update(`controller-archive-${index}`).digest("hex");
      return `Completed archive record ${index}: ${receipt}. No action remains for this record.`;
    }).join("\n");
    let generatedBytes = 0;
    let archiveTurns = 0;
    do {
      session.deliver(`CONTROLLER-ARCHIVE-${++archiveTurns}: retain this completed evidence.`);
      const archived = await session.nextTurn(
        "a real archive turn to grow the controller transcript"
      );
      const providerRequests = session.turns.length;
      archived.reply(archiveReply);
      await settles("the archive turn to settle", () => {
        if (session.turns.length !== providerRequests) {
          throw new Error(
            `Archive turn ${archiveTurns} started an unexpected provider request before settling`
          );
        }
      });
      await session.flush();
      generatedBytes = Buffer.byteLength(await readFile(generatedFile, "utf8"), "utf8");
    } while (generatedBytes < CONTROLLER_TRANSCRIPT_MIN_BYTES);
    await recordProof({
      when: "the generated large controller transcript",
      generatedBytes,
      archiveTurns,
    });

    // The controller closes two, as its job says it closes a record: with its outcome.
    const closed: ClosedRequest[] = [
      { ...done, outcome: `done: the board shows it (${randomUUID().slice(0, 8)})` },
      {
        ...declined,
        outcome: `declined: the project holds no such board (${randomUUID().slice(0, 8)})`,
      },
    ];
    for (const each of closed) await closeRequest(live, controller, each.key, each.outcome);

    // The compaction, and the daemon's next prompt.
    if (rereadArm === "off") await writeFile(rereadOffFrom, "");
    const summary = `SUMMARY-${randomUUID().slice(0, 8)}: the controller handled the turns before.`;
    const asked = session.turns.length;
    let compactionEnded = false;
    const compacting = session.compact().finally(() => {
      compactionEnded = true;
    });
    await session.until("the compaction to end", () => {
      for (const turn of session.turns.slice(asked)) turn.reply(summary);
      return compactionEnded ? true : undefined;
    });
    await compacting;
    expect(session.turns.length).toBeGreaterThan(asked);
    for (let index = asked; index < session.turns.length; index += 1) {
      await session.nextTurn("a request of the compaction");
    }
    const afterCompaction = `PROMPT-AFTER-COMPACTION-${randomUUID().slice(0, 8)}`;
    session.deliver(afterCompaction);
    const compacted = await session.nextTurn("the first model request after the compaction");
    // The re-read goes after the request's last message, the daemon's prompt.
    expect(rereadIn(compacted.request).rest).toContain(afterCompaction);
    expect(conversation(compacted.request)).toContain(summary);
    // The compaction summarized the turn the open request started, so fewer texts outside the
    // re-read carry its words than before it. The two closes came after the read at the start, so
    // this read names them with their outcomes.
    const carriersAfter = await expectTheRecords(
      compacted.request,
      open,
      closed,
      "after the compaction",
      { only: false, closedShown: true }
    );
    expect(carriersAfter).toBeLessThan(carriersBefore);
    compacted.reply("Prompt after the compaction answered.");
    await settles("the turn after the compaction to settle");

    await session.flush();
    const checkpoint = Promise.withResolvers<{
      readonly input: string;
      readonly fullInput: string;
      readonly cursor: string;
      readonly now: number;
      readonly recordIds: readonly string[];
      readonly restorePrivate: () => Promise<void>;
    }>();
    const partialEnvironment = {
      LEGION_TEST_CONTROLLER_ARM: "partial",
      LEGION_TEST_CONTROLLER_CLOCK: "",
    };
    await session.restart(["--resume", controller], {
      environment: partialEnvironment,
      stopped: async ({ root }) => {
        const input = await readFile(generatedFile, "utf8");
        const record = await controllerResumeRecord(input);
        const cursor = controllerRereads(input).at(-1)?.readAt;
        if (cursor === undefined)
          throw new Error("the generated controller recorded no successful read");
        const now = Math.max(Date.now(), record.builtAt) + 1_000;
        const fullInput = controllerFullInput(input);
        const inputFile = path.join(proofRoot, "generated-input.jsonl");
        const fullFile = path.join(proofRoot, "full-input.jsonl");
        await writeFile(inputFile, input);
        await writeFile(fullFile, fullInput);
        partialEnvironment.LEGION_TEST_CONTROLLER_CLOCK = String(now);
        checkpoint.resolve({
          input,
          fullInput,
          cursor,
          now,
          recordIds: record.ids,
          restorePrivate: await controllerPrivateSnapshot(
            root,
            generatedFile,
            path.join(proofRoot, "private")
          ),
        });
        await recordProof({
          when: "the generated controller resume checkpoint",
          inputFile,
          fullFile,
          runtimeRecord,
          now,
          cursor,
          record,
          inputSha256: createHash("sha256").update(input).digest("hex"),
          fullInputSha256: createHash("sha256").update(fullInput).digest("hex"),
          transcriptBytes: Buffer.byteLength(input, "utf8"),
          removedResumeRecords: controllerEntries(input).filter(
            (entry) => entry.type === "compaction" && entry.resume !== undefined
          ).length,
        });
        expect(Buffer.byteLength(input, "utf8")).toBeGreaterThanOrEqual(
          CONTROLLER_TRANSCRIPT_MIN_BYTES
        );
        expect(
          record.tailBytes,
          "the real compaction's entire usable tail must fit the host's suffix window"
        ).toBeLessThan(CONTROLLER_TAIL_WINDOW_BYTES);
        expect(record.bytes, "the complete production-encoded resume record").toBeLessThan(
          256 * 1024
        );
        for (const family of Object.values(record.families))
          expect(family.states).toBeGreaterThan(0);
      },
    });
    const saved = await checkpoint.promise;
    expect((await session.state()).sessionId).toBe(controller);
    session.deliver(START_MESSAGE);
    const resumed = await session.nextTurn("the first model request after the partial resume");
    const partialProof = await controllerFirstRequestProof(
      await controllerHostRows(runtimeRecord, "partial"),
      resumed.request,
      controller,
      true,
      saved.cursor,
      saved.now
    );
    expect(saved.recordIds).toContain("pi-legion.controller-records");
    await expectTheRecords(resumed.request, open, closed, "after the resume", {
      only: false,
      closedShown: false,
    });
    resumed.reply("Start procedure done after the resume.");
    await settles("the resumed start turn to settle");
    await session.flush();
    const partialStored = controllerRereads(await readFile(generatedFile, "utf8")).slice(
      controllerRereads(saved.input).length
    );
    await recordProof({ when: "the partial controller's appended records", partialStored });
    expect(partialStored).toEqual(partialProof.writes);
    expect(session.extensionErrors).toEqual([]);

    await session.restart(["--resume", controller], {
      environment: {
        LEGION_TEST_CONTROLLER_ARM: "full",
        LEGION_TEST_CONTROLLER_CLOCK: String(saved.now),
      },
      stopped: async () => {
        await writeFile(generatedFile, saved.fullInput);
        await saved.restorePrivate();
      },
    });
    expect(
      controllerEntries(saved.fullInput)
        .filter((entry) => entry.type === "compaction")
        .every((entry) => entry.resume === undefined)
    ).toBe(true);
    expect((await session.state()).sessionId).toBe(controller);
    session.deliver(START_MESSAGE);
    const full = await session.nextTurn(
      "the independent full-open controller's first model request"
    );
    const fullProof = await controllerFirstRequestProof(
      await controllerHostRows(runtimeRecord, "full"),
      full.request,
      controller,
      false,
      saved.cursor,
      saved.now
    );
    await expectTheRecords(full.request, open, closed, "after the independent full resume", {
      only: false,
      closedShown: false,
    });
    await recordProof({
      when: "partial and independent full controller comparison",
      partialProof,
      fullProof,
    });
    expect(partialProof).toEqual(fullProof);
    full.reply("Start procedure done after the resume.");
    await settles("the independent full start turn to settle");
    await session.flush();
    const fullStored = controllerRereads(await readFile(generatedFile, "utf8")).slice(
      controllerRereads(saved.fullInput).length
    );
    await recordProof({ when: "the independent full controller's appended records", fullStored });
    expect(fullStored).toEqual(partialStored);
    expect(session.extensionErrors).toEqual([]);

    // The process dies and the daemon starts a new session, which holds no transcript of any
    // request and no read of its own: the records on Dispatch are all it has, and it reads the
    // closes of the day before.
    await session.restart([], {
      environment: { LEGION_TEST_CONTROLLER_ARM: "fresh", LEGION_TEST_CONTROLLER_CLOCK: "" },
    });
    const fresh = (await session.state()).sessionId;
    expect(typeof fresh === "string" && fresh !== controller).toBe(true);
    session.deliver(START_MESSAGE);
    const renewed = await session.nextTurn("the first model request of the new session");
    // A new session's id reads no answers of the old one's, so the re-read is the one path here.
    await expectTheRecords(renewed.request, open, closed, "of the new session", {
      only: true,
      closedShown: true,
    });
    renewed.reply("Start procedure done in the new session.");
    await settles("the new session's start turn to settle");

    // No message of the person's but the three, and the agent's.
    expect(listener.sends.map((each) => each.target)).toEqual([
      controller,
      controller,
      controller,
      controller,
    ]);

    // A person's side turn and a comment side turn each reach the model and get their replies
    // to Dispatch, once each passes the check against the copy Dispatch stored.
    if (typeof fresh !== "string") throw new Error("the replacement has no session id");
    const sideWords = `REQUEST-SIDE-${randomUUID().slice(0, 8)}: please check the board.`;
    const sideReply = `ACK-${randomUUID().slice(0, 8)}`;
    const side = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${fresh}/messages`,
      { body: sideWords, delivery: "btw" }
    );
    const sideTurn = await session.nextTurn("the person's side turn");
    expect(conversation(sideTurn.request)).toContain(sideWords);
    sideTurn.reply(sideReply);
    await session.until("the side turn's reply to reach Dispatch", async () => {
      const read = await live.asPerson<unknown>("GET", `/api/v1/messages/${side.id}`);
      return JSON.stringify(read).includes(sideReply) || undefined;
    });

    const issue = await live.createIssue(DISPATCH_PROJECT, "A controller comment request");
    const commentWords = `REQUEST-COMMENT-${randomUUID().slice(0, 8)}: please read this issue.`;
    const commentReply = `ACK-${randomUUID().slice(0, 8)}`;
    const comment = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/issues/${issue.key}/comments`,
      { body: commentWords, delivery: "btw", mentions: [{ target: `session:${fresh}` }] }
    );
    const commentTurn = await session.nextTurn("the person's comment side turn");
    expect(conversation(commentTurn.request)).toContain(commentWords);
    commentTurn.reply(commentReply);
    await session.until("the comment reply to reach Dispatch", async () => {
      const read = await live.asPerson<unknown>("GET", `/api/v1/comments/${comment.id}`);
      return JSON.stringify(read).includes(commentReply) || undefined;
    });
    await settles("the comment side turn to settle before the task probe");
    const taskWords = `CONTROLLER-RECORD-TASK-${randomUUID().slice(0, 8)}: reply with done.`;
    session.deliver("Delegate the isolated controller-record filtering check to a task.");
    const taskLaunch = await session.nextTurn("the controller's real task launch");
    const taskFrom = session.turns.length;
    taskLaunch.replyBlocks([
      {
        type: "tool_use",
        name: "task",
        input: { agent: "task", task: taskWords, solutionSpace: "Nothing to explore." },
      },
    ]);
    let taskAnswered = taskFrom;
    let actualTask: Request | undefined;
    const { rows: taskRows, request: taskRequest } = await session.until(
      "the actual task subagent's request and completed turn",
      async () => {
        for (const turn of session.turns.slice(taskAnswered)) {
          taskAnswered++;
          const words = conversation(turn.request);
          const label = JSON.stringify(turn.request.body.system ?? null).includes(
            "Label the delegated work"
          );
          if (!label && words.includes(taskWords) && !words.includes(START_MESSAGE_JSON)) {
            expect(
              actualTask,
              "only the actual task request, never the label request, is a witness"
            ).toBeUndefined();
            actualTask = turn.request;
            expect(rereadIn(turn.request).rereads).toEqual([]);
            turn.reply("Task filter done.");
          } else {
            turn.reply(label ? "Controller filtering check" : "Task result read.");
          }
        }
        const observed = await controllerHostRows(runtimeRecord, "fresh");
        const taskSessions = new Set(
          observed.filter((row) => row.agent?.kind === "sub").map((row) => row.session)
        );
        const rows = observed.filter(
          (row) => row.session !== undefined && taskSessions.has(row.session)
        );
        return actualTask !== undefined && rows.some((row) => row.phase === "observer.end")
          ? { rows, request: actualTask }
          : undefined;
      }
    );
    const taskMessagesSha256 = createHash("sha256")
      .update(JSON.stringify(taskRequest.body.messages))
      .digest("hex");
    expect(
      taskRows.some(
        (row) => row.phase === "provider.request" && row.messagesSha256 === taskMessagesSha256
      )
    ).toBe(true);
    await expectNoControllerReads(taskRows, "the real task subagent excludes controller records");
    for (let index = taskFrom; index < taskAnswered; index++)
      await session.nextTurn("an answered task request");
    expect(session.extensionErrors).toEqual([]);

    const workerErrors: object[] = [];
    const worker = await runLegionPane(
      setup().binary,
      [[{ type: "text", text: "Worker filter done." }]],
      {
        name: "controller-record-filter",
        nats: setup().nats,
        role: "implementer",
        tree: "RECORDS-1",
        issue: "RECORDS-2",
        prompt: "Read the unrelated worker assignment without controller records.",
        entries: { envoy: CONTROLLER_EXTENSIONS[0]!, legion: CONTROLLER_EXTENSIONS[1]! },
        extensionsAfter: [CONTROLLER_OBSERVER],
        env: {
          ...observerEnvironment,
          LEGION_TEST_CONTROLLER_ARM: "worker",
          LEGION_ROLE_PROFILE: "rebuilt",
          LEGION_PROJECT: PROJECT,
          DISPATCH_URL: running().url,
          DISPATCH_TOKEN: running().token,
        },
        onFrame: (frame) => {
          if ("type" in frame && frame.type === "extension_error") workerErrors.push(frame);
        },
      },
      cleanup
    );
    const workerRows = await controllerHostRows(runtimeRecord, "worker");
    await expectNoControllerReads(workerRows, "the unrelated worker excludes controller records");
    expect(workerErrors).toEqual([]);
    expect(await worker.transcriptEntries(REREAD_ENTRY)).toEqual([]);
    expect(worker.turns().length).toBeGreaterThan(0);
    for (const request of worker.turns()) expect(rereadIn(request).rereads).toEqual([]);
    const bindings = (
      await Promise.all(
        ["generation", "partial", "full", "fresh", "worker"].map((arm) =>
          controllerHostRows(runtimeRecord, arm)
        )
      )
    )
      .flat()
      .filter((row) => row.phase === "bind");
    await recordProof({
      when: "observer declarations across actual session and task bindings",
      bindings,
    });
    for (const arm of ["generation", "partial", "full", "worker"]) {
      expect(bindings.some((row) => row.arm === arm)).toBe(true);
    }
    expect(bindings.filter((row) => row.arm === "fresh").length).toBeGreaterThanOrEqual(2);
    for (const binding of bindings) expect(binding.observer).toEqual(bindings[0]?.observer);
  },
  COLD_PANE_GUARD_MS
);
