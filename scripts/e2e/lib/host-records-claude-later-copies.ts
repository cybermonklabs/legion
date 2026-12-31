import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, readdirSync, truncateSync } from "node:fs";
import { join } from "node:path";
import { handled, restart, tag } from "./host-records-claude-handled";
import { freeze, owned, signal } from "./host-records-codex-process";
import { openDispatchGate } from "./host-records-dispatch-gate";
import type { Host } from "./host-records-host";
import {
  AWAY,
  type CopySession,
  correctedWords,
  killedAtTheTake,
  lateWhileDispatchIsAway,
  otherModeAfterTheUpgrade,
  retryWithItsOwnKey,
  type TakenSession,
} from "./host-records-later-copies";
import { hostRecords, jsonl, matching, Refusal, record, rowText, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { startBusyTurn } from "./host-records-terminal";

const HANDED_OVER_MS = 3_000;
const NOTE_TRIES = 10;
const COMMAND = "hr-later";

/** A host with a command of its own for each of two marks, before its first start, and the session that the schedules drive. */
function opened(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): { readonly host: Host; readonly session: CopySession } {
  const { model, relay } = scenarios;
  const host = scenarios.host(dir, isAtTerminal);
  const marks = [randomUUID(), randomUUID()] as const;
  for (const mark of marks)
    host.files[`config/commands/${COMMAND}-${mark}.md`] =
      `---\ndescription: A command of the later-copies proof.\nallowed-tools: Bash\n---\n!\`${model.command(mark)}\`\n`;
  const session: CopySession = {
    relay,
    id: host.id,
    dir,
    tag,
    rows: async (words) => matching(await host.stored("transcript"), host.id, words).map(rowText),
    restart: async () => {
      await restart(host);
      await handled(scenarios, host, "after-the-restart");
    },
    sql: (statement) => host.dispatchSql(statement),
    capture: (label) => host.capture(label),
    command: { marks, text: (mark) => `/${COMMAND}-${mark}`, ran: (mark) => model.ran(mark) },
  };
  return { host, session };
}

function claudeCompaction(host: Host): NonNullable<CopySession["compact"]> {
  const text = (mark: string): string => `/compact ${mark}`;
  const started = randomUUID();
  host.files["cwd/.claude/settings.json"] = JSON.stringify({
    hooks: {
      PreCompact: [{
        matcher: "manual",
        hooks: [{ type: "command", command: `${host.model.command(started)} > /dev/null`, timeout: 30 }],
      }],
    },
  });
  const boundaries = async () =>
    jsonl(await host.stored("transcript")).filter(
      ({ type, subtype, sessionId }) =>
        type === "system" && subtype === "compact_boundary" && sessionId === host.id
    );
  return {
    text,
    count: async () => [host.model.ran(started), (await boundaries()).length] as const,
    control: async (mark, send) => {
      const known = new Set((await boundaries()).map(({ uuid }) => uuid));
      const requestFrom = host.model.requests.length;
      const history = tag("compact-control-history");
      const historyDone = await host.promptStarted(history);
      await until("Claude Code's control history to reach the scripted model", () =>
        host.model.requests.slice(requestFrom).some(
          ({ input }) => JSON.stringify(input.messages).includes(history)
        ) ? true : undefined
      );
      await historyDone();
      await send();
      const result = await until(
        "Claude Code's Dispatch /compact control to save its boundary and linked summary",
        async () => {
          const rows = jsonl(await host.stored("transcript"));
          const boundary = rows.find(
            ({ type, subtype, sessionId, uuid }) =>
              type === "system" &&
              subtype === "compact_boundary" &&
              sessionId === host.id &&
              !known.has(uuid)
          );
          if (boundary === undefined) return undefined;
          const summary = rows.find(
            ({ type, isCompactSummary, parentUuid, message }) =>
              type === "user" &&
              isCompactSummary === true &&
              parentUuid === boundary.uuid &&
              typeof message?.content === "string" &&
              message.content.trim() !== ""
          );
          return summary === undefined ? undefined : { boundary, summary };
        },
        120_000
      );
      assert.equal(host.model.ran(started), 1, "Claude Code's Dispatch /compact control ran no manual PreCompact hook");
      const requests = host.model.requests.slice(requestFrom);
      assert(
        requests.some(({ input }) => JSON.stringify(input.messages).includes(mark)),
        "Claude Code's Dispatch /compact control sent no marked compaction request to the scripted model"
      );
      record(join(host.dir, "compact-control.jsonl"), { mark, requestFrom, requests, ...result });
    },
  };
}

export async function claudeOtherModeAfterTheUpgrade(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  const { model, relay, rig } = scenarios;
  if (!rig.basePlugin)
    throw new Refusal("upgrade/other-mode-after-the-upgrade requires --base <40-hex commit>");
  const next = process.env.HOST_RECORDS_STAYS_ON_BASE === "1" ? "base" : "head";
  const { host, session } = opened(scenarios, dir, isAtTerminal);
  await host.start(false, rig.basePlugin);
  await otherModeAfterTheUpgrade({
    ...session,
    works: async () => {
      const busy = await startBusyTurn(scenarios, host);
      const turn = await relay.heldTurn(host);
      return { turnId: turn.frame.turnId, release: () => model.release(busy) };
    },
    holdCommand: (mark) => model.hold(mark),
    releaseCommand: (mark) => model.release(mark),
    upgrade: (between) => scenarios.changeBuild(host, next, async () => between()),
    restart: () => scenarios.changeBuild(host, next),
  });
}

export async function claudeCorrectedWords(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  const { host, session } = opened(scenarios, dir, isAtTerminal);
  await host.start();
  await correctedWords({
    ...session,
    stopAtTheRow: async (words, send) => {
      const busy = await startBusyTurn(scenarios, host);
      const delivery = await send();
      await Bun.sleep(HANDED_OVER_MS);
      const plugins = owned((environment) =>
        environment.includes(`HOST_RECORDS_RUN=${host.run}`)
      ).filter(({ argv }) => argv[1]?.endsWith("envoy-channel.js"));
      assert.equal(plugins.length, 1, "The session has not one plugin process");
      await freeze(plugins[0]!.pid);
      scenarios.model.release(busy);
      await scenarios.shown(host, words);
      return delivery;
    },
    isRecorded: async ({ data }) => {
      const { event_id: eventId } = JSON.parse(data);
      return hostRecords(await host.stored("records")).some(
        ({ kind, payload }) => kind === "completion" && payload.identity.eventId === eventId
      );
    },
  });
}

export async function claudeLateWhileDispatchIsAway(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  const { rig, selection } = scenarios;
  for (const state of AWAY) {
    const own = join(dir, state);
    const gate = await openDispatchGate(rig, selection.placement, own);
    const { host, session } = opened(scenarios, own, isAtTerminal);
    host.reachDispatchBy(gate);
    const compact = claudeCompaction(host);
    await host.start();
    await handled(scenarios, host, "before-the-late-one");
    await lateWhileDispatchIsAway(
      {
        ...session,
        gate,
        compact,
        works: async () => {
          const busy = await startBusyTurn(scenarios, host);
          return () => scenarios.model.release(busy);
        },
        records: () => host.stored("records"),
        revive: (between) => restart(host, between),
        ...(isAtTerminal ? { takesLate: true as const } : {}),
      },
      state
    );
  }
}


export async function claudeRetryWithItsOwnKey(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  const { host, session } = opened(scenarios, dir, isAtTerminal);
  await host.start();
  await retryWithItsOwnKey(session);
}

const SENT_BEFORE_THE_FREEZE_MS = 500;

/** Leaves a frozen session's transcript as a kill just before the message's row would have left it. */
function endBeforeTheRow(file: string, session: string, words: string): void {
  let end = 0;
  for (const line of readFileSync(file, "utf8").split("\n")) {
    if (matching(line, session, words).length > 0) {
      truncateSync(file, end);
      return;
    }
    end += Buffer.byteLength(line) + 1;
  }
}

/** A session on the released build for `killedAtTheTake`, with what that build notes of a person's message. */
async function takenSession(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean,
  isAfterTheNote: boolean
): Promise<TakenSession> {
  const { model, relay, rig, selection } = scenarios;
  if (!rig.basePlugin)
    throw new Refusal("A kill of the released plugin at a take requires --base <40-hex commit>");
  const next = process.env.HOST_RECORDS_STAYS_ON_BASE === "1" ? "base" : "head";
  const gate = await openDispatchGate(rig, selection.placement, dir);
  const { host, session } = opened(scenarios, dir, isAtTerminal);
  host.reachDispatchBy(gate);
  await host.start(false, rig.basePlugin);
  const turns = join(
    host.root,
    "config",
    "envoy-plugin-data",
    "turns",
    encodeURIComponent(host.id)
  );
  const note = (messageId: string): string =>
    join(`${turns}.taken`, `${encodeURIComponent(messageId)}.taken`);
  const take: NonNullable<TakenSession["take"]> = async (_words, mode) => {
    for (let count = 1; count <= NOTE_TRIES; count += 1) {
      const words = tag(`noted-${count}`);
      const isBusy = count % 2 === 1;
      const busy = isBusy ? await startBusyTurn(scenarios, host) : undefined;
      const floor = relay.deliveries.length;
      const { id } = await relay.person(host.id, words, mode);
      const end = Date.now() + 30_000;
      const letGoAt = Date.now() + HANDED_OVER_MS;
      let isHeld = isBusy;
      while (!existsSync(note(id))) {
        assert(Date.now() < end, "The released build never noted the message");
        if (isHeld && Date.now() > letGoAt) {
          model.release(busy!);
          isHeld = false;
        }
        await Bun.sleep(1);
      }
      for (const { pid } of owned((environment) =>
        environment.includes(`HOST_RECORDS_RUN=${host.run}`)
      ))
        signal(pid, "SIGSTOP");
      const files = readdirSync(join(host.root, "config", "projects"), { recursive: true })
        .map((name) => join(host.root, "config", "projects", String(name)))
        .filter((file) => file.endsWith(`${host.id}.jsonl`));
      const rows = files.reduce(
        (sum, file) => sum + matching(readFileSync(file, "utf8"), host.id, words).length,
        0
      );
      // A request that the frozen process sent before the freeze can still be on its way to the stand-in.
      await Bun.sleep(SENT_BEFORE_THE_FREEZE_MS);
      const isAsked = model.requests.some(({ input }) => JSON.stringify(input).includes(words));
      const isCut = rows > 0 && !isAsked;
      if (isCut) for (const file of files) endBeforeTheRow(file, host.id, words);
      record(join(dir, "notes.jsonl"), { count, isBusy, isHeld, mode, id, rows, isAsked, isCut });
      if (rows === 0 || isCut) {
        if (busy !== undefined && isHeld) model.release(busy);
        return { id, words, delivery: await relay.delivery(host.id, words, floor) };
      }
      for (const { pid } of owned((environment) =>
        environment.includes(`HOST_RECORDS_RUN=${host.run}`)
      ))
        signal(pid, "SIGCONT");
      if (busy !== undefined && isHeld) model.release(busy);
      await relay.done(await relay.delivery(host.id, words, floor));
      const between = tag(`after-try-${count}`);
      const mark = relay.deliveries.length;
      await relay.publish(host.id, between);
      await relay.done(await relay.delivery(host.id, between, mark));
      await scenarios.shown(host, between);
      await Bun.sleep(HANDED_OVER_MS);
    }
    throw new Refusal(`In ${NOTE_TRIES} tries the note never stood before the message's line`);
  };
  return {
    ...session,
    gate,
    ...(isAfterTheNote ? { take } : {}),
    notes: (messageId) => ({
      taken: existsSync(note(messageId)),
      handled:
        existsSync(`${turns}.json`) &&
        readFileSync(`${turns}.json`, "utf8").includes(`${messageId}#1`),
    }),
    restart: () => scenarios.changeBuild(host, next),
    upgrade: isAfterTheNote
      ? async (between) => {
          await host.kill();
          await between();
          host.image = undefined;
          await host.start(true, next === "base" ? rig.basePlugin : rig.plugin);
        }
      : (between) => scenarios.changeBuild(host, next, between),
  };
}

export async function claudeKilledAtTheTake(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  await killedAtTheTake(
    (name) => takenSession(scenarios, join(dir, name), isAtTerminal, false),
    dir
  );
}

/** The kill falls after the released build noted the message, and before Claude Code writes its line. */
export async function claudeKilledAfterTheNote(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  await killedAtTheTake(
    (name) => takenSession(scenarios, join(dir, name), isAtTerminal, true),
    dir
  );
}
