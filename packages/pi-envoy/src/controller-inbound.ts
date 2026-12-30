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
  if (typeof payload.kind !== "string") return false;
  const storedKey = envelope.source_dedupe_key ?? envelope.dedupe_key;
  if (typeof storedKey !== "string") return false;
  const key = storedKey.replace(/^envoy\.role\.forward\./, "").replace(/^publish\./, "");
  if (!outboxNoticeKey.test(key) || (payload.key !== undefined && payload.key !== key)) {
    return false;
  }
  try {
    const stored = await reader.read(key);
    return (
      envelope.payload_summary === `${payload.kind} on ${stored.issue}` &&
      Bun.deepEquals(payload, stored.notice)
    );
  } catch {
    return false;
  }
}
