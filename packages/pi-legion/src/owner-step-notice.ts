import { readInboundCard } from "@legion/envoy-client/inbound-card";

/**
 * The run an `owner-step` notice told the session, as the daemon names it in the notice's payload
 * (`record.NoticeStep`): its task and its count of starts (`run`, 0 for a run the upgrade opened
 * with no count), with the role of the step (`role`, absent for the retro) and the phase the issue
 * stood in when it was told. The owner's `complete_step` names that run (`task`, `run`), and builds
 * the report the step's role would make from `phase` and `role`.
 */
export interface ToldOwnerStep {
  readonly task: string;
  readonly run: number;
  readonly role: string | undefined;
  readonly phase: string | undefined;
}

/** What one `envoy-message` card's text is: its `content` as a string, or the text of its blocks. */
function cardText(content: unknown): string | undefined {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return undefined;
  const text = content
    .map((block: unknown) =>
      typeof block === "object" && block !== null && Reflect.get(block, "type") === "text"
        ? Reflect.get(block, "text")
        : undefined
    )
    .filter((part): part is string => typeof part === "string");
  return text.length === 0 ? undefined : text.join("");
}

/**
 * The newest `owner-step` notice of `step` (its place in the task, 0 for the retro) of `issue`
 * among `entries`, a session's entries in the order they were written (`getBranch`, else
 * `getEntries`), as the session was shown it: an `envoy-message` card whose structured message is
 * the notice (`readInboundCard`), its summary `owner-step on <issue>` as the daemon writes it, and
 * whose `ownerStep` names that place. Undefined where no such card reached the session.
 */
export function newestOwnerStep(
  entries: readonly unknown[],
  issue: string,
  step: number
): ToldOwnerStep | undefined {
  for (let at = entries.length - 1; at >= 0; at -= 1) {
    const entry = entries[at];
    if (typeof entry !== "object" || entry === null) continue;
    if (
      Reflect.get(entry, "type") !== "custom_message" ||
      Reflect.get(entry, "customType") !== "envoy-message"
    )
      continue;
    const text = cardText(Reflect.get(entry, "content"));
    // Only a card whose text holds the notice's kind can be one: the rest are not decoded.
    if (text === undefined || !text.includes("owner-step")) continue;
    const notice = readInboundCard(text);
    const message = notice?.structured;
    if (
      message === undefined ||
      message.kind !== "owner-step" ||
      notice?.summary !== `owner-step on ${issue}`
    )
      continue;
    const told = message.ownerStep;
    if (typeof told !== "object" || told === null) continue;
    const task = Reflect.get(told, "task");
    const kind = Reflect.get(told, "kind");
    const place = Reflect.get(told, "place");
    const starts = Reflect.get(told, "starts") ?? 0;
    if (typeof task !== "string" || task === "" || typeof starts !== "number") continue;
    const ofStep = step === 0 ? kind === "retro" : kind === "step" && place === step;
    if (!ofStep) continue;
    return {
      task,
      run: starts,
      role: typeof message.role === "string" && message.role !== "" ? message.role : undefined,
      phase: typeof message.phase === "string" ? message.phase : undefined,
    };
  }
  return undefined;
}
