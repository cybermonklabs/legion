import { describe, expect, jest, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  type CheckInChangedEventPayload,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_REPLAYED_HEADER,
} from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { forgetBrokerClients } from "@legion/envoy-client/broker-credential";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { span, until } from "@legion/test-fixtures/wait";
import {
  bootConsumer,
  RELAY,
  SESSION,
  WRITTEN_DISPATCH_TOKEN,
} from "../test/consumer-delivery-session";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  onFakeTimers,
  rowLogSink,
  rowProbe,
  rowSessionShutdown,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  inRow,
  natsState,
  responseWithRegistration,
  standInFetch,
} from "../test/listener-stand-in";
import type { Delivery } from "../test/stand-in-host";
import { CHECK_IN_MESSAGE, CheckInReminders } from "./check-in-reminders";

useExtensionHarness();

const ISSUE = "ABC-1";
const CHECK_IN = "c1d2e3f4-0000-4000-8000-000000000001";
const THREAD = "5a660655-04ad-4ce0-8a9b-93dd03c412b7";
const THREAD_URL = `dispatch://ABC-1/comment/${THREAD}`;
const MOVED_CHECK_IN = "c1d2e3f4-0000-4000-8000-000000000003";
const MOVED_THREAD = "5a660655-04ad-4ce0-8a9b-93dd03c412b8";
const PROMPT = "What merged or reached production since the last check-in? Give links.";
const LIST = "/api/v2/issues";
const RECORD = `/api/v2/issues/${ISSUE}`;
const INTERVAL_MS = 2 * 3_600_000;
const REMINDER = [
  `Check-in for the thread ${THREAD_URL}. Answer in that thread: dispatch comment --issue ABC-1 --reply-to ${THREAD} --body '<your answer>'`,
  "",
  PROMPT,
].join("\n");

const MANAGED_ENTRY = {
  type: "custom",
  customType: "legion-managed-session",
  data: { session_id: SESSION },
};

interface Shown {
  readonly fixture: { readonly deliveries: readonly Delivery[] };
}

interface Broker {
  readonly traded: string[];
  readonly signedAs: (authorization: string | null) => string;
  readonly trade: (url: URL, init?: RequestInit) => Promise<Response | undefined>;
  readonly stop: () => void;
}

function stubBroker(label: string): Broker {
  const secrets = mkdtempSync(join(tmpdir(), `envoy-${label}-broker-`));
  const identityFile = join(secrets, "projected-token");
  writeFileSync(identityFile, `${fixtureSecret("machine")}\n`);
  const traded: string[] = [];
  const minted = new Map<string, string>();
  const restore = captureEnvironment([
    "AGENT_SECRETS_URL",
    "AGENT_SECRETS_MACHINE_IDENTITY",
    "AGENT_SECRETS_MACHINE_TOKEN_FILE",
    "DISPATCH_TOKEN",
    "ENVOY_TOKEN",
  ]);
  process.env.AGENT_SECRETS_URL = "http://broker.test";
  process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
  process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = identityFile;
  process.env.ENVOY_TOKEN = fixtureSecret("listener");
  return {
    traded,
    signedAs: (authorization) => {
      const token = authorization?.startsWith("DPoP ")
        ? authorization.slice("DPoP ".length)
        : undefined;
      return (token === undefined ? undefined : minted.get(token)) ?? `unminted: ${authorization}`;
    },
    trade: async (url, init) => {
      if (url.origin !== "http://broker.test") return undefined;
      const session =
        new URLSearchParams(await new Response(init?.body ?? null).text()).get("session") ?? "";
      traded.push(session);
      const token = fixtureSecret("broker");
      minted.set(token, session);
      return Response.json({
        access_token: token,
        expires_in: 600,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
      });
    },
    stop: () => {
      restore();
      forgetBrokerClients();
      rmSync(secrets, { force: true, recursive: true });
    },
  };
}

function listedCheckIn(id: string, thread: string, due: number, now: string) {
  return {
    id,
    thread_id: thread,
    owner: "owner@example.com",
    session_id: SESSION,
    session_title: "",
    state: "active",
    interval_hours: 2,
    prompt: PROMPT,
    next_due_at: new Date(due).toISOString(),
    now,
    mark: { kind: "not_reminded", since: null },
  };
}

function checkInDispatch(
  options: {
    readonly dueInMs?: number;
    readonly broker?: Broker;
    readonly unsupported?: "list" | "record";
  } = {}
) {
  const dueAt = Date.now() + (options.dueInMs ?? 0);
  const calls: {
    readonly call: string;
    readonly signedAs: string;
    readonly body: string;
    readonly session: string | null;
    readonly key: string | null;
  }[] = [];
  let reminder: { id: string; due_at: string; recorded_at: string; message: string } | undefined;
  const kept = new Map<string, object>();
  let moved: number | undefined;
  let assignee = SESSION;
  const answer = async (url: URL, init?: RequestInit): Promise<Response | undefined> => {
    const traded = await options.broker?.trade(url, init);
    if (traded !== undefined) return traded;
    const method = init?.method ?? "GET";
    const session = url.searchParams.get("check_in");
    const listing =
      method === "GET" &&
      url.pathname === LIST &&
      session !== null &&
      url.searchParams.get("include") === "check_in";
    if (!listing && !(method === "PATCH" && url.pathname === RECORD)) return undefined;
    const headers = new Headers(init?.headers);
    const authorization = headers.get("Authorization");
    const key = headers.get(IDEMPOTENCY_KEY_HEADER);
    const body = await new Response(init?.body ?? null).text();
    calls.push({
      call: `${method} ${url.pathname}`,
      signedAs: options.broker?.signedAs(authorization) ?? authorization ?? "none",
      body,
      session,
      key,
    });
    const now = new Date().toISOString();
    const id = moved === undefined ? CHECK_IN : MOVED_CHECK_IN;
    const thread = moved === undefined ? THREAD : MOVED_THREAD;
    const due = moved === undefined ? dueAt : moved + INTERVAL_MS;
    const next = reminder === undefined ? due : due + INTERVAL_MS;
    if (listing) {
      if (options.unsupported === "list") {
        return Response.json(
          { code: "QUERY_KEY_UNKNOWN", error: "unknown query key check_in" },
          { status: 400 }
        );
      }
      const items =
        session === SESSION
          ? [
              {
                key: ISSUE,
                check_in: { ...listedCheckIn(id, thread, next, now), session_id: assignee },
              },
            ]
          : [];
      return Response.json({ items, total: items.length, limit: 250, offset: 0, next: null });
    }
    const { check_in_reminder: request } = JSON.parse(body);
    if (request?.check_in_id !== id) {
      return Response.json(
        { code: "CHECK_IN_NOT_FOUND", error: "wrong check-in ID" },
        { status: 404 }
      );
    }
    const dueText = new Date(due).toISOString();
    if (request.due_at !== dueText) {
      return Response.json(
        {
          code: "CHECK_IN_NOT_DUE",
          error: "wrong due time",
          due_at: new Date(next).toISOString(),
          now,
        },
        { status: 409 }
      );
    }
    if (authorization?.startsWith("Bearer ") === true && !namesSessionActor(body)) {
      return Response.json(
        { code: "ACTOR_KIND", error: "bearer callers require actor.kind session" },
        { status: 400 }
      );
    }
    const echo = new Headers();
    if (key !== null) {
      echo.set(IDEMPOTENCY_KEY_HEADER, key);
      const saved = kept.get(key);
      if (saved !== undefined) {
        echo.set(IDEMPOTENCY_REPLAYED_HEADER, "?1");
        return Response.json(saved, { headers: echo });
      }
    }
    const repeated = reminder !== undefined;
    if (options.unsupported !== "record") {
      reminder ??= {
        id: "d1e2f3a4-0000-4000-8000-000000000002",
        due_at: dueText,
        recorded_at: now,
        message: REMINDER,
      };
    }
    const answer = {
      key: ISSUE,
      ...(reminder === undefined
        ? {}
        : {
            check_in_reminder: { ...reminder, repeated },
            check_in: listedCheckIn(id, thread, due + INTERVAL_MS, now),
          }),
    };
    if (key !== null) kept.set(key, answer);
    return Response.json(answer, { headers: echo });
  };
  const sent = (call: string, session?: string) =>
    calls.filter(
      (made) => made.call === call && (session === undefined || made.session === session)
    ).length;
  const move = () => {
    moved = Date.now();
  };
  const reassign = (session: string) => {
    assignee = session;
  };
  return { answer, calls, dueAt, move, reassign, sent };
}

function namesSessionActor(body: string): boolean {
  try {
    const { actor } = JSON.parse(body) as { readonly actor?: { kind?: unknown; id?: unknown } };
    return actor?.kind === "session" && typeof actor.id === "string" && actor.id.trim() !== "";
  } catch {
    return false;
  }
}

function reminders(session: Shown) {
  return session.fixture.deliveries.filter((delivery) => delivery.customType === CHECK_IN_MESSAGE);
}

function wakes(session: Shown) {
  return session.fixture.deliveries.filter(
    (delivery) =>
      delivery.customType === "envoy-message" && delivery.content.includes("arrived with no turn")
  );
}

async function quiet(): Promise<void> {
  await settle();
  await span(
    300,
    "a check-in call or reminder that must not come gives no event to wait for; 300 ms holds the timer's start, a 200 ms due time and its Dispatch calls"
  );
  await settle();
}

function checkInChanged(label: string, change: Partial<CheckInChangedEventPayload> = {}): string {
  const payload: CheckInChangedEventPayload = {
    check_in_id: CHECK_IN,
    thread_id: THREAD,
    session_id: SESSION,
    state: "active",
    change: "agent",
    ...change,
  };
  return JSON.stringify({
    event_id: `dispatch-${label}`,
    source: "dispatch",
    source_event_id: label,
    topic: `notifications.agent.${SESSION}`,
    dedupe_key: `dispatch-${label}`,
    issued_at: 1,
    payload_summary: "check-in changed",
    trace_id: `trace-${label}`,
    payload: JSON.stringify({
      id: 1,
      issue_key: "ABC-1",
      seq: 9,
      type: "check_in.changed",
      actor: { kind: "session", id: SESSION },
      notify: false,
      quiet: true,
      created_at: "2026-12-31T00:00:00Z",
      payload,
    }),
  });
}

async function bootBare(
  query: string,
  session: string,
  subagent: boolean,
  mode?: SessionContext["mode"]
) {
  const calls: string[] = [];
  globalThis.fetch = standInFetch(async (input, init) => {
    const url = new URL(input.toString());
    if (url.pathname === LIST && url.searchParams.has("check_in")) calls.push(url.pathname);
    return responseWithRegistration(input, init, {});
  });
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
  const fixture = createPi();
  await envoyExtension(fixture.pi as unknown as PiApi);
  const context = sessionContext(session);
  const open = mode === undefined ? context : { ...context, mode };
  if (subagent) {
    testAgentRoster().push({ id: "Scout", kind: "sub", session: context, sessionFile: null });
  }
  rowSessionShutdown(fixture, open);
  await fixture.handlers.get("session_start")?.({}, open);
  await quiet();
  return { calls, fixture };
}

function adapterWithClient(
  answer: (url: URL, init?: RequestInit) => Promise<Response | undefined>,
  lookup: () => Promise<void>,
  credential = bearerCredential(WRITTEN_DISPATCH_TOKEN)
) {
  const fetch = standInFetch(
    async (input, init) =>
      (await answer(new URL(String(input)), init)) ?? new Response(null, { status: 404 })
  );
  const warnings: string[] = [];
  const fixture = createPi();
  const adapter = new CheckInReminders({
    pi: fixture.pi as unknown as PiApi,
    logger: { warn: (line) => warnings.push(line), info: () => undefined },
    ownDispatchClient: async () => {
      await lookup();
      return new DispatchClient("http://dispatch.test", credential, fetch);
    },
    legionManaged: () => false,
    cardDelivery: () => ({
      deliverAs: "aside",
      triggerTurn: true,
      details: { envoyCard: "check-in", handOver: "idle" },
    }),
  });
  return { adapter, fixture, warnings };
}

describe("Dispatch check-in reminders", () => {
  test(
    "a terminal session gets a due check-in's reminder once, as an aside that joins the running turn, and logs it",
    inRow(async () => {
      const informed: string[] = [];
      rowLogSink((entry) => {
        if (entry.level === "info" && entry.message.includes("check-in")) {
          informed.push(entry.message);
        }
      });
      const dispatch = checkInDispatch();
      const session = await bootConsumer("check-in-due", {
        turn: "streaming",
        dispatch: dispatch.answer,
      });
      await until(
        "the check-in reminder",
        rowProbe(() => reminders(session).length > 0)
      );
      await quiet();

      expect(reminders(session)).toEqual([
        {
          content: REMINDER,
          customType: CHECK_IN_MESSAGE,
          details: expect.objectContaining({ envoyCard: expect.any(String) }),
          display: true,
          options: { deliverAs: "aside", triggerTurn: true },
        },
      ]);
      expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(1);
      expect(session.cards(PROMPT)).toEqual([]);
      expect(informed).toEqual([
        `check-in timer: gave the reminder of check-in ${CHECK_IN} due at ${new Date(dispatch.dueAt).toISOString()} to session ${SESSION}`,
      ]);
    })
  );

  test(
    "a reminder the host files with no turn gets one hidden wake, as an Envoy card does",
    inRow(async () => {
      const dispatch = checkInDispatch();
      const session = await bootConsumer("check-in-wake", { dispatch: dispatch.answer });
      await until(
        "the check-in reminder",
        rowProbe(() => reminders(session).length > 0)
      );
      await until(
        "the wake",
        rowProbe(() => wakes(session).length > 0)
      );
      await quiet();

      expect(wakes(session)).toEqual([
        expect.objectContaining({
          display: false,
          options: { deliverAs: "nextTurn", triggerTurn: true },
        }),
      ]);
      expect(wakes(session)[0]?.content).toBe(
        "1 Envoy message above arrived with no turn to read it: read it and act on it."
      );
    })
  );

  for (const moved of [false, true]) {
    test(
      moved
        ? "the check-in calls keep the session's own broker token after the process's Dispatch binding names another session"
        : "the check-in calls carry the session's own broker token, not a shared one",
      inRow(async () => {
        const broker = stubBroker(`check-in-credential-${moved}`);
        try {
          const dispatch = checkInDispatch({ broker, dueInMs: moved ? 1_500 : 0 });
          const session = await bootConsumer(`check-in-credential-${moved}`, {
            dispatch: dispatch.answer,
            dispatchCredential: "broker",
          });
          if (moved) {
            await until(
              "the first list",
              rowProbe(() => dispatch.sent(`GET ${LIST}`) > 0)
            );
            process.env.DISPATCH_SESSION_ID = "ses_elsewhere";
          }
          await until(
            "the check-in reminder",
            rowProbe(() => reminders(session).length > 0)
          );

          expect(dispatch.sent(`GET ${LIST}`)).toBeGreaterThan(moved ? 1 : 0);
          expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(1);
          expect(dispatch.calls.filter(({ signedAs }) => signedAs !== SESSION)).toEqual([]);
          expect(broker.traded).toContain(SESSION);
        } finally {
          broker.stop();
        }
      })
    );
  }

  const tokenCases = [
    { where: "written in envoy.json", label: "written", broker: true },
    { where: "written in envoy.json", label: "written", broker: false },
    { where: "in DISPATCH_TOKEN", label: "environment", broker: true },
  ] as const;
  for (const { where, label, broker } of tokenCases) {
    test(
      broker
        ? `with a token ${where} and a broker, the check-in calls carry the session's own broker token`
        : `with a token ${where} and no broker, the check-in calls carry that token and the record names the session`,
      inRow(async () => {
        const stub = broker ? stubBroker(`check-in-${label}`) : undefined;
        try {
          const dispatch = checkInDispatch(stub === undefined ? {} : { broker: stub });
          const session = await bootConsumer(`check-in-${label}-${broker}`, {
            dispatch: dispatch.answer,
            ...(label === "written" && { dispatchCredential: "written" as const }),
          });
          if (label === "environment") expect(process.env.DISPATCH_TOKEN).toBeTruthy();
          await until(
            "the check-in reminder",
            rowProbe(() => reminders(session).length > 0)
          );

          const signer = broker ? SESSION : `Bearer ${WRITTEN_DISPATCH_TOKEN}`;
          expect(dispatch.sent(`GET ${LIST}`)).toBeGreaterThan(0);
          expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(1);
          expect(dispatch.calls.filter(({ signedAs }) => signedAs !== signer)).toEqual([]);
          const record = dispatch.calls.find(({ call }) => call === `PATCH ${RECORD}`);
          expect(record?.key).toEqual(expect.any(String));
          expect(JSON.parse(record?.body ?? "")).toEqual({
            check_in_reminder: {
              check_in_id: CHECK_IN,
              due_at: new Date(dispatch.dueAt).toISOString(),
            },
            actor: { kind: "session", id: SESSION },
          });
          if (stub !== undefined) expect(stub.traded).toContain(SESSION);
        } finally {
          stub?.stop();
        }
      })
    );
  }

  for (const managed of ["LEGION_ROLE", "transcript"] as const) {
    test(
      `a session Legion manages (${managed}) starts no check-in timer`,
      inRow(async () => {
        if (managed === "LEGION_ROLE") process.env.LEGION_ROLE = "worker";
        const dispatch = checkInDispatch();
        await bootConsumer(`check-in-managed-${managed}`, {
          dispatch: dispatch.answer,
          entries: managed === "transcript" ? [MANAGED_ENTRY] : [],
        });
        await quiet();

        expect(dispatch.calls).toEqual([]);
      })
    );
  }

  for (const mode of ["tui", "rpc", "json", "print"] as const) {
    test(
      `the ${mode} host ${mode === "tui" ? "lists" : "does not list"} scheduled check-ins`,
      inRow(async () => {
        process.env.DISPATCH_URL = "http://dispatch.test";
        process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
        const { calls } = await bootBare(`check-in-mode-${mode}`, SESSION, false, mode);
        if (mode === "tui") expect(calls).toContain(LIST);
        else expect(calls).toEqual([]);
      })
    );
  }

  test(
    "a switch from a managed session to a new terminal session starts the new session's timer",
    inRow(async () => {
      let host = SESSION;
      const entries: unknown[] = [MANAGED_ENTRY];
      const dispatch = checkInDispatch({ dueInMs: 3_600_000 });
      const session = await bootConsumer("check-in-managed-new", {
        dispatch: dispatch.answer,
        entries,
        hostSessionID: () => host,
      });
      await quiet();
      expect(dispatch.calls).toEqual([]);
      host = "ses_new";
      entries.length = 0;
      await session.fixture.handlers.get("session_switch")?.({ reason: "new" }, session.context);

      await until(
        "the new session's list",
        rowProbe(() => dispatch.sent(`GET ${LIST}`, "ses_new") > 0)
      );
    })
  );

  test(
    "a subagent starts no check-in timer",
    inRow(async () => {
      process.env.DISPATCH_URL = "http://dispatch.test";
      process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
      const { calls } = await bootBare("check-in-subagent", "ses_sub", true);

      expect(calls).toEqual([]);
    })
  );

  test(
    "a session without Dispatch set up starts no timer and logs no warning about it",
    inRow(async () => {
      const warnings: string[] = [];
      rowLogSink((entry) => {
        if (entry.level === "warn" && entry.message.includes("check-in")) {
          warnings.push(entry.message);
        }
      });
      const { calls } = await bootBare("check-in-unconfigured", "ses_unconfigured", false);

      expect(calls).toEqual([]);
      expect(warnings).toEqual([]);
    })
  );

  test(
    "a session switch stops the old session's timer and starts the new session's",
    inRow(async () => {
      let host = SESSION;
      const dispatch = checkInDispatch({ dueInMs: 200 });
      const session = await bootConsumer("check-in-switch", {
        dispatch: dispatch.answer,
        hostSessionID: () => host,
      });
      await until(
        "the first list",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > 0)
      );
      host = "ses_switched";
      await session.fixture.handlers.get("session_switch")?.({ reason: "new" }, session.context);
      await until(
        "the new session's list",
        rowProbe(() => dispatch.sent(`GET ${LIST}`, "ses_switched") > 0)
      );
      await quiet();

      expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(0);
      expect(reminders(session)).toEqual([]);
    })
  );

  test(
    "a reminder recorded after the host moved to another session, before session_switch reaches the plugin, is not given",
    inRow(async () => {
      const dropped: string[] = [];
      rowLogSink((entry) => {
        if (entry.level === "warn" && entry.message.includes("Dispatch recorded the reminder")) {
          dropped.push(entry.message);
        }
      });
      let host = SESSION;
      const dispatch = checkInDispatch({ dueInMs: 200 });
      const held = Promise.withResolvers<void>();
      let posted = false;
      const session = await bootConsumer("check-in-host-moved", {
        dispatch: async (url, init) => {
          if ((init?.method ?? "GET") === "PATCH" && url.pathname === RECORD) {
            posted = true;
            await held.promise;
          }
          return await dispatch.answer(url, init);
        },
        hostSessionID: () => host,
      });
      await until(
        "the record call",
        rowProbe(() => posted)
      );
      host = "ses_moved";
      held.resolve();
      await until(
        "the record answer",
        rowProbe(() => dispatch.sent(`PATCH ${RECORD}`) > 0)
      );
      await quiet();
      const givenBeforeSwitch = reminders(session).map((one) => one.content);
      await session.fixture.handlers.get("session_switch")?.({ reason: "new" }, session.context);
      await quiet();

      expect(givenBeforeSwitch).toEqual([]);
      expect(dropped).toEqual([
        `check-in timer: Dispatch recorded the reminder of check-in ${CHECK_IN} due at ${new Date(dispatch.dueAt).toISOString()} for session ${SESSION} after this process stopped serving that session, so that session's agent does not get it; the thread shows it, and the next due time gives a new one`,
      ]);
    })
  );

  test(
    "shutdown stops the timer",
    inRow(async () => {
      const dispatch = checkInDispatch({ dueInMs: 200 });
      const session = await bootConsumer("check-in-shutdown", { dispatch: dispatch.answer });
      await until(
        "the first list",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > 0)
      );
      await session.stop();
      await quiet();

      expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(0);
      expect(reminders(session)).toEqual([]);
    })
  );

  test(
    "check_in.changed for this session re-reads its check-ins and shows nothing, even with the session as actor",
    inRow(async () => {
      const dispatch = checkInDispatch({ dueInMs: 3_600_000 });
      const session = await bootConsumer("check-in-changed", { dispatch: dispatch.answer });
      await until(
        "the first list",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > 0)
      );
      await quiet();
      const before = dispatch.sent(`GET ${LIST}`);
      const shown = session.fixture.deliveries.length;
      const inbox = session.relay(1, checkInChanged("check-in-changed"));
      await until(
        "the notice's done",
        rowProbe(() => session.replies(inbox).includes("done"))
      );
      await until(
        "the re-read",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > before)
      );
      await quiet();

      expect(dispatch.sent(`GET ${LIST}`)).toBe(before + 1);
      expect(session.fixture.deliveries.length).toBe(shown);
      expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(0);
    })
  );

  test(
    "a moved notice re-reads the list and drops the old id's wait, so its due time passes with no call",
    inRow(async () => {
      const dispatch = checkInDispatch({ dueInMs: 2_500 });
      const session = await bootConsumer("check-in-moved", { dispatch: dispatch.answer });
      await until(
        "the first list",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > 0)
      );
      await quiet();
      const before = dispatch.sent(`GET ${LIST}`);
      dispatch.move();
      const inbox = session.relay(
        1,
        checkInChanged("check-in-moved", {
          check_in_id: MOVED_CHECK_IN,
          thread_id: MOVED_THREAD,
          previous_thread_id: THREAD,
          change: "moved",
        })
      );
      await until(
        "the notice's done",
        rowProbe(() => session.replies(inbox).includes("done"))
      );
      await until(
        "the re-read",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > before)
      );
      expect(Date.now()).toBeLessThan(dispatch.dueAt);
      await span(
        Math.max(0, dispatch.dueAt - Date.now()) + 300,
        "the old id's due time must pass with no call, and a call that does not come gives no event to wait for"
      );
      await settle();

      expect(dispatch.sent(`GET ${LIST}`)).toBe(before + 1);
      expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(0);
      expect(reminders(session)).toEqual([]);
    })
  );

  test(
    "a list row that now names another session cancels the pending reminder",
    inRow(async () => {
      const dispatch = checkInDispatch({ dueInMs: 2_500 });
      const session = await bootConsumer("check-in-reassigned-list", { dispatch: dispatch.answer });
      await until(
        "the first list",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > 0)
      );
      await quiet();
      const before = dispatch.sent(`GET ${LIST}`);
      dispatch.reassign("01a01111-2222-7333-4444-555555555556");
      await session.reconnect();
      await until(
        "the list with the reassigned check-in",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > before)
      );
      expect(Date.now()).toBeLessThan(dispatch.dueAt);
      await span(
        dispatch.dueAt - Date.now() + 300,
        "the former session must make no call when the old due time arrives"
      );
      await settle();

      expect(dispatch.sent(`GET ${LIST}`)).toBe(before + 1);
      expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(0);
      expect(reminders(session)).toEqual([]);
    })
  );

  test(
    "a reconnect re-reads the session's check-ins",
    inRow(async () => {
      const dispatch = checkInDispatch({ dueInMs: 3_600_000 });
      const session = await bootConsumer("check-in-reconnect", { dispatch: dispatch.answer });
      await until(
        "the first list",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > 0)
      );
      await quiet();
      const before = dispatch.sent(`GET ${LIST}`);
      await session.reconnect();
      await until(
        "the re-read",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > before)
      );

      expect(reminders(session)).toEqual([]);
    })
  );

  test(
    "a reconnect recovers from a failed credential lookup at startup",
    inRow(async () => {
      const dispatch = checkInDispatch();
      let configured = false;
      let lookups = 0;
      const { adapter, fixture, warnings } = adapterWithClient(dispatch.answer, async () => {
        lookups += 1;
        if (!configured) throw new Error("the credential command failed");
      });
      try {
        adapter.start(sessionContext(SESSION));
        await until(
          "the setup failure",
          rowProbe(() => warnings.length > 0)
        );
        expect(dispatch.calls).toEqual([]);

        configured = true;
        const before = lookups;
        adapter.connected();
        expect(lookups).toBeGreaterThan(before);
        await until(
          "delivery after reconnect",
          rowProbe(() => reminders({ fixture }).length > 0)
        );
        expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(1);
      } finally {
        adapter.stop();
      }
    }),
    2_000
  );

  test(
    "a lost record response repeats the original due time and delivers once",
    inRow(() =>
      onFakeTimers(async () => {
        const dispatch = checkInDispatch();
        const dueTimes: string[] = [];
        const keys: (string | null)[] = [];
        const { adapter, fixture } = adapterWithClient(
          async (url, init) => {
            const answer = await dispatch.answer(url, init);
            if (url.pathname !== RECORD || answer === undefined) return answer;
            const body = JSON.parse(await new Response(init?.body ?? null).text());
            dueTimes.push(body.check_in_reminder.due_at);
            keys.push(new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER));
            return dueTimes.length === 1
              ? new Response("", { status: 200, headers: { "content-type": "application/json" } })
              : answer;
          },
          async () => undefined
        );
        try {
          adapter.start(sessionContext(SESSION));
          await settle();
          jest.advanceTimersByTime(1);
          await settle();
          expect(dueTimes).toEqual([new Date(dispatch.dueAt).toISOString()]);
          expect(reminders({ fixture })).toEqual([]);

          jest.advanceTimersByTime(60_000);
          await settle();
          expect(dueTimes).toEqual([dueTimes[0], dueTimes[0]]);
          expect(keys).toEqual([expect.any(String), keys[0]]);
          expect(reminders({ fixture }).map(({ content }) => content)).toEqual([REMINDER]);
        } finally {
          adapter.stop();
        }
      })
    )
  );

  test(
    "stopping during the record's credential lookup sends no write",
    inRow(async () => {
      const dispatch = checkInDispatch();
      const lookingUp = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      const { adapter, fixture } = adapterWithClient(dispatch.answer, async () => {
        if (dispatch.sent(`GET ${LIST}`) < 2) return;
        lookingUp.resolve();
        await release.promise;
      });
      try {
        adapter.start(sessionContext(SESSION));
        await lookingUp.promise;
        adapter.stop();
        release.resolve();
        await settle();
        expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(0);
        expect(reminders({ fixture })).toEqual([]);
      } finally {
        release.resolve();
        adapter.stop();
      }
    }),
    2_000
  );

  test(
    "stopping while the request credential is preparing headers sends no write",
    inRow(async () => {
      const dispatch = checkInDispatch();
      const preparing = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      const written = bearerCredential(WRITTEN_DISPATCH_TOKEN);
      const { adapter, fixture } = adapterWithClient(dispatch.answer, async () => undefined, {
        ...written,
        async headers(method, url) {
          if (method === "PATCH") {
            preparing.resolve();
            await release.promise;
          }
          return written.headers(method, url);
        },
      });
      try {
        adapter.start(sessionContext(SESSION));
        await preparing.promise;
        adapter.stop();
        release.resolve();
        await settle();
        expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(0);
        expect(reminders({ fixture })).toEqual([]);
      } finally {
        release.resolve();
        adapter.stop();
      }
    }),
    2_000
  );

  test(
    "a fresh connection, dialled after the old one closed, re-reads the session's check-ins",
    inRow(async () => {
      const dispatch = checkInDispatch({ dueInMs: 3_600_000 });
      await bootConsumer("check-in-redial", { dispatch: dispatch.answer });
      await until(
        "the first list",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > 0)
      );
      await quiet();
      const before = dispatch.sent(`GET ${LIST}`);
      const dials = natsState.connectedNames.length;
      await natsState.connections[0]?.close();
      natsState.controls.get(RELAY)?.end();
      await until(
        "the fresh connection",
        rowProbe(() => natsState.connectedNames.length > dials)
      );
      await until(
        "the re-read",
        rowProbe(() => dispatch.sent(`GET ${LIST}`) > before)
      );
    })
  );

  for (const unsupported of ["list", "record"] as const) {
    test(
      `a Dispatch that does not support the ${unsupported} logs once and delivers nothing`,
      inRow(async () => {
        const informed: string[] = [];
        const warned: string[] = [];
        rowLogSink((entry) => {
          if (!entry.message.includes("check-in")) return;
          if (entry.level === "info") informed.push(entry.message);
          if (entry.level === "warn") warned.push(entry.message);
        });
        const dispatch = checkInDispatch({ unsupported });
        const session = await bootConsumer(`check-in-unsupported-${unsupported}`, {
          dispatch: dispatch.answer,
        });
        await until(
          "the unsupported server log",
          rowProbe(() => informed.length + warned.length > 0)
        );
        const lists = dispatch.sent(`GET ${LIST}`);
        await session.reconnect();
        await until(
          "the list after reconnect",
          rowProbe(() => dispatch.sent(`GET ${LIST}`) > lists)
        );
        await quiet();

        expect(reminders(session)).toEqual([]);
        expect(dispatch.sent(`PATCH ${RECORD}`)).toBe(unsupported === "record" ? 2 : 0);
        expect(warned).toEqual([]);
        expect(informed).toEqual([
          `check-in timer: Dispatch does not support check-ins, so the timer reads the check-ins of session ${SESSION} again each hour and on an Envoy connection or check_in.changed notice`,
        ]);
      })
    );
  }

  test(
    "an old Dispatch can keep an ignored keyed PATCH without stopping delivery after reconnect",
    inRow(async () => {
      const informed: string[] = [];
      rowLogSink((entry) => {
        if (entry.level === "info" && entry.message.includes("does not support check-ins")) {
          informed.push(entry.message);
        }
      });
      const options: { unsupported?: "record" } = { unsupported: "record" };
      const dispatch = checkInDispatch(options);
      const session = await bootConsumer("check-in-record-rollback", { dispatch: dispatch.answer });
      const writes = () => dispatch.calls.filter(({ call }) => call === `PATCH ${RECORD}`);
      await until(
        "the timer to stop after the ignored PATCH",
        rowProbe(() => informed.length > 0)
      );
      await quiet();

      expect(reminders(session)).toEqual([]);
      expect(writes()).toHaveLength(1);
      const first = writes()[0];
      expect(first?.key).toEqual(expect.any(String));

      delete options.unsupported;
      await session.reconnect();
      await until(
        "the reminder retry after reconnect",
        rowProbe(() => writes().length > 1)
      );
      await quiet();
      expect(writes()).toHaveLength(2);
      const retry = writes()[1];
      expect(retry?.body).toBe(first?.body);
      expect(retry?.key).toEqual(expect.any(String));
      expect(retry?.key).not.toBe(first?.key);
      expect(reminders(session).map(({ content }) => content)).toEqual([REMINDER]);
      expect(informed).toHaveLength(1);
    })
  );
});
