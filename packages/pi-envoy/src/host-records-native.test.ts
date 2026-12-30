import { beforeEach, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { AGENT_STREAM_PROTOCOL } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  NO_HOLDER,
  personMail,
  RECORDED_SESSION,
  type RecordedHostOptions,
  sessionMail,
} from "../test/confirmed-host";
import { configDirectory, rowProbe, settle } from "../test/extension-harness";
import { inRow, natsState } from "../test/listener-stand-in";
import { useRecordedRows } from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "./envoy-session";

useRecordedRows();

const TOPIC = "notifications.team.alpha";
const NEXT_SESSION = "ses_next";

beforeEach(() => {
  const tokenFile = join(configDirectory, "projected-token");
  writeFileSync(tokenFile, `${fixtureSecret("machine")}\n`);
  process.env.NATS_AUTH = "broker";
  process.env.AGENT_SECRETS_URL = "http://broker.test";
  process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
  process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = tokenFile;
  process.env.ENVOY_TOKEN = fixtureSecret("envoy");
});

async function start(
  label: string,
  envoy = new StandInEnvoy(),
  options: RecordedHostOptions = {},
  journal = new ConfirmedJournal()
) {
  const host = await bootRecordedHost(`native-${label}`, journal, { ...options, native: envoy });
  await until(
    "the session to ask for a path",
    rowProbe(() => envoy.requests.length > 0)
  );
  await settle();
  return { host, envoy };
}

describe("which paths the session names", () => {
  test(
    "a program that can take a queued card back names both",
    inRow(async () => {
      const { envoy } = await start("both-paths");
      expect(envoy.requests.map(({ paths }) => paths)).toEqual([["legacy", "native"]]);
      expect(envoy.libraries.map(({ options }) => options.session)).toEqual([RECORDED_SESSION]);
    })
  );

  test(
    "a program without tags on its cards names only the relay",
    inRow(async () => {
      const envoy = new StandInEnvoy("legacy");
      await start("no-tags", envoy, { dropsCardTags: true });
      expect(envoy.requests.map(({ paths }) => paths)).toEqual([["legacy"]]);
      expect(envoy.libraries).toEqual([]);
    })
  );
});

describe("mail on the native path", () => {
  test(
    "an agent's message shows once, and Envoy hears that it is handled",
    inRow(async () => {
      const { host, envoy } = await start("card");
      const word = envoy.library.give("m-1", sessionMail("hello"));
      expect(await word).toBe("handled");
      expect(host.shown("words hello")).toHaveLength(1);
      expect(host.registrations).toEqual([]);
    })
  );

  test(
    "a person's message is typed once",
    inRow(async () => {
      const { host, envoy } = await start("typed");
      const raw = personMail({ body: "Where is the dashboard?" });
      host.dispatch.stores(raw);
      expect(await envoy.library.give("m-1", raw)).toBe("handled");
      expect(host.typed.map(({ text }) => text)).toEqual(["Where is the dashboard?"]);
      expect(host.shown("Where is the dashboard?")).toEqual([]);
    })
  );
});

describe("a role's address", () => {
  test(
    "a card names the role of its sender with the role's project",
    inRow(async () => {
      const { host, envoy } = await start("role-address");
      const roles = { reviewer: "_.reviewer", "TEAM.reviewer": "TEAM.reviewer" };
      for (const [label, [held, named]] of Object.entries(roles).entries()) {
        const sender = { session_id: "ses_sender", roles: [held] };
        const raw = sessionMail(`from-${label}`, { sender });
        expect(await envoy.library.give(`m-${label}`, raw)).toBe("handled");
        const cards = host.shown(`words from-${label}`).map(({ content }) => content);
        expect(cards.flatMap((card) => card.match(/notifications\.role\.[\w.]+/g) ?? [])).toEqual([
          `notifications.role.${named}`,
        ]);
      }
    })
  );

  test(
    "one that the agent types without a project reaches Envoy, and the agent reads the refusal",
    inRow(async () => {
      const { host } = await start("typed-role-address");
      expect(await host.publish("notifications.role.reviewer")).toMatchObject({
        isError: true,
        content: [{ type: "text", text: expect.stringContaining(NO_HOLDER) }],
      });
      expect(host.publishedTo).toEqual(["notifications.role.reviewer"]);
    })
  );
});

describe("one list of topics", () => {
  test(
    "a follow and an unfollow go to Envoy, and none to the listener",
    inRow(async () => {
      const { host, envoy } = await start("follow");
      await host.follow(TOPIC);
      await host.unfollow(TOPIC);
      expect(envoy.library.changes.map(({ topic, kind }) => ({ topic, kind }))).toEqual([
        { topic: TOPIC, kind: "follow" },
        { topic: TOPIC, kind: "unfollow" },
      ]);
      expect(host.registrations).toEqual([]);
    })
  );

  test(
    "a topic followed on the native path is registered when the session moves to the relay",
    inRow(async () => {
      const { host, envoy } = await start("to-the-relay");
      await host.follow(TOPIC);
      await envoy.moveToRelay();
      await until(
        "the registration at the listener",
        rowProbe(() => host.registrations.length > 0)
      );
      expect(host.registrations.at(-1)?.session).toBe(RECORDED_SESSION);
      expect(host.registrations.at(-1)?.topics).toContain(TOPIC);
      expect(envoy.library.isClosed).toBe(true);
    })
  );
});

const FIRST_LIST = {
  topics: [],
  leavesOut: [],
  at: { logId: "log-a", listSeq: 1n, cameBy: 0 },
};

function subagentOf(session: string) {
  const relay = resolveSubagentTopicRelay(`/sessions/${session}/Scout.jsonl`, "ses_child");
  if (relay === undefined) throw new Error("the session has no relay for its subagents");
  const mail: string[] = [];
  const child: SubagentTopicTarget = {
    topics: new Map(),
    open: () => true,
    deliver: ({ data }) => {
      mail.push(data);
    },
  };
  return { relay, child, mail };
}

describe("task subagents on the native path", () => {
  test(
    "a subagent has an address of its own once Envoy has answered with the list",
    inRow(async () => {
      const { host, envoy } = await start("subagent-address");
      const { relay, child, mail } = subagentOf(RECORDED_SESSION);
      const asked = relay.directAddress(child, "ses_child");
      await envoy.library.save({ list: FIRST_LIST });
      const address = await asked;
      expect(address).not.toBe(RECORDED_SESSION);
      const raw = sessionMail("for the child", { topic: `notifications.agent.${address}` });
      expect(await envoy.library.give("m-1", raw)).toBe("handled");
      expect(mail).toEqual([raw]);
      expect(host.shown("words for the child")).toEqual([]);
      expect(envoy.library.changes).toEqual([]);
    })
  );

  test(
    "a topic that only a subagent follows is not the session's own, also after a move to the relay",
    inRow(async () => {
      const { host, envoy } = await start("subagent-topic", undefined, { subagentDirect: true });
      const { relay, child, mail } = subagentOf(RECORDED_SESSION);
      await relay.subscribe(child, [TOPIC]);
      expect(envoy.library.changes.map(({ topic, kind }) => ({ topic, kind }))).toEqual([
        { topic: TOPIC, kind: "follow" },
      ]);
      const first = sessionMail("on the native path", { topic: TOPIC });
      expect(await envoy.library.give("m-1", first)).toBe("handled");
      await envoy.moveToRelay();
      await until(
        "the registration at the listener",
        rowProbe(() => host.registrations.length > 0)
      );
      const inbox = host.relay(1, sessionMail("on the relay", { topic: TOPIC }), {
        subject: TOPIC,
      });
      await until(
        "the relay's frame to be answered",
        rowProbe(() => host.settled(inbox).length > 0)
      );
      expect(mail).toHaveLength(2);
      expect(host.shown("words on the")).toEqual([]);
    })
  );
});

describe("the live view on the native path", () => {
  test(
    "a Stop is carried out and answered over the library",
    inRow(async () => {
      const { host } = await start("stop");
      await host.startTurn();
      await host.pressStop();
      expect(host.aborts()).toBe(1);
      await host.abortTurn();
      expect(host.stopAnswers().map(({ outcome }) => outcome)).toEqual(["stopped"]);
      expect(natsState.published).toEqual([]);
    })
  );

  test(
    "a Stop that wants no answer ends the turn",
    inRow(async () => {
      const { host, envoy } = await start("silent-stop");
      await host.startTurn();
      const turnId = envoy.library.frames
        .map((frame) => JSON.parse(frame))
        .findLast(({ running }) => running === true)?.turnId;
      envoy.order(JSON.stringify({ type: "interrupt", turnId, v: AGENT_STREAM_PROTOCOL }));
      await settle();
      expect(host.aborts()).toBe(1);
    })
  );
});

describe("the life of a session on the native path", () => {
  test(
    "a new conversation names the old session and ends it",
    inRow(async () => {
      const { host, envoy } = await start("new");
      const [old] = envoy.libraries;
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "new");
      await until(
        "the old session to end",
        rowProbe(() => old?.hasEnded === true)
      );
      expect(envoy.requests.at(-1)?.replaces).toEqual([RECORDED_SESSION]);
      expect(envoy.library.options.session).toBe(NEXT_SESSION);
      expect(old?.isClosed).toBe(true);
      expect(await envoy.library.give("m-1", sessionMail("after"))).toBe("handled");
      expect(host.shown("words after")).toHaveLength(1);
    })
  );

  test(
    "a resumed conversation names no session before it, and the one it leaves stays",
    inRow(async () => {
      const { host, envoy } = await start("resume");
      const [old] = envoy.libraries;
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "resume");
      await until(
        "the next session to open its mail",
        rowProbe(() => envoy.libraries.length === 2)
      );
      expect(envoy.requests.at(-1)?.replaces ?? []).toEqual([]);
      expect(old?.isClosed).toBe(true);
      expect(old?.hasEnded).toBe(false);
    })
  );

  test(
    "the end of the program closes the mail and keeps the session's role",
    inRow(async () => {
      process.env.ENVOY_SESSION_ROLE = "deployer";
      process.env.ENVOY_SESSION_ROLE_SESSION = RECORDED_SESSION;
      const { host, envoy } = await start("shutdown");
      await until(
        "the session to take its role",
        rowProbe(() => envoy.library.taken.length > 0)
      );
      await host.shutDown();
      expect(envoy.library.taken).toEqual(["deployer"]);
      expect(envoy.library.released).toEqual([]);
      expect(envoy.library.isClosed).toBe(true);
    })
  );
});
