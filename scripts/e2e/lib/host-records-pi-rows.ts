import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { type Json, jsonl, text } from "./host-records-runtime";

export function piTag(name: string): string {
  return `HOST-RECORDS-PI-${name}-${randomUUID()}`;
}

export function teamTopic(name: string): string {
  return `notifications.team.host-records-${name}-${randomUUID()}`;
}

export function piEntries(raw: string): Json[] {
  return jsonl(raw).filter((entry) => entry.type !== "session" && entry.type !== "title");
}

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
/** Whether a message tells the agent that it may be a repeat. */
export function saysItMayBeARepeat(words: string): boolean {
  return /\bThis may be a repeat: (?:you or another session may have handled this message already|the session ended before it could tell)\b/.test(words);
}

/** The text of the notices that the plugin keeps for the agent and has not handed over yet. */
export function keptNotices(raw: string): string {
  const notices = piEntries(raw).flatMap(({ type, data }) =>
    type === "custom" && typeof data?.id === "string" ? [data] : []
  );
  const handed = new Set(notices.flatMap(({ id, handed }) => (handed === true ? [id] : [])));
  return notices
    .filter(({ id, content }) => typeof content === "string" && !handed.has(id))
    .map(({ content }) => content)
    .join("\n");
}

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
