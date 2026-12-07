// An Oh My Pi session whose inbound is the listener's relay socket (`ENVOY_INBOUND=listener`): the
// real extension, in a process of its own (`test/relay-session-process.ts`), opens the socket for
// its session with the listener's bearer (`ENVOY_TOKEN`, a Dispatch agent token as an edge listener
// admits it), takes its relay subject on it, and opens no live view, since the socket carries no
// agent stream and refuses that subject (`subject_not_granted`); a session whose own relay subject
// the listener refuses is told why; and each reopen of the socket begins a new epoch, which reaches
// the Legion entry's taker as a NATS reconnect's does. The socket is a stand-in
// (`@legion/envoy-client/test/relay-socket-stand-in`), which this process runs and reads. Each
// session's pod also has a broker route, beside which the bearer is still the socket's credential.
import { expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  standInDeliverSubject,
  startRelaySocketStandIn,
} from "@legion/envoy-client/test/relay-socket-stand-in";
import type { EnvoyTaskSignal } from "@legion/pi-shared/interface";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { runRelaySession } from "../test/relay-session-report";

const tempDir = temporaryDirectories("pi-envoy-relay-socket");
const SESSION = "ses_relay_socket";
/** The listener's bearer each session opens its socket with, the one the stand-in admits. */
const RELAY_BEARER = fixtureSecret("agent");

test("a relay socket session takes its relay subject on the socket and no agent stream", async () => {
  const server = startRelaySocketStandIn({ bearers: [RELAY_BEARER] });
  try {
    const home = tempDir();
    const tokenFile = join(home, "token");
    writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`);
    const report = await runRelaySession({
      session: SESSION,
      cwd: import.meta.dir,
      // Only what the session reads: no NATS server, no Dispatch, no envoy.json of the developer's.
      env: {
        PATH: process.env.PATH,
        TMPDIR: process.env.TMPDIR,
        HOME: home,
        ENVOY_CONFIG_FILE: join(home, "envoy.json"),
        ENVOY_URL: server.url,
        ENVOY_INBOUND: "listener",
        ENVOY_TOKEN: RELAY_BEARER,
        AGENT_SECRETS_URL: server.url,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      },
    });
    const opened = server.upgrades.filter((upgrade) => upgrade.status === 101);
    if (opened.length === 0) {
      throw new Error(
        `the session opened no relay socket; upgrades ${JSON.stringify(server.upgrades)}, lines ${JSON.stringify(report.lines)}`
      );
    }
    expect(opened.map((upgrade) => upgrade.session)).toEqual([SESSION]);
    expect(opened.map((upgrade) => upgrade.authorization)).toEqual([`Bearer ${RELAY_BEARER}`]);
    if (server.refusedSubs.length > 0) {
      throw new Error(
        `the stand-in refused these subscribes: ${server.refusedSubs.map((sub) => sub.subject).join(", ")}`
      );
    }
    expect(server.subs).toEqual([{ session: SESSION, subject: standInDeliverSubject(SESSION) }]);
    expect(report.notices.join("\n")).toContain(
      "Envoy's inbound messages come through the listener's relay socket (ENVOY_INBOUND is listener), which carries no live view: the Agents page shows nothing of this session's turns"
    );
    // The fixture's hook removes HOME after the row, within Bun's 5 s bound on a hook: the session
    // process must leave no transpiler cache there (`runReportingProcess`), which held about 360
    // files and outlasted that bound on a loaded box.
    const left = readdirSync(home, { recursive: true });
    expect(left.length).toBeLessThan(20);
  } finally {
    server.stop();
  }
});

// The wire lets the listener answer any `sub` `subject_not_granted`. #4658 answers so only a
// subject other than the session's own, and closes the socket 1013 when NATS refuses a subscribe;
// a listener that refused the session's own subject would leave a dead subscription unless it
// ends with that error, as a nats.js one the server refused does. So the session is told why it
// receives nothing, rather than told it holds no relay subject with no reason.
test("a relay subject the listener refuses is told naming why", async () => {
  const server = startRelaySocketStandIn({ bearers: [RELAY_BEARER] });
  server.refuseOwnSubject = true;
  try {
    const home = tempDir();
    const tokenFile = join(home, "token");
    writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`);
    const refusal = `the listener's relay socket refused the subject ${standInDeliverSubject(SESSION)} (subject_not_granted)`;
    const report = await runRelaySession({
      session: SESSION,
      cwd: import.meta.dir,
      env: {
        PATH: process.env.PATH,
        TMPDIR: process.env.TMPDIR,
        HOME: home,
        ENVOY_CONFIG_FILE: join(home, "envoy.json"),
        ENVOY_URL: server.url,
        ENVOY_INBOUND: "listener",
        ENVOY_TOKEN: RELAY_BEARER,
        AGENT_SECRETS_URL: server.url,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      },
      waitFor: "receives nothing",
    });
    expect(server.refusedSubs[0]).toEqual({
      session: SESSION,
      subject: standInDeliverSubject(SESSION),
      code: "subject_not_granted",
    });
    const told = report.lines.filter((line) => line.includes("receives nothing"));
    if (told.length === 0) {
      throw new Error(`the session was never told it receives nothing: ${JSON.stringify(report)}`);
    }
    expect(told[0]).toContain(refusal);
  } finally {
    server.stop();
  }
});

// A session on the relay socket is relayed no task frame: only an edge listener serves the socket,
// and an edge listener runs no task relay. A reopen of the socket takes the subject again on the
// new socket and begins a new epoch, whose first registration answer the Legion entry's taker is
// told of, as it is of a NATS reconnect's.
test("a reopen of the relay socket takes the relay subject again and tells the Legion entry's taker a new epoch", async () => {
  const server = startRelaySocketStandIn({ bearers: [RELAY_BEARER] });
  try {
    const home = tempDir();
    const tokenFile = join(home, "token");
    writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`);
    const signalFile = join(home, "task-signals.jsonl");
    const reporting = runRelaySession({
      session: SESSION,
      cwd: import.meta.dir,
      env: {
        PATH: process.env.PATH,
        TMPDIR: process.env.TMPDIR,
        HOME: home,
        ENVOY_CONFIG_FILE: join(home, "envoy.json"),
        ENVOY_URL: server.url,
        ENVOY_INBOUND: "listener",
        ENVOY_TOKEN: RELAY_BEARER,
        AGENT_SECRETS_URL: server.url,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      },
      taskSignals: { file: signalFile, count: 2 },
    });
    // The process's failure ends the wait below rather than leaving it to its deadline.
    let failed: unknown;
    reporting.catch((error: unknown) => {
      failed = error;
    });
    // The signals the session's taker has taken so far, read from the file the process appends
    // each to as it comes; a line still being written is not read yet (`completeLines`). The taker
    // runs in the session's own process, so the file is polled: no event of it reaches this one.
    const epoch: EnvoyTaskSignal = { kind: "epoch", session: SESSION };
    expect(
      await until("the first epoch to reach the taker", () => {
        if (failed !== undefined) throw failed;
        const signals: EnvoyTaskSignal[] = existsSync(signalFile)
          ? completeLines(readFileSync(signalFile, "utf8")).map((line) => JSON.parse(line))
          : [];
        return signals.length >= 1 ? signals : undefined;
      })
    ).toEqual([epoch]);

    // The listener is stopping: the socket opens again at once and takes the subject again. The
    // session sends that sub before its new epoch, which its registration's answer can tell before
    // the stand-in has read the sub, so the test waits for the stand-in to read it.
    server.close(1012, "listener_stopping");
    const report = await reporting;
    expect(report.signals).toEqual([epoch, epoch]);
    await until("the stand-in to read the reopened socket's sub", () => server.subs.length >= 2);
    expect(server.upgrades.filter((upgrade) => upgrade.status === 101)).toHaveLength(2);
    expect(server.subs).toEqual([
      { session: SESSION, subject: standInDeliverSubject(SESSION) },
      { session: SESSION, subject: standInDeliverSubject(SESSION) },
    ]);
    expect(server.refusedPublishes).toEqual([]);
  } finally {
    server.stop();
  }
});
