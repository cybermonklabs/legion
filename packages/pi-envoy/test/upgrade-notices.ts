import { envoyNoticeText } from "@legion/envoy-client/envoy-notice";

export const OLD_INBOUND_RESTORED =
  'envoy:\n  notice: Envoy inbound restored\n  detail: "The listener accepted a registration of this session, so the session receives Envoy messages again. What the stream stored while it received nothing arrives now."';
export const OLD_REGISTRATION_RECORDED =
  "envoy:\n  notice: Envoy inbound restored\n  detail: The listener recorded a registration of this session. A message the stream stored that has not reached the session arrives now.";
export const OLD_GITHUB_FOLLOWED =
  'envoy:\n  notice: Envoy GitHub topics followed again\n  detail: "The listener accepted a registration of this session, so it follows this session\'s GitHub topics again, and their messages reach the session again. A GitHub message the listener withheld meanwhile may be missing."';

type OldOutage = "unrecorded" | "github_withheld" | "refused" | "unreached" | "no_relay";

const NO_CONSUMER =
  "The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works";
const ARRIVES_LATER = "what the stream stored meanwhile arrives once a registration is accepted.";

export function oldUnavailableNotice(
  { kind, why }: { readonly kind: OldOutage; readonly why: string },
  retrying = "the session registers again within 15 s until a registration is accepted"
): string {
  const everyHeartbeat = `${NO_CONSUMER}, and the session registers again at every heartbeat; ${ARRIVES_LATER}`;
  const details: Record<OldOutage, string> = {
    unrecorded:
      "This session's registration is not recorded for certain: the listener's message bus did not answer in time, so the listener may or may not have recorded it. Envoy messages may still reach the session, but nothing confirms it until a registration is accepted. Everything else works, and the session registers again at every heartbeat.",
    github_withheld:
      "The listener could not read the repositories of this session's projects. Some GitHub messages may be missing. Check GitHub for updates to the repositories you follow. The listener refused this registration. If the listener already held a registration of this session, it kept that registration and the session's consumer, so the session receives the messages of every other topic the listener follows for it; a topic the session began to follow after its last accepted registration is followed only once a registration is accepted. If the listener held no registration of this session, the session receives nothing until a registration is accepted. The session registers again at every heartbeat.",
    refused: everyHeartbeat,
    unreached: `${NO_CONSUMER}; ${retrying}; ${ARRIVES_LATER}`,
    no_relay: everyHeartbeat,
  };
  return envoyNoticeText({
    notice:
      kind === "github_withheld" ? "Envoy GitHub topics withheld" : "Envoy inbound unavailable",
    error: why,
    detail: details[kind],
  });
}
