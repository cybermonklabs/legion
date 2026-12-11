import { readInboundCard } from "@legion/envoy-client/inbound-card";

const DAEMON_SENDER = /^legion-daemon:[^\s()]+(?: \([\s\S]*\))?$/;

export interface ToldOwnerStep {
  readonly task: string;
  readonly run: number;
  readonly role: string | undefined;
  readonly phase: string | undefined;
}

/** The text of a shown card's `content`: a string as it is, and the `text` of each text block of a
 * list of blocks, joined; any other content holds none. */
function cardText(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content
    .map((block: unknown) =>
      typeof block === "object" && block !== null && Reflect.get(block, "type") === "text"
        ? Reflect.get(block, "text")
        : ""
    )
    .filter((part): part is string => typeof part === "string")
    .join("");
}

/** The newest owner-step notice of step `step` of `issue` among `entries`, the session entries the
 * host gives: its current branch, or every entry of the session where the host reads no branch.
 * Where `filter` gives a task or run, only a matching notice is read.
 * It reads the structured Envoy cards those entries show. */
export function newestOwnerStep(
  entries: readonly unknown[],
  issue: string,
  step: number,
  filter?: { readonly task?: string; readonly run?: number }
): ToldOwnerStep | undefined {
  for (let at = entries.length - 1; at >= 0; at -= 1) {
    const entry = entries[at];
    if (
      typeof entry !== "object" ||
      entry === null ||
      Reflect.get(entry, "type") !== "custom_message" ||
      Reflect.get(entry, "customType") !== "envoy-message"
    )
      continue;
    const text = cardText(Reflect.get(entry, "content"));
    if (!text.includes("owner-step")) continue;
    const card = readInboundCard(text);
    if (card?.from === undefined || !DAEMON_SENDER.test(card.from)) continue;
    const message = card?.structured;
    if (message?.kind !== "owner-step" || card?.summary !== `owner-step on ${issue}`) continue;
    const named = message.ownerStep;
    if (typeof named !== "object" || named === null) continue;
    const task = Reflect.get(named, "task");
    const run = Reflect.get(named, "starts") ?? 0;
    const kind = Reflect.get(named, "kind");
    if (
      typeof task !== "string" ||
      task === "" ||
      typeof run !== "number" ||
      !Number.isSafeInteger(run) ||
      run < 0
    )
      continue;
    if (step === 0 ? kind !== "retro" : kind !== "step" || Reflect.get(named, "place") !== step)
      continue;
    if (filter?.task !== undefined && task !== filter.task) continue;
    if (filter?.run !== undefined && run !== filter.run) continue;
    return {
      task,
      run,
      role: typeof message.role === "string" && message.role !== "" ? message.role : undefined,
      phase: typeof message.phase === "string" ? message.phase : undefined,
    };
  }
  return undefined;
}
