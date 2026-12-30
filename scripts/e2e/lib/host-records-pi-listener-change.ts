import assert from "node:assert/strict";
import { mkdirSync, readFileSync, renameSync, rmSync } from "node:fs";
import { join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type { PiHost } from "./host-records-pi-host";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { command, type Json, Refusal, record, until } from "./host-records-runtime";

const STREAM = "ENVOY_NOTIFICATIONS";
/** The part of both forms of the notice that stands once in each of them. */
const NOTICE = "hours may be missing";
/** The life of each message, in place of production's 72 hours. The listener counts mail as old from two thirds on. */
const AGE_MS = 360_000;
const RETURNS_AT_MS = 150_000;
const CHANGES_AT_MS = 270_000;
const OTHERS_EVERY_MS = 3_000;
const ROUND_MS = 15_000;
/** The new listener's cycle, a minute in production. A session's relay counts as starting for as long. */
const CYCLE_MS = 20_000;
const EVERY_COPY_GONE_MS = 10_000;
const SETTLE_MS = CYCLE_MS + 5_000;
/** A listener leaves the settings of a stream alone that a newer build has marked, its short life included. */
const GENERATION = "dispatch.stream-generation";
const NEWER_BUILD = "1000000000";
/** Production keeps three copies of the stream. With one copy the server says less of how far a session has read. */
const COPIES = Number(process.env.HOST_RECORDS_NATS_COPIES || "1");
const TAKEOVER = "session relays follow the receive-term election";

function premise(holds: boolean, what: string): asserts holds {
  if (!holds) throw new Refusal(what);
}

async function builtListener({ rig }: PiScenarios, setting: string): Promise<string> {
  const commit = process.env[setting];
  premise(
    commit !== undefined && /^[0-9a-f]{40}$/.test(commit),
    `expiry/listener-change needs ${setting}, the commit of a listener that takes over`
  );
  const source = join(rig.work, `${setting}-source`);
  const binary = join(rig.work, "bin", `envoy-listener.${setting}`);
  mkdirSync(source, { recursive: true });
  try {
    await command([
      "bash",
      "-c",
      'set -o pipefail; git -C "$1" archive "$2" | tar -x -C "$3"',
      "bash",
      rig.root,
      commit,
      source,
    ]);
    await command([
      "go",
      "-C",
      join(source, "packages", "envoy"),
      "build",
      "-ldflags",
      `-X main.presenceIntervalBuild=${CYCLE_MS / 1_000}s`,
      "-o",
      binary,
      "./cmd/listener",
    ]);
  } catch (error) {
    throw new Refusal(`The listener of ${commit} did not build: ${String(error)}`);
  }
  return binary;
}

/**
 * Sessions of a released plugin run on while the listener under them is replaced by another build. Each of them has
 * answered all of its mail. Mail of others flows all the time, so the front of the stream moves as in production.
 */
export async function piListenerChange(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay, rig, stackCommand } = scenarios;
  const plugin = rig.basePlugin;
  premise(!!plugin, "expiry/listener-change needs --base, whose plugin the sessions run");
  const { streams, consumers } = await jetstreamManager(relay.connection);
  const kvm = new Kvm(relay.connection);
  const registrations = await kvm.open("envoy_sessions");
  const known = await kvm.open("envoy_known_sessions");
  const listenerLog = join(rig.work, "logs", "listener.log");
  const note = (step: string, facts: Json = {}): void =>
    record(join(dir, "listener-change.jsonl"), { at: Date.now(), step, ...facts });

  const next = await builtListener(scenarios, "HOST_RECORDS_LISTENER_AFTER");
  const last = process.env.HOST_RECORDS_LISTENER_THEN
    ? await builtListener(scenarios, "HOST_RECORDS_LISTENER_THEN")
    : undefined;
  note("built", {
    after: process.env.HOST_RECORDS_LISTENER_AFTER,
    last: process.env.HOST_RECORDS_LISTENER_THEN ?? null,
    moreAnswers: process.env.HOST_RECORDS_MORE_ANSWERS ?? null,
  });

  const sessions = {
    returned: scenarios.pi(join(dir, "returned")),
    steady: scenarios.pi(join(dir, "steady")),
    quiet: scenarios.pi(join(dir, "quiet")),
  };
  const { returned, steady, quiet } = sessions;
  const all = Object.entries(sessions) as [keyof typeof sessions, PiHost][];

  const sequenceOf = (delivery: Json): number =>
    Number([delivery.headers["Envoy-Stream-Seq"]].flat()[0]);
  const consumerOf = async (session: string): Promise<Json | undefined> => {
    for await (const { name, created, config, ack_floor, delivered, cluster } of consumers.list(STREAM)) {
      const subjects = config.filter_subjects ?? [config.filter_subject];
      if (config.ack_policy !== "none" && subjects.includes(`notifications.agent.${session}`))
        return {
          name,
          created,
          start: config.opt_start_seq,
          ack_floor,
          delivered,
          copies: 1 + (cluster?.replicas?.length ?? 0),
        };
    }
    return undefined;
  };
  const walk = async (): Promise<Json | undefined> => {
    const place = await streams
      .getMessage("KV_envoy_known_sessions", {
        last_by_subj: "$KV.envoy_known_sessions.expiry.walk",
      })
      .catch((error: unknown) => {
        if (String(error).includes("no message found")) return undefined;
        throw error;
      });
    return place == null ? undefined : place.json<Json>();
  };
  /** When the listener that started last took over the relays of this machine. No relay of it starts earlier. */
  const tookOver = (since: number): number | undefined => {
    for (const line of readFileSync(listenerLog, "utf8").split("\n").reverse()) {
      if (!line.includes(TAKEOVER)) continue;
      const { relaying, time } = JSON.parse(line) as Json;
      const at = Date.parse(String(time));
      if (relaying === true && at >= since) return at;
    }
    return undefined;
  };
  const front = async (): Promise<number> => (await streams.info(STREAM)).state.first_seq;
  const notices = async (host: PiHost): Promise<number> =>
    (await scenarios.rows(host, NOTICE)).length;
  const told = async (): Promise<Record<keyof typeof sessions, number>> => ({
    returned: await notices(returned),
    steady: await notices(steady),
    quiet: await notices(quiet),
  });
  const look = async (step: string): Promise<void> => {
    const held: Json = {};
    for (const [name, host] of all)
      held[name] = {
        consumer: await consumerOf(host.id),
        known: (await known.get(host.id))?.string(),
      };
    note(step, { first: await front(), told: await told(), walk: await walk(), held });
  };

  const { config: made } = await streams.info(STREAM);
  await streams.update(STREAM, {
    ...made,
    num_replicas: COPIES,
    metadata: { ...made.metadata, [GENERATION]: NEWER_BUILD },
  });
  const hasCopies = await until(
    "each copy of the stream to be current",
    async () => {
      const copies = await streams
        .info(STREAM)
        .then(({ cluster }) => cluster?.replicas ?? [])
        .catch(() => undefined);
      return copies?.length === COPIES - 1 && copies.every((copy) => copy.current) ? true : undefined;
    },
    60_000
  ).catch(() => false);
  premise(hasCopies, `The stream has no ${COPIES} current copies`);

  const others = { stop: false, failure: undefined as unknown };
  const flow = (async () => {
    for (let count = 0; !others.stop; count += 1) {
      await relay.publish("host-records-others", piTag(`others-${count}`));
      await Bun.sleep(OTHERS_EVERY_MS);
    }
  })().catch((error: unknown) => {
    others.failure = error;
  });

  /** Ends the session as its user does. The listener then deletes its registration and its consumer. */
  const leave = async (host: PiHost): Promise<void> => {
    const hasStopped = async (ms: number): Promise<boolean> =>
      until(
        "the listener to delete the registration of the session",
        async () => {
          const entry = await registrations.get(host.id);
          return entry?.operation === "PUT" ? undefined : true;
        },
        ms
      ).catch(() => false);
    const { pid } = await host.state();
    process.kill(pid, "SIGTERM");
    let way = "the host's own end";
    if (!(await hasStopped(15_000))) {
      way = "the driver's DELETE";
      await host.kill();
      const answer = await fetch(`${rig.listener}/v1/sessions/${host.id}`, { method: "DELETE" });
      premise(answer.ok, `The listener did not end the session: ${answer.status} ${await answer.text()}`);
      premise(await hasStopped(15_000), "The listener still holds the registration of the session that ended");
    }
    const isGone = await until(
      "the listener to delete the ended session's consumer",
      async () => ((await consumerOf(host.id)) === undefined ? true : undefined),
      60_000
    ).catch(() => false);
    note("left", { way, isGone });
    premise(isGone, "The listener did not delete the consumer of the session that ended");
    await host.kill();
    rmSync(join(host.root, "proof", "control.json"), { force: true });
  };
  /** Holds the session's program still for longer than its relay waits for a receipt. */
  const pauseRelay = async (host: PiHost): Promise<void> => {
    const { pid } = await host.state();
    const words = piTag("while-still");
    const before = readFileSync(listenerLog, "utf8").length;
    process.kill(pid, "SIGSTOP");
    try {
      await relay.publish(host.id, words);
      await Bun.sleep(6_000);
    } finally {
      process.kill(pid, "SIGCONT");
    }
    await scenarios.shown(host, words);
    const paused = readFileSync(listenerLog, "utf8")
      .slice(before)
      .split("\n")
      .some((line) => line.includes("session relay paused") && line.includes(host.id));
    premise(paused, "The session's relay did not pause");
    note("the relay paused");
  };
  /** Cuts the session's NATS connection, so that its relay starts anew while the session runs on. */
  const reconnect = async (host: PiHost): Promise<void> => {
    const before = readFileSync(listenerLog, "utf8").length;
    await host.nats(false);
    await Bun.sleep(1_000);
    await host.nats(true);
    const line = await until(
      "the listener to start the session's relay anew",
      async () =>
        readFileSync(listenerLog, "utf8")
          .slice(before)
          .split("\n")
          .find(
            (line) =>
              line.includes("session relay stopped") &&
              line.includes("new_epoch") &&
              line.includes(host.id)
          ),
      60_000
    ).catch(() => undefined);
    premise(line !== undefined, "The new connection did not start the session's relay anew");
    note("a new connection", { line });
  };

  try {
    for (const [, host] of all) await host.start(false, plugin);
    const { config } = await streams.info(STREAM);
    const age = AGE_MS * 1_000_000;
    await streams.update(STREAM, {
      ...config,
      max_age: age,
      duplicate_window: Math.min(config.duplicate_window || age, age),
      metadata: { ...config.metadata, [GENERATION]: NEWER_BUILD },
    });
    await Bun.sleep(3 * OTHERS_EVERY_MS);

    const began = Date.now();
    const at = (ms: number): Promise<void> => Bun.sleep(Math.max(0, began + ms - Date.now()));
    const [first] = await Promise.all(
      all.map(([name, host]) => scenarios.take(host, piTag(`${name}-first`)))
    );
    const second = await scenarios.take(returned, piTag("returned-second"));
    const [firstSeq, secondSeq] = [sequenceOf(first!), sequenceOf(second)];
    await look("took their mail");

    await at(RETURNS_AT_MS);
    await scenarios.take(steady, piTag("steady-before"));
    const before = sequenceOf(await scenarios.take(returned, piTag("returned-before")));
    await leave(returned);
    await returned.start(true, plugin);
    await scenarios.take(returned, piTag("returned-again"));
    const start = (await consumerOf(returned.id))?.start as number | undefined;
    for (const [name, host] of all) {
      const copies = (await consumerOf(host.id))?.copies;
      premise(copies === COPIES, `The consumer of ${name} has ${copies} copies, not ${COPIES}`);
    }
    premise(
      start !== undefined && start > before,
      `The session came back to a consumer that starts at ${start}, not after its message ${before}`
    );
    await look("came back");
    premise(
      Object.values(await told()).every((times) => times === 0),
      "The first listener told a session that messages may be missing"
    );

    await at(CHANGES_AT_MS);
    premise((await walk()) === undefined, "The first listener walks the stream too, so the new one has no first pass");
    const stopping = Date.now();
    await stackCommand("listeners-stop");
    renameSync(next, join(rig.work, "bin", "envoy-listener"));
    await stackCommand("listener-start");
    note("changed");
    const place = await until(
      "the new listener's walk to pass the mail that is old",
      async () => {
        const place = await walk();
        return place !== undefined && place.through >= secondSeq ? place : undefined;
      },
      60_000
    ).catch(() => undefined);
    const passed = Date.now();
    const owned = tookOver(stopping);
    const { config: kept, state } = await streams.info(STREAM);
    note("walked", { place, kept, state, firstSeq, secondSeq, before, start, owned, passed, walkWaits: process.env.HOST_RECORDS_WALK_WAITS ?? null });
    premise(kept.max_age === age, `The listener set the life of the mail back to ${kept.max_age} ns`);
    premise(
      place !== undefined && place.known_from <= firstSeq,
      `The new listener's walk did not pass the message ${firstSeq} while the stream held it: ${JSON.stringify(place)}`
    );
    premise(
      owned !== undefined && (passed - owned < CYCLE_MS || process.env.HOST_RECORDS_WALK_WAITS === "1"),
      `The new listener took over at ${owned} and passed the old mail by ${passed}, when the relays no longer counted as starting`
    );
    await look("after the change");

    let earlier: Awaited<ReturnType<typeof told>> = { returned: 0, steady: 0, quiet: 0 };
    let hasChangedAgain = false;
    const changeAgain = async (binary: string): Promise<void> => {
      await stackCommand("listener-stop");
      await Bun.sleep(5_000);
      earlier = await told();
      await look("before the second change");
      renameSync(binary, join(rig.work, "bin", "envoy-listener"));
      await stackCommand("listener-start");
      hasChangedAgain = true;
      note("changed again");
    };
    const addedTo = (now: typeof earlier): typeof earlier => ({
      returned: now.returned - earlier.returned,
      steady: now.steady - earlier.steady,
      quiet: now.quiet - earlier.quiet,
    });
    let hasPaused = false;
    for (let round = 0; (await front()) <= start + 20; round += 1) {
      premise(
        Date.now() < began + CHANGES_AT_MS + AGE_MS + 120_000,
        "The front of the stream did not pass the start of the session's consumer"
      );
      await scenarios.take(steady, piTag(`steady-${round}`));
      if (!hasPaused && (await front()) > firstSeq) {
        hasPaused = true;
        await pauseRelay(returned);
      } else await scenarios.take(returned, piTag(`returned-${round}`));
      await look(`round ${round}`);
      if (last !== undefined && !hasChangedAgain && (await told()).returned >= 2) await changeAgain(last);
      if (Object.values(addedTo(await told())).some((times) => times > 3)) break;
      await Bun.sleep(ROUND_MS);
    }
    premise(
      last === undefined || hasChangedAgain,
      "The first new listener told the session that came back less than twice, so its records were never handed on"
    );
    premise(others.failure === undefined, `The mail of others stopped: ${String(others.failure)}`);
    await scenarios.take(quiet, piTag("quiet-after"));
    await Bun.sleep(SETTLE_MS);
    await scenarios.take(quiet, piTag("quiet-again"));
    await Bun.sleep(SETTLE_MS);
    await scenarios.take(quiet, piTag("quiet-last"));
    await Bun.sleep(2 * SETTLE_MS);
    await look("the end of the rounds");
    const count = await told();
    const since = addedTo(count);
    const allowed: typeof since =
      last === undefined
        ? { returned: 0, steady: 0, quiet: 0 }
        : { returned: 1, steady: 1, quiet: COPIES === 1 ? 3 : 0 };
    note("told since the last change", { since, allowed, copies: COPIES });
    assert(
      (Object.keys(since) as (keyof typeof since)[]).every((name) => since[name] <= allowed[name]),
      `Sessions that had answered all of their mail were told too often that messages may be missing: ${JSON.stringify(since)}, and allowed were ${JSON.stringify(allowed)}`
    );

    for (const round of [1, 2, 3]) {
      await Promise.all([returned, steady].map(reconnect));
      const connected = Date.now();
      const from = await front();
      const hasPassed = await until(
        "a pass of the walk after the new connections",
        async () => (Number((await walk())?.stored_at) > connected ? true : undefined),
        3 * CYCLE_MS
      ).catch(() => false);
      premise(hasPassed, "The walk passed nothing after the new connections");
      await until(
        "the front of the stream to move after the new connection",
        async () => ((await front()) > from + 2 ? true : undefined),
        60_000
      );
      await scenarios.take(returned, piTag(`returned-connected-${round}`));
      await scenarios.take(steady, piTag(`steady-connected-${round}`));
      await Bun.sleep(ROUND_MS);
      await look(`new connection ${round}`);
    }
    await scenarios.take(returned, piTag("returned-connected-last"));
    await scenarios.take(steady, piTag("steady-connected-last"));
    await scenarios.take(quiet, piTag("quiet-connected-last"));
    await Bun.sleep(SETTLE_MS);
    await look("the end of the new connections");
    assert.deepEqual(
      await told(),
      count,
      "Sessions that had answered all of their mail were told again after a new connection that messages may be missing"
    );

    const words = piTag("expired-unread");
    const toldBefore = await notices(returned);
    const release = await relay.holdMail(returned.id);
    try {
      const { ack } = await relay.publish(returned.id, words);
      await until(
        "a message to expire unread",
        async () => {
          const times = await notices(returned);
          if ((await front()) > ack.seq) return true;
          assert.equal(times, toldBefore, "The session was told of a loss while nothing was lost");
          return undefined;
        },
        AGE_MS + 90_000
      );
      // Each server removes a message by its own clock, and one that still has it would hand it out.
      await Bun.sleep(EVERY_COPY_GONE_MS);
    } finally {
      await release().catch((error: unknown) =>
        note("the held mail was not released", { error: String(error) })
      );
    }
    const isTold = (ms: number): Promise<boolean> =>
      until(
        "the notice of the lost message",
        async () => ((await notices(returned)) > toldBefore ? true : undefined),
        ms
      ).catch(() => false);
    const isToldFirst = await isTold(90_000);
    note("the notice of the loss", { isToldFirst });
    await look("told of the loss");
    if (!isToldFirst) {
      await scenarios.take(returned, piTag("after-the-loss"));
      await isTold(90_000);
    } else await Bun.sleep(SETTLE_MS);
    await look("after the loss");
    premise((await scenarios.rows(returned, words)).length === 0, "The message did not expire unread");
    assert.equal(
      (await notices(returned)) - toldBefore,
      1,
      "A message that expired unread was not told exactly once"
    );
    if (process.env.HOST_RECORDS_MORE_ANSWERS === "1") {
      for (const words of ["after-the-notice", "long-after-the-notice", "last"]) {
        await scenarios.take(returned, piTag(words));
        await Bun.sleep(2 * SETTLE_MS);
      }
      await look("after more answers");
      assert.equal(
        (await notices(returned)) - toldBefore,
        1,
        "One lost message was told again after the session had answered more mail"
      );
    }
    if (process.env.HOST_RECORDS_MORE_ANSWERS === "until-they-end") {
      const counts: number[] = [];
      const started = Date.now();
      let before = await notices(returned);
      let changedAt = started;
      let unchanged = 0;
      const haveEnded = (): boolean =>
        unchanged >= 5 && Date.now() - changedAt > AGE_MS + 4 * SETTLE_MS;
      try {
        while (!haveEnded() && Date.now() - started < 4 * AGE_MS) {
          const round = counts.length + 1;
          await scenarios.take(returned, piTag(`answer-${round}`));
          const from = await front();
          await until(
            "the front of the stream to move after an answer",
            async () => ((await front()) > from + 2 ? true : undefined),
            60_000
          );
          await Bun.sleep(2 * SETTLE_MS);
          const now = await notices(returned);
          if (now === before) unchanged += 1;
          else {
            unchanged = 0;
            changedAt = Date.now();
          }
          counts.push(now - toldBefore);
          before = now;
          await look(`answer ${round}`);
        }
      } finally {
        note("the notices of one lost message after each answer", {
          counts,
          unchanged,
          quietMs: Date.now() - changedAt,
        });
      }
      premise(others.failure === undefined, `The mail of others stopped: ${String(others.failure)}`);
      assert(
        haveEnded(),
        `After one lost message, notices still came within the last ${(AGE_MS + 4 * SETTLE_MS) / 1000} s of the session's answers: ${JSON.stringify(counts)}`
      );
      const bar = process.env.HOST_RECORDS_NOTICES_FOR_ONE_LOSS;
      if (bar !== undefined)
        assert.deepEqual(
          [...new Set(counts)],
          [Number(bar)],
          "One lost message was told more often than the bar allows while the session went on answering"
        );
    }
    const { steady: steadyLast, quiet: quietLast } = await told();
    assert.deepEqual(
      { steady: steadyLast, quiet: quietLast },
      { steady: count.steady, quiet: count.quiet },
      "Sessions that had lost nothing were told later that messages may be missing"
    );
    for (const [, host] of all) {
      await host.capture("told");
      await host.kill();
    }
  } finally {
    others.stop = true;
    await flow;
    try {
      const ids = all.map(([, host]) => host.id);
      for (const line of readFileSync(listenerLog, "utf8").split("\n"))
        if (["expiry walk", TAKEOVER].some((kept) => line.includes(kept)) || ids.some((id) => line.includes(id)))
          record(join(dir, "listener-lines.jsonl"), line);
    } catch (error) {
      note("the listener's lines were not kept", { error: String(error) });
    }
  }
}
