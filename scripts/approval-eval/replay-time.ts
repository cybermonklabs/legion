export {
  compareDatedTimes as compareReplayTimes,
  datedNanoseconds as replayNanoseconds,
} from "../../skills/owner-proxy/scripts/lib/dated-time.ts";

export type ReplayEvidenceCut = (item: { arrived: string; evidence_at?: string }) => string;

export const legacyReplayEvidenceCut: ReplayEvidenceCut = ({ arrived }) =>
  new Date(Date.parse(arrived) - 1).toISOString();
