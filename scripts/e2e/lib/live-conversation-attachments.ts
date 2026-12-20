import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  capAgentStreamText,
} from "../../../packages/contracts/src/agent-stream";
import { blocks, fields, type TranscriptRow, text } from "./live-conversation-runtime";

export type NativeMentionExpectation = { name: string; path: string } & (
  | { kind: "text"; words: string }
  | { kind: "directory"; entries: readonly string[] }
  | { kind: "image"; base64: string }
);

export type AttachmentExpectation = {
  kind: string;
  version?: string;
  role?: "system" | "user";
  first?: string;
  tail?: string;
  fit?: "exact" | "truncated";
  withholdsMetadata?: boolean;
  mention?: NativeMentionExpectation;
};

export type AttachmentReceipt = {
  kind: string;
  exactUuidObserved: boolean;
  session?: string;
  version?: string;
  wireId?: string;
  recordedChars?: number;
  publicChars?: number;
  canonicalChars?: number;
  authoredFixtureMatched?: boolean;
};

export type ExpectedClaudeAttachment = {
  body: string[];
  privateValues: string[];
  guardValues: string[];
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
const ROOT = /^(?:file:[\\/]*(?:[a-z]:[\\/]*)?|(?:~|[a-z]:)?[\\/]*)/i;
const USER_OR_HOST = /^(?:file:)?(?:~[^\\/]|[\\/]{2}[^\\/])/i;
// With `.`, these are the path-name characters that join a value to a longer name or word.
const NAME_CHAR = /[A-Za-z0-9_-]/;

function pathReach(value: string): "none" | "whole" | "anywhere" {
  if (USER_OR_HOST.test(value)) return "anywhere";
  const names = value
    .replace(ROOT, "")
    .split(/[\\/]/)
    .filter((name) => name !== "").length;
  return names > 1 ? "anywhere" : names === 1 ? "whole" : "none";
}

/**
 * No ASCII letter, digit, `.`, `_` or `-` touches the value; a sentence's closing `.` may follow
 * it. A value that ends in `/` or `\` already ends where a child name starts.
 */
function standsWhole(text: string, at: number, value: string): boolean {
  const before = text.charAt(at - 1);
  const end = at + value.length;
  const after = text.charAt(end);
  return (
    before !== "." &&
    !NAME_CHAR.test(before) &&
    (value.endsWith("/") ||
      value.endsWith("\\") ||
      !NAME_CHAR.test(after === "." ? text.charAt(end + 1) : after))
  );
}

function nextWhole(text: string, value: string, from: number): number {
  let at = text.indexOf(value, from);
  while (at !== -1 && !standsWhole(text, at, value)) at = text.indexOf(value, at + 1);
  return at;
}

function nextPrivate(text: string, value: string, from: number): number {
  const reach = pathReach(value);
  return reach === "anywhere"
    ? text.indexOf(value, from)
    : reach === "whole"
      ? nextWhole(text, value, from)
      : -1;
}

/**
 * A root alone never shows. A path of two or more names, or one whose first name is a user (`~bob`)
 * or a host (`\\server`), shows wherever it appears; a one-name path such as `/app` shows only as
 * a whole path, not inside a name like `src/app/main.ts`.
 */
export function containsPrivatePath(text: string, value: string): boolean {
  return nextPrivate(text, value, 0) !== -1;
}

function replacePrivatePath(text: string, value: string, replacement: string): string {
  let replaced = "";
  let kept = 0;
  for (let at = nextPrivate(text, value, 0); at !== -1; at = nextPrivate(text, value, kept)) {
    replaced += text.slice(kept, at) + replacement;
    kept = at + value.length;
  }
  return replaced + text.slice(kept);
}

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
    default:
      return [];
  }
}

/** Check authored fixtures against canonical native fields, independently of saved narration. */
function canonicalMention(
  row: TranscriptRow,
  expected: NativeMentionExpectation
): { body: string; failures: string[]; privateValues: string[]; base64: string } {
  const attachment = fields(row.attachment);
  const name = text(attachment.displayPath);
  const content = fields(attachment.content);
  const file = fields(content.file);
  const failures: string[] = [];
  if (name !== expected.name) failures.push("the native mention did not retain its relative name");
  if (attachment[expected.kind === "directory" ? "path" : "filename"] !== expected.path) {
    failures.push("the native mention did not refer to the authored fixture");
  }
  let words = "";
  if (expected.kind === "directory") {
    if (typeof attachment.content !== "string") {
      failures.push("the native directory has no canonical listing");
    } else {
      words = attachment.content;
      const names = words.split(/\s+/);
      if (
        words.length <= 1000 ||
        expected.entries.some((entry) => names.filter((name) => name === entry).length !== 1)
      ) {
        failures.push("the canonical listing does not contain each authored entry once");
      }
    }
  } else {
    if (attachment.overTokenLimit === true) {
      failures.push("the native file exceeded the model admission limit");
    }
    if (expected.kind === "text") {
      if (file.filePath !== expected.path) {
        failures.push("the canonical file path does not match the authored fixture");
      }
      words = text(file.content);
      if (content.type !== "text" || words !== expected.words) {
        failures.push("the canonical file words do not match the authored fixture");
      }
    } else {
      words = "[image]";
      if (
        content.type !== "image" ||
        file.type !== "image/png" ||
        file.base64 !== expected.base64
      ) {
        failures.push("the canonical image does not match the authored PNG");
      }
    }
  }
  return {
    body: `${name}\n${words}`,
    failures,
    privateValues: [attachment.filename, attachment.path, file.filePath].filter(
      (value): value is string => typeof value === "string" && value !== ""
    ),
    base64: text(file.base64),
  };
}

/** The oracle works from real journal text and the public wire contract, not the projector. */
export function expectedClaudeAttachment(
  row: TranscriptRow,
  check: AttachmentExpectation
): ExpectedClaudeAttachment {
  const attachment = fields(row.attachment);
  const recorded = recordedAttachmentText(row);
  const mention = check.mention && canonicalMention(row, check.mention);
  const fallback = check.kind === "model" || check.kind === "total_tokens_reminder";
  let uncapped = mention?.body ?? recorded ?? (fallback ? text(attachment.text) : "");
  const hookName =
    check.kind === "hook_additional_context" ||
    check.kind === "hook_blocking_error" ||
    check.kind === "hook_stopped_continuation" ||
    check.kind === "hook_success"
      ? text(attachment.hookName)
      : "";
  let removedHookPrefix = false;
  if (hookName !== "") {
    const wrapper = /^<system-reminder>\n?/.exec(uncapped)?.[0] ?? "";
    const prefix = `${wrapper}${hookName} hook `;
    if (uncapped.startsWith(prefix)) {
      uncapped = wrapper + uncapped.slice(prefix.length);
      removedHookPrefix = true;
    }
  }
  // A root alone would also match slashes, tildes, and drive or file: prefixes in unrelated words,
  // so it is never redacted or guarded.
  const privateValues = [...privateFields(attachment), ...(mention?.privateValues ?? [])]
    .filter((value): value is string => typeof value === "string" && pathReach(value) !== "none")
    .sort((a, b) => b.length - a.length);
  const command =
    check.kind === "hook_blocking_error" ? text(fields(attachment.blockingError).command) : "";
  // A hook command is not a path and can carry a token, so it is hidden wherever it appears; an
  // empty or root-only command such as "/" is kept, as a root alone is never redacted or guarded.
  const hookCommand = pathReach(command) === "none" ? "" : command;
  if (!mention) {
    for (const value of privateValues) {
      uncapped = replacePrivatePath(uncapped, value, "[local path]");
    }
  }
  if (hookCommand !== "") uncapped = uncapped.replaceAll(hookCommand, "[hook metadata]");
  const guarded =
    check.kind === "async_hook_response"
      ? [attachment.hookName, attachment.processId]
      : check.kind === "diagnostics"
        ? blocks(attachment.files).map(({ uri }) => uri)
        : [];

  const cap = AGENT_STREAM_LIMITS.partChars;
  const publicText = capAgentStreamText(uncapped, cap);

  const failures: string[] = [...(mention?.failures ?? [])];
  const fixtureWords = mention?.body ?? recorded;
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
    (!fixtureWords?.includes(check.first) || !publicText.includes(check.first))
  ) {
    failures.push("native opening words were not preserved");
  }
  if (
    check.tail !== undefined &&
    (!fixtureWords?.includes(check.tail) ||
      publicText.includes(check.tail) === (check.fit === "truncated"))
  ) {
    failures.push("native terminal marker did not match the expected cut");
  }
  const retainedChars = publicText.length - AGENT_STREAM_TRUNCATION_SUFFIX.length;
  if (
    (check.fit === "exact" && (uncapped.length !== cap || publicText !== uncapped)) ||
    (check.fit === "truncated" &&
      (uncapped.length <= cap ||
        retainedChars < cap - 1 ||
        retainedChars > cap ||
        !publicText.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)))
  ) {
    failures.push("native attachment did not exercise the wire character boundary");
  }
  if (
    check.withholdsMetadata &&
    !removedHookPrefix &&
    (recorded === undefined ||
      (!privateValues.some((value) => containsPrivatePath(recorded, value)) &&
        (hookCommand === "" || !recorded.includes(hookCommand))))
  ) {
    failures.push("native attachment did not exercise metadata withholding");
  }
  // The exact body still checks redaction. The public heading can legitimately repeat the hook
  // name when it is also the hook event, so it is not forbidden across the whole row.
  return {
    body: publicText === "" ? [] : [publicText],
    privateValues,
    guardValues: [
      hookName !== attachment.hookEvent ? hookName : "",
      hookCommand,
      ...guarded,
      mention?.base64,
    ].filter((value): value is string => typeof value === "string" && value !== ""),
    failures,
    receipt: {
      kind: check.kind,
      session: text(row.sessionId),
      version: text(row.version),
      exactUuidObserved: isClaudeAppendUuid(row.uuid),
      wireId: isClaudeAppendUuid(row.uuid) ? claudeAttachmentId(row) : undefined,
      recordedChars: recorded?.length ?? 0,
      publicChars: publicText.length,
      ...(mention && {
        canonicalChars: mention.body.length,
        authoredFixtureMatched: mention.failures.length === 0,
      }),
    },
  };
}
