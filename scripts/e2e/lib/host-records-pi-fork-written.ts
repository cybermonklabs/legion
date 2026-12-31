import assert from "node:assert/strict";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { asSetup, premise } from "./host-records-codex-code-mode";
import { newRegistration, registeredProcess } from "./host-records-host";
import type { PiHost } from "./host-records-pi-host";
import { asJsonl, piEntries, piRecords, piRows, piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, matching, Refusal, rowText, until } from "./host-records-runtime";

const STEP_MS = 120_000;
const QUIET_MS = 5_000;

function idle(host: PiHost): Promise<Json> {
  return until(
    "the Pi conversation to be idle",
    async () => {
      const state = await host.state();
      return state.streaming === false && state.settled === true && state.queued === 0
        ? state
        : undefined;
    },
    STEP_MS
  );
}

async function rowsOf(host: PiHost, session: string, words: string): Promise<Json[]> {
  return matching(asJsonl(piRows(await host.journal(session), session)), session, words);
}

async function takesMail(
  scenarios: PiScenarios,
  session: string,
  ended: string | undefined,
  who: string
): Promise<void> {
  await newRegistration(scenarios.rig.listener, session, ended, `${who} to register`, STEP_MS);
  await until(
    `the listener to list the own mail of ${who}`,
    async () =>
      (await scenarios.topics(session)).includes(`notifications.agent.${session}`) ? true : undefined,
    STEP_MS
  );
}

async function keep(host: PiHost, label: string, session: string): Promise<void> {
  writeFileSync(join(host.dir, `${label}-fork-journal.jsonl`), await host.journal(session), { mode: 0o600 });
  writeFileSync(join(host.dir, `${label}-program.log`), host.programLog(), { mode: 0o600 });
}

function completionsOf(journal: string, session: string, eventId: string): Json[] {
  return piRecords(journal).filter(
    (row) =>
      row.kind === "completion" && row.sessionId === session && row.payload?.identity?.eventId === eventId
  );
}

/** Starts this build in a new program on the fork's own id and journal, and waits until it takes mail. */
async function upgradeFork(scenarios: PiScenarios, host: PiHost, fork: Json): Promise<void> {
  const ended = await asSetup(registeredProcess(scenarios.rig.listener, fork.session));
  await asSetup(host.kill());
  const launch = host.launch.bind(host);
  host.launch = (resume, selected) => ({ ...launch(resume, selected), session: fork.session });
  try {
    await host.start(true, scenarios.rig.plugin, false);
  } finally {
    host.launch = launch;
  }
  const state = await host.state();
  premise(
    state.session === fork.session && state.transcript === fork.transcript && state.pid !== fork.pid,
    `The new program did not open the fork's own journal: ${JSON.stringify(state)}`
  );
  await takesMail(scenarios, fork.session, ended, "the upgraded fork");
}

async function shownAndSettled(
  { relay }: PiScenarios,
  host: PiHost,
  session: string,
  words: string
): Promise<Json> {
  const floor = relay.deliveries.length;
  await relay.publish(session, words);
  return until(
    `the fork to show and settle ${words}`,
    async () =>
      (await rowsOf(host, session, words)).length > 0
        ? relay.answered(session, words, floor)
        : undefined,
    STEP_MS
  );
}

/**
 * Today's release opens a session that holds this build's records, forks it, and shows a message in the fork.
 * The fork is then upgraded, and the message comes again at a new place in the stream, as it does after the stream was restored.
 */
export async function piForkWrittenByMain(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay, rig, selection } = scenarios;
  if (!selection.base || !rig.basePlugin)
    throw new Refusal("lost-record/pi-fork-written-by-main needs --base <40-hex main commit>");
  const storage = process.env.HOST_RECORDS_PI_STORAGE;
  if (storage !== "file" && storage !== "sql")
    throw new Refusal("lost-record/pi-fork-written-by-main needs HOST_RECORDS_PI_STORAGE to be file or sql");
  const host = scenarios.pi(dir, { storage });
  let opened: string | undefined;
  try {
    await asSetup(host.start());
    await asSetup(scenarios.take(host, piTag("handled-before-the-fork")));
    await asSetup(idle(host));
    premise(piRecords(await asSetup(host.journal())).length > 0, "The first session has no host record to copy");
    await asSetup(scenarios.changeBuild(host, "base"));
    const first = await asSetup(idle(host));
    premise((await asSetup(host.omp({ type: "fork" }))).cancelled === false, "Pi cancelled the fork");
    const fork = await asSetup(idle(host));
    const session: string = fork.session;
    opened = session;
    premise(session !== host.id && fork.pid === first.pid, "Pi did not fork inside today's release");
    await asSetup(takesMail(scenarios, session, undefined, "the fork under today's release"));
    premise(
      piRecords(await asSetup(host.journal(session))).some((row) => row.sessionId === host.id),
      "The fork holds no copied record of the first session"
    );

    const words = piTag("shown-in-the-fork-by-todays-release");
    const delivery = await asSetup(shownAndSettled(scenarios, host, session, words));
    await asSetup(idle(host));
    const journal = await asSetup(host.journal(session));
    premise(
      (await asSetup(rowsOf(host, session, words))).length === 1,
      "Today's release did not show the message once in the fork"
    );
    premise(
      piRecords(journal).every((row) => row.sessionId === host.id),
      "Today's release wrote a host record of this build in the fork"
    );
    scenarios.note(host, "fork-written-by-main", {
      first: host.id,
      fork: session,
      storage,
      base: selection.base,
      words,
      card: piEntries(journal).filter((entry) => JSON.stringify(entry).includes(words)),
      consumerStates: piEntries(journal).filter(
        ({ type, customType, data }) =>
          type === "custom" && customType === "envoy-consumer-state" && JSON.stringify(data).includes(session)
      ).length,
      delivery,
    });

    await asSetup(keep(host, "written-by-main", session));
    await upgradeFork(scenarios, host, fork);
    const { event_id: eventId } = JSON.parse(delivery.data) as Json;
    const taken = completionsOf(await host.journal(session), session, eventId);
    const after = piTag("first-mail-after-the-upgrade");
    await shownAndSettled(scenarios, host, session, after);
    await relay.replay(delivery, session);
    await relay.done(await relay.redeliver(delivery));
    await idle(host);
    await Bun.sleep(QUIET_MS);
    const rows = await rowsOf(host, session, words);
    const known = completionsOf(await host.journal(session), session, eventId);
    scenarios.note(host, "fork-after-the-upgrade", {
      rows: rows.map(rowText),
      completionsBeforeTheCopy: taken,
      completionsAfterTheCopy: known,
    });
    assert.equal(
      rows.length,
      1,
      `A card that today's release wrote in the fork shows ${rows.length} times after the fork's upgrade`
    );
    assert.equal((await rowsOf(host, session, after)).length, 1, "The fork's new mail does not show once");
    assert.equal(
      known.length,
      1,
      `The upgraded fork has ${known.length} completions of its own for the message that today's release showed`
    );
  } finally {
    try {
      if (host.active && opened !== undefined) await keep(host, "final", opened);
    } catch (error) {
      scenarios.note(host, "final-fork-not-kept", { error: String(error) });
    }
    if (host.active) await host.kill();
  }
}
