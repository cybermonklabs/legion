import { legionControllerNoticeSubject, ROLE_TOPIC_PREFIX, roleProject } from "@legion/contracts";
import type { RenderInboundResult } from "@legion/envoy-client/delivery";
import type { ControllerNoticeReader } from "@legion/pi-shared/interface";

export type ControllerInbound = { readonly kind: "person" } | { readonly kind: "deliver" };

export function controllerInbound(rendered: RenderInboundResult): ControllerInbound {
  const actor = rendered.dispatchActor;
  return rendered.envelope?.source === "dispatch" &&
    actor?.kind === "user" &&
    actor.act === undefined
    ? { kind: "person" }
    : { kind: "deliver" };
}

const outboxNoticeKey = /^legion-outbox:[1-9][0-9]*(?::[1-9][0-9]*)?(?::r[1-9][0-9]*)?$/;

// The kinds an older daemon sent its controller, and the class it marked each
// with. The Envoy listener's `legacyControllerClasses` (cmd/listener/role_takeover.go)
// retires exactly these; any other kind, tree-stalled included, reaches the model.
// Both packages' tests compare their copy with
// packages/contracts/fixtures/retired-controller-notice-kinds.json.
export const RETIRED_CONTROLLER_CLASS: ReadonlyMap<string, string> = new Map([
  ["held", "escalation"],
  ["architect-escalation", "escalation"],
  ...[
    "triage",
    "slot-free",
    "todo",
    "tick",
    "parked-decision",
    "project-paused",
    "project-resumed",
    "pod-wait-held",
    "architect-stalled",
    "intake-gave-up",
    "core-obligation-controller",
    "worker-died",
    "update-stalled",
    "agent-question",
    "agent-decision",
    "memory-guard-kill",
    "production-check-held",
    "merge-unread",
  ].map((kind) => [kind, "wake"] as const),
]);

function retiredKind(payload: Record<string, unknown>, key: string): boolean {
  if (typeof payload.kind !== "string") return false;
  const retiredClass = RETIRED_CONTROLLER_CLASS.get(payload.kind);
  if (retiredClass === undefined) return false;
  if (payload.origin === undefined && payload.class === undefined && payload.key === undefined) {
    return true;
  }
  return payload.origin === "daemon" && payload.key === key && payload.class === retiredClass;
}

export async function matchesRetiredControllerNotice(
  envelope: RenderInboundResult["envelope"],
  reader: ControllerNoticeReader
): Promise<boolean> {
  const project = roleProject(reader.role);
  if (
    envelope?.source !== "agent" ||
    envelope.payload === undefined ||
    (envelope.source_session &&
      envelope.source_session !== `legion-daemon:${project.toUpperCase()}`) ||
    (envelope.topic !== `${ROLE_TOPIC_PREFIX}${reader.role}` &&
      envelope.topic !== legionControllerNoticeSubject(project.toLowerCase()))
  ) {
    return false;
  }
  let payload: Record<string, unknown>;
  try {
    const parsed: unknown = JSON.parse(envelope.payload);
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return false;
    payload = parsed as Record<string, unknown>;
  } catch {
    return false;
  }
  const storedKey = envelope.source_dedupe_key ?? envelope.dedupe_key;
  if (typeof storedKey !== "string") return false;
  const key = storedKey.replace(/^envoy\.role\.forward\./, "").replace(/^publish\./, "");
  if (!outboxNoticeKey.test(key) || !retiredKind(payload, key)) {
    return false;
  }
  try {
    const stored = await reader.read(key);
    return (
      payload.kind !== "architect-escalation" &&
      envelope.payload_summary === `${payload.kind} on ${stored.issue}` &&
      Bun.deepEquals(payload, stored.notice)
    );
  } catch {
    return false;
  }
}
