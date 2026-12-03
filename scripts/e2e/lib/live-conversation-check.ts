import { isRenderableFrame } from "../../../packages/dispatch/web/src/features/agent-view/conversation";
import type { ConversationPage, Row, StoredSend, Wire } from "./live-conversation-browser";
import {
  blocks,
  type Fields,
  fields,
  type Journal,
  readObject,
  type TranscriptRow,
  text,
  WaitTimeout,
  waitFor,
} from "./live-conversation-runtime";

export type Baseline = "shown" | "missing" | "wrong source";
export type HookWitness = { kind: "context hook"; session: string; turn: string; request: number };
type NativeWitness = { kind: "journal"; line: number; id?: string; type: string };
type Tool = { name: string; command: string; id: string } & (
  | { kind: "call" }
  | { kind: "result"; output: string }
);
type QueueWitness = { eventId: string; callId: string; callRow: string; bridgeLogLine: number };
export type Check = {
  kind: string;
  operation: string;
  baseline: Baseline;
  select?: (rows: TranscriptRow[]) => TranscriptRow | undefined;
  hook?: (rows: TranscriptRow[]) => Promise<HookWitness | undefined>;
  id?: (row: TranscriptRow) => string;
  hookId?: string;
  source?: string;
  eventBody?: (row: TranscriptRow) => string;
  marker?: string;
  exactPart?: string;
  role?: "assistant" | "user";
  testId?: string;
  tool?: (row: TranscriptRow, rows: TranscriptRow[]) => Tool | undefined;
  dispatch?: StoredSend;
  queue?: QueueWitness;
  reasoning?: boolean;
};

type Selected = { row?: TranscriptRow; hook?: HookWitness; tool?: Tool };
type Captured = { messages: Map<string, Fields>; results: Map<string, Fields> };
type Observation = { exposed: boolean; results: Result[]; settled: boolean };

export const DISPATCH_ANSWER = "CONVERSATION-DISPATCH-ANSWER-PRIVATE";
export const DISPATCH_ANSWERS_SOURCE = "Envoy Dispatch answers context";
const privateMarkers = [
  "CONVERSATION-CTX-HIDDEN",
  "CONVERSATION-CTX-VISIBLE",
  "CONVERSATION-CTX-ENVOY-HIDDEN",
  "CONVERSATION-CTX-NOTE",
  "CONVERSATION-CTX-FILE",
  "CONVERSATION-DEVELOPER-PRIVATE",
  "CONVERSATION-LEGACY-HOOK-PRIVATE",
  "CONVERSATION-CLAUDE-HOOK-PRIVATE",
  "CONVERSATION-CLAUDE-PLUGIN-NOTE",
  "CONVERSATION-CLAUDE-SKILL-PRIVATE",
  "CONVERSATION-PYTHON-PRIVATE",
  "CONVERSATION-SHELL-EXCLUDED",
  "<dispatch-first-skill>",
];

const LEGACY_TASK = "<task-notification>";
const normalize = (value: string) => value.replace(/\s+/g, " ").trim();
const asText = (parts: Fields[]) =>
  parts.filter((part) => part.type === "text").map((part) => text(part.text));

function currentFrames(wires: Wire[], mode: Wire["mode"]): Captured {
  // Keep final snapshots, including malformed ones: newer output cannot be excused by an
  // earlier, valid frame for the same ID. Never compare the transport sequence across reloads.
  const messages = new Map<string, Fields>();
  const results = new Map<string, Fields>();
  for (const { frame, mode: actual } of wires) {
    if (actual !== mode) continue;
    const map = frame.kind === "message" ? messages : frame.kind === "tool-result" ? results : null;
    if (map === null) continue;
    const id = text(
      frame.kind === "message" ? fields(frame.message).id : fields(frame.result).toolCallId
    );
    const before = map.get(id);
    if (!before || Number(frame.seq) >= Number(before.seq)) map.set(id, frame);
  }
  return { messages, results };
}

function assess(
  check: Check,
  selected: Selected,
  rows: Row[],
  frames: Captured,
  expected: Baseline
): Result {
  const { row, hook, tool } = selected;
  if (!row && !hook) {
    return { count: 0, index: -1, source: false, wireKeys: [], transport: false };
  }
  const eventId = hook ? check.hookId : row && check.id?.(row);
  const uuid = text(row?.uuid);
  const dispatch = check.dispatch;
  const marker = check.marker;
  const label = check.source === undefined ? undefined : `${check.source}:`;
  const matches = [...frames.messages.values()].filter(({ message: value }) => {
    const message = fields(value);
    const parts = blocks(message.parts);
    if (tool) {
      return parts.some((part) => part.type === "tool-call" && part.toolCallId === tool.id);
    }
    if (eventId) {
      return (
        message.id === eventId ||
        (uuid !== "" && text(message.id).endsWith(`:${uuid}`)) ||
        (expected === "missing" && label !== undefined && parts[0]?.text === label)
      );
    }
    if (dispatch && message.dispatchMessageId === dispatch.id) return true;
    return (
      marker !== undefined &&
      message.role === check.role &&
      asText(parts).some((part) => part.includes(marker))
    );
  });
  const ids = new Set(matches.map(({ message }) => text(fields(message).id)));
  const wire = matches[0];
  const message = fields(wire?.message);
  const parts = blocks(message.parts);
  const wireText = asText(parts);
  const callParts = parts.filter((part) => part.type === "tool-call");
  const slot = tool ? callParts.findIndex((part) => part.toolCallId === tool.id) : -1;
  const call = callParts[slot];
  const resultFrame = tool?.kind === "result" ? frames.results.get(tool.id) : undefined;
  const result = fields(resultFrame?.result);
  const matchesDom = rows.flatMap((shown, index) => {
    if (ids.has(shown.id) || (eventId !== undefined && shown.id === eventId)) return [index];
    if (dispatch && shown.id === `dispatch:${dispatch.id}`) return [index];
    if (expected === "missing" && label !== undefined && normalize(shown.text[0] ?? "") === label) {
      return [index];
    }
    if (
      marker !== undefined &&
      shown.testId === check.testId &&
      shown.text.some((part) => part.includes(marker))
    ) {
      return [index];
    }
    return [];
  });
  const index = matchesDom[0] ?? -1;
  const dom = rows[index];
  const domText = dom?.text.map(normalize) ?? [];
  const first = wireText[0];
  let source = false;
  if (
    dom &&
    !dom.pending &&
    wire &&
    isRenderableFrame(wire) &&
    wire.kind === "message" &&
    wire.message.streaming !== true &&
    dom.testId === check.testId
  ) {
    if (tool) {
      // The card has no call-ID attribute. Join by the exact wire turn and its tool-part slot,
      // and check that the card at that slot renders that call's name, command and result.
      const card = dom.tools[slot];
      const args = text(call?.argsText);
      source =
        ids.has(dom.id) &&
        dom.model !== "" &&
        dom.model === message.model &&
        callParts.filter((part) => part.toolCallId === tool.id).length === 1 &&
        call?.toolName === tool.name &&
        readObject(args).command === tool.command &&
        card?.name === tool.name &&
        normalize(card.args) === normalize(args) &&
        (tool.kind === "call" ||
          (isRenderableFrame(resultFrame) &&
            normalize(tool.output) !== "" &&
            normalize(text(result.output)) === normalize(tool.output) &&
            normalize(card.output) === normalize(tool.output)));
    } else if (eventId) {
      const actualFirst = parts[0]?.type === "text" ? first : undefined;
      const body = row && check.eventBody?.(row);
      source =
        message.role === "user" &&
        ids.has(dom.id) &&
        (expected === "wrong source"
          ? text(message.id).startsWith("u") &&
            text(actualFirst).startsWith(LEGACY_TASK) &&
            actualFirst === fields(row?.message).content &&
            domText[0] === normalize(text(actualFirst))
          : message.id === eventId &&
            actualFirst === label &&
            domText[0] === label &&
            (body === undefined || (wireText[1] === body && domText[1] === normalize(body))));
    } else if (dispatch) {
      source =
        message.role === "user" &&
        message.dispatchMessageId === dispatch.id &&
        wireText.length === 1 &&
        first === dispatch.body &&
        dom.id === `dispatch:${dispatch.id}` &&
        domText.join(" ") === normalize(dispatch.body);
    } else {
      source =
        ids.has(dom.id) &&
        message.role === check.role &&
        marker !== undefined &&
        wireText.some((part) => part.includes(marker)) &&
        domText.some((part) => part.includes(marker)) &&
        (check.exactPart === undefined ||
          (wireText.includes(check.exactPart) && domText.includes(check.exactPart))) &&
        (check.role !== "assistant" ||
          (dom.model !== "" &&
            dom.model === message.model &&
            (check.reasoning !== true ||
              (dom.reasoning.some((part) => part.trim() !== "") &&
                parts.some((part) => part.type === "reasoning" && text(part.text) !== "")))));
    }
  }
  const projected = dom
    ? JSON.stringify({
        text: domText,
        model: dom.model,
        reasoning: dom.reasoning.map(normalize),
        testId: dom.testId,
        ...(tool && { card: dom.tools[slot] }),
      })
    : undefined;
  return {
    count: matchesDom.length,
    index,
    source,
    wireKeys: [...ids].sort(),
    transport: tool?.kind === "result" ? resultFrame !== undefined : matches.length > 0,
    ...(dom && { domId: dom.id }),
    ...(projected && { domDigest: new Bun.CryptoHasher("sha256").update(projected).digest("hex") }),
  };
}

type Result = {
  count: number;
  index: number;
  source: boolean;
  wireKeys: string[];
  transport: boolean;
  domId?: string;
  domDigest?: string;
};
export type Report = {
  phase: string;
  kind: string;
  operation: string;
  source?: string;
  baseline: Baseline;
  verdict?: "shown" | "omission witnessed" | "misattribution witnessed";
  beforeReload?: Result;
  afterReload?: Result;
  witness?: NativeWitness | HookWitness;
  toolCallId?: string;
  queue?: QueueWitness;
  failures: string[];
};

function problems(observed: Result, expected: Baseline): string[] {
  if (expected === "missing") {
    return observed.count === 0 && !observed.transport
      ? []
      : ["the baseline was expected to omit this native event"];
  }
  const failures: string[] = [];
  if (!observed.transport) failures.push("no matching frame");
  if (observed.count !== 1) failures.push(`${observed.count} matching rendered rows, expected one`);
  if (observed.count > 0 && !observed.source) {
    failures.push(
      expected === "wrong source"
        ? "expected the native task text under the old user attribution"
        : "wrong frame shape, source or rendered content"
    );
  }
  if (observed.wireKeys.length > 1) failures.push("duplicate wire identities");
  return failures;
}

export async function checkPhase({
  view,
  journal,
  scope,
  phase,
  cases,
  mode,
  baseline,
}: {
  view: ConversationPage;
  journal: Journal;
  scope: (rows: TranscriptRow[]) => TranscriptRow[];
  phase: string;
  cases: Check[];
  mode: Wire["mode"];
  baseline: boolean;
}): Promise<Report[]> {
  const expected = cases.map((check) => (baseline ? check.baseline : "shown"));
  let selected: Selected[] = [];
  try {
    await waitFor(
      "this phase's native witnesses",
      async () => {
        const rows = scope(await journal.read());
        selected = await Promise.all(
          cases.map(async (check) => {
            const row = check.select?.(rows);
            return { hook: await check.hook?.(rows), row, tool: row && check.tool?.(row, rows) };
          })
        );
        return selected.every(({ row, hook }) => row || hook) ? true : undefined;
      },
      12000,
      view.signal
    );
  } catch (error) {
    if (!(error instanceof WaitTimeout)) throw error;
  }

  const answerIds = new Set(
    cases.flatMap((check, index) => {
      const row = selected[index]?.row;
      return check.source === DISPATCH_ANSWERS_SOURCE && check.id && row ? [check.id(row)] : [];
    })
  );
  const exposes = (id: string, parts: string[]) => {
    const answers =
      answerIds.has(id) ||
      (id.startsWith("e:omp:") && normalize(parts[0] ?? "") === `${DISPATCH_ANSWERS_SOURCE}:`);
    return parts.some(
      (part) =>
        privateMarkers.some((marker) => part.includes(marker)) ||
        (answers && part.includes(DISPATCH_ANSWER))
    );
  };
  const expandTools = cases.some((check) => check.tool !== undefined);
  const inspect = async (transport: Wire["mode"]): Promise<Observation> => {
    let results: Result[] = [];
    let exposed = false;
    let settled = false;
    let previous = "";
    let settledAt: number | undefined;
    try {
      await waitFor(
        "the browser to draw this phase's settled rows",
        async (budget) => {
          const rows = await view.rows(budget, expandTools);
          const frames = currentFrames(view.frames, transport);
          results = cases.map((check, index) =>
            assess(check, selected[index] ?? {}, rows, frames, expected[index] ?? "shown")
          );
          // A model can quote its context. Only inspect the user-facing input.
          exposed ||= rows.some(
            (row) =>
              (row.testId === "agent-message-user" || row.testId === "agent-message-other") &&
              exposes(row.id, row.text)
          );
          exposed ||= view.frames.some(({ frame }) => {
            const message = fields(frame.message);
            return (
              frame.kind === "message" &&
              message.role === "user" &&
              exposes(text(message.id), asText(blocks(message.parts)))
            );
          });
          if (
            results.some(
              (result, index) =>
                (selected[index]?.row || selected[index]?.hook) &&
                problems(result, expected[index] ?? "shown").length > 0
            )
          ) {
            settledAt = undefined;
            return undefined;
          }
          // Omitted cases have no arrival to wait for. Give them one collective observation
          // window after the ordinary controls settle, then require the same result on replay.
          const projection = JSON.stringify(
            results.map(({ domId, domDigest, wireKeys }) => [domId, domDigest, wireKeys])
          );
          const now = performance.now();
          if (settledAt === undefined || projection !== previous) {
            settledAt = now;
            previous = projection;
          } else if (!expected.includes("missing") || now - settledAt >= 900) {
            return true;
          }
          return undefined;
        },
        12000,
        view.signal
      );
      settled = true;
    } catch (error) {
      if (!(error instanceof WaitTimeout)) throw error;
    }
    return { exposed, results, settled };
  };

  const live = await inspect(mode);
  let replay: Observation | undefined;
  try {
    await view.reload();
    replay = await inspect("replay");
  } catch (error) {
    view.signal.throwIfAborted();
    if (!(error instanceof WaitTimeout)) throw error;
  }
  view.clearCapture();

  const reports = cases.map((check, index): Report => {
    const { row, hook, tool } = selected[index] ?? {};
    const before = live.results[index];
    const after = replay?.results[index];
    const wants = expected[index] ?? "shown";
    const failures: string[] = [];
    if (!row && !hook)
      failures.push(check.hook ? "no native context hook witness" : "no native journal witness");
    if (check.kind === "Dispatch Send" && !check.dispatch) failures.push("no stored Dispatch Send");
    if (check.tool && !tool) failures.push("no exact native tool call ID");
    if (row || hook) {
      for (const [when, observed] of [
        [mode === "frame" ? "live" : "opening replay", before],
        ["reload replay", after],
      ] as const) {
        if (!observed) failures.push(`${when}: no observation`);
        else {
          for (const problem of problems(observed, wants)) failures.push(`${when}: ${problem}`);
        }
      }
      if (
        before &&
        after &&
        (before.domId !== after.domId ||
          before.domDigest !== after.domDigest ||
          JSON.stringify(before.wireKeys) !== JSON.stringify(after.wireKeys))
      ) {
        failures.push("reload changed a settled wire identity or rendered row");
      }
    }
    return {
      afterReload: after,
      baseline: check.baseline,
      beforeReload: before,
      failures,
      kind: check.kind,
      operation: check.operation,
      phase,
      queue: check.queue,
      source: check.source,
      toolCallId: tool?.id,
      witness:
        hook ??
        (row && {
          id: text(row.id) || text(row.uuid) || undefined,
          kind: "journal",
          line: row.line,
          type: text(row.type),
        }),
    };
  });
  for (const [label, observed] of [
    ["before reload", live.results],
    ["after reload", replay?.results ?? []],
  ] as const) {
    // Tool results are nested in the earlier call's card, not placed at the later journal line.
    const inOrder = selected
      .flatMap(({ row, tool }, index) => {
        const shown = observed[index]?.index ?? -1;
        return row && tool?.kind !== "result" && shown >= 0
          ? [{ line: row.line, index, shown }]
          : [];
      })
      .sort((a, b) => a.line - b.line);
    for (const [index, current] of inOrder.entries()) {
      const previous = inOrder[index - 1];
      if (previous && previous.line < current.line && previous.shown >= current.shown) {
        reports[current.index]?.failures.push(
          `${label}: transcript order reversed against ${cases[previous.index]?.kind}`
        );
      }
    }
  }
  if (!live.settled || !replay?.settled) {
    reports.push({
      baseline: "shown",
      failures: [
        ...(!live.settled ? ["the live observation did not settle"] : []),
        ...(!replay?.settled ? ["the reload observation did not settle"] : []),
      ],
      kind: "settled conversation",
      operation: "inspect rendered thread",
      phase,
    });
  }
  if (live.exposed || replay?.exposed) {
    reports.push({
      baseline: "shown",
      failures: ["the stream exposed model-only fixture text as conversation input"],
      kind: "guarded content",
      operation: "inspect rendered thread",
      phase,
    });
  }
  for (const [index, report] of reports.entries()) {
    if (report.failures.length === 0) {
      const wants = expected[index];
      report.verdict =
        wants === "missing"
          ? "omission witnessed"
          : wants === "wrong source"
            ? "misattribution witnessed"
            : "shown";
    }
  }
  return reports;
}
