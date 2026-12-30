import assert from "node:assert/strict";
import { type Json, until } from "./host-records-runtime";

const BEGAN = "notice: Envoy inbound unavailable";
const ENDED = "notice: Envoy inbound restored";

export interface OutageLineOptions {
  readonly stack: (operation: string) => Promise<void>;
  readonly handle: (label: string) => Promise<string>;
  readonly restart: () => Promise<void>;
  readonly lines: () => Promise<string>;
  readonly shown: (words: string) => Promise<unknown>;
  readonly records: () => Promise<readonly Json[]>;
  readonly requests: () => readonly unknown[];
}

export async function outageLine(options: OutageLineOptions): Promise<void> {
  const { stack, handle, restart, lines, shown, records, requests } = options;
  const told = (line: string): Promise<true> =>
    until<true>(
      `the session's line "${line}"`,
      async () => ((await lines()).includes(line) ? true : undefined),
      120_000
    );

  const completions = async (): Promise<number> =>
    (await records()).filter(({ kind }) => kind === "completion").length;

  const before = await handle("before-the-outage");
  const handled = await completions();
  await stack("listener-stop");
  await told(BEGAN);
  await stack("listener-start");
  await told(ENDED);
  const after = await handle("after-the-outage");
  await restart();
  await handle("after-the-restart");
  await shown(after);

  assert.equal(await completions(), handled + 2, "A line of the outage has a handled record");
  assert.equal(
    requests()
      .map((request) => JSON.stringify(request))
      .filter((seen) => seen.includes(before) && seen.includes(BEGAN) && !seen.includes(after))
      .length,
    0,
    "A line of the outage started a model request"
  );
}
