import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { basename, join } from "node:path";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import { nativeResume, ownFollows } from "./host-records-codex-fork-topics";
import { marker } from "./host-records-codex-host";
import {
  AFTER_THE_RUN_SECS,
  isQueued,
  QUEUE_LOOK_MS,
  shownOnce,
  threadsThatShow,
  unloadThreadsAfter,
} from "./host-records-codex-pod";
import { inspect, type QueueRun } from "./host-records-codex-process";
import { engineOf, find, type Message, stopped } from "./host-records-codex-role-new";
import { shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { claimedRole } from "./host-records-role";
import { DeadlineError, endHost, type Json, jsonl, present, record, Refusal, until } from "./host-records-runtime";

const QUEUE_RUN_MAX_MS = 30_000;
const BEHIND_THE_RUN_MS = 2_000;
const ARRIVAL_MS = 120_000;
const COPIES_MS = 60_000;
const RESUME_PROMPT = "HOST-RECORDS-after-native-resume-";
const KINDS = ["topic", "role", "direct"] as const;
const RED = "A message that Codex did not have at /resume did not reach the resumed session that holds the role";

async function waitFor(what: string, holds: () => boolean, ms: number): Promise<void> {
  try {
    await until(what, () => holds() ? true : undefined, ms);
  } catch (error) {
    if (!(error instanceof DeadlineError)) throw error;
  }
}

export async function codexLoadedRoleResume(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay, rig } = scenarios;
  const host = scenarios.host(dir);
  const running = { scenarios, host };
  const note = (step: string, value: Json): void =>
    record(join(host.dir, "role-resume.jsonl"), { at: Date.now(), step, ...value });
  let failed = true;
  try {
    premise(
      host.layout === undefined && host.podSession === undefined && host.mode === "no-daemon",
      "The role resume needs a Codex of its own outside a pod, with an ordinary home"
    );
    premise(/^(?:codex-cli )?0\.171\.0$/.test(host.install.version.trim()),
      `The role resume needs pinned Codex 0.171.0, not ${host.install.version}`);
    unloadThreadsAfter(host, AFTER_THE_RUN_SECS);
    await asSetup(host.start());
    const left = host.id;
    const before = engineOf(host);
    const topic = `notifications.team.host-records-role-resume-${randomUUID()}`;
    await asSetup(host.follow(topic));
    const role = await asSetup(claimedRole(host, relay, rig.listener));
    const initialLeftAnchor = await asSetup(scenarios.handled(host, marker("left-before-source-created")));
    const source = await asSetup(host.newSession());
    premise(left !== source, "The native /new did not create a distinct source thread");
    await asSetup(role.heldBy(source));
    await reached("the source's automatically transferred saved role", () =>
      present(join(host.stateDir, "roles", `${encodeURIComponent(source)}.json`)).includes(role.name)
        ? true : undefined, 30_000);
    const sourceAnchor = await asSetup(scenarios.handled(host, marker("source-before-role-resume")));
    const sourceServers = host.pluginProcesses().filter(({ pid, started }) =>
      !before.plugins.some((older) => older.pid === pid && older.started === started));
    premise(sourceServers.length > 0, "The native /new source has no distinct loaded plugin server");
    premise(ownFollows(host, source).topics.length === 0,
      "The source inherited the left thread's topic instead of keeping its own empty list");
    await asSetup(nativeResume(host, left, initialLeftAnchor.words, sourceAnchor.words));
    await asSetup(role.heldBy(left));
    await reached("the left thread's restored saved role", () =>
      present(join(host.stateDir, "roles", `${encodeURIComponent(left)}.json`)).includes(role.name)
        ? true : undefined, 30_000);
    premise(ownFollows(host, left).topics.includes(topic), "The left thread did not restore its own topic");
    premise((await host.interests()).includes(topic), "The resumed left session did not restore its listener topic");
    premise(sourceServers.every(({ pid, started }) => inspect(pid)?.started === started),
      "The source unloaded while setup resumed LEFT");

    const sendLeft = async (name: typeof KINDS[number], label: string): Promise<Message> => {
      premise(host.id === left, "Pending role-resume mail must be addressed to LEFT, not SOURCE");
      let message: Message;
      if (name === "role") {
        const floor = relay.deliveries.length;
        const words = await role.send(label);
        const delivery = await relay.delivery(left, words, floor);
        message = { name, words, delivery, id: JSON.parse(delivery.data).event_id };
      } else {
        message = { name, ...(await scenarios.send(host, marker(`${label}-${name}`),
          "card", {}, "", name === "topic" ? topic : undefined)) };
      }
      const subject = name === "topic" ? topic : `notifications.agent.${left}`;
      const envelope = JSON.parse(message.delivery.data) as Json;
      premise(message.delivery.session === left &&
        [message.delivery.headers["Envoy-Subject"]].flat()[0] === subject &&
        (name !== "role" || envelope.topic === `notifications.role.${role.name}`),
      `The ${name} post did not reach the left session through its real address`);
      return message;
    };

    const handled: Message[] = [];
    for (const kind of KINDS) {
      const message = await asSetup(sendLeft(kind, "left-handled-before-resume"));
      await asSetup(shownOnce(running, message.words, left));
      handled.push(message);
    }
    const leaving = handled.find(({ name }) => name === "direct");
    premise(leaving, "The left thread has no unique direct-mail anchor");
    await asSetup(host.idle());
    premise((await host.screen()).includes(leaving.words), "The left thread's latest anchor is not shown");
    const ready = engineOf(host);
    premise(ready.engine.pid === before.engine.pid && ready.engine.started === before.engine.started,
      "The native /new replaced the source's Codex process");
    const leftClaim = await asSetup(relay.get(rig.listener, `/v1/roles/${role.name}`));
    premise(leftClaim.holder === left, "The actual role is not held by the left session");
    const hooks = jsonl(present(join(host.dir, "declared-hook-bindings.jsonl"))).at(-1);
    premise(hooks && hooks.declared?.some(({ eventName }: Json) => eventName === "userPromptSubmit") &&
      hooks.discovered?.length === hooks.declared.length &&
      hooks.discovered.every(({ enabled, trustStatus }: Json) => enabled === true && trustStatus === "trusted"),
    "The installed plugin's declared prompt hook has no native Codex approval evidence");
    note("ready-before-freezing", {
      source, left, topic, role: role.name, claim: leftClaim, ...ready, sourceServers,
      setup: "initial LEFT tools; native /new SOURCE; native /resume LEFT; measured /resume SOURCE",
      sourceAnchor: sourceAnchor.words, leftAnchor: leaving.words,
      sourceFollows: ownFollows(host, source).topics, leftFollows: ownFollows(host, left).topics,
      hooks: { version: hooks.version, sha256: hooks.sha256, declared: hooks.declared, discovered: hooks.discovered },
      handled: handled.map(({ name, words }) => ({ name, words, in: threadsThatShow(host, words) })),
    });
    await asSetup(host.capture("role-resume-ready"));

    const modelFloor = host.model.requests.length;
    host.queues.freezeNext = 1;
    const first: Message = { ...(await asSetup(sendLeft("direct", "left-stopped-run-before-resume"))),
      name: "stopped-run" };
    const run: QueueRun = await asSetup(host.queues.next(first.words));
    premise(run.frozen, "The driver did not stop the left thread's actual queue process");
    const plugin = (await reached("the left queue process to stand still", () => stopped(run), 5_000)).parent;
    premise(host.pluginProcesses().some(({ pid }) => pid === plugin),
      "The stopped queue process is not the host plugin's own child");
    const messages: Message[] = [first];
    const liveCut = (step: string): void => {
      premise(Date.now() - run.at < QUEUE_RUN_MAX_MS && stopped(run)?.parent === plugin,
        `The same stopped queue process did not survive the /resume cut: ${step}`);
    };
    const look = (step: string) => {
      const found = messages.map((message) => ({
        ...find(scenarios, host, [source, left], message),
        occurrences: shownRows(host.allRollouts(), message.words).map(({ rollout, start, text }) => ({
          thread: rollout.thread, path: basename(rollout.path), start,
          count: text.split(message.words).length - 1,
        })),
        model: host.model.requests.slice(modelFloor).filter(({ whole }) => whole.includes(message.words))
          .map(({ at, number, thread }) => ({ at, number, thread })),
      }));
      note(step, { source, left, run: { ...run, now: inspect(run.pid) }, found,
        retainedSource: threadsThatShow(host, sourceAnchor.words),
        handled: handled.map(({ name, words }) => ({ name, in: threadsThatShow(host, words) })) });
      return found;
    };
    const requireCut = (step: string, afterSwitch = false): void => {
      liveCut(step);
      premise(sourceServers.every(({ pid, started }) => inspect(pid)?.started === started),
        `The source unloaded before the measured resume cut: ${step}`);
      const [atTheRun, ...later] = look(step);
      premise(atTheRun?.attempts.length === 1 && atTheRun.attempts[0]?.thread === left &&
        atTheRun.runs.length === 1 && atTheRun.runs[0]?.pid === run.pid &&
        atTheRun.inQueue.length === 0 && atTheRun.rows.length === 0 && atTheRun.model.length === 0,
      `The stopped direct run had already given Codex its message: ${step}`);
      const early = later.filter(({ waiting, queued, attempts, runs, inQueue, rows, model }) =>
        [waiting, queued, attempts, runs, inQueue, rows, model].some(({ length }) => length > 0));
      premise(early.length === 0,
        `Not held by the plugin alone: ${early.map(({ name }) => name).join(", ")}, ${step}`);
      premise(messages.every(({ delivery }) =>
        relay.answers(delivery).some(({ data }) => data === "received")),
      `The plugin did not receive every original left-session frame: ${step}`);
      premise(![atTheRun, ...later].some(({ frames }) => frames.some(({ session, answers }) =>
        answers.some((answer, index) => answer === "done" || answer === "nak" &&
          (!afterSwitch || session !== left || !answers.slice(0, index).includes("refused:switch"))))),
      `A pending message was settled or wrongly refused at the role-resume cut: ${step}`);
      liveCut(`${step}-after-observation`);
    };

    for (const kind of KINDS) {
      liveCut(`before-left-${kind}-post`);
      messages.push(await asSetup(sendLeft(kind, "left-plugin-held-before-resume")));
      liveCut(`after-left-${kind}-post`);
    }
    for (const { name, delivery } of messages) {
      liveCut(`before-${name}-received`);
      await reached(`the plugin to receive the left ${name} frame`, () =>
        relay.answers(delivery).some(({ data }) => data === "received") ? true : undefined,
      Math.min(5_000, QUEUE_RUN_MAX_MS - (Date.now() - run.at)));
    }
    await Bun.sleep(BEHIND_THE_RUN_MS);
    requireCut("left-mail-held-before-native-resume");
    await asSetup(nativeResume(host, source, sourceAnchor.words, leaving.words, async () => {
      premise(host.id === source, "The native /resume did not display the source thread");
      requireCut("before-first-human-prompt-on-source");
    }));
    requireCut("after-source-registration", true);
    const after = engineOf(host);
    premise(after.engine.pid === before.engine.pid && after.engine.started === before.engine.started,
      "Another Codex process serves the resumed source");
    let sourceClaim: Json;
    try {
      sourceClaim = await until("the real role and saved role to move from LEFT to SOURCE at native /resume", async () => {
        liveCut("while-reading-the-resumed-role-holder");
        const claim = await relay.get(rig.listener, `/v1/roles/${role.name}`);
        liveCut("after-reading-the-resumed-role-holder");
        return claim.holder === source &&
          present(join(host.stateDir, "roles", `${encodeURIComponent(source)}.json`)).includes(role.name)
          ? claim : undefined;
      }, Math.max(1, QUEUE_RUN_MAX_MS - (Date.now() - run.at)));
    } catch (error) {
      if (error instanceof DeadlineError)
        throw new Refusal("The role and its saved file did not move before the stopped /resume cut expired", { cause: error });
      throw error;
    }
    requireCut("after-source-role-holder-read", true);
    assert.equal(sourceClaim.holder, source, "The real role did not move from LEFT to SOURCE at native /resume");
    assert(present(join(host.stateDir, "roles", `${encodeURIComponent(source)}.json`)).includes(role.name),
      "The resumed source did not save the held role");
    const prompts = shownRows(host.allRollouts(), RESUME_PROMPT).filter(({ rollout }) => rollout.thread === source);
    premise(prompts.length === 1 && prompts[0]?.route === "user",
      "The resumed source has no unique first human prompt from nativeResume");
    const prompt = prompts[0]!;
    assert.deepEqual(ownFollows(host, source).topics, [], "The source adopted the left thread's topic list");
    assert(!(await host.interests()).includes(topic), "The source subscribed to the left-only topic");
    note("role-moved-at-valid-cut", { source, left, role: role.name, claim: sourceClaim, ...after,
      prompt: { path: basename(prompt.rollout.path), start: prompt.start, at: prompt.row.timestamp },
      sourceFollows: ownFollows(host, source).topics, leftFollows: ownFollows(host, left).topics });

    const fresh = await shownOnce(running, await role.send("fresh-after-native-role-resume"), source);
    await waitFor("all plugin-held left mail to reach the resumed source", () =>
      messages.every(({ words }) => threadsThatShow(host, words).includes(source)), ARRIVAL_MS);
    const requireRows = (step: string, once: boolean): void => {
      const found = look(step);
      const missing = found.filter(({ rows }) => !rows.some(({ thread }) => thread === source));
      assert.equal(missing.length, 0, `${RED}: ${missing.map(({ name }) => name).join(", ")}`);
      const elsewhere = found.filter(({ rows }) => rows.some(({ thread }) => thread !== source));
      assert.equal(elsewhere.length, 0,
        `The left thread showed pending mail after role resume: ${elsewhere.map(({ name }) => name).join(", ")}`);
      const early = found.filter(({ rows }) => rows.some(({ path, start }) =>
        path !== basename(prompt.rollout.path) || start <= prompt.start));
      assert.equal(early.length, 0,
        `Pending left mail showed before the source's human prompt: ${early.map(({ name }) => name).join(", ")}`);
      const subscribed = found.filter(({ name, frames }) => name === "topic" &&
        frames.some(({ session }) => session === source));
      assert.equal(subscribed.length, 0, "The source received the left-only topic through a listener subscription");
      assert.deepEqual(threadsThatShow(host, sourceAnchor.words), [source],
        "The resumed source did not retain its pre-existing message exactly once");
      for (const message of [initialLeftAnchor, ...handled]) {
        assert.deepEqual(threadsThatShow(host, message.words), [left],
          "A previously handled left baseline moved or repeated at /resume");
        assert.equal(shownRows(host.allRollouts(), message.words)
          .reduce((total, { text }) => total + text.split(message.words).length - 1, 0), 1,
        "A previously handled left baseline repeated within a row at /resume");
      }
      assert.equal(shownRows(host.allRollouts(), sourceAnchor.words)
        .reduce((total, { text }) => total + text.split(sourceAnchor.words).length - 1, 0), 1,
      "The retained source message repeated within a row at /resume");
      if (once) {
        const repeated = found.filter(({ rows, occurrences }) => rows.length !== 1 ||
          occurrences.reduce((total, { count }) => total + count, 0) !== 1);
        assert.equal(repeated.length, 0,
          `The resumed source showed pending mail more than once: ${repeated.map(({ name, rows, occurrences }) =>
            `${name} ${rows.length} rows, ${occurrences.reduce((total, { count }) => total + count, 0)} occurrences`).join(", ")}`);
      }
    };
    requireRows("primary-arrival-before-any-replay", false);

    const copied = messages.filter(({ name }) => name !== "topic");
    const copiesOf = ({ words }: Message): Json[] => relay.deliveries.filter(
      ({ session, data }) => session === source && data.includes(words));
    await waitFor("the native listener's direct and role copies on the source", () =>
      copied.every((message) => copiesOf(message).some((frame) => relay.answers(frame).length > 0)), COPIES_MS);
    const absentCopies = copied.filter((message) => !copiesOf(message).some(
      (frame) => relay.answers(frame).length > 0));
    premise(absentCopies.length === 0,
      `No native listener copy to judge for: ${absentCopies.map(({ name }) => name).join(", ")}`);
    await until("every native listener copy to settle on the source", () => {
      for (const message of copied) {
        for (const frame of copiesOf(message)) {
          assert.equal([frame.headers["Envoy-Subject"]].flat()[0], `notifications.agent.${source}`,
            "A native listener copy did not use the source's actual direct subject");
          assert.equal((JSON.parse(frame.data) as Json).topic,
            message.name === "role" ? `notifications.role.${role.name}` : `notifications.agent.${source}`,
            "A native listener copy lost its direct or role envelope route");
        }
      }
      const frames = copied.flatMap(copiesOf);
      assert(!frames.some((frame) => relay.answers(frame).some(({ data }) => data === "nak")),
        "A native listener copy reached the relay give-up path");
      return frames.every((frame) => relay.answers(frame).some(({ data }) => data === "done")) &&
        !messages.some(({ words }) => [source, left].some((thread) => isQueued(host, thread, words)))
        ? true : undefined;
    }, 180_000);
    await host.idle();
    await Bun.sleep(2 * QUEUE_LOOK_MS);
    await host.idle();
    requireRows("primary-settled-without-any-replay", true);
    assert.deepEqual(threadsThatShow(host, fresh.words), [source],
      "Fresh role mail did not remain exactly once on the resumed source");
    assert.equal(shownRows(host.allRollouts(), fresh.words)
      .reduce((total, { text }) => total + text.split(fresh.words).length - 1, 0), 1,
    "Fresh role mail repeated within one source row");
    assert.deepEqual(ownFollows(host, source).topics, [], "The source later adopted the left topic list");
    assert(!(await host.interests()).includes(topic), "The source later subscribed to the left-only topic");
    await role.heldBy(source);
    const finalClaim = await relay.get(rig.listener, `/v1/roles/${role.name}`);
    assert.equal(finalClaim.holder, source, "The actual role holder left the resumed source");
    note("primary-complete-without-replay", { source, left, role: role.name, claim: finalClaim,
      sourceAnchor: sourceAnchor.words, freshRole: fresh.words,
      copies: copied.map((message) => ({ name: message.name, words: message.words,
        frames: copiesOf(message).map((frame) => ({ at: frame.at, session: frame.session,
          subject: [frame.headers["Envoy-Subject"]].flat()[0],
          answers: relay.answers(frame).map(({ data }) => data) })) })),
      stoppedRunCoverage: "Direct only; its admitted left attempt is not a plugin-only move proof. Its source listener copy must show once.",
    });
    await host.capture("role-resume-complete");
    failed = false;
  } finally {
    await endHost(host, failed);
  }
}
