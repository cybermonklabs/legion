import { describe, expect, test } from "bun:test";
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { claimEnvoyRole, subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { ROLE_ASKED_ENTRY } from "../src/asked-role";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  onPassClock,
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
  responseWithRegistration,
  rowFetch,
  standInFetch,
} from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();
restoreEnvironment(["ENVOY_INBOUND", "ENVOY_AGENT_SOCKET", "ENVOY_ROLE_TOPICS"]);

const directory = temporaryDirectory("beside");
const OFF = "inbound messages are off for this session: ENVOY_INBOUND is off";
const SESSION = "ses_beside";
const ROLE = "legion-omp-repo-1-implementer";

/** The listener. Beside Envoy's program the extension asks it nothing. */
function listenerOfProgram() {
  const requests: string[] = [];
  globalThis.fetch = standInFetch(async (input, init) => {
    if (init?.unix !== undefined) return originalFetch(input, init);
    requests.push(`${init?.method ?? "GET"} ${new URL(input.toString()).pathname}`);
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

async function startAgent(label: string, manager: Partial<SessionContext["sessionManager"]> = {}) {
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
  const toldAtStart = told.splice(0);
  const run = async (name: string, parameters: Record<string, unknown> = {}) => {
    const tool = fixture.tools.find((each) => each.name === name);
    if (tool === undefined) throw new Error(`${name} was not registered`);
    return await tool.execute("", parameters, undefined, undefined, context);
  };
  const tick = (): void => {
    if (heartbeats.length === 0) throw new Error("the session has no heartbeat");
    for (const beat of heartbeats) beat();
  };
  return {
    context,
    fixture,
    run,
    tick,
    told,
    toldAtStart,
    stop: rowSessionShutdown(fixture, context),
  };
}

describe("beside Envoy's own program", () => {
  // If this regresses, two processes claim one role under two names, and each takes it from the other.
  test(
    "Legion's role is known here, and claimed, checked and given back by the program alone",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ [ROLE]: ["notifications.team.infra.all"] });
      const requests = listenerOfProgram();
      const agent = await startAgent("claim");
      // A second line would say that the session is not registered, which is the program's to do.
      expect(agent.toldAtStart).toEqual([
        expect.stringContaining(
          "ENVOY_INBOUND is off: Envoy's program beside the agent receives them"
        ),
      ]);

      await claimEnvoyRole(SESSION, ROLE, agent.context);
      agent.tick();
      await settle();
      await claimEnvoyRole(SESSION, "legion-omp-repo-2-implementer", agent.context);
      agent.tick();
      await settle();
      expect(agent.told).toEqual([]);
      // A note of a role that is still asked for would send this process to the listener at a later start.
      expect(agent.fixture.entries).not.toContainEqual(
        expect.objectContaining({ customType: ROLE_ASKED_ENTRY })
      );
      await agent.stop();
      // It may read what the session follows.
      expect(requests.filter((request) => request !== `GET /v1/interests/${SESSION}`)).toEqual([]);
      expect(natsState.connects).toEqual([]);
    })
  );

  test(
    "envoy_role_set asks the program for the role, and its refusal is the tool's answer",
    inRow(async () => {
      const requests = listenerOfProgram();
      const program = programAt("role-set", [
        Response.json({ role: ROLE, warnings: ["the holder before this one is still live"] }),
        Response.json({ code: "role_fixed", error: "Legion gave the role" }, { status: 409 }),
      ]);
      program.serve();
      const agent = await startAgent("role-set");

      const taken = await agent.run("envoy_role_set", { role: ROLE });
      expect(taken.isError).toBeUndefined();
      expect(taken.content[0]?.text).toBe(
        `Now holding role: ${ROLE}\nListener warning: the holder before this one is still live`
      );
      const refused = await agent.run("envoy_role_set", { role: "infra-lead" });
      expect(refused.isError).toBe(true);
      expect(refused.content[0]?.text).toBe("Legion gave the role");
      expect(program.asked).toEqual([
        `POST /role {"role":"${ROLE}"}`,
        'POST /role {"role":"infra-lead"}',
      ]);
      expect(requests).toEqual([]);
    })
  );

  test(
    "a value that is no choice refuses the claim as every fault does",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "of";
      const requests = listenerOfProgram();
      const agent = await startAgent("fault");

      await expect(claimEnvoyRole(SESSION, ROLE, agent.context)).rejects.toThrow(
        "inbound messages are off for this session: ENVOY_INBOUND is neither nats, listener nor off"
      );
      expect(requests).toEqual([]);
      expect(natsState.connects).toEqual([]);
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
      // The program saved the second topic, and Envoy does not have it yet.
      const saved = [
        { topic: `notifications.agent.${SESSION}`, source: "registry" },
        { topic: "notifications.team.infra.all", source: "live" },
      ];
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
        Response.json({ session: SESSION, topics: saved, refused: [], registration_error: "away" }),
        Response.json({ messages: [message] }),
      ]);
      program.serve();
      const agent = await startAgent("tools");

      const subscribed = await agent.run("envoy_subscribe", {
        topics: ["team.infra.all", "team.legion.all", "notifications.github.example.private.pr.7"],
      });
      expect(subscribed.isError).toBeUndefined();
      expect(subscribed.details).toEqual({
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
      });
      const left = await agent.run("envoy_unsubscribe", { topics: ["team.infra.all"] });
      expect(left.content[0]?.text).toContain("Could not register the removal: not connected");
      expect(left.details).toEqual({
        removed: ["notifications.team.infra.all"],
        kept: [],
        registration_error: "not connected to Envoy: this holds from the next connection",
      });
      const all = await agent.run("envoy_unsubscribe");
      expect(all.details).toEqual({ removed: [], kept: [`notifications.agent.${SESSION}`] });
      // To the program no topics are all topics, and the tool names none.
      const none = await agent.run("envoy_unsubscribe", { topics: [] });
      expect(none.details).toEqual({ removed: [], kept: [] });
      const list = await agent.run("envoy_list");
      expect(list.details).toEqual({ interests: saved });
      expect(JSON.parse(list.content[0]?.text ?? "")).toEqual({
        topics: saved.map(({ topic }) => topic),
      });
      const inbox = await agent.run("envoy_inbox");
      expect(JSON.parse(inbox.content[0]?.text ?? "")).toEqual([message]);

      expect(program.asked).toEqual([
        'POST /subscribe {"topics":["notifications.team.infra.all","notifications.team.legion.all","notifications.github.example.private.pr.7"]}',
        'POST /unsubscribe {"topics":["notifications.team.infra.all"]}',
        "POST /unsubscribe {}",
        "GET /session",
        "GET /inbox?limit=50",
      ]);
      expect(requests).toEqual([]);
      expect(natsState.connects).toEqual([]);
    })
  );

  test(
    "the program's refusal is the tool's answer",
    inRow(async () => {
      listenerOfProgram();
      const program = programAt("refusal", [
        Response.json({ code: "invalid", error: '"a..b" is not a topic' }, { status: 400 }),
      ]);
      program.serve();
      const agent = await startAgent("refusal");
      const refused = await agent.run("envoy_subscribe", { topics: ["team.infra.all"] });
      expect(refused.isError).toBe(true);
      expect(refused.content[0]?.text).toBe('"a..b" is not a topic');
    })
  );

  test(
    "a program that starts again is asked again, and one that stays away is named",
    inRow(async () => {
      listenerOfProgram();
      const program = programAt("away", [Response.json({ messages: [] })]);
      const agent = await startAgent("away");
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

  // If this regresses, a topic that the agent left is followed again, by a request from before that waited.
  test(
    "a subscription that waits for the program is asked before the removal that came after it",
    inRow(async () => {
      listenerOfProgram();
      const program = programAt("turns", [
        Response.json({ added: ["team.infra.all"], already: [], refused: [], warnings: [] }),
        Response.json({ removed: ["team.infra.all"], kept: [] }),
      ]);
      const agent = await startAgent("turns");
      let tries = 0;
      const listener = rowFetch();
      globalThis.fetch = standInFetch((input, init) => {
        tries += 1;
        return listener(input, init);
      });
      const subscribed = agent.run("envoy_subscribe", { topics: ["team.infra.all"] });
      await until("a try without the socket", () => tries > 0);
      program.serve();
      const removed = agent.run("envoy_unsubscribe", { topics: ["team.infra.all"] });
      expect([(await subscribed).isError, (await removed).isError]).toEqual([undefined, undefined]);
      expect(program.asked.map((request) => request.split(" ")[1])).toEqual([
        "/subscribe",
        "/unsubscribe",
      ]);
    })
  );

  test(
    "without the program's socket the topics, the role and the inbox are refused",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      listenerOfProgram();
      const agent = await startAgent("no-socket");
      for (const [tool, parameters] of [
        ["envoy_subscribe", { topics: ["team.infra.all"] }],
        ["envoy_unsubscribe", {}],
        ["envoy_inbox", {}],
        ["envoy_role_set", { role: ROLE }],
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
    "a task subagent subscribes to nothing and takes no role, since both are the main conversation's",
    inRow(async () => {
      listenerOfProgram();
      const program = programAt("subagent");
      program.serve();
      const parentFile = path.join(directory, "parent.jsonl");
      const file = path.join(directory, "parent", "Scout.jsonl");
      mkdirSync(path.dirname(file), { recursive: true });
      for (const each of [parentFile, file]) writeFileSync(each, "");
      const agent = await startAgent("subagent", { getSessionFile: () => file });
      for (const [tool, parameters] of [
        ["envoy_subscribe", { topics: ["team.infra.all"] }],
        ["envoy_role_set", { role: ROLE }],
      ] as const) {
        const refused = await agent.run(tool, parameters);
        expect([tool, refused.isError]).toEqual([tool, true]);
        expect(refused.content[0]?.text).toStartWith(OFF);
      }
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
      const agent = await startAgent("notice");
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
      expect(requests).toEqual([]);
    })
  );

  test(
    "a notice that Envoy refuses is refused to Legion, with Envoy's reason",
    inRow(async () => {
      const notice = "notifications.dispatch.ACME";
      listenerOfProgram();
      const refused = [{ topic: notice, reason: "topic_not_in_project" }];
      programAt("notice-refused", [
        Response.json({ added: [], already: [], refused, warnings: [] }),
      ]).serve();
      const agent = await startAgent("notice-refused");
      await claimEnvoyRole(SESSION, ROLE, agent.context);
      await expect(subscribeLegionNotice(SESSION, notice, agent.context, ROLE)).rejects.toThrow(
        "topic_not_in_project"
      );
    })
  );
});
