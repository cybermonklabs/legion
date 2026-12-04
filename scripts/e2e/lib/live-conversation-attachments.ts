import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
} from "../../../packages/contracts/src/agent-stream";
import { blocks, fields, type TranscriptRow, text } from "./live-conversation-runtime";

export type AttachmentExpectation = {
  kind: string;
  version?: string;
  role?: "system" | "user";
  first?: string;
  tail?: string;
  fit?: "exact" | "truncated";
  withholdsMetadata?: boolean;
};

export type AttachmentReceipt = {
  kind: string;
  exactUuidObserved: boolean;
  session?: string;
  version?: string;
  wireId?: string;
  recordedChars?: number;
  publicChars?: number;
};

export type ExpectedClaudeAttachment = {
  body: string[];
  privateValues: string[];
  failures: string[];
  receipt: AttachmentReceipt;
};

export const claudeAttachmentId = (row: TranscriptRow) => `e:${text(row.uuid)}`;

export function isClaudeAppendUuid(value: unknown): value is string {
  return typeof value === "string" && /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i.test(value);
}

/** Read the words Claude saved, not the attachment data it used to make them. */
export function recordedAttachmentText(row: TranscriptRow): string | undefined {
  const words: string[] = [];
  for (const { content } of blocks(row.rendered)) {
    const parts = typeof content === "string" ? [{ type: "text", text: content }] : blocks(content);
    if (!parts.length) return undefined;
    for (const part of parts) {
      if (part.type !== "text" || typeof part.text !== "string" || !part.text) return undefined;
      words.push(part.text);
    }
  }
  return words.length ? words.join("\n") : undefined;
}

const list = (value: unknown): unknown[] => (Array.isArray(value) ? value : []);

/** Metadata interpolated by the fixture's native renderers, but not public conversation words. */
function privateFields(attachment: Record<string, unknown>): unknown[] {
  switch (attachment.type) {
    case "environment": {
      const snapshot = fields(attachment.snapshot);
      return [
        snapshot.workingDirectory,
        snapshot.scratchpadDirectory,
        ...list(snapshot.additionalWorkingDirectories),
        ...blocks(attachment.changes).flatMap((change) =>
          change.field === "workingDirectory"
            ? [change.from]
            : change.field === "additionalWorkingDirectories"
              ? [...list(change.added), ...list(change.removed)]
              : []
        ),
      ];
    }
    case "invoked_skills":
      return blocks(attachment.skills).map(({ path }) => path);
    case "nested_memory":
      return [fields(attachment.content).path];
    case "plan_mode":
      return [
        attachment.planFilePath,
        attachment.workshopActiveDocPath,
        attachment.workshopOfferDocPath,
      ];
    case "relevant_memories":
      return blocks(attachment.memories).map(({ path }) => path);
    case "instructions":
      return [...blocks(attachment.files).map(({ path }) => path), ...list(attachment.removed)];
    case "hook_success":
    case "hook_additional_context":
      return [attachment.hookName];
    case "hook_blocking_error":
      return [attachment.hookName, fields(attachment.blockingError).command];
    default:
      return [];
  }
}

/** The oracle works from real journal text and the public wire contract, not the projector. */
export function expectedClaudeAttachment(
  row: TranscriptRow,
  check: AttachmentExpectation
): ExpectedClaudeAttachment {
  const attachment = fields(row.attachment);
  const recorded = recordedAttachmentText(row);
  const fallback = check.kind === "model" || check.kind === "total_tokens_reminder";
  let uncapped = recorded ?? (fallback ? text(attachment.text) : "");
  const privateValues = privateFields(attachment)
    .filter((value): value is string => typeof value === "string" && value.length > 0)
    .sort((a, b) => b.length - a.length);
  const replacement = check.kind.startsWith("hook_") ? "[hook metadata]" : "[local path]";
  for (const value of privateValues) uncapped = uncapped.replaceAll(value, replacement);
  const guarded =
    check.kind === "async_hook_response"
      ? [attachment.hookName, attachment.processId]
      : check.kind === "diagnostics"
        ? blocks(attachment.files).map(({ uri }) => uri)
        : [];

  const cap = AGENT_STREAM_LIMITS.partChars;
  let publicText = uncapped;
  if (uncapped.length > cap) {
    const available = cap - AGENT_STREAM_TRUNCATION_SUFFIX.length;
    const prefix = uncapped.slice(0, available).replace(/[\uD800-\uDBFF]$/u, "");
    publicText = prefix + AGENT_STREAM_TRUNCATION_SUFFIX;
  }

  const failures: string[] = [];
  if (
    !isClaudeAppendUuid(row.uuid) ||
    row.type !== "attachment" ||
    attachment.type !== check.kind
  ) {
    failures.push("no exact native attachment UUID");
  }
  if (check.version !== undefined && row.version !== check.version) {
    failures.push(`native append was not written by Claude Code ${check.version}`);
  }
  if (check.role !== undefined && row.renderedRole !== check.role) {
    failures.push(`native attachment was not rendered for ${check.role}`);
  }
  if (
    check.first !== undefined &&
    (!recorded?.includes(check.first) || !publicText.includes(check.first))
  ) {
    failures.push("native opening words were not preserved");
  }
  if (
    check.tail !== undefined &&
    (!recorded?.includes(check.tail) ||
      publicText.includes(check.tail) === (check.fit === "truncated"))
  ) {
    failures.push("native terminal marker did not match the expected cut");
  }
  if (
    (check.fit === "exact" && (uncapped.length !== cap || publicText !== uncapped)) ||
    (check.fit === "truncated" &&
      (uncapped.length <= cap ||
        publicText.length > cap ||
        !publicText.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)))
  ) {
    failures.push("native attachment did not exercise the wire character boundary");
  }
  if (check.withholdsMetadata && !privateValues.some((value) => recorded?.includes(value))) {
    failures.push("native attachment did not exercise metadata withholding");
  }
  // The exact body still checks redaction. The public heading can legitimately repeat the hook
  // name when it is also the hook event, so it is not forbidden across the whole row.
  const publicHookEvent =
    check.kind === "hook_additional_context" ? attachment.hookEvent : undefined;
  return {
    body: publicText === "" ? [] : [publicText],
    privateValues: [
      ...privateValues.filter((value) => value !== publicHookEvent),
      ...guarded.filter((value): value is string => typeof value === "string" && value !== ""),
    ],
    failures,
    receipt: {
      kind: check.kind,
      session: text(row.sessionId),
      version: text(row.version),
      exactUuidObserved: isClaudeAppendUuid(row.uuid),
      wireId: isClaudeAppendUuid(row.uuid) ? claudeAttachmentId(row) : undefined,
      recordedChars: recorded?.length ?? 0,
      publicChars: publicText.length,
    },
  };
}
