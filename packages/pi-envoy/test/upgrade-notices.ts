import type { InboundOutageKind } from "@legion/envoy-client/inbound-outage";
import { inboundUnavailableNoticeText } from "@legion/envoy-client/inbound-outage";
import { REPLAY_NOTICE_ENTRY } from "../src/missed-messages";

export const OLD_INBOUND_RESTORED =
  'envoy:\n  notice: Envoy inbound restored\n  detail: "The listener accepted a registration of this session, so the session receives Envoy messages again. What the stream stored while it received nothing arrives now."';
export const OLD_REGISTRATION_RECORDED =
  "envoy:\n  notice: Envoy inbound restored\n  detail: The listener recorded a registration of this session. A message the stream stored that has not reached the session arrives now.";
export const OLD_GITHUB_FOLLOWED =
  'envoy:\n  notice: Envoy GitHub topics followed again\n  detail: "The listener accepted a registration of this session, so it follows this session\'s GitHub topics again, and their messages reach the session again. A GitHub message the listener withheld meanwhile may be missing."';

const STALE_KINDS: readonly InboundOutageKind[] = [
  "refused",
  "unrecorded",
  "unreached",
  "no_relay",
];

const staleNotices = Array.from({ length: 14 }, (_, i) => {
  const kind = STALE_KINDS[i % 4]!;
  return [
    inboundUnavailableNoticeText({ kind, why: `consumer_error ${i}` }),
    kind === "unrecorded" ? OLD_REGISTRATION_RECORDED : OLD_INBOUND_RESTORED,
  ];
}).flat();

export const UPGRADE_KEEP = [
  inboundUnavailableNoticeText({ kind: "github_withheld", why: "repository access" }),
  "Some messages may be missing.",
  "Keep my text containing Envoy inbound restored.",
];

export const UPGRADE_FRESH = "A fresh notice added before restart.";

function pending(id: string, content: string) {
  return {
    type: "custom",
    customType: REPLAY_NOTICE_ENTRY,
    data: { id, content },
  };
}

function handed(id: string) {
  return {
    type: "custom",
    customType: REPLAY_NOTICE_ENTRY,
    data: { id, handed: true },
  };
}

export function upgradeReplayEntries() {
  const rows = [...staleNotices, ...UPGRADE_KEEP].map((content, i) =>
    pending(`saved-${i}`, content)
  );
  const alreadyHanded = pending("done", UPGRADE_KEEP[0]!);
  return [...rows, alreadyHanded, handed("done")];
}

export function upgradeKeptIDs(): readonly string[] {
  return UPGRADE_KEEP.map((_, i) => `saved-${staleNotices.length + i}`);
}
