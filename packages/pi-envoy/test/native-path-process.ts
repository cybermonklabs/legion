#!/usr/bin/env bun
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { exitProcess } from "@legion/envoy-client/process-exit";
import {
  dialledServers,
  pathGrant,
  watchNativeModules,
} from "@legion/envoy-client/test/native-modules";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import * as hostUtils from "@oh-my-pi/pi-utils";
import { plugin } from "bun";
import type { EnvoyModule } from "./envoy-module";
import { NATIVE_PATH_MARKER, type NativePathReport } from "./native-path-report";
import {
  createStandInHost,
  type EventHandler,
  processSessionContext,
  standInListenerFetch,
} from "./stand-in-host";

const SESSION = "ses_native_path";
const [entry = "", path = "", directory = ""] = process.argv.slice(2);
if (directory === "")
  throw new Error("native-path-process.ts needs an entry, a path and a directory");

const modules = watchNativeModules();
plugin({
  name: "oh-my-pi-utils",
  setup(build) {
    build.module("@oh-my-pi/pi-utils", () => ({ exports: { ...hostUtils }, loader: "object" }));
  },
});

const servers = dialledServers(loopbackHost());
const tokenFile = join(directory, "projected-token");
const configFile = join(directory, "envoy.json");
writeFileSync(tokenFile, `${fixtureSecret("machine")}\n`);
writeFileSync(configFile, "{}\n");
Object.assign(process.env, {
  AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
  AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
  AGENT_SECRETS_URL: "http://broker.test",
  ENVOY_CONFIG_FILE: configFile,
  ENVOY_NATIVE_NATS_URL: servers.native,
  ENVOY_NATS_URL: servers.relay,
  ENVOY_TOKEN: fixtureSecret("envoy"),
  ENVOY_URL: "http://envoy.test",
  NATS_AUTH: "broker",
});

const listener = standInListenerFetch();
globalThis.fetch = (async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
  const { host } = new URL(input instanceof Request ? input.url : input.toString());
  return host === "broker.test"
    ? Response.json(pathGrant(fixtureSecret("nats"), { envoy_path: path }))
    : await listener(input, init);
}) as typeof fetch;

const rows: { readonly id: string }[] = [];
const { handlers, pi } = createStandInHost();
const base = processSessionContext({ sessionID: SESSION, cwd: directory, entries: rows });
const context = {
  ...base,
  withdrawsQueuedCards: true as const,
  withdrawQueued: () => ({ withdrawn: [], taken: [] }),
  sessionManager: {
    ...base.sessionManager,
    getSessionFile: () => join(directory, `${SESSION}.jsonl`),
    getEntry: (id: string) => rows.find((row) => row.id === id),
    getLeafId: () => rows.at(-1)?.id ?? null,
    flushSyncThenConfirm: async (): Promise<void> => undefined,
  },
};
const host = {
  ...pi,
  sendUserInput: async () => ({ handled: "prompt" as const }),
  appendEntry: (customType: string, data: unknown) => {
    const row = {
      type: "custom",
      id: crypto.randomUUID(),
      parentId: rows.at(-1)?.id ?? null,
      timestamp: new Date().toISOString(),
      customType,
      data,
    };
    rows.push(row);
  },
};

const { default: envoyExtension }: EnvoyModule = await import(entry);
await envoyExtension(host as unknown as PiApi);
const start: EventHandler | undefined = handlers.get("session_start");
if (start === undefined) throw new Error("the extension registered no session_start handler");
void start({}, context as unknown as Parameters<EventHandler>[1]);
const report: NativePathReport = { dialled: await servers.first, modules: [...modules] };
console.log(`${NATIVE_PATH_MARKER}${JSON.stringify(report)}`);
await exitProcess(0);
