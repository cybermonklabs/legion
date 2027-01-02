import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readdirSync } from "node:fs";
import { basename, join } from "node:path";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import { nativeFork, nativeResume, ownFollows } from "./host-records-codex-fork-topics";
import { marker } from "./host-records-codex-host";
import {
  AFTER_THE_RUN_SECS,
  isQueued,
  QUEUE_LOOK_MS,
  shownOnce,
  threadsThatShow,
  unloadThreadsAfter,
} from "./host-records-codex-pod";
import { freeze, inspect, type QueueRun, signal } from "./host-records-codex-process";
import { engineOf, find, type Message, stopped } from "./host-records-codex-role-new";
import { shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { claimedRole } from "./host-records-role";
import { DeadlineError, endHost, type Json, jsonl, present, record, Refusal, until } from "./host-records-runtime";

const QUEUE_RUN_MAX_MS = 30_000;
const BEHIND_THE_RUN_MS = 2_000;
const ARRIVAL_MS = 120_000;
const COPIES_MS = 60_000;
const ROLE_MOVE_MS = 10_000;
const ROLE_JUDGE_MIN_MS = 3_000;
const CUT_RECHECK_MS = 1_000;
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

export async function codexLoadedRoleResume(
  scenarios: CodexScenarios, dir: string, nextServerStarts?: "after-the-prompt" | "before-the-prompt"
): Promise<void> {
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
    premise(sourceServers.length === 1 && before.plugins.every(({ pid, started }) => inspect(pid)?.started === started),
      "The native /new did not retain LEFT and create exactly one distinct SOURCE plugin server");
    const sourceRollouts = host.allRollouts().filter(({ thread }) => thread === source);
    const sourceStart = shownRows(sourceRollouts, "HOST-RECORDS-CODEX-START-");
    premise(sourceStart.length === 1 && sourceStart[0]?.route === "user",
      "The native /new source has no unique initial human prompt");
    const startupContext = shownRows(sourceRollouts, "").filter(({ route, rollout, start, text }) =>
      route === "hook" && rollout.path === sourceStart[0]!.rollout.path && start < sourceStart[0]!.start && text !== "")
      .map(({ rollout, start, row, text }) => ({ path: rollout.path, start, ordinal: row.ordinal, text }));
    premise(startupContext.length > 0, "The source has no native SessionStart context to distinguish a reload");
    const sourceFloor = sourceRollouts.map(({ path, size }) => ({ path, size }));
    premise(ownFollows(host, source).topics.length === 0,
      "The source inherited the left thread's topic instead of keeping its own empty list");
    const fork = await asSetup(nativeFork(host));
    premise(fork.source === source && fork.child.thread !== source && fork.child.thread !== left,
      "The retaining native /fork did not leave a distinct, genuine child of SOURCE");
    const child = fork.child.thread;
    const sessionFile = join(host.stateDir, "codex-sessions", `${before.engine.pid}.json`);
    const sessionRecord = (): Json | undefined => {
      const raw = present(sessionFile);
      return raw === "" ? undefined : JSON.parse(raw) as Json;
    };
    const childState = () => ({
      session: sessionRecord() ?? null,
      sharedSessionRecordExists: existsSync(join(host.stateDir, "codex-sessions", String(before.engine.pid), `${child}.json`)),
      follows: ownFollows(host, child),
      roleFileExists: existsSync(join(host.stateDir, "roles", `${encodeURIComponent(child)}.json`)),
      prompts: shownRows(host.allRollouts().filter(({ thread }) => thread === child), "")
        .filter(({ route }) => route === "user").map(({ start, text }) => ({ start, text })),
    });
    const requireUnpromptedChild = (state: ReturnType<typeof childState>): void => {
      premise(state.session?.session_id === source && !state.sharedSessionRecordExists &&
        state.follows.rows.length === 0 && state.follows.topics.length === 0 && !state.roleFileExists &&
        state.prompts.length === 0,
      "The unprompted retaining fork child acquired a session record, follow, role or human prompt");
    };
    const afterFork = childState();
    requireUnpromptedChild(afterFork);
    const sourceClaimAfterFork = await asSetup(relay.get(rig.listener, `/v1/roles/${role.name}`));
    const beforeLeavingFork = childState();
    note("source-retained-by-unprompted-native-fork", { source, left, child, afterFork,
      beforeLeavingFork, claim: sourceClaimAfterFork, engine: fork.engine, historyBase: fork.child.base });
    requireUnpromptedChild(beforeLeavingFork);
    premise(sourceClaimAfterFork.holder === source,
      "The retaining native /fork moved SOURCE's listener role before the preparatory LEFT resume");
    const ownerDirectory = join(host.stateDir, "codex-servers", String(before.engine.pid));
    const readOwner = (): { seq: number; pid: number; started: string | null; standby: boolean } | undefined => {
      if (!existsSync(ownerDirectory)) return undefined;
      const entries = readdirSync(ownerDirectory).filter((name) => /^\d+\.json$/.test(name)).flatMap((name) => {
        const raw = present(join(ownerDirectory, name));
        premise(raw !== "", `A Codex server ownership entry was unreadable: ${name}`);
        const entry = JSON.parse(raw) as Json;
        premise(typeof entry.pid === "number", `A Codex server ownership entry has no PID: ${name}`);
        const running = inspect(entry.pid);
        const started = typeof entry.started === "string" ? entry.started : null;
        return running !== undefined && (started === null || started === running.started)
          ? [{ seq: Number.parseInt(name), pid: entry.pid as number, started, standby: entry.standby === true }]
          : [];
      }).sort((a, b) => a.seq - b.seq);
      const owner = entries[0];
      return owner && !existsSync(join(ownerDirectory, `${owner.seq}.${owner.pid}.stopping`)) ? owner : undefined;
    };
    const roleOfAReturnBeforeTheNextServerStarts = async (): Promise<void> => {
      const waiting = sourceServers[0]!;
      const owner = readOwner();
      premise(owner !== undefined && before.plugins.some(({ pid }) => pid === owner.pid),
        "LEFT's first plugin server does not own this Codex before the return");
      const isFirstServerGone = () =>
        before.plugins.every(({ pid, started }) => inspect(pid)?.started !== started);
      const rolesSaved = (): Json => {
        const directory = join(host.stateDir, "roles");
        return existsSync(directory)
          ? Object.fromEntries(readdirSync(directory).map((name) => [name, present(join(directory, name))]))
          : {};
      };
      const registrationOf = async (session: string): Promise<Json> => {
        const answer = await fetch(`${rig.listener}/v1/registry/${session}?view=registration`, {
          signal: AbortSignal.timeout(5_000),
        });
        return answer.ok
          ? { status: answer.status, by: ((await answer.json()) as Json).client_instance_id ?? null }
          : { status: answer.status };
      };
      const standing = async (): Promise<Json> => ({
        source, left, child, waiting: inspect(waiting.pid) ?? null, owner: readOwner() ?? null,
        session: sessionRecord() ?? null, rolesSaved: rolesSaved(),
        registrations: { source: await registrationOf(source), left: await registrationOf(left) },
        servers: host.pluginProcesses().map(({ pid, started, state }) => ({ pid, started, state })),
      });
      let thawed: Promise<void> | undefined;
      try {
        await asSetup(freeze(waiting.pid));
        note("next-server-stopped", await asSetup(standing()));
        try {
          await nativeResume(host, left, initialLeftAnchor.words, sourceAnchor.words, async () => {
            await reached("LEFT's first plugin server to end before the prompt", () =>
              isFirstServerGone() ? true : undefined, 30_000);
            if (nextServerStarts !== "before-the-prompt") return;
            note("next-server-starts-before-the-prompt", await asSetup(standing()));
            signal(waiting.pid, "SIGCONT");
            await reached("SOURCE's server to hold the role for SOURCE before the prompt", async () =>
              readOwner()?.pid === waiting.pid && (await registrationOf(source)).status === 200 &&
                (await relay.get(rig.listener, `/v1/roles/${role.name}`)).holder === source ? true : undefined, 30_000);
            note("next-server-serves-source", await asSetup(standing()));
            thawed = Promise.resolve();
          }, () => {
            if (nextServerStarts === "before-the-prompt") return;
            thawed = (async () => {
              try {
                const saved = rolesSaved();
                premise(sessionRecord()?.session_id === left,
                  "The person's first prompt after the return was not recorded before the next server started");
                premise(inspect(waiting.pid)?.state === "T", "The next server did not stand still across the return");
                premise(String(saved[`${encodeURIComponent(source)}.json`] ?? "").includes(role.name) &&
                  saved[`${encodeURIComponent(left)}.json`] === undefined,
                "The role was not saved under SOURCE alone when the next server started");
                note("next-server-starts-after-the-prompt", await standing());
              } finally {
                signal(waiting.pid, "SIGCONT");
              }
            })();
            thawed.catch(() => undefined);
          });
        } catch (error) {
          if (thawed !== undefined) await asSetup(thawed);
          if (error instanceof DeadlineError &&
            error.message.startsWith(`Timed out waiting for Codex plugin registration for ${left} (`))
            throw new Error("The thread did not register again after the return", { cause: error });
          await asSetup(Promise.reject(error));
        }
        premise(thawed !== undefined, "The return had no first prompt");
        await asSetup(thawed);
      } finally {
        if (inspect(waiting.pid)?.state === "T") signal(waiting.pid, "SIGCONT");
      }
      await reached("SOURCE's server to own this Codex", () =>
        readOwner()?.pid === waiting.pid ? true : undefined, 30_000);
      note("left-registered-again", await asSetup(standing()));
      let behind: DeadlineError | undefined;
      try {
        await role.heldBy(left);
      } catch (error) {
        if (!(error instanceof DeadlineError)) await asSetup(Promise.reject(error));
        behind = error as DeadlineError;
      }
      let shownIn: string[] | undefined;
      try {
        const words = await asSetup(role.send("after-the-return"));
        await waitFor("the role's message to show in LEFT", () =>
          threadsThatShow(host, words).includes(left), behind === undefined ? ARRIVAL_MS : 30_000);
        shownIn = threadsThatShow(host, words);
        const beforeAnotherPrompt = await asSetup(standing());
        let holderAfterAnotherPrompt: unknown;
        if (behind !== undefined) {
          await asSetup(host.prompt(marker("another-prompt-after-the-return")));
          await Bun.sleep(ROLE_MOVE_MS);
          const claim = await fetch(`${rig.listener}/v1/roles/${role.name}`, { signal: AbortSignal.timeout(5_000) });
          holderAfterAnotherPrompt = claim.ok ? ((await claim.json()) as Json).holder ?? null : claim.status;
        }
        note("role-after-the-return", { stayedBehind: behind === undefined ? null : String(behind), role: role.name,
          words, shownIn, standing: beforeAnotherPrompt, holderAfterAnotherPrompt: holderAfterAnotherPrompt ?? null,
          shownInAtTheEnd: threadsThatShow(host, words), screen: await asSetup(host.screen()) });
        await asSetup(host.capture("late-server-role"));
      } catch (error) {
        if (behind === undefined) throw error;
        note("evidence-after-the-red-failed", { error: String(error) });
      }
      if (behind !== undefined)
        throw new Error(
          `The role did not come back with the thread; its message shows in ${shownIn === undefined ? "a place that was not read" : shownIn.length === 0 ? "no thread" : shownIn.join(", ")}`,
          { cause: behind });
      const savedForLeft = () =>
        present(join(host.stateDir, "roles", `${encodeURIComponent(left)}.json`)).includes(role.name);
      await waitFor("the role to be saved for LEFT", savedForLeft, 30_000);
      assert(savedForLeft(), "The role came back, but it is not saved for the thread");
      assert.deepEqual(shownIn, [left], "The role's message does not show once in LEFT alone");
    };
    if (nextServerStarts !== undefined) {
      await roleOfAReturnBeforeTheNextServerStarts();
      failed = false;
      return;
    }
    await asSetup(nativeResume(host, left, initialLeftAnchor.words, sourceAnchor.words));
    await asSetup(role.heldBy(left));
    await reached("the left thread's restored saved role", () =>
      present(join(host.stateDir, "roles", `${encodeURIComponent(left)}.json`)).includes(role.name)
        ? true : undefined, 30_000);
    premise(ownFollows(host, left).topics.includes(topic), "The left thread did not restore its own topic");
    await reached("the resumed LEFT session's restored listener topic", async () =>
      (await host.interests()).includes(topic) ? true : undefined, 30_000);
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
    const requireLoadedSource = (stage: string): void => {
      const plugins = host.pluginProcesses();
      const rollouts = host.allRollouts().filter(({ thread }) => thread === source);
      const repeatedStartup = shownRows(rollouts, "").filter(({ route, rollout, start, text }) =>
        route === "hook" && start >= (sourceFloor.find(({ path }) => path === rollout.path)?.size ?? 0) &&
        startupContext.some((context) => text.includes(context.text)))
        .map(({ rollout, start, row }) => ({ path: rollout.path, start, ordinal: row.ordinal, at: row.timestamp }));
      const retained = sourceServers.map(({ pid, started }) => ({ pid, started, now: inspect(pid) ?? null }));
      const newServers = plugins.filter(({ pid, started }) =>
        !ready.plugins.some((old) => old.pid === pid && old.started === started));
      note("loaded-source-qualification", { stage, source, retained, newServers,
        sourceRollouts: rollouts.map(({ path, size }) => ({ path, size })), repeatedStartup });
      premise(retained.every(({ started, now }) => now?.started === started),
        `The actual SOURCE plugin server ended or was replaced: ${stage}`);
      premise(newServers.length === 0, `Native /resume started another plugin server instead of retaining SOURCE: ${stage}`);
      premise(rollouts.length === sourceFloor.length && sourceFloor.every(({ path, size }) =>
        rollouts.some((rollout) => rollout.path === path && rollout.size >= size)),
      `The retained SOURCE rollout was replaced or truncated: ${stage}`);
      premise(repeatedStartup.length === 0,
        `Native /resume repeated SOURCE's SessionStart context; this is a reload, not a held-thread probe: ${stage}`);
    };
    requireLoadedSource("after-setup-resume-left");
    const sourceServer = sourceServers[0]!;
    const threads = [source, left, child];
    const readyOwner = await reached("the original SOURCE server to own the legacy Codex runtime", () => {
      const owner = readOwner();
      return owner?.pid === sourceServer.pid && owner.started === sourceServer.started ? owner : undefined;
    }, 30_000);
    const requireSourceOwner = (stage: string): void => {
      const owner = readOwner();
      note("original-source-owner-qualification", { stage, source, left, child, owner: owner ?? null,
        expected: readyOwner, server: inspect(sourceServer.pid) ?? null, session: sessionRecord() ?? null });
      premise(owner?.seq === readyOwner.seq && owner.pid === sourceServer.pid &&
        owner.started === sourceServer.started && inspect(owner.pid)?.started === owner.started,
      `The original SOURCE plugin server no longer owns the legacy Codex runtime: ${stage}`);
    };
    requireSourceOwner("before-freezing-left-mail");
    const leftClaim = await asSetup(relay.get(rig.listener, `/v1/roles/${role.name}`));
    premise(leftClaim.holder === left, "The actual role is not held by the left session");
    const hooks = jsonl(present(join(host.dir, "declared-hook-bindings.jsonl"))).at(-1);
    premise(hooks && hooks.declared?.length > 0 && hooks.discovered?.length === hooks.declared.length &&
      hooks.discovered.every(({ enabled, trustStatus }: Json) => enabled === true && trustStatus === "trusted"),
    "The installed plugin's declared hooks have no complete native Codex approval evidence");
    const promptHookDeclared = hooks.declared.some(({ eventName }: Json) => eventName === "userPromptSubmit");
    note("ready-before-freezing", {
      source, left, child, topic, role: role.name, claim: leftClaim, ...ready, sourceServers, owner: readyOwner,
      setup: "initial LEFT tools; native /new SOURCE; native /fork unprompted child retains SOURCE; native /resume unretained LEFT; measured /resume held SOURCE",
      sourceAnchor: sourceAnchor.words, leftAnchor: leaving.words, sourceFloor, startupContext,
      sourceFollows: ownFollows(host, source).topics, leftFollows: ownFollows(host, left).topics,
      hooks: { version: hooks.version, sha256: hooks.sha256, promptHookDeclared,
        declared: hooks.declared, discovered: hooks.discovered },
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
    premise(plugin === sourceServer.pid && inspect(plugin)?.started === sourceServer.started,
      "The stopped LEFT queue process is not the original SOURCE owner's own child");
    requireSourceOwner("after-stopping-left-queue-child");
    const messages: Message[] = [first];
    const liveCut = (step: string): void => {
      premise(Date.now() - run.at < QUEUE_RUN_MAX_MS && stopped(run)?.parent === plugin,
        `The same stopped queue process did not survive the /resume cut: ${step}`);
    };
    const look = (step: string) => {
      const found = messages.map((message) => ({
        ...find(scenarios, host, threads, message),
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
      requireLoadedSource(step);
      requireSourceOwner(step);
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
      if (!afterSwitch) {
        premise(![atTheRun, ...later].some(({ frames }) => frames.some(({ answers }) =>
          answers.some((answer) => answer === "done" || answer === "nak"))),
        `A pending message was settled before the measured role-resume prompt: ${step}`);
      }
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
    let qualifiedPrompt: string | undefined;
    try {
      await nativeResume(host, source, sourceAnchor.words, leaving.words, async () => {
        premise(host.id === source, "The native /resume did not display the source thread");
        requireCut("before-first-human-prompt-on-source");
      }, (words) => {
        requireCut("after-first-human-prompt-on-source", true);
        const rows = shownRows(host.allRollouts(), words).filter(({ rollout }) => rollout.thread === source);
        premise(rows.length === 1 && rows[0]?.route === "user",
          "The measured native /resume produced no unique SOURCE human-prompt row");
        qualifiedPrompt = words;
        const adopted = sessionRecord();
        note("measured-prompt-at-qualified-cut", { source, left, child, prompt: words,
          session: adopted ?? null, owner: readOwner() ?? null,
          row: { path: rows[0]!.rollout.path, start: rows[0]!.start, ordinal: rows[0]!.row.ordinal } });
        assert.equal(adopted?.session_id, source,
          "The qualified held-thread resume had not adopted SOURCE by its first prompt-turn callback");
      });
    } catch (error) {
      if (error instanceof Refusal) throw error;
      requireLoadedSource("measured-native-resume-failure");
      requireSourceOwner("measured-native-resume-failure");
      if (qualifiedPrompt === undefined)
        throw new Refusal("The measured native /resume did not reach a qualified first human prompt", { cause: error });
      const registrationTimeout = error instanceof DeadlineError &&
        error.message.startsWith(`Timed out waiting for Codex plugin registration for ${source} (`);
      if (!registrationTimeout && (error instanceof DeadlineError || sessionRecord()?.session_id === source))
        throw new Refusal("The native resume helper failed outside the SOURCE plugin registration wait",
          { cause: error });
      note("measured-resume-product-failure", { source, left, child, prompt: qualifiedPrompt,
        session: sessionRecord() ?? null, error: String(error) });
      throw new Error("The held SOURCE did not adopt or register after its qualified native /resume prompt", { cause: error });
    }
    premise(qualifiedPrompt !== undefined, "The native resume helper did not qualify the first human prompt");
    const firstPrompt = qualifiedPrompt;
    requireSourceOwner("after-measured-native-resume-prompt");
    assert.equal(sessionRecord()?.session_id, source,
      "The original SOURCE owner did not keep SOURCE's session record after native /resume");
    requireCut("after-source-registration", true);
    const after = engineOf(host);
    premise(after.engine.pid === before.engine.pid && after.engine.started === before.engine.started,
      "Another Codex process serves the resumed source");
    const roleCutRemainingMs = QUEUE_RUN_MAX_MS - (Date.now() - run.at);
    premise(roleCutRemainingMs >= ROLE_JUDGE_MIN_MS,
      "Fewer than three seconds of the stopped /resume cut remained after SOURCE registration to judge role movement");
    const roleDeadlineMs = Math.min(ROLE_MOVE_MS, roleCutRemainingMs - CUT_RECHECK_MS);
    const roleDeadlineAt = Date.now() + roleDeadlineMs;
    const readRole = async (): Promise<Json | undefined> => {
      const answer = await fetch(`${rig.listener}/v1/roles/${role.name}`, {
        signal: AbortSignal.timeout(Math.max(1, Math.min(5_000, roleDeadlineAt - Date.now()))),
      });
      if (answer.status === 404) return undefined;
      premise(answer.ok, `The listener answered ${answer.status} for the resumed role`);
      return await answer.json() as Json;
    };
    let answered = false;
    let lastClaim: Json | undefined;
    note("role-movement-deadline", { source, left, role: role.name, roleDeadlineMs, roleCutRemainingMs,
      owner: readOwner() ?? null, session: sessionRecord() ?? null });
    let sourceClaim: Json;
    try {
      sourceClaim = await until("the real role and saved role to move from LEFT to SOURCE at native /resume", async () => {
        liveCut("while-reading-the-resumed-role-holder");
        const claim = await asSetup(readRole().catch((error: unknown) => {
          if (answered && Date.now() >= roleDeadlineAt) return lastClaim;
          throw error;
        }));
        answered = true;
        lastClaim = claim;
        liveCut("after-reading-the-resumed-role-holder");
        return Date.now() < roleDeadlineAt && claim?.holder === source &&
          present(join(host.stateDir, "roles", `${encodeURIComponent(source)}.json`)).includes(role.name)
          ? claim : undefined;
      }, roleDeadlineMs);
    } catch (error) {
      if (!(error instanceof DeadlineError)) throw error;
      requireCut("role-movement-deadline-expired", true);
      premise(answered, "The listener never answered a role lookup before the role-movement deadline");
      note("role-movement-product-failure", { source, left, role: role.name, roleDeadlineMs, claim: lastClaim ?? null,
        session: sessionRecord() ?? null,
        savedSourceRole: present(join(host.stateDir, "roles", `${encodeURIComponent(source)}.json`)),
        owner: readOwner() ?? null, error: String(error) });
      throw new Error(`The qualified held-thread resume did not move role ${role.name} and its saved role file from LEFT to SOURCE within ${roleDeadlineMs} ms`,
        { cause: error });
    }
    requireCut("after-source-role-holder-read", true);
    assert.equal(sourceClaim.holder, source, "The real role did not move from LEFT to SOURCE at native /resume");
    assert(present(join(host.stateDir, "roles", `${encodeURIComponent(source)}.json`)).includes(role.name),
      "The resumed source did not save the held role");
    const prompts = shownRows(host.allRollouts(), RESUME_PROMPT).filter(({ rollout, text }) =>
      rollout.thread === source && text.includes(firstPrompt));
    premise(prompts.length === 1 && prompts[0]?.route === "user",
      "The resumed source has no unique first human prompt from nativeResume");
    const prompt = prompts[0]!;
    note("held-source-first-prompt-qualified", { source, left,
      prompt: { path: basename(prompt.rollout.path), start: prompt.start, ordinal: prompt.row.ordinal,
        at: prompt.row.timestamp }, sourceServers, sourceFloor,
      sessionStartRepeated: false, newSourceServerStarted: false });
    assert.deepEqual(ownFollows(host, source).topics, [], "The source adopted the left thread's topic list");
    assert(!(await host.interests()).includes(topic), "The source subscribed to the left-only topic");
    note("role-moved-at-valid-cut", { source, left, role: role.name, claim: sourceClaim, ...after,
      prompt: { path: basename(prompt.rollout.path), start: prompt.start, at: prompt.row.timestamp },
      sourceFollows: ownFollows(host, source).topics, leftFollows: ownFollows(host, left).topics });

    const fresh = await shownOnce(running, await asSetup(role.send("fresh-after-native-role-resume")), source);
    await waitFor("all plugin-held left mail to reach the resumed source", () =>
      messages.every(({ words }) => threadsThatShow(host, words).includes(source)), ARRIVAL_MS);
    const requireRows = (step: string, once: boolean): void => {
      requireLoadedSource(step);
      requireSourceOwner(step);
      assert.equal(sessionRecord()?.session_id, source, "The original SOURCE owner stopped serving SOURCE");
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
      assert(!frames.some((frame) => relay.answers(frame).some(({ data }, index, answers) => data === "nak" &&
        !answers.slice(0, index).some(({ data }) => data === "refused:startup_deferral"))),
      "A native listener copy reached the relay give-up path without startup deferral");
      return frames.every((frame) => relay.answers(frame).some(({ data }) => data === "done" || data === "nak")) &&
        copied.every((message) => {
          const last = copiesOf(message).at(-1);
          return last !== undefined && relay.answers(last).some(({ data }) => data === "done");
        }) &&
        !messages.some(({ words }) => threads.some((thread) => isQueued(host, thread, words)))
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
    requireLoadedSource("before-primary-completion");
    requireSourceOwner("before-primary-completion");
    assert.equal(sessionRecord()?.session_id, source, "The original SOURCE owner no longer serves SOURCE at completion");
    note("primary-complete-without-replay", { source, left, child, role: role.name, claim: finalClaim,
      owner: readOwner() ?? null, session: sessionRecord() ?? null,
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

export const codexRoleResumeWithALateServer = (scenarios: CodexScenarios, dir: string): Promise<void> =>
  codexLoadedRoleResume(scenarios, dir, "after-the-prompt");

export const codexRoleResumeWithAnEarlyServer = (scenarios: CodexScenarios, dir: string): Promise<void> =>
  codexLoadedRoleResume(scenarios, dir, "before-the-prompt");
