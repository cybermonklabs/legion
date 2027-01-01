import { describe, expect, test } from "bun:test";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import {
  mockScheduledFileSystem,
  mockScheduledTimers,
  type Scheduler,
} from "@legion/envoy-client/test/harness-scheduler";
import {
  type Arrival,
  createListenerModel,
  type ListenerModel,
} from "@legion/envoy-client/test/listener-model";
import type { EnvoyModule } from "../test/envoy-module";
import { useExtensionHarness } from "../test/extension-harness";
import {
  act,
  acted,
  dispatchRemoval,
  opened,
  type PiHost,
  type SimProcesses,
  savedIn,
  takeDueTimers,
  takeFrame,
  useSimProcesses,
} from "../test/process-scope";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?tester-five");

useExtensionHarness();

const SUBSCRIBE = "http://listener/v1/interests/subscribe";
const UNSUBSCRIBE = "http://listener/v1/interests/unsubscribe";
const T = "notifications.dispatch.issue.INFRA.INFRA-81";
const TEAM = "notifications.team.tester-five";
const OTHER = "notifications.team.tester-five-other";

const names =
  (op: Arrival["op"], topic: string) =>
  (arrival: Arrival): boolean =>
    arrival.op === op && arrival.topics.includes(topic);
const givesBack = ({ op, topics }: Arrival): boolean =>
  op === "unsubscribe" && topics.some((topic) => topic.startsWith("notifications.role."));
const onRow = (listener: ListenerModel, sessionID: string, topic: string): boolean =>
  listener.row(sessionID)?.topics.includes(topic) ?? false;

async function onItsClock<T>(
  scheduler: Scheduler,
  { process }: PiHost,
  what: string,
  pending: Promise<T>
): Promise<T> {
  return await scheduler.drive(
    `${process.name}'s ${what}`,
    pending,
    (choice) =>
      choice.kind === "advance" || (choice.kind === "timer" && choice.process === process.name)
  );
}

async function beat({ scheduler }: SimProcesses, process: string): Promise<void> {
  await scheduler.advance(DEFAULT_HEARTBEAT_MS);
  await takeDueTimers(scheduler, process);
}

function recordedListener() {
  const model = createListenerModel();
  const handBacks: string[] = [];
  const listener: ListenerModel = {
    ...model,
    fetchFor: (process) => {
      const inner = model.fetchFor(process);
      return Object.assign(
        (...[input, init]: Parameters<typeof fetch>) => {
          const body = typeof init?.body === "string" ? init.body : "";
          if (String(input).endsWith("/unsubscribe") && body.includes("notifications.role."))
            handBacks.push(body);
          return inner(input, init);
        },
        { preconnect: fetch.preconnect }
      );
    },
  };
  return { listener, handBacks };
}

const post = (listener: ListenerModel, url: string, body: string) =>
  listener.fetchFor("late")(url, { method: "POST", body });

const claimOn = (scheduler: Scheduler, host: PiHost) => {
  let claims = 0;
  return async (role: string) => {
    claims += 1;
    const { pending } = await act(scheduler, host, `claim-${claims}-${role}`, () =>
      host.tool("envoy_role_set", { role })
    );
    return await onItsClock(
      scheduler,
      host,
      `claim of ${role}`,
      pending.then(
        ({ isError }) => isError !== true,
        () => false
      )
    );
  };
};


test.each([
  ["answered", false],
  ["without an answer", true],
] as const)("a role is free once a fork that took it along has stopped, its claim %s", async (_, isLost) => {
  const [a, b] = [`ses_carry_a_${isLost}`, `ses_carry_b_${isLost}`];
  const { listener } = recordedListener();
  const processes = useSimProcesses(listener, entry, { seed: 602 });
  const { scheduler } = processes;
  const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
    sessionID: a,
    entries: [],
  });
  const claim = claimOn(scheduler, host);
  expect(await claim("alpha")).toBe(true);
  let losing = isLost;
  let lost = 0;
  listener.holdEvery(
    ({ op }) => op === "claim",
    "after-apply",
    (hold) => {
      if (!losing) return hold.release();
      lost += 1;
      hold.drop();
    }
  );
  const { pending } = await act(scheduler, host, "go-on", () => host.visit(b, "fork"));
  await onItsClock(scheduler, host, "go-on", pending);
  await scheduler.advance(30_000);
  await takeDueTimers(scheduler, "p1");
  losing = false;
  const held: unknown[] = [listener.roleClaim("alpha")?.holder];
  for (let each = 0; each < 3; each += 1) await beat(processes, "p1");
  held.push(listener.roleClaim("alpha")?.holder);
  await onItsClock(scheduler, host, "shutdown", host.shutdown());
  await scheduler.settle();
  expect({ isLost: lost > 0, held, left: listener.roleClaim("alpha")?.holder }).toEqual({
    isLost,
    held: [b, b],
    left: undefined,
  });
});
