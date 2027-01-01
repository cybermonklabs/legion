import type { ProxyConfig } from "../../lib/config.ts";
import {
  PersistentJudgeReadFailure,
  UnreadableJudgeFact,
  withJudgeRead,
} from "../../lib/judge-read-failures.ts";
import type { WorkItem } from "../registry.ts";
import type { ReadObservation } from "./packet-read-notices.ts";

export interface PacketReadOutcome {
  key: string;
  status?: number;
  answeredWithoutFact?: boolean;
}

export interface PacketReadResult {
  terminal?: string;
  retry?: Error;
}

export async function settlePacketReads(
  config: ProxyConfig,
  work: WorkItem,
  observations: Iterable<ReadObservation>
): Promise<PacketReadResult> {
  const reads = new Map<string, ReadObservation>();
  for (const observation of observations) {
    const key = observation.outcome?.key;
    if (key !== undefined && !reads.get(key)?.error) reads.set(key, observation);
  }
  const result: PacketReadResult = {};
  for (const [key, observation] of reads) {
    const { at, error, outcome, path } = observation;
    const status = outcome?.status;
    const answered = outcome?.answeredWithoutFact || status === 404 || status === 410;
    const failure = error && (answered ? new UnreadableJudgeFact(error) : new Error(error));
    try {
      await withJudgeRead(
        config,
        work,
        key,
        async () => {
          if (failure) throw failure;
        },
        at === undefined ? undefined : () => new Date(at)
      );
    } catch (reason) {
      if (reason instanceof UnreadableJudgeFact) {
        result.terminal = reason.message;
      } else if (reason instanceof PersistentJudgeReadFailure) {
        const route = path && !key.endsWith(` ${path}`) ? ` The read reached ${path}.` : "";
        const response = status === undefined ? "" : ` The read answered HTTP ${status}.`;
        result.terminal ??= reason.message + route + response;
      } else if (failure && reason === failure) {
        result.retry ??= failure;
      } else {
        throw reason;
      }
    }
  }
  return result;
}
