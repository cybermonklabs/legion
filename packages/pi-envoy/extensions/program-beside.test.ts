import { describe, expect, setSystemTime, test } from "bun:test";
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { claimEnvoyRole, subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { ROLE_HELD_WAIT_MS } from "../src/program-beside";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  onPassClock,
  plainIntervals,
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
  responseWithRegistration,
  rowFetch,
  standInFetch,
} from "../test/listener-stand-in";
import { useNativePath } from "../test/native-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();
restoreEnvironment(["ENVOY_INBOUND", "ENVOY_AGENT_SOCKET", "ENVOY_ROLE_TOPICS"]);

const directory = temporaryDirectory("beside");
const SESSION = "ses_beside";
const ROLE = "legion-omp-repo-1-implementer";
const OTHER_ROLE = "legion-omp-repo-2-implementer";
const NOTICE = "notifications.dispatch.ACME";
const INFRA = "notifications.team.infra.all";
const NOT_CONNECTED = "not connected to Envoy: this holds from the next connection";
const SESSION_ROW = { session: SESSION, machine_id: "machine", dir: "/work", connected: true };
const holdsRole = () => Response.json({ ...SESSION_ROW, role: ROLE, topics: [] });

function listenerOfProgram(answer: unknown = {}) {
  const requests: string[] = [];
  globalThis.fetch = standInFetch(async (input, init) => {
    if (init?.unix !== undefined) return originalFetch(input, init);
    requests.push(`${init?.method ?? "GET"} ${new URL(input.toString()).pathname}`);
    return responseWithRegistration(input, init, answer);
  });
  return requests;
}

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

const UNHEARD = "Envoy does not answer: status 404";

// As the program answers: before its first registration it names the role Legion gave it though it
// holds none, with `registration_error`; registered, it names the role only once it holds it.
function programGivenTheRoleAfter(name: string, looks: number, unregisteredLooks = 1) {
  const socket = path.join(directory, `${name}.sock`);
  process.env.ENVOY_INBOUND = "off";
  process.env.ENVOY_AGENT_SOCKET = socket;
  const asked: string[] = [];
  let holds = false;
  const server = Bun.serve({
    unix: socket,
    fetch: async (request) => {
      const { pathname } = new URL(request.url);
      asked.push(`${request.method} ${pathname} ${await request.text()}`.trim());
      if (pathname === "/session") {
        const row = { ...SESSION_ROW, topics: [] };
        if (asked.length <= unregisteredLooks) {
          return Response.json({ ...row, role: ROLE, registration_error: UNHEARD });
        }
        holds ||= asked.length > looks;
        return Response.json({ ...row, ...(holds ? { role: ROLE } : {}) });
      }
      if (pathname === "/subscribe") {
        const refused = holds ? [] : [{ topic: NOTICE, reason: "not registered" }];
        return Response.json({ added: holds ? [NOTICE] : [], already: [], refused, warnings: [] });
      }
      return Response.json({ code: "failed", error: "no answer is left" }, { status: 500 });
    },
  });
  rowShutdown(async () => {
    await server.stop(true);
    rmSync(socket, { force: true });
  });
  return asked;
}

async function startAgent(
  label: string,
  {
    manager = {},
    native,
  }: {
    readonly manager?: Partial<SessionContext["sessionManager"]>;
    readonly native?: StandInEnvoy;
  } = {}
) {
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?beside-${label}`);
  const told: string[] = [];
  rowLogSink(({ level, message }) => {
    if (level === "warn" || level === "error") told.push(message);
  });
  const fixture = createPi();
  await envoyExtension(fixture.pi, native?.nativePath);
  const base = sessionContext(SESSION);
  const context: SessionContext = {
    ...base,
    sessionManager: { ...base.sessionManager, getBranch: () => [...fixture.entries], ...manager },
    ui: { ...base.ui, notify: (message: string) => told.push(message) },
  };
  await fixture.handlers.get("session_start")?.({}, context);
  const run = async (name: string, parameters: Record<string, unknown> = {}) => {
    const tool = fixture.tools.find((each) => each.name === name);
    if (tool === undefined) throw new Error(`${name} was not registered`);
    return await tool.execute("", parameters, undefined, undefined, context);
  };
  const beat = async (times: number): Promise<void> => {
    for (let each = 0; each < times; each += 1) {
      const heartbeats = plainIntervals();
      if (heartbeats.length === 0) throw new Error("the session has no heartbeat");
      for (const heartbeat of heartbeats) heartbeat();
      await settle();
    }
  };
  return {
    context,
    run,
    beat,
    told: () => [...told, ...fixture.messages],
    stop: rowSessionShutdown(fixture, context),
  };
}

async function holdsTwoRolesAndStops(label: string, native?: StandInEnvoy): Promise<void> {
  const agent = await startAgent(label, { native });
  await claimEnvoyRole(SESSION, ROLE, agent.context);
  await agent.beat(20);
  await claimEnvoyRole(SESSION, OTHER_ROLE, agent.context);
  await agent.beat(20);
  expect(agent.told()).toEqual([]);
  await agent.stop();
  expect(natsState.connects).toEqual([]);
}

describe("beside Envoy's own program", () => {
  test(
    "Legion's role is known here, and claimed, checked and given back by the program alone",
    inRow(async () => {
      const program = programAt("claim");
      program.serve();
      const requests = listenerOfProgram();
      await holdsTwoRolesAndStops("claim");
      expect(requests).toEqual([]);
      expect(program.asked).toEqual([]);
    })
  );

  describe("where the listener can name the native path", () => {
    useNativePath();

    test(
      "the session asks for no path and opens none",
      inRow(async () => {
        const program = programAt("native");
        program.serve();
        const requests = listenerOfProgram();
        const envoy = new StandInEnvoy("native");
        await holdsTwoRolesAndStops("native", envoy);
        expect(envoy.requests).toEqual([]);
        expect(envoy.libraries).toEqual([]);
        expect(requests).toEqual([]);
        expect(program.asked).toEqual([]);
      })
    );
  });

  test(
    "envoy_role_set asks the program for the role, and its refusal is the tool's answer",
    inRow(async () => {
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ [OTHER_ROLE]: ["team.infra.all"] });
      const requests = listenerOfProgram();
      const program = programAt("role-set", [
        Response.json({ role: ROLE, warnings: ["the holder before this one is still live"] }),
        Response.json({ role: OTHER_ROLE, released: ROLE, warnings: [] }),
        Response.json({ code: "role_fixed", error: "Legion gave the role" }, { status: 409 }),
      ]);
      program.serve();
      const agent = await startAgent("role-set");

      const taken = await agent.run("envoy_role_set", { role: ROLE });
      expect(taken.isError).toBeUndefined();
      expect(taken.content[0]?.text).toBe(
        `Now holding role: ${ROLE}\nListener warning: the holder before this one is still live`
      );
      const moved = await agent.run("envoy_role_set", { role: OTHER_ROLE });
      expect(moved.isError).toBeUndefined();
      expect(moved.details).toEqual({ role: OTHER_ROLE, released: ROLE });
      const refused = await agent.run("envoy_role_set", { role: "infra-lead" });
      expect(refused.isError).toBe(true);
      expect(refused.content[0]?.text).toBe("Legion gave the role");
      await agent.beat(3);
      await agent.stop();
      expect(program.asked).toEqual([
        `POST /role {"role":"${ROLE}"}`,
        `POST /role {"role":"${OTHER_ROLE}"}`,
        'POST /role {"role":"infra-lead"}',
      ]);
      expect(agent.told()).toEqual([]);
      expect(requests).toEqual([]);
    })
  );

  test(
    "a value that is no choice refuses the claim as every fault does",
    inRow(async () => {
      const program = programAt("fault");
      program.serve();
      process.env.ENVOY_INBOUND = "of";
      const requests = listenerOfProgram();
      const agent = await startAgent("fault");
      const fault = "inbound messages are off for this session: ENVOY_INBOUND is none of";

      await expect(claimEnvoyRole(SESSION, ROLE, agent.context)).rejects.toThrow(fault);
      const refused = await agent.run("envoy_subscribe", { topics: ["team.infra.all"] });
      expect(refused.isError).toBe(true);
      expect(refused.content[0]?.text).toStartWith(fault);
      expect(agent.told()).toEqual([expect.stringContaining("ENVOY_INBOUND is none of")]);
      expect(program.asked).toEqual([]);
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
      const subscribed = {
        added: [INFRA],
        already: ["notifications.team.legion.all"],
        refused: [
          {
            topic: "notifications.github.example.private.pr.7",
            reason: "repository_not_in_project",
          },
        ],
        warnings: ["one warning"],
        registration_error: NOT_CONNECTED,
      };
      const unsubscribed = { removed: [INFRA], kept: [], registration_error: NOT_CONNECTED };
      const topics = [
        { topic: `notifications.agent.${SESSION}`, source: "registry" },
        { topic: INFRA, source: "live" },
      ];
      const program = programAt("tools", [
        Response.json(subscribed),
        Response.json({ ...SESSION_ROW, topics, registration_error: NOT_CONNECTED }),
        Response.json(unsubscribed),
        Response.json({
          removed: [],
          kept: [`notifications.agent.${SESSION}`, `notifications.role.${ROLE}`],
        }),
        Response.json({ messages: [message] }),
      ]);
      program.serve();
      const agent = await startAgent("tools");

      const followed = await agent.run("envoy_subscribe", {
        topics: ["team.infra.all", "team.legion.all", "notifications.github.example.private.pr.7"],
      });
      expect(followed.isError).toBeUndefined();
      expect(followed.details).toEqual(subscribed);
      const listed = await agent.run("envoy_list");
      expect(JSON.parse(listed.content[0]?.text ?? "")).toEqual({
        session_id: SESSION,
        machine_id: "machine",
        dir: "/work",
        topics: [`notifications.agent.${SESSION}`, INFRA],
        registration_error: NOT_CONNECTED,
      });
      expect(listed.details).toEqual({ interests: topics });
      const left = await agent.run("envoy_unsubscribe", { topics: ["team.infra.all"] });
      expect(left.content[0]?.text).toContain(`Could not register the removal: ${NOT_CONNECTED}`);
      expect(left.details).toEqual(unsubscribed);
      const all = await agent.run("envoy_unsubscribe");
      expect(all.content[0]?.text).toBe(
        [
          "Unsubscribed: (none)",
          `Kept (this session's own inbox): notifications.agent.${SESSION}`,
          `Kept (they last while this session holds its role): notifications.role.${ROLE}`,
        ].join("\n")
      );
      const none = await agent.run("envoy_unsubscribe", { topics: [] });
      expect(none.details).toEqual({ removed: [], kept: [] });
      const inbox = await agent.run("envoy_inbox");
      expect(JSON.parse(inbox.content[0]?.text ?? "")).toEqual([message]);

      expect(program.asked).toEqual([
        `POST /subscribe {"topics":["${INFRA}","notifications.team.legion.all","notifications.github.example.private.pr.7"]}`,
        "GET /session",
        `POST /unsubscribe {"topics":["${INFRA}"]}`,
        "POST /unsubscribe {}",
        "GET /inbox",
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
    "messages go out, and sessions are listed, through the listener as without the program",
    inRow(async () => {
      const requests = listenerOfProgram({
        event_id: "evt_1",
        source: "agent",
        source_event_id: "evt_1",
        topic: "notifications.agent.ses_target",
        dedupe_key: "dedupe_1",
        issued_at: 1,
        payload_summary: "message",
        trace_id: "trace_1",
      });
      const program = programAt("sends");
      program.serve();
      const agent = await startAgent("sends");
      const sent = await agent.run("envoy_send", { session_id: "ses_target", message: "direct" });
      expect(sent.details).toMatchObject({ event_id: "evt_1", recipient: "ses_target" });
      const published = await agent.run("envoy_publish", { topic: "team.test", message: "all" });
      expect(published.details).toMatchObject({ event_id: "evt_1" });
      const listener = rowFetch();
      globalThis.fetch = standInFetch(async (input, init) =>
        new URL(input.toString()).pathname === "/v1/sessions"
          ? Response.json([])
          : await listener(input, init)
      );
      expect((await agent.run("envoy_sessions")).isError).toBeUndefined();
      const who = await agent.run("envoy_whoami");
      expect(JSON.parse(who.content[0]?.text ?? "")).toMatchObject({ session_id: SESSION });
      expect(requests).toEqual(["POST /v1/messages/send", "POST /v1/messages/publish"]);
      expect(program.asked).toEqual([]);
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
      expect(program.asked).toEqual(["GET /inbox"]);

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
    "without the program's socket each tool that needs it names the setting",
    inRow(async () => {
      process.env.ENVOY_INBOUND = "off";
      const requests = listenerOfProgram();
      const agent = await startAgent("no-socket");
      const unset =
        "Envoy's program beside the agent cannot be asked: ENVOY_AGENT_SOCKET is not set";
      for (const [tool, parameters] of [
        ["envoy_subscribe", { topics: ["team.infra.all"] }],
        ["envoy_unsubscribe", {}],
        ["envoy_list", {}],
        ["envoy_inbox", {}],
        ["envoy_role_set", { role: ROLE }],
      ] as const) {
        const refused = await agent.run(tool, parameters);
        expect([tool, refused.isError, refused.content[0]?.text]).toEqual([tool, true, unset]);
      }
      await claimEnvoyRole(SESSION, ROLE, agent.context);
      await expect(subscribeLegionNotice(SESSION, NOTICE, agent.context, ROLE)).rejects.toThrow(
        unset
      );
      expect(requests).toEqual([]);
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
      const agent = await startAgent("subagent", { manager: { getSessionFile: () => file } });
      for (const [tool, parameters] of [
        ["envoy_subscribe", { topics: ["team.infra.all"] }],
        ["envoy_role_set", { role: ROLE }],
      ] as const) {
        const refused = await agent.run(tool, parameters);
        expect([tool, refused.isError]).toEqual([tool, true]);
        expect(refused.content[0]?.text).toStartWith(
          "inbound messages are off for this session: ENVOY_INBOUND is off"
        );
      }
      const inbox = await agent.run("envoy_inbox");
      expect(inbox.content[0]?.text).toBe("[]");
      expect(program.asked).toEqual([]);
    })
  );

  test(
    "Legion's notice is followed by the program, and ends with the role",
    inRow(async () => {
      const requests = listenerOfProgram();
      const program = programAt("notice", [
        holdsRole(),
        Response.json({ added: [NOTICE], already: [], refused: [], warnings: [] }),
        Response.json({
          ...SESSION_ROW,
          topics: [
            { topic: NOTICE, source: "both" },
            { topic: INFRA, source: "both" },
          ],
        }),
        Response.json({ removed: [INFRA], kept: [] }),
        Response.json({ removed: [NOTICE], kept: [] }),
      ]);
      program.serve();
      const agent = await startAgent("notice");
      await claimEnvoyRole(SESSION, ROLE, agent.context);

      await subscribeLegionNotice(SESSION, NOTICE, agent.context, ROLE);
      await agent.beat(3);
      const all = await agent.run("envoy_unsubscribe");
      expect(all.details).toEqual({ removed: [INFRA], kept: [NOTICE] });
      expect(all.content[0]?.text).toContain(
        `Kept (they last while this session holds role ${ROLE}): ${NOTICE}`
      );
      const named = await agent.run("envoy_unsubscribe", { topics: [NOTICE] });
      expect(named.details).toEqual({ removed: [], kept: [NOTICE] });
      await claimEnvoyRole(SESSION, OTHER_ROLE, agent.context);
      await until("the end of the notice", () => program.asked.length === 5);
      expect(program.asked).toEqual([
        "GET /session",
        `POST /subscribe {"topics":["${NOTICE}"]}`,
        "GET /session",
        `POST /unsubscribe {"topics":["${INFRA}"]}`,
        `POST /unsubscribe {"topics":["${NOTICE}"]}`,
      ]);
      await agent.beat(3);
      expect(agent.told()).toEqual([]);
      expect(requests).toEqual([]);
    })
  );

  test(
    "a notice that Envoy refuses is refused to Legion, with Envoy's reason",
    inRow(async () => {
      listenerOfProgram();
      const refused = [{ topic: NOTICE, reason: "topic_not_in_project" }];
      programAt("notice-refused", [
        holdsRole(),
        Response.json({ added: [], already: [], refused, warnings: [] }),
      ]).serve();
      const agent = await startAgent("notice-refused");
      await claimEnvoyRole(SESSION, ROLE, agent.context);
      await expect(subscribeLegionNotice(SESSION, NOTICE, agent.context, ROLE)).rejects.toThrow(
        `Envoy refused ${NOTICE}: topic_not_in_project`
      );
    })
  );

  test(
    "Legion's notice waits until the program holds the role, since the listener gives a notice lane only to the role's holder",
    inRow(async () => {
      listenerOfProgram();
      const asked = programGivenTheRoleAfter("notice-waits", 2);
      const agent = await startAgent("notice-waits");
      await claimEnvoyRole(SESSION, ROLE, agent.context);

      await subscribeLegionNotice(SESSION, NOTICE, agent.context, ROLE);

      expect(asked).toEqual([
        "GET /session",
        "GET /session",
        "GET /session",
        `POST /subscribe {"topics":["${NOTICE}"]}`,
      ]);
    })
  );

  test(
    "a program that does not hold the role by the bound gets no notice subscription, and Legion hears why",
    inRow(async () => {
      listenerOfProgram();
      const asked = programGivenTheRoleAfter("notice-bound", Number.POSITIVE_INFINITY, 0);
      const agent = await startAgent("notice-bound");
      await claimEnvoyRole(SESSION, ROLE, agent.context);

      const refused = subscribeLegionNotice(SESSION, NOTICE, agent.context, ROLE).then(
        () => "subscribed",
        (error: unknown) => (error instanceof Error ? error.message : String(error))
      );
      await until("the first look at the program's role", () => asked.length === 1);
      setSystemTime(new Date(Date.now() + ROLE_HELD_WAIT_MS));

      expect(await refused).toBe(
        `Envoy's program beside the agent does not hold role ${ROLE} after 90 s (it holds no role), and only the role's holder may follow its notice lane`
      );
      expect(asked.every((each) => each === "GET /session")).toBe(true);
    })
  );

  test(
    "a role that the program only names, having not heard from Envoy, does not count",
    inRow(async () => {
      listenerOfProgram();
      const asked = programGivenTheRoleAfter("notice-unheard", 0, Number.POSITIVE_INFINITY);
      const agent = await startAgent("notice-unheard");
      await claimEnvoyRole(SESSION, ROLE, agent.context);

      const refused = subscribeLegionNotice(SESSION, NOTICE, agent.context, ROLE).then(
        () => "subscribed",
        (error: unknown) => (error instanceof Error ? error.message : String(error))
      );
      await until("the first look at the program's role", () => asked.length === 1);
      setSystemTime(new Date(Date.now() + ROLE_HELD_WAIT_MS));

      expect(await refused).toBe(
        `Envoy's program beside the agent does not hold role ${ROLE} after 90 s (${UNHEARD}), and only the role's holder may follow its notice lane`
      );
      expect(asked.every((each) => each === "GET /session")).toBe(true);
    })
  );
});
