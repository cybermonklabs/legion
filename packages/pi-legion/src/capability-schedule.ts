import { LEGION_ROLES } from "@legion/contracts";
import type { LegionCapabilityReportBody } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import { budgetLabel } from "./capability-report";

export const CAPABILITY_TICK_MS = 5_000;
export const CAPABILITY_FIRST_DUE_TICK = 6;
export const CAPABILITY_RETRY_TICKS = 5;
export const CAPABILITY_ATTEMPTS = 3;
export const CAPABILITY_SEND_TIMEOUT_MS = 10_000;

export interface CapabilitySchedule {
  readonly tick: () => Promise<void>;
}

export function createCapabilitySchedule(deps: {
  readonly claim: ClaimCapability;
  readonly isIdle: () => boolean | undefined;
  readonly measure: () => Promise<LegionCapabilityReportBody>;
  readonly send: (report: LegionCapabilityReportBody, signal: AbortSignal) => Promise<void>;
  readonly sendTimeoutMs: number;
  readonly log: (message: string, fields: Readonly<Record<string, string>>) => void;
}): CapabilitySchedule {
  let count = 0;
  const rank = LEGION_ROLES.findIndex((role) => role === deps.claim.role);
  let dueTick = CAPABILITY_FIRST_DUE_TICK + (rank === -1 ? LEGION_ROLES.length : rank);
  let attempts = 0;
  let running = false;
  let held: LegionCapabilityReportBody | undefined;
  let settled = false;

  const isIdle = (): boolean => {
    try {
      return deps.isIdle() !== false;
    } catch {
      return true;
    }
  };

  const note = (message: string, error: unknown): void => {
    try {
      deps.log(message, {
        claim: deps.claim.claimToken,
        issue: deps.claim.issue,
        error: messageFor(error),
      });
    } catch {}
  };

  const sendReport = async (report: LegionCapabilityReportBody): Promise<void> => {
    const controller = new AbortController();
    const deadline = Promise.withResolvers<never>();
    const timer = setTimeout(() => {
      const late = new Error(
        `claims/ready did not answer within ${budgetLabel(deps.sendTimeoutMs)}`
      );
      deadline.reject(late);
      controller.abort(late);
    }, deps.sendTimeoutMs);
    try {
      await Promise.race([deps.send(report, controller.signal), deadline.promise]);
      if (report.rows.length > 0 && report.rows.every((row) => row.ok)) {
        settled = true;
        return;
      }
    } catch (error) {
      note("legion: this session's capability report did not reach the daemon", error);
    } finally {
      clearTimeout(timer);
      held = undefined;
    }
    dueTick = count + CAPABILITY_RETRY_TICKS;
  };

  const tick = async (): Promise<void> => {
    count += 1;
    if (settled || running || !isIdle()) return;
    if (held === undefined && (count < dueTick || attempts >= CAPABILITY_ATTEMPTS)) return;
    running = true;
    try {
      if (held !== undefined) {
        await sendReport(held);
        return;
      }
      attempts += 1;
      let report: LegionCapabilityReportBody;
      try {
        report = await deps.measure();
      } catch (error) {
        dueTick = count + CAPABILITY_RETRY_TICKS;
        note("legion: this session's capability measurement failed", error);
        return;
      }
      if (!isIdle()) {
        held = report;
        return;
      }
      await sendReport(report);
    } finally {
      running = false;
    }
  };

  return { tick };
}
