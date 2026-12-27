import { readFileSync } from "node:fs";
import type { HostRecord } from "../../../packages/envoy-client/src/host/records";

export const HOST_RECORD_ENTRY = "envoy-host-record";

export interface Entry {
  readonly type?: string;
  readonly timestamp?: string;
  readonly customType?: string;
  readonly model?: string;
  readonly role?: string;
  readonly data?: {
    readonly message_id?: string;
    readonly records?: readonly HostRecord[];
    readonly route?: string;
    readonly patches?: readonly {
      readonly entryId?: string;
      readonly message?: {
        readonly retryRecovery?: {
          readonly recovery?: string;
          readonly supersededBy?: { readonly provider?: string; readonly model?: string };
        };
      };
    }[];
  };
  readonly content?: unknown;
  readonly message?: {
    readonly role?: string;
    readonly provider?: string;
    readonly model?: string;
    readonly stopReason?: string;
    readonly errorMessage?: string;
    readonly isError?: boolean;
    readonly toolName?: string;
    readonly tag?: string;
    readonly timestamp?: number;
    readonly content?: unknown;
  };
}

export function entries(file: string): Entry[] {
  let raw: string;
  try {
    raw = readFileSync(file, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
    throw error;
  }
  return raw.split("\n").flatMap((line) => {
    if (line.trim() === "") return [];
    try {
      return [JSON.parse(line) as Entry];
    } catch {
      return [];
    }
  });
}

export function text(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return JSON.stringify(content ?? "");
  return content
    .map((part: { type?: string; text?: string }) =>
      part.type === "text" ? (part.text ?? "") : ""
    )
    .join("\n");
}

export const userMessages = (file: string) =>
  entries(file).filter((entry) => entry.type === "message" && entry.message?.role === "user");
export const assistantMessages = (file: string) =>
  entries(file).filter((entry) => entry.type === "message" && entry.message?.role === "assistant");
export const turnModel = (entry: Entry) => `${entry.message?.provider}/${entry.message?.model}`;
export const cards = (all: readonly Entry[], needle: string) =>
  all.filter(
    (entry) =>
      entry.type === "custom_message" &&
      entry.customType === "envoy-message" &&
      text(entry.content).includes(needle)
  );
export const hostRecords = (all: readonly Entry[]): HostRecord[] =>
  all.flatMap((entry) =>
    entry.type === "custom" && entry.customType === HOST_RECORD_ENTRY
      ? (entry.data?.records ?? [])
      : []
  );
/** The Dispatch messages the session finished handling; an older plugin recorded only the attempt. */
export const handledAttempts = (all: readonly Entry[]): string[] => [
  ...all.flatMap((entry) =>
    entry.type === "custom" && entry.customType === "envoy-dispatch-handled-attempt"
      ? [entry.data?.message_id ?? ""]
      : []
  ),
  ...hostRecords(all).flatMap((record) => {
    if (record.kind !== "completion") return [];
    const { person } = record.payload.identity;
    return person?.resource === "message" ? [person.id] : [];
  }),
];
