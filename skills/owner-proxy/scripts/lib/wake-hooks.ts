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
  beforeModes?(input: ActiveWake): Promise<void>;
  beforeWork?(input: ActiveWake, state: WakeState): Promise<void>;
  scheduledWork?(input: {
    config: ProxyConfig;
    records: readonly ProxyEntry[];
    now: Date;
  }): readonly WorkItem[] | Promise<readonly WorkItem[]>;
  learningWork?(
    config: ProxyConfig,
    ledger: Ledger,
    now: Date,
    reviewOnly?: boolean
  ): Promise<readonly WorkItem[]>;
}

type DecisionObserver = (
  state: WakeState,
  event: SourceEvent,
  scope: WakeScope,
  config: ProxyConfig
) => Promise<boolean | undefined>;
type OverdueWork = (state: WakeState, config: ProxyConfig) => Promise<ReadonlySet<string>>;

export const wakeHooks: WakeHooks[] = [];
const decisionObservers: { handler: DecisionObserver; handlesOwnerAnswer: boolean }[] = [];
let overdueWork: OverdueWork | undefined;

export function registerWakeHooks(hooks: WakeHooks): void {
  wakeHooks.push(hooks);
}

export async function scheduledWakeWork({ config, ledger, now }: ActiveWake, reviewOnly: boolean) {
  const scheduleDailyWork = !reviewOnly || config.learning === "propose";
  const records =
    scheduleDailyWork && wakeHooks.some(({ scheduledWork }) => scheduledWork)
      ? await ledger.readDays()
      : [];
  const work: WorkItem[] = [];
  if (scheduleDailyWork) {
    for (const hook of wakeHooks)
      work.push(...((await hook.scheduledWork?.({ config, records, now })) ?? []));
  }
  for (const hook of wakeHooks)
    work.push(...((await hook.learningWork?.(config, ledger, now, reviewOnly)) ?? []));
  return work;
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
    handled ||= result === true || handlesOwnerAnswer;
  }
  return handled;
}
