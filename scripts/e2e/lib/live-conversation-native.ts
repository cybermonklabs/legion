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
  blocks,
  fields,
  idle,
  Journal,
  type Runtime,
  rpc,
  type TranscriptRow,
  text,
} from "./live-conversation-runtime";

export type NativeAttachmentInventoryEntry = {
  kind: string;
  uuid: string;
  line: number;
  rendered: boolean;
};

function assistantControl(reply: string): Check {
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

function nativeAttachment(
  operation: string,
  attachment: AttachmentExpectation,
  fixture?: (row: TranscriptRow) => boolean
): Check {
  const { kind } = attachment;
  return {
    kind,
    operation,
    baseline: kind === "prompt_snapshot" ? "withheld" : "missing",
    source: `Claude Code ${kind}`,
    id: claudeAttachmentId,
    testId: "agent-message-user",
    attachment: { ...attachment, version: nativeClaudePin },
    foldInitially: attachment.fit !== undefined,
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

const normalAttachments = [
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
  (row) => Array.isArray(fields(row.attachment).systemPrompt)
);

export async function nativeAttachmentScenarios(
  view: ConversationPage,
  runtime: Runtime,
  baseline: boolean,
  profile: NativeAttachmentProfile
): Promise<{ cases: Report[]; nativeInventory: NativeAttachmentInventoryEntry[] }> {
  const { signal } = view;
  const journal = new Journal(runtime.transcript);
  const inSession = (row: TranscriptRow) =>
    row.sessionId === runtime.id && row.isSidechain !== true && row.agentId === undefined;
  await idle(runtime, signal);
  await view.open(runtime.id);
  const cases =
    profile === "plan"
      ? await checkPhase({
          baseline,
          journal,
          view,
          scope: (rows) => rows.filter(inSession),
          phase: "Claude Code native plan startup",
          mode: "replay",
          cases: [planStartup, assistantControl(nativeStartupReply)],
        })
      : [];

  const phase = `Claude Code native attachments (${profile})`;
  const floor = (await journal.read()).length;
  view.clearCapture();
  const turns = profile === "plan" ? planNativeTurns : normalNativeTurns;
  for (const turn of turns) {
    try {
      await idle(runtime, signal);
      await rpc(runtime, { type: "prompt", message: nativePrompt(turn) }, "prompt_result", signal);
    } catch (error) {
      signal.throwIfAborted();
      const failure = error instanceof Error ? error.message.split("\n", 1)[0] : "runtime stopped";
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
  cases.push(
    ...(await checkPhase({
      baseline,
      journal,
      view,
      scope: (rows) => rows.filter((row) => row.line > floor && inSession(row)),
      phase,
      mode: "frame",
      cases: [...turns.map((turn) => assistantControl(nativeReply(turn))), ...events, snapshot],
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

  const nativeInventory = (await journal.read()).flatMap((row) =>
    inSession(row) && row.type === "attachment" && isClaudeAppendUuid(row.uuid)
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
  return { cases, nativeInventory };
}
