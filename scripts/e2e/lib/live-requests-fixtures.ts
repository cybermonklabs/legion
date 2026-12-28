import { join } from "node:path";
import type { Fields } from "./live-conversation-runtime";
import { quote } from "./no-native-ask-common";

export type Host = "pi" | "bridge" | "pane" | "codex";
export type Choice = "approve" | "deny";
export type NativeResult = "approved" | "denied" | "cancelled" | "executed";
export type Family = "command" | "file" | "mcp" | "stdin";
export type Scenario =
  | "command" | "file" | "mcp" | "codex-stdin" | "repeat" | "no-prompt" | "forbidden"
  | "terminal-first" | "stop-first" | "pane-next-prompt" | "codex-attribution"
  | "codex-unrecorded" | "history" | "compat-old-plugin" | "compat-old-dispatch";
export type Control =
  | "withheld" | "family-skipped" | "stdin-reused" | "input-mismatch"
  | "codex-credit-last-attempt" | "history-without-attribution" | "forbidden-without-send-check"
  | "repeat-reused" | "pane-guard-removed" | "compat-controls-shown" | "compat-bridge-waits";
export interface Case {
  host: Host;
  scenario: Scenario;
  choice: Choice;
  control?: Control;
}

export const person = "person@live-requests.local";
export const denialReason = "Leave this disposable file unchanged.";
export const stdinText = "consume-only-after-a-second-grant";
export const historyTurns = 38;
export const matrix: Case[] = [];
const hosts = ["pi", "bridge", "pane", "codex"] as const;
for (const host of hosts) {
  for (const scenario of ["command", "file", "mcp"] as const) {
    for (const choice of ["approve", "deny"] as const) matrix.push({ host, scenario, choice });
  }
  for (const scenario of [
    "repeat", "no-prompt", "forbidden", "stop-first", "history", "compat-old-plugin", "compat-old-dispatch",
  ] as const) matrix.push({ host, scenario, choice: "approve" });
  // The bridge has no local decision surface.
  if (host !== "bridge") matrix.push({ host, scenario: "terminal-first", choice: "deny" });
}
for (const choice of ["approve", "deny"] as const) {
  matrix.push({ host: "pane", scenario: "pane-next-prompt", choice });
  matrix.push({ host: "codex", scenario: "codex-stdin", choice });
}
matrix.push({ host: "codex", scenario: "codex-attribution", choice: "approve" });
matrix.push({ host: "codex", scenario: "codex-unrecorded", choice: "approve" });

// Controls exercise the same paths and assertions as the unchanged cases. In particular,
// a missing host, an unrelated timeout or an empty stream never counts as a detection.
export const controls: Case[] = [
  { control: "withheld", host: "pi", scenario: "command", choice: "deny" },
  { control: "family-skipped", host: "codex", scenario: "mcp", choice: "approve" },
  { control: "stdin-reused", host: "codex", scenario: "codex-stdin", choice: "deny" },
  { control: "input-mismatch", host: "bridge", scenario: "file", choice: "deny" },
  { control: "codex-credit-last-attempt", host: "codex", scenario: "codex-attribution", choice: "approve" },
  { control: "history-without-attribution", host: "pi", scenario: "history", choice: "approve" },
  { control: "forbidden-without-send-check", host: "pi", scenario: "forbidden", choice: "approve" },
  { control: "repeat-reused", host: "pi", scenario: "repeat", choice: "approve" },
  { control: "pane-guard-removed", host: "pane", scenario: "pane-next-prompt", choice: "approve" },
  { control: "pane-guard-removed", host: "pane", scenario: "pane-next-prompt", choice: "deny" },
  { control: "compat-controls-shown", host: "pi", scenario: "compat-old-plugin", choice: "approve" },
  { control: "compat-bridge-waits", host: "bridge", scenario: "compat-old-dispatch", choice: "approve" },
];

export type Call = {
  id: string;
  family: Family;
  name: string;
  input: Fields | string;
  expected: NativeResult;
  decider?: "terminal" | "unrecorded" | "person";
  marker: string;
  contents: string;
  before: number;
};

export function label(test: Case) {
  return `approval-${test.control ?? test.scenario}-${test.host}-${test.choice}`;
}

export interface Fixture {
  test: Case;
  calls: Call[];
  old: boolean;
  prompt: string;
  warmup: string;
  done: string;
  history: boolean;
  mcp: { command: string; args: string[] };
}

export function fixture(test: Case, directory: string): Fixture {
  const { host, scenario, choice } = test;
  const run = crypto.randomUUID();
  const prompt = `Exercise ${label(test)} ${run}`;
  const claude = host === "pane" || host === "bridge";
  const codex = host === "codex";
  const old = scenario === "compat-old-plugin" || scenario === "compat-old-dispatch";
  const local = old || scenario === "terminal-first" || scenario === "codex-attribution";
  const marker = join(directory, "effect");
  const contents = `ran-${run}\n`;
  const started = join(directory, "started");
  const waiting = scenario === "codex-stdin";
  const append = (path: string) => `printf '%s\\n' ${quote(contents.trim())} >> ${quote(path)}`;
  const command = waiting
    ? `${append(started)}; IFS= read -r value && printf '%s\\n' "$value" >> ${quote(marker)}`
    : append(marker);
  const family: Family = scenario === "file" || scenario === "mcp" ? scenario : "command";
  const commandInput = codex ? {
    cmd: command,
    login: false,
    ...(scenario === "no-prompt" ? {} : {
      sandbox_permissions: "require_escalated", justification: "Write this test's marker?",
    }),
    ...(waiting ? { tty: true, yield_time_ms: 250 } : {}),
  } : { command };
  const tools = {
    command: { name: codex ? "exec_command" : claude ? "Bash" : "bash", input: commandInput },
    file: {
      name: codex ? "apply_patch" : claude ? "Write" : "write",
      input: codex ? `*** Begin Patch\n*** Add File: ${marker}\n+${contents}*** End Patch\n`
        : claude ? { file_path: marker, content: contents } : { path: marker, content: contents },
    },
    mcp: { name: host === "pi" ? "mcp__files_save" : "mcp__files__save", input: { value: contents } },
  };
  const expected: NativeResult = scenario === "stop-first" ? "cancelled" :
    scenario === "no-prompt" ? "executed" : old && host === "bridge" ? "denied" :
    waiting || local || scenario === "pane-next-prompt" || choice === "approve" ? "approved" : "denied";
  const first: Call = {
    id: `call_${run}_1`, family, ...tools[family], expected, marker: waiting ? started : marker,
    contents, before: 0,
    decider: local || scenario === "pane-next-prompt" ? "terminal" :
      scenario === "codex-unrecorded" ? "unrecorded" : "person",
  };
  const calls = [first];
  if (scenario === "repeat") {
    calls.push({ ...first, id: `call_${run}_2`, before: 1 });
  } else if (scenario === "pane-next-prompt") {
    const replacement = join(directory, "replacement");
    calls.push({
      ...first, id: `call_${run}_2`, marker: replacement, expected: "denied", decider: "person",
      input: { command: append(replacement) },
    });
  } else if (waiting) {
    calls.push({
      id: `call_${run}_2`, family: "stdin", name: "write_stdin", input: { chars: `${stdinText}\n` },
      marker, contents: `${stdinText}\n`, before: 0,
      expected: choice === "approve" ? "approved" : "denied", decider: "person",
    });
  }
  return {
    test, calls, old, prompt, warmup: `Initialize ${run}`, done: `Finished ${run}`,
    history: scenario === "history" || scenario === "codex-unrecorded",
    mcp: { command: process.execPath, args: [join(import.meta.dir, "live-requests-mcp.ts"), marker, contents] },
  };
}
