import { expect, test } from "bun:test";
import {
  claimEnvoyRole,
  type LegionRoleClaimInstance,
  legionRoleClaimBridge,
  subscribeLegionNotice,
} from "@legion/pi-shared/role-claim-bridge";
import { claimRefusedForStop } from "@legion/pi-shared/role-claim-stopping";
import { settled, until } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  type PiFixture,
  rowProbe,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow, natsState, responseWithRegistration } from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";
import { followChangesIn } from "../test/stored-records";

useExtensionHarness();

function host(sessionID: string): SessionContext {
  const base = sessionContext(sessionID);
  return { ...base, sessionManager: { ...base.sessionManager, getBranch: () => [] } };
}

function libraryOf(session: string) {
  const library = natsState.libraries.findLast(({ options }) => options.session === session);
  if (library === undefined) throw new Error(`session ${session} opened no mail`);
  return library;
}

interface Running {
  readonly fixture: PiFixture;
  readonly context: SessionContext;
}

async function whileStopping(
  { fixture, context }: Running,
  session: string,
  body: () => Promise<void>
): Promise<void> {
  const library = libraryOf(session);
  const held = Promise.withResolvers<void>();
  library.closesAfter = held.promise;
  const stopping = Promise.resolve(fixture.handlers.get("session_shutdown")?.({}, context));
  try {
    await until(
      "the stop to close the session's mail",
      rowProbe(() => library.isClosed)
    );
    await body();
  } finally {
    held.resolve();
    await settled("the session's stop to end", stopping);
  }
}

async function followingSession(query: string, session: string, topic: string) {
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
  const fixture = createPi();
  const context = host(session);
  await envoyExtension(fixture.pi);
  await fixture.handlers.get("session_start")?.({}, context);
  const tool = (name: string) => {
    const found = fixture.tools.find((candidate) => candidate.name === name);
    if (found === undefined) throw new Error(`${name} was not registered`);
    return found;
  };
  expect((await tool("envoy_subscribe").execute("", { topics: [topic] })).isError).toBeFalsy();
  return {
    fixture,
    context,
    unsubscribe: () => tool("envoy_unsubscribe").execute("", { topics: [topic] }),
    changes: () => libraryOf(session).changes,
    savedChanges: () => followChangesIn(fixture.entries).length,
  };
}

const FOLLOWED = "notifications.dispatch.issue.DSP-9.>";

test(
  "envoy_unsubscribe after the stop began takes nothing off the list, saves no change, and is refused naming the stop",
  inRow(async () => {
    const session = "ses_unsubscribe_while_stopping";
    const run = await followingSession("unsubscribe-while-stopping", session, FOLLOWED);
    await whileStopping(run, session, async () => {
      const changes = [...run.changes()];
      const saved = run.savedChanges();

      const refused = await run.unsubscribe();
      await settle();

      expect(refused).toMatchObject({
        isError: true,
        content: [{ type: "text", text: "this session is stopping, so it unsubscribes nothing" }],
      });
      expect(run.changes()).toEqual(changes);
      expect(run.savedChanges()).toBe(saved);
    });
  })
);

test(
  "control: envoy_unsubscribe with no stop begun takes the topic off the list and saves the change",
  inRow(async () => {
    const run = await followingSession("unsubscribe-no-stop", "ses_unsubscribe_no_stop", FOLLOWED);
    const saved = run.savedChanges();

    const removed = await run.unsubscribe();
    await settle();

    expect(removed.isError).toBeFalsy();
    expect(run.changes()).toContainEqual(
      expect.objectContaining({ kind: "unfollow", topic: FOLLOWED })
    );
    expect(run.savedChanges()).toBeGreaterThan(saved);
  })
);

test(
  "a session event after the stop began runs no subagent check",
  inRow(async () => {
    const session = "ses_event_after_stop";
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, {});
    const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?event-after-stop");
    const fixture = createPi();
    let publishes = 0;
    const base = host(session);
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        ensureOnDisk: async () => {
          publishes += 1;
          throw new Error("another writer holds the transcript's publish lock");
        },
      },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    await fixture.handlers.get("session_shutdown")?.({}, context);
    const before = publishes;

    await fixture.handlers.get("session_switch")?.({ reason: "new" }, context);
    await fixture.handlers.get("session_branch")?.({}, context);
    await fixture.handlers.get("session_tree")?.({}, context);
    await settle();

    expect(publishes).toBe(before);
  })
);

test(
  "control: a session event with no stop begun runs the subagent check again",
  inRow(async () => {
    const session = "ses_event_no_stop";
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, {});
    const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?event-no-stop");
    const fixture = createPi();
    let publishes = 0;
    const base = host(session);
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        ensureOnDisk: async () => {
          publishes += 1;
          throw new Error("another writer holds the transcript's publish lock");
        },
      },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const before = publishes;
    try {
      await fixture.handlers.get("session_switch")?.({ reason: "new" }, context);
      await fixture.handlers.get("session_branch")?.({}, context);
      await fixture.handlers.get("session_tree")?.({}, context);
      await settle();

      expect(publishes).toBeGreaterThan(before);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  })
);

async function failure(call: Promise<void>): Promise<unknown> {
  return call.then(
    () => undefined,
    (error: unknown) => error
  );
}

const CONTROLLER_ROLE = "legion-acme-controller";
const CONTROLLER_NOTICE = "notifications.legion.acme.controller";

async function controllerSession(query: string, session: string) {
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
  const fixture = createPi();
  const context = host(session);
  await envoyExtension(fixture.pi);
  await fixture.handlers.get("session_start")?.({}, context);
  await claimEnvoyRole(session, CONTROLLER_ROLE, context);
  return {
    fixture,
    context,
    changes: () => libraryOf(session).changes,
    subscribe: () => subscribeLegionNotice(session, CONTROLLER_NOTICE, context, CONTROLLER_ROLE),
  };
}

test(
  "a role-bound notice subscription after the stop began is refused naming the stop and follows nothing",
  inRow(async () => {
    const session = "ses_subscribe_while_stopping";
    const run = await controllerSession("subscribe-while-stopping", session);
    await whileStopping(run, session, async () => {
      const refused = await failure(run.subscribe());
      await settle();

      expect(claimRefusedForStop(refused)).toBe(true);
      expect(run.changes()).toEqual([]);
    });
  })
);

test(
  "control: a role-bound notice subscription with no stop begun follows its topic",
  inRow(async () => {
    const run = await controllerSession("subscribe-no-stop", "ses_subscribe_no_stop");
    await run.subscribe();
    await settle();
    expect(run.changes()).toContainEqual(
      expect.objectContaining({ kind: "follow", topic: CONTROLLER_NOTICE })
    );
  })
);

test(
  "a claim for a session whose stop ended is refused naming the stop, and no other instance is asked",
  inRow(async () => {
    const session = "ses_claim_after_stop";
    const role = "legion-acme-repo-1-implementer";
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, {});
    const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?claim-after-stop");
    const asked: string[] = [];
    const other: LegionRoleClaimInstance = {
      claim: async (target, claimed) => {
        asked.push(`claim ${target} ${claimed}`);
      },
      subscribe: async (target, topic) => {
        asked.push(`subscribe ${target} ${topic}`);
      },
      sessionID: () => "ses_other_live",
    };
    const { instances } = legionRoleClaimBridge();
    instances.push(other);
    const fixture = createPi();
    const context = host(session);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    await fixture.handlers.get("session_shutdown")?.({}, context);

    const claimed = await failure(claimEnvoyRole(session, role, context));
    const subscribed = await failure(
      subscribeLegionNotice(session, `notifications.role.${role}`, context, role)
    );

    expect(asked).toEqual([]);
    expect(claimRefusedForStop(claimed)).toBe(true);
    expect(claimRefusedForStop(subscribed)).toBe(true);

    await claimEnvoyRole("ses_unserved", role);
    expect(asked).toEqual([`claim ses_unserved ${role}`]);

    instances.splice(instances.indexOf(other), 1);
    const elsewhere = await failure(claimEnvoyRole("ses_unserved", role));
    expect(elsewhere).toBeInstanceOf(Error);
    expect(claimRefusedForStop(elsewhere)).toBe(false);
  })
);
