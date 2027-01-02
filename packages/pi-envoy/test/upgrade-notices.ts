import type { InboundOutageKind } from "@legion/envoy-client/inbound-outage";
import {
  inboundRestoredNoticeText,
  inboundUnavailableNoticeText,
} from "@legion/envoy-client/inbound-outage";
import { REPLAY_NOTICE_ENTRY } from "../src/missed-messages";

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
    inboundRestoredNoticeText(kind),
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
