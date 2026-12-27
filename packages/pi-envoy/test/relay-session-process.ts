#!/usr/bin/env bun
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
process.exit(0);
