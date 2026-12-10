import { expect, test } from "bun:test";
import { legacyAgentSubject, roleToken } from "@legion/contracts";
import {
  HEARTBEAT_RETRY_MAX_MS,
  HEARTBEAT_RETRY_MIN_MS,
} from "@legion/envoy-client/envoy-settings";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  bootEntries,
  type Context,
  createPi,
  type Handler,
  registered,
} from "../test/entries-test-support";

const { entries, paneDirectory } = bootEntries("legion-role-claim");

test("keeps a Legion role claimant fresh regardless of extension initialization order", async () => {
  const { envoyExtension, legionExtension } = entries();
  const handlers = new Map<string, Handler[]>();
  const intervals: (() => void)[] = [];
  // The extra heartbeat call a failed pass arms on the host's managed timer, as the host would
  // hold it: recorded rather than run, so a test runs it when it means to.
  const retries: { readonly callback: () => void | Promise<void>; readonly delayMs: number }[] = [];
  // The warning the pane shows when a heartbeat pass fails, which also names the retry it armed.
  const heartbeatOutage = Promise.withResolvers<string>();
  const registrations: { readonly session_id: string; readonly topics: readonly string[] }[] = [];
  const heartbeatRegistration = Promise.withResolvers<void>();
  // The registration the role claim refreshes right after it takes the role: the claim runs at
  // the session's first turn, and nothing of the host awaits it.
  const roleClaimed = Promise.withResolvers<void>();
  const tree = "REPO-42";
  const sessionID = "ses_legion_root";
  const role = roleToken("omp", tree, "architect");
  const bootToken = fixtureSecret("boot");
  const registrationSecret = fixtureSecret("reg");
  process.env.ENVOY_NATS_URL = "nats://nats-under-test:4222";
  process.env.ENVOY_URL = "http://envoy.test";
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  process.env.LEGION_BOOT_TOKEN = bootToken;
  process.env.LEGION_STATE_DIR = paneDirectory("state");
  process.env.LEGION_TREE = tree;
  process.env.LEGION_ROLE = "architect";
  process.env.LEGION_ISSUE = tree;
  globalThis.fetch = (async (input, init) => {
    const url = new URL(input.toString());
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: role,
        tree,
        issue: tree,
        role: "architect",
        generation: 3,
        secret: registrationSecret,
      });
    }
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname === "/v1/interests/subscribe") {
      const body = JSON.parse(init?.body?.toString() ?? "{}") as {
        readonly session_id: string;
        readonly topics: readonly string[];
      };
      registrations.push(body);
      if (registrations.length === 2) roleClaimed.resolve();
      if (registrations.length === 3) heartbeatRegistration.resolve();
      return Response.json({
        session_id: body.session_id,
        machine_id: "test",
        dir: "/tmp",
        topics: body.topics,
        // A session receives only what its own consumer holds (INFRA-771), so every
        // registration asks the listener for one, and one answered without it is refused.
        delivery: consumerDelivery(body.session_id, { streamID: "legion-role-claim-stream" }),
      });
    }
    return Response.json({ session_id: sessionID, machine_id: "test", dir: "/tmp", topics: [] });
  }) as typeof fetch;
  // Both entries register on one host: one map of handlers and one list of active tools.
  const activeTools = ["read", "task", "wait"];
  const envoyPi = createPi(handlers, activeTools);
  const legionPi = createPi(handlers, activeTools);
  const context: Context = {
    cwd: paneDirectory("workspace"),
    sessionManager: {
      getSessionId: () => sessionID,
      getSessionFile: () => "/tmp/legion-root.jsonl",
      ensureOnDisk: async () => undefined,
      getEntries: () => [],
    },
    setInterval: (callback) => intervals.push(callback),
    setTimeout: (callback, delayMs) => retries.push({ callback, delayMs }),
    ui: {
      notify: (message) => {
        if (message.includes("registry heartbeat failed")) heartbeatOutage.resolve(message);
      },
      onTerminalInput: () => () => undefined,
      getEditorText: () => "",
    },
  };

  // Legion initializes before Envoy — the opposite of load order in the
  // manifest — to prove claimEnvoyRole's bridge waits rather than binding to
  // a claim function that was never set.
  legionExtension(legionPi as never);
  await envoyExtension(envoyPi as never);
  const sessionStart = handlers.get("session_start")?.[0];
  if (sessionStart === undefined) {
    throw new Error("Legion lifecycle handlers were not registered");
  }
  await sessionStart({}, context);

  // The boot is over and the name is not taken (INFRA-1573): the claim runs at the session's
  // first turn, so nothing has reached the listener yet and the only managed intervals are the
  // stall watch's sweep every Legion session arms, and the session activity report every claimed
  // session sends on change (INFRA-945).
  expect(registrations).toHaveLength(0);
  expect(intervals).toHaveLength(2);

  // The first turn: `legion.ts` answers `agent_start` by telling the claim session its turn has
  // started, and the claim runs behind that signal, awaited by nothing of the host.
  const agentStart = handlers.get("agent_start")?.[0];
  if (agentStart === undefined) throw new Error("Legion's agent_start handler was not registered");
  await agentStart({}, context);
  await roleClaimed.promise;

  // Three managed intervals now: the two the boot armed, and the role claimant's own heartbeat,
  // armed by the claim. The heartbeat is the one this test drives.
  expect(intervals).toHaveLength(3);
  // Establishing the role claimant registers before the role is applied, then
  // refreshes it after the claim.
  expect(registrations).toHaveLength(2);
  intervals[2]?.();
  await heartbeatRegistration.promise;
  expect(registrations).toHaveLength(3);
  expect(registrations[2]).toMatchObject({
    session_id: sessionID,
    topics: [legacyAgentSubject(sessionID)],
  });
  // The heartbeat pass reads the role back, which this listener stub answers with no record, so
  // the pass fails: the pane arms the one extra call a failed heartbeat buys on the host's
  // managed timer, at the shared draw, and says so — rather than throwing for want of one.
  expect(await heartbeatOutage.promise).toContain("retrying once in");
  expect(retries).toHaveLength(1);
  expect(retries[0]?.delayMs).toBeGreaterThanOrEqual(HEARTBEAT_RETRY_MIN_MS);
  expect(retries[0]?.delayMs).toBeLessThanOrEqual(HEARTBEAT_RETRY_MAX_MS);
  // What that call then does is pi-envoy's to pin (`envoy.test.ts`, "a registration that times
  // out is retried once inside forty seconds"); here it is enough that the pane armed it on the
  // host rather than throwing inside the heartbeat.
});
