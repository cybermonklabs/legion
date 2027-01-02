import { randomUUID } from "node:crypto";
import { mkdir } from "node:fs/promises";
import * as path from "node:path";
import {
  type DispatchCliDirectories,
  type DispatchCliLive,
  dispatchCliLive,
} from "@legion/envoy-client/test/dispatch-cli-live";
import type { DispatchStack } from "@legion/envoy-client/test/dispatch-stack";
import { z } from "zod";
import {
  DISPATCH_PROJECT,
  type DispatchListener,
  PEER_SESSION,
} from "./controller-start-omp-dispatch-support";
import {
  type ControllerFixture,
  type DaemonController,
  newHold,
  START_MESSAGE,
  type StandinHooks,
  startDaemonController,
} from "./controller-start-omp-support";

const CONTROLLER_ROLE = "legion-legion-controller";
const ARCHITECT_SESSION = "ses-legion-architect";
const OTHER_PROJECT = "OTHER";
const STEPS_DIRECTORY = path.join(import.meta.dir, "controller-feeds-legacy");

interface DispatchFixtureHooks {
  dispatchListener(nats: string): Promise<DispatchListener>;
  startCaseDispatch(directories: DispatchCliDirectories, base: string): Promise<DispatchStack>;
}

interface LegacyLaunch {
  readonly extensions?: readonly string[];
  readonly environment?: Readonly<Record<string, string>>;
  readonly args?: readonly string[];
}

interface RecordedWrite {
  readonly step: string;
  readonly what: string;
  readonly id: string;
}

interface RecordedSend {
  readonly step: string;
  readonly target: string;
  readonly body: Readonly<Record<string, unknown>>;
}

interface RecordedLaunch extends LegacyLaunch {
  readonly step: string;
}

interface LegacyScenario {
  readonly session: DaemonController;
  readonly controller: string;
  readonly role: string;
  readonly architect: string;
  readonly projects: { readonly controller: string; readonly other: string };
  readonly live: DispatchCliLive;
  readonly stack: DispatchStack;
  readonly listener: DispatchListener;
  readonly writes: readonly RecordedWrite[];
  readonly sends: readonly RecordedSend[];
  readonly launches: readonly RecordedLaunch[];
  record(what: string, id: string): void;
  asArchitect<T>(method: string, route: string, body?: unknown): Promise<T>;
  settles(what: string): Promise<void>;
}

interface LegacyStep {
  readonly name: string;
  readonly order: number;
  launch?(directory: string): Promise<LegacyLaunch>;
  run(scenario: LegacyScenario): Promise<void>;
}

const LegacyStepSchema = z.custom<LegacyStep>(
  (value) =>
    typeof value === "object" &&
    value !== null &&
    "name" in value &&
    typeof value.name === "string" &&
    !value.name.includes(",") &&
    "order" in value &&
    typeof value.order === "number" &&
    "run" in value &&
    typeof value.run === "function"
);

const StepModuleSchema = z.looseObject({ step: LegacyStepSchema });

async function legacySteps(): Promise<LegacyStep[]> {
  const files = [...new Bun.Glob("*.ts").scanSync(STEPS_DIRECTORY)].sort();
  const steps: LegacyStep[] = [];
  for (const file of files) {
    const loaded: unknown = await import(path.join(STEPS_DIRECTORY, file));
    const parsed = StepModuleSchema.safeParse(loaded);
    if (!parsed.success) {
      throw new Error(`${file} exports no legacy scenario step: ${parsed.error.message}`);
    }
    steps.push(parsed.data.step);
  }
  const names = steps.map((each) => each.name);
  if (new Set(names).size !== names.length) throw new Error(`two steps share a name: ${names}`);
  return steps.sort((a, b) => a.order - b.order || a.name.localeCompare(b.name));
}

const text = (value: unknown): string => (typeof value === "string" ? value : "");

const RegistryAnswerSchema = z.looseObject({
  session_id: z.string(),
  capabilities: z.array(z.string()),
});

function architectRecord(): Record<string, unknown> {
  const now = Date.now();
  return {
    session_id: ARCHITECT_SESSION,
    state: "live",
    machine_id: "controller-start-machine",
    host: "controller-start-machine",
    dir: "/work/architect",
    port: 0,
    title: "The architect of the legacy scenario",
    capabilities: ["aside", "btw", "steer"],
    self_subscribed: false,
    topics: [],
    roles: [],
    updated_at: now,
    last_seen: now,
    delivery: "consumer",
  };
}

function scenarioRoute(
  listener: () => DispatchListener,
  controller: () => string | undefined,
  step: () => string,
  sends: RecordedSend[]
): NonNullable<StandinHooks["listener"]> {
  const registered = async (
    url: URL,
    sid: string
  ): Promise<Record<string, unknown> | undefined> => {
    if (sid === ARCHITECT_SESSION) return architectRecord();
    const answer = await listener().route(new URL(`/v1/registry/${sid}`, url), {});
    if (answer === undefined || !answer.ok) return undefined;
    return RegistryAnswerSchema.parse(await answer.json());
  };
  return async (url, body) => {
    if (url.pathname === "/v1/messages/send") {
      const target = text(body.target_session);
      sends.push({ step: step(), target, body });
      if (target === ARCHITECT_SESSION) {
        return Response.json({
          event_id: randomUUID(),
          topic: `notifications.agent.${target}`,
          recipient: target,
          recipient_state: "live",
          state: "connected",
        });
      }
    }
    const holder = controller();
    if (holder !== undefined && url.pathname === `/v1/roles/${CONTROLLER_ROLE}`) {
      const record = await registered(url, holder);
      if (record === undefined) return undefined;
      return Response.json({
        role: CONTROLLER_ROLE,
        holder,
        holder_state: "live",
        holder_epoch: 1,
        claim_revision: 1,
        capabilities: record.capabilities,
        dir: text(record.dir),
        host: text(record.host),
        machine_id: text(record.machine_id),
        title: text(record.title),
        last_seen: Date.now(),
      });
    }
    if (url.pathname === `/v1/registry/${ARCHITECT_SESSION}`)
      return Response.json(architectRecord());
    if (url.pathname === "/v1/sessions") {
      const ids = (url.searchParams.get("ids") ?? "").split(",").filter((id) => id !== "");
      const rows: Record<string, unknown>[] = [];
      for (const id of ids) {
        const record = await registered(url, id);
        if (record !== undefined) rows.push(record);
      }
      return Response.json(rows);
    }
    return listener().route(url, body);
  };
}

interface LegacyScenarioOptions {
  readonly fixture: ControllerFixture;
  readonly dispatch: DispatchFixtureHooks;
  readonly nats: string;
  readonly directories: DispatchCliDirectories;
  readonly person: string;
  readonly steps: readonly LegacyStep[];
  readonly root: string;
}

async function startLegacyScenario(options: LegacyScenarioOptions): Promise<{
  readonly scenario: LegacyScenario;
  run(step: LegacyStep): Promise<void>;
}> {
  const { fixture, dispatch, directories, person, steps } = options;
  let stack: DispatchStack | undefined;
  const running = (): DispatchStack => {
    if (stack === undefined) throw new Error("the Dispatch stack did not start");
    return stack;
  };
  const live = dispatchCliLive({
    stack: () => stack,
    session: PEER_SESSION,
    person,
    spec: "",
    directories,
  });
  const writes: RecordedWrite[] = [];
  const sends: RecordedSend[] = [];
  const launches: RecordedLaunch[] = [];
  let current = "start";
  let sid: string | undefined;
  const listener = await dispatch.dispatchListener(options.nats);
  const extensions: string[] = [];
  const environment: Record<string, string> = {};
  const args: string[] = [];
  for (const each of steps) {
    if (each.launch === undefined) continue;
    const directory = path.join(options.root, each.name.replaceAll(/[^A-Za-z0-9]+/g, "-"));
    await mkdir(directory, { recursive: true });
    const launch = await each.launch(directory);
    launches.push({ step: each.name, ...launch });
    extensions.push(...(launch.extensions ?? []));
    args.push(...(launch.args ?? []));
    for (const [name, value] of Object.entries(launch.environment ?? {})) {
      if (name in environment) throw new Error(`two steps set ${name} for the controller's launch`);
      environment[name] = value;
    }
  }
  const ready = newHold();
  const session = await startDaemonController(
    fixture,
    {
      ready,
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
      listener: scenarioRoute(
        () => listener,
        () => sid,
        () => current,
        sends
      ),
      fault: listener.fault,
    },
    {
      extensions,
      args,
      environment: async (base) => {
        stack = await dispatch.startCaseDispatch(directories, base);
        fixture.cleanup.push(() => running().stop());
        await live.asPerson("POST", "/api/v2/projects", {
          key: DISPATCH_PROJECT,
          name: "Legion controller messaging",
        });
        await live.asPerson("POST", "/api/v2/projects", {
          key: OTHER_PROJECT,
          name: "A project the controller does not run",
        });
        return {
          LEGION_ROLE_PROFILE: "rebuilt",
          DISPATCH_URL: running().url,
          DISPATCH_TOKEN: running().token,
          ...environment,
        };
      },
    }
  );
  await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
  const controller = await session.until("the controller role's claim", () => sid);
  ready.release();
  await session.state();
  session.deliver(START_MESSAGE);
  const start = await session.nextTurn("the start turn's model request");
  start.reply("Start procedure done.");
  const settles = async (what: string): Promise<void> => {
    await session.until(what, async () => ((await session.state()).isSettled ? true : undefined));
  };
  await settles("the start turn to settle");

  let architectToken: Promise<string> | undefined;
  const asArchitect = async <T>(method: string, route: string, body?: unknown): Promise<T> => {
    architectToken ??= live
      .asPerson<{ readonly token: string }>("POST", "/api/v2/me/agent-tokens", {
        name: "the scenario's architect",
      })
      .then((minted) => minted.token);
    const url = new URL(route, running().url);
    url.searchParams.set("session", ARCHITECT_SESSION);
    const response = await fetch(url, {
      method,
      headers: {
        Authorization: `Bearer ${await architectToken}`,
        "Content-Type": "application/json",
      },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
    const answered = await response.text();
    if (!response.ok) throw new Error(`${method} ${route}: ${response.status} ${answered}`);
    return (answered === "" ? undefined : JSON.parse(answered)) as T;
  };

  const scenario: LegacyScenario = {
    session,
    controller,
    role: CONTROLLER_ROLE,
    architect: ARCHITECT_SESSION,
    projects: { controller: DISPATCH_PROJECT, other: OTHER_PROJECT },
    live,
    stack: running(),
    listener,
    writes,
    sends,
    launches,
    record: (what, id) => {
      writes.push({ step: current, what, id });
    },
    asArchitect,
    settles,
  };
  return {
    scenario,
    async run(step) {
      current = step.name;
      await settles(`the controller to be idle before the step ${step.name}`);
      await step.run(scenario);
    },
  };
}

export type { LegacyLaunch, LegacyScenario, LegacyStep, RecordedSend, RecordedWrite };
export { ARCHITECT_SESSION, CONTROLLER_ROLE, legacySteps, OTHER_PROJECT, startLegacyScenario };
