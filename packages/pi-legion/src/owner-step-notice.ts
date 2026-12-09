import { readInboundCard } from "@legion/envoy-client/inbound-card";

export interface ToldOwnerStep {
  readonly task: string;
  readonly run: number;
  readonly role: string | undefined;
  readonly phase: string | undefined;
}

/** Reads structured Envoy cards already shown on this session's current branch. */
export function newestOwnerStep(entries: readonly unknown[], issue: string, step: number): ToldOwnerStep | undefined {
  for (let at = entries.length - 1; at >= 0; at -= 1) {
    const entry = entries[at];
    if (typeof entry !== "object" || entry === null || Reflect.get(entry, "type") !== "custom_message" ||
      Reflect.get(entry, "customType") !== "envoy-message") continue;
    const content = Reflect.get(entry, "content");
    const text = typeof content === "string" ? content : Array.isArray(content)
      ? content.map((block: unknown) => typeof block === "object" && block !== null && Reflect.get(block, "type") === "text"
        ? Reflect.get(block, "text") : "").filter((part): part is string => typeof part === "string").join("") : "";
    if (!text.includes("owner-step")) continue;
    const card = readInboundCard(text);
    const message = card?.structured;
    if (message?.kind !== "owner-step" || card?.summary !== `owner-step on ${issue}`) continue;
    const named = message.ownerStep;
    if (typeof named !== "object" || named === null) continue;
    const task = Reflect.get(named, "task");
    const run = Reflect.get(named, "starts") ?? 0;
    const kind = Reflect.get(named, "kind");
    if (typeof task !== "string" || task === "" || typeof run !== "number" || !Number.isSafeInteger(run) || run < 0) continue;
    if (step === 0 ? kind !== "retro" : kind !== "step" || Reflect.get(named, "place") !== step) continue;
    return {
      task,
      run,
      role: typeof message.role === "string" && message.role !== "" ? message.role : undefined,
      phase: typeof message.phase === "string" ? message.phase : undefined,
    };
  }
  return undefined;
}
