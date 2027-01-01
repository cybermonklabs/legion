import { recordOf } from "./corpus-io";
import { type DispatchActor, isOwnerAct } from "./dispatch-read";
import type { HistoricalEvent } from "./owner-evidence";
import type { PrincipleEntry } from "./owner-principles";

export interface OwnerWords {
  at: string;
  source: string;
  text: string;
  decision?: boolean;
  actor?: DispatchActor | null;
}
const metadata = new Set([
  "id",
  "artifact_id",
  "artifactId",
  "name",
  "title",
  "number",
  "version",
  "version_id",
  "requested_version",
  "issue_key",
  "status",
  "previous_status",
  "from",
  "to",
  "relation",
  "target",
  "child",
  "parent",
  "root",
  "links",
  "linked_issue_key",
  "changed",
  "question",
  "options",
  "multiple",
  "kind",
  "answer",
  "selected",
  "selected_option_ids",
  "selected_options",
  "chosen_option_ids",
  "chosen_options",
  "choices",
  "label",
  "value",
  "words",
  "resolution",
  "reason",
  "created_at",
  "updated_at",
  "answered_at",
  "approval",
  "documents",
  "comment",
  "message",
  "actor",
  "by",
]);
function compact(value: unknown, text: boolean, field = ""): unknown {
  if (Array.isArray(value)) return value.map((item) => compact(item, text, field));
  const record = recordOf(value);
  if (!record) return value;
  return Object.fromEntries(
    Object.entries(record)
      .filter(
        ([key]) =>
          metadata.has(key) ||
          (text && ["body", "text", "markdown", "content"].includes(key)) ||
          (field === "options" && key === "description")
      )
      .map(([key, item]) => [key, compact(item, text, key)])
  );
}
export function compactRecord(event: HistoricalEvent) {
  return {
    at: event.created_at,
    type: event.type,
    actor: event.actor
      ? { kind: event.actor.kind, id: event.actor.id, act: event.actor.act }
      : null,
    payload: compact(event.payload, /^(?:comment|message|ask)\./.test(event.type)) as Record<
      string,
      unknown
    >,
  };
}
export type CompactRecord = ReturnType<typeof compactRecord>;
export function renderRecords(records: readonly CompactRecord[]) {
  return records
    .map(
      (record) =>
        `${record.at} ${record.type} ${record.actor?.kind ?? "system"}:${record.actor?.id ?? ""}${record.actor?.act != null ? " [agent act with owner's token]" : ""}\n${Object.entries(
          record.payload
        )
          .map(
            ([key, value]) => `${key}: ${typeof value === "string" ? value : JSON.stringify(value)}`
          )
          .join("\n")}`
    )
    .join("\n\n");
}
export function issueOwnerWords(events: readonly HistoricalEvent[], person: string): OwnerWords[] {
  return events
    .filter(
      (event) => isOwnerAct(event.actor, person) && /^(?:comment|message|ask)\./.test(event.type)
    )
    .flatMap((event) => {
      const payload = compactRecord(event).payload;
      const text = [
        payload.body,
        payload.text,
        payload.markdown,
        payload.content,
        payload.answer,
        payload.words,
        payload.selected,
        payload.selected_options,
        payload.chosen_options,
      ]
        .filter((value) => value !== null && value !== undefined)
        .map((value) => (typeof value === "string" ? value : JSON.stringify(value)))
        .join("\n");
      if (!text) return [];
      const kind =
        event.type.split(".")[0] === "ask"
          ? "ask"
          : event.type.split(".")[0] === "message"
            ? "message"
            : "comment";
      return [
        {
          at: event.created_at,
          source: `dispatch://${event.issue_key}/${kind}/${String(payload.id ?? event.id)}`,
          text,
          decision: event.type === "ask.answered",
          actor: event.actor,
        },
      ];
    });
}
export function issueTitleBefore(
  events: readonly HistoricalEvent[],
  before: string
): string | null {
  const cut = Date.parse(before);
  let title: string | null = null,
    newestAt = -Infinity,
    newestSequence = -Infinity;
  for (const event of events) {
    if (
      !/^(?:issue.created|issue.updated)$/.test(event.type) ||
      typeof event.payload.title !== "string"
    )
      continue;
    const at = Date.parse(event.created_at);
    if (!(at < cut) || at < newestAt || (at === newestAt && event.seq <= newestSequence)) continue;
    title = event.payload.title;
    newestAt = at;
    newestSequence = event.seq;
  }
  return title;
}

export function ownerWordEntries(words: readonly OwnerWords[]): PrincipleEntry[] {
  return words.map((word) => ({
    text: word.text,
    newestAt: word.at,
    directive:
      word.decision === true ||
      /^(?:Please\s+)?(?:Use|Keep|Do not|Don't|Stop|Approve|Remove|Replace)\b|^(?:I want|We should|You should|You must|We must)\b/i.test(
        word.text
      ),
    sources: [{ link: word.source, at: word.at, actor: word.actor ?? null }],
  }));
}
// A compact packet measured 2.29 bytes/token; round down for a conservative estimate.
// The 1M context leaves 200k for up to 128k output, skill instructions and tool overhead.
export const MAX_PACKET_TOKENS = 800_000;
export const BYTES_PER_TOKEN = 2.2;
export function packetSize(
  caseId: string,
  components: Readonly<Record<string, string>>,
  maxTokens = MAX_PACKET_TOKENS
) {
  const sizes = Object.entries(components).map(([component, text]) => ({
    component,
    bytes: Buffer.byteLength(text),
  }));
  const bytes = sizes.reduce((sum, component) => sum + component.bytes, 0);
  const estimatedTokens = Math.ceil(bytes / BYTES_PER_TOKEN);
  if (estimatedTokens > maxTokens) {
    const largest = sizes.sort((left, right) => right.bytes - left.bytes)[0];
    throw new Error(
      `Packet ${caseId}: ${estimatedTokens} estimated tokens exceeds ${maxTokens}; largest component ${largest?.component} (${largest?.bytes} bytes)`
    );
  }
  return { bytes, estimatedTokens, components: sizes };
}
