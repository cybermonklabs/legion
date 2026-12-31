import { describe, expect, test } from "bun:test";
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { claimEnvoyRole, subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  onPassClock,
  onTestClock,
  rowLogSink,
  rowSessionShutdown,
  rowShutdown,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  inRow,
  natsState,
  originalFetch,
  response,
  responseWithRegistration,
  rowFetch,
  standInFetch,
} from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();
restoreEnvironment(["ENVOY_INBOUND", "ENVOY_AGENT_SOCKET"]);

const directory = temporaryDirectory("beside");
const OFF = "inbound messages are off for this session: ENVOY_INBOUND is off";
const SESSION = "ses_beside";
const ROLE = "legion-omp-repo-1-implementer";

/**
 * A listener where the program beside the agent registers the session after `unregistered` claims. Each claim before
 * that is refused with `status`.
 */
function listenerOfProgram({ unregistered = 0, status = 404 } = {}) {
  const requests: string[] = [];
  let early = unregistered;
  let holder: string | undefined;
  globalThis.fetch = standInFetch(async (input, init) => {
    if (init?.unix !== undefined) return originalFetch(input, init);
    const { pathname } = new URL(input.toString());
    requests.push(`${init?.method ?? "GET"} ${pathname}`);
    const body = JSON.parse(init?.body?.toString() ?? "{}");
    if (pathname === "/v1/roles/set") {
      if (early > 0) {
        early -= 1;
        return Response.json({ error: "session is not registered" }, { status });
      }
      holder = body.client_instance_id;
      return response({
        session_id: body.session_id,
        machine_id: "test",
        dir: "/tmp",
        topics: [`notifications.role.${body.role}`],
      });
    }
    if (pathname === `/v1/roles/${ROLE}`) {
      return holder === undefined
        ? Response.json({ error: "no live holder" }, { status: 404 })
        : response({ role: ROLE, holder: SESSION, last_seen: 1, client_instance_id: holder });
    }
    return responseWithRegistration(input, init, {});
  });
  return requests;
}

/** Envoy's program at its socket: it answers each request in turn with the next of `answers`. */
function programAt(name: string, answers: readonly Response[] = []) {
  const socket = path.join(directory, `${name}.sock`);
  process.env.ENVOY_INBOUND = "off";
  process.env.ENVOY_AGENT_SOCKET = socket;
  const asked: string[] = [];
  const left = [...answers];
  const serve = () => {
    const server = Bun.serve({
      unix: socket,
      fetch: async (request) => {
        const { pathname, search } = new URL(request.url);
        asked.push(`${request.method} ${pathname}${search} ${await request.text()}`.trim());
        return (
          left.shift() ??
          Response.json({ code: "failed", error: "no answer is left" }, { status: 500 })
        );
      },
    });
    rowShutdown(async () => {
      await server.stop(true);
      rmSync(socket, { force: true });
    });
  };
  return { asked, serve };
}

const writes = (requests: readonly string[]): readonly string[] =>
  requests.filter((request) => !request.startsWith("GET "));

async function startAgent(
  label: string,
  requests: readonly string[],
  manager: Partial<SessionContext["sessionManager"]> = {}
) {
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?beside-${label}`);
  const fixture = createPi();
  await envoyExtension(fixture.pi);
  const heartbeats: (() => void)[] = [];
  const told: string[] = [];
  const base = sessionContext(SESSION);
  const context: SessionContext = {
    ...base,
    sessionManager: { ...base.sessionManager, getBranch: () => [...fixture.entries], ...manager },
    setInterval: (callback: () => void) => heartbeats.push(callback),
    ui: { ...base.ui, notify: (message: string) => told.push(message) },
  };
  await fixture.handlers.get("session_start")?.({}, context);
  told.length = 0;
  const run = async (name: string, parameters: Record<string, unknown> = {}) => {
    const tool = fixture.tools.find((each) => each.name === name);
    if (tool === undefined) throw new Error(`${name} was not registered`);
    return await tool.execute("", parameters, undefined, undefined, context);
  };
  const tick = (): void => {
    if (heartbeats.length === 0) throw new Error("the session has no heartbeat");
    for (const beat of heartbeats) beat();
  };
  const heartbeat = async (): Promise<void> => {
    const seen = requests.length;
    tick();
    await until(
      "the heartbeat's request or its notice",
      () => requests.length > seen || told.length > 0
    );
    await settle();
  };
  return {
    context,
    fixture,
    heartbeat,
    run,
    tick,
    told,
    stop: rowSessionShutdown(fixture, context),
  };
}

describe("beside Envoy's own program", () => {
  test(
    "Legion's claim gives the role and opens nothing that receives",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      const requests = listenerOfProgram();
      const agent = await startAgent("claim", requests);

      await claimEnvoyRole(SESSION, ROLE, agent.context);
      expect(writes(requests)).toEqual(["POST /v1/roles/set"]);

      requests.length = 0;
      await agent.heartbeat();
      expect(agent.told).toEqual([]);
      expect(requests).toEqual([`GET /v1/roles/${ROLE}`]);

      requests.length = 0;
      await agent.stop();
      expect(requests).toEqual(["POST /v1/interests/unsubscribe"]);
      expect(natsState.connects).toEqual([]);
    })
  );

  test(
    "envoy_role_set gives the role, and the heartbeat after it checks it",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      const requests = listenerOfProgram();
      const agent = await startAgent("role-set", requests);

      expect((await agent.run("envoy_role_set", { role: ROLE })).isError).toBeUndefined();
      await agent.heartbeat();
      expect(agent.told).toEqual([]);
      expect(requests).toEqual(["POST /v1/roles/set", `GET /v1/roles/${ROLE}`]);
      expect(natsState.connects).toEqual([]);
    })
  );

  test(
    "Legion's claim waits until the program has registered the session",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      const requests = listenerOfProgram({ unregistered: 3 });
      const agent = await startAgent("early", requests);
      const logged: string[] = [];
      rowLogSink((entry) => logged.push(entry.message));

      await onTestClock(
        () => claimEnvoyRole(SESSION, ROLE, agent.context),
        () => writes(requests).length > 0
      );
      expect(writes(requests)).toEqual(Array(4).fill("POST /v1/roles/set"));
      expect(logged.filter((line) => line.includes("has not registered"))).toHaveLength(1);
    })
  );

  // If this regresses, the daemon sees a ready worker whose role nobody holds, for as long as the agent runs.
  test(
    "Legion's claim ends with the refusal once the program has not registered the session in 310 seconds",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      const requests = listenerOfProgram({ unregistered: Infinity });
      const agent = await startAgent("never", requests);

      const waited = await onPassClock(async (clock) => {
        const began = clock.now();
        const ended = claimEnvoyRole(SESSION, ROLE, agent.context).catch((error: unknown) => error);
        const refusal = await clock.stepping("the end of the claim", ended, 400_000, 1_000);
        expect(refusal).toMatchObject({ details: { status: 404 } });
        return clock.now() - began;
      });
      // The pause grows to at most 15 seconds, so the last claim comes within that time after the limit.
      expect(waited).toBeWithin(310_000, 326_000);
      expect(writes(requests).length).toBeWithin(20, 55);
    })
  );

  test(
    "Legion's claim waits for no other refusal than that of a session without a registration",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      const requests = listenerOfProgram({ unregistered: Infinity, status: 403 });
      const agent = await startAgent("refused", requests);

      const refusal = await claimEnvoyRole(SESSION, ROLE, agent.context).catch(
        (error: unknown) => error
      );
      expect(refusal).toMatchObject({ details: { status: 403 } });
      expect(writes(requests)).toEqual(["POST /v1/roles/set"]);
    })
  );

  test(
    "a session that stops while its claim waits for the program claims nothing",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      const requests = listenerOfProgram({ unregistered: Infinity });
      const agent = await startAgent("early-stop", requests);

      const refused = claimEnvoyRole(SESSION, ROLE, agent.context).catch((error: unknown) => error);
      await until("the first claim", () => writes(requests).length > 0);
      await agent.stop();
      requests.length = 0;
      expect(await refused).toBeInstanceOf(RoleClaimStoppingError);
      expect(requests).toEqual([]);
    })
  );

  test(
    "a value that is no choice refuses the claim as every fault does",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "of";
      const requests = listenerOfProgram();
      const agent = await startAgent("fault", requests);

      await expect(claimEnvoyRole(SESSION, ROLE, agent.context)).rejects.toThrow(
        "inbound messages are off for this session: ENVOY_INBOUND is neither nats, listener nor off"
      );
      expect(requests).toEqual([]);
      expect(natsState.connects).toEqual([]);
    })
  );

  test(
    "a pass that hangs at the role is no lost registration",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      const requests = listenerOfProgram();
      const agent = await startAgent("hang", requests);
      await claimEnvoyRole(SESSION, ROLE, agent.context);
      const release = Promise.withResolvers<void>();
      const reading = Promise.withResolvers<void>();
      const listener = rowFetch();
      globalThis.fetch = standInFetch(async (input, init) => {
        reading.resolve();
        await release.promise;
        return listener(input, init);
      });

      agent.tick();
      await reading.promise;
      agent.tick();
      await settle();
      expect(agent.told).toEqual([]);
      expect(agent.fixture.messages).toEqual([]);
      release.resolve();
      await settle();
    })
  );

  test(
    "the topics and the inbox are asked of the program",
    inRow(async () => {
      const requests = listenerOfProgram();
      const message = {
        id: "m-1",
        at: "2026-12-30T05:01:12Z",
        from: "agent:ses_other",
        topic: `notifications.agent.${SESSION}`,
        text: "Use main.",
        state: "saved",
      };
      const program = programAt("tools", [
        Response.json({
          added: ["notifications.team.infra.all"],
          already: ["notifications.team.legion.all"],
          refused: [
            {
              topic: "notifications.github.example.private.pr.7",
              reason: "repository_not_in_project",
            },
          ],
          warnings: ["one warning"],
          registration_error: "not connected to Envoy: this holds from the next connection",
        }),
        Response.json({
          removed: ["notifications.team.infra.all"],
          kept: [],
          registration_error: "not connected to Envoy: this holds from the next connection",
        }),
        Response.json({ removed: [], kept: [`notifications.agent.${SESSION}`] }),
        Response.json({ messages: [message] }),
      ]);
      program.serve();
      const agent = await startAgent("tools", requests);

      const subscribed = await agent.run("envoy_subscribe", {
        topics: ["team.infra.all", "team.legion.all", "notifications.github.example.private.pr.7"],
      });
      expect(subscribed.isError).toBeUndefined();
      expect(subscribed.details).toEqual({
        added: ["notifications.team.infra.all"],
        already: ["notifications.team.legion.all"],
        refused: ["notifications.github.example.private.pr.7"],
        warnings: ["one warning"],
        registrationError: "not connected to Envoy: this holds from the next connection",
      });
      const left = await agent.run("envoy_unsubscribe", { topics: ["team.infra.all"] });
      expect(left.content[0]?.text).toContain("Not registered yet: not connected to Envoy");
      expect(left.details).toEqual({
        removed: ["notifications.team.infra.all"],
        registrationError: "not connected to Envoy: this holds from the next connection",
      });
      const all = await agent.run("envoy_unsubscribe");
      expect(all.details).toEqual({ removed: [], kept: [`notifications.agent.${SESSION}`] });
      // To the program no topics are all topics, and the tool names none.
      const none = await agent.run("envoy_unsubscribe", { topics: [] });
      expect(none.details).toEqual({ removed: [] });
      const inbox = await agent.run("envoy_inbox");
      expect(JSON.parse(inbox.content[0]?.text ?? "")).toEqual([message]);

      expect(program.asked).toEqual([
        'POST /subscribe {"topics":["notifications.team.infra.all","notifications.team.legion.all","notifications.github.example.private.pr.7"]}',
        'POST /unsubscribe {"topics":["notifications.team.infra.all"]}',
        "POST /unsubscribe {}",
        "GET /inbox?limit=50",
      ]);
      expect(writes(requests)).toEqual([]);
      expect(natsState.connects).toEqual([]);
    })
  );

  test(
    "the program's refusal is the tool's answer",
    inRow(async () => {
      const requests = listenerOfProgram();
      const program = programAt("refusal", [
        Response.json({ code: "invalid", error: '"a..b" is not a topic' }, { status: 400 }),
      ]);
      program.serve();
      const agent = await startAgent("refusal", requests);
      const refused = await agent.run("envoy_subscribe", { topics: ["team.infra.all"] });
      expect(refused.isError).toBe(true);
      expect(refused.content[0]?.text).toBe('"a..b" is not a topic');
    })
  );

  test(
    "a program that starts again is asked again, and one that stays away is named",
    inRow(async () => {
      const requests = listenerOfProgram();
      const program = programAt("away", [Response.json({ messages: [] })]);
      const agent = await startAgent("away", requests);
      let tries = 0;
      const listener = rowFetch();
      globalThis.fetch = standInFetch((input, init) => {
        tries += 1;
        return listener(input, init);
      });
      const inbox = agent.run("envoy_inbox");
      await until("a try without the socket", () => tries > 0);
      await settle();
      program.serve();
      expect((await inbox).isError).toBeUndefined();
      expect(tries).toBeGreaterThan(1);
      expect(program.asked).toEqual(["GET /inbox?limit=50"]);

      tries = 0;
      globalThis.fetch = standInFetch(async () => {
        tries += 1;
        throw new TypeError("no socket");
      });
      await onPassClock(async (clock) => {
        const silent = await clock.stepping("the answer", agent.run("envoy_inbox"), 11_000, 250);
        expect(silent.isError).toBe(true);
        expect(silent.content[0]?.text).toBe("Envoy's program does not answer: no socket");
      });
      expect(tries).toBe(40);
    })
  );

  test(
    "without the program's socket the topics and the inbox are refused",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      const requests = listenerOfProgram();
      const agent = await startAgent("no-socket", requests);
      for (const [tool, parameters] of [
        ["envoy_subscribe", { topics: ["team.infra.all"] }],
        ["envoy_unsubscribe", {}],
        ["envoy_inbox", {}],
      ] as const) {
        const refused = await agent.run(tool, parameters);
        expect([tool, refused.isError]).toEqual([tool, true]);
        expect(refused.content[0]?.text).toStartWith(OFF);
      }
      await claimEnvoyRole(SESSION, ROLE, agent.context);
      await expect(
        subscribeLegionNotice(SESSION, "notifications.dispatch.ACME", agent.context, ROLE)
      ).rejects.toThrow(OFF);
    })
  );

  test(
    "a task subagent subscribes to nothing, since the program writes to the main conversation",
    inRow(async () => {
      const requests = listenerOfProgram();
      const program = programAt("subagent");
      program.serve();
      const parentFile = path.join(directory, "parent.jsonl");
      const file = path.join(directory, "parent", "Scout.jsonl");
      mkdirSync(path.dirname(file), { recursive: true });
      for (const each of [parentFile, file]) writeFileSync(each, "");
      const agent = await startAgent("subagent", requests, { getSessionFile: () => file });
      const refused = await agent.run("envoy_subscribe", { topics: ["team.infra.all"] });
      expect(refused.isError).toBe(true);
      expect(refused.content[0]?.text).toStartWith(OFF);
      expect(program.asked).toEqual([]);
    })
  );

  test(
    "Legion's notice is followed by the program, and ends with the role",
    inRow(async () => {
      const notice = "notifications.dispatch.ACME";
      const requests = listenerOfProgram();
      const followed = { added: [notice], already: [], refused: [], warnings: [] };
      const program = programAt("notice", [
        Response.json(followed),
        Response.json({
          session: SESSION,
          topics: [
            { topic: notice, source: "both" },
            { topic: "notifications.team.infra.all", source: "both" },
          ],
        }),
        Response.json({ removed: ["notifications.team.infra.all"], kept: [] }),
        Response.json({ removed: [notice], kept: [] }),
      ]);
      program.serve();
      const agent = await startAgent("notice", requests);
      await claimEnvoyRole(SESSION, ROLE, agent.context);

      await subscribeLegionNotice(SESSION, notice, agent.context, ROLE);
      // The agent's own request leaves what Legion follows for the role.
      const all = await agent.run("envoy_unsubscribe");
      expect(all.details).toEqual({ removed: ["notifications.team.infra.all"], kept: [notice] });
      requests.length = 0;
      await claimEnvoyRole(SESSION, "legion-omp-repo-2-implementer", agent.context);
      await until("the end of the notice", () => program.asked.length === 4);
      expect(program.asked).toEqual([
        `POST /subscribe {"topics":["${notice}"]}`,
        "GET /session",
        'POST /unsubscribe {"topics":["notifications.team.infra.all"]}',
        `POST /unsubscribe {"topics":["${notice}"]}`,
      ]);
      // Only the earlier role goes back to the listener.
      expect(writes(requests)).toEqual(["POST /v1/roles/set", "POST /v1/interests/unsubscribe"]);
    })
  );

  test(
    "a notice that Envoy refuses is refused to Legion, with Envoy's reason",
    inRow(async () => {
      const notice = "notifications.dispatch.ACME";
      const requests = listenerOfProgram();
      const refused = [{ topic: notice, reason: "topic_not_in_project" }];
      programAt("notice-refused", [
        Response.json({ added: [], already: [], refused, warnings: [] }),
      ]).serve();
      const agent = await startAgent("notice-refused", requests);
      await claimEnvoyRole(SESSION, ROLE, agent.context);
      await expect(subscribeLegionNotice(SESSION, notice, agent.context, ROLE)).rejects.toThrow(
        "topic_not_in_project"
      );
    })
  );
});
