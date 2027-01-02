import { expect, test } from "bun:test";
import { lastCustomEntry } from "@legion/pi-shared/custom-entry";
import { claimEnvoyRole } from "@legion/pi-shared/role-claim-bridge";
import { settled, until } from "@legion/test-fixtures/wait";
import { lastRoleNote, type RoleAsked } from "../src/asked-role";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  holdPassDeadline,
  unansweredClaims,
  rowProbe,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow, natsState } from "../test/listener-stand-in";
import type { Refusal, RoleStore } from "../test/role-store";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

const SESSION = "ses_asked";
const OTHER = "ses_other";
const ELSEWHERE = "ses_elsewhere";
const FIRST = "ses_first";
const ROLE_ASKED_ENTRY = "envoy-role-asked";
const MOVED = "Now holding role: reviewer (released role architect)";
const PENDING =
  "The claim of role architect is pending: Envoy does not count the role as free yet. The session asks again by itself.";

interface Claim {
  readonly role: string;
  readonly soft: boolean;
  readonly previous: string | undefined;
}

const rowRoles = () => ({ unanswered: unansweredClaims(), roles: natsState.roles });

const claimsOf = ({ asks }: RoleStore): readonly Claim[] =>
  asks.map(({ role, soft, previous }) => ({ role, soft, previous }));

const taken = (holder: string): Refusal => ({ kind: "lost", holder });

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
  roles: RoleStore,
  asks: () => Promise<unknown>,
  { asked = "reviewer", hasLanded = false }: KillOptions = {}
) {
  const arrived = Promise.withResolvers<void>();
  const release = Promise.withResolvers<Refusal>();
  roles.before = () => {
    if (hasLanded) {
      roles.holders.set(asked, SESSION);
      roles.processes.set(asked, roles.lastAsker);
    }
    arrived.resolve();
    return release.promise;
  };
  const asking = asks().catch(() => undefined);
  await settled("the killed process's claim to reach Envoy", arrived.promise);
  roles.before = () => undefined;
  roles.asks.length = 0;
  return {
    process: roles.lastAsker,
    end: async () => {
      release.resolve(taken(OTHER));
      await settled("the killed process's claim to end", asking);
    },
  };
}

async function killedWhileAsking(query: string, roles: RoleStore, options: KillOptions = {}) {
  const { held, asked = "reviewer" } = options;
  const killed = await startProcess(`${query}-killed`);
  if (held !== undefined) await killed.setRole(held);
  return killedInClaim(roles, () => killed.setRole(asked), options);
}

async function killedWhileGivingBack(roles: RoleStore, gives: () => Promise<unknown>) {
  const arrived = Promise.withResolvers<void>();
  const release = Promise.withResolvers<"going-on">();
  roles.beforeRelease = () => {
    arrived.resolve();
    return release.promise;
  };
  const giving = gives();
  await settled("the killed process's release to reach Envoy", arrived.promise);
  roles.beforeRelease = () => undefined;
  roles.asks.length = 0;
  return {
    process: roles.lastAsker,
    end: async () => {
      release.resolve("going-on");
      await settled("the killed process's release to end", giving);
    },
  };
}

async function asksAndWaits(
  asking: Awaited<ReturnType<typeof startProcess>>,
  { roles, unanswered }: ReturnType<typeof rowRoles>,
  role = "reviewer"
) {
  const late = Promise.withResolvers<Refusal>();
  roles.before = () => {
    void unanswered();
    return late.promise;
  };
  const told = await asking.setRole(role);
  expect(told.isError).toBe(true);
  const process = roles.lastAsker;
  roles.before = () => undefined;
  roles.asks.length = 0;
  return {
    told,
    process,
    answer: async (refusal?: Refusal) => {
      late.resolve(refusal);
      await settle();
    },
  };
}

async function claimPastDeadline(
  asking: Awaited<ReturnType<typeof startProcess>>,
  { roles, unanswered }: ReturnType<typeof rowRoles>,
  role: string,
  passDeadline: () => void
) {
  const arrived = Promise.withResolvers<void>();
  const answer = Promise.withResolvers<void>();
  roles.before = async () => {
    arrived.resolve();
    await answer.promise;
    return unanswered();
  };
  const claiming = asking.setRole(role);
  await settled(`the claim of ${role} to reach Envoy`, arrived.promise);
  passDeadline();
  expect((await settled(`the claim of ${role} to be given up`, claiming)).isError).toBe(true);
  const process = roles.lastAsker;
  return {
    land: () => {
      roles.holders.set(role, SESSION);
      roles.processes.set(role, process);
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
    told: [`This session no longer holds role reviewer. Session ${OTHER} holds it now.`],
  },
]) {
  test(
    `a role asked for just before a kill is claimed softly by the next process, once, where it ${where}`,
    inRow(async () => {
      const { roles } = rowRoles();
      const killed = await killedWhileAsking(query, roles);
      if (holder !== undefined) roles.holders.set("reviewer", holder);

      const next = await startProcess(`${query}-next`);
      expect(claimsOf(roles)).toEqual([softClaim("reviewer", SESSION)]);
      expect(roles.holders.get("reviewer")).toBe(holder ?? SESSION);
      expect(next.told("reviewer")).toEqual(told);

      await next.nextPass();
      expect(claimsOf(roles)).toHaveLength(1);
      await killed.end();
    })
  );
}

test(
  "a role asked for just before a kill moves the next process off the older role once Envoy answers, and not before",
  inRow(async () => {
    const { roles, unanswered } = rowRoles();
    const killed = await killedWhileAsking("older", roles, { held: "architect" });
    roles.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);

    const next = await startProcess("older-next");
    expect(claimsOf(roles)[0]).toEqual(softClaim("reviewer", SESSION));
    expect(claimsOf(roles).at(-1)).toEqual(softClaim("architect"));
    expect([...roles.holders]).toEqual([["architect", SESSION]]);
    expect(roles.releases).toEqual([]);

    roles.before = () => undefined;
    await next.nextPass();
    expect(roles.holders.get("reviewer")).toBe(SESSION);
    roles.lapse(killed.process);
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
    expect(next.told("architect")).toEqual([PENDING, MOVED]);
    await killed.end();
  })
);

const GRANTED = "This session holds role reviewer.";

for (const { query, moment, hasLanded, told } of [
  { query: "left", moment: "before Envoy has the request", hasLanded: false, told: MOVED },
  { query: "left-landed", moment: "after Envoy granted it", hasLanded: true, told: GRANTED },
]) {
  test(
    `a kill ${moment} leaves the session with that role alone once the killed process lapses`,
    inRow(async () => {
      const { roles } = rowRoles();
      const killed = await killedWhileAsking(query, roles, { held: "architect", hasLanded });

      const next = await startProcess(`${query}-next`);
      expect(claimsOf(roles)[0]).toEqual(softClaim("reviewer", SESSION));

      roles.lapse(killed.process);
      await next.nextPass();
      expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
      expect(roles.processes.get("reviewer")).toBe(roles.lastAsker);
      expect(roles.lastAsker).not.toBe(killed.process);
      expect(next.told("").at(-1)).toBe(told);
      await killed.end();
    })
  );
}

test(
  "a role refused after a kill leaves the older one held, and claimed again once the killed process lapses",
  inRow(async () => {
    const { roles } = rowRoles();
    const killed = await killedWhileAsking("stays", roles, { held: "architect" });
    roles.holders.set("reviewer", OTHER);

    const next = await startProcess("stays-next");
    expect(claimsOf(roles)).toEqual([softClaim("reviewer", SESSION), softClaim("architect")]);
    expect(next.told("architect")).toEqual([PENDING]);

    roles.lapse(killed.process);
    await next.nextPass();
    expect(roles.holders.get("architect")).toBe(SESSION);
    expect(roles.processes.get("architect")).toBe(roles.lastAsker);
    expect(roles.lastAsker).not.toBe(killed.process);
    await killed.end();
  })
);

test(
  "a kill while the older role is given back leaves it for the next process, which gives it back",
  inRow(async () => {
    const { roles } = rowRoles();
    const first = await startProcess("giving-first");
    await first.setRole("architect");
    const killed = await killedWhileGivingBack(roles, () => first.setRole("reviewer"));

    const next = await startProcess("giving-next");
    roles.lapse(killed.process);
    await next.nextPass();
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
    expect(next.told("").at(-1)).toBe(GRANTED);
    await killed.end();
  })
);

test(
  "a role lost to another session while the older one is given back leaves the older one held",
  inRow(async () => {
    const { roles } = rowRoles();
    const first = await startProcess("lost-first");
    await first.setRole("architect");
    const killed = await killedWhileGivingBack(roles, () => first.setRole("reviewer"));
    roles.holders.set("reviewer", OTHER);

    await startProcess("lost-next");
    expect(claimsOf(roles)).toEqual([softClaim("reviewer", SESSION), softClaim("architect")]);
    roles.lapse(killed.process);
    expect(roles.holders.get("architect")).toBe(SESSION);
    await killed.end();
  })
);

test(
  "a second kill while the older role is given back leaves it for the third process",
  inRow(async () => {
    const { roles } = rowRoles();
    const killed = await killedWhileAsking("twice", roles, { held: "architect" });
    const second = await killedWhileGivingBack(roles, () => startProcess("twice-second"));
    expect(second.process).not.toBe(killed.process);

    const third = await startProcess("twice-third");
    roles.lapse(killed.process);
    roles.lapse(second.process);
    await third.nextPass();
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
    expect(third.told("").at(-1)).toBe(GRANTED);
    await second.end();
    await killed.end();
  })
);

test(
  "a role that Envoy did not take back is given back by the next pass",
  inRow(async () => {
    const { roles } = rowRoles();
    const here = await startProcess("fails");
    await here.setRole("architect");
    roles.beforeRelease = () => "going-on";
    await here.setRole("reviewer");
    expect([...roles.holders.keys()]).toEqual(["architect", "reviewer"]);

    roles.beforeRelease = () => undefined;
    await here.nextPass();
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
  })
);

test(
  "no role that a move left and Envoy did not take back is claimed by the next process",
  inRow(async () => {
    const { roles } = rowRoles();
    const killed = await startProcess("owed-killed");
    await killed.setRole("architect");
    roles.beforeRelease = () => "going-on";
    await killed.setRole("reviewer");
    await killed.setRole("librarian");
    const process = roles.lastAsker;
    expect(roles.holders.size).toBe(3);

    roles.beforeRelease = () => undefined;
    const next = await startProcess("owed-next");
    roles.lapse(process);
    await next.nextPass();
    expect([...roles.holders]).toEqual([["librarian", SESSION]]);
  })
);

test(
  "a role that a second process took back before its own kill is given back once that process lapses",
  inRow(async () => {
    const { roles, unanswered } = rowRoles();
    const killed = await killedWhileAsking("back", roles, { held: "architect" });
    roles.lapse(killed.process);
    roles.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
    await startProcess("back-second");
    const second = roles.lastAsker;
    expect(roles.processes.get("architect")).toBe(second);

    roles.before = () => undefined;
    const third = await startProcess("back-third");
    expect(roles.holders.get("reviewer")).toBe(SESSION);
    expect(roles.processes.get("architect")).toBe(second);
    roles.lapse(second);
    await third.nextPass();
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
    await killed.end();
  })
);

test(
  "a role that another live process of the session holds is given back only once that process lapses",
  inRow(async () => {
    const { roles } = rowRoles();
    const other = await startProcess("two-first");
    await other.setRole("architect");
    const holding = roles.lastAsker;
    const here = await startProcess("two-second");
    const moved = await here.setRole("reviewer");
    expect(moved.details).toEqual({ role: "reviewer", released: "architect" });
    await here.nextPass();
    expect(roles.processes.get("architect")).toBe(holding);
    expect(roles.releases).toEqual([]);

    roles.lapse(holding);
    await here.nextPass();
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
  })
);

test(
  "a role to give back that another session has taken since stays with that session",
  inRow(async () => {
    const { roles } = rowRoles();
    const other = await startProcess("since-first");
    await other.setRole("architect");
    const here = await startProcess("since-second");
    await here.setRole("reviewer");
    roles.holders.set("architect", OTHER);
    roles.asks.length = 0;

    await here.nextPass();
    await here.nextPass();
    expect(claimsOf(roles)).toEqual([]);
    expect(roles.releases).toEqual([]);
    expect(roles.holders.get("architect")).toBe(OTHER);
  })
);

test(
  "a role that Envoy refused the session is not named as released by the next move",
  inRow(async () => {
    const { roles } = rowRoles();
    const other = await startProcess("never-first");
    await other.setRole("architect");
    roles.holders.set("architect", OTHER);
    const here = await startProcess("never-second");

    expect((await here.setRole("reviewer")).details).toEqual({ role: "reviewer" });
    expect(roles.holders.get("architect")).toBe(OTHER);
  })
);

test(
  "a move right after a kill leaves the session neither the role that the killed process got nor its older one",
  inRow(async () => {
    const { roles } = rowRoles();
    const killed = await killedWhileAsking("got", roles, { held: "architect", hasLanded: true });
    const next = await startProcess("got-next");
    await next.setRole("librarian");

    roles.lapse(killed.process);
    await next.nextPass();
    expect([...roles.holders]).toEqual([["librarian", SESSION]]);
    await killed.end();
  })
);

test(
  "a role that a third process of the session got meanwhile replaces the older one once that process lapses",
  inRow(async () => {
    const { roles, unanswered } = rowRoles();
    const killed = await killedWhileAsking("meanwhile", roles, { held: "architect" });
    roles.lapse(killed.process);
    roles.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
    const here = await startProcess("meanwhile-next");
    expect(roles.processes.get("architect")).toBe(roles.lastAsker);

    roles.before = () => undefined;
    roles.holders.set("reviewer", SESSION);
    roles.processes.set("reviewer", "a third process");
    await here.nextPass();
    expect(roles.processes.get("architect")).toBe(roles.lastAsker);

    roles.lapse("a third process");
    await here.nextPass();
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
    await killed.end();
  })
);

test(
  "a third role asked for after a kill gives back both the asked and the older one",
  inRow(async () => {
    const { roles, unanswered } = rowRoles();
    const killed = await killedWhileAsking("third", roles, {
      held: "architect",
      hasLanded: true,
    });
    roles.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
    const next = await startProcess("third-next");
    roles.before = () => undefined;

    const moved = await next.setRole("librarian");
    expect(moved.details).toEqual({ role: "librarian", released: "architect" });
    expect(roles.releases).toEqual([]);
    roles.lapse(killed.process);
    await next.nextPass();
    expect([...roles.holders]).toEqual([["librarian", SESSION]]);
    await killed.end();
  })
);

test(
  "a /resume into a session killed while it asked gives back its older role and the one of the session left",
  inRow(async () => {
    const { roles } = rowRoles();
    const killed = await killedWhileAsking("resumed", roles, { held: "architect" });
    const host = await startProcess("resumed-host", { session: ELSEWHERE });
    await host.setRole("operator");
    const own = roles.lastAsker;

    await host.moveTo("resume", SESSION);
    roles.lapse(killed.process);
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
    expect(roles.releases).toContainEqual(
      expect.objectContaining({ role: "operator", process: own })
    );
    await killed.end();
  })
);

test(
  "the launch role asked for just before a kill is claimed as at every start, though another session took it",
  inRow(async () => {
    const { roles } = rowRoles();
    const killed = await killedWhileAsking("launch", roles, { asked: "operator" });
    process.env.ENVOY_SESSION_ROLE = "operator";
    process.env.ENVOY_SESSION_ROLE_SESSION = SESSION;
    roles.holders.set("operator", OTHER);

    const next = await startProcess("launch-next");
    expect(roles.holders.get("operator")).toBe(SESSION);
    expect(next.told("operator")).toEqual([]);
    await killed.end();
  })
);

test(
  "a role asked for just before a kill that the launch gives to another session is not claimed, and is handed back if the killed process got it",
  inRow(async () => {
    const { roles } = rowRoles();
    const killed = await killedWhileAsking("launch-other", roles, {
      held: "architect",
      asked: "operator",
      hasLanded: true,
    });
    process.env.ENVOY_SESSION_ROLE = "operator";
    process.env.ENVOY_SESSION_ROLE_SESSION = OTHER;

    const next = await startProcess("launch-other-next");
    expect(claimsOf(roles)).toEqual([softClaim("architect")]);
    expect(next.told("operator")).toEqual([
      `This session asked for the role operator just before Envoy's plugin stopped, and does not have it: the launch gives it to ${OTHER}.`,
    ]);

    roles.lapse(killed.process);
    await next.nextPass();
    expect([...roles.holders]).toEqual([["architect", SESSION]]);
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
      roles: RoleStore,
      hold: () => Promise<void>
    ): Promise<unknown> => {
      roles.beforeRelease = hold;
      return host.moveTo("resume", ELSEWHERE);
    },
  },
]) {
  test(
    `${what} in another session, and ends after its deadline and a /resume, leaves the role asked for before a kill to the next pass`,
    inRow(async () => {
      const { roles, unanswered } = rowRoles();
      const passDeadline = holdPassDeadline();
      const killed = await killedWhileAsking(query, roles, { held: "architect" });
      roles.lapse(killed.process);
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
      const begun = begin(host, roles, hold);
      await settled(`${what} to wait`, held.promise);
      roles.beforeRelease = () => undefined;
      passDeadline();
      await settled(`${what} to be given up`, begun);

      roles.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
      await host.moveTo("resume", SESSION);
      expect(roles.processes.get("architect")).toBe(roles.lastAsker);
      release.resolve();
      await settle();

      roles.before = () => undefined;
      await host.moveTo("resume", SESSION);
      expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
      await killed.end();
    })
  );
}

test(
  "a role that a pass got is not recorded in the session that a /new opens while the older role is handed back",
  inRow(async () => {
    const { roles, unanswered } = rowRoles();
    const killed = await killedWhileAsking("left-new", roles, { held: "architect" });
    roles.lapse(killed.process);
    roles.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
    const here = await startProcess("left-new-next");
    roles.before = () => undefined;

    const giving = await killedWhileGivingBack(roles, () => here.nextPass());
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
    const { roles } = rowRoles();
    const worker = await startProcess("legion");
    await claimEnvoyRole(SESSION, "implementer", worker.context);
    await worker.moveTo("fork", ELSEWHERE);
    roles.asks.length = 0;
    roles.releases.length = 0;

    const refused = await worker.setRole("reviewer");
    expect(refused.isError).toBe(true);
    expect(refused.content[0]?.text).toBe(
      "Legion gave this agent the role implementer, and it stays"
    );
    expect(claimsOf(roles)).toEqual([]);
    expect(roles.releases).toEqual([]);
    expect([...roles.holders]).toEqual([["implementer", ELSEWHERE]]);

    expect((await worker.setRole("implementer")).details).toEqual({ role: "implementer" });
    expect([...roles.holders]).toEqual([["implementer", ELSEWHERE]]);
  })
);

for (const { query, moment, recorded, kill } of [
  {
    query: "legion-granted",
    moment: "before the session file names Legion's role",
    recorded: "architect",
    kill: (roles: RoleStore, claims: () => Promise<unknown>) =>
      killedInClaim(roles, claims, { hasLanded: true }),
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
      const { roles } = rowRoles();
      const worker = await startProcess(query);
      await worker.setRole("architect");
      const killed = await kill(roles, () => claimEnvoyRole(SESSION, "reviewer", worker.context));
      expect(worker.lastRecord()).toMatchObject({ role: recorded });

      const next = await startProcess(`${query}-next`);
      await claimEnvoyRole(SESSION, "reviewer", next.context);
      roles.lapse(killed.process);
      await next.nextPass();
      expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
      expect(roles.processes.get("reviewer")).not.toBe(killed.process);
      await killed.end();
    })
  );
}

test(
  "a claim of Legion that Envoy refused leaves the older role, and the next process asks for that role alone",
  inRow(async () => {
    const { roles } = rowRoles();
    const worker = await startProcess("legion-refused");
    await worker.setRole("architect");
    roles.holders.set("reviewer", OTHER);
    roles.before = ({ role }) => (role === "reviewer" ? taken(OTHER) : undefined);
    await expect(claimEnvoyRole(SESSION, "reviewer", worker.context)).rejects.toThrow(OTHER);
    roles.before = () => undefined;
    expect(roles.holders.get("architect")).toBe(SESSION);
    expect(worker.lastNote()).toMatchObject({ asked: null, left: [] });

    roles.asks.length = 0;
    await startProcess("legion-refused-next");
    expect(claimsOf(roles)).toEqual([softClaim("architect")]);
  })
);

test(
  "Legion's claim gives back the role that a killed process asked for, in a session with no other role",
  inRow(async () => {
    const { roles, unanswered } = rowRoles();
    const killed = await killedWhileAsking("legion-third", roles, { hasLanded: true });
    roles.before = ({ role }) => (role === "reviewer" ? unanswered() : undefined);
    const next = await startProcess("legion-third-next");
    roles.before = () => undefined;

    await claimEnvoyRole(SESSION, "implementer", next.context);
    roles.lapse(killed.process);
    await next.nextPass();
    expect([...roles.holders]).toEqual([["implementer", SESSION]]);
    await killed.end();
  })
);

test(
  "Legion's claim in a session that has no role to leave writes no note",
  inRow(async () => {
    const { roles } = rowRoles();
    const worker = await startProcess("legion-alone");
    await claimEnvoyRole(SESSION, "reviewer", worker.context);
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
    expect(worker.lastNote()).toBeUndefined();
  })
);

test(
  "a process that holds a role leaves the role that another process asks for alone",
  inRow(async () => {
    const { roles } = rowRoles();
    const holding = await startProcess("holding");
    await holding.setRole("architect");
    const other = await killedWhileAsking("other", roles);

    await holding.nextPass();
    expect(claimsOf(roles).map(({ role }) => role)).not.toContain("reviewer");
    await other.end();
  })
);

test(
  "a role that Envoy refused is not claimed by the next process",
  inRow(async () => {
    const { roles } = rowRoles();
    const first = await startProcess("refused");
    roles.before = ({ role }) => taken(OTHER);
    expect((await first.setRole("reviewer")).isError).toBe(true);
    roles.before = () => undefined;
    roles.asks.length = 0;

    await startProcess("refused-next");
    expect(claimsOf(roles)).toEqual([]);
  })
);

test(
  "the session file has the role that the agent asks for before Envoy does",
  inRow(async () => {
    const { roles } = rowRoles();
    let saved: readonly unknown[] = [];
    const asking = await startProcess("saved", {
      onSave: (transcript) => {
        saved = transcript;
      },
    });
    await asking.setRole("architect");
    let savedAtClaim: readonly unknown[] = [];
    roles.before = () => {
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
            leaves: { role: "architect", session_id: SESSION, left_by: roles.lastAsker },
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
    const { roles } = rowRoles();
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
    expect(claimsOf(roles)).toEqual([]);
  })
);

const isSettled = (asking: Awaited<ReturnType<typeof startProcess>>) =>
  until(
    "the noted request to be closed",
    rowProbe(() => asking.lastNote()?.asked === null && asking.lastNote()?.left.length === 0)
  );

test(
  "a role that Envoy grants after the tool stopped waiting replaces the older one, which is released once",
  inRow(async () => {
    const row = rowRoles();
    const { roles } = row;
    const asking = await startProcess("late-grant");
    await asking.setRole("architect");
    const late = await asksAndWaits(asking, row);
    expect(late.told.content).toEqual([
      {
        type: "text",
        text: expect.stringContaining(
          "Envoy has not said yet whether this session holds role reviewer; until it does, this session keeps role architect"
        ),
      },
    ]);
    await asking.nextPass();
    expect([...roles.holders]).toEqual([["architect", SESSION]]);
    expect(claimsOf(roles)).toEqual([]);

    await late.answer();
    await isSettled(asking);
    await asking.nextPass();
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
    expect(roles.releases).toEqual([
      { role: "architect", session: SESSION, process: late.process },
    ]);
    expect(asking.told("reviewer")).toEqual([GRANTED]);
    expect(asking.lastRecord()).toMatchObject({ role: "reviewer" });
  })
);

test(
  "a role that Envoy refuses after the tool stopped waiting leaves the older one held, at that pass and the next",
  inRow(async () => {
    const row = rowRoles();
    const { roles } = row;
    const asking = await startProcess("late-refusal");
    await asking.setRole("architect");
    const late = await asksAndWaits(asking, row);
    roles.holders.set("reviewer", OTHER);

    await late.answer(taken(OTHER));
    await isSettled(asking);
    await asking.nextPass();
    expect(roles.holders.get("architect")).toBe(SESSION);
    expect(roles.holders.get("reviewer")).toBe(OTHER);
    expect(roles.releases.map(({ role }) => role)).not.toContain("architect");
    expect(claimsOf(roles)).toEqual([]);
    expect(asking.lastRecord()).toMatchObject({ role: "architect" });
    expect(asking.told("reviewer")).toEqual([
      `This session no longer holds role reviewer. Session ${OTHER} holds it now.`,
    ]);
  })
);

for (const { query, newest, when } of [
  { query: "late-again", newest: "architect", when: "after" },
  { query: "late-third", newest: "librarian", when: "after" },
  { query: "late-third-during", newest: "librarian", when: "during" },
] as const) {
  test(
    `a role that Envoy grants ${when} the agent's next request, for ${newest}, does not take that one away`,
    inRow(async () => {
      const row = rowRoles();
      const { roles } = row;
      const asking = await startProcess(query);
      await asking.setRole("architect");
      const late = await asksAndWaits(asking, row);
      if (when === "during") roles.before = () => late.answer().then(() => undefined);
      expect((await asking.setRole(newest)).details).toMatchObject({ role: newest });
      await late.answer();
      await isSettled(asking);
      await asking.nextPass();
      expect([...roles.holders]).toEqual([[newest, SESSION]]);
      expect(asking.lastRecord()).toMatchObject({ role: newest });
    })
  );
}

test(
  "of two roles that Envoy grants after the tool stopped waiting, the session keeps the one that it asked for last",
  inRow(async () => {
    const row = rowRoles();
    const { roles } = row;
    const asking = await startProcess("late-two");
    await asking.setRole("architect");
    const earlier = await asksAndWaits(asking, row);
    const newest = await asksAndWaits(asking, row, "librarian");
    await earlier.answer();
    await asking.nextPass();
    expect([...roles.holders]).toEqual([["architect", SESSION]]);

    await newest.answer();
    await isSettled(asking);
    expect([...roles.holders]).toEqual([["librarian", SESSION]]);
  })
);

test(
  "a role asked for twice without an answer in time replaces the older one once Envoy grants it",
  inRow(async () => {
    const row = rowRoles();
    const { roles } = row;
    const asking = await startProcess("late-twice");
    await asking.setRole("architect");
    await asksAndWaits(asking, row);
    const second = await asksAndWaits(asking, row);
    await asking.nextPass();
    await second.answer();
    await isSettled(asking);
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
  })
);

test(
  "a role that the agent gets on a second claim stays, though the first got no answer in time",
  inRow(async () => {
    const row = rowRoles();
    const { roles } = row;
    const asking = await startProcess("second");
    await asking.setRole("architect");
    const late = await asksAndWaits(asking, row);
    const moved = await asking.setRole("reviewer");
    expect(moved.details).toEqual({ role: "reviewer", released: "architect" });

    await late.answer();
    await asking.nextPass();
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
  })
);

for (const { query, having, older } of [
  { query: "late-kill", having: "with another role", older: ["architect"] },
  { query: "late-kill-alone", having: "with no other role", older: [] },
]) {
  test(
    `a role that Envoy had not answered for before a kill is the one that the next process ends with, in a session ${having}`,
    inRow(async () => {
      const row = rowRoles();
      const { roles } = row;
      const killed = await startProcess(query);
      for (const role of older) await killed.setRole(role);
      const { process } = await asksAndWaits(killed, row);

      const next = await startProcess(`${query}-next`);
      expect(claimsOf(roles)[0]).toEqual(softClaim("reviewer", SESSION));
      roles.lapse(process);
      await next.nextPass();
      expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
      expect(next.lastNote()).toMatchObject({ asked: null, left: [] });
      expect(next.lastRecord()).toMatchObject({ role: "reviewer" });
    })
  );
}

test(
  "a role that Envoy had not answered for when the session was left is claimed once the session is open again",
  inRow(async () => {
    const row = rowRoles();
    const { roles } = row;
    const asking = await startProcess("late-left");
    await asking.setRole("architect");
    await asksAndWaits(asking, row);
    await asking.moveTo("new", "ses_asked_meanwhile");
    await asking.moveTo("resume", SESSION);
    expect(claimsOf(roles)).toContainEqual(softClaim("reviewer", SESSION));
    await isSettled(asking);
    expect([...roles.holders]).toEqual([["reviewer", SESSION]]);
  })
);

test(
  "a claim that its deadline cut off and that ends after the next request leaves that request to the next process",
  inRow(async () => {
    const row = rowRoles();
    const { roles } = row;
    const passDeadline = holdPassDeadline();
    const asking = await startProcess("cut-off");
    await asking.setRole("architect");
    const late = await claimPastDeadline(asking, row, "reviewer", passDeadline);
    const dying = killedInClaim(roles, () => asking.setRole("librarian"), {
      asked: "librarian",
      hasLanded: true,
    });
    await askSaved(asking, "librarian");
    late.land();
    late.end();
    const killed = await dying;

    const next = await startProcess("cut-off-next");
    expect(claimsOf(roles)[0]).toEqual(softClaim("librarian", SESSION));
    roles.lapse(killed.process);
    await next.nextPass();
    expect([...roles.holders]).toEqual([["librarian", SESSION]]);
    await killed.end();
  })
);

test(
  "a role whose claim its deadline cut off is handed back by the pass after the session has the role that it asked for next",
  inRow(async () => {
    const row = rowRoles();
    const { roles } = row;
    const passDeadline = holdPassDeadline();
    const asking = await startProcess("cut-off-lives");
    await asking.setRole("architect");
    const late = await claimPastDeadline(asking, row, "reviewer", passDeadline);
    roles.before = () => undefined;
    const moving = asking.setRole("librarian");
    await askSaved(asking, "librarian");
    late.end();
    expect((await moving).details).toEqual({ role: "librarian", released: "architect" });
    await asking.nextPass();
    expect(roles.releases.map(({ role }) => role)).toContain("reviewer");
    expect(asking.lastNote()).toMatchObject({ asked: null, left: [] });
    expect([...roles.holders]).toEqual([["librarian", SESSION]]);
  })
);
