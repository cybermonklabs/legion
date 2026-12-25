import type { LegionOwed } from "@legion/contracts/legion-api";
import { type OwedInput, withBound } from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";

export type ReadOwed = (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;

export const OWED_READ_BOUND_MS = 3_000;

export function readOwedWithin(
  readOwed: ReadOwed,
  claim: ClaimCapability,
  ms: number,
  signal?: AbortSignal
): Promise<LegionOwed> {
  return withBound(
    (deadline) =>
      readOwed(
        { claimToken: claim.claimToken, sessionId: claim.sessionID, secret: claim.secret },
        signal === undefined ? deadline : AbortSignal.any([signal, deadline])
      ),
    ms
  );
}
