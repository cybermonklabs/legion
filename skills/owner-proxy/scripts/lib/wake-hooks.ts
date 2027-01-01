import type { SourceEvent, WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import type { Ledger } from "./ledger.ts";
import type { WakeScope, WakeState } from "./wake-state.ts";

interface ActiveWake {
  config: ProxyConfig;
  ledger: Ledger;
  now: Date;
  session: string;
}

interface WakeHooks {
  onPeriodicWake?(input: ActiveWake): Promise<void>;
  onStoppedPeriodicWake?(input: ActiveWake): Promise<void>;
  beforeModes?(input: ActiveWake): Promise<void>;
  beforeWork?(input: ActiveWake, state?: WakeState): Promise<void> | Promise<readonly string[]>;
  scheduledWork?(input: {
    config: ProxyConfig;
    records: readonly ProxyEntry[];
    now: Date;
  }): readonly WorkItem[];
  learningWork?(config: ProxyConfig, ledger: Ledger, now: Date): Promise<readonly WorkItem[]>;
}

type DecisionObserver = (
  state: WakeState,
  event: SourceEvent,
  scope: WakeScope,
  config: ProxyConfig
) => Promise<boolean | undefined> | Promise<void>;
type OverdueWork = (state: WakeState, config: ProxyConfig) => Promise<ReadonlySet<string>>;

export const wakeHooks: WakeHooks[] = [];
const decisionObservers: { handler: DecisionObserver; handlesOwnerAnswer: boolean }[] = [];
let overdueWork: OverdueWork | undefined;

export function registerWakeHooks(hooks: WakeHooks): void {
  wakeHooks.push(hooks);
}

export function registerDispatchDecisionObserver(
  handler: DecisionObserver,
  options?: { handlesOwnerAnswer?: boolean }
): void {
  decisionObservers.push({ handler, handlesOwnerAnswer: options?.handlesOwnerAnswer === true });
}

export function registerOverdueWork(handler: OverdueWork): void {
  if (overdueWork) throw new Error("An overdue work handler is already registered");
  overdueWork = handler;
}

export function registeredOverdueWork(
  config: ProxyConfig
): ((state: WakeState) => Promise<ReadonlySet<string>>) | undefined {
  const handler = overdueWork;
  if (handler) return (state) => handler(state, config);
}

export async function observeDispatchDecision(
  state: WakeState,
  event: SourceEvent,
  scope: WakeScope
): Promise<boolean> {
  const config = state.runtime.config;
  if (!config) return false;
  let handled = false;
  for (const { handler, handlesOwnerAnswer } of decisionObservers) {
    const result = await handler(state, event, scope, config);
    if (handlesOwnerAnswer || result === true) handled = true;
  }
  return handled;
}
