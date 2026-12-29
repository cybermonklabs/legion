import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { HANDLED_ATTEMPT_ENTRY, HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { CARD_DELIVERED_ENTRY } from "../src/card-age";
import { COMMAND_RECEIPT_ENTRY } from "../src/dispatch-command-receipts";
import { ENDED_SUBAGENT_MAIL_ENTRY } from "../src/ended-subagent-mail";
import {
  CONSUMER_STATE_ENTRY,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_ENTRY,
} from "../src/missed-messages";
import { STALE_ASKS_PROMPTED_ENTRY } from "../src/stale-ask-ledgers";
import { STOP_WITHDRAWN_ENTRY } from "../src/stop-withdrawn";
import { AGENT_STREAM_BRANCH_ENTRY } from "../src/transcript-branch";
import {
  DISPATCH_FIRST_ENTRY,
  RUNTIME_CONTEXT_ENTRY,
  USER_TURN_ORIGIN_ENTRY,
} from "../src/transcript-messages";
import { MESSAGE_TAKEN_ENTRY } from "../src/untaken-messages";
import type { EnvoyModule } from "../test/envoy-module";
import { createPi, rowLogSink, useExtensionHarness } from "../test/extension-harness";
import { writeLongSession } from "../test/long-session";

useExtensionHarness();

const temporaryDirectory = temporaryDirectories("pi-envoy-carry-rules");

const ENVOY_MESSAGE = "envoy-message";

const ENVOY_KINDS = [
  ENVOY_MESSAGE,
  "advisor-gate",
  "advisor-gate-record",
  "dispatch-ask-reminder",
  "envoy-answers-sent",
  "envoy-role-claim",
  "legion-managed-session",
  AGENT_STREAM_BRANCH_ENTRY,
  CARD_DELIVERED_ENTRY,
  COMMAND_RECEIPT_ENTRY,
  CONSUMER_STATE_ENTRY,
  DISPATCH_FIRST_ENTRY,
  ENDED_SUBAGENT_MAIL_ENTRY,
  HANDLED_ATTEMPT_ENTRY,
  HOST_RECORD_ENTRY,
  MESSAGE_TAKEN_ENTRY,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_ENTRY,
  RUNTIME_CONTEXT_ENTRY,
  STALE_ASKS_PROMPTED_ENTRY,
  STOP_WITHDRAWN_ENTRY,
  USER_TURN_ORIGIN_ENTRY,
];

/** Kinds that `pi-shared` names, and `pi-legion` writes and declares. */
const LEGION_KINDS = ["legion-phase-reminder", "legion-phase-stall"];

type Register = (name: string, rule: unknown) => void;

async function bootEnvoy(label: string, registerCarryRule?: Register) {
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?carry-rules-${label}`);
  const fixture = createPi();
  const reducers: string[] = [];
  const registerSessionReducer = ({ id }: { readonly id: string }) => {
    reducers.push(id);
  };
  const host =
    registerCarryRule === undefined
      ? fixture.pi
      : Object.assign(fixture.pi, { registerCarryRule, registerSessionReducer });
  await envoyExtension(host as unknown as Parameters<EnvoyModule["default"]>[0]);
  return { ...fixture, reducers };
}

async function declaredRules(label: string): Promise<Map<string, unknown>> {
  const rules = new Map<string, unknown>();
  await bootEnvoy(label, (name, rule) => {
    rules.set(name, rule);
  });
  return rules;
}

interface StoredEntry {
  readonly type: string;
  readonly id: string;
  readonly customType?: string;
  readonly firstKeptEntryId?: string;
}

function copiedEnvoyEntries(
  beforeCut: readonly StoredEntry[],
  rules: ReadonlyMap<string, unknown>
): StoredEntry[] {
  return beforeCut.filter(
    (entry) =>
      (entry.type === "custom" || entry.type === "custom_message") &&
      entry.customType !== undefined &&
      ENVOY_KINDS.includes(entry.customType) &&
      rules.get(entry.customType) !== "none"
  );
}

function kindsNamedInSource(): string[] {
  const kinds = new Set<string>();
  for (const directory of [".", "../src", "../../pi-shared/src"]) {
    const root = join(import.meta.dir, directory);
    for (const file of readdirSync(root)) {
      if (!file.endsWith(".ts") || file.endsWith(".test.ts")) continue;
      const source = readFileSync(join(root, file), "utf8");
      for (const [, constant, literal] of source.matchAll(
        /\bconst \w+_(?:ENTRY|MESSAGE) = "([^"]+)"|(?:\bappendEntry\(|\bcustomType: )"([^"]+)"/g
      )) {
        kinds.add(String(constant ?? literal));
      }
    }
  }
  return [...kinds];
}

describe("Envoy carry rules on a host that does not read through session reducers", () => {
  test("the extension declares that a resume record carries none of each kind it writes or once wrote", async () => {
    const rules = await declaredRules("declared");
    expect(Object.fromEntries(rules)).toEqual(
      Object.fromEntries(ENVOY_KINDS.map((kind) => [kind, "none"]))
    );
  });

  test("each entry kind the source names is declared, or is one that pi-legion declares", async () => {
    const rules = await declaredRules("named");
    const named = kindsNamedInSource();
    expect(named).toContain(ENDED_SUBAGENT_MAIL_ENTRY);
    expect(named.filter((kind) => !rules.has(kind)).sort()).toEqual(LEGION_KINDS);
  });

  test("a host that offers session reducers and no more is given none", async () => {
    const { reducers } = await bootEnvoy("reducers", () => undefined);
    expect(reducers).toEqual([]);
  });

  test("a host without registerCarryRule loads the extension with the same registrations and no warning", async () => {
    const warnings: string[] = [];
    rowLogSink((entry) => {
      if (entry.level === "warn") warnings.push(entry.message);
    });
    const without = await bootEnvoy("without");
    const declared: string[] = [];
    const withRules = await bootEnvoy("with", (name) => {
      declared.push(name);
    });
    const registrations = (fixture: typeof without) => ({
      tools: fixture.tools.map((tool) => tool.name),
      commands: fixture.commands.map((command) => command.name),
      handlers: [...fixture.handlers.keys()],
      renderers: [...fixture.renderers.keys()],
      entries: fixture.entries,
      deliveries: fixture.deliveries,
    });
    expect(declared.length).toBeGreaterThan(0);
    expect(registrations(without)).toEqual(registrations(withRules));
    expect(warnings.filter((message) => message.includes("carry rule"))).toEqual([]);
  });

  test("a rule the host refuses is warned about and leaves the other rules declared", async () => {
    const warnings: { readonly message: string; readonly context?: unknown }[] = [];
    rowLogSink((entry) => {
      if (entry.level === "warn") warnings.push(entry);
    });
    const declared: string[] = [];
    await bootEnvoy("refused", (name) => {
      if (name === ENVOY_MESSAGE) throw new TypeError("registerCarryRule: unknown option");
      declared.push(name);
    });
    expect(declared.sort()).toEqual(ENVOY_KINDS.filter((kind) => kind !== ENVOY_MESSAGE).sort());
    expect(
      warnings
        .filter((entry) => entry.message.includes("carry rule"))
        .map(({ message, context }) => ({ message, context }))
    ).toEqual([
      {
        message: "the host refused a carry rule; its resume records copy that kind whole",
        context: { name: ENVOY_MESSAGE, error: "registerCarryRule: unknown option" },
      },
    ]);
  });

  test("a long session's resume record carries none of Envoy's entries", async () => {
    const rules = await declaredRules("long-session");
    const directory = temporaryDirectory();
    const id = writeLongSession(directory, directory, 2_400);
    const name = readdirSync(directory).find((file) => file.endsWith(`_${id}.jsonl`));
    if (name === undefined) throw new Error("the long session was not written");
    const entries = readFileSync(join(directory, name), "utf8")
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as StoredEntry)
      .filter((entry) => entry.type !== "session");
    const compaction = entries.at(-1);
    const cut = entries.findIndex((entry) => entry.id === compaction?.firstKeptEntryId);
    if (compaction?.type !== "compaction" || cut === -1)
      throw new Error("the long session has no cut");
    const beforeCut = entries.slice(0, cut);
    const bytes = (copied: readonly StoredEntry[]) =>
      copied.reduce((sum, entry) => sum + Buffer.byteLength(JSON.stringify(entry), "utf8"), 0);

    expect(bytes(copiedEnvoyEntries(beforeCut, new Map()))).toBeGreaterThan(1_000_000);
    expect(copiedEnvoyEntries(beforeCut, rules)).toEqual([]);
  });
});
