// The sessions of role R in one matrix of the INFRA-204 held orders (scripts/e2e/docs/answer-orders.md):
// a stopped holder, for which the engine writer answers, and a live holder that a retry reaches and
// that runs the successor writer under its own credential.
import type { AnswerOrigin, Kind } from "./matrix";

/** A step of the system that a case needs did not happen, or an input is missing: the case is UNKNOWN. */
export class Unknown extends Error {}

export type Session = { session: string };
export type SuccessorRun = { exit: number | null; token_session: string | null; token_principal: string | null; log: string };

export interface Holders {
  /** R, the role whose deliveries move. */
  role: string;
  /** Makes sure a stopped session holds R, and names it. */
  stopped(): Promise<Session>;
  /** Makes a new live session the holder of R, and names it. */
  live(): Promise<Session>;
  /** The listener's holder of R now. */
  roleHolder(): Promise<{ role: string; session: string | null; state?: string | null }>;
  /** Runs PR #22620's TestMessageTurnRepliesAtTheOrigin as the live session, with the frame it got. */
  runSuccessor(successor: Session, frame: { origin: AnswerOrigin; attempt: number }, kind: Kind): Promise<SuccessorRun>;
}

/** Holders for a run that lacks an input: every case is UNKNOWN and names what is missing. */
export function missingHolders(role: string, missing: string): Holders {
  const refuse = async (): Promise<never> => {
    throw new Unknown(missing);
  };
  return { role, stopped: refuse, live: refuse, roleHolder: refuse, runSuccessor: refuse };
}
