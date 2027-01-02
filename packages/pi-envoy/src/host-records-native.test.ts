import { describe, expect, setSystemTime, test } from "bun:test";
import { generateKeyPairSync } from "node:crypto";
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { PATH_ASK_EVERY_MS } from "@legion/cipher-client/token-client";
import { legacyDispatchIssueSubject, uncapturedTopicWarning } from "@legion/contracts";
import { renderInbound } from "@legion/envoy-client/delivery";
import { frameIdentity } from "@legion/envoy-client/host/frame-identity";
import {
  HELD_REPORT_AFTER_MS,
  HELD_REPORT_DEADLINE_MS,
  HELD_REPORT_GAP_MS,
} from "@legion/envoy-client/host/held-messages";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { hostRecord } from "@legion/envoy-client/host/records";
import type { HostWord } from "@legion/envoy-client/host/session-transport";
import { pathGrant } from "@legion/envoy-client/test/native-modules";
import { wssServers } from "@legion/envoy-client/test/path-token";
import { HOST_RECORD_ENTRY, hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  earlierRow,
  NO_HOLDER,
  personMail,
  RECORDED_AGENT,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  type RecordedHostOptions,
  sessionMail,
} from "../test/confirmed-host";
import {
  configDirectory,
  holdPlainTimeouts,
  onPassClock,
  type PassClock,
  rowProbe,
  settle,
  settleUntil,
  withPacedReads,
} from "../test/extension-harness";
import { inRow, natsState } from "../test/listener-stand-in";
import { NEXT_SESSION, start, startAgain, useNativeRows } from "../test/native-rows";
import {
  cutShort,
  HOUR,
  holdRequest,
  issueComment,
  names,
  type RecordedTestHost,
  reached,
  settlement,
  typedRows,
  WORDS,
} from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import { completionsIn, followsIn, nativeNewsIn } from "../test/stored-records";
import { borrowedFollows } from "./borrowed-follows";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "./envoy-session";
import { cardIdentity } from "./host-records";
import { createMailHarness, type MailHarnessHost } from "./mail-harness";
import { UnwrittenFrames, type UnwrittenFramesHost } from "./unwritten-frames";

useNativeRows();

const TOPIC = "notifications.team.alpha";
const workDirectory = temporaryDirectories("host-records-native-");

const isLine = (card: object): boolean => cardIdentity(RECORDED_SESSION, card) !== undefined;
const dialled = () => natsState.connects.map(({ servers }) => servers);

describe("which paths the session names", () => {
  restoreEnvironment(["AGENT_SECRETS_KEY_DIR", "AGENT_SECRETS_SESSION", "CIPHER_TOKEN_FILE"]);

  test(
    "a program that gets its token from a file asks for no path, and takes its mail from the relay",
    inRow(async () => {
      const directory = workDirectory();
      const file = join(directory, "session-token");
      const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
      writeFileSync(
        join(directory, "key.pem"),
        privateKey.export({ type: "pkcs8", format: "pem" })
      );
      writeFileSync(
        file,
        JSON.stringify({
          access_token: fixtureSecret("cipher"),
          token_type: "DPoP",
          expires_at: new Date(Date.now() + 60 * 60_000).toISOString(),
          session: RECORDED_SESSION,
        })
      );
      process.env.AGENT_SECRETS_MACHINE_IDENTITY = "token-file";
      process.env.AGENT_SECRETS_KEY_DIR = directory;
      process.env.AGENT_SECRETS_SESSION = RECORDED_SESSION;
      process.env.CIPHER_TOKEN_FILE = file;
      const envoy = new StandInEnvoy();
      const host = await bootRecordedHost("native-token-file", new ConfirmedJournal(), {
        native: envoy,
      });
      await until(
        "the registration at the listener",
        rowProbe(() => host.registrations.length > 0)
      );
      const inbox = host.relay(1, sessionMail("from the relay"));
      await settlement(host, inbox);
      expect(envoy.requests).toEqual([]);
      expect(host.shown("words from the relay")).toHaveLength(1);
    })
  );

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

  test(
    "a build that carries out no removal of a topic names only the relay",
    inRow(async () => {
      const envoy = new StandInEnvoy("legacy", false);
      await start("no-removals", envoy);
      expect(envoy.requests.map(({ paths }) => paths)).toEqual([["legacy"]]);
    })
  );
});

describe("the servers of each path", () => {
  const RELAY = ["nats://nats-under-test:4222"];

  interface ReleasedSession {
    readonly address?: string;
    readonly isLeftOut?: boolean;
    readonly journal?: ConfirmedJournal;
  }

  const released = async (
    label: string,
    answers: readonly object[],
    { address, isLeftOut = false, journal = new ConfirmedJournal() }: ReleasedSession = {}
  ) => {
    if (isLeftOut) {
      delete process.env.NATS_AUTH;
      const envoy = { natsAuth: "broker", natsUrls: RELAY };
      writeFileSync(join(configDirectory, "envoy.json"), JSON.stringify({ envoy }));
    } else if (address === undefined) delete process.env.ENVOY_NATIVE_NATS_URL;
    else process.env.ENVOY_NATIVE_NATS_URL = address;
    const asked: (string | null)[] = [];
    const left = [...answers];
    const dispatch = new RecordedDispatch();
    const answer = dispatch.answer.bind(dispatch);
    const trade = async (form: string): Promise<Response> => {
      const paths = new URLSearchParams(form).get("envoy_paths");
      asked.push(paths);
      const said = paths === null ? {} : (left.shift() ?? {});
      return Response.json(pathGrant(fixtureSecret("nats"), said));
    };
    dispatch.answer = (url, init) =>
      url.host === "broker.test"
        ? new Response(init?.body ?? null).text().then(trade)
        : answer(url, init);
    const host = await bootRecordedHost(`released-${label}`, journal, { dispatch });
    const told = () => host.shown("ENVOY_NATIVE_NATS_URL").length;
    return { asked, host, told };
  };
  const takesMail = async (host: RecordedTestHost): Promise<void> => {
    await until(
      "the registration at the listener",
      rowProbe(() => host.registrations.length > 0)
    );
    await settlement(host, host.relay(1, sessionMail("from the relay")));
    expect(host.shown("words from the relay")).toHaveLength(1);
  };
  const goesOnByRelay = async (
    clock: PassClock,
    { asked, host }: Awaited<ReturnType<typeof released>>
  ): Promise<void> => {
    const dialledBefore = dialled().length;
    expect(asked).toEqual(["legacy"]);
    await clock.advance(PATH_ASK_EVERY_MS);
    await host.beat();
    await clock.wait("the relay's dial", () => dialled().length > dialledBefore);
    expect(asked).toEqual(["legacy", "legacy"]);
    expect(dialled().slice(dialledBefore)).toEqual([RELAY]);
  };

  test.each([
    { who: "without a server for the native path", isLeftOut: false },
    {
      who: "whose file asks for the broker's token and names no such server as its environment does",
      isLeftOut: true,
    },
  ])(
    "the released program $who names only the relay, and takes its mail there",
    async ({ isLeftOut }) =>
      await inRow(async () => {
        const answers = [{ envoy_path: "legacy" }];
        const session = await released(`relay-${isLeftOut}`, answers, { isLeftOut });
        await takesMail(session.host);
        expect([session.asked, dialled(), session.told()]).toEqual([["legacy"], [RELAY], 0]);
      })()
  );

  test(
    "the released program with such a server names both paths",
    inRow(async () => {
      const address = "nats://native-under-test:4222";
      const { asked, host } = await released("both", [{ envoy_path: "legacy" }], { address });
      await takesMail(host);
      expect([asked, dialled()]).toEqual([["legacy native"], [RELAY]]);
    })
  );

  test.each([
    { how: "without one", isLeftOut: false },
    { how: "with one that is left out", isLeftOut: true },
  ])(
    "$how, a session whose token says native hears once why, and goes on by the relay once it may",
    async ({ isLeftOut }) =>
      await inRow(async () => {
        await onPassClock(async (clock) => {
          const answers = [{ envoy_path: "native" }, { envoy_path: "legacy" }];
          const started = released(`native-${isLeftOut}`, answers, { isLeftOut });
          const session = await clock.waitOn("the start", started);
          await clock.wait("the agent to hear why", () => session.told() > 0);
          await session.host.beat();
          expect(dialled()).toEqual([]);
          await goesOnByRelay(clock, session);
          expect(session.told()).toBe(1);
        });
      })()
  );

  const TRY_AGAIN = { envoy_path_problem: "try_again" };

  test(
    "without one, a session whose token says to try again takes one more trade, and the relay at once",
    inRow(async () => {
      const { asked, host } = await released("try-again", [TRY_AGAIN]);
      await takesMail(host);
      expect([asked, dialled()]).toEqual([["legacy", null], [RELAY]]);
    })
  );

  test(
    "without one, a session that was on the native path waits for its path instead, and then takes the relay",
    inRow(async () => {
      const { host: before, envoy } = await start("was-native");
      await envoy.library.save({ list: FIRST_LIST });
      const journal = before.journal().reopened("all");
      await before.kill();
      await onPassClock(async (clock) => {
        const answers = [TRY_AGAIN, { envoy_path: "legacy" }];
        const session = await clock.waitOn("the start", released("waits", answers, { journal }));
        await clock.wait("the first trade", () => session.asked.length > 0);
        await session.host.beat();
        await goesOnByRelay(clock, session);
      });
    })
  );

  test(
    "without one, a session that was on the native path and whose token says the relay with the number 0 hears once that messages may be missing",
    inRow(async () => {
      let { host } = await start("lost-path");
      const told: number[] = [];
      for (const label of ["lost-path-relay", "lost-path-again"]) {
        const journal = host.journal().reopened("all");
        await host.kill();
        const answers = [{ envoy_path: "legacy", envoy_path_place: 0 }];
        ({ host } = await released(label, answers, { journal }));
        const open = host;
        await until(
          "the registration at the listener",
          rowProbe(() => open.registrations.length > 0)
        );
        await settlement(open, open.relay(1, sessionMail(label)));
        const saved = () => open.journal().rows.flatMap((row) => hostRecordsFromEntry(row) ?? []);
        await until(
          "the number to be saved",
          rowProbe(() =>
            JSON.stringify(saved()).includes('"pathAnswer":{"path":"relay","place":0}')
          )
        );
        told.push(open.shown("may be missing").length);
      }
      expect(told).toEqual([1, 0]);
    })
  );

  test.each(["a start", "a switch"])(
    "without one, a fork that opens by %s keeps its parent's topics where the sign-in's answer carries a number",
    async (by) =>
      inRow(async () => {
        const numbered = { envoy_path: "legacy", envoy_path_place: 3 };
        const parent = await released("fork-parent", [numbered, numbered]);
        await parent.host.follow(TOPIC);
        await settle();
        const rows = structuredClone(parent.host.journal().reopened().rows);
        const fork = new ConfirmedJournal(rows, NEXT_SESSION);
        let { host } = parent;
        if (by === "a switch") await host.switchTo(fork, "resume");
        else {
          await host.kill();
          ({ host } = await released("fork", [numbered], { journal: fork }));
        }
        await settle();
        await host.beat();
        expect(host.listed(TOPIC)).toBe(true);
        const saved = host
          .journal()
          .rows.flatMap((row) => hostRecordsFromEntry(row) ?? [])
          .map((record) => JSON.stringify(record))
          .filter((record) => record.includes(NEXT_SESSION));
        expect(saved.join()).toContain('"pathAnswer":{"path":"relay","place":3}');
      })()
  );

  test.each(["the next start", "a /resume"])(
    "messages that the agent had no time to read wake it once at %s",
    async (back) =>
      await inRow(async () => {
        const { host, envoy } = await start("left-unread");
        const raw = personMail({ body: WORDS });
        host.dispatch.stores(raw);
        expect(await envoy.library.give("m-1", raw)).toBe("handled");
        expect(await envoy.library.give("m-2", sessionMail("card-left"))).toBe("handled");
        const wakes = (on: typeof host) => on.shown("arrived with no turn to read");
        const left = host.journal();
        let open = host;
        if (back === "the next start") open = (await startAgain("left-unread-again", host)).host;
        else await host.switchTo(new ConfirmedJournal([], "ses_between"), "new");
        const before = open === host ? wakes(host).length : 0;
        if (open === host) await host.switchTo(left.reopened("all"), "resume");
        await until(
          "the wake",
          rowProbe(() => wakes(open).length > before)
        );
        expect(wakes(open).slice(before)).toMatchObject([
          {
            content:
              "2 Envoy messages above arrived with no turn to read them: read them and act on them.",
          },
        ]);
      })()
  );

  test(
    "each path dials only the servers of its own setting",
    inRow(async () => {
      const native = ["nats://native-a.example.com:4222", "nats://native-b.example.com:4222"];
      process.env.ENVOY_NATIVE_NATS_URL = native.join(",");
      const { envoy } = await start("own-servers");
      await until(
        "the native path's dial",
        rowProbe(() => dialled().length > 0)
      );
      expect(dialled()).toEqual([native]);
      await envoy.moveToRelay();
      await until(
        "the relay's dial",
        rowProbe(() => dialled().length > 1)
      );
      expect(dialled()).toEqual([native, RELAY]);
    })
  );

  test(
    "the native path dials each wss server of its setting, and the relay none of them",
    inRow(async () => {
      const native = wssServers();
      try {
        process.env.ENVOY_NATIVE_NATS_URL = native.setting;
        const { envoy } = await start("wss-servers");
        await until("a dial of each native server", rowProbe(native.areDialled));
        expect(dialled()).toEqual([]);
        await envoy.moveToRelay();
        await until(
          "the relay's dial",
          rowProbe(() => dialled().length > 0)
        );
        expect(dialled()).toEqual([RELAY]);
      } finally {
        native.stop();
      }
    })
  );
});

describe("a start whose records take long to read", () => {
  test(
    "opens the session's mail only after the read, as a new session's, and a tool called meanwhile waits for it",
    inRow(async () => {
      const held = Promise.withResolvers<void>();
      const journal = new ConfirmedJournal([
        earlierRow("custom", { customType: "another-plugin", data: {} }),
      ]);
      const envoy = new StandInEnvoy();
      const read = async (): Promise<void> => {
        const host = await bootRecordedHost("native-paced-read", journal, { native: envoy });
        journal.append("message", { message: { role: "user", content: "the first words" } });
        let isFollowed = false;
        const follow = host.follow(TOPIC).finally(() => {
          isFollowed = true;
        });
        await settle();
        expect(isFollowed).toBe(false);
        expect(envoy.requests).toEqual([]);
        expect(envoy.libraries).toEqual([]);
        held.resolve();
        await follow;
        expect(envoy.library.options.start.isNew).toBe(true);
        expect(envoy.library.changes.map(({ topic, kind }) => ({ topic, kind }))).toEqual([
          { topic: TOPIC, kind: "follow" },
        ]);
        expect(host.registrations).toEqual([]);
      };
      try {
        await withPacedReads(() => held.promise, read);
      } finally {
        held.resolve();
      }
    })
  );
});

describe("mail on the native path", () => {
  test(
    "sixteen messages that another session handled leave a running turn room for a person's message, and each shows once after it",
    inRow(async () => {
      const { host, envoy } = await start("handled-elsewhere");
      await host.startTurn();
      const mail = Array.from({ length: 16 }, (_, index) => `elsewhere ${index + 10}`);
      const words: HostWord[] = [];
      for (const name of mail) {
        const item = { mail: { handled_elsewhere: "yes" } } as const;
        void envoy.library.give(name, sessionMail(name), item).then((word) => words.push(word));
      }
      await until(
        "an answer to all but four",
        rowProbe(() => words.length === 12)
      );
      const raw = personMail();
      host.dispatch.stores(raw);
      const person = envoy.library.give("m-1", raw);
      await until(
        "Oh My Pi to queue the person's message",
        rowProbe(() => host.queued(RECORDED_MESSAGE))
      );
      expect(words).toHaveLength(12);

      await host.endTurn();
      expect(await person).toBe("handled");
      await host.beat();
      await until(
        "every message to show",
        rowProbe(() => mail.every((name) => host.shown(`words ${name}`).length > 0))
      );
      for (const name of mail) expect(host.shown(`words ${name}`)).toHaveLength(1);
      await until(
        "every answer",
        rowProbe(() => words.length === mail.length)
      );
      expect(new Set(words)).toEqual(new Set(["handled"]));
    })
  );

  test(
    "a saved message that another session handled shows on the relay after a restart, and starts no turn",
    inRow(async () => {
      const first = await start("elsewhere-relay");
      await first.host.startTurn();
      const mail = Array.from({ length: 5 }, (_, index) => `elsewhere ${index + 10}`);
      const item = { mail: { handled_elsewhere: "yes" } } as const;
      const given = mail.map((name) => first.envoy.library.give(name, sessionMail(name), item));
      expect(await given[4]).toBe("handled");

      const { host } = await startAgain(
        "elsewhere-relay-again",
        first.host,
        new StandInEnvoy("legacy")
      );
      await until(
        "the saved message to show",
        rowProbe(() => host.shown("words elsewhere 14").length > 0)
      );
      expect(host.shown("words elsewhere")).toHaveLength(1);
      expect(host.shown("words elsewhere 14")[0]?.options).toMatchObject({ triggerTurn: false });
    })
  );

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
    "a daemon role notice stays shown once after a restart past transport retention",
    inRow(async () => {
      const role = { role: "legion-legion-legion-1-architect", project: "LEGION" };
      const topic = `notifications.role.${role.role}`;
      const words = "production-verification-ended on LEGION-1";
      const payload = JSON.stringify({
        kind: "production-verification-ended",
        role: "architect",
        reason: "The delivery still needs a passing result for merge-storage.",
      });
      const first = {
        event: "1".repeat(32),
        key: "legion-outbox:54:1000000",
        copy: "2".repeat(64),
        digest: "3".repeat(64),
      };
      const another = {
        event: "4".repeat(32),
        key: "legion-outbox:59:1000000",
        copy: "5".repeat(64),
        digest: "6".repeat(64),
      };
      const give = async (envoy: StandInEnvoy, seq: bigint, publication = first) => {
        const envelope = {
          event_id: publication.event,
          source: "agent" as const,
          source_event_id: `source-${seq}`,
          topic,
          dedupe_key: publication.key,
          issued_at: Date.now(),
          payload_summary: words,
          payload,
          trace_id: `trace-${seq}`,
        };
        const answer = Promise.withResolvers<HostWord>();
        await envoy.library.options.host.give({
          kind: "copy",
          role,
          envelope,
          mail: {
            copy: publication.copy,
            seq,
            first_at: Date.now(),
            repeat: false,
            publication_digest: publication.digest,
            origin_subject: "envoy.roles.v1.send.daemon.legion",
            origin_project: role.project,
            body: JSON.stringify(envelope),
          },
          answer: answer.resolve,
        });
        return answer.promise;
      };

      const { host, envoy } = await start("verification-notice");
      expect(await give(envoy, 1n)).toBe("handled");
      expect(host.shown(words)).toHaveLength(1);
      const kept = host.journal().reopened();
      expect(kept.cards(words)).toHaveLength(1);
      const shownAt = Date.parse(kept.cards(words)[0]?.timestamp ?? "");
      await host.kill();

      setSystemTime(new Date(shownAt + 73 * HOUR));
      kept.leaveBranch();
      const { host: back, envoy: later } = await start(
        "verification-notice-restarted",
        new StandInEnvoy(),
        {},
        kept
      );
      expect(Date.now() - shownAt).toBeGreaterThan(72 * HOUR);
      expect(await give(later, 2n)).toBe("handled-before");
      expect(back.shown(words)).toEqual([]);
      expect(back.queuedCards()).toBe(0);
      expect(kept.cards(words)).toHaveLength(1);

      expect(await give(later, 3n, another)).toBe("handled");
      expect(back.shown(words)).toHaveLength(1);
      expect(kept.cards(words)).toHaveLength(2);
      await back.kill();

      const { host: successor, envoy: moved } = await start(
        "verification-notice-successor",
        new StandInEnvoy(),
        {},
        new ConfirmedJournal([], NEXT_SESSION)
      );
      expect(await give(moved, 2n)).toBe("handled");
      expect(successor.shown(words)).toHaveLength(1);
    })
  );

  test(
    "an agent's message that waits in a busy turn is on record before, and after a kill may be a repeat",
    inRow(async () => {
      const { host, envoy } = await start("card-in-a-turn");
      const raw = sessionMail("before the kill");
      const journal = host.journal();
      journal.hold((row) =>
        (hostRecordsFromEntry(row) ?? []).some((record) =>
          Bun.deepMatch({ kind: "hand-over" }, record)
        )
      );
      await host.startTurn();
      void envoy.library.give("m-1", raw);
      await until(
        "the program to save that it hands the message over",
        rowProbe(() => journal.waiting().length > 0)
      );
      expect(host.queuedCards()).toBe(0);
      journal.release();
      await until(
        "Oh My Pi to queue the message",
        rowProbe(() => host.queuedCards() === 1)
      );

      const { host: back, envoy: later } = await startAgain("card-after-a-kill", host);
      expect(await later.library.give("m-1", raw)).toBe("handled");
      const cards = back.shown("words before the kill").map(({ content }) => content);
      expect(cards).toEqual([expect.stringContaining(MAY_BE_A_REPEAT)]);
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

  test(
    "Dispatch hears that a person's message waits for the record, until the record takes it",
    inRow(async () => {
      const dispatch = new RecordedDispatch();
      const answer = dispatch.answer.bind(dispatch);
      const counts: number[] = [];
      dispatch.answer = (url, init) => {
        if (init?.method !== "PATCH" || !url.pathname.endsWith(`/agents/${RECORDED_SESSION}`)) {
          return answer(url, init);
        }
        const { held_messages: held } = JSON.parse(init.body?.toString() ?? "{}");
        if (held !== undefined) counts.push(held.count);
        return Response.json({ outcome: "changed" });
      };
      const { host, envoy } = await start("held", new StandInEnvoy(), { dispatch });
      const isReported = (...expected: readonly number[]) =>
        until(
          `the reports ${expected}`,
          rowProbe(() => Bun.deepEquals(counts, expected))
        );
      await isReported(0);

      const raw = personMail({ body: WORDS });
      dispatch.stores(raw);
      const journal = host.journal();
      journal.hold((row) => names(row, RECORDED_MESSAGE));
      const { elapse } = holdPlainTimeouts();
      const passes = async (ms: number): Promise<void> => {
        setSystemTime(new Date(Date.now() + ms));
        await elapse();
      };
      const word = envoy.library.give("m-1", raw);
      await until(
        "the message to wait for the record",
        rowProbe(() => journal.waiting().length > 0)
      );
      await passes(HELD_REPORT_AFTER_MS);
      await isReported(0, 1);

      journal.release();
      expect(await word).toBe("handled");
      await passes(HELD_REPORT_GAP_MS);
      await isReported(0, 1, 0);
      expect(host.typed.map(({ text }) => text)).toEqual([WORDS]);
    })
  );

  test.each([{ end: "stops" }, { end: "is left" }, { end: "moves to a new id with no notice" }])(
    "a session that $end while a person's message waits for the record leaves Dispatch's 1",
    async ({ end }) =>
      await inRow(async () => {
        const dispatch = new RecordedDispatch();
        const answer = dispatch.answer.bind(dispatch);
        const counts: number[] = [];
        dispatch.answer = (url, init) => {
          if (init?.method !== "PATCH" || !url.pathname.endsWith(`/agents/${RECORDED_SESSION}`)) {
            return answer(url, init);
          }
          const { held_messages: held } = JSON.parse(init.body?.toString() ?? "{}");
          if (held !== undefined) counts.push(held.count);
          return Response.json({ outcome: "changed" });
        };
        const { host, envoy } = await start(`held-${end}`, new StandInEnvoy(), { dispatch });
        const raw = personMail({ body: WORDS });
        dispatch.stores(raw);
        const journal = host.journal();
        journal.hold((row) => names(row, RECORDED_MESSAGE));
        const { elapse } = holdPlainTimeouts();
        const passes = async (ms: number): Promise<void> => {
          setSystemTime(new Date(Date.now() + ms));
          await elapse();
        };
        void envoy.library.give("m-1", raw);
        await until(
          "the message to wait for the record",
          rowProbe(() => journal.waiting().length > 0)
        );
        await passes(HELD_REPORT_AFTER_MS);
        await until(
          "the report of the held message",
          rowProbe(() => counts.at(-1) === 1)
        );
        await passes(HELD_REPORT_GAP_MS);

        if (end === "stops") await host.shutDown();
        else if (end === "is left") {
          await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "resume");
        } else {
          host.moveTo(new ConfirmedJournal([], NEXT_SESSION));
          await passes(HELD_REPORT_GAP_MS);
          await settle();
          await host.beat();
        }
        await passes(HELD_REPORT_DEADLINE_MS);
        await settle();
        expect(counts).toEqual([0, 1]);
      })()
  );

  test(
    "a person's message that this session took, with no end and no line in its record, is typed once",
    inRow(async () => {
      const { host, envoy } = await start("taken-before");
      const raw = personMail({ body: WORDS });
      host.dispatch.storesAccepted(raw);
      expect(await envoy.library.give("m-1", raw)).toBe("handled");
      expect(host.typed).toEqual([{ text: WORDS, tag: RECORDED_MESSAGE }]);
      expect(host.shown(WORDS)).toEqual([]);
    })
  );

  test.each([
    { first: "was handled", change: "a later edit time", isBusy: false, post: false },
    { first: "waits in a busy turn", change: "a later edit time", isBusy: true, post: false },
    { first: "was handled", change: "another recipient", isBusy: false, post: true },
  ])(
    "a frame that names a person's message that $first, with $change, is a card and no second turn",
    async ({ isBusy, post }) =>
      await inRow(async () => {
        const { host, envoy } = await start(`changed-frame-${isBusy}-${post}`);
        const raw = personMail({ body: WORDS, post });
        host.dispatch.stores(raw);
        if (isBusy) await host.startTurn();
        const first = envoy.library.give("m-1", raw);
        if (isBusy)
          await until(
            "Oh My Pi to queue the message",
            rowProbe(() => host.queued(RECORDED_MESSAGE))
          );
        else expect(await first).toBe("handled");

        const body = "words of the later frame";
        const editedAt = new Date(Date.now() + 1_000).toISOString();
        const changed = post
          ? personMail({ body, post, event: "later" })
              .replaceAll(`session:${RECORDED_SESSION}`, "session:ses_other")
              .replace(`agent.${RECORDED_SESSION}.`, "agent.ses_other.")
          : personMail({ body, editedAt, event: "later" });
        const later = envoy.library.give("m-2", changed);
        if (isBusy) {
          await until(
            "Oh My Pi to queue the later frame",
            rowProbe(() => host.queuedCards() + host.typed.length > 1)
          );
          await host.endTurn();
        }
        expect(await Promise.all([first, later])).toEqual(["handled", "handled"]);
        expect(host.typed).toEqual([{ text: WORDS, tag: RECORDED_MESSAGE }]);
        expect(host.shown(body)).toHaveLength(1);
        expect(host.dispatch.replies).toEqual([]);
      })()
  );

  test(
    "a quiet event shows from the moment that the program is a Legion controller",
    inRow(async () => {
      const { host, envoy } = await start("quiet-events");
      const author = { kind: "session", id: "ses_sender" };
      const quiet = (id: string, body: string): string => {
        const raw = JSON.parse(issueComment(id, body));
        const { event } = JSON.parse(raw.payload);
        const payload = { ...event.payload, author };
        return JSON.stringify({
          ...raw,
          topic: legacyDispatchIssueSubject("CORE-1", "comment.created"),
          payload: JSON.stringify({ ...event, actor: author, notify: false, payload }),
        });
      };
      const before = quiet(RECORDED_MESSAGE, "quiet before");
      expect(await envoy.library.give("m-1", before)).toBe("handled");
      envoyPluginInterface().roleClaim.controllerProcess = true;
      const since = quiet("55555555-5555-4555-8555-555555555555", "quiet since");
      expect(await envoy.library.give("m-2", since)).toBe("handled");
      expect(host.shown("quiet before")).toEqual([]);
      expect(host.shown("quiet since")).toHaveLength(1);
    })
  );

  test(
    "a side question that Envoy cut short is asked with its whole text",
    inRow(async () => {
      const asked: string[] = [];
      const { host, envoy } = await start("question-cut", new StandInEnvoy(), {
        runEphemeralTurn: async ({ promptText }) => {
          asked.push(promptText);
          return { replyText: "an answer" };
        },
      });
      const whole = "Which branch is this, and who merges it?";
      host.dispatch.stores(personMail({ mode: "btw", body: whole }));
      const cut = cutShort(personMail({ mode: "btw", body: "Which branch" }));
      expect(await envoy.library.give("m-1", cut)).toBe("handled");
      expect(asked).toEqual([expect.stringContaining(whole)]);
    })
  );

  test(
    "a side question that waits for Dispatch as Oh My Pi changes the conversation is not asked in the next one",
    inRow(async () => {
      const asked = Promise.withResolvers<"asked">();
      const { host, envoy } = await start("question-left", new StandInEnvoy(), {
        runEphemeralTurn: async () => {
          asked.resolve("asked");
          return { replyText: "an answer" };
        },
      });
      envoyPluginInterface().roleClaim.controllerProcess = true;
      const reading = Promise.withResolvers<void>();
      host.dispatch.readsWaitFor = reading.promise;
      const raw = personMail({ mode: "btw" });
      host.dispatch.stores(raw);
      const word = envoy.library.give("m-1", raw);
      await until(
        "the question to wait for Dispatch",
        rowProbe(() => host.dispatch.reads.length > 0)
      );
      host.moveTo(new ConfirmedJournal([], NEXT_SESSION));
      reading.resolve();
      expect(await Promise.race([word, asked.promise])).toBe("not-now");
    })
  );

  const carriedOut = (
    host: Partial<MailHarnessHost>,
    body: string,
    begin: (text: string) => Promise<void> = async () => undefined
  ) => {
    const subject = `notifications.agent.${RECORDED_SESSION}`;
    const rendered = renderInbound(personMail({ body }), RECORDED_SESSION, subject);
    const { delivery } = rendered;
    if (delivery === undefined) throw new Error("the message names its delivery");
    return createMailHarness(host as MailHarnessHost).carryOut(
      {
        delivery,
        identity: frameIdentity(RECORDED_SESSION, rendered),
        lines: [],
        rendered,
        startsTurn: true,
        subject,
      },
      begin
    );
  };

  test.each([
    { what: "a message", body: "Where is the dashboard?" },
    { what: "a command", body: "/cost" },
  ])(
    "$what that Oh My Pi prepares as it changes the conversation is neither begun nor typed into the next one",
    async ({ body }) => {
      let isHere = true;
      const begun: string[] = [];
      const typed: string[] = [];
      const host: Partial<MailHarnessHost> = {
        sessionId: RECORDED_SESSION,
        received: () => undefined,
        commandKind: (text) => (text.startsWith("/") ? "slash" : undefined),
        async prepareTurn() {
          isHere = false;
          return { content: body, pictures: [] };
        },
        requireHere() {
          if (!isHere) throw new Error("the conversation has changed");
        },
        async typeInput(turn) {
          typed.push(turn.body);
          return { isSubmitted: true, handled: "prompt", reply: undefined };
        },
        records: { took: () => undefined } as unknown as MailHarnessHost["records"],
        unwritten: { awaitTurn: () => undefined } as unknown as MailHarnessHost["unwritten"],
      };
      const placed = carriedOut(host, body, async (text) => {
        begun.push(text);
      });
      await expect(placed.admitted).rejects.toThrow("the conversation has changed");
      expect([begun, typed]).toEqual([[], []]);
    }
  );

  test.each([
    { what: "a message", body: "Where is the dashboard?", asks: 1 },
    { what: "a command that has started", body: "/cost", asks: 0 },
  ])("$what that waits at a heartbeat is asked for $asks times", async ({ body, asks }) => {
    const asked: string[] = [];
    const frames: Partial<UnwrittenFramesHost> = {
      sessionID: () => RECORDED_SESSION,
      settled: () => true,
      recordsAnswer: () => true,
      takesCardsBack: () => true,
      withdraw(tag) {
        asked.push(tag);
        return "given-back";
      },
      turnWithdrawn: () => undefined,
    };
    const unwritten = new UnwrittenFrames(frames as UnwrittenFramesHost);
    const placed = carriedOut(
      {
        sessionId: RECORDED_SESSION,
        received: () => undefined,
        commandKind: (text) => (text.startsWith("/") ? "slash" : undefined),
        prepareTurn: async () => ({ content: body, pictures: [] }),
        requireHere: () => undefined,
        async typeInput({ messageId }) {
          unwritten.turnSubmitted(messageId);
          return { isSubmitted: true, handled: "prompt", reply: undefined };
        },
        records: { took: () => undefined } as unknown as MailHarnessHost["records"],
        unwritten,
      },
      body
    );
    await placed.admitted;
    unwritten.handBackWithdrawn();
    unwritten.handBackWithdrawn();
    await expect(placed.effect).rejects.toThrow("gave the message back");
    expect(asked).toHaveLength(asks);
  });
});

describe("a skill sent as an Aside that waits while the session compacts", () => {
  const skill = { text: "/skill:summary", tag: RECORDED_MESSAGE };

  const waiting = async (path: "native" | "relay", label: string) => {
    const raw = personMail({ body: skill.text, mode: "aside" });
    const envoy = new StandInEnvoy(path === "native" ? "native" : "legacy");
    const { host } = await start(`compacts-${path}-${label}`, envoy);
    const deliver = (delivered = 1): (() => readonly unknown[]) => {
      if (path === "relay") {
        const inbox = host.relay(1, raw, { delivered });
        return () => host.settled(inbox);
      }
      host.dispatch.stores(raw);
      const answers: unknown[] = [];
      void envoy.library.give("m-1", raw).then((word) => answers.push(word));
      return () => answers;
    };
    await host.startTurn();
    const words = deliver();
    await until(
      "Oh My Pi to queue the skill",
      rowProbe(() => host.queued(RECORDED_MESSAGE))
    );
    await host.cutForCompaction();
    return { host, words, deliver };
  };

  describe.each([
    { path: "relay", handled: "done", later: "nak" },
    { path: "native", handled: "handled", later: "not-now" },
  ] as const)("on the $path path", ({ path, handled, later }) => {
    test(
      "is typed again where Oh My Pi gives it back, and stands in the conversation once",
      inRow(async () => {
        const { host, words } = await waiting(path, "given-back");
        await host.beat();
        await host.beat();
        expect(host.typed).toEqual([skill, skill]);
        expect(words()).toEqual([]);

        await host.endCompaction();
        await until(
          "the message's answer",
          rowProbe(() => words().length > 0)
        );
        expect(words()).toEqual([handled]);
        expect(reached(host)).toBe(1);
        expect(host.dispatch.replies).toEqual([]);
      })
    );

    test(
      "stays with a run that has taken it",
      inRow(async () => {
        const { host, words } = await waiting(path, "taken");
        host.loseQueued(RECORDED_MESSAGE);
        await host.beat();
        await host.beat();
        expect(host.typed).toEqual([skill]);
        expect(words()).toEqual([]);
        expect(host.dispatch.replies).toEqual([]);
      })
    );

    test(
      "is given up where Oh My Pi no longer has it, and its person is told once",
      inRow(async () => {
        const { host, words, deliver } = await waiting(path, "gone");
        host.dropQueued(RECORDED_MESSAGE);
        await host.beat();
        await until(
          "the message to go back",
          rowProbe(() => words().length > 0)
        );
        expect(words()).toEqual([later]);

        await host.endCompaction();
        const again = deliver(2);
        await until(
          "the second delivery's answer",
          rowProbe(() => again().length > 0)
        );
        expect(again()).toEqual([handled]);
        await until(
          "the person to be told",
          rowProbe(() => host.dispatch.replies.length > 0)
        );
        await host.beat();
        expect(host.typed).toEqual([skill]);
        expect(reached(host)).toBe(0);
        expect(host.dispatch.replies).toHaveLength(1);
      })
    );
  });
});

describe("an outage of the session's mail", () => {
  const linesOf = (host: RecordedTestHost): number =>
    host.journal().cards("").filter(isLine).length;

  test(
    "is not told while a message waits for the end of a tool call",
    inRow(async () => {
      const { host, envoy } = await start("waits-for-a-tool");
      const library = envoy.library.options.host;
      await host.startTurn();
      const word = envoy.library.give("m-1", sessionMail("during the call"));
      await until(
        "Oh My Pi to queue the message",
        rowProbe(() => host.queuedCards() === 1)
      );
      library.tellSession({ kind: "mail-silent", since: Date.now() });
      await settle();
      await host.beat();
      expect(host.queuedCards()).toBe(1);
      library.tellSession({ kind: "mail-answers" });
      await host.endTurn();
      expect(await word).toBe("handled");
      expect(await envoy.library.give("m-2", sessionMail("after the call"))).toBe("handled");
      await host.beat();
      expect(host.shown("words during the call")).toHaveLength(1);
      expect(linesOf(host)).toBe(2);
    })
  );
  const savesEnd = (row: Readonly<Record<string, unknown>>): boolean =>
    (hostRecordsFromEntry(row) ?? []).some((record) =>
      JSON.stringify(record).includes('"outage:over:')
    );

  test.each([
    { when: "before", isSaved: false },
    { when: "after", isSaved: true },
  ])(
    "has one line for its end, also where the program is killed $when that end is saved",
    async ({ when, isSaved }) =>
      await inRow(async () => {
        const { host, envoy } = await start(`outage-${when}`);
        envoy.library.options.host.tellSession({ kind: "mail-silent", since: Date.now() });
        await until(
          "the agent to have the line of the silence",
          rowProbe(() => linesOf(host) === 1)
        );
        const journal = host.journal();
        if (!isSaved) journal.hold(savesEnd);
        envoy.library.options.host.tellSession({ kind: "mail-answers" });
        await until(
          "the program to reach the kill",
          rowProbe(() =>
            isSaved ? journal.reopened().rows.some(savesEnd) : journal.waiting().length > 0
          )
        );
        expect(linesOf(host)).toBe(2);

        const { host: back, envoy: later } = await startAgain(`outage-again-${when}`, host);
        later.library.options.host.tellSession({ kind: "mail-answers" });
        await until(
          "the record to hold the end",
          rowProbe(() => back.journal().reopened().rows.some(savesEnd))
        );
        expect(await later.library.give("m-1", sessionMail("after the outage"))).toBe("handled");
        expect(back.shown("words after the outage")).toHaveLength(1);
        expect(linesOf(back)).toBe(3);
      })()
  );
});

describe("a CI event", () => {
  test(
    "each is a card of its own, and one without its text says which event it is and why",
    inRow(async () => {
      const { host, envoy } = await start("ci-events");
      const event = (label: string) =>
        sessionMail(label, { source: "envoy", source_session: undefined, topic: TOPIC });
      const ciWithoutText = {
        reason: "too_large",
        kind: "check_run",
        action: "completed",
        id: 4711,
        repository: "acme/widgets",
        commit: "abc1234",
      } as const;
      const words = [
        envoy.library.give("m-1", event("of the build")),
        envoy.library.give("m-2", event("of the reference"), { ciWithoutText }),
      ];
      expect(await Promise.all(words)).toEqual(["handled", "handled"]);
      expect(host.shown("words of the build")).toHaveLength(1);
      expect(host.shown("words of the reference")).toEqual([]);
      const [card, ...more] = host.shown("4711");
      expect(more).toEqual([]);
      expect(card?.content).toContain("acme/widgets at commit abc1234");
      expect(card?.content).not.toContain("words of the build");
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

describe("a role of the session", () => {
  const claimPastTheLimit = (host: RecordedTestHost) =>
    onPassClock(async (clock) => {
      const claim = host.takeRole("deployer");
      let isOver = false;
      void claim.finally(() => {
        isOver = true;
      });
      await clock.steppingUntil("the tool to stop waiting", () => isOver, 15_000, 500);
      return await claim;
    });

  const claimedAgain = async (label: string, options: RecordedHostOptions = {}) => {
    const { host, envoy } = await start(label, new StandInEnvoy(), options);
    await host.takeRole("deployer");
    envoy.roleAnswer = undefined;
    envoy.library.answerClaim({ kind: "lost" });
    await settleUntil(() => host.shown("role deployer").length > 0);
    expect(host.shown("role deployer")).toHaveLength(1);
    return { host, envoy };
  };

  const callBefore = async (host: RecordedTestHost, answer: () => void) => {
    let isOver = false;
    const call = host.takeRole("deployer").finally(() => {
      isOver = true;
    });
    await settleUntil(() => isOver);
    expect(isOver).toBe(false);
    answer();
    return await call;
  };

  test(
    "a session that comes back asks for its role, and takes it from nobody",
    inRow(async () => {
      const { host, envoy } = await start("role-taken");
      await host.takeRole("deployer");
      expect(envoy.library.taken).toEqual(["deployer"]);

      const { host: back, envoy: later } = await startAgain(
        "role-asked-for",
        host,
        new StandInEnvoy(),
        "all"
      );
      await until(
        "the session to claim its role",
        rowProbe(() => later.library.wanted.length + later.library.taken.length > 0)
      );
      expect(later.library.wanted).toEqual([{ role: "deployer", previous: undefined }]);
      expect(later.library.taken).toEqual([]);
      expect((await back.getRole("deployer")).details).toMatchObject({ holder: RECORDED_SESSION });
    })
  );

  test(
    "a session that comes back to a role of another one asks once and leaves it there",
    inRow(async () => {
      const { host } = await start("role-lost");
      await host.takeRole("deployer");

      const envoy = new StandInEnvoy();
      envoy.roleAnswer = { kind: "lost", holder: "ses_other" };
      const { host: back } = await startAgain("role-refused-again", host, envoy, "all");
      await until(
        "the session to give its claim back",
        rowProbe(() => envoy.library.released.length > 0)
      );
      await back.beat();
      expect(envoy.library.wanted.map(({ role }) => role)).toEqual(["deployer"]);
      expect(envoy.library.taken).toEqual([]);
    })
  );

  test(
    "a role asked for just before the program ended, which another session has now, is told in one line",
    inRow(async () => {
      const first = new StandInEnvoy();
      first.roleAnswer = undefined;
      const { host } = await start("role-asked", first);
      void host.takeRole("deployer");
      await settleUntil(() => first.library.taken.length > 0);
      expect(first.library.taken).toEqual(["deployer"]);

      const envoy = new StandInEnvoy();
      envoy.roleAnswer = { kind: "lost", holder: "ses_other" };
      const { host: back } = await startAgain("role-asked-again", host, envoy, "all");
      await until(
        "the agent to read of the role",
        rowProbe(() => back.shown("role deployer").length > 0)
      );
      await back.beat();
      await settle();
      expect(envoy.library.wanted.map(({ role }) => role)).toEqual(["deployer"]);
      expect(back.shown("role deployer")).toHaveLength(1);
      expect(back.shown("Session ses_other holds it now.")).toHaveLength(1);
    })
  );

  test(
    "a refused claim names the session that holds the role, and is given back",
    inRow(async () => {
      const envoy = new StandInEnvoy();
      envoy.roleAnswer = { kind: "lost", holder: "ses_other" };
      const { host } = await start("role-refused", envoy, { roleHolder: "ses_other" });
      const { isError, content } = await host.takeRole("deployer");
      expect(isError).toBe(true);
      expect(content.map(({ text }) => text)).toEqual([expect.stringContaining("ses_other")]);
      expect(envoy.library.released).toEqual(["deployer"]);
    })
  );

  test(
    "a session that a resume leaves gives its role back",
    inRow(async () => {
      const { host, envoy } = await start("role-resume");
      await host.takeRole("deployer");
      const [old] = envoy.libraries;
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "resume");
      await until(
        "the next session to open its mail",
        rowProbe(() => envoy.libraries.length === 2)
      );
      expect(old?.released).toEqual(["deployer"]);
      expect(old?.isClosed).toBe(true);
      expect(envoy.library.wanted).toEqual([]);
    })
  );

  test(
    "a claim that Envoy does not allow names no holder",
    inRow(async () => {
      const envoy = new StandInEnvoy();
      envoy.roleAnswer = { kind: "not-allowed" };
      const { host } = await start("role-not-allowed", envoy);
      const { isError, content } = await host.takeRole("deployer");
      expect(isError).toBe(true);
      expect(content.map(({ text }) => text)).toEqual([
        expect.not.stringContaining("held by session"),
      ]);
    })
  );

  test(
    "a lost role that is claimed again names no holder until Envoy has answered",
    inRow(async () => {
      const { host, envoy } = await start("role-claimed-again");
      await host.takeRole("deployer");
      const details = async () => (await host.getRole("deployer")).details;
      expect(await details()).toMatchObject({ holder: RECORDED_SESSION });
      envoy.roleAnswer = undefined;
      for (const kind of ["lost", "pending"] as const) {
        envoy.library.answerClaim({ kind });
        expect(await details()).toEqual({ role: "deployer", note: expect.any(String) });
      }
      expect(envoy.library.wanted).toEqual([{ role: "deployer", previous: undefined }]);
      envoy.library.answerClaim({ kind: "held" });
      expect(await details()).toMatchObject({ holder: RECORDED_SESSION });
    })
  );

  test(
    "a claim that is granted after the tool has stopped waiting is told",
    inRow(async () => {
      const envoy = new StandInEnvoy();
      envoy.roleAnswer = undefined;
      const { host } = await start("role-granted-late", envoy);
      expect((await claimPastTheLimit(host)).isError).toBe(true);
      expect(host.shown("role deployer")).toEqual([]);
      envoy.library.answerClaim({ kind: "held" });
      await settleUntil(() => host.shown("role deployer").length > 0);
      expect(host.shown("role deployer")).toHaveLength(1);
    })
  );

  test(
    "a call for a role that the host claims again succeeds once Envoy grants the claim",
    inRow(async () => {
      const { host, envoy } = await claimedAgain("role-again-granted");
      const { isError } = await callBefore(host, () => envoy.library.answerClaim({ kind: "held" }));
      expect(isError).not.toBe(true);
      expect(envoy.library.taken).toEqual(["deployer"]);
      expect((await host.getRole("deployer")).details).toMatchObject({ holder: RECORDED_SESSION });
    })
  );

  test(
    "a call for a role that the host claims again names the holder where Envoy refuses the claim",
    inRow(async () => {
      const refusal = { kind: "lost", holder: "ses_other" } as const;
      const { host, envoy } = await claimedAgain("role-again-refused", {
        roleHolder: refusal.holder,
      });
      const { isError, content } = await callBefore(host, () => {
        envoy.roleAnswer = refusal;
        envoy.library.answerClaim(refusal);
      });
      expect(isError).toBe(true);
      expect(content.map(({ text }) => text)).toEqual([expect.stringContaining(refusal.holder)]);
      expect(envoy.library.taken).toEqual(["deployer"]);

      await host.beat();
      expect(envoy.library.wanted).toHaveLength(1);
      await host.takeRole("deployer");
      expect(envoy.library.taken).toEqual(["deployer", "deployer"]);
    })
  );

  test(
    "a call for a role that the host claims again ends at its limit, and a later grant is told",
    inRow(async () => {
      const { host, envoy } = await claimedAgain("role-again-late");
      expect((await claimPastTheLimit(host)).isError).toBe(true);
      expect(envoy.library.taken).toEqual(["deployer"]);
      expect(host.shown("role deployer")).toHaveLength(1);
      envoy.library.answerClaim({ kind: "held" });
      await settleUntil(() => host.shown("role deployer").length > 1);
      expect(host.shown("role deployer")).toHaveLength(2);
    })
  );
});

describe("one list of topics", () => {
  test(
    "a topic that only the session's role brings leaves Envoy's list with the role, also after a restart",
    inRow(async () => {
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ deployer: [TOPIC] });
      const { host, envoy } = await start("role-topic");
      await host.takeRole("deployer");
      await settleUntil(() => envoy.library.changes.length > 0);
      expect(envoy.library.changes).toMatchObject([{ topic: TOPIC, kind: "follow" }]);

      const next = new StandInEnvoy();
      next.roleAnswer = { kind: "lost", holder: "ses_other" };
      await startAgain("role-topic-left", host, next, "all");
      await settleUntil(() => next.library.changes.length > 0);
      expect(next.library.changes).toMatchObject([{ topic: TOPIC, kind: "unfollow" }]);
    })
  );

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

  test(
    "a topic followed on the native path is registered when the session starts again on the relay",
    inRow(async () => {
      const { host } = await start("followed");
      await host.follow(TOPIC);
      const { host: back } = await startAgain(
        "followed-on-the-relay",
        host,
        new StandInEnvoy("legacy"),
        "all"
      );
      await until(
        "the registration at the listener",
        rowProbe(() => back.registrations.length > 0)
      );
      expect(back.registrations.at(-1)?.topics).toContain(TOPIC);
    })
  );
});

test(
  "an unfollow that names one of a topic's two spellings ends both, and neither comes back after a restart",
  inRow(async () => {
    const short = "notifications.dispatch.issue.LEGION-7";
    const full = "notifications.dispatch.issue.LEGION.LEGION-7";
    const { host, envoy } = await start("two-spellings");
    await host.follow([short, full]);
    const followed = envoy.library.changes.length;
    expect((await host.unfollow(short)).details).toEqual({ removed: [short, full], kept: [] });
    expect(envoy.library.changes.slice(followed)).toMatchObject([
      { topic: short, kind: "unfollow" },
      { topic: full, kind: "unfollow" },
    ]);
    const { host: back, envoy: next } = await startAgain(
      "two-spellings-again",
      host,
      new StandInEnvoy(),
      "all"
    );
    expect((await back.callTool("envoy_unsubscribe", {})).details).toEqual({
      removed: [],
      kept: [RECORDED_AGENT],
    });
    expect(next.library.changes).toEqual([]);
  })
);

describe("a topic followed before Envoy has given a list", () => {
  const OTHER = "notifications.team.beta";

  const savesAnswer = ({ rows }: ConfirmedJournal): boolean =>
    nativeNewsIn(rows).some(({ answered }) => answered !== undefined);

  const startUnlisted = async (label: string, options: RecordedHostOptions = {}) => {
    const earlier = new ConfirmedJournal();
    earlier.append("message", { message: { role: "user", content: "earlier words" } });
    const started = await start(label, new StandInEnvoy(), options, earlier.reopened("all"));
    expect(await started.envoy.library.options.host.wholeList()).toBe("not-known");
    return started;
  };

  const registered = async (host: RecordedTestHost): Promise<void> => {
    await until(
      "the listener's answer to be saved",
      rowProbe(() => host.registrations.length > 0 && savesAnswer(host.journal()))
    );
    expect(host.registrations.at(-1)?.topics).toContain(TOPIC);
    const own = followsIn(host.journal().rows)?.topics ?? [];
    expect(own).toContain(TOPIC);
    expect(own).not.toContain(OTHER);
  };

  const expectsNoOther = (host: RecordedTestHost): void => {
    expect(host.registrations.at(-1)?.topics).not.toContain(OTHER);
    expect(host.listed(OTHER)).toBe(false);
  };

  const onTheRelay = async (
    label: string,
    host: RecordedTestHost,
    options: RecordedHostOptions = {}
  ) => {
    const envoy = new StandInEnvoy("legacy");
    const { host: back } = await startAgain(label, host, envoy, "all", options);
    await registered(back);
    return back;
  };

  test.each([
    ["a move", true, false],
    ["a restart", false, true],
    ["a move and a restart at a listener that has lost its list", true, true],
  ] as const)(
    "is registered on the relay after %s, and one that was taken back is released there",
    async (_how, isMoved, isRestarted) =>
      await inRow(async () => {
        const options = { followedAtListener: [OTHER] };
        const { host, envoy } = await startUnlisted(`unlisted-${isMoved}-${isRestarted}`, options);
        await host.follow(TOPIC);
        await host.follow(OTHER);
        await host.unfollow(OTHER);
        if (isMoved) {
          await envoy.moveToRelay();
          await registered(host);
          expectsNoOther(host);
        }
        if (!isRestarted) return;
        const back = await onTheRelay(`listed-${isMoved}`, host, isMoved ? {} : options);
        expectsNoOther(back);
      })()
  );

  test.each([
    ["with a list", "listed", start],
    ["before the list came", "unlisted", startUnlisted],
  ] as const)(
    "a topic that the agent named itself stays when it ends the wider form after a restart, %s",
    async (_when, label, begin) =>
      await inRow(async () => {
        const wide = `${TOPIC}.>`;
        const { host } = await begin(`named-${label}`);
        expect((await host.follow(wide)).details).toEqual({
          added: [TOPIC, wide],
          already: [],
          refused: [],
          warnings: [],
        });
        expect((await host.follow(TOPIC)).details).toMatchObject({ added: [], already: [TOPIC] });
        const { host: back, envoy } = await startAgain(
          `named-again-${label}`,
          host,
          new StandInEnvoy(),
          "all"
        );
        expect((await back.unfollow(wide)).details).toEqual({ removed: [wide], kept: [] });
        expect(envoy.library.changes.map(({ topic, kind }) => ({ topic, kind }))).toEqual([
          { topic: wide, kind: "unfollow" },
        ]);
      })()
  );

  test(
    "is the session's own after a restart on the native path, which ends it at Envoy",
    inRow(async () => {
      const { host } = await startUnlisted("unlisted-native");
      await host.follow(TOPIC);
      const { host: back, envoy } = await startAgain(
        "unlisted-native-again",
        host,
        new StandInEnvoy(),
        "all"
      );
      const mail = sessionMail("to the topic", { topic: TOPIC });
      expect(await envoy.library.give("m-1", mail)).toBe("handled");
      expect(back.shown("words to the topic")).toHaveLength(1);
      await back.unfollow(TOPIC);
      expect(envoy.library.changes.map(({ topic, kind }) => ({ topic, kind }))).toEqual([
        { topic: TOPIC, kind: "unfollow" },
      ]);
    })
  );

  test.each([
    ["only a subagent follows", false],
    ["belongs to a role that another session holds now", true],
  ] as const)("is not the session's own where it %s", async (_whose, isOfRole) => {
    await inRow(async () => {
      if (isOfRole) process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ "ops-owner": [OTHER] });
      const { host, envoy } = await startUnlisted(`borrowed-${isOfRole}`);
      if (isOfRole) await host.takeRole("ops-owner");
      else {
        const { relay, child } = subagentOf(RECORDED_SESSION);
        await relay.subscribe(child, [OTHER]);
      }
      await host.follow(TOPIC);
      expect(envoy.library.changes.map(({ topic }) => topic).sort()).toEqual([TOPIC, OTHER]);
      const back = await onTheRelay(`not-own-${isOfRole}`, host, { roleHolder: "ses_other" });
      if (!isOfRole) expectsNoOther(back);
    })();
  });

  test(
    "is told once on the relay where no stream carries it",
    inRow(async () => {
      const { host } = await startUnlisted("unlisted-warned");
      await host.follow(TOPIC);
      const line = uncapturedTopicWarning(TOPIC, RECORDED_SESSION);
      const options = { uncaptured: [TOPIC] };
      const back = await onTheRelay("unlisted-warned-relay", host, options);
      const before = back.registrations.length;
      await back.follow("notifications.team.gamma");
      expect(back.registrations.length).toBeGreaterThan(before);
      expect(back.shown(line)).toHaveLength(1);
      const again = await onTheRelay("unlisted-warned-again", back, options);
      await settle();
      expect(again.shown(line)).toEqual([]);
    })
  );
});

describe("a move from the relay to the native path", () => {
  const lost = hostRecord(
    { sessionId: RECORDED_SESSION, journalId: RECORDED_SESSION },
    "native-session",
    { recordLostAt: 1 },
    1
  );
  test.each([
    { of: "followed nothing", records: [], given: [] },
    { of: "lost its records", records: [lost], given: "not-known" as const },
  ])(
    "the whole list of a session that $of is $given",
    async ({ of, records, given }) =>
      await inRow(async () => {
        const earlier = new ConfirmedJournal([
          earlierRow("custom", { customType: HOST_RECORD_ENTRY, data: { records } }),
        ]);
        earlier.append("message", { message: { role: "user", content: "earlier words" } });
        const envoy = new StandInEnvoy("legacy");
        const { host } = await start(of.replaceAll(" ", "-"), envoy, {}, earlier.reopened("all"));
        await settlement(host, host.relay(1, sessionMail("from the relay")));
        await until(
          "the record to hold the relay's position",
          rowProbe(() => host.journal().rows.some((row) => names(row, '"kind":"relay-position"')))
        );
        await envoy.moveToNative();
        await until(
          "the session to open its mail",
          rowProbe(() => envoy.libraries.length > 0)
        );
        expect(await envoy.library.options.host.wholeList()).toEqual(given);
      })()
  );

  const runsAcrossTheMove = [
    { kind: "a side question", mail: { mode: "btw", body: "Which branch is this?" }, reports: 0 },
    {
      kind: "a shell command",
      mail: { body: "!echo run >> runs; while [ ! -f go ]; do sleep 0.01; done" },
      reports: 1,
    },
    { kind: "a slash command", mail: { body: "/branch" }, reports: 0 },
  ] as const;
  test.each(
    (["native", "relay"] as const).flatMap((next) =>
      runsAcrossTheMove.map((work) => ({ ...work, next }))
    )
  )(
    "$kind that runs as the path moves to the $next path is done once and has one answer",
    async ({ kind, mail, reports, next }) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const runs = join(cwd, "runs");
        const finished = Promise.withResolvers<void>();
        const carryOut = async () => {
          appendFileSync(runs, "run\n");
          await finished.promise;
        };
        const envoy = new StandInEnvoy(next === "native" ? "legacy" : "native");
        const label = `${kind.replaceAll(" ", "-")}-to-${next}`;
        const { host } = await start(label, envoy, {
          cwd,
          runEphemeralTurn: async () => {
            await carryOut();
            return { replyText: "main" };
          },
          sendUserInput: async () => {
            await carryOut();
            return { handled: "command", output: "main" };
          },
        });
        const raw = personMail(mail);
        host.dispatch.stores(raw);
        if (next === "native") host.relay(1, raw);
        else void envoy.library.give("m-1", raw).catch(() => undefined);
        await until(
          "the first path to begin it",
          rowProbe(() => existsSync(runs))
        );
        if (next === "native") {
          await envoy.moveToNative();
          await until(
            "the session to open its mail",
            rowProbe(() => envoy.libraries.length > 0)
          );
        } else {
          await envoy.moveToRelay();
          await until(
            "the registration at the listener",
            rowProbe(() => host.registrations.length > 0)
          );
        }

        let isAnswered = false;
        const inbox = next === "relay" ? host.relay(1, raw) : undefined;
        const word = (
          inbox === undefined
            ? envoy.library.give("m-1", raw)
            : settlement(host, inbox).then(() => host.settled(inbox).join())
        ).finally(() => {
          isAnswered = true;
        });
        await settleUntil(() => isAnswered);
        expect(isAnswered).toBe(false);
        const behind = sessionMail("behind it");
        if (next === "native") expect(await envoy.library.give("m-2", behind)).toBe("handled");
        else await settlement(host, host.relay(2, behind));
        expect(host.shown("words behind it")).toHaveLength(1);
        writeFileSync(join(cwd, "go"), "");
        finished.resolve();
        expect(await word).toBe(next === "native" ? "handled" : "done");
        await until(
          "the person to be answered",
          rowProbe(() => host.dispatch.replies.length > 0)
        );
        await settle();
        expect(readFileSync(runs, "utf8")).toBe("run\n");
        expect(host.dispatch.replies).toHaveLength(1);
        expect(host.shown(mail.body)).toHaveLength(reports);
      })()
  );

  test.each([
    ["its save", "save"],
    ["its whole text", "read"],
  ] as const)(
    "a side question that waits for %s as the path moves is asked once, and its person reads one answer",
    async (_, held) =>
      await inRow(async () => {
        let asked = 0;
        const envoy = new StandInEnvoy("legacy");
        const { host } = await start(`side-question-${held}-at-the-move`, envoy, {
          runEphemeralTurn: async () => {
            asked += 1;
            return { replyText: "main" };
          },
        });
        const mail = JSON.parse(personMail({ mode: "btw", body: "Which branch is this?" }));
        const payload = JSON.parse(mail.payload);
        if (held === "read") payload.event.payload.body_truncated = true;
        const raw = JSON.stringify({ ...mail, payload: JSON.stringify(payload) });
        host.dispatch.stores(raw);
        const reading = Promise.withResolvers<void>();
        const journal = host.journal();
        if (held === "read") host.dispatch.readsWaitFor = reading.promise;
        else journal.hold((row) => names(row, '"kind":"hand-over"'));
        host.relay(1, raw);
        await until(
          "the side question to wait",
          rowProbe(() => (held === "read" ? host.dispatch.reads : journal.waiting()).length > 0)
        );
        await envoy.moveToNative();
        await until(
          "the relay to end",
          rowProbe(() => natsState.closedNames.length > 0)
        );
        journal.release();
        await until(
          "the session to open its mail",
          rowProbe(() => envoy.libraries.length > 0)
        );

        reading.resolve();
        expect(await envoy.library.give("m-1", raw)).toBe("handled");
        await until(
          "the person to be answered",
          rowProbe(() => host.dispatch.replies.length > 0)
        );
        await settle();
        expect(asked).toBe(1);
        expect(host.dispatch.replies.map(({ body }) => body.error)).toEqual([undefined]);
      })()
  );

  test.each(["native", "relay"] as const)(
    "a shell command whose start is being saved as the path moves to the %s path runs once, and its person reads one answer",
    async (next) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const envoy = new StandInEnvoy(next === "native" ? "legacy" : "native");
        const { host } = await start(`shell-start-to-${next}`, envoy, { cwd });
        const raw = personMail({ body: "!echo run >> runs" });
        host.dispatch.stores(raw);
        const journal = host.journal();
        journal.hold((row) => names(row, '"state":"started"'));
        if (next === "native") host.relay(1, raw);
        else void envoy.library.give("m-1", raw);
        await until(
          "the start to wait for its save",
          rowProbe(() => journal.waiting().length > 0)
        );
        const moved = next === "native" ? envoy.moveToNative() : envoy.moveToRelay();
        await until(
          "the first path to end",
          rowProbe(() =>
            next === "native" ? natsState.closedNames.length > 0 : envoy.library.isClosed
          )
        );
        await settle();
        journal.release();
        await moved;

        if (next === "native") {
          await until(
            "the session to open its mail",
            rowProbe(() => envoy.libraries.length > 0)
          );
          expect(await envoy.library.give("m-1", raw)).toBe("handled");
        } else {
          await until(
            "the registration at the listener",
            rowProbe(() => host.registrations.length > 0)
          );
          const inbox = host.relay(1, raw);
          await settlement(host, inbox);
          expect(host.settled(inbox)).toEqual(["done"]);
        }
        await settle();
        expect(readFileSync(join(cwd, "runs"), "utf8")).toBe("run\n");
        expect(host.dispatch.replies.map(({ body }) => body.command_outcome)).toEqual(["ran"]);
      })()
  );

  test(
    "a new conversation runs a command that was sent before its records opened, once",
    inRow(async () => {
      const cwd = workDirectory();
      const startedAt = Date.now() - 30_000;
      const activation = earlierRow("custom", { customType: "session_activation" }, startedAt);
      const journal = new ConfirmedJournal([activation]);
      const { host, envoy } = await start("sent-before", new StandInEnvoy(), { cwd }, journal);
      const raw = personMail({ body: "!echo run >> runs", issuedAt: startedAt + 10_000 });
      host.dispatch.stores(raw);
      expect(await envoy.library.give("m-1", raw)).toBe("handled");
      await until(
        "its person to be answered",
        rowProbe(() => host.dispatch.replies.length > 0)
      );
      expect(host.dispatch.replies.map(({ body }) => body.command_outcome)).toEqual(["ran"]);
      expect(readFileSync(join(cwd, "runs"), "utf8")).toBe("run\n");
    })
  );

  test.each([
    { state: "has not read the first line", since: "nothing", lines: 1 },
    { state: "has read the first line", since: "an answer", lines: 2 },
    { state: "no longer sees the first line", since: "a-clear", lines: 2 },
  ])(
    "one loss that Envoy tells twice is told $lines times to an agent that $state",
    async ({ since, lines }) =>
      await inRow(async () => {
        const { host, envoy } = await start(`loss-after-${since}`);
        const at = Date.now() - HOUR;
        const tell = (gap_id: string) => {
          const word = Promise.withResolvers<HostWord>();
          const gap = { gap_id, kind: "lost", session: RECORDED_SESSION, since: at } as const;
          envoy.library.options.host.give({
            kind: "gap",
            gap: { ...gap, mailbox_id: "mailbox-a" },
            answer: word.resolve,
          });
          return word.promise;
        };
        expect(await tell("a".repeat(32))).toBe("handled");
        if (since === "an answer")
          host.journal().append("message", { message: { role: "assistant", stopReason: "stop" } });
        if (since === "a-clear") host.journal().append("reset_boundary", {});
        expect(await tell("b".repeat(32))).toBe(lines === 1 ? "handled-before" : "handled");
        expect(host.shown("may be missing")).toHaveLength(lines);
      })()
  );

  const queuedAtTheMove = async (label: string, body = WORDS) => {
    const envoy = new StandInEnvoy("legacy");
    const { host } = await start(label, envoy);
    const raw = personMail({ body });
    host.dispatch.stores(raw);
    await host.startTurn();
    host.relay(1, raw);
    await until(
      "Oh My Pi to queue the message",
      rowProbe(() => host.queued(RECORDED_MESSAGE))
    );
    await envoy.moveToNative();
    await until(
      "the session to open its mail",
      rowProbe(() => envoy.libraries.length > 0)
    );
    await settle();
    return { host, envoy, raw };
  };

  const AGAIN = { isBusy: true, mode: "steer", isDispatchSlow: false } as const;
  test.each([
    { ...AGAIN, comes: "in the same turn" },
    { ...AGAIN, comes: "after that turn", isBusy: false },
    { ...AGAIN, comes: "in the same turn as an Aside", mode: "aside" as const },
    { ...AGAIN, comes: "as Dispatch answers slowly", isDispatchSlow: true },
  ])(
    "a person's message that waits in Oh My Pi's queue as the path moves, and comes again $comes, is one turn",
    async ({ comes, isBusy, mode, isDispatchSlow }) =>
      await inRow(async () => {
        const label = `queued-at-the-move-${comes.replaceAll(" ", "-")}`;
        const { host, envoy } = await queuedAtTheMove(label);
        if (!isBusy) {
          await host.endTurn();
          await settle();
        }
        const accept = isDispatchSlow ? holdRequest(host.dispatch, "/accept") : undefined;
        const word = envoy.library.give("m-1", personMail({ body: WORDS, mode }));
        await settleUntil(() => host.typed.length > 1 || accept?.isAsked() === true);
        if (isBusy) await host.endTurn();
        accept?.letGo();
        expect(await word).toMatch(/^handled(-before)?$/);
        expect(host.typed).toEqual([{ text: WORDS, tag: RECORDED_MESSAGE }]);
        expect(typedRows(host.journal())).toHaveLength(1);
        expect(host.shown(WORDS)).toEqual([]);
        expect(host.dispatch.replies).toEqual([]);
      })()
  );

  test(
    "a Stop after Oh My Pi wrote a message that had waited as the path moved does not say that it did not run",
    inRow(async () => {
      const { host, envoy, raw } = await queuedAtTheMove("stopped-after-the-move");
      const accept = holdRequest(host.dispatch, "/accept");
      const word = envoy.library.give("m-1", raw);
      await settle();
      await host.step();
      expect(typedRows(host.journal())).toHaveLength(1);
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the Stop's answer",
        rowProbe(() => host.stopAnswers().length > 0)
      );
      expect(withdrawn()).toEqual([]);
      accept.letGo();
      expect(await word).toMatch(/^handled/);
      expect(host.shown(WORDS)).toEqual([]);
    })
  );

  test(
    "a text that a person corrected while the skill it replaces waits in Oh My Pi's queue shows after the move",
    inRow(async () => {
      const { host, envoy } = await queuedAtTheMove("corrected-at-the-move", "/skill:summary");
      const editedAt = new Date(Date.now() + 1_000).toISOString();
      const corrected = personMail({ body: WORDS, event: "later", editedAt });
      host.dispatch.stores(corrected);
      const word = envoy.library.give("m-1", corrected);
      await settle();
      await host.endTurn();
      expect(await word).toBe("handled");
      const turns = typedRows(host.journal()).filter((row) => names(row, WORDS));
      expect(host.shown(WORDS).length + turns.length).toBe(1);
    })
  );

  test(
    "a person's message that Oh My Pi's queue loses after the path has moved is typed again",
    inRow(async () => {
      const { host, envoy, raw } = await queuedAtTheMove("lost-after-the-move");
      const word = envoy.library.give("m-1", raw);
      await settle();
      host.dropQueued(RECORDED_MESSAGE);
      await host.endTurn();
      await host.beat();
      await host.beat();
      const first = await word;
      const last = first === "not-now" ? await envoy.library.give("m-1", raw) : first;
      expect(last).toBe("handled");
      expect(typedRows(host.journal())).toHaveLength(1);
      expect(host.shown(WORDS)).toEqual([]);
    })
  );

  const waitingAtTheMove = async (
    label: string,
    words: string,
    options: RecordedHostOptions = {}
  ): Promise<RecordedTestHost> => {
    const envoy = new StandInEnvoy("legacy");
    const { host } = await start(label, envoy, options);
    const picture = holdRequest(host.dispatch, "first-shot");
    const raw = personMail({
      body: `${words}\n\n![first-shot.png](dispatch://LEGION-1/artifact/first-shot@v1)`,
    });
    host.relay(1, raw);
    await until("the picture to be asked for", rowProbe(picture.isAsked));
    await envoy.moveToNative();
    await until(
      "the session to open its mail",
      rowProbe(() => envoy.libraries.length > 0)
    );
    picture.letGo();
    expect(await envoy.library.give("m-1", raw)).toBe("handled");
    await settle();
    return host;
  };

  test(
    "an accepted message that waits for its picture as the path moves is the person's turn once, and nobody reads that the session closed",
    inRow(async () => {
      const host = await waitingAtTheMove("accepted-at-the-move", WORDS);
      expect(host.typed.map(({ tag }) => tag)).toEqual([RECORDED_MESSAGE]);
      expect(host.dispatch.replies).toEqual([]);
    })
  );

  test(
    "a slash command that waits for its picture as the path moves runs once, and its person reads one answer",
    inRow(async () => {
      let runs = 0;
      const host = await waitingAtTheMove("slash-command-at-the-move", "/branch", {
        sendUserInput: async () => {
          runs += 1;
          return { handled: "command", output: "main" };
        },
      });
      await until(
        "the person to be answered",
        rowProbe(() => host.dispatch.replies.length > 0)
      );
      await settle();
      expect(runs).toBe(1);
      expect(host.dispatch.replies.map(({ body }) => body.command_outcome)).toEqual(["ran"]);
    })
  );

  test.each([
    { who: "an agent", mail: () => sessionMail("in the turn"), words: "words in the turn" },
    { who: "a person", mail: () => personMail({ body: "Which turn?" }), words: "Which turn?" },
    {
      who: "a person with a skill",
      mail: () => personMail({ body: "/skill:summary" }),
      words: "/skill:summary",
    },
  ])(
    "a message of $who that the relay queued in a busy turn shows once after the move",
    async ({ who, mail, words }) =>
      await inRow(async () => {
        const envoy = new StandInEnvoy("legacy");
        const { host } = await start(`queued-for-${who.replaceAll(" ", "-")}-at-the-move`, envoy);
        const raw = mail();
        await host.startTurn();
        host.relay(1, raw);
        await until(
          "Oh My Pi to queue the message",
          rowProbe(() => host.queuedCards() === 1 || host.queued(RECORDED_MESSAGE))
        );
        await envoy.moveToNative();
        await until(
          "the session to open its mail",
          rowProbe(() => envoy.libraries.length > 0)
        );

        let isAnswered = false;
        const word = envoy.library.give("m-1", raw).finally(() => {
          isAnswered = true;
        });
        await settleUntil(() => isAnswered);
        expect(isAnswered).toBe(false);
        await host.endTurn();
        expect(await word).toBe("handled");
        const typed = host.typed.filter(({ text }) => text.includes(words));
        expect([...host.shown(words), ...typed]).toHaveLength(1);
        expect(host.dispatch.replies).toEqual([]);
      })()
  );

  test.each(
    [
      { who: "an agent", mail: () => sessionMail("in the turn"), words: "words in the turn" },
      { who: "a person", mail: () => personMail({ body: "Which turn?" }), words: "Which turn?" },
      {
        who: "a person with a skill",
        mail: () => personMail({ body: "/skill:summary" }),
        words: "/skill:summary",
      },
    ].flatMap((kind) => [
      { ...kind, comes: "in the same turn", isBusy: true },
      { ...kind, comes: "after that turn", isBusy: false },
    ])
  )(
    "a message of $who that waits in a busy turn as the path moves to the relay, and comes again there $comes, shows once",
    async ({ who, mail, words, isBusy }) =>
      await inRow(async () => {
        const envoy = new StandInEnvoy("native");
        const label = `back-to-the-relay-${who.replaceAll(" ", "-")}-${isBusy}`;
        const { host } = await start(label, envoy);
        const raw = mail();
        host.dispatch.stores(raw);
        await host.startTurn();
        void envoy.library.give("m-1", raw).catch(() => undefined);
        await until(
          "Oh My Pi to queue the message",
          rowProbe(() => host.queuedCards() === 1 || host.queued(RECORDED_MESSAGE))
        );
        await envoy.moveToRelay();
        await until(
          "the registration at the listener",
          rowProbe(() => host.registrations.length > 0)
        );
        if (!isBusy) {
          await host.endTurn();
          await settle();
        }
        const inbox = host.relay(1, raw);
        await settle();
        if (isBusy) await host.endTurn();
        await settlement(host, inbox);
        await host.beat();
        await settle();
        const turns = typedRows(host.journal()).filter((row) => names(row, words));
        expect({
          settled: host.settled(inbox),
          showings: host.shown(words).length + turns.length,
          replies: host.dispatch.replies.map(({ body }) => body),
        }).toEqual({ settled: ["done"], showings: 1, replies: [] });
      })()
  );

  test(
    "a skill that the native path queued runs, or its person hears that it did not, after two moves in one turn",
    inRow(async () => {
      const envoy = new StandInEnvoy("native");
      const { host } = await start("skill-over-two-moves", envoy);
      const raw = personMail({ body: "/skill:summary" });
      host.dispatch.stores(raw);
      await host.startTurn();
      void envoy.library.give("m-1", raw).catch(() => undefined);
      await until(
        "Oh My Pi to queue the skill",
        rowProbe(() => host.queued(RECORDED_MESSAGE))
      );
      await envoy.moveToRelay();
      await until(
        "the registration at the listener",
        rowProbe(() => host.registrations.length > 0)
      );
      const [first] = envoy.libraries;
      await envoy.moveToNative();
      await until(
        "the next native path to open",
        rowProbe(() => envoy.library !== first)
      );

      const word = envoy.library.give("m-1", raw);
      const outcomes = (): number =>
        typedRows(host.journal()).length + host.dispatch.replies.length;
      await host.endTurn();
      expect(await word).toMatch(/^handled/);
      await until(
        "the skill to run or its person to hear of it",
        rowProbe(() => outcomes() > 0)
      );
      await settle();
      expect(outcomes()).toBe(1);
    })
  );

  test(
    "the list moves whole, a message that was handled does not come back, and a new one shows",
    inRow(async () => {
      const envoy = new StandInEnvoy("legacy");
      const { host } = await start("from-the-relay", envoy);
      await host.follow(TOPIC);
      const raw = sessionMail("on the relay");
      const inbox = host.relay(1, raw);
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      const registrations = host.registrations.length;

      await envoy.moveToNative();
      await until(
        "the session to open its mail",
        rowProbe(() => envoy.libraries.length > 0)
      );
      await settle();
      const { library } = envoy;
      const list = await library.options.host.wholeList();
      expect(list === "not-known" ? list : list.map(({ topic }) => topic)).toEqual([
        RECORDED_AGENT,
        TOPIC,
      ]);
      expect(await library.give("m-1", raw)).toBe("handled-before");
      expect(host.shown("words on the relay")).toHaveLength(1);
      expect(await library.give("m-2", sessionMail("on the native path"))).toBe("handled");
      expect(host.shown("words on the native path")).toHaveLength(1);
      expect(host.registrations).toHaveLength(registrations);
    })
  );
});

const FIRST_LIST = {
  topics: [],
  leavesOut: [],
  at: { logId: "log-a", listSeq: 1n, write: "write-a" },
};

function subagentOf(session: string, answer: SubagentTopicTarget["deliver"] = () => undefined) {
  const relay = resolveSubagentTopicRelay(`/sessions/${session}/Scout.jsonl`, "ses_child");
  if (relay === undefined) throw new Error("the session has no relay for its subagents");
  const mail: string[] = [];
  const child: SubagentTopicTarget = {
    topics: new Map(),
    open: () => true,
    deliver: (frame, direct, writtenLate) => {
      mail.push(frame.data);
      return answer(frame, direct, writtenLate);
    },
  };
  return { relay, child, mail };
}

test(
  "a new conversation whose program dies before its record names the one before it names that one at its next start",
  inRow(async () => {
    const { host } = await start("new-conversation-dies");
    const next = new ConfirmedJournal([], NEXT_SESSION);
    next.hold((row) => JSON.stringify(row).includes('"native-session"'));
    void host.switchTo(next, "new");
    await until(
      "the record to wait",
      rowProbe(() => next.waiting().length > 0)
    );
    const { envoy } = await startAgain("new-conversation-again", host);
    expect(envoy.requests.map(({ replaces }) => replaces)).toEqual([[RECORDED_SESSION]]);
    expect(envoy.library.options.start.replaced).toEqual([{ session: RECORDED_SESSION }]);
  })
);
test.each([
  { kept: "on the disk", went: "a person has gone back to", hasReturned: true },
  { kept: "on the disk", went: "nobody has gone back to", hasReturned: false },
  { kept: "in a database", went: "a person has gone back to", hasReturned: true },
  { kept: "in a database", went: "nobody has gone back to", hasReturned: false },
])(
  "a new conversation that Envoy has not answered, kept $kept and opened again, names the one before it only where nobody went back: $went it",
  ({ kept, hasReturned }) =>
    inRow(async () => {
      const stored = new Map<string, string>();
      const options = {
        sessionDirectory: configDirectory,
        ...(kept === "in a database" ? { database: stored } : {}),
      };
      const { host, envoy } = await start("went-back", new StandInEnvoy(), options);
      let older = host.journal();
      const keep = (): void => {
        const text = older.rows.map((row) => JSON.stringify(row)).join("\n");
        const path = join(configDirectory, `${RECORDED_SESSION}.jsonl`);
        if (kept === "in a database") stored.set(path, text);
        else writeFileSync(path, text);
      };
      const go = async (journal: ConfirmedJournal, reason: "new" | "resume"): Promise<void> => {
        const asked = envoy.requests.length + 1;
        keep();
        await host.switchTo(journal, reason);
        await until(
          "the conversation to ask for its path",
          rowProbe(() => envoy.requests.length === asked)
        );
        await settle();
      };
      const next = new ConfirmedJournal([], NEXT_SESSION);
      await go(next, "new");
      expect(envoy.requests.at(-1)?.replaces).toEqual([RECORDED_SESSION]);
      expect(JSON.stringify(older.rows)).toContain('"leftId"');
      if (hasReturned) {
        older = older.reopened("all");
        await go(older, "resume");
        await go(next.reopened("all"), "resume");
        await until(
          "the newer conversation to open its mail",
          rowProbe(() => envoy.libraries.at(-1)?.options.session === NEXT_SESSION)
        );
        expect(envoy.library.options.start.replaced).toEqual([]);
      }
      keep();
      const { envoy: later } = await startAgain(
        "went-back-again",
        host,
        undefined,
        undefined,
        options
      );
      expect(later.library.options.start.replaced).toEqual(
        hasReturned ? [] : [{ session: RECORDED_SESSION }]
      );
    })()
);

const typed = { message: { role: "user", content: [{ type: "text", text: WORDS }] } };
test.each([
  { first: "on the native path", path: "native", isNew: true, topics: [] },
  { first: "on the relay", path: "legacy", isNew: false, topics: "not-known" },
] as const)(
  "a session whose first start, $first, ended before Envoy had stored a list is new at its next start: $isNew",
  async ({ path, isNew, topics }) =>
    await inRow(async () => {
      const { host } = await start(`first-${path}`, new StandInEnvoy(path));
      if (path === "legacy")
        await until(
          "the registration at the listener",
          rowProbe(() => host.registrations.length > 0)
        );
      host.journal().append("message", typed);
      const { envoy } = await startAgain(`first-${path}-again`, host, undefined, "all");
      const { host: asked, start: given } = envoy.library.options;
      expect(given.isNew).toBe(isNew);
      expect(await asked.wholeList()).toEqual(topics);
    })()
);

test(
  "a session with a conversation and without a record has lost its list",
  inRow(async () => {
    const journal = new ConfirmedJournal([earlierRow("message", typed)]);
    const { envoy } = await start("no-record", undefined, {}, journal);
    const { host: asked, start: given } = envoy.library.options;
    expect(given.isNew).toBe(false);
    expect(await asked.wholeList()).toBe("not-known");
  })
);

test(
  "a new conversation gets what the one before it left open or unread, and nothing that it handled",
  inRow(async () => {
    const { host, envoy } = await start("new-conversation");
    const left = envoy.library;
    expect(await left.give("m-1", sessionMail("handled"))).toBe("handled");
    await host.startTurn();
    const open = sessionMail("open");
    void left.give("m-2", open);
    await until(
      "Oh My Pi to queue the card",
      rowProbe(() => host.queuedCards() > 0)
    );
    await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "new");
    await until(
      "the next session to open its mail",
      rowProbe(() => envoy.libraries.length === 2)
    );
    const { start: next } = envoy.library.options;
    expect(next.replaced).toEqual([{ session: RECORDED_SESSION }]);
    expect(await next.handledBefore).toEqual(["m-1"]);
    expect(left.endedFor).toBe("replaced");
    const from = { from: RECORDED_SESSION };
    expect(await envoy.library.give("m-2", open, from)).toBe("handled");
    expect(await envoy.library.give("m-3", sessionMail("unread"), from)).toBe("handled");
    expect(["open", "unread"].map((words) => host.shown(`words ${words}`).length)).toEqual([1, 1]);
  })
);

describe("a new conversation whose earlier one could not be read to the end", () => {
  const BETWEEN_SESSION = "ses_between";
  const left = async (label: string, saved: "on disk" | "nowhere") => {
    const { host, envoy } = await start(label, new StandInEnvoy(), {
      sessionDirectory: configDirectory,
    });
    await envoy.library.save({ list: FIRST_LIST });
    if (saved === "on disk") {
      const lines = host.journal().rows.map((row) => JSON.stringify(row));
      writeFileSync(join(configDirectory, `${RECORDED_SESSION}.jsonl`), lines.join("\n"));
    }
    return { host, envoy, next: new ConfirmedJournal([], NEXT_SESSION) };
  };
  type Left = Awaited<ReturnType<typeof left>>;
  const whileTimePasses = (work: () => Promise<void>, answersAt = 0, answer = () => undefined) =>
    onPassClock(async (clock) => {
      let isOver = false;
      const done = work().finally(() => {
        isOver = true;
      });
      for (let ms = 0; ms <= answersAt || !isOver; ms += 50) {
        if (ms === answersAt) answer();
        await clock.advance(50);
      }
      await done;
    });
  const getsItsMail = async ({ host, envoy }: Left, connectedAt: unknown): Promise<void> => {
    await until(
      "the next session to open its mail",
      rowProbe(() => (envoy.library.options.start.replaced ?? []).length > 0)
    );
    const named = nativeNewsIn(host.journal().rows).flatMap(({ replaces = [] }) => replaces);
    expect(named).toMatchObject([{ session: RECORDED_SESSION, connectedAt }]);
    const { library } = envoy;
    const from = { from: RECORDED_SESSION };
    expect(await library.give("m-1", sessionMail("unread"), from)).toBe("handled");
    expect(await library.give("m-2", sessionMail("its own"))).toBe("handled");
    expect(["unread", "its own"].map((words) => host.shown(`words ${words}`).length)).toEqual([
      1, 1,
    ]);
  };

  test(
    "its journal closes while the session leaves",
    inRow(async () => {
      const row = await left("left-closed-during", "nowhere");
      const leaving = row.host.announceSwitch("new");
      row.host.moveTo(row.next);
      await leaving;
      await row.host.finishSwitch(row.next, "new");
      await getsItsMail(row, expect.any(Number));
    })
  );

  test.each([
    ["on disk", expect.any(Number)],
    ["nowhere", "not-known"],
  ] as const)(
    "its journal does not answer until the switch goes on without it, and it is saved %s",
    (saved, connectedAt) =>
      inRow(async () => {
        const row = await left(`left-silent-${saved.replace(" ", "-")}`, saved);
        row.host.journal().failReads(() => true);
        await whileTimePasses(() => row.host.switchTo(row.next, "new"));
        await getsItsMail(row, connectedAt);
      })()
  );

  test.each([0, 12_000, 31_000])(
    "a heartbeat comes between the two events of the switch, and no journal answers for %d ms",
    (silentMs) =>
      inRow(async () => {
        const row = await left(`left-at-a-beat-${silentMs}`, "on disk");
        let isSilent = silentMs > 0;
        row.host.journal().failReads(() => isSilent);
        const changes = async (): Promise<void> => {
          const leaving = row.host.announceSwitch("new");
          await row.host.beat();
          await leaving;
          row.next.hold(() => isSilent);
          await row.host.finishSwitch(row.next, "new");
        };
        await whileTimePasses(changes, silentMs, () => {
          isSilent = false;
          row.next.release();
        });
        await row.host.beat();
        await getsItsMail(row, expect.any(Number));
      })()
  );

  test(
    "a second switch comes before the first new conversation's journal answers",
    inRow(async () => {
      const { envoy, host, next } = await left("left-twice", "on disk");
      const between = new ConfirmedJournal([], BETWEEN_SESSION);
      await whileTimePasses(async () => {
        await host.announceSwitch("new");
        between.hold(() => true);
        await host.finishSwitch(between, "new");
      });
      await whileTimePasses(() => host.switchTo(next, "new"));
      await until(
        "the last session to open its mail",
        rowProbe(() => (envoy.library.options.start.replaced ?? []).length > 0)
      );
      expect(envoy.library.options.start.replaced).toEqual([
        { session: BETWEEN_SESSION },
        { session: RECORDED_SESSION },
      ]);
    })
  );
});

describe("task subagents on the native path", () => {
  test(
    "a subagent has an address of its own once Envoy has stored the session's list",
    inRow(async () => {
      const { host, envoy } = await start("subagent-address");
      const { relay, child, mail } = subagentOf(RECORDED_SESSION);
      let hasAddress = false;
      const asked = relay.directAddress(child, "ses_child").finally(() => {
        hasAddress = true;
      });
      await envoy.library.save({ list: FIRST_LIST });
      await settle();
      expect(hasAddress).toBe(false);
      envoy.library.listStored();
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
    "the mail of an ended subagent goes to the agent, once",
    inRow(async () => {
      const { host, envoy } = await start("subagent-ended");
      const { relay, child, mail } = subagentOf(RECORDED_SESSION);
      const asked = relay.directAddress(child, "ses_child");
      envoy.library.listStored();
      const topic = `notifications.agent.${await asked}`;
      await relay.detachDirect(child, "ses_child");
      const raw = sessionMail("for the ended child", { topic });
      const word = await onPassClock((clock) =>
        clock.stepping(
          "the agent to take its subagent's mail",
          envoy.library.give("m-1", raw),
          60_000,
          1_000
        )
      );
      expect(word).toBe("handled");
      expect(mail).toEqual([]);
      expect(host.shown("words for the ended child")).toHaveLength(1);
      expect(await envoy.library.give("m-1", raw)).toBe("handled-before");
      expect(host.shown("words for the ended child")).toHaveLength(1);
    })
  );

  test(
    "a new conversation takes the mail of a subagent of the one before it",
    inRow(async () => {
      const { host, envoy } = await start("subagent-replaced");
      const { relay, child, mail } = subagentOf(RECORDED_SESSION);
      const asked = relay.directAddress(child, "ses_child");
      envoy.library.listStored();
      const topic = `notifications.agent.${await asked}`;
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "new");
      await until(
        "the next session to open its mail",
        rowProbe(() => envoy.libraries.length === 2)
      );
      const own = sessionMail("for the earlier session");
      expect(await envoy.library.give("m-0", own, { from: RECORDED_SESSION })).toBe("handled");
      const raw = sessionMail("for the earlier child", { topic });
      const word = await onPassClock((clock) =>
        clock.stepping(
          "the next conversation to take the mail",
          envoy.library.give("m-1", raw, { from: RECORDED_SESSION }),
          60_000,
          1_000
        )
      );
      expect(word).toBe("handled");
      expect(mail).toEqual([]);
      expect(host.shown("words for the earlier child")).toHaveLength(1);
    })
  );

  test(
    "a running subagent keeps its topic where the next conversation loses the same one from its list",
    inRow(async () => {
      const { host, envoy } = await start("subagent-kept");
      const { relay, child } = subagentOf(RECORDED_SESSION);
      await relay.subscribe(child, [TOPIC]);
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "new");
      await until(
        "the next session to open its mail",
        rowProbe(() => envoy.libraries.length === 2)
      );
      await settle();
      const other = "notifications.team.beta";
      await host.follow(other);
      const borrowed = borrowedFollows(host.journal().rows, NEXT_SESSION).bySubagents;
      const listed = async (topics: readonly string[], listSeq: bigint) => {
        await envoy.library.save({
          list: { ...FIRST_LIST, topics, at: { ...FIRST_LIST.at, listSeq } },
        });
        await host.callTool("envoy_list", {});
        return followsIn(host.journal().rows)?.topics;
      };
      const lists = [await listed([TOPIC], 1n), await listed([], 2n)];
      expect({ borrowed, lists, kept: [...child.topics.keys()] }).toEqual({
        borrowed: [],
        lists: [[other, TOPIC], [other]],
        kept: [TOPIC],
      });
    })
  );

  const nextWithSubagent = async (label: string, reason: "new" | "resume") => {
    const { host, envoy } = await start(label);
    await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), reason);
    await until(
      "the next session to open its mail",
      rowProbe(() => envoy.libraries.length === 2)
    );
    await settle();
    const { relay, child, mail } = subagentOf(NEXT_SESSION);
    await relay.subscribe(child, [TOPIC]);
    return { host, library: envoy.library, mail };
  };

  test(
    "a new conversation whose subagent follows a topic shows the unread mail of the one before it",
    inRow(async () => {
      const { host, library, mail } = await nextWithSubagent("replaced-unread", "new");
      const raw = sessionMail("for the replaced session");
      expect(await library.give("m-1", raw, { from: RECORDED_SESSION })).toBe("handled");
      expect(mail).toEqual([]);
      expect(host.shown("words for the replaced session")).toHaveLength(1);
    })
  );

  test(
    "a resumed conversation leaves a message for the session before it to that session",
    inRow(async () => {
      const { host, library, mail } = await nextWithSubagent("resumed-unread", "resume");
      const raw = sessionMail("for the session that was left");
      expect(await library.give("m-1", raw)).toBe("not-now");
      expect(mail).toEqual([]);
      expect(host.shown("words for the session that was left")).toEqual([]);
      expect(completionsIn(host.journal().rows)).toEqual([]);
    })
  );

  test(
    "mail of a topic that Envoy's list has gained since the last look shows in the conversation",
    inRow(async () => {
      const { host, envoy } = await start("new-topic");
      const { relay, child, mail } = subagentOf(RECORDED_SESSION);
      await relay.subscribe(child, [TOPIC]);
      const topic = "notifications.team.beta";
      expect(await envoy.library.give("m-1", sessionMail("on beta", { topic }))).toBe("handled");
      expect(mail).toEqual([]);
      expect(host.shown("words on beta")).toHaveLength(1);
    })
  );

  test(
    "a subagent that may have had a message before a restart gets it marked as a possible repeat",
    inRow(async () => {
      const { host, envoy } = await start("subagent-unfinished");
      const first = subagentOf(RECORDED_SESSION, () => Promise.withResolvers<void>().promise);
      const asked = first.relay.directAddress(first.child, "ses_child");
      envoy.library.listStored();
      const raw = sessionMail("begun", { topic: `notifications.agent.${await asked}` });
      void envoy.library.give("m-1", raw);
      await until(
        "the subagent to be given the message",
        rowProbe(() => first.mail.length > 0)
      );

      const { envoy: later } = await startAgain("subagent-repeat", host);
      const marks: (boolean | undefined)[] = [];
      const again = subagentOf(RECORDED_SESSION, (_frame, direct) => {
        marks.push(direct?.mayBeRepeat);
      });
      const askedAgain = again.relay.directAddress(again.child, "ses_child");
      later.library.listStored();
      await askedAgain;
      expect(await later.library.give("m-1", raw)).toBe("handled");
      expect(marks).toEqual([true]);
    })
  );

  test(
    "a topic that the agent and a subagent name in its two spellings leaves Envoy's list in both",
    inRow(async () => {
      const short = "notifications.dispatch.issue.LEGION-7";
      const full = "notifications.dispatch.issue.LEGION.LEGION-7";
      const { host, envoy } = await start("last-spelling");
      const { relay, child } = subagentOf(RECORDED_SESSION);
      const unfollowed = () =>
        envoy.library.changes.flatMap(({ topic, kind }) => (kind === "unfollow" ? [topic] : []));
      await host.follow(short);
      await relay.subscribe(child, [full]);
      await host.unfollow(short);
      expect(unfollowed()).toEqual([]);
      await relay.unsubscribe(child, [full]);
      expect(unfollowed().sort()).toEqual([short, full]);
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

describe("a session on the native path whose messages envoy-agent brought before", () => {
  restoreEnvironment(["ENVOY_ASKED_FILE"]);
  const KEPT = "notifications.team.native-way-kept";
  const LEFT = "notifications.team.native-way-left";
  const NEW = "notifications.team.native-way-new";

  test(
    "starts, and follows what the agent followed there, also a topic that was there only for a role before",
    inRow(async () => {
      const file = join(workDirectory(), "envoy-asked.json");
      writeFileSync(file, JSON.stringify({ topics: [NEW], session: RECORDED_SESSION }));
      process.env.ENVOY_ASKED_FILE = file;
      const binding = { sessionId: RECORDED_SESSION, journalId: RECORDED_SESSION };
      const topics = [RECORDED_AGENT, KEPT, LEFT];
      const list = hostRecord(
        binding,
        "follow-change",
        { operation: "replace", topics, asked: [KEPT, LEFT], rowTaken: true },
        1
      );
      const journal = new ConfirmedJournal([
        earlierRow("custom", { customType: HOST_RECORD_ENTRY, data: { records: [list] } }),
      ]);
      journal.append("custom", {
        customType: "envoy-borrowed-follows",
        data: { sessionID: RECORDED_SESSION, bySubagents: [], byRole: [NEW] },
      });

      const { envoy } = await start(
        "asked-file",
        new StandInEnvoy(),
        { followedAtListener: [RECORDED_AGENT, KEPT, NEW] },
        journal
      );

      const followed = await envoy.library.options.host.wholeList();
      const names = followed === "not-known" ? followed : followed.map(({ topic }) => topic);
      expect(names).toContain(KEPT);
      expect(names).toContain(NEW);
      expect(names).not.toContain(LEFT);
      expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({
        session: RECORDED_SESSION,
        taken_over: true,
      });
    })
  );
});

describe("a session whose way back to the relay no move has led", () => {
  const LOST = "Messages to this session";

  test.each([
    { first: "native", later: [["legacy", 0]], lines: 1 },
    { first: "native", later: [["legacy", 1]], lines: 1 },
    { first: "native", later: [["legacy", 3]], lines: 0 },
    { first: "native", later: [["legacy", null]], lines: 0 },
    {
      first: "native",
      later: [
        ["legacy", 3],
        ["native", 1],
      ],
      lines: 1,
    },
    {
      first: "native",
      later: [
        ["legacy", 3],
        ["legacy", 0],
      ],
      lines: 0,
    },
    { first: "native", later: [["native", 1]], lines: 0 },
    { first: "legacy", later: [["native", 1]], lines: 1 },
  ] as const)(
    "reads $lines times that messages may be missing, where it stood on $first with the number 2 and starts again with $later",
    async ({ first, later, lines }) => {
      await inRow(async () => {
        const on = (path: "native" | "legacy", place: number | null): StandInEnvoy => {
          const envoy = new StandInEnvoy(path);
          envoy.place = place;
          return envoy;
        };
        let { host } = await start("path-loss", on(first, 2));
        for (const [path, place] of later)
          ({ host } = await startAgain("path-loss-again", host, on(path, place)));
        await until(
          "the word about the lost mail",
          rowProbe(() => host.shown(LOST).length >= lines)
        );
        await settle();
        expect(host.shown(LOST)).toHaveLength(lines);
      })();
    }
  );

  test(
    "reads it in a running program too",
    inRow(async () => {
      const { host, envoy } = await start("path-loss-running");
      envoy.place = 0;
      await envoy.moveToRelay();
      await until(
        "the word about the lost mail",
        rowProbe(() => host.shown(LOST).length > 0)
      );
    })
  );
});
