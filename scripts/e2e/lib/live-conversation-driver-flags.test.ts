import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  OLD_CLIENTS_CONTROLS,
  OLD_CLIENTS_STEP2_CONTROLS,
  readControl,
  readStepTwoControl,
} from "./live-conversation-verdict";

const temporary = temporaryDirectories("live-conversation-driver-flags");

test("live-conversation.ts takes --web-revision, the revision the web --web-dist names was built from, on an --older-dispatch run, and refuses it missing there or given on any other run, before its stack starts", () => {
  const directory = temporary();
  // A TMPDIR that does not exist stops a run that passes every refusal at its first use of it,
  // before anything is built or started.
  const missing = join(directory, "missing");
  const run = (flags: string[]) =>
    Bun.spawnSync(
      [process.execPath, join(import.meta.dir, "..", "live-conversation.ts"), ...flags],
      {
        env: { PATH: process.env.PATH ?? "", HOME: process.env.HOME ?? "", TMPDIR: missing },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
  const web = ["--web-dist", join(directory, "web-main")];
  const revision = ["--web-revision", "main"];
  const missingRevision =
    "--older-dispatch with --web-dist names a web older than the head: give the revision it was built from with --web-revision";
  const strayRevision =
    "--web-revision names the revision of the web --web-dist names on an --older-dispatch run, outside --codex-old-plugin, whose web is the merge base's";
  const accepted = `realpath '${missing}'`;
  for (const [flags, reason] of [
    [["--older-dispatch", ...web], missingRevision],
    [["--copied-rows", "--baseline", "--older-dispatch", ...web], missingRevision],
    [[...revision], strayRevision],
    [["--older-dispatch", ...revision], strayRevision],
    [[...web, ...revision], strayRevision],
    [["--codex-old-plugin", "--older-dispatch", ...web, ...revision], strayRevision],
    [["--older-dispatch", ...web, ...revision], accepted],
    [["--codex-old-plugin", "--older-dispatch", ...web], accepted],
    [["--baseline", "--older-dispatch"], accepted],
  ] as const) {
    const ended = run([...flags]);
    expect(ended.exitCode).toBe(2);
    expect(ended.stderr.toString()).toContain(reason);
    expect(ended.stdout.toString()).not.toContain("Conversation proof:");
  }
  expect(readdirSync(directory)).toEqual([]);
});

test("live-conversation.ts refuses --pi-ask without --main-web, or without SESSION_DELIVERY_OMP's absolute path, before its stack starts", () => {
  const directory = temporary();
  const run = (flags: string[], env: Record<string, string> = {}) =>
    Bun.spawnSync(
      [process.execPath, join(import.meta.dir, "..", "live-conversation.ts"), ...flags],
      {
        env: {
          PATH: process.env.PATH ?? "",
          HOME: process.env.HOME ?? "",
          TMPDIR: directory,
          SESSION_DELIVERY_MAIN_DISPATCH_BIN: join(directory, "envoy-dispatch-main"),
          ...env,
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
  const head = ["--baseline", "--plugins-from", "main", "--web-dist", join(directory, "web-head")];
  const step1 = [...head, "--main-web", join(directory, "web-main")];
  const refusal = "--pi-ask runs c-old-clients step 1's Oh My Pi ask with --main-web";
  const noOmp = "Set SESSION_DELIVERY_OMP to the absolute path of the Oh My Pi in .omp-pin";
  for (const [flags, env, reason] of [
    [[...head, "--pi-ask"], {}, refusal],
    [[...step1, "--pi-ask"], {}, noOmp],
    [[...step1, "--pi-ask"], { SESSION_DELIVERY_OMP: "bin/omp" }, noOmp],
  ] as const) {
    const refused = run([...flags], env);
    expect(refused.exitCode).toBe(2);
    expect(refused.stderr.toString()).toContain(reason);
    expect(refused.stdout.toString()).not.toContain("Conversation proof:");
  }
  expect(readdirSync(directory)).toEqual([]);
});

test("A step-1 control of the Oh My Pi ask names piAsk in its row, and live-conversation.ts runs it only with --pi-ask, and every other control only without it, before its stack starts", async () => {
  const ask = [
    "old-clients-step1-ask-drops-question-notice",
    "old-clients-step1-ask-failed-call-completed",
  ];
  const other = ["old-clients-step1-drops-envoy-notice", "old-clients-step1-goal-mode-twice"];
  for (const name of [...ask, ...other]) {
    const control = await readControl(OLD_CLIENTS_CONTROLS, name);
    expect(control.piAsk).toBe(ask.includes(name));
    expect(existsSync(join(import.meta.dir, "..", "testdata", control.patch))).toBe(true);
  }
  const directory = temporary();
  const headWeb = join(directory, "web-head");
  const mainWeb = join(directory, "web-main");
  mkdirSync(headWeb);
  mkdirSync(mainWeb);
  // A revision git cannot place stops a run that passes the refusal where it asks git whether
  // main's web draws event rows, before anything is built or started.
  const step1 = [
    "--baseline",
    "--plugins-from",
    "no-such-revision",
    "--web-dist",
    headWeb,
    "--main-web",
    mainWeb,
  ];
  const run = (flags: string[]) =>
    Bun.spawnSync(
      [process.execPath, join(import.meta.dir, "..", "live-conversation.ts"), ...flags],
      {
        env: {
          PATH: process.env.PATH ?? "",
          HOME: process.env.HOME ?? "",
          TMPDIR: directory,
          SESSION_DELIVERY_MAIN_DISPATCH_BIN: join(directory, "envoy-dispatch-main"),
          SESSION_DELIVERY_OMP: join(directory, "omp"),
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
  const accepted = "Cannot tell whether the web built from no-such-revision draws event rows";
  for (const [flags, reason] of [
    [
      [...step1, "--control", "old-clients-step1-ask-drops-question-notice"],
      "--control old-clients-step1-ask-drops-question-notice is a control of the Oh My Pi ask: run it with --pi-ask",
    ],
    [
      [...step1, "--pi-ask", "--control", "old-clients-step1-drops-envoy-notice"],
      "--control old-clients-step1-drops-envoy-notice is no control of the Oh My Pi ask: run it without --pi-ask",
    ],
    [[...step1, "--pi-ask", "--control", "old-clients-step1-ask-failed-call-completed"], accepted],
    [[...step1, "--control", "old-clients-step1-goal-mode-twice"], accepted],
  ] as const) {
    const ended = run([...flags]);
    expect(ended.exitCode).toBe(2);
    expect(ended.stderr.toString()).toContain(reason);
    expect(ended.stdout.toString()).not.toContain("Conversation proof:");
  }
  expect(readdirSync(directory).sort()).toEqual(["web-head", "web-main"]);
});

test("A step-2 control runs with --older-dispatch --web-dist and no --baseline, from the step-2 table, and live-conversation.ts refuses a name that table does not hold, a step-1 control there, a step-2 control beside --main-web, and a control of a run of neither step, before its stack starts", async () => {
  const control = await readStepTwoControl(
    OLD_CLIENTS_STEP2_CONTROLS,
    "old-clients-step2-no-failed-reply-notice"
  );
  expect(existsSync(join(import.meta.dir, "..", "testdata", control.patch))).toBe(true);
  const directory = temporary();
  const headWeb = join(directory, "web-head");
  const mainWeb = join(directory, "web-main");
  mkdirSync(headWeb);
  mkdirSync(mainWeb);
  // A revision git cannot place stops a run that passes the refusals where it asks git whether
  // the web draws event rows, before anything is built or started.
  const step2 = ["--older-dispatch", "--web-dist", mainWeb, "--web-revision", "no-such-revision"];
  const step1 = [
    "--baseline",
    "--plugins-from",
    "no-such-revision",
    "--web-dist",
    headWeb,
    "--main-web",
    mainWeb,
  ];
  const run = (flags: string[]) =>
    Bun.spawnSync(
      [process.execPath, join(import.meta.dir, "..", "live-conversation.ts"), ...flags],
      {
        env: {
          PATH: process.env.PATH ?? "",
          HOME: process.env.HOME ?? "",
          TMPDIR: directory,
          SESSION_DELIVERY_MAIN_DISPATCH_BIN: join(directory, "envoy-dispatch-main"),
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
  const accepted = "Cannot tell whether the web built from no-such-revision draws event rows";
  const stepTwoTable = `--control names one of ${control.name}, the controls ${OLD_CLIENTS_STEP2_CONTROLS} holds`;
  const stepOneTable = `the controls ${OLD_CLIENTS_CONTROLS} holds`;
  const neither =
    "--control names a control of c-old-clients step 1, which runs with --main-web, or of step 2, which runs with --older-dispatch --web-dist and no --baseline, Codex step, focused step or native profile";
  for (const [flags, reason] of [
    [[...step2, "--control", control.name], accepted],
    [[...step2, "--control", "no-such-control"], stepTwoTable],
    [[...step2, "--control", "old-clients-step1-drops-envoy-notice"], stepTwoTable],
    [[...step1, "--control", control.name], stepOneTable],
    [[...step2, "--baseline", "--control", control.name], neither],
    [[...step2, "--copied-rows", "--control", control.name], neither],
    [["--older-dispatch", "--control", control.name], neither],
  ] as const) {
    const ended = run([...flags]);
    expect(ended.exitCode).toBe(2);
    expect(ended.stderr.toString()).toContain(reason);
    expect(ended.stdout.toString()).not.toContain("Conversation proof:");
  }
  expect(readdirSync(directory).sort()).toEqual(["web-head", "web-main"]);
});

test("The step-1 controls table refuses a row whose piAsk is neither true nor false, naming the row", async () => {
  const table = join(temporary(), "controls.json");
  const row = {
    patch: "old-clients-step1-ask-drops-question-notice.patch",
    verdict: "drawn otherwise than main",
    case: "Oh My Pi terminal ask, main's plugin / page reading, form open, as checked",
    failure: "no question notice on the head's page holds the open ask's questions and choices",
  };
  writeFileSync(
    table,
    JSON.stringify({ left: row, yes: { ...row, piAsk: true }, word: { ...row, piAsk: "true" } })
  );
  expect((await readControl(table, "left")).piAsk).toBe(false);
  expect((await readControl(table, "yes")).piAsk).toBe(true);
  await expect(readControl(table, "word")).rejects.toThrow(
    `${table} gives word the piAsk "true", where a control's is true, false or left out`
  );
});
