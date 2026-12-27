import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { type Json, jsonl, text } from "./host-records-runtime";

/** Words of one message. The model door looks for exactly this form in what the provider is sent. */
export function piTag(name: string): string {
  return `HOST-RECORDS-PI-${name}-${randomUUID()}`;
}

export function teamTopic(name: string): string {
  return `notifications.team.host-records-${name}-${randomUUID()}`;
}

/** The entries of one stored Oh My Pi journal, without its title slot and header. */
export function piEntries(raw: string): Json[] {
  return jsonl(raw).filter((entry) => entry.type !== "session" && entry.type !== "title");
}

/**
 * A conversation entry, in the row shape the shared schedules match: a card is a `custom_message` of type
 * `envoy-message`, and a person's turn is a `message` with the role `user`. `entry` is the stored line.
 */
export function piRow(entry: Json, session: string): Json | undefined {
  const card = entry.type === "custom_message" && entry.customType === "envoy-message";
  const turn = entry.type === "message" && entry.message?.role === "user";
  if (!card && !turn) return undefined;
  return {
    type: "user",
    sessionId: session,
    uuid: entry.id,
    message: { role: "user", content: text(card ? entry.content : entry.message.content) },
    card,
    entry,
  };
}
export function piRows(raw: string, session: string): Json[] {
  return piEntries(raw).flatMap((entry) => piRow(entry, session) ?? []);
}

/** One `envoy-host-record` entry holds one append batch. */
export function piEntryRecords(entry: Json): Json[] {
  if (entry.type !== "custom" || entry.customType !== "envoy-host-record") return [];
  assert(Array.isArray(entry.data?.records), `The host record entry ${entry.id} holds no records`);
  return entry.data.records;
}
export function piRecords(raw: string): Json[] {
  return piEntries(raw).flatMap(piEntryRecords);
}

export function asJsonl(rows: readonly Json[]): string {
  return rows.map((row) => `${JSON.stringify(row)}\n`).join("");
}
