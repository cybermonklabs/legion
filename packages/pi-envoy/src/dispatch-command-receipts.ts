import { createHash } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import { customEntries } from "@legion/pi-shared/custom-entry";
import {
  handledAttemptKey,
  INTERRUPTED_COMMAND_REPLY,
  MOVED_COMMAND_REFUSAL,
} from "@legion/pi-shared/dispatch-user-turn";
import { z } from "zod";
import { SHELL_COMMAND_LATE_REPLY } from "./typed-shell";

export const COMMAND_RECEIPT_ENTRY = "envoy-dispatch-command-receipt";

const address = z.object({
  session_id: z.string().min(1),
  message_id: z.string().min(1),
  attempt: z.number().int().positive(),
});
const markedReceipt = address.extend({
  // The session stored this outcome after Dispatch confirmed the accept.
  command_outcome: z.enum(["not_sent", "refused"]).optional(),
  state: z.enum([
    "refuse",
    "spent",
    "shell-launching",
    "shell-started",
    "shell-refused",
    "shell-too-late",
  ]),
});
const answeredReceipt = address.extend({
  // The outcome the reply Dispatch stored reported, where the session recorded one.
  command_outcome: z.enum(["ran", "not_sent", "refused"]).optional(),
  state: z.literal("answered"),
});
const succeededReceipt = address.extend({
  // A silent command ran without writing a user row or posting a reply.
  state: z.literal("succeeded"),
});
const replyPendingReceipt = address.extend({
  state: z.literal("reply-pending"),
  body: z.string(),
  // The outcome the reply reports (`typedInputAnswer`), posted with its body. A reply whose
  // outcome `typedInputAnswer` cannot determine has none, and neither has a receipt an earlier
  // build wrote. Its body is then posted with no outcome.
  command_outcome: z.enum(["ran", "refused"]).optional(),
});
const receipt = z.union([
  address.extend({
    state: z.literal("pending"),
    body: z.string(),
    mode: z.enum(["aside", "steer"]),
    confirmed_at_ms: z.number().int().nonnegative(),
  }),
  succeededReceipt,
  replyPendingReceipt,
  answeredReceipt,
  markedReceipt,
]);
export type CommandAddress = z.infer<typeof address>;
export type CommandReceipt = z.infer<typeof receipt>;
type FinishedCommand = z.infer<typeof answeredReceipt> | z.infer<typeof succeededReceipt>;

/** The one key of an attempt's address that `CommandOutcomes`, `NativeWriteReceipts` and the
 *  command lock share, since each looks entries up by the others' keys. */
export function commandAddressKey(address: CommandAddress): string {
  return `${address.session_id}\0${handledAttemptKey(address.message_id, address.attempt)}`;
}

/** `data` as a saved command receipt (`COMMAND_RECEIPT_ENTRY`), or undefined where it is none. */
export function parseCommandReceipt(data: unknown): CommandReceipt | undefined {
  const read = receipt.safeParse(data);
  return read.success ? read.data : undefined;
}

export function commandReceipts(entries: readonly unknown[], session: string) {
  const receipts = new Map<string, CommandReceipt>();
  for (const data of customEntries(entries, COMMAND_RECEIPT_ENTRY)) {
    const mark = parseCommandReceipt(data);
    // Forks copy custom entries, not authority to act for their parent.
    if (mark === undefined || mark.session_id !== session) continue;
    const key = handledAttemptKey(mark.message_id, mark.attempt);
    receipts.set(key, mark);
  }
  return receipts;
}

/** Nothing of the command is left to do: Dispatch has its reply, or it ran and had none. */
export function commandFinished(command: CommandReceipt | undefined): command is FinishedCommand {
  return command?.state === "answered" || command?.state === "succeeded";
}

/** The command finished, or its reply is known and waits to be posted. */
export function commandOutcomeKnown(
  command: CommandReceipt | undefined
): command is FinishedCommand | z.infer<typeof replyPendingReceipt> {
  return commandFinished(command) || command?.state === "reply-pending";
}

/** Whether the receipt is a shell command's, which only its returned frame answers. */
export function isShellReceipt(command: CommandReceipt): boolean {
  switch (command.state) {
    case "pending":
      // A pending command is a slash command or a shell command.
      return !command.body.startsWith("/");
    case "shell-launching":
    case "shell-started":
    case "shell-refused":
    case "shell-too-late":
      return true;
    case "reply-pending":
    case "refuse":
    case "spent":
    case "answered":
    case "succeeded":
      return false;
  }
}

/** The reply for an attempt whose handling ended before Dispatch stored one: the reply the command
 *  already has, or what its receipt says became of it. A finished command has none to post. */
export function recoveredCommandReply(
  command: Exclude<CommandReceipt, { state: "pending" }>
): string | undefined {
  switch (command.state) {
    case "reply-pending":
      return command.body;
    case "refuse":
      return MOVED_COMMAND_REFUSAL;
    case "spent":
      return INTERRUPTED_COMMAND_REPLY;
    case "shell-launching":
      return "Pi could not confirm whether the shell command started. The result is unknown. Pi did not run the command again.";
    case "shell-started":
      return "Pi launched the shell for this command. The original delivery ended before Dispatch confirmed its result. The result is unknown. Pi did not run the command again.";
    case "shell-refused":
      return "The shell command was not run.";
    case "shell-too-late":
      return SHELL_COMMAND_LATE_REPLY;
    case "answered":
    case "succeeded":
      return undefined;
  }
}

/** An outcome a command receipt saved for its command's reply (`savedCommandOutcome`). */
export type CommandOutcome = NonNullable<z.infer<typeof answeredReceipt>["command_outcome"]>;

/** The outcome the receipt saved for its command's reply, if it saved one. */
export function savedCommandOutcome(command: CommandReceipt): CommandOutcome | undefined {
  return "command_outcome" in command ? command.command_outcome : undefined;
}

interface HeldOutcome {
  readonly command: CommandReceipt;
  // A posted reply may have no classified command outcome. Keep its result evidence when the
  // reply-pending record becomes answered: its generated prompt may still be queued.
  readonly hasResult: boolean;
  saved: boolean;
}

/** Each attempt's latest command outcome and result evidence, including after its transcript closes. */
export class CommandOutcomes {
  private readonly outcomes = new Map<string, HeldOutcome>();
  private readonly unsaved = new Set<HeldOutcome>();
  private readonly unfinishedOutcomes = new Map<string, CommandReceipt>();

  constructor(
    private readonly options: {
      readonly save: (command: CommandReceipt) => void;
      readonly warn: (error: unknown) => void;
    }
  ) {}

  get(address: CommandAddress): CommandReceipt | undefined {
    return this.outcomes.get(commandAddressKey(address))?.command;
  }

  /** A command result this process observed, even after its reply was posted. */
  hasResult(address: CommandAddress): boolean {
    return this.outcomes.get(commandAddressKey(address))?.hasResult === true;
  }

  /** Commands this process can still owe a reply for, regardless of the open transcript. */
  unfinished(): IterableIterator<CommandReceipt> {
    return this.unfinishedOutcomes.values();
  }

  /** Records and saves `command`; false, recording nothing, once its attempt has finished. */
  complete(command: CommandReceipt): boolean {
    const key = commandAddressKey(command);
    // A late host answer must not overwrite an already restored terminal outcome.
    const previous = this.outcomes.get(key);
    if (commandFinished(previous?.command)) return false;
    const outcome: HeldOutcome = {
      command,
      hasResult:
        previous?.hasResult === true ||
        command.state === "reply-pending" ||
        command.state === "succeeded" ||
        ("command_outcome" in command && command.command_outcome !== undefined),
      saved: false,
    };
    this.outcomes.set(key, outcome);
    if (previous !== undefined) this.unsaved.delete(previous);
    if (commandFinished(command)) this.unfinishedOutcomes.delete(key);
    else this.unfinishedOutcomes.set(key, command);
    this.unsaved.add(outcome);
    this.save(outcome);
    return true;
  }

  /** Whether the attempt has no outcome left to save. */
  saved(address: CommandAddress): boolean {
    return this.outcomes.get(commandAddressKey(address))?.saved ?? true;
  }

  /** The outcomes this process holds and saved for the attempts of `session`. */
  *savedOf(session: string): IterableIterator<CommandReceipt> {
    for (const { command, saved } of this.outcomes.values()) {
      if (saved && command.session_id === session) yield command;
    }
  }

  /** Saves again each outcome whose save failed. */
  retry(): void {
    for (const outcome of this.unsaved) this.save(outcome);
  }

  private save(outcome: HeldOutcome): void {
    try {
      this.options.save(outcome.command);
      outcome.saved = true;
      this.unsaved.delete(outcome);
    } catch (error) {
      this.options.warn(error);
    }
  }
}

const lateReceipt = z.union([
  succeededReceipt,
  replyPendingReceipt,
  answeredReceipt,
  markedReceipt.extend({ state: z.enum(["refuse", "spent", "shell-too-late"]) }),
]);

// Outcomes belong to the addressed session even while its transcript is closed.
// Private records can retain a result to post, but cannot authorize command execution.
function lateReceiptFile(env: NodeJS.ProcessEnv, address: CommandAddress): string {
  const key = handledAttemptKey(address.message_id, address.attempt);
  const name = createHash("sha256").update(key).digest("hex");
  return join(sessionDirectory(env, address.session_id), "late-command-receipts", name);
}

export function recordLateCommandReceipt(
  env: NodeJS.ProcessEnv,
  mark: z.infer<typeof lateReceipt>
): void {
  const file = lateReceiptFile(env, mark);
  mkdirSync(dirname(file), { recursive: true, mode: 0o700 });
  writeAtomically(file, `${JSON.stringify(mark)}\n`);
}

export function readLateCommandReceipt(env: NodeJS.ProcessEnv, want: CommandAddress) {
  try {
    const mark = lateReceipt.parse(JSON.parse(readFileSync(lateReceiptFile(env, want), "utf8")));
    if (
      mark.session_id === want.session_id &&
      mark.message_id === want.message_id &&
      mark.attempt === want.attempt
    ) {
      return mark;
    }
  } catch (error) {
    if (!hasErrnoCode(error, "ENOENT")) throw error;
  }
  return undefined;
}
