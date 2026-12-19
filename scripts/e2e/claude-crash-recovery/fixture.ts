/**
 * The rows of scripts/e2e/claude-crash-recovery.sh, the controls each starts, and the driver that
 * runs them under one native: `bun fixture.ts --list-rows`, `--controls-for <rows>`,
 * `--traced <rows>`, `--self-check`, `--gap-head-results <evidence> --head <head>`, or the rows
 * themselves. harness.ts holds the observer; scripts/e2e/docs/claude-crash-recovery.md says what
 * each row and control claims.
 */
import { AssertionError } from "node:assert";
import { randomUUID } from "node:crypto";
import {
  closeSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readSync,
  rmSync,
  unlinkSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { isDeepStrictEqual, parseArgs } from "node:util";
import {
  type Args,
  alarm,
  Case,
  dump,
  dumps,
  environ,
  get,
  getpgrp,
  identity,
  isFile,
  linesDropping,
  linesWithout,
  loads,
  manifest,
  modelAnswers,
  peekPipe,
  pins,
  pipe,
  prctl,
  type Rec,
  records,
  refuted,
  require,
  SEAM_ROWS,
  sha,
  splitlines,
  straceCalls,
  TAKE_UNRECORDED,
  taken,
  userTexts,
} from "./harness.ts";
import {
  foldIdentical,
  foldPluginPrompt,
  foldRefusedUndecided,
  foldRunningTool,
  foldTaskNotice,
  gapHeadResults,
  hooksDisabled,
  loaderLeaf,
  loaderWalk,
  OWNED_FIXTURES,
  owned,
  ownedGap,
  ownedUnrecorded,
  parentWalk,
  settleFinalNoResult,
  settleResultBeforeFinal,
  stalledTake,
  stopCheckSend,
  stopCheckWindow,
  takenIncomplete,
  takenUnsaved,
  takenUnsavedOwed,
  UNRECORDED_FIXTURES,
} from "./rows-owned.ts";
import {
  abandonedResponseFresh,
  abandonedResponseRelaunch,
  auxFirst,
  auxiliary,
  auxiliaryRewrite,
  backgroundResponse,
  captureOff,
  durableTakeLoss,
  durableTakeUnreadAgent,
  failedRead,
  failedReadPending,
  failedReadReplay,
  failedReadSubagent,
  failedReadTake,
  fold,
  foreignHook,
  healthy,
  instant,
  recordLines,
  refusedFold,
  refusedFoldIdentical,
  replayCrash,
  survivingDescendant,
  survivingSubagent,
  unread,
  unsynced,
} from "./rows-recovery.ts";
import {
  lostWriteProbe,
  ROW_SECONDS,
  reoffer,
  runningTurn,
  stopWindow,
  takenRows,
  traffic,
  undecidedPass,
} from "./rows-takes.ts";

type Row = (c: Case) => Promise<unknown>;

const ROWS = new Map<string, Row>([
  ["healthy-replay", healthy],
  ["unread-own", unread],
  ["unsynced-effect", unsynced],
  ["native-read-failure", failedRead],
  ["fold-attachment", fold],
  ["background-response", backgroundResponse],
  ["capture-off-managed", (c) => captureOff(c, "managed")],
  ["capture-off-provider", (c) => captureOff(c, "provider")],
  ["abandoned-response-relaunch", abandonedResponseRelaunch],
  ["abandoned-response-fresh", abandonedResponseFresh],
  ["foreign-hook", foreignHook],
  ["durable-take-loss", durableTakeLoss],
  ["durable-take-unread", (c) => durableTakeLoss(c, "unread")],
  ["durable-take-unread-agent", durableTakeUnreadAgent],
  ["durable-take-stalled", (c) => durableTakeLoss(c, "stalled")],
  ["failed-read-replay", failedReadReplay],
  ["failed-read-take", failedReadTake],
  ["failed-read-subagent", failedReadSubagent],
  ["failed-read-subagent-agent", (c) => failedReadSubagent(c, true)],
  ["replay-crash", replayCrash],
  ["surviving-descendant", survivingDescendant],
  ["surviving-subagent", survivingSubagent],
  ["failed-read-pending", failedReadPending],
  ["refused-fold", refusedFold],
  ["refused-fold-identical", refusedFoldIdentical],
  ["auxiliary-count-tokens", (c) => auxiliary(c, "count-tokens")],
  ["auxiliary-models", (c) => auxiliary(c, "models")],
  ["auxiliary-me", (c) => auxiliary(c, "me")],
  ["auxiliary-oauth", (c) => auxiliary(c, "oauth")],
  ["auxiliary-model-answer", (c) => auxiliary(c, "model-answer")],
  ["auxiliary-rewrite", auxiliaryRewrite],
  ["aux-first", auxFirst],
  ["taken-before-answer", (c) => takenRows(c, false)],
  ["taken-at-answer", (c) => takenRows(c, true)],
  ["reoffer-hook-block", (c) => reoffer(c, "hook-block")],
  ["reoffer-hook-drop", (c) => reoffer(c, "hook-drop")],
  ["reoffer-stop-cancel", (c) => reoffer(c, "stop-cancel")],
  ["reoffer-stop-prompt-check", (c) => reoffer(c, "stop-prompt-check")],
  ["stop-window", stopWindow],
  ["undecided-pass", undecidedPass],
  ["running-turn", runningTurn],
  ["steady-traffic", traffic],
  ["stop-check-window", stopCheckWindow],
  ["stop-check-send", stopCheckSend],
  ["hooks-disabled-input", hooksDisabled],
  ["fold-running-tool", foldRunningTool],
  ["fold-identical", foldIdentical],
  ["fold-plugin-prompt", foldPluginPrompt],
  ["fold-task-notice", foldTaskNotice],
  ["fold-refused-undecided", foldRefusedUndecided],
  ["settle-result-before-final", settleResultBeforeFinal],
  ["settle-final-no-result", settleFinalNoResult],
  ["lost-write-probe", lostWriteProbe],
  ["stalled-take-start", (c) => stalledTake(c, 1)],
  ["stalled-take-delta", (c) => stalledTake(c, 3)],
  ["taken-incomplete-failed", (c) => takenIncomplete(c, "failed")],
  ["taken-incomplete-held", (c) => takenIncomplete(c, "held")],
  ["taken-unsaved", takenUnsaved],
  ["taken-unsaved-owed", takenUnsavedOwed],
  ["owned-late30", ownedGap],
  ["owned-persistent", (c) => ownedGap(c, true)],
]);
for (const fixture of Object.keys(OWNED_FIXTURES)) {
  for (const variant of [null, "interrupted", "unanswered"]) {
    ROWS.set(`owned-${fixture}${variant ? `-${variant}` : ""}`, (c) => owned(c, fixture, variant));
  }
}
for (const fixture of Object.keys(UNRECORDED_FIXTURES)) {
  ROWS.set(`owned-${fixture}`, (c) => ownedUnrecorded(c, fixture));
}

// R's controls: (fixture, variant, control bridge, keeper act, the claims the control must each
// break, the rule it removes). A control's row passes once its control breaks every one of those
// claims.
const OWNED_CONTROLS: Record<
  string,
  readonly [string, string | null, string | null, string | null, readonly string[], string]
> = {
  "owned-turn-start-ctl-parents-from-order": [
    "turn-start",
    null,
    "parents-from-order",
    null,
    ["branch"],
    "a record that takes a lost row's parent from the row Claude Code showed before it",
  ],
  "owned-fold-ctl-parents-from-order": [
    "fold",
    null,
    "parents-from-order",
    null,
    ["branch"],
    "a record that takes a lost row's parent from the row Claude Code showed before it",
  ],
  "owned-folds-ctl-parents-from-order": [
    "folds",
    null,
    "parents-from-order",
    null,
    ["branch"],
    "a record that takes a lost row's parent from the row Claude Code showed before it",
  ],
  "owned-turn-start-ctl-new-active-leaf": [
    "turn-start",
    null,
    "repair-as-new-leaf",
    null,
    ["continuity", "resume"],
    "a repair appended as a new active leaf, after the transcript's last row",
  ],
  "owned-fold-ctl-new-active-leaf": [
    "fold",
    null,
    "repair-as-new-leaf",
    null,
    ["continuity", "resume"],
    "a repair appended as a new active leaf, after the transcript's last row",
  ],
  "owned-folds-ctl-new-active-leaf": [
    "folds",
    null,
    "repair-as-new-leaf",
    null,
    ["continuity", "resume"],
    "a repair appended as a new active leaf, after the transcript's last row",
  ],
  "owned-killed-turn-ctl-new-active-leaf": [
    "killed-turn",
    null,
    "repair-as-new-leaf",
    null,
    ["continuity", "resume"],
    "a repair appended as a new active leaf, after the transcript's last row",
  ],
  "owned-unnamed-answer-ctl-false-native-id": [
    "unnamed-answer",
    null,
    "false-native-id",
    null,
    ["repair"],
    "a repair that gives an answer with no message id a made-up one",
  ],
  "owned-turn-start-interrupted-ctl-duplicate-retry": [
    "turn-start",
    "interrupted",
    "duplicate-on-retry",
    null,
    ["repair"],
    "a repair that writes every recorded row again without reading the transcript for it",
  ],
  "owned-fold-interrupted-ctl-duplicate-retry": [
    "fold",
    "interrupted",
    "duplicate-on-retry",
    null,
    ["repair"],
    "a repair that writes every recorded row again without reading the transcript for it",
  ],
  "owned-folds-interrupted-ctl-duplicate-retry": [
    "folds",
    "interrupted",
    "duplicate-on-retry",
    null,
    ["repair"],
    "a repair that writes every recorded row again without reading the transcript for it",
  ],
  "owned-killed-turn-interrupted-ctl-duplicate-retry": [
    "killed-turn",
    "interrupted",
    "duplicate-on-retry",
    null,
    ["repair"],
    "a repair that writes every recorded row again without reading the transcript for it",
  ],
  "owned-turn-start-ctl-keeper-old-transcript": [
    "turn-start",
    null,
    null,
    "old-transcript",
    ["later"],
    "a keeper that restores the transcript from before the repair and drops the Legion record",
  ],
  "owned-turn-start-ctl-no-tool-result": [
    "turn-start",
    null,
    null,
    "no-tool-result",
    ["later"],
    "a transcript that lacks the repaired tool result while the Send keeps its row",
  ],
};
for (const [name, [fixture, variant, control, act, claims, rule]] of Object.entries(
  OWNED_CONTROLS
)) {
  ROWS.set(name, (c) =>
    refuted(c, control || act, rule, `the R claims ${claims.join(" and ")}`, () =>
      owned(c, fixture, variant, control, claims, act)
    )
  );
}

// The rows that run a generation under strace, the witness of each write of Claude Code's that
// lose_writes fails, or of when Claude Code read and wrote a Send (send_timing).
const TRACED_ROWS = new Set([
  "lost-write-probe",
  "taken-unsaved",
  "stalled-take-start",
  "stalled-take-delta",
  ...[...ROWS.keys()].filter((name) => name.startsWith("owned-")),
]);

// The control binaries a row starts, each built from controls/<name>.patch, on the row's bridge
// or, as <name>@seam, on the test binary where the control needs a seam of the helper.
const CONTROLS = new Map<string, readonly string[]>([
  ["unread-own", ["transcript-never-takes"]],
  ["native-read-failure", ["failed-read-as-empty"]],
  ["fold-attachment", ["fold-unread"]],
  ["unsynced-effect", ["false-take-absent-context"]],
  ["capture-off-managed", ["replay-without-capture"]],
  ["capture-off-provider", ["replay-without-capture"]],
  ["foreign-hook", ["hook-rerun-unrecorded"]],
  ["durable-take-loss", ["take-bars-replay"]],
  ["durable-take-unread", ["take-bars-replay", "untold-owed-no-reread"]],
  ["durable-take-unread-agent", ["no-undecided-reread"]],
  ["durable-take-stalled", ["take-bars-replay"]],
  ["failed-read-replay", ["failed-read-as-empty"]],
  ["failed-read-take", ["failed-read-decides-take"]],
  ["failed-read-subagent", ["every-subagent-row"]],
  ["failed-read-subagent-agent", ["every-subagent-row"]],
  ["replay-crash", ["lost-replay-bars"]],
  ["surviving-descendant", ["own-row-only"]],
  ["surviving-subagent", ["main-file-only"]],
  ["failed-read-pending", ["failed-read-as-empty"]],
  ["auxiliary-count-tokens", ["auxiliary-counted"]],
  ["auxiliary-models", ["auxiliary-counted"]],
  ["auxiliary-me", ["auxiliary-counted"]],
  ["auxiliary-oauth", ["auxiliary-counted"]],
  ["auxiliary-rewrite", ["first-response-kept"]],
  ["refused-fold", ["output-takes", "hook-removal-decides-nothing"]],
  ["abandoned-response-fresh", ["false-take-absent-context"]],
  ["taken-before-answer", ["answer-before-take"]],
  ["taken-at-answer", ["answer-before-take@seam"]],
  ["reoffer-hook-block", ["rehand-same-uuid"]],
  ["reoffer-hook-drop", ["rehand-same-uuid"]],
  ["reoffer-stop-cancel", ["rehand-same-uuid"]],
  ["reoffer-stop-prompt-check", ["rehand-same-uuid"]],
  ["stop-window", ["result-never-takes"]],
  ["undecided-pass", ["frame-bounds-one-second"]],
  ["running-turn", ["release-during-turn"]],
  ["steady-traffic", ["foreign-result-ends-step"]],
  ["stop-check-window", ["prompt-check-takes"]],
  ["hooks-disabled-input", ["result-never-takes"]],
  ["fold-running-tool", ["result-never-takes"]],
  ["fold-identical", ["result-never-takes"]],
  ["fold-plugin-prompt", ["result-never-takes"]],
  ["fold-task-notice", ["result-never-takes"]],
  ["fold-refused-undecided", ["absence-not-taken"]],
  ["settle-result-before-final", ["result-never-takes"]],
  ["settle-final-no-result", ["final-waits-for-result"]],
]);
for (const [name, spec] of Object.entries(OWNED_CONTROLS)) {
  if (spec[2]) CONTROLS.set(name, [spec[2]]);
}
for (const name of ROWS.keys()) {
  if (name.startsWith("taken-incomplete")) CONTROLS.set(name, ["turn-ended-always"]);
}
CONTROLS.set("taken-unsaved", ["held-take-incomplete"]);
CONTROLS.set("taken-unsaved-owed", ["turn-ended-never"]);

/** [control, mode] of each control the rows start, mode the bridge it is a change of, by control
 * and then mode: claude-crash-recovery.sh builds the controls in the order --controls-for prints. */
function controlsFor(names: Iterable<string>): [string, string][] {
  const found = new Map<string, [string, string]>();
  for (const name of names) {
    for (const control of CONTROLS.get(name) ?? []) {
      const at = control.indexOf("@");
      const base = at < 0 ? control : control.slice(0, at);
      const forced = at < 0 ? "" : control.slice(at + 1);
      const mode = forced || (Object.hasOwn(SEAM_ROWS, name) ? "seam" : "release");
      found.set(`${base}\0${mode}`, [base, mode]);
    }
  }
  return [...found.values()].sort(([a, x], [b, y]) =>
    a !== b ? (a < b ? -1 : 1) : x < y ? -1 : x > y ? 1 : 0
  );
}

/** Checks the observer's own parts without a bridge or Claude Code. */
async function selfCheck(): Promise<void> {
  const [read, write] = pipe();
  try {
    writeSync(write, "complete-native-line\n");
    const [data, before, after] = peekPipe(`/proc/self/fd/${read}`);
    require(data.equals(Buffer.from("complete-native-line\n")) &&
      before === after &&
      after === data.length, "tee consumed or changed pipe bytes");
    const back = Buffer.alloc(data.length);
    const got = readSync(read, back, 0, data.length, null);
    require(back.subarray(0, got).equals(data), "original pipe bytes lost");
  } finally {
    closeSync(read);
    closeSync(write);
  }
  const durable = Buffer.from(
    '{"seq":1,"kind":"capture_start","capture_id":"x"}\n{"seq":2,"kind":"response","request":1}\n' +
      '{"seq":3,"kind":"response","request":2,"auxiliary":true}\n'
  );
  require(linesWithout(durable, "response").equals(
    Buffer.from('{"seq":1,"kind":"capture_start","capture_id":"x"}\n')
  ), "journal edit kept a response");
  require(linesDropping(durable, (r) => r.seq > 1).equals(
    linesWithout(durable, "response")
  ), "journal edit by predicate differs");
  const rows: Rec[] = splitlines(durable).map((line) => loads(line));
  require(isDeepStrictEqual(
    modelAnswers(rows, 1).map((r) => r.seq),
    [2]
  ), "an auxiliary answer counted as a model answer");
  require(taken({ ok: true }) &&
    taken({ ok: false, code: TAKE_UNRECORDED }) &&
    !taken({ ok: false, code: "undecided" }), "take answers misread");
  require(identity(process.pid)?.pgrp ===
    String(getpgrp()), "process identity misread the process group");
  require(isDeepStrictEqual([...new Set(Object.values(pins()))].sort(), [
    "2.1.310",
    "2.1.311",
  ]), "fetch-claude.ts pins other releases");
  const body = {
    messages: [
      {
        role: "user",
        content: [
          { type: "text", text: "a" },
          { type: "tool_result", content: "a" },
        ],
      },
      { role: "assistant", content: [{ type: "tool_use", input: { command: "a" } }] },
      { role: "user", content: "b" },
    ],
  };
  require(isDeepStrictEqual(userTexts(body), [
    "a",
    "b",
  ]), "user text extraction counted a non-text block");
  require(instant("2026-12-16T23:34:35.123456789Z") - instant("2026-12-16T23:34:35Z") > 0.1234 &&
    instant("2026-12-16T23:34:35.000+01:00") ===
      instant("2026-12-16T22:34:35Z"), "RFC 3339 times misread");
  const lines = recordLines(durable, (r) => r.seq === 2);
  require(lines.length === 1 &&
    isDeepStrictEqual(lines[0]?.[0], { seq: 2, kind: "response", request: 1 }) &&
    Buffer.from(lines[0]?.[1] ?? []).equals(
      Buffer.from('{"seq":2,"kind":"response","request":1}\n')
    ), "record lines misread");
  const first = { type: "user", uuid: "q" };
  const answer = { type: "assistant", uuid: "a", parentUuid: "q" };
  const later = { type: "user", uuid: "later", parentUuid: "s" };
  const hook = {
    type: "attachment",
    uuid: "h",
    parentUuid: "a",
    attachment: { type: "hook_non_blocking_error" },
  };
  const summary = { type: "system", subtype: "stop_hook_summary", uuid: "s", parentUuid: "h" };
  require(isDeepStrictEqual(parentWalk([first, answer, later], [hook, summary], "later"), [
    ["q", "a", "later"],
    [
      { uuid: "s", kind: "stop_hook_summary" },
      { uuid: "h", kind: "hook_non_blocking_error" },
    ],
    null,
    null,
  ]), "the parent walk did not step past the never-printed rows of a failed write");
  require(isDeepStrictEqual(
    parentWalk([first, answer, later], [hook, { ...summary, type: "user" }], "later"),
    [["later"], [], "s", null]
  ), "the parent walk stepped past a missing row of a printed kind");
  require(isDeepStrictEqual(parentWalk([first, answer, later], [hook], "later"), [
    ["later"],
    [],
    "s",
    null,
  ]), "the parent walk stepped past a missing row no failed write holds");
  require(isDeepStrictEqual(
    parentWalk(
      [{ ...first, parentUuid: "later" }, answer, { ...later, parentUuid: "a" }],
      [],
      "later"
    ),
    [["q", "a", "later"], [], null, "later"]
  ), "the parent walk missed a cycle");
  const q = { type: "user", uuid: "q", timestamp: "2026-12-01T00:00:00.000Z" };
  const a = {
    type: "assistant",
    uuid: "a",
    parentUuid: "q",
    timestamp: "2026-12-01T00:00:00.100Z",
  };
  const lost = {
    type: "user",
    uuid: "lost",
    parentUuid: "a",
    timestamp: "2026-12-01T00:00:05.000Z",
  };
  const repaired = {
    type: "assistant",
    uuid: "repaired",
    parentUuid: "lost",
    timestamp: "2026-12-01T00:00:05.100Z",
  };
  const late = {
    type: "user",
    uuid: "later",
    parentUuid: "missing",
    timestamp: "2026-12-01T00:00:35.100Z",
  };
  const gap = {
    type: "system",
    uuid: "gap",
    parentUuid: "repaired",
    timestamp: "2026-12-01T00:00:35.099Z",
    legion: { repair: "gap_row" },
  };
  const walked: Rec[] = [q, a, { type: "last-prompt", leafUuid: "a" }, late, lost, repaired];
  require(isDeepStrictEqual(
    loaderWalk(walked, "later").map((r: Rec) => r.uuid),
    ["later"]
  ), "the observer stepped beyond the 5 s window");
  require(isDeepStrictEqual(
    loaderWalk([...walked, gap], "later").map((r: Rec) => r.uuid),
    ["q", "a", "lost", "repaired", "gap", "later"]
  ), "the observer did not walk through the gap row");
  const edge = [q, a, lost, repaired, { ...late, timestamp: "2026-12-01T00:00:10.100Z" }];
  require(isDeepStrictEqual(
    loaderWalk(edge, "later").map((r: Rec) => r.uuid),
    ["q", "a", "lost", "repaired", "later"]
  ), "the observer excluded the inclusive 5 s edge");
  require(loaderLeaf(walked) ===
    "repaired", "the observer did not descend from the stale checkpoint");
  require(loaderLeaf([
    ...walked,
    gap,
    { type: "last-prompt", leafUuid: "later", legion: { repair: "leaf" } },
  ]) === "later", "the observer did not follow Legion's leaf row");
  require([...CONTROLS.keys()].every((name) => ROWS.has(name)) &&
    Object.keys(SEAM_ROWS).every((name) => ROWS.has(name)), "a control or a seam row names no row");
  require(controlsFor(ROWS.keys()).every(([name]) =>
    isFile(join(import.meta.dir, "controls", `${name}.patch`))
  ), "a control has no patch");
  require(isDeepStrictEqual(
    controlsFor(["healthy-replay", "capture-off-managed", "capture-off-provider"]),
    [
      ["replay-without-capture", "release"],
      ["replay-without-capture", "seam"],
    ]
  ), "controls of rows misread");
  require(isDeepStrictEqual(controlsFor(["taken-at-answer"]), [
    ["answer-before-take", "seam"],
  ]), "a control a row names on the test binary misread");
  let refused = false;
  try {
    await refuted({ result: { controls: [] }, event: () => undefined }, "x", "r", "c", () => null);
  } catch (error) {
    if (!(error instanceof AssertionError)) throw error;
    require(error.message.includes(
      "left the claimed outcome standing"
    ), "control oracle lost its reason");
    refused = true;
  }
  if (!refused) throw new AssertionError({ message: "a control whose oracle passed was accepted" });
  const log = join(environ("TMPDIR"), `tmp${randomUUID().slice(0, 8)}.strace`);
  writeFileSync(
    log,
    '7 1.500000 openat(AT_FDCWD</d>, "/d/t.jsonl", O_WRONLY|O_APPEND <unfinished ...>\n' +
      '8  1.600000 write(4</dev/full<char 1:7>>, "a) = b", 6) = -1 ENOSPC (No space left on device)\n' +
      "7 1.700000 <... openat resumed>) = 3</dev/full<char 1:7>>\n",
    { flag: "wx" }
  );
  let calls: ReturnType<typeof straceCalls>;
  try {
    calls = straceCalls(log);
  } finally {
    unlinkSync(log);
  }
  require(isDeepStrictEqual(
    calls.map((x) => [x.tid, x.time, x.name, x.result]),
    [
      [8, 1.6, "write", "-1 ENOSPC (No space left on device)"],
      [7, 1.5, "openat", "3</dev/full<char 1:7>>"],
    ]
  ), "strace log misread");
  const scratch = mkdtempSync(join(environ("TMPDIR"), "cf-check-"));
  try {
    // The provider's case needs only these of a run's inputs.
    const c = new Case({ out: scratch, version: "check", head: "check" } as Args, "provider");
    try {
      c.tool = true;
      c.spawn = "CF_SPAWN";
      const url = c.providerUrl;
      const post = async (sent: Rec, path = "/v1/messages"): Promise<Buffer> => {
        const reply = await fetch(url + path, {
          method: "POST",
          body: dumps(sent),
          headers: { "content-type": "application/json" },
          signal: AbortSignal.timeout(10_000),
        });
        if (!reply.ok) throw new Error(`HTTP Error ${reply.status}: ${reply.statusText}`);
        return Buffer.from(await reply.arrayBuffer());
      };
      const streamed = await post({
        stream: true,
        tools: [{ name: "Bash" }],
        messages: [{ role: "user", content: [{ type: "text", text: c.token }] }],
      });
      require(streamed.includes("event: message_stop") &&
        streamed.includes('"name": "Bash"'), "effect turn did not stream a Bash tool_use");
      const side = loads(await post({ messages: [{ role: "user", content: c.token }] }));
      require(isDeepStrictEqual(side.content, [
        { type: "text", text: "CRASH_FIXTURE_ACK" },
      ]), "side request received a tool_use");
      c.bgHold = true;
      const held = await post({
        stream: true,
        tools: [{ name: "Bash" }],
        messages: [{ role: "user", content: [{ type: "text", text: "background notice" }] }],
      });
      require(held.includes("CF_BG_STEP") &&
        !c.bgHold, "background turn did not get the one long tool call");
      const spawned = loads(
        await post(
          {
            tools: [{ name: "Bash" }, { name: "Agent" }],
            messages: [{ role: "user", content: "CF_SPAWN go" }],
          },
          "/v1/projects/p/locations/r/publishers/anthropic/models/m:rawPredict"
        )
      );
      require(spawned.content[0].name === "Agent", "the spawn answer did not name the Agent tool");
      const child = loads(
        await post({
          tools: [{ name: "Agent" }],
          messages: [{ role: "user", content: "CF_CHILD_WORK. Reply CF_CHILD_DONE." }],
        })
      );
      require(child.content[0].type === "text", "the child request did not get text");
      require(isDeepStrictEqual(loads(await post({}, "/v1/oauth/token")), {}) &&
        isDeepStrictEqual(loads(await post({}, "/api/other")), {}) &&
        loads(
          await post(
            {},
            "/v1/projects/p/locations/r/publishers/anthropic/models/count-tokens:rawPredict"
          )
        ).input_tokens, "a request that is no model message got a model answer");
      const events = records(join(c.d, "timeline.jsonl")).map((e) => e.event);
      const count = (name: string): number => events.filter((event) => event === name).length;
      require(count("provider_request") === 5 &&
        count("provider_response_sent") === 5 &&
        count("provider_other") ===
          3, `provider timeline lost a request or response: ${JSON.stringify(events)}`);
      require(isDeepStrictEqual(
        c.responses.map((e) => e.kind),
        ["effect", "side", "background_hold", "spawn", "child"]
      ), "provider answered the wrong kinds");
    } finally {
      await c.close();
    }
  } finally {
    rmSync(scratch, { recursive: true });
  }
  console.log(
    "PASS observer self-check: non-consuming Linux tee, journal edits, model answers, take answers, pins, " +
      "user-text extraction, times, parent walk, control refusal, controls of rows, strace log, provider timeline and answers, " +
      "process group"
  );
}

// The command line's flags, with their help; `type` is node:util parseArgs's.
const OPTIONS: Record<
  string,
  { type: "boolean" | "string"; multiple?: boolean; short?: string; help?: string }
> = {
  help: { type: "boolean", short: "h", help: "show this help message and exit" },
  "self-check": { type: "boolean" },
  head: { type: "string" },
  native: { type: "string" },
  bridge: {
    type: "string",
    help: "the claudebridge test binary with the helper, a seam row's bridge",
  },
  legion: { type: "string", help: "`legion`, whose claude-bridge is a release row's bridge" },
  keeper: { type: "string", help: "the launcher test binary with its keeper helper" },
  control: { type: "string", multiple: true, help: "NAME@MODE=PATH of a control binary" },
  "controls-for": {
    type: "string",
    help: 'prints "<control> <mode>" for each control the comma-separated rows start, one per line',
  },
  "list-rows": { type: "boolean", help: "prints every row, comma-separated" },
  traced: {
    type: "string",
    help: 'prints "yes" where one of the comma-separated rows runs a generation under strace, else "no"',
  },
  "gap-head-results": {
    type: "string",
    help: "checks both-pin late30/persistent artifacts against --head, the product before the gap writer",
  },
  strace: {
    type: "string",
    help: "the strace a traced generation runs its bridge under (fetch-strace.sh)",
  },
  "plugin-root": { type: "string", help: "the claude-envoy build, claudelaunch's plugin root" },
  bun: { type: "string", help: "the bun that runs the claude-envoy server" },
  "session-dsn-file": { type: "string", help: "the file naming the session table's database" },
  "envoy-url": { type: "string" },
  "envoy-token-file": { type: "string" },
  "nats-url": { type: "string" },
  out: { type: "string" },
  rows: { type: "string" },
};

function usage(): string {
  const flags = Object.entries(OPTIONS).map(([name, option]) => {
    const metavar = option.type === "string" ? ` ${name.replaceAll("-", "_").toUpperCase()}` : "";
    return name === "help" ? "[-h]" : `[--${name}${metavar}]`;
  });
  return `usage: fixture.ts ${flags.join(" ")}`;
}

function help(): string {
  const lines = Object.entries(OPTIONS).map(([name, option]) => {
    const metavar = option.type === "string" ? ` ${name.replaceAll("-", "_").toUpperCase()}` : "";
    const flag = name === "help" ? "-h, --help" : `--${name}${metavar}`;
    return option.help ? `  ${flag.padEnd(22)}${option.help}` : `  ${flag}`;
  });
  return `${usage()}\n\noptions:\n${lines.join("\n")}`;
}

/** The traceback of error, its `Name: message` line last: summarize and the line each row prints
 * read that last line. */
function formatExc(error: unknown): string {
  if (!(error instanceof Error)) return `${String(error)}\n`;
  const frames = splitlines(error.stack ?? "").filter((line) => line.startsWith("    at "));
  const last = error.message ? `${error.name}: ${error.message}` : error.name;
  return `${[...frames, last].join("\n")}\n`;
}

async function main(): Promise<number> {
  let values: Record<string, string | boolean | (string | boolean)[] | undefined>;
  try {
    values = parseArgs({ args: Bun.argv.slice(2), options: OPTIONS, strict: true }).values;
  } catch (error) {
    console.error(`${usage()}\nfixture.ts: error: ${(error as Error).message}`);
    return 2;
  }
  const text = (name: string): string | undefined => {
    const value = values[name];
    return typeof value === "string" ? value : undefined;
  };
  if (values.help) {
    console.log(help());
    return 0;
  }
  const rowNames = [...ROWS.keys()].join(",");
  const gapHead = text("gap-head-results");
  if (gapHead !== undefined) {
    await gapHeadResults(gapHead, text("head") ?? null);
    return 0;
  }
  if (values["self-check"]) {
    await selfCheck();
    return 0;
  }
  if (values["list-rows"]) {
    console.log(rowNames);
    return 0;
  }
  const controlsOf = text("controls-for");
  if (controlsOf !== undefined) {
    const names = controlsOf.split(",");
    require(names.every((name) =>
      ROWS.has(name)
    ), `unknown row in ${controlsOf}; the rows are ${rowNames}`);
    console.log(
      controlsFor(names)
        .map(([name, mode]) => `${name} ${mode}`)
        .join("\n")
    );
    return 0;
  }
  const tracedOf = text("traced");
  if (tracedOf !== undefined) {
    console.log(tracedOf.split(",").some((name) => TRACED_ROWS.has(name)) ? "yes" : "no");
    return 0;
  }
  const head = text("head");
  const native = text("native");
  const bridge = text("bridge");
  const legion = text("legion");
  const keeper = text("keeper");
  const pluginRoot = text("plugin-root");
  const bun = text("bun");
  const sessionDsnFile = text("session-dsn-file");
  const envoyUrl = text("envoy-url");
  const envoyTokenFile = text("envoy-token-file");
  const natsUrl = text("nats-url");
  const out = text("out");
  if (
    !head ||
    !native ||
    !bridge ||
    !legion ||
    !keeper ||
    !pluginRoot ||
    !bun ||
    !sessionDsnFile ||
    !envoyUrl ||
    !envoyTokenFile ||
    !natsUrl ||
    !out
  ) {
    throw new AssertionError({
      message:
        "head, native, bridge, legion, keeper, plugin-root, bun, session-dsn-file, envoy-url, envoy-token-file, nats-url and out are required",
    });
  }
  const rows = text("rows") ?? rowNames;
  const names = rows.split(",");
  require(names.every((name) =>
    ROWS.has(name)
  ), `unknown row in ${rows}; the rows are ${rowNames}`);
  const given = new Map<string, string>();
  for (const item of (values.control as string[] | undefined) ?? []) {
    const cut = item.indexOf("=");
    if (cut < 0) throw new Error(`IndexError: no path in --control ${item}`);
    given.set(item.slice(0, cut), item.slice(cut + 1));
  }
  const missing = controlsFor(names)
    .map(([name, mode]) => `${name}@${mode}`)
    .filter((key) => !given.has(key));
  require(missing.length === 0, `the rows need the control binaries ${missing.join(", ")}`);
  const strace = text("strace") ?? null;
  const traced = [...new Set(names)].filter((name) => TRACED_ROWS.has(name)).sort();
  require(strace || traced.length === 0, `the rows ${traced.join(",")} need --strace`);
  const version = pins()[sha(readFileSync(native))];
  require(version !== undefined, "native binary does not match either approved full SHA-256 pin");
  require(prctl(36, 1, 0, 0, 0) === 0, "cannot become native orphan subreaper");
  const bridgeSha256 = sha(readFileSync(bridge));
  const legionSha256 = sha(readFileSync(legion));
  const controls = new Map<string, readonly [string, string]>(
    [...given].map(([key, path]) => [key, [path, sha(readFileSync(path))]])
  );
  require([...controls.values()].every(
    ([, digest]) => digest !== bridgeSha256 && digest !== legionSha256
  ), "a control binary equals a product binary");
  const args: Args = {
    out,
    version: String(version),
    head,
    native,
    bridge,
    legion,
    keeper,
    strace,
    pluginRoot,
    bun,
    sessionDsnFile,
    envoyUrl,
    envoyTokenFile,
    natsUrl,
    controls,
    bridgeSha256,
    legionSha256,
  };
  mkdirSync(dirname(out), { recursive: true });
  mkdirSync(out);
  dump(join(out, "inputs.json"), {
    head,
    version,
    native,
    native_sha256: sha(readFileSync(native)),
    bridge_sha256: bridgeSha256,
    legion_sha256: legionSha256,
    keeper_sha256: sha(readFileSync(keeper)),
    controls: Object.fromEntries([...controls].map(([key, [, digest]]) => [key, digest])),
    envoy_channel_sha256: sha(readFileSync(join(pluginRoot, "dist", "envoy-channel.js"))),
    envoy_url: envoyUrl,
    nats_url: natsUrl,
    modes: Object.fromEntries(
      names.map((name) => [name, Object.hasOwn(SEAM_ROWS, name) ? "seam" : "release"])
    ),
    fixture: manifest(import.meta.dir),
  });
  const results: Rec[] = [];
  for (const name of names) {
    const row = ROWS.get(name);
    const c = new Case(args, name);
    try {
      // A row that waits past its bound fails with the place it waited at, and the next row runs.
      await alarm(ROW_SECONDS, `the row ran past ${ROW_SECONDS} s`, async () => row?.(c));
      c.result.outcome = "pass";
    } catch (error) {
      Object.assign(c.result, { outcome: "fail", error: formatExc(error) });
    } finally {
      try {
        await c.close();
      } catch (error) {
        Object.assign(c.result, { outcome: "fail", cleanup_error: formatExc(error) });
      }
      dump(join(c.d, "result.json"), c.result);
      console.log(
        dumps({
          name,
          native: version,
          outcome: c.result.outcome,
          error: splitlines(String(get(c.result, "error", "")).trim()).slice(-1),
        })
      );
      results.push(c.result);
    }
  }
  dump(join(out, "summary.json"), results);
  return results.every((r) => r.outcome === "pass") ? 0 : 1;
}

if (import.meta.main) process.exit(await main());
