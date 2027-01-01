import { beforeEach } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  personMail,
  RECORDED_MESSAGE,
  type RecordedHostOptions,
} from "./confirmed-host";
import { configDirectory, rowProbe, settle } from "./extension-harness";
import { type RecordedTestHost, useRecordedRows } from "./recorded-rows";
import { StandInEnvoy } from "./stand-in-envoy";

export const NEXT_SESSION = "ses_next";

export function useNativeRows(): void {
  useRecordedRows();
  useNativePath();
}

export function useNativePath(): void {
  beforeEach(() => {
    const tokenFile = join(configDirectory, "projected-token");
    writeFileSync(tokenFile, `${fixtureSecret("machine")}\n`);
    process.env.ENVOY_NATIVE_NATS_URL = "nats://native-under-test:4222";
    process.env.NATS_AUTH = "broker";
    process.env.AGENT_SECRETS_URL = "http://broker.test";
    process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
    process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = tokenFile;
    process.env.ENVOY_TOKEN = fixtureSecret("envoy");
  });
}

export async function start(
  label: string,
  envoy = new StandInEnvoy(),
  options: RecordedHostOptions = {},
  journal = new ConfirmedJournal()
) {
  const host = await bootRecordedHost(`native-${label}`, journal, { ...options, native: envoy });
  await until(
    "the session to ask for a path",
    rowProbe(() => envoy.requests.length > 0)
  );
  await settle();
  return { host, envoy };
}

export async function startAgain(
  label: string,
  host: RecordedTestHost,
  envoy = new StandInEnvoy(),
  rows?: "all",
  options: RecordedHostOptions = {}
) {
  const journal = host.journal().reopened(rows);
  const dispatch = new RecordedDispatch(host.dispatch);
  await host.kill();
  return await start(label, envoy, { ...options, dispatch }, journal);
}

export async function queuedInATurn(
  label: string,
  options: RecordedHostOptions = {},
  envoy = new StandInEnvoy()
) {
  const raw = personMail();
  const { host } = await start(label, envoy, options);
  await host.startTurn();
  host.dispatch.stores(raw);
  void envoy.library.give("m-1", raw);
  await until(
    "Oh My Pi to queue the message",
    rowProbe(() => host.queued(RECORDED_MESSAGE))
  );
  return { host, envoy, raw };
}

export const told = (host: RecordedTestHost) =>
  host.dispatch.replies.map(({ body: { attempt, error } }) => [attempt, error]);
