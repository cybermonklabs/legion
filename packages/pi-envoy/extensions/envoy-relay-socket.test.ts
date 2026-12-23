import { afterAll, afterEach, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  type RelaySocketStandIn,
  standInDeliverSubject,
  startRelaySocketStandIn,
} from "@legion/envoy-client/test/relay-socket-stand-in";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { runRelaySession } from "../test/relay-session-report";

const tempDir = temporaryDirectories("pi-envoy-relay-socket");
const SESSION = "ses_relay_socket";

let server: RelaySocketStandIn | undefined;
function relayServer(): RelaySocketStandIn {
  server ??= startRelaySocketStandIn();
  return server;
}

afterEach(async () => {
  const active = server;
  if (active === undefined) return;
  active.drop(SESSION);
  await until("the relay socket to close", () => active.sockets(SESSION) === 0);
  active.refuseOwnSubject = false;
  active.tradesAsked = 0;
  active.minted.length = 0;
  active.upgrades.length = 0;
  active.subs.length = 0;
  active.refusedSubs.length = 0;
  active.receipts.length = 0;
  active.refusedPublishes.length = 0;
  active.handled.length = 0;
  active.malformed.length = 0;
});
afterAll(() => server?.stop());

// If this test fails because it is brittle, delete it.
test("a relay socket session takes its relay subject on the socket and no agent stream", async () => {
  const server = relayServer();
  try {
    const home = tempDir();
    const tokenFile = join(home, "token");
    writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`);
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
    expect(server.minted.map((token) => token.session)).toEqual([SESSION]);
    if (server.refusedSubs.length > 0) {
      throw new Error(
        `the stand-in refused these subscribes: ${server.refusedSubs.map((sub) => sub.subject).join(", ")}`
      );
    }
    expect(server.subs).toEqual([{ session: SESSION, subject: standInDeliverSubject(SESSION) }]);
    expect(report.notices.join("\n")).toContain(
      "Envoy's inbound messages come through the listener's relay socket (ENVOY_INBOUND is listener), which carries no live view: the Agents page shows nothing of this session's turns"
    );
    const left = readdirSync(home, { recursive: true });
    expect(left.length).toBeLessThan(20);
  } finally {
    server.drop(SESSION);
  }
});

test("a relay subject the listener refuses is told naming why", async () => {
  const server = relayServer();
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
    server.drop(SESSION);
  }
});

// If this test fails because it is brittle, delete it.
test("a reopen of the relay socket takes the relay subject again and registers a new epoch", async () => {
  const server = relayServer();
  try {
    const home = tempDir();
    const tokenFile = join(home, "token");
    writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`);
    const epochFile = join(home, "epochs.jsonl");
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
        AGENT_SECRETS_URL: server.url,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      },
      epochs: { file: epochFile, count: 2 },
    });
    let failed: unknown;
    reporting.catch((error: unknown) => {
      failed = error;
    });
    const first = await until("the session's first registration", () => {
      if (failed !== undefined) throw failed;
      const epochs: string[] = existsSync(epochFile)
        ? completeLines(readFileSync(epochFile, "utf8")).map((line) => JSON.parse(line))
        : [];
      return epochs.length >= 1 ? epochs : undefined;
    });
    expect(first).toHaveLength(1);

    server.close(1012, "listener_stopping");
    const report = await reporting;
    expect(report.epochs).toHaveLength(2);
    expect(report.epochs[0]).toBe(first[0]);
    await until("the stand-in to read the reopened socket's sub", () => server.subs.length >= 2);
    expect(server.upgrades.filter((upgrade) => upgrade.status === 101)).toHaveLength(2);
    expect(server.subs).toEqual([
      { session: SESSION, subject: standInDeliverSubject(SESSION) },
      { session: SESSION, subject: standInDeliverSubject(SESSION) },
    ]);
    expect(server.refusedPublishes).toEqual([]);
  } finally {
    server.drop(SESSION);
  }
});
