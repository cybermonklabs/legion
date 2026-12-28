import type { AgentWorkOwned, AgentWorkServed } from "@legion/pi-shared/agent-work";
import type { OmpLiveRun } from "./omp-jobs";
import type { OmpLiveProgress } from "./omp-live-binding";
import type { OmpLiveCut } from "./omp-live-ended";
import type { OmpLiveEarlier } from "./omp-live-records";
import type { CallResult } from "./omp-turn-rules";

export interface OmpLiveSource {
  readonly runs: (id: string) => readonly OmpLiveRun[] | undefined;
  readonly entries: (id: string) => readonly unknown[] | undefined;
  readonly entry: (id: string, entryId: string) => unknown;
  readonly openedAt: (id: string) => number | undefined;
  readonly reported: (id: string) => boolean;
  readonly results: (id: string) => Iterable<CallResult>;
  readonly confirmed: (id: string, toolCallId: string) => void;
  readonly owned: AgentWorkOwned;
  readonly progress: (agent?: string) => Iterable<OmpLiveProgress>;
  readonly forgotten: (id: string) => void;
  readonly served: () => AgentWorkServed;
  readonly cutOf: (id: string, startTime: number | undefined) => OmpLiveCut | undefined;
  readonly earlierEnd: (id: string) => OmpLiveEarlier | undefined;
}
