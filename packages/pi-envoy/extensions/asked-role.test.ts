import { expect, test } from "bun:test";
import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { LATE_ROLE_CLAIM_MS } from "@legion/envoy-client/transport";
import { lastCustomEntry } from "@legion/pi-shared/custom-entry";
import { claimEnvoyRole } from "@legion/pi-shared/role-claim-bridge";
import { settled, until } from "@legion/test-fixtures/wait";
import { lastRoleNote, type RoleAsked } from "../src/asked-role";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  holdPassDeadline,
  rowProbe,
  sessionContext,
  settle,
  useExtensionHarness,
  useListenerRetryDelay,
} from "../test/extension-harness";
import {
  claimGranted,
  inRow,
  response,
  responseWithRegistration,
  standInFetch,
} from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();
useListenerRetryDelay(0);

const SESSION = "ses_asked";
const OTHER = "ses_other";
const ELSEWHERE = "ses_elsewhere";
const FIRST = "ses_first";
const ROLE_ASKED_ENTRY = "envoy-role-asked";
const MOVED = "Now holding role: reviewer (released role architect)";

interface Claim {
  readonly role: string;
  readonly soft: boolean;
  readonly previous: string | undefined;
}

interface Release {
  readonly role: string;
  readonly process: string;
}

interface Listener {
  readonly claims: Claim[];
  readonly releases: Release[];
  readonly holders: Map<string, string>;
  readonly processes: Map<string, string>;
  readonly lapsed: Set<string>;
  lastAsker: string;
  hasRow: boolean;
  before: (claim: Claim) => unknown;
  beforeRelease: () => unknown;
}

const heldBy = (role: string, holder: string): Response =>
  Response.json({ error: `role ${role} is held by ${holder}`, role, holder }, { status: 409 });
const unanswered = (): Response =>
  Response.json({ error: "the claims cannot be read" }, { status: 500 });

function standInListener(): Listener {
  const listener: Listener = {
    claims: [],
    releases: [],
    holders: new Map(),
    processes: new Map(),
    lapsed: new Set(),
    lastAsker: "",
    hasRow: false,
    before: () => undefined,
    beforeRelease: () => undefined,
  };
  const { claims, releases, holders, processes, lapsed } = listener;
  const claim = async (body: Record<string, string | boolean>): Promise<Response> => {
    const session = String(body.session_id);
    const asker = String(body.client_instance_id);
    const asked: Claim = {
      role: String(body.role),
      soft: body.soft === true,
      previous: body.previous_session_id as string | undefined,
    };
    claims.push(asked);
    listener.lastAsker = asker;
    const answer = await listener.before(asked);
    if (answer instanceof Response) return answer;
    const holder = holders.get(asked.role);
    const holding = processes.get(asked.role) ?? asker;
    const isTaken =
      (holder !== session && holder !== asked.previous) ||
      (holding !== asker && !lapsed.has(holding));
    if (asked.soft && holder !== undefined && isTaken) return heldBy(asked.role, holder);
    holders.set(asked.role, session);
    processes.set(asked.role, asker);
    return claimGranted(session, asked.role);
  };
  const release = async (session: string, role: string, process: string): Promise<Response> => {
    const answer = await listener.beforeRelease();
    if (answer instanceof Response) return answer;
    releases.push({ role, process });
    if (holders.get(role) === session && processes.get(role) === process) {
      holders.delete(role);
      processes.delete(role);
    }
    return response({});
  };
  globalThis.fetch = standInFetch(async (input, init) => {
    const { pathname } = new URL(input.toString());
    if (pathname.startsWith("/v1/interests/ses_")) {
      const session = pathname.slice("/v1/interests/".length);
      const topics = [...holders]
        .filter(([, holder]) => holder === session)
        .map(([role]) => ROLE_TOPIC_PREFIX + role);
      return listener.hasRow
        ? response({ session_id: session, machine_id: "test", dir: "/tmp", topics })
        : response({ error: "nats: key not found" });
    }
    if (pathname === "/v1/roles/set") return claim(JSON.parse(String(init?.body)));
    if (pathname.startsWith("/v1/roles/")) {
      const role = decodeURIComponent(pathname.slice("/v1/roles/".length));
      const holder = holders.get(role);
      return holder === undefined
        ? Response.json({ error: "no live holder" }, { status: 404 })
        : response({ role, holder, last_seen: 1, state: "live" });
    }
    if (pathname === "/v1/interests/unsubscribe") {
      const body = JSON.parse(String(init?.body));
      const [topic = ""] = body.topics as readonly string[];
      if (topic.startsWith(ROLE_TOPIC_PREFIX)) {
        const role = topic.slice(ROLE_TOPIC_PREFIX.length);
        return release(body.session_id, role, body.client_instance_id);
      }
    }
    return responseWithRegistration(input, init, {});
  });
  return listener;
}

interface ProcessOptions {
  readonly session?: string;
  readonly onSave?: (saved: readonly unknown[]) => void;
}

async function startProcess(query: string, { session = SESSION, onSave }: ProcessOptions = {}) {
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?asked-role-${query}`);
  const fixture = createPi();
  await envoyExtension(fixture.pi);
  const contextOf = (id: string): SessionContext => {
    const base = sessionContext(id);
    const transcript = (): readonly unknown[] => [...base.sessionManager.getEntries()];
    return {
      ...base,
      isIdle: () => true,
      hasPendingMessages: () => false,
      sessionManager: {
        ...base.sessionManager,
        getBranch: transcript,
        ...(onSave === undefined ? {} : { flushSyncThenConfirm: async () => onSave(transcript()) }),
      },
    };
  };
  const context = contextOf(session);
  await fixture.handlers.get("session_start")?.({}, context);
  const setRole = fixture.tools.find((tool) => tool.name === "envoy_role_set");
  if (setRole === undefined) throw new Error("envoy_role_set was not registered");
  const moveTo = async (reason: "fork" | "new" | "resume", id: string): Promise<void> => {
    await fixture.handlers.get("session_switch")?.({ reason }, contextOf(id));
  };
  return {
    context,
    moveTo,
    setRole: (role: string) => setRole.execute("", { role }),
    nextPass: () => moveTo("resume", session),
    lastNote: () => lastRoleNote(context.sessionManager.getEntries()),
    lastRecord: (id = session) => {
      const { sessionManager } = contextOf(id);
      return lastCustomEntry(sessionManager.getEntries(), "envoy-role-claim", (data) => data);
    },
    saveNote: (note: RoleAsked) => fixture.pi.appendEntry(ROLE_ASKED_ENTRY, note),
    told: (role: string) => fixture.messages.filter((message) => message.includes(role)),
  };
}

interface KillOptions {
  readonly held?: string;
  readonly asked?: string;
  readonly hasLanded?: boolean;
}

async function killedInClaim(
  listener: Listener,
  asks: () => Promise<unknown>,
  { asked = "reviewer", hasLanded = false }: KillOptions = {}
) {
  const arrived = Promise.withResolvers<void>();
  const release = Promise.withResolvers<Response>();
  listener.before = () => {
    if (hasLanded) {
      listener.holders.set(asked, SESSION);
      listener.processes.set(asked, listener.lastAsker);
    }
    arrived.resolve();
    return release.promise;
  };
  const asking = asks().catch(() => undefined);
  await settled("the killed process's claim to reach the listener", arrived.promise);
  listener.before = () => undefined;
  listener.claims.length = 0;
  return {
    process: listener.lastAsker,
    end: async () => {
      release.resolve(heldBy(asked, OTHER));
      await settled("the killed process's claim to end", asking);
    },
  };
}

async function killedWhileAsking(query: string, listener: Listener, options: KillOptions = {}) {
  const { held, asked = "reviewer" } = options;
  const killed = await startProcess(`${query}-killed`);
  if (held !== undefined) await killed.setRole(held);
  return killedInClaim(listener, () => killed.setRole(asked), options);
}

async function killedWhileGivingBack(listener: Listener, gives: () => Promise<unknown>) {
  const arrived = Promise.withResolvers<void>();
  const release = Promise.withResolvers<Response>();
  listener.beforeRelease = () => {
    arrived.resolve();
    return release.promise;
  };
  const giving = gives();
  await settled("the killed process's release to reach the listener", arrived.promise);
  listener.beforeRelease = () => undefined;
  listener.claims.length = 0;
  return {
    process: listener.lastAsker,
    end: async () => {
      release.resolve(unanswered());
      await settled("the killed process's release to end", giving);
    },
  };
}

const lostAnswer = (): never => {
  throw new DOMException("The operation timed out.", "TimeoutError");
};
const noConnection = (): never => {
  throw Object.assign(new Error("connection refused"), { code: "ECONNREFUSED" });
};

async function asksWithoutAnswer(
  asking: Awaited<ReturnType<typeof startProcess>>,
  listener: Listener,
  hasLanded = true
): Promise<string> {
  listener.before = ({ role }) => {
    if (hasLanded) {
      listener.holders.set(role, SESSION);
      listener.processes.set(role, listener.lastAsker);
    }
    return lostAnswer();
  };
  expect((await asking.setRole("reviewer")).isError).toBe(true);
  listener.before = () => undefined;
  listener.claims.length = 0;
  return listener.lastAsker;
}

async function claimPastDeadline(
  asking: Awaited<ReturnType<typeof startProcess>>,
  listener: Listener,
  role: string,
  passDeadline: () => void
) {
  const arrived = Promise.withResolvers<void>();
  const answer = Promise.withResolvers<void>();
  listener.before = async () => {
    arrived.resolve();
    await answer.promise;
    return lostAnswer();
  };
  const claiming = asking.setRole(role);
  await settled(`the claim of ${role} to reach the listener`, arrived.promise);
  passDeadline();
  expect((await settled(`the claim of ${role} to be given up`, claiming)).isError).toBe(true);
  const process = listener.lastAsker;
  return {
    land: () => {
      listener.holders.set(role, SESSION);
      listener.processes.set(role, process);
    },
    end: () => answer.resolve(),
  };
}

const askSaved = (asking: Awaited<ReturnType<typeof startProcess>>, role: string) =>
  until(
    `the request for ${role} to be saved`,
    rowProbe(() => asking.lastNote()?.asked?.role === role)
  );

const softClaim = (role: string, previous?: string): Claim => ({ role, soft: true, previous });

for (const { query, where, holder, told } of [
  { query: "free", where: "is free", holder: undefined, told: [] },
  {
    query: "taken",
    where: "went to another session",
    holder: OTHER,
    told: [
      `This session asked for the role reviewer just before Envoy's plugin stopped, and does not have it: ${OTHER} holds it.`,
    ],
  },
]) {
  test(
    `a role asked for just before a kill is claimed softly by the next process, once, where it ${where}`,
    inRow(async () => {
      const listener = standInListener();
      const killed = await killedWhileAsking(query, listener);
      if (holder !== undefined) listener.holders.set("reviewer", holder);

      const next = await startProcess(`${query}-next`);
      expect(listener.claims).toEqual([softClaim("reviewer", SESSION)]);
      expect(listener.holders.get("reviewer")).toBe(holder ?? SESSION);
      expect(next.told("reviewer")).toEqual(told);

      await next.nextPass();
      expect(listener.claims).toHaveLength(1);
      await killed.end();
    })
  );
}

test(
  "a role asked for just before a kill moves the next process off the older role once the listener answers, and not before",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("older", listener, { held: "architect" });
    listener.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);

    const next = await startProcess("older-next");
    expect(listener.claims[0]).toEqual(softClaim("reviewer", SESSION));
    expect(listener.claims.at(-1)).toEqual(softClaim("architect"));
    expect([...listener.holders]).toEqual([["architect", SESSION]]);
    expect(listener.releases).toEqual([]);

    listener.before = () => undefined;
    await next.nextPass();
    expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
    expect(listener.releases).toEqual([{ role: "architect", process: killed.process }]);
    expect(next.told("architect")).toEqual([MOVED]);
    await killed.end();
  })
);

for (const { query, moment, hasLanded } of [
  { query: "left", moment: "before the listener has the request", hasLanded: false },
  { query: "left-landed", moment: "after the listener granted it", hasLanded: true },
]) {
  test(
    `a kill ${moment} frees the older role in the killed process's name, once, and the agent reads it once`,
    inRow(async () => {
      const listener = standInListener();
      const killed = await killedWhileAsking(query, listener, { held: "architect", hasLanded });

      const next = await startProcess(`${query}-next`);
      expect(listener.claims).toEqual([softClaim("reviewer", SESSION)]);
      expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
      expect(listener.releases).toEqual([{ role: "architect", process: killed.process }]);
      expect(next.told("architect")).toEqual([MOVED]);

      listener.lapsed.add(killed.process);
      await next.nextPass();
      expect(listener.processes.get("reviewer")).toBe(listener.lastAsker);
      expect(listener.lastAsker).not.toBe(killed.process);
      expect(listener.releases).toHaveLength(1);
      expect(next.told("architect")).toEqual([MOVED]);
      await killed.end();
    })
  );
}

test(
  "a role refused after a kill leaves the older one held, and claimed again once the killed process lapses",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("stays", listener, { held: "architect" });
    listener.holders.set("reviewer", OTHER);

    const next = await startProcess("stays-next");
    expect(listener.claims).toEqual([softClaim("reviewer", SESSION), softClaim("architect")]);
    expect(next.told("architect")).toEqual([]);

    listener.lapsed.add(killed.process);
    await next.nextPass();
    expect(listener.holders.get("architect")).toBe(SESSION);
    expect(listener.processes.get("architect")).toBe(listener.lastAsker);
    expect(listener.lastAsker).not.toBe(killed.process);
    expect(listener.releases).toEqual([]);
    await killed.end();
  })
);

test(
  "a kill while the older role is given back leaves it for the next process, which gives it back",
  inRow(async () => {
    const listener = standInListener();
    const first = await startProcess("giving-first");
    await first.setRole("architect");
    const killed = await killedWhileGivingBack(listener, () => first.setRole("reviewer"));

    const next = await startProcess("giving-next");
    expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
    expect(listener.releases).toEqual([{ role: "architect", process: killed.process }]);
    expect(next.told("architect")).toEqual([MOVED]);
    await killed.end();
  })
);

test(
  "a role lost to another session while the older one is given back leaves the older one held",
  inRow(async () => {
    const listener = standInListener();
    const first = await startProcess("lost-first");
    await first.setRole("architect");
    const killed = await killedWhileGivingBack(listener, () => first.setRole("reviewer"));
    listener.holders.set("reviewer", OTHER);

    await startProcess("lost-next");
    expect(listener.claims).toEqual([softClaim("reviewer", SESSION), softClaim("architect")]);
    expect(listener.holders.get("architect")).toBe(SESSION);
    expect(listener.releases).toEqual([]);
    await killed.end();
  })
);

test(
  "a second kill while the older role is given back leaves it for the third process",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("twice", listener, { held: "architect" });
    const second = await killedWhileGivingBack(listener, () => startProcess("twice-second"));
    expect(second.process).not.toBe(killed.process);

    const third = await startProcess("twice-third");
    expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
    expect(listener.releases).toEqual([{ role: "architect", process: killed.process }]);
    expect(third.told("architect")).toEqual([MOVED]);
    await second.end();
    await killed.end();
  })
);

for (const { by, query } of [
  { by: "this process", query: "same" },
  { by: "the next process", query: "other" },
]) {
  test(
    `a release that the listener did not take is made by the next pass of ${by}`,
    inRow(async () => {
      const listener = standInListener();
      const killed = await killedWhileAsking(`fails-${query}`, listener, { held: "architect" });
      listener.beforeRelease = unanswered;
      const next = await startProcess(`fails-${query}-next`);
      listener.lapsed.add(listener.lastAsker);
      const giving = query === "same" ? next : await startProcess(`fails-${query}-third`);
      expect(listener.processes.get("reviewer")).toBe(listener.lastAsker);
      expect(listener.holders.get("architect")).toBe(SESSION);

      listener.beforeRelease = () => undefined;
      await giving.nextPass();
      expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
      expect(listener.releases).toEqual([{ role: "architect", process: killed.process }]);
      await killed.end();
    })
  );
}

test(
  "each role that a move left and the listener did not take back is given back by the next process",
  inRow(async () => {
    const listener = standInListener();
    const killed = await startProcess("owed-killed");
    await killed.setRole("architect");
    listener.beforeRelease = unanswered;
    await killed.setRole("reviewer");
    await killed.setRole("librarian");
    const process = listener.lastAsker;
    expect(listener.holders.size).toBe(3);

    listener.beforeRelease = () => undefined;
    const next = await startProcess("owed-next");
    expect([...listener.holders]).toEqual([["librarian", SESSION]]);
    expect(listener.releases).toEqual([
      { role: "architect", process },
      { role: "reviewer", process },
    ]);
    expect(next.told("librarian")).toEqual([]);
  })
);

test(
  "a role that a second process took back before its own kill is given back once that process lapses",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("back", listener, { held: "architect" });
    listener.lapsed.add(killed.process);
    listener.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
    await startProcess("back-second");
    const second = listener.lastAsker;
    expect(listener.processes.get("architect")).toBe(second);

    listener.before = () => undefined;
    const third = await startProcess("back-third");
    expect(listener.holders.get("reviewer")).toBe(SESSION);
    expect(listener.processes.get("architect")).toBe(second);
    listener.lapsed.add(second);
    await third.nextPass();
    expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
    await killed.end();
  })
);

test(
  "a role that another live process of the session holds is given back only once that process lapses",
  inRow(async () => {
    const listener = standInListener();
    const other = await startProcess("two-first");
    await other.setRole("architect");
    const holding = listener.lastAsker;
    const here = await startProcess("two-second");
    const moved = await here.setRole("reviewer");
    expect(moved.details).toEqual({ role: "reviewer", released: "architect" });
    await here.nextPass();
    expect(listener.processes.get("architect")).toBe(holding);
    expect(listener.releases).toEqual([]);

    listener.lapsed.add(holding);
    await here.nextPass();
    expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
    expect(listener.releases).toEqual([{ role: "architect", process: listener.lastAsker }]);
  })
);

test(
  "a role to give back that another session has taken since stays with that session",
  inRow(async () => {
    const listener = standInListener();
    const other = await startProcess("since-first");
    await other.setRole("architect");
    const here = await startProcess("since-second");
    await here.setRole("reviewer");
    listener.holders.set("architect", OTHER);
    listener.claims.length = 0;

    await here.nextPass();
    await here.nextPass();
    expect(listener.claims).toEqual([]);
    expect(listener.releases).toEqual([]);
    expect(listener.holders.get("architect")).toBe(OTHER);
  })
);

test(
  "a role that the listener refused the session is not named as released by the next move",
  inRow(async () => {
    const listener = standInListener();
    const other = await startProcess("never-first");
    await other.setRole("architect");
    listener.holders.set("architect", OTHER);
    const here = await startProcess("never-second");

    expect((await here.setRole("reviewer")).details).toEqual({ role: "reviewer" });
    expect(listener.holders.get("architect")).toBe(OTHER);
  })
);

test(
  "a role that the killed process got is the one that the next move leaves",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("got", listener, { held: "architect", hasLanded: true });
    const next = await startProcess("got-next");
    const moved = await next.setRole("librarian");
    expect(moved.details).toEqual({ role: "librarian", released: "reviewer" });

    listener.lapsed.add(killed.process);
    await next.nextPass();
    expect([...listener.holders]).toEqual([["librarian", SESSION]]);
    await killed.end();
  })
);

test(
  "a role that a third process of the session got meanwhile ends the older one that this process took back",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("meanwhile", listener, { held: "architect" });
    listener.lapsed.add(killed.process);
    listener.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
    const here = await startProcess("meanwhile-next");
    expect(listener.processes.get("architect")).toBe(listener.lastAsker);

    listener.before = () => undefined;
    listener.holders.set("reviewer", SESSION);
    listener.processes.set("reviewer", "a third process");
    await here.nextPass();
    expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
    expect(listener.releases).toEqual([{ role: "architect", process: listener.lastAsker }]);
    await killed.end();
  })
);

test(
  "a third role asked for after a kill gives back both the asked and the older one",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("third", listener, {
      held: "architect",
      hasLanded: true,
    });
    listener.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
    const next = await startProcess("third-next");
    listener.before = () => undefined;

    const moved = await next.setRole("librarian");
    expect(moved.details).toEqual({ role: "librarian", released: "architect" });
    expect(listener.releases).toEqual([]);
    listener.lapsed.add(killed.process);
    await next.nextPass();
    expect([...listener.holders]).toEqual([["librarian", SESSION]]);
    await killed.end();
  })
);

test(
  "the held role asked for again just before a kill stays held, and the agent reads nothing",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("again", listener, {
      held: "architect",
      asked: "architect",
    });
    const next = await startProcess("again-next");
    listener.lapsed.add(killed.process);
    await next.nextPass();
    expect([...listener.holders]).toEqual([["architect", SESSION]]);
    expect(listener.releases).toEqual([]);
    expect(next.told("architect")).toEqual([]);
    await killed.end();
  })
);

test(
  "a /resume into a session killed while it asked gives back its older role and the one of the session left",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("resumed", listener, { held: "architect" });
    const host = await startProcess("resumed-host", { session: ELSEWHERE });
    await host.setRole("operator");
    const own = listener.lastAsker;

    await host.moveTo("resume", SESSION);
    expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
    expect(listener.releases).toContainEqual({ role: "architect", process: killed.process });
    expect(listener.releases).toContainEqual({ role: "operator", process: own });
    await killed.end();
  })
);

test(
  "the launch role asked for again just before a kill is claimed as at every start, though another session took it",
  inRow(async () => {
    process.env.ENVOY_SESSION_ROLE = "operator";
    process.env.ENVOY_SESSION_ROLE_SESSION = SESSION;
    const listener = standInListener();
    const killed = await killedWhileAsking("launch", listener, { asked: "operator" });
    listener.holders.set("operator", OTHER);

    const next = await startProcess("launch-next");
    expect(listener.holders.get("operator")).toBe(SESSION);
    expect(next.told("operator")).toEqual([]);
    await killed.end();
  })
);

test(
  "a role asked for just before a kill that the launch gives to another session is not claimed, and is handed back if the killed process got it",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("launch-other", listener, {
      held: "architect",
      asked: "operator",
      hasLanded: true,
    });
    process.env.ENVOY_SESSION_ROLE = "operator";
    process.env.ENVOY_SESSION_ROLE_SESSION = OTHER;

    const next = await startProcess("launch-other-next");
    expect(listener.claims).toEqual([softClaim("architect")]);
    expect(next.told("operator")).toEqual([
      `This session asked for the role operator just before Envoy's plugin stopped, and does not have it: the launch gives it to ${OTHER}.`,
    ]);

    listener.lapsed.add(killed.process);
    await next.nextPass();
    expect([...listener.holders]).toEqual([["architect", SESSION]]);
    expect(next.told("operator")).toHaveLength(1);
    await killed.end();
  })
);

for (const { query, what, begin } of [
  {
    query: "left-claim",
    what: "a claim that waits for its save",
    begin: (host: Awaited<ReturnType<typeof startProcess>>): Promise<unknown> =>
      host.setRole("librarian"),
  },
  {
    query: "left-pass",
    what: "a pass that hands a role back",
    begin: (
      host: Awaited<ReturnType<typeof startProcess>>,
      listener: Listener,
      hold: () => Promise<void>
    ): Promise<unknown> => {
      listener.beforeRelease = hold;
      return host.moveTo("resume", ELSEWHERE);
    },
  },
]) {
  test(
    `${what} in another session, and ends after its deadline and a /resume, leaves the role asked for before a kill to the next pass`,
    inRow(async () => {
      const listener = standInListener();
      const passDeadline = holdPassDeadline();
      const killed = await killedWhileAsking(query, listener, { held: "architect" });
      listener.lapsed.add(killed.process);
      const held = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      const hold = (): Promise<void> => {
        held.resolve();
        return release.promise;
      };
      const host = await startProcess(`${query}-host`, {
        session: FIRST,
        onSave: (saved) => (lastRoleNote(saved)?.asked?.role === "librarian" ? hold() : undefined),
      });
      await host.setRole("operator");
      const begun = begin(host, listener, hold);
      await settled(`${what} to wait`, held.promise);
      listener.beforeRelease = () => undefined;
      passDeadline();
      await settled(`${what} to be given up`, begun);

      listener.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
      await host.moveTo("resume", SESSION);
      expect(listener.processes.get("architect")).toBe(listener.lastAsker);
      release.resolve();
      await settle();

      listener.before = () => undefined;
      await host.moveTo("resume", SESSION);
      expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
      await killed.end();
    })
  );
}

test(
  "a role that another process got is not recorded in the session that a /new opens while the older role is handed back",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("left-new", listener, { held: "architect" });
    listener.lapsed.add(killed.process);
    listener.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
    const here = await startProcess("left-new-next");
    listener.before = () => undefined;
    listener.holders.set("reviewer", SESSION);
    listener.processes.set("reviewer", "a third process");

    const giving = await killedWhileGivingBack(listener, () => here.nextPass());
    const opening = here.moveTo("new", ELSEWHERE);
    await settle();
    await giving.end();
    await settled("the new session to open", opening);
    expect(here.lastRecord(ELSEWHERE)).toBeUndefined();
    await killed.end();
  })
);

test(
  "a role that Legion gave stays, also after a fork, and the same role again is no move",
  inRow(async () => {
    const listener = standInListener();
    const worker = await startProcess("legion");
    await claimEnvoyRole(SESSION, "implementer", worker.context);
    await worker.moveTo("fork", ELSEWHERE);
    listener.claims.length = 0;
    listener.releases.length = 0;

    const refused = await worker.setRole("reviewer");
    expect(refused.isError).toBe(true);
    expect(refused.content[0]?.text).toBe(
      "Legion gave this agent the role implementer, and it stays"
    );
    expect(listener.claims).toEqual([]);
    expect(listener.releases).toEqual([]);
    expect([...listener.holders]).toEqual([["implementer", ELSEWHERE]]);

    expect((await worker.setRole("implementer")).details).toEqual({ role: "implementer" });
    expect([...listener.holders]).toEqual([["implementer", ELSEWHERE]]);
  })
);

for (const { query, moment, recorded, kill } of [
  {
    query: "legion-granted",
    moment: "before the session file names Legion's role",
    recorded: "architect",
    kill: (listener: Listener, claims: () => Promise<unknown>) =>
      killedInClaim(listener, claims, { hasLanded: true }),
  },
  {
    query: "legion-giving",
    moment: "after that and before the older role is given back",
    recorded: "reviewer",
    kill: killedWhileGivingBack,
  },
]) {
  test(
    `a kill during Legion's claim, ${moment}, leaves the next process with Legion's role alone`,
    inRow(async () => {
      const listener = standInListener();
      const worker = await startProcess(query);
      await worker.setRole("architect");
      const killed = await kill(listener, () =>
        claimEnvoyRole(SESSION, "reviewer", worker.context)
      );
      expect(worker.lastRecord()).toMatchObject({ role: recorded });

      const next = await startProcess(`${query}-next`);
      expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
      expect(listener.releases).toEqual([{ role: "architect", process: killed.process }]);
      expect(next.told("architect")).toEqual([MOVED]);

      await claimEnvoyRole(SESSION, "reviewer", next.context);
      expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
      expect(listener.processes.get("reviewer")).not.toBe(killed.process);
      expect(listener.releases).toHaveLength(1);
      await killed.end();
    })
  );
}

test(
  "a claim of Legion that the listener refused leaves the older role, and the next process asks for that role alone",
  inRow(async () => {
    const listener = standInListener();
    const worker = await startProcess("legion-refused");
    await worker.setRole("architect");
    listener.before = ({ role }) => (role === "reviewer" ? heldBy(role, OTHER) : undefined);
    await expect(claimEnvoyRole(SESSION, "reviewer", worker.context)).rejects.toThrow(OTHER);
    listener.before = () => undefined;
    expect([...listener.holders]).toEqual([["architect", SESSION]]);
    expect(worker.lastNote()).toMatchObject({ asked: null, left: [] });

    listener.claims.length = 0;
    await startProcess("legion-refused-next");
    expect(listener.claims).toEqual([softClaim("architect")]);
    expect(listener.releases).toEqual([]);
  })
);

test(
  "Legion's claim gives back the role that a killed process asked for, in a session with no other role",
  inRow(async () => {
    const listener = standInListener();
    const killed = await killedWhileAsking("legion-third", listener, { hasLanded: true });
    listener.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
    const next = await startProcess("legion-third-next");
    listener.before = () => undefined;

    await claimEnvoyRole(SESSION, "implementer", next.context);
    listener.lapsed.add(killed.process);
    await next.nextPass();
    expect([...listener.holders]).toEqual([["implementer", SESSION]]);
    await killed.end();
  })
);

test(
  "Legion's claim in a session that has no role to leave writes no note",
  inRow(async () => {
    const listener = standInListener();
    const worker = await startProcess("legion-alone");
    await claimEnvoyRole(SESSION, "reviewer", worker.context);
    expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
    expect(worker.lastNote()).toBeUndefined();
  })
);

test(
  "a process that holds a role leaves the role that another process asks for alone",
  inRow(async () => {
    const listener = standInListener();
    const holding = await startProcess("holding");
    await holding.setRole("architect");
    const other = await killedWhileAsking("other", listener);

    await holding.nextPass();
    expect(listener.claims.map(({ role }) => role)).not.toContain("reviewer");
    await other.end();
  })
);

test(
  "a role that the listener refused is not claimed by the next process",
  inRow(async () => {
    const listener = standInListener();
    const first = await startProcess("refused");
    listener.before = ({ role }) => heldBy(role, OTHER);
    expect((await first.setRole("reviewer")).isError).toBe(true);
    listener.before = () => undefined;
    listener.claims.length = 0;

    await startProcess("refused-next");
    expect(listener.claims).toEqual([]);
  })
);

test(
  "the session file has the role that the agent asks for before the listener does",
  inRow(async () => {
    const listener = standInListener();
    let saved: readonly unknown[] = [];
    const asking = await startProcess("saved", {
      onSave: (transcript) => {
        saved = transcript;
      },
    });
    await asking.setRole("architect");
    let savedAtClaim: readonly unknown[] = [];
    listener.before = () => {
      savedAtClaim = saved;
    };
    await asking.setRole("reviewer");
    expect(savedAtClaim).toContainEqual(
      expect.objectContaining({
        customType: ROLE_ASKED_ENTRY,
        data: expect.objectContaining({
          asked: {
            role: "reviewer",
            since: expect.any(Number),
            leaves: { role: "architect", session_id: SESSION, left_by: listener.lastAsker },
          },
          session_id: SESSION,
        }),
      })
    );
  })
);

test(
  "a role is not asked for while the session file does not save that the agent asks for it",
  inRow(async () => {
    const listener = standInListener();
    let isFull = false;
    const asking = await startProcess("unsaved", {
      onSave: () => {
        if (isFull) throw new Error("no space left on device");
      },
    });
    isFull = true;
    const answer = await asking.setRole("reviewer");
    isFull = false;
    expect(answer.isError).toBe(true);
    expect(listener.claims).toEqual([]);
  })
);

test(
  "a role whose claim got no answer is handed back by the next pass, and the older one stays",
  inRow(async () => {
    const listener = standInListener();
    const asking = await startProcess("lost");
    await asking.setRole("architect");
    const process = await asksWithoutAnswer(asking, listener);
    expect([...listener.holders.keys()]).toEqual(["architect", "reviewer"]);

    await asking.nextPass();
    expect([...listener.holders]).toEqual([["architect", SESSION]]);
    expect(listener.releases).toEqual([{ role: "reviewer", process }]);
    expect(listener.claims).toEqual([]);
    expect(asking.told("reviewer")).toEqual([]);
  })
);

test(
  "a role whose claim got no answer is handed back at each pass until no claim of it can arrive",
  inRow(async () => {
    const listener = standInListener();
    const asking = await startProcess("late");
    await asking.setRole("architect");
    const before = Date.now();
    const process = await asksWithoutAnswer(asking, listener, false);
    const note = asking.lastNote();
    const until = note?.left[0]?.until;
    if (note === undefined || until === undefined) {
      throw new Error("no role with an end is to be handed back");
    }
    expect(until).toBeGreaterThanOrEqual(before + LATE_ROLE_CLAIM_MS);
    expect(until).toBeLessThanOrEqual(Date.now() + LATE_ROLE_CLAIM_MS);

    await asking.nextPass();
    listener.holders.set("reviewer", SESSION);
    listener.processes.set("reviewer", process);
    await asking.nextPass();
    expect([...listener.holders]).toEqual([["architect", SESSION]]);

    const left = note.left.map((role) => ({ ...role, until: Date.now() - 1 }));
    asking.saveNote({ ...note, left });
    await asking.nextPass();
    expect(asking.lastNote()?.left).toEqual([]);
    const ended = listener.releases.length;
    await asking.nextPass();
    expect(listener.releases).toHaveLength(ended);
  })
);

for (const { query, having, older } of [
  { query: "lost-kill", having: "with another role", older: ["architect"] },
  { query: "lost-kill-alone", having: "with no other role", older: [] },
]) {
  test(
    `a role whose claim got no answer before a kill is handed back by the next process, in a session ${having}`,
    inRow(async () => {
      const listener = standInListener();
      listener.hasRow = true;
      const killed = await startProcess(query);
      for (const role of older) await killed.setRole(role);
      const process = await asksWithoutAnswer(killed, listener);

      const next = await startProcess(`${query}-next`);
      expect([...listener.holders.keys()]).toEqual(older);
      expect(listener.releases).toEqual([{ role: "reviewer", process }]);
      listener.holders.set("reviewer", SESSION);
      listener.processes.set("reviewer", process);
      await next.nextPass();
      expect([...listener.holders.keys()]).toEqual(older);
      expect(listener.claims.map(({ role }) => role)).not.toContain("reviewer");
      expect(next.told("reviewer")).toEqual([]);
    })
  );
}

test(
  "a role whose claim got no answer is still handed back after a second claim of it that reached nothing",
  inRow(async () => {
    const listener = standInListener();
    const asking = await startProcess("unreached");
    await asking.setRole("architect");
    await asksWithoutAnswer(asking, listener);
    listener.before = noConnection;
    expect((await asking.setRole("reviewer")).isError).toBe(true);
    listener.before = () => undefined;

    await asking.nextPass();
    expect([...listener.holders]).toEqual([["architect", SESSION]]);
  })
);

test(
  "a role that the agent gets on a second claim is not handed back for the first, which got no answer",
  inRow(async () => {
    const listener = standInListener();
    const asking = await startProcess("second");
    await asking.setRole("architect");
    const process = await asksWithoutAnswer(asking, listener);
    const moved = await asking.setRole("reviewer");
    expect(moved.details).toEqual({ role: "reviewer", released: "architect" });

    await asking.nextPass();
    expect([...listener.holders]).toEqual([["reviewer", SESSION]]);
    expect(listener.releases).toEqual([{ role: "architect", process }]);
  })
);

test(
  "a claim that its deadline cut off and that ends after the next request leaves that request to the next process, which hands its role back",
  inRow(async () => {
    const listener = standInListener();
    const passDeadline = holdPassDeadline();
    const asking = await startProcess("cut-off");
    await asking.setRole("architect");
    const late = await claimPastDeadline(asking, listener, "reviewer", passDeadline);
    const dying = killedInClaim(listener, () => asking.setRole("librarian"), {
      asked: "librarian",
      hasLanded: true,
    });
    await askSaved(asking, "librarian");
    late.land();
    late.end();
    const killed = await dying;

    await startProcess("cut-off-next");
    expect(listener.claims[0]).toEqual(softClaim("librarian", SESSION));
    expect([...listener.holders]).toEqual([["librarian", SESSION]]);
    await killed.end();
  })
);

test(
  "a role whose claim its deadline cut off is handed back at each pass, also once the session has the role that it asked for next",
  inRow(async () => {
    const listener = standInListener();
    const passDeadline = holdPassDeadline();
    const asking = await startProcess("cut-off-lives");
    await asking.setRole("architect");
    const late = await claimPastDeadline(asking, listener, "reviewer", passDeadline);
    listener.before = () => undefined;
    const moving = asking.setRole("librarian");
    await askSaved(asking, "librarian");
    late.end();
    expect((await moving).details).toEqual({ role: "librarian", released: "architect" });
    expect(asking.lastNote()).toMatchObject({ asked: null, left: [{ role: "reviewer" }] });

    await asking.nextPass();
    late.land();
    await asking.nextPass();
    expect([...listener.holders]).toEqual([["librarian", SESSION]]);
  })
);
