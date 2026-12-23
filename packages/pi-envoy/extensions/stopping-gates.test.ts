import { expect, test } from "bun:test";
import {
  claimEnvoyRole,
  type LegionRoleClaimInstance,
  legionRoleClaimBridge,
  subscribeLegionNotice,
} from "@legion/pi-shared/role-claim-bridge";
import { claimRefusedForStop } from "@legion/pi-shared/role-claim-stopping";
import { settled, until } from "@legion/test-fixtures/wait";
import { logger } from "@oh-my-pi/pi-utils";
import { REPLAY_STATE_ENTRY } from "../src/missed-messages";
import { SHUTDOWN_RELEASE_MS } from "../src/session-shutdown";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  onPassClock,
  rowProbe,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import { claimGranted, inRow, response, responseWithRegistration } from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

const HISTORY = { type: "custom", customType: "an-unrelated-plugin", data: {} };

function refusedRegistration(): Response {
  return Response.json({ error: "the listener refused this registration" }, { status: 400 });
}

function host(
  sessionID: string,
  branch: readonly unknown[],
  intervals: (() => void)[],
  notifications: string[]
): SessionContext {
  const base = sessionContext(sessionID);
  return {
    ...base,
    sessionManager: { ...base.sessionManager, getBranch: () => branch },
    setInterval: (callback) => intervals.push(callback),
    ui: { ...base.ui, notify: (message) => notifications.push(message) },
  };
}

async function heldOn(held: (() => void)[]): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  held.push(resolve);
  await promise;
}

// If this test fails because it is brittle, delete it.
test(
  "a session_start registration that fails after the stop began tells the pane nothing and arms no retry",
  inRow(async () => {
    const session = "ses_start_failed_while_stopping";
    const heldReads: (() => void)[] = [];
    let reads = 0;
    globalThis.fetch = async (input, init) => {
      const path = new URL(input.toString()).pathname;
      if (path === "/v1/interests/subscribe") return refusedRegistration();
      if (path === `/v1/interests/${session}`) {
        reads += 1;
        if (reads === 2) await heldOn(heldReads);
        return Response.json({ error: "no interest" }, { status: 404 });
      }
      return responseWithRegistration(input, init, {});
    };
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?start-failed-while-stopping"
    );
    const fixture = createPi();
    const intervals: (() => void)[] = [];
    const notifications: string[] = [];
    const context = host(session, [HISTORY], intervals, notifications);
    await envoyExtension(fixture.pi);

    const starting = fixture.handlers.get("session_start")?.({}, context);
    try {
      await until(
        "the role move's read on the wire",
        rowProbe(() => heldReads.length === 1)
      );
      const notified = notifications.length;
      const armed = intervals.length;

      await fixture.handlers.get("session_shutdown")?.({}, context);
      for (const answer of heldReads.splice(0)) answer();
      await settled("the session's start to end", Promise.resolve(starting));
      await settle();

      expect(notifications.slice(notified)).toEqual([]);
      expect(intervals.length).toBe(armed);
    } finally {
      for (const answer of heldReads.splice(0)) answer();
      await settled("the session's start to end", Promise.resolve(starting));
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "control: a session_start registration that fails with no stop begun tells the pane and arms a retry",
  inRow(async () => {
    const session = "ses_start_failed_no_stop";
    const heldReads: (() => void)[] = [];
    let reads = 0;
    globalThis.fetch = async (input, init) => {
      const path = new URL(input.toString()).pathname;
      if (path === "/v1/interests/subscribe") return refusedRegistration();
      if (path === `/v1/interests/${session}`) {
        reads += 1;
        if (reads === 2) await heldOn(heldReads);
        return Response.json({ error: "no interest" }, { status: 404 });
      }
      return responseWithRegistration(input, init, {});
    };
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?start-failed-no-stop"
    );
    const fixture = createPi();
    const intervals: (() => void)[] = [];
    const notifications: string[] = [];
    const context = host(session, [HISTORY], intervals, notifications);
    await envoyExtension(fixture.pi);

    const starting = fixture.handlers.get("session_start")?.({}, context);
    try {
      await until(
        "the role move's read on the wire",
        rowProbe(() => heldReads.length === 1)
      );
      const notified = notifications.length;
      const armed = intervals.length;

      for (const answer of heldReads.splice(0)) answer();
      await settled("the session's start to end", Promise.resolve(starting));
      await settle();

      expect(
        notifications
          .slice(notified)
          .filter((message) => message.startsWith("envoy: this session is not registered ("))
      ).toHaveLength(1);
      expect(intervals.length).toBe(armed + 1);
    } finally {
      for (const answer of heldReads.splice(0)) answer();
      await settled("the session's start to end", Promise.resolve(starting));
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  })
);

async function stopAnsweringDelete(
  shutdown: () => unknown,
  heldDeletes: (() => void)[]
): Promise<void> {
  const stopping = shutdown();
  await until(
    "the stop's deregistration on the wire",
    rowProbe(() => heldDeletes.length > 0)
  );
  for (const answer of heldDeletes.splice(0)) answer();
  await settled("the session's stop to end", Promise.resolve(stopping));
}

async function followingSession(query: string, session: string, topic: string) {
  const heldDeletes: (() => void)[] = [];
  const fetched: string[] = [];
  globalThis.fetch = async (input, init) => {
    const path = new URL(input.toString()).pathname;
    fetched.push(`${init?.method ?? "GET"} ${path}`);
    if (init?.method === "DELETE" && path === `/v1/sessions/${session}`) {
      await heldOn(heldDeletes);
    }
    return responseWithRegistration(input, init, {});
  };
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
  const fixture = createPi();
  const context = host(session, [], [], []);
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
    fetched,
    heldDeletes,
    unsubscribe: () => tool("envoy_unsubscribe").execute("", { topics: [topic] }),
    ledgerEntries: () =>
      fixture.entries.filter(
        (entry) => "customType" in entry && entry.customType === REPLAY_STATE_ENTRY
      ).length,
  };
}

// If this test fails because it is brittle, delete it.
test(
  "envoy_unsubscribe after the stop began sends nothing, writes no ledger entry, and is refused naming the stop",
  inRow(async () => {
    const session = "ses_unsubscribe_while_stopping";
    const run = await followingSession(
      "unsubscribe-while-stopping",
      session,
      "notifications.dispatch.issue.DSP-9.>"
    );
    try {
      const beforeStop = run.fetched.length;
      const stopping = run.fixture.handlers.get("session_shutdown")?.({}, run.context);
      await until(
        "the stop's deregistration on the wire",
        rowProbe(() => run.heldDeletes.length === 1)
      );
      const ledgerWritten = run.ledgerEntries();

      const refused = await run.unsubscribe();
      await settle();

      expect(refused).toMatchObject({
        isError: true,
        content: [{ type: "text", text: "this session is stopping, so it unsubscribes nothing" }],
      });
      expect(run.fetched.slice(beforeStop)).toEqual([`DELETE /v1/sessions/${session}`]);
      expect(run.ledgerEntries()).toBe(ledgerWritten);
      for (const answer of run.heldDeletes.splice(0)) answer();
      await settled("the session's stop to end", Promise.resolve(stopping));
    } finally {
      for (const answer of run.heldDeletes.splice(0)) answer();
      await run.fixture.handlers.get("session_shutdown")?.({}, run.context);
    }
  })
);

test(
  "control: envoy_unsubscribe with no stop begun sends the removal and writes a ledger entry",
  inRow(async () => {
    const run = await followingSession(
      "unsubscribe-no-stop",
      "ses_unsubscribe_no_stop",
      "notifications.dispatch.issue.DSP-9.>"
    );
    try {
      const before = run.fetched.length;
      const ledgerWritten = run.ledgerEntries();

      const removed = await run.unsubscribe();
      await settle();

      expect(removed.isError).toBeFalsy();
      expect(run.fetched.slice(before)).toContain("POST /v1/interests/unsubscribe");
      expect(run.ledgerEntries()).toBeGreaterThan(ledgerWritten);
    } finally {
      await stopAnsweringDelete(
        () => run.fixture.handlers.get("session_shutdown")?.({}, run.context),
        run.heldDeletes
      );
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "a notice a switch raises after the stop began is dropped by the tell gate",
  inRow(async () => {
    const first = "ses_before_switch";
    const switched = "ses_switched_while_stopping";
    const heldReads: (() => void)[] = [];
    let reads = 0;
    globalThis.fetch = async (input, init) => {
      const path = new URL(input.toString()).pathname;
      const body = init?.body === undefined ? undefined : JSON.parse(init.body.toString());
      if (path === "/v1/interests/subscribe" && body?.session_id === switched) {
        return refusedRegistration();
      }
      if (path === `/v1/interests/${switched}`) {
        reads += 1;
        if (reads === 2) await heldOn(heldReads);
        return Response.json({ error: "no interest" }, { status: 404 });
      }
      return responseWithRegistration(input, init, {});
    };
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?switched-while-stopping"
    );
    const fixture = createPi();
    const notifications: string[] = [];
    const intervals: (() => void)[] = [];
    const before = host(first, [], intervals, notifications);
    const after = host(switched, [HISTORY], intervals, notifications);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, before);

    const switching = fixture.handlers.get("session_switch")?.({ reason: "new" }, after);
    try {
      await until(
        "the switch's role move read on the wire",
        rowProbe(() => heldReads.length === 1)
      );
      const notified = notifications.length;

      await fixture.handlers.get("session_shutdown")?.({}, after);
      for (const answer of heldReads.splice(0)) answer();
      await settled("the switch to end", Promise.resolve(switching));
      await settle();

      expect(notifications.slice(notified)).toEqual([]);
    } finally {
      for (const answer of heldReads.splice(0)) answer();
      await settled("the switch to end", Promise.resolve(switching));
      await fixture.handlers.get("session_shutdown")?.({}, after);
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "control: a switch whose pass fails with no stop begun tells the pane",
  inRow(async () => {
    const first = "ses_before_switch_no_stop";
    const switched = "ses_switched_no_stop";
    const heldReads: (() => void)[] = [];
    let reads = 0;
    globalThis.fetch = async (input, init) => {
      const path = new URL(input.toString()).pathname;
      const body = init?.body === undefined ? undefined : JSON.parse(init.body.toString());
      if (path === "/v1/interests/subscribe" && body?.session_id === switched) {
        return refusedRegistration();
      }
      if (path === `/v1/interests/${switched}`) {
        reads += 1;
        if (reads === 2) await heldOn(heldReads);
        return Response.json({ error: "no interest" }, { status: 404 });
      }
      return responseWithRegistration(input, init, {});
    };
    const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?switched-no-stop");
    const fixture = createPi();
    const notifications: string[] = [];
    const intervals: (() => void)[] = [];
    const before = host(first, [], intervals, notifications);
    const after = host(switched, [HISTORY], intervals, notifications);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, before);

    const switching = fixture.handlers.get("session_switch")?.({ reason: "new" }, after);
    try {
      await until(
        "the switch's role move read on the wire",
        rowProbe(() => heldReads.length === 1)
      );
      const notified = notifications.length;

      for (const answer of heldReads.splice(0)) answer();
      await settled("the switch to end", Promise.resolve(switching));
      await settle();

      expect(
        notifications
          .slice(notified)
          .filter((message) => message.startsWith("envoy: rebind failed ("))
      ).toHaveLength(1);
    } finally {
      for (const answer of heldReads.splice(0)) answer();
      await settled("the switch to end", Promise.resolve(switching));
      await fixture.handlers.get("session_shutdown")?.({}, after);
    }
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
    const base = host(session, [], [], []);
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

// If this test fails because it is brittle, delete it.
test(
  "control: a session event with no stop begun runs the subagent check again",
  inRow(async () => {
    const session = "ses_event_no_stop";
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, {});
    const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?event-no-stop");
    const fixture = createPi();
    let publishes = 0;
    const base = host(session, [], [], []);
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
const CONTROLLER_NOTICE = "notifications.legion.ACME.controller";

async function sessionHoldingRole(
  query: string,
  session: string,
  role: string,
  onRequest: (path: string, init: RequestInit | undefined) => Promise<Response | undefined>
) {
  globalThis.fetch = async (input, init) => {
    const path = new URL(input.toString()).pathname;
    const answer = await onRequest(path, init);
    if (answer !== undefined) return answer;
    if (path === "/v1/roles/set") return claimGranted(session, role);
    return responseWithRegistration(input, init, {});
  };
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
  const fixture = createPi();
  const context = host(session, [], [], []);
  await envoyExtension(fixture.pi);
  await fixture.handlers.get("session_start")?.({}, context);
  await claimEnvoyRole(session, role, context);
  return { fixture, context };
}

async function controllerSession(query: string, session: string) {
  const heldDeletes: (() => void)[] = [];
  const fetched: string[] = [];
  const { fixture, context } = await sessionHoldingRole(
    query,
    session,
    CONTROLLER_ROLE,
    async (path, init) => {
      fetched.push(`${init?.method ?? "GET"} ${path}`);
      if (init?.method === "DELETE" && path === `/v1/sessions/${session}`) {
        await heldOn(heldDeletes);
      }
      return undefined;
    }
  );
  return {
    fixture,
    context,
    fetched,
    heldDeletes,
    subscribe: () => subscribeLegionNotice(session, CONTROLLER_NOTICE, context, CONTROLLER_ROLE),
    registrations: (since: number) =>
      fetched.slice(since).filter((call) => call.endsWith("/v1/interests/subscribe")),
  };
}

// If this test fails because it is brittle, delete it.
test(
  "a role-bound notice subscription after the stop began is refused naming the stop and registers nothing",
  inRow(async () => {
    const run = await controllerSession("subscribe-while-stopping", "ses_subscribe_while_stopping");
    try {
      const beforeStop = run.fetched.length;
      const stopping = run.fixture.handlers.get("session_shutdown")?.({}, run.context);
      await until(
        "the stop's deregistration on the wire",
        rowProbe(() => run.heldDeletes.length === 1)
      );

      const refused = await failure(run.subscribe());
      await settle();

      expect(claimRefusedForStop(refused)).toBe(true);
      expect(run.registrations(beforeStop)).toEqual([]);
      for (const answer of run.heldDeletes.splice(0)) answer();
      await settled("the session's stop to end", Promise.resolve(stopping));
    } finally {
      for (const answer of run.heldDeletes.splice(0)) answer();
      await run.fixture.handlers.get("session_shutdown")?.({}, run.context);
    }
  })
);

test(
  "control: a role-bound notice subscription with no stop begun registers",
  inRow(async () => {
    const run = await controllerSession("subscribe-no-stop", "ses_subscribe_no_stop");
    try {
      const before = run.fetched.length;

      await run.subscribe();
      await settle();

      expect(run.registrations(before)).not.toEqual([]);
    } finally {
      await stopAnsweringDelete(
        () => run.fixture.handlers.get("session_shutdown")?.({}, run.context),
        run.heldDeletes
      );
    }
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
    const context = host(session, [], [], []);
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

function logLines(logging: () => boolean): { readonly lines: string[]; readonly stop: () => void } {
  const lines: string[] = [];
  const stop = logger.registerLogSink((entry) => {
    if (logging() && entry.level !== "debug") lines.push(`${entry.level} ${entry.message}`);
  });
  return { lines, stop };
}

// If this test fails because it is brittle, delete it.
test(
  "a stop whose hand-back the listener refuses logs the stop's own line, and no other line",
  inRow(async () => {
    let stopBegan = false;
    const log = logLines(() => stopBegan);
    const { fixture, context } = await sessionHoldingRole(
      "stop-hand-back-refused",
      "ses_stop_hand_back_refused",
      "reviewer",
      async (path) =>
        stopBegan && path === "/v1/interests/unsubscribe"
          ? Response.json({ error: "the listener refused the release" }, { status: 400 })
          : undefined
    );
    try {
      stopBegan = true;
      await onPassClock((clock) =>
        clock.waitOn("the stop", fixture.handlers.get("session_shutdown")?.({}, context))
      );

      expect(log.lines).toEqual([
        "warn envoy: the stop did not hand back a role this process held",
      ]);
    } finally {
      log.stop();
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "a stop whose release does not answer in its share of the stop logs the stop's own line, and no other line",
  inRow(async () => {
    let stopBegan = false;
    const heldReleases: (() => void)[] = [];
    const log = logLines(() => stopBegan);
    const { fixture, context } = await sessionHoldingRole(
      "stop-release-unanswered",
      "ses_stop_release_unanswered",
      "reviewer",
      async (path) => {
        if (!stopBegan || path !== "/v1/interests/unsubscribe") return undefined;
        await heldOn(heldReleases);
        return response({});
      }
    );
    try {
      stopBegan = true;
      await onPassClock(async (clock) => {
        const stopping = fixture.handlers.get("session_shutdown")?.({}, context);
        await clock.wait("the stop's release on the wire", () => heldReleases.length > 0);
        await clock.advance(SHUTDOWN_RELEASE_MS);
        await clock.waitOn("the stop", stopping);
      });

      expect(log.lines).toEqual([
        "warn envoy: the listener did not answer the release of the role claims in time",
      ]);
    } finally {
      for (const answer of heldReleases.splice(0)) answer();
      await settle();
      log.stop();
    }
  })
);
