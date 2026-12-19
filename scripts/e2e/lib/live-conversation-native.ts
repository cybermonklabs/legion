import {
  type AttachmentExpectation,
  claudeAttachmentId,
  isClaudeAppendUuid,
  recordedAttachmentText,
} from "./live-conversation-attachments";
import type { ConversationPage } from "./live-conversation-browser";
import { type Check, checkPhase, type Report } from "./live-conversation-check";
import {
  type NativeAttachmentProfile,
  nativeClaudePin,
  nativeMarkers,
  nativePrompt,
  nativeReply,
  nativeStartupReply,
  normalNativeTurns,
  planNativeTurns,
} from "./live-conversation-native-inputs";
import {
  nativeInstructionsMarker,
  nativeResourceMarker,
  nativeResourcePrompt,
  nativeResourceReply,
  startNativeTerminal,
} from "./live-conversation-native-terminal";
import {
  blocks,
  fields,
  idle,
  Journal,
  type Runtime,
  rpc,
  type TranscriptRow,
  text,
} from "./live-conversation-runtime";
import { paneEarlierTurns, terminalEarlierTurns } from "./live-conversation-scenarios";

/**
 * The reports of a phase's earlier turns, without the native receipt of each attachment case,
 * which its first phase's report keeps once (`exactNativeIdsObserved` counts each wire id once).
 */
export function withoutReceipts(reports: Report[]): Report[] {
  return reports.map(({ nativeAttachment: _receipt, ...report }) => report);
}

export type NativeAttachmentInventoryEntry = {
  kind: string;
  uuid: string;
  line: number;
  rendered: boolean;
};

export function assistantControl(reply: string): Check {
  return {
    kind: "assistant order control",
    operation: reply,
    baseline: "shown",
    role: "assistant",
    testId: "agent-message-assistant",
    marker: reply,
    exactPart: reply,
    select: (rows) =>
      rows.find(
        (row) =>
          row.type === "assistant" &&
          blocks(fields(row.message).content).some(
            (part) => part.type === "text" && part.text === reply
          )
      ),
  };
}

export function nativeAttachment(
  operation: string,
  attachment: AttachmentExpectation & { source?: string },
  fixture?: (row: TranscriptRow) => boolean
): Check {
  const { source = `Claude Code ${attachment.kind}`, ...expectation } = attachment;
  const { kind } = expectation;
  return {
    kind,
    operation,
    baseline: kind === "prompt_snapshot" ? "withheld" : "missing",
    source,
    id: claudeAttachmentId,
    testId: "agent-message-user",
    attachment: { ...expectation, version: nativeClaudePin },
    foldInitially: attachment.fit !== undefined || attachment.mention?.kind === "directory",
    select: (rows) =>
      rows.find(
        (row) =>
          row.type === "attachment" &&
          fields(row.attachment).type === kind &&
          (fixture?.(row) ?? true)
      ),
  };
}

const planStartup = nativeAttachment(
  "start Claude Code in plan mode",
  {
    kind: "plan_mode",
    role: "system",
    first: "Plan mode is active. The user indicated that they do not want you to execute yet",
    tail: "tie any loose ends before implementation begins.",
    withholdsMetadata: true,
  },
  (row) => fields(row.attachment).reminderType === "full"
);

const todo = nativeAttachment("write an unfinished todo, then leave it alone", {
  kind: "todo_reminder",
  role: "system",
  first: nativeMarkers.todo,
});

const normalStartup = [
  nativeAttachment("start Claude Code with Explanatory output style", {
    kind: "output_style_instructions",
    role: "system",
    first: "# Output Style: Explanatory",
  }),
  nativeAttachment("start Claude Code with Japanese as the response language", {
    kind: "language",
    role: "system",
    first: "Always respond in Japanese.",
  }),
  nativeAttachment(
    "keep the authored-ask hook's model-facing words",
    {
      kind: "hook_success",
      source: "Claude Code SessionStart hook success",
      role: "system",
      first: "Dispatch authored-ask summary:",
      withholdsMetadata: true,
    },
    (row) => text(fields(row.attachment).content).startsWith("Dispatch authored-ask summary:")
  ),
];

const normalAttachments = [
  nativeAttachment("begin a turn with a synthetic spending limit", {
    kind: "budget_usd",
    role: "system",
    first: "USD budget:",
  }),
  nativeAttachment("begin a turn with Explanatory output style", {
    kind: "output_style",
    role: "system",
    first: "Explanatory output style is active.",
  }),
  nativeAttachment(
    "Read beside a nested instruction file that exactly fits the wire part",
    {
      kind: "nested_memory",
      role: "user",
      first: nativeMarkers.fitFirst,
      tail: nativeMarkers.fitTail,
      fit: "exact",
      withholdsMetadata: true,
    },
    (row) => text(fields(row.attachment).path).endsWith("/fit/CLAUDE.md")
  ),
  nativeAttachment(
    "Read beside a nested instruction file larger than the wire part",
    {
      kind: "nested_memory",
      role: "user",
      first: nativeMarkers.longFirst,
      tail: nativeMarkers.longTail,
      fit: "truncated",
      withholdsMetadata: true,
    },
    (row) => text(fields(row.attachment).path).endsWith("/long/CLAUDE.md")
  ),
  nativeAttachment("run a PostToolUse hook that writes stderr and exits 2", {
    kind: "hook_blocking_error",
    source: "Claude Code PostToolUse hook blocking error",
    role: "system",
    first: nativeMarkers.block,
    withholdsMetadata: true,
  }),
  nativeAttachment(
    "admit the asynchronous PostToolUse hook output on a later prompt",
    {
      kind: "async_hook_response",
      role: "system",
      first: nativeMarkers.async,
    },
    (row) => {
      const response = fields(fields(row.attachment).response);
      return fields(response.hookSpecificOutput).additionalContext === nativeMarkers.async;
    }
  ),
  nativeAttachment("Write a synthetic file and admit the local language server diagnostics", {
    kind: "diagnostics",
    role: "system",
    first: nativeMarkers.diagnostic,
  }),
  nativeAttachment("ask about one auto-memory and Read a synthetic file", {
    kind: "relevant_memories",
    role: "system",
    first: nativeMarkers.memory,
    withholdsMetadata: true,
  }),
];

const snapshot = nativeAttachment(
  "withhold the native system prompt snapshot",
  {
    kind: "prompt_snapshot",
  },
  (row) => {
    const prompt = fields(row.attachment).systemPrompt;
    return (
      Array.isArray(prompt) &&
      prompt.some((part) => text(part).includes("CONVERSATION-SYSTEM-PROMPT-ONLY"))
    );
  }
);

export async function nativeAttachmentScenarios(
  view: ConversationPage,
  runtime: Runtime,
  baseline: boolean,
  profile: Exclude<NativeAttachmentProfile, "mentions">
): Promise<{ cases: Report[]; nativeInventory: NativeAttachmentInventoryEntry[] }> {
  const { signal } = view;
  const journal = new Journal(runtime.transcript);
  const inSession = (row: TranscriptRow) =>
    row.sessionId === runtime.id && row.isSidechain !== true && row.agentId === undefined;
  await idle(runtime, signal);
  await view.open(runtime.id);
  const startupCases = [
    snapshot,
    ...(profile === "plan" ? [planStartup] : normalStartup),
    assistantControl(nativeStartupReply),
  ];
  const cases = await checkPhase({
    baseline,
    journal,
    view,
    scope: (rows) => rows.filter(inSession),
    phase: `Claude Code native startup (${profile})`,
    mode: "replay",
    cases: startupCases,
  });

  const phase = `Claude Code native attachments (${profile})`;
  const floor = (await journal.read()).length;
  view.clearCapture();
  const turns = profile === "plan" ? planNativeTurns : normalNativeTurns;
  const failed = new Map<string, string>();
  for (const turn of turns) {
    try {
      await idle(runtime, signal);
      await rpc(runtime, { type: "prompt", message: nativePrompt(turn) }, "prompt_result", signal);
    } catch (error) {
      signal.throwIfAborted();
      const failure = error instanceof Error ? error.message.split("\n", 1)[0] : "runtime stopped";
      failed.set(turn, failure || "runtime stopped");
      cases.push({
        phase,
        kind: "native fixture input",
        operation: turn,
        baseline: "shown",
        failures: [failure],
      });
      break;
    }
  }
  const events = profile === "plan" ? [todo] : normalAttachments;
  const attachmentCases = [...turns.map((turn) => assistantControl(nativeReply(turn))), ...events];
  const inPhase = (row: TranscriptRow) => row.line > floor && inSession(row);
  cases.push(
    ...(await checkPhase({
      baseline,
      journal,
      view,
      scope: (rows) => rows.filter(inPhase),
      phase,
      mode: "frame",
      cases: attachmentCases,
    }))
  );
  const exactIds = cases.flatMap((check) => check.nativeAttachment?.wireId ?? []);
  if (exactIds.length !== new Set(exactIds).size) {
    cases.push({
      phase,
      kind: "append UUIDs",
      operation: "read native journal",
      baseline: "shown",
      failures: ["Attachment cases did not select distinct append UUIDs"],
    });
  }
  const ceiling = (await journal.read()).length;
  cases.push(
    ...withoutReceipts(
      await paneEarlierTurns({
        view,
        runtime,
        journal,
        phase: `Claude Code native (${profile})`,
        phases: [
          {
            cases: startupCases,
            failed: new Map(),
            scope: (rows) => rows.filter((row) => row.line <= floor && inSession(row)),
          },
          {
            cases: attachmentCases,
            failed,
            scope: (rows) => rows.filter((row) => row.line <= ceiling && inPhase(row)),
          },
        ],
        baseline,
      })
    )
  );
  return { cases, nativeInventory: await inventory(journal, runtime.id) };
}

export async function inventory(
  journal: Journal,
  id: string
): Promise<NativeAttachmentInventoryEntry[]> {
  return (await journal.read()).flatMap((row) =>
    row.sessionId === id &&
    row.isSidechain !== true &&
    row.agentId === undefined &&
    row.type === "attachment" &&
    isClaudeAppendUuid(row.uuid)
      ? [
          {
            kind: text(fields(row.attachment).type),
            uuid: row.uuid,
            line: row.line,
            rendered: recordedAttachmentText(row) !== undefined,
          },
        ]
      : []
  );
}

export async function nativeResourceScenario(
  view: ConversationPage,
  baseline: boolean,
  options: Omit<Parameters<typeof startNativeTerminal>[0], "signal" | "fixture">
): Promise<{ cases: Report[]; nativeInventory: NativeAttachmentInventoryEntry[] }> {
  const terminal = await startNativeTerminal({
    ...options,
    fixture: "resource",
    signal: view.signal,
  });
  try {
    await view.open(terminal.id);
    await terminal.submit(nativeResourcePrompt);
    const scope = (rows: TranscriptRow[]) =>
      rows.filter((row) => row.sessionId === terminal.id && row.isSidechain !== true);
    const phase = "Claude Code native terminal resource";
    const resourceCases = [
      nativeAttachment("type a native resource reference in the terminal", {
        kind: "mcp_resource",
        role: "system",
        first: nativeResourceMarker,
      }),
      nativeAttachment("admit the locally configured terminal memory index", {
        kind: "instructions",
        role: "user",
        first: nativeInstructionsMarker,
        withholdsMetadata: true,
      }),
      assistantControl(nativeResourceReply),
    ];
    const cases = await checkPhase({
      baseline,
      journal: terminal.journal,
      view,
      scope,
      phase,
      mode: "frame",
      cases: resourceCases,
    });
    const ceiling = (await terminal.journal.read()).length;
    cases.push(
      ...withoutReceipts(
        await terminalEarlierTurns({
          view,
          terminal,
          scope,
          phase,
          phases: [
            {
              cases: resourceCases,
              failed: new Map(),
              scope: (rows) => scope(rows).filter((row) => row.line <= ceiling),
            },
          ],
          baseline,
        })
      )
    );
    return { cases, nativeInventory: await inventory(terminal.journal, terminal.id) };
  } finally {
    await terminal.stop();
  }
}
