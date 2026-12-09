import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { ConversationPage, StoredSend } from "./live-conversation-browser";
import { type Check, checkPhase, type Report } from "./live-conversation-check";
import { type CodexDelivery, cardCase, personCase } from "./live-conversation-codex";
import {
  type NativeCodex,
  type NativeCodexThread,
  nativeUser,
  nativeWords,
  startNativeCodex,
} from "./live-conversation-native-codex";
import { startLocalRealtimeBackend } from "./live-conversation-realtime-backend";
import {
  blocks,
  digest,
  type Fields,
  fields,
  type Rig,
  type TranscriptRow,
  text,
  waitFor,
  within,
} from "./live-conversation-runtime";
import { earlierPresses, post, user } from "./live-conversation-scenarios";

// Literal approved expectation, independent of the reader being tested.
const unknownSender = "sender not recorded: a realtime delegation or an app-server input";

export type NativeSenderOptions = { scratch: string; evidence: string; cli?: string };
type PastedBlock = { kind: string; body: string };

async function send(view: ConversationPage, body: string): Promise<StoredSend> {
  const stored = await view.send(body);
  await view.endSendWatch();
  return stored;
}

function inbox(runtime: NativeCodex, target: NativeCodexThread) {
  return join(runtime.pluginData, "codex-inbox", encodeURIComponent(target.id));
}

async function kept(file: string): Promise<Fields[]> {
  const record = fields(JSON.parse(await readFile(file, "utf8")));
  return [...blocks(record.sent), ...blocks(record.items)];
}

/** The deliveries waiting in the session's inbox for the running turn's PostToolUse hook. */
async function waitingItems(directory: string): Promise<Fields[]> {
  const items: Fields[] = [];
  for await (const name of new Bun.Glob("waiting/*.json").scan(directory)) {
    const raw = await readFile(join(directory, name), "utf8").catch(
      (error: NodeJS.ErrnoException) => {
        // Taken by the hook or a sweep meanwhile.
        if (error.code === "ENOENT") return undefined;
        throw error;
      }
    );
    if (raw !== undefined) items.push(fields(JSON.parse(raw)));
  }
  return items;
}

/** The real PostToolUse context after line `after`: a developer item Codex itself marks
 *  `hooks.additional_context`, which the plugin recorded as handing Codex a delivery `matches`
 *  selects. Answers its row, the id its items take (`contextEvents` and `hookEvents` in the
 *  plugin's `codex-transcript.ts`) and what the plugin recorded of it. */
async function hookContext(
  runtime: NativeCodex,
  target: NativeCodexThread,
  after: number,
  matches: (item: Fields) => boolean,
  signal: AbortSignal
): Promise<{ row: TranscriptRow; base: string; record: Fields[] }> {
  return waitFor(
    "the real native PostToolUse context",
    async () => {
      for (const row of await target.journal.read()) {
        const payload = fields(row.payload);
        if (row.line <= after || row.type !== "response_item" || payload.role !== "developer") {
          continue;
        }
        const parts = blocks(payload.content);
        const kinds = fields(payload.internal_chat_message_metadata_passthrough).content_item_kinds;
        for (const [index, part] of parts.entries()) {
          if (!Array.isArray(kinds) || kinds[index] !== "hooks.additional_context") continue;
          const file = join(inbox(runtime, target), "contexts", `${digest(text(part.text))}.json`);
          const record = await kept(file).catch((error: NodeJS.ErrnoException) => {
            if (error.code === "ENOENT") return undefined;
            throw error;
          });
          if (record === undefined || !record.some(matches)) continue;
          const id = text(payload.id);
          return { row, base: parts.length === 1 ? id : `${id}:${index}`, record };
        }
      }
      return undefined;
    },
    90000,
    signal
  );
}

async function envoy(rig: Rig, target: NativeCodexThread, body: string, signal: AbortSignal) {
  const result = await post(
    rig.listener,
    "/v1/messages/send",
    {
      message: body,
      source: "agent",
      source_session: "conversation-driver",
      target_session: target.id,
    },
    signal
  );
  const eventId = text(result.event_id);
  if (!eventId) throw new Error("Listener delivery returned no event id");
  return eventId;
}

/** Observe, never construct, the native queued input and the installed plugin's delivery record. */
async function delivery(
  runtime: NativeCodex,
  target: NativeCodexThread,
  marker: string,
  after: number,
  sender: "person" | "envoy",
  signal: AbortSignal,
  origin: { eventId?: string; dispatchMessageId?: string },
  oldPluginControl = false
): Promise<CodexDelivery> {
  const row = await runtime.user(target, marker, after);
  await runtime.terminalCompleted(target, row);
  const item = nativeUser(row) ?? {};
  const got = nativeWords(item);
  const clientId = text(item.client_id);
  if (clientId[14] !== "7") throw new Error("Native codex queue did not record its v7 client id");
  const record = await waitFor(
    "the installed plugin's queued-delivery fact",
    async () => {
      const entries = await kept(join(inbox(runtime, target), "sent", `${digest(got)}.json`)).catch(
        (error: NodeJS.ErrnoException) => {
          if (error.code === "ENOENT") return [];
          throw error;
        }
      );
      // The pinned old plugin predates sent records. Its control still requires the actual
      // listener/Dispatch write, native queue client id, native rollout and browser defect.
      if (oldPluginControl) return entries;
      return entries.some((entry) =>
        origin.eventId
          ? entry.eventId === origin.eventId
          : entry.dispatchMessageId === origin.dispatchMessageId
      )
        ? entries
        : undefined;
    },
    60000,
    signal
  );
  return {
    path: "queue",
    sender,
    words: marker,
    got,
    line: row.line,
    itemId: text(item.id),
    clientId,
    record,
    ...origin,
  };
}

function nativePerson(kind: string, operation: string, row: TranscriptRow, body: string): Check {
  const item = nativeUser(row) ?? {};
  if (nativeWords(item) !== body || text(item.client_id)[14] !== "4") {
    throw new Error(
      "The terminal did not record the whole typed body with its native v4 client id"
    );
  }
  return {
    baseline: "missing",
    id: text(item.id),
    kind,
    marker: body,
    operation,
    personText: body,
    role: "user",
    select: (rows) => rows.find((candidate) => candidate.line === row.line),
    testId: user,
  };
}

function ambiguous(kind: string, row: TranscriptRow, body: string): Check {
  const item = nativeUser(row) ?? {};
  if (nativeWords(item) !== body || text(item.client_id) !== "") {
    throw new Error(`${kind}: native input has different words or a recorded client id`);
  }
  return {
    baseline: "missing",
    eventBody: () => [body],
    id: `e:${text(item.id)}`,
    kind,
    operation: kind,
    select: (rows) => rows.find((candidate) => candidate.line === row.line),
    source: unknownSender,
    testId: user,
  };
}

async function observedLabels(view: ConversationPage) {
  return within(
    "the observed native sender labels",
    async (budget) =>
      (await view.rows(budget, false, new Set())).map((row) => ({
        id: row.id,
        dispatchMessageId: row.dispatchTurn,
        style: row.testId,
        label: row.event.source,
      })),
    15000,
    view.signal
  );
}

async function evidence(runtime: NativeCodex, target: NativeCodexThread) {
  const rows = await target.journal.read();
  const packets = await runtime.packets.read();
  return {
    runtime: runtime.receipt,
    threadId: target.id,
    // Complete non-secret producer envelopes, not a selection of purported sender correlations.
    producerRows: rows.filter(
      (row) =>
        nativeUser(row) !== undefined ||
        row.type === "turn_context" ||
        fields(row.payload).type === "thread_settings_applied" ||
        fields(row.payload).type === "task_started"
    ),
    sessionMetadata: rows
      .filter((row) => row.type === "session_meta")
      .map((row) => {
        const { base_instructions: _instructions, ...metadata } = fields(row.payload);
        return { ...row, payload: metadata };
      }),
    appServerInputs: packets.filter(
      (row) =>
        row.method === "item/completed" &&
        fields(row.params).threadId === target.id &&
        fields(fields(row.params).item).type === "userMessage"
    ),
  };
}

/**
 * Where the rollout wrote the native row a Codex frame names: the row of the entry whose own id
 * (its payload's, else its item's) the frame's id carries, under an event's `e:` and a bundle
 * part's `:<n>`, as `fixtureRow` in `live-conversation-codex.ts` reads a fixture frame. An id's
 * first row is its place: a reply's completed item comes just before its response item.
 */
function journalLines(rows: TranscriptRow[]): (frameId: string) => number | undefined {
  const lines = new Map<string, number>();
  for (const row of rows) {
    const payload = fields(row.payload);
    const id = text(payload.id) || text(fields(payload.item).id);
    if (id !== "" && !lines.has(id)) lines.set(id, row.line);
  }
  return (frameId) => {
    const entry = frameId.startsWith("e:") ? frameId.slice("e:".length) : frameId;
    const whole = /^(.+):\d+$/.exec(entry)?.[1];
    return lines.get(entry) ?? (whole === undefined ? undefined : lines.get(whole));
  };
}

async function phase(
  view: ConversationPage,
  runtime: NativeCodex,
  target: NativeCodexThread,
  cases: Check[],
  name: string,
  extra: Record<string, unknown> = {},
  history = false
) {
  const before = await observedLabels(view);
  const reports = await checkPhase({
    baseline: false,
    cases,
    journal: target.journal,
    mode: history ? "replay" : "frame",
    ...(history ? { pages: earlierPresses, journalLine: journalLines } : {}),
    phase: name,
    scope: (rows) => rows,
    view,
  });
  const after = await observedLabels(view);
  const facts = await evidence(runtime, target);
  for (const report of reports) {
    report.evidence = {
      ...facts,
      ...extra,
      observedBrowserLabels: { beforeReload: before, afterReload: after },
    };
  }
  return reports;
}

async function history(
  view: ConversationPage,
  runtime: NativeCodex,
  target: NativeCodexThread,
  cases: Check[],
  name: string,
  terminalInput: boolean,
  extra: Record<string, unknown>
) {
  const padding = await runtime.pad(view, target, terminalInput);
  await view.open(target.id);
  const reports = await phase(
    view,
    runtime,
    target,
    cases,
    `${name}, Load earlier turns`,
    extra,
    true
  );
  for (const report of reports) if (report.kind === "earlier turns") report.padding = padding;
  return reports;
}

async function terminalCases(
  view: ConversationPage,
  rig: Rig,
  runtime: NativeCodex,
  baseline: boolean,
  tag: string,
  pasted: PastedBlock[]
) {
  const target = await runtime.startTerminal(`NATIVE-TERMINAL-READY-${tag}`);
  await runtime.terminalCompleted(
    target,
    await runtime.user(target, `NATIVE-TERMINAL-READY-${tag}`)
  );
  await runtime.registered(target);
  await view.open(target.id);
  const cases: Check[] = [];
  const deliveries: CodexDelivery[] = [];
  const cards = await Promise.all(
    (baseline ? [1] : [1, 2]).map(async (number) => {
      const body = `CONVERSATION-ORIGIN-CARD-${number}-${tag}: Envoy card ${number} in a row.`;
      const floor = (await target.journal.read()).length;
      const eventId = await envoy(rig, target, body, view.signal);
      const card = await delivery(
        runtime,
        target,
        body,
        floor,
        "envoy",
        view.signal,
        { eventId },
        baseline
      );
      deliveries.push(card);
      cases.push(
        cardCase(
          `queued Envoy card ${number}`,
          "two native queued Envoy cards",
          `e:${card.itemId}`,
          card
        )
      );
      return card;
    })
  );
  const card = cards[0];
  if (!card?.got) throw new Error("Native Codex took no Envoy card to paste");
  const inputs = [{ kind: "pasted Envoy card", body: card.got }, ...(baseline ? [] : pasted)];
  for (const input of inputs) {
    const floor = (await target.journal.read()).length;
    const stored = await send(view, input.body);
    const taken = await delivery(
      runtime,
      target,
      stored.body,
      floor,
      "person",
      view.signal,
      { dispatchMessageId: stored.id },
      baseline
    );
    deliveries.push(taken);
    if (baseline) {
      // This is the actual old plugin's browser defect, not a synthetic expected frame.
      const reports = await phase(
        view,
        runtime,
        target,
        [
          cardCase(
            "pasted Envoy card after the card it copies",
            "native pasted-card baseline",
            `e:${taken.itemId}`,
            { ...taken, words: card.words }
          ),
        ],
        "Native Codex pasted-card control",
        { deliveries }
      );
      for (const report of reports) {
        report.baseline = "wrong source";
        if (report.failures.length === 0) report.verdict = "misattribution witnessed";
      }
      return reports;
    }
    cases.push({
      ...personCase(`Dispatch ${input.kind}`, `Dispatch ${input.kind}`, stored, taken.line),
      id: taken.itemId,
    });
  }
  const twice = `CONVERSATION-ORIGIN-TWICE-${tag}: the same words twice.`;
  for (const number of [1, 2]) {
    const floor = (await target.journal.read()).length;
    const stored = await send(view, twice);
    const taken = await delivery(runtime, target, twice, floor, "person", view.signal, {
      dispatchMessageId: stored.id,
    });
    deliveries.push(taken);
    cases.push({
      ...personCase(
        `same words, Dispatch message ${number}`,
        "equal-text Dispatch deliveries",
        stored,
        taken.line
      ),
      id: taken.itemId,
    });
  }
  for (const input of inputs) {
    const floor = (await target.journal.read()).length;
    runtime.submit(input.body);
    const row = await runtime.user(target, input.body, floor);
    await runtime.terminalCompleted(target, row);
    cases.push(nativePerson(`terminal ${input.kind}`, `terminal ${input.kind}`, row, input.body));
  }
  // Two real tool calls in one turn, each model request held. The plugin writes a delivery into
  // the inbox only while a turn runs, and writes the next only once the hook took the one before:
  // its notifier writes frames one behind another (`queued`, envoy-channel-server.ts), and a
  // write into the inbox settles when the hook takes it (`deliver`, codex-delivery.ts). So each
  // PostToolUse hook takes one delivery, the card at the first call and the person's at the next.
  const hookMarker = `CONVERSATION-ORIGIN-REAL-HOOK-${tag}`;
  const hookCard = `${hookMarker}: card taken by the real tool hook.`;
  const typed = pasted.find((input) => input.kind.startsWith("typed"));
  if (!typed) throw new Error("The typed Dispatch-header case is missing");
  const held = runtime.model.hold(hookMarker, 2);
  const hookFloor = (await target.journal.read()).length;
  const directory = inbox(runtime, target);
  let hookStored: StoredSend;
  let eventId: string;
  try {
    runtime.submit(hookMarker);
    await waitFor(
      "the first model request of the native tool turn",
      async () => held.entered(0) || undefined,
      60000,
      view.signal
    );
    const hookInput = await runtime.user(target, hookMarker, hookFloor);
    const hookInputId = text(nativeUser(hookInput)?.id);
    // The plugin's rollout reader marks the turn running at its task_started, before it publishes
    // any row after it (`followRollout`, codex-history.ts; codex-server.ts turnStarted), and this
    // UserMessage follows task_started: its frame shows the delivery takes the running-turn path.
    await waitFor(
      "the plugin reading the native running turn",
      async () =>
        view.frames.some(
          ({ frame }) => frame.kind === "message" && fields(frame.message).id === hookInputId
        )
          ? true
          : undefined,
      60000,
      view.signal
    );
    const card = await envoy(rig, target, hookCard, view.signal);
    eventId = card;
    await waitFor(
      "the real Envoy card waiting for the native hook",
      async () =>
        (await waitingItems(directory)).some((item) => item.eventId === card) ? true : undefined,
      60000,
      view.signal
    );
    // The plugin accepts this Send with Dispatch now, and writes it once the hook took the card.
    const stored = await send(view, `${typed.body}\nThe native hook took this one.`);
    hookStored = stored;
    held.release(0);
    await waitFor(
      "the person's message waiting for the second native tool call",
      async () =>
        held.entered(1) &&
        (await waitingItems(directory)).some((item) => item.dispatchMessageId === stored.id)
          ? true
          : undefined,
      60000,
      view.signal
    );
  } finally {
    held.release(0);
    held.release(1);
  }
  const cardContext = await hookContext(
    runtime,
    target,
    hookFloor,
    (item) => item.eventId === eventId,
    view.signal
  );
  const personContext = await hookContext(
    runtime,
    target,
    cardContext.row.line,
    (item) => item.dispatchMessageId === hookStored.id,
    view.signal
  );
  for (const [what, context] of [
    ["Envoy card", cardContext],
    ["person's message", personContext],
  ] as const) {
    if (context.record.length !== 1) {
      throw new Error(
        `The native hook's context of the ${what} recorded ${context.record.length} deliveries, not one`
      );
    }
  }
  cases.push(
    cardCase("real PostToolUse Envoy card", "real native tool hook", `e:${cardContext.base}:0`, {
      path: "hook",
      sender: "envoy",
      words: hookCard,
      eventId,
      line: cardContext.row.line,
      record: cardContext.record,
    }),
    {
      ...personCase(
        "real PostToolUse typed header",
        "real native tool hook",
        hookStored,
        personContext.row.line
      ),
      id: `${personContext.base}:0`,
    }
  );
  await runtime.terminalCompleted(target, await runtime.user(target, hookMarker, hookFloor));
  const extra = {
    deliveries,
    hook: {
      card: { record: cardContext.record, nativeContextRow: cardContext.row },
      person: { record: personContext.record, nativeContextRow: personContext.row },
    },
  };
  const reports = await phase(
    view,
    runtime,
    target,
    cases,
    "Native Codex terminal and delivery senders",
    extra
  );
  reports.push(
    ...(await history(
      view,
      runtime,
      target,
      cases,
      "Native Codex terminal and delivery senders",
      true,
      extra
    ))
  );
  return reports;
}

function block(marker: string) {
  return `<realtime_delegation>\n  <input>${marker}</input>\n</realtime_delegation>`;
}

function handoff(marker: string) {
  return `<realtime_delegation>\n  <input>[USER] ${marker}</input>\n  <transcript_delta>user: [USER] ${marker}</transcript_delta>\n</realtime_delegation>`;
}

async function producerCases(
  view: ConversationPage,
  runtime: NativeCodex,
  tag: string,
  backend: {
    arm(mode: "handoff" | "tail"): void;
    sentFramesFile: string;
  }
) {
  const reports: Report[] = [];
  const target = await runtime.startThread();
  await runtime.completed(
    target,
    await runtime.startTurn(target, `NATIVE-APP-SERVER-READY-${tag}`)
  );
  await runtime.registered(target);
  await view.open(target.id);
  const cases: Check[] = [];
  for (const kind of ["no overrides", "turn overrides", "independent settings update"] as const) {
    if (kind === "independent settings update")
      await runtime.call("thread/settings/update", { threadId: target.id, cwd: runtime.cwd });
    const body = block(`NATIVE-APP-SERVER-${kind}-${tag}`);
    const floor = (await target.journal.read()).length;
    await runtime.completed(
      target,
      await runtime.startTurn(
        target,
        body,
        kind === "turn overrides" ? { cwd: runtime.cwd, approvalPolicy: "never" } : {}
      )
    );
    cases.push(
      ambiguous(
        `native no-client-id turn/start, ${kind}`,
        await runtime.user(target, body, floor),
        body
      )
    );
  }
  const activeMarker = `NATIVE-ACTIVE-API-${tag}`;
  const hold = runtime.model.hold(activeMarker);
  let active = "";
  const activeBodies: { kind: string; body: string; floor: number }[] = [];
  try {
    active = await runtime.startTurn(target, activeMarker);
    await waitFor(
      "the held native app-server turn",
      async () => hold.entered() || undefined,
      60000,
      view.signal
    );
    for (const method of ["turn/steer", "turn/start"] as const) {
      const body = block(`NATIVE-ACTIVE-${method}-${tag}`);
      const floor = (await target.journal.read()).length;
      const result = await runtime.call(method, {
        threadId: target.id,
        input: [{ type: "text", text: body }],
        ...(method === "turn/steer" ? { expectedTurnId: active } : {}),
      });
      const returned = method === "turn/steer" ? text(result.turnId) : text(fields(result.turn).id);
      if (returned !== active) throw new Error(`${method} did not join the native active turn`);
      activeBodies.push({ kind: `native no-id ${method} while active`, body, floor });
    }
  } finally {
    hold.release();
  }
  await runtime.completed(target, active);
  for (const input of activeBodies) {
    const row = await runtime.user(target, input.body, input.floor);
    if (fields(row.payload).turn_id !== active)
      throw new Error("Active input changed native turn id");
    cases.push(ambiguous(input.kind, row, input.body));
  }
  await runtime.call("thread/realtime/start", {
    threadId: target.id,
    version: "v2",
    outputModality: "text",
    includeStartupContext: false,
    flushTranscriptTailOnSessionEnd: true,
  });
  await waitFor(
    "native realtime startup",
    async () =>
      (await runtime.packets.read()).find(
        (row) =>
          row.method === "thread/realtime/started" && fields(row.params).threadId === target.id
      ),
    60000,
    view.signal
  );
  const ordinary = `NATIVE-REALTIME-HANDOFF-${tag}`;
  backend.arm("handoff");
  await runtime.call("thread/realtime/appendText", {
    threadId: target.id,
    role: "user",
    text: ordinary,
  });
  const ordinaryRow = await runtime.user(target, ordinary);
  await runtime.completed(target, text(fields(ordinaryRow.payload).turn_id));
  cases.push(ambiguous("native ordinary realtime handoff", ordinaryRow, handoff(ordinary)));
  const joinedMarker = `NATIVE-REALTIME-JOIN-${tag}`;
  const joinedHold = runtime.model.hold(`NATIVE-REALTIME-ACTIVE-${tag}`);
  let joinedTurn = "";
  try {
    joinedTurn = await runtime.startTurn(target, `NATIVE-REALTIME-ACTIVE-${tag}`);
    await waitFor(
      "the native turn that realtime will join",
      async () => joinedHold.entered() || undefined,
      60000,
      view.signal
    );
    backend.arm("handoff");
    await runtime.call("thread/realtime/appendText", {
      threadId: target.id,
      role: "user",
      text: joinedMarker,
    });
    // Native Codex queues a realtime handoff until the held model request returns. Its
    // handoff_request notification proves arrival during that request; the UserMessage follows
    // only after release, and must still belong to the same turn.
    await waitFor(
      "the native realtime handoff request during the held turn",
      async () =>
        (await runtime.packets.read()).find((row) => {
          const params = fields(row.params);
          const item = fields(params.item);
          return (
            row.method === "thread/realtime/itemAdded" &&
            params.threadId === target.id &&
            item.type === "handoff_request" &&
            item.input_transcript === `[USER] ${joinedMarker}`
          );
        }),
      60000,
      view.signal
    );
  } finally {
    joinedHold.release();
  }
  await runtime.completed(target, joinedTurn);
  const joinedRow = await runtime.user(target, joinedMarker);
  if (fields(joinedRow.payload).turn_id !== joinedTurn)
    throw new Error("Realtime handoff did not join the existing native turn id");
  cases.push(
    ambiguous("native realtime handoff joining the active turn", joinedRow, handoff(joinedMarker))
  );
  const tailMarker = `NATIVE-REALTIME-AFTER-STOP-${tag}`;
  backend.arm("tail");
  await runtime.call("thread/realtime/appendText", {
    threadId: target.id,
    role: "user",
    text: tailMarker,
  });
  await waitFor(
    "native completed transcription before explicit stop",
    async () =>
      (await runtime.packets.read()).find(
        (row) =>
          text(row.method).startsWith("thread/realtime/") &&
          JSON.stringify(row).includes(tailMarker)
      ),
    60000,
    view.signal
  );
  await runtime.call("thread/realtime/stop", { threadId: target.id });
  const tailRow = await runtime.user(target, tailMarker);
  await runtime.completed(target, text(fields(tailRow.payload).turn_id));
  const tail = [
    "<realtime_delegation>",
    "  <source>transcript_tail_flush</source>",
    "  <input>The user just ended their realtime session. Here is the remaining handoff/transcript tail. You probably do not have to do anything; acknowledge the handoff unless the transcript itself asks for something.</input>",
    `  <transcript_delta>user: [USER] ${tailMarker}</transcript_delta>`,
    "</realtime_delegation>",
  ].join("\n");
  cases.push(ambiguous("native delegation after explicit realtime stop", tailRow, tail));
  const extra = {
    localScriptedRealtimeBackend: true,
    noRealtimeModel: true,
    sentFramesFile: backend.sentFramesFile,
    joinedTurnId: joinedTurn,
  };
  reports.push(
    ...(await phase(
      view,
      runtime,
      target,
      cases,
      "Native app-server and realtime producer senders",
      extra
    ))
  );
  reports.push(
    ...(await history(
      view,
      runtime,
      target,
      cases,
      "Native app-server and realtime producer senders",
      false,
      extra
    ))
  );
  const exec = await runtime.execThread(`NATIVE-EXEC-FIRST-${tag}`);
  const meta = (await exec.journal.read()).find((row) => row.type === "session_meta");
  if (fields(meta?.payload).source !== "exec")
    throw new Error("The later input's native thread was not created by exec");
  const body = block(`NATIVE-EXEC-LATER-${tag}`);
  await runtime.completed(exec, await runtime.startTurn(exec, `NATIVE-EXEC-RESUMED-${tag}`));
  const floor = (await exec.journal.read()).length;
  await runtime.registered(exec);
  await view.open(exec.id);
  await runtime.completed(exec, await runtime.startTurn(exec, body));
  const execCases = [
    ambiguous(
      "native later app-server input in an exec-created thread",
      await runtime.user(exec, body, floor),
      body
    ),
  ];
  reports.push(
    ...(await phase(view, runtime, exec, execCases, "Native exec-created thread sender"))
  );
  reports.push(
    ...(await history(
      view,
      runtime,
      exec,
      execCases,
      "Native exec-created thread sender",
      false,
      {}
    ))
  );
  return reports;
}

/** The native producer, installed plugin and normal browser/transport path, with no synthetic rows. */
export async function nativeSenderOrigin(
  view: ConversationPage,
  rig: Rig,
  baseline: boolean,
  tag: string,
  pasted: PastedBlock[],
  options: NativeSenderOptions
): Promise<Report[]> {
  await mkdir(options.evidence, { recursive: true, mode: 0o700 });
  const backend = startLocalRealtimeBackend(options.evidence);
  const reports: Report[] = [];
  try {
    // A separate native installation keeps terminal queue delivery independent of app-server turns.
    const terminal = await startNativeCodex({
      ...options,
      evidence: join(options.evidence, "terminal"),
      rig,
      signal: view.signal,
      realtimeUrl: backend.baseUrl,
    });
    try {
      reports.push(...(await terminalCases(view, rig, terminal, baseline, tag, pasted)));
    } finally {
      await terminal.close();
    }
    if (!baseline) {
      const producer = await startNativeCodex({
        ...options,
        evidence: join(options.evidence, "producers"),
        rig,
        signal: view.signal,
        realtimeUrl: backend.baseUrl,
      });
      try {
        reports.push(...(await producerCases(view, producer, tag, backend)));
      } finally {
        await producer.close();
      }
    }
    return reports;
  } finally {
    try {
      await backend.close();
    } finally {
      await writeFile(
        join(options.evidence, "native-sender-reports.json"),
        `${JSON.stringify(reports, null, 2)}\n`,
        { mode: 0o600 }
      );
    }
  }
}
