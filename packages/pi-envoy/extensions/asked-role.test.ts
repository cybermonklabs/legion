import { expect, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  sessionContext,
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
const ROLE_ASKED_ENTRY = "envoy-role-asked";

interface Claim {
  readonly role: string;
  readonly soft: boolean;
  readonly previous: string | undefined;
}

interface Listener {
  readonly claims: Claim[];
  readonly holders: Map<string, string>;
  before: (claim: Claim) => unknown;
}

const heldBy = (role: string, holder: string): Response =>
  Response.json({ error: `role ${role} is held by ${holder}`, role, holder }, { status: 409 });

function standInListener(): Listener {
  const listener: Listener = { claims: [], holders: new Map(), before: () => undefined };
  globalThis.fetch = standInFetch(async (input, init) => {
    const { pathname } = new URL(input.toString());
    if (pathname === `/v1/interests/${SESSION}`) return response({ error: "nats: key not found" });
    if (pathname !== "/v1/roles/set") return responseWithRegistration(input, init, {});
    const body = JSON.parse(String(init?.body));
    const claim: Claim = {
      role: body.role,
      soft: body.soft === true,
      previous: body.previous_session_id,
    };
    listener.claims.push(claim);
    const answer = await listener.before(claim);
    if (answer instanceof Response) return answer;
    const holder = listener.holders.get(claim.role);
    if (claim.soft && holder !== undefined && holder !== body.session_id) {
      return heldBy(claim.role, holder);
    }
    listener.holders.set(claim.role, body.session_id);
    return claimGranted(body.session_id, claim.role);
  });
  return listener;
}

async function startProcess(query: string, onSave?: (saved: readonly unknown[]) => void) {
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?asked-role-${query}`);
  const fixture = createPi();
  await envoyExtension(fixture.pi);
  const base = sessionContext(SESSION);
  const transcript = (): readonly unknown[] => [...base.sessionManager.getEntries()];
  const context: SessionContext = {
    ...base,
    isIdle: () => true,
    hasPendingMessages: () => false,
    sessionManager: {
      ...base.sessionManager,
      getBranch: transcript,
      ...(onSave === undefined ? {} : { flushSyncThenConfirm: async () => onSave(transcript()) }),
    },
  };
  await fixture.handlers.get("session_start")?.({}, context);
  const setRole = fixture.tools.find((tool) => tool.name === "envoy_role_set");
  if (setRole === undefined) throw new Error("envoy_role_set was not registered");
  return {
    fixture,
    setRole: (role: string) => setRole.execute("", { role }),
    nextPass: async () => {
      await fixture.handlers.get("session_switch")?.({ reason: "resume" }, context);
    },
  };
}

async function killedWhileAsking(query: string, listener: Listener, held?: string) {
  const killed = await startProcess(`${query}-killed`);
  if (held !== undefined) await killed.setRole(held);
  const arrived = Promise.withResolvers<void>();
  const release = Promise.withResolvers<Response>();
  listener.before = () => {
    arrived.resolve();
    return release.promise;
  };
  const asking = killed.setRole("reviewer");
  await settled("the killed process's claim to reach the listener", arrived.promise);
  listener.before = () => undefined;
  listener.claims.length = 0;
  return {
    end: async () => {
      release.resolve(heldBy("reviewer", OTHER));
      await settled("the killed process's claim to end", asking);
    },
  };
}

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
      expect(next.fixture.messages.filter((message) => message.includes("reviewer"))).toEqual(told);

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
    const killed = await killedWhileAsking("older", listener, "architect");
    listener.before = ({ role }) =>
      role === "reviewer"
        ? Response.json({ error: "the claims cannot be read" }, { status: 500 })
        : undefined;

    const next = await startProcess("older-next");
    expect(listener.claims[0]).toEqual(softClaim("architect"));
    expect(listener.claims.at(-1)).toEqual(softClaim("reviewer", SESSION));
    expect(listener.holders.get("reviewer")).toBeUndefined();

    listener.before = () => undefined;
    await next.nextPass();
    expect(listener.holders.get("reviewer")).toBe(SESSION);
    await killed.end();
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
    const asking = await startProcess("saved", (transcript) => {
      saved = transcript;
    });
    let savedAtClaim: readonly unknown[] = [];
    listener.before = () => {
      savedAtClaim = saved;
    };
    await asking.setRole("reviewer");
    expect(savedAtClaim).toContainEqual(
      expect.objectContaining({
        customType: ROLE_ASKED_ENTRY,
        data: expect.objectContaining({
          asked: { role: "reviewer", since: expect.any(Number) },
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
    const asking = await startProcess("unsaved", () => {
      if (isFull) throw new Error("no space left on device");
    });
    isFull = true;
    const answer = await asking.setRole("reviewer");
    isFull = false;
    expect(answer.isError).toBe(true);
    expect(listener.claims).toEqual([]);
  })
);
