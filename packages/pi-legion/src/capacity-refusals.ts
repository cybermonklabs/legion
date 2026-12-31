import type { LegionActivityRequestBody } from "@legion/contracts/legion-api";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import type { AgentEndEvent, AgentEndMessage } from "@legion/pi-shared/pi-types";
import { lastAssistantMessage } from "@legion/pi-shared/provider-refusal";
import { reportActivityWithin, sessionActivityRequest } from "@legion/pi-shared/session-activity";

const MAX_REFUSALS = 8;
const REFUSAL_WINDOW_MS = 60_000;

interface Refusal {
  readonly ordinal: number;
  readonly status: 429 | 529;
  readonly observedAt: number;
}

interface Launch {
  readonly token: string;
  readonly generation: number;
  readonly seen: WeakSet<AgentEndMessage>;
  readonly recent: Refusal[];
  count: number;
  reporting: boolean;
}

export function createCapacityRefusalReporter(deps: {
  readonly send: (request: LegionActivityRequestBody, signal: AbortSignal) => Promise<void>;
  readonly failed: (claim: ClaimCapability, error: unknown) => void;
}) {
  let launch: Launch | undefined;

  const report = async (claim: ClaimCapability): Promise<void> => {
    const held = launch;
    if (
      held === undefined ||
      held.token !== claim.claimToken ||
      held.generation !== claim.generation ||
      held.reporting
    ) {
      return;
    }
    held.reporting = true;
    try {
      let count: number;
      do {
        count = held.count;
        const now = performance.now();
        const capacityRefusals = held.recent.flatMap(({ observedAt, ordinal, status }) => {
          const age = now - observedAt;
          return age <= REFUSAL_WINDOW_MS ? [{ ordinal, status, ageMs: Math.floor(age) }] : [];
        });
        if (capacityRefusals.length === 0) return;
        const request = sessionActivityRequest({ claim, capacityRefusalCount: count, capacityRefusals });
        try {
          await reportActivityWithin(deps.send, request);
        } catch (error) {
          deps.failed(claim, error);
        }
      } while (held === launch && held.count > count);
    } finally {
      held.reporting = false;
    }
  };

  return {
    report,
    observe: async (claim: ClaimCapability, event: AgentEndEvent): Promise<void> => {
      const reply = lastAssistantMessage(event);
      const status = reply?.errorStatus;
      if (reply === undefined || reply.heldByModelCallGuard || (status !== 429 && status !== 529)) {
        return;
      }
      if (launch?.token !== claim.claimToken || launch.generation !== claim.generation) {
        launch = {
          token: claim.claimToken,
          generation: claim.generation,
          seen: new WeakSet(),
          recent: [],
          count: 0,
          reporting: false,
        };
      }
      if (launch.seen.has(reply)) return;
      launch.seen.add(reply);
      launch.recent.unshift({ ordinal: ++launch.count, status, observedAt: performance.now() });
      if (launch.recent.length > MAX_REFUSALS) launch.recent.pop();
      await report(claim);
    },
  };
}
