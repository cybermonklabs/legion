#!/usr/bin/env bun
/**
 * relay-session-process.ts — one Oh My Pi session whose inbound is the listener's relay socket
 * (`ENVOY_INBOUND=listener`), in an OS process of its own, for the rows of
 * `extensions/envoy-relay-socket.test.ts` (`runRelaySession`, `test/relay-session-report.ts`).
 *
 * Run it as `bun --preload <dir>/host-stub.ts relay-session-process.ts <session id> <wait for>
 * <epoch file> <epochs>` (the preload is `@legion/pi-shared/test/host-stub`) with an environment
 * that names the relay socket's listener and the broker it trades at, both the row's stand-in
 * (`@legion/envoy-client/test/relay-socket-stand-in`).
 * It loads the real `extensions/envoy.ts`, hands it the suite's stand-in host
 * (`createStandInHost`), answers the listener's HTTP routes in `globalThis.fetch`
 * (`standInListenerFetch`: every registration accepted, no role held) and hands the broker's token
 * exchange to the real fetch; it records each delivery epoch the session's registrations carry,
 * appending each new one to `<epoch file>` as one JSON line the moment its first registration is
 * sent, so a row drives the stand-in in step with them; then it opens the session `<session id>`
 * and lets its first pass settle, and waits until a notice or a line holds `<wait for>` and its
 * registrations have carried `<epochs>` epochs (an empty `<wait for>`, an empty file and no epochs
 * wait for nothing), through the shared wait, whose one bound is the deadline its caller hands it
 * (`LEGION_PROOF_DEADLINE_MS`, `runRelaySession`): a text or an epoch that never comes ends the
 * process there with no report, naming the wait. The relay socket itself is Bun's own WebSocket,
 * to the stand-in. What it prints is its `RelaySessionReport`.
 */
import { appendFileSync } from "node:fs";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { until } from "@legion/test-fixtures/wait";
import { logger } from "@oh-my-pi/pi-utils";
import envoyExtension from "../extensions/envoy";
import { RELAY_SESSION_REPORT, type RelaySessionReport } from "./relay-session-report";
import {
  createStandInHost,
  type EventHandler,
  processSessionContext,
  standInListenerFetch,
} from "./stand-in-host";

const [sessionID = "", waitFor = "", epochFile = "", awaitedEpochs = "0"] = process.argv.slice(2);
if (sessionID === "")
  throw new Error("relay-session-process.ts needs the id of the session it opens");

const lines: string[] = [];
logger.registerLogSink((entry) => {
  if (entry.message.startsWith("envoy:")) lines.push(entry.message);
});

// Each delivery epoch the session's registrations carry (the `delivery` of each
// `/v1/interests/subscribe`), in the order the first registration of each was sent.
const epochs: string[] = [];
const noteEpoch = (delivery: unknown): void => {
  if (typeof delivery !== "object" || delivery === null || !("epoch" in delivery)) return;
  const { epoch } = delivery;
  if (typeof epoch !== "string" || epochs.includes(epoch)) return;
  epochs.push(epoch);
  if (epochFile !== "") appendFileSync(epochFile, `${JSON.stringify(epoch)}\n`);
};

const realFetch = globalThis.fetch;
globalThis.fetch = standInListenerFetch((pathname, body, input, init) => {
  if (pathname === "/v1/oauth/token") return realFetch(input, init);
  if (pathname === "/v1/interests/subscribe") noteEpoch(body.delivery);
  return undefined;
});

const notices: string[] = [];
const { entries, handlers, pi } = createStandInHost();
const context = processSessionContext({
  sessionID,
  cwd: process.cwd(),
  entries,
  notify: (message) => void notices.push(message),
});

// The stand-in host is a subset of the real `PiApi`: the extension reads only what the suite's
// host supplies, and the cast is that same narrowing.
await envoyExtension(pi as unknown as PiApi);
const start: EventHandler | undefined = handlers.get("session_start");
if (start === undefined) throw new Error("the extension registered no session_start handler");
await start({}, context);

if (waitFor !== "") {
  await until(`a notice or a line that holds ${JSON.stringify(waitFor)}`, () =>
    [...notices, ...lines].some((text) => text.includes(waitFor))
  );
}
const awaited = Number(awaitedEpochs);
if (awaited > 0) {
  await until(`${awaited} registration epochs`, () => epochs.length >= awaited);
}

const report: RelaySessionReport = { notices, lines, epochs };
console.log(`${RELAY_SESSION_REPORT}${JSON.stringify(report)}`);
// The extension's own timers and its relay socket would keep the process up.
process.exit(0);
