import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, watch, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { field } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url).pathname;
const first = "00000000-0000-0000-0000-000000000001";
const second = "00000000-0000-0000-0000-000000000002";
const issue = "dispatch://FIXTURE-9";
const comments = "/api/v1/issues/FIXTURE-9/comments";
const nextComments = "/api/v1/issues/OTHER-9/comments";
const artifacts = "/api/v1/projects/FIXTURE/artifacts";
const reportArtifacts = "/api/v1/issues/FIXTURE-9/artifacts";
const fullList = {
  key: "full-list",
  slug: "full-list-md",
  name: "full-list.md",
  content: "# Saved full list\n",
};
const item = "dispatch://FIXTURE-1/ask/00000000-0000-0000-0000-000000000003";
const carriageReturnText = "First line\r\nSecond line\rThird line";

const dispatchFixture = `
import { appendFileSync, existsSync, readFileSync, watch, writeFileSync } from "node:fs";
import { join } from "node:path";
export async function invoke(argv, env, readInput, stdout, stderr) {
let code = 0;
const dir = env.FIXTURE_DIR;
const journal = join(dir, "requests.jsonl");
const [command, ...args] = argv;
const opt = (flag) => args.includes(flag) ? args[args.indexOf(flag) + 1] : undefined;
const comments = ${JSON.stringify(comments)};
const nextComments = ${JSON.stringify(nextComments)};
const artifacts = ${JSON.stringify(artifacts)};
const reportArtifacts = ${JSON.stringify(reportArtifacts)};
const fullList = ${JSON.stringify(fullList)};
const reply = (row) => stdout(JSON.stringify(row));
const canonical = (body) => typeof body === "string" ? body.replace(/\\r\\n?/g, "\\n") : body;
const scenario = env.FIXTURE_CASE;
const phase = env.FIXTURE_RECOVERY_PHASE ?? env.FIXTURE_PHASE;
const uncertaintyBudget = scenario.startsWith("uncertainty-budget-");
const recovery = scenario.startsWith("recover-");
const resource = scenario.startsWith("recover-doc-") ? reportArtifacts : artifacts;
const spareSlot = scenario.endsWith("-migrated-spare");
const typedCommit = scenario === "typed-commit-created" || scenario === "typed-commit-replayed";
const original = (body) => body.body?.startsWith("Owner proxy reported missed_event ");
const rows = existsSync(journal) ? readFileSync(journal, "utf8").trimEnd().split("\\n").map(JSON.parse) : [];
if (command === "api" && (opt("--method") ?? "GET") === "GET") {
  const path = opt("--path");
  if (path === comments && scenario === "zero-notice-cut") {
    const firstRecoveryRead = phase === "notice-recovery" &&
      !rows.some((row) => row.method === "GET" && row.phase === phase);
    const status = phase === "notice-lost" || firstRecoveryRead ? 503 : 200;
    appendFileSync(journal, JSON.stringify({ method: "GET", path, phase, status }) + "\\n");
    if (status === 503) {
      stderr("dispatch: status: 503");
      return 1;
    }
    reply([]);
    return 0;
  }
  appendFileSync(journal, JSON.stringify({ method: "GET", path }) + "\\n");
  const visible = ["later", "wrong-target"].includes(phase) && scenario !== "typed-refusal";
  const stored = rows.find((row) => row.method === "POST" && row.path === artifacts);
  const storedRecovery = rows.find((row) => row.method === "POST" && row.path === resource && !row.beforeAdmission);
  if (path === comments) {
    const planted = join(dir, "planted.json");
    const posted = rows.filter((row) => row.method === "POST" && row.path === comments);
    const hidden = scenario === "in-flight" ||
      (posted.length === 1 && ["comment-replay", "committed", "crlf-older"].includes(scenario));
    const history = (hidden ? [] : posted).filter((row) =>
        !row.replay && !row.beforeAdmission && !(spareSlot && original(row.body))).map(({ id, body }) => ({
      id, issue_key: phase === "wrong-target" ? "OTHER-9" : "FIXTURE-9",
      artifact_id: null, body: canonical(body.body), author: {
        ...body.actor,
        ...(typedCommit && phase !== "confirmed" && original(body) && { id: ${JSON.stringify(second)} }),
        proven: true,
      },
    }));
    if ((["committed-cold", "committed-overlap"].includes(scenario) && phase === "first") ||
        (["comment-unreadable", "expired-incomplete"].includes(scenario) && phase === "later")) {
      stderr("UNAVAILABLE: first receipt read failed");
      code = 1;
    } else {
      reply(visible || (typedCommit && path === comments) ? [...history, ...(existsSync(planted) ? [JSON.parse(readFileSync(planted, "utf8"))] : [])] : []);
    }
  } else if (recovery && path.startsWith(resource + "/")) {
    if (phase === "non404" || phase === "late-status") {
      stdout("ARTIFACT_NOT_FOUND: fixture contradiction");
      stderr(phase === "non404" ? "dispatch: status: 503" : "dispatch: status: 404");
      if (phase === "late-status") stderr("warning: read ended without a final status");
      code = 1;
    } else if (phase === "route-missing" || phase === "deleted") {
      stdout(phase === "route-missing" ? "NOT_FOUND: route missing" : "ARTIFACT_DELETED: fixture was deleted");
      stderr(phase === "route-missing" ? "dispatch: status: 404" : "dispatch: status: 410");
      code = 1;
    } else if (storedRecovery || phase === "missing-version") {
      const { id, body } = storedRecovery ?? { id: "unverified", body: { name: fullList.name } };
      reply({ id, kind: "doc", name: body.name, slug: fullList.slug, issue_key: "FIXTURE-9" });
    } else {
      stdout("ARTIFACT_NOT_FOUND: fixture does not have the document");
      stderr("dispatch: status: 404");
      code = 1;
    }
  } else if (recovery && path === "/api/v1/artifacts/unverified/versions/1") {
    stdout("NOT_FOUND: fixture does not have a first version");
    stderr("dispatch: status: 404");
    code = 1;
  } else if (recovery && path === "/api/v1/artifacts/unverified/text?blocks=true") {
    reply({ markdown: env.FIXTURE_HEADING, token: "fixture-v1", blocks: [] });
  } else if (recovery && path === "/api/v1/artifacts/" + storedRecovery?.id + "/text?blocks=true") {
    reply({ markdown: storedRecovery.body.content, token: "fixture-v1", blocks: [] });
  } else if (recovery && path === "/api/v1/artifacts/" + storedRecovery?.id + "/versions/1") {
    if (phase === "commit-no-receipt") {
      stdout("NOT_FOUND: first version is unreadable");
      stderr("dispatch: status: 503");
      return 1;
    }
    reply({ number: 1, markdown: storedRecovery.body.content, authors: [{ ...storedRecovery.body.actor, proven: true }] });
  } else if (path.startsWith(artifacts + "/owner-proxy-record-")) {
    const awaitsReplay = scenario === "artifact" && phase === "later" &&
      rows.filter((row) => row.method === "POST" && row.path === artifacts).length === 1;
    if (visible && stored && !awaitsReplay) reply({ id: stored.id, kind: "doc", name: stored.body.name });
    else {
      stdout("ARTIFACT_NOT_FOUND: fixture does not expose the document yet");
      stderr("dispatch: status: 404");
      code = 1;
    }
  } else if (path === "/api/v1/artifacts/" + stored?.id + "/text?blocks=true") {
    reply({ markdown: stored.body.content, token: "fixture-v1", blocks: [] });
  } else if (path === "/api/v1/artifacts/" + stored?.id + "/versions/1") {
    reply({ number: 1, markdown: stored.body.content, authors: [{
      ...stored.body.actor,
      ...(scenario === "artifact-wrong-author" && { id: ${JSON.stringify(second)} }),
      proven: true,
    }] });
  } else {
    throw Error("Unexpected GET " + path);
  }
} else {
  const actor = { kind: "session", id: env.OMP_SESSION_ID };
  const [path, body] = command === "comment" && opt("--ref") === ${JSON.stringify(issue)}
    ? [comments, { body: await readInput(), actor }]
    : command === "artifact" && opt("--project") === "FIXTURE"
      ? [artifacts, { name: opt("--name"), content: opt("--content"), actor }]
      : [opt("--path"), JSON.parse(await readInput())];
  const currentWarning = path === nextComments && scenario === "comment-unreadable";
  const comment = path === comments || currentWarning || (uncertaintyBudget && path === nextComments);
  if (!comment && ![artifacts, reportArtifacts].includes(path)) throw Error("Unexpected POST " + path);
  const key = opt("--idempotency-key");
  const typed = args.includes("--keyed-outcome");
  if (key && !typed) throw Error("The create did not request a typed outcome");
  const previous = rows.filter((row) => row.method === "POST" && row.path === path);
  const prior = key && previous.find((row) => row.key === key);
  const replay = key && previous.find((row) => row.key === key && !row.beforeAdmission);
  if (recovery && path === resource) {
    const missing = phase === "first" || phase === "drop-replacement";
    const refuse = phase === "refuse";
    const noReceipt = phase === "commit-no-receipt";
    const id = "receipt-" + (previous.length + 1);
    appendFileSync(journal, JSON.stringify({ method: "POST", path, body, key, id, beforeAdmission: missing || refuse }) + "\\n");
    if (prior && JSON.stringify(prior.body) !== JSON.stringify(body)) throw Error("The key was reused with a different request body");
    if (missing) {
      stderr("502: gateway lost the create before Dispatch received it");
      return 1;
    }
    if (refuse) {
      reply({ status: "refused", code: "FORBIDDEN" });
      return 1;
    }
    reply(noReceipt ? { status: "committed_no_receipt" } : { status: "created", receipt: { id } });
    return 0;
  }
  const lostExpiryRequest = scenario.startsWith("expired-") && scenario !== "expired-present" &&
    (previous.length === 0 || (["expired-resend-loss", "expired-reservation"].includes(scenario) && previous.length === 1));
  if (path === comments && (lostExpiryRequest || (uncertaintyBudget && phase === "seed"))) {
    appendFileSync(journal, JSON.stringify({ method: "POST", path, body, key, beforeAdmission: true }) + "\\n");
    stderr("502: gateway lost the diagnostic before Dispatch received it");
    return 1;
  }
  const id = replay?.id ?? "receipt-" + (previous.length + 1);
  const marker = env.FIXTURE_WRITE_MARKER;
  appendFileSync(journal, JSON.stringify({
    method: "POST", path, body, key, id, replay: !!replay,
    ...(uncertaintyBudget && { ordinaryWriteObserved: !!marker && existsSync(marker) }),
  }) + "\\n");
  if (prior && JSON.stringify(prior.body) !== JSON.stringify(body)) throw Error("The key was reused with a different request body");
  const loseFirst = ["zero-notice-cut", "crlf-older"].includes(scenario) || (
    !/^(zero-|crlf-|legacy-|uncertainty-budget-|recover-)/.test(scenario) && scenario !== "overlap"
  );
  const uncertaintyNotice = path === comments && body.body?.startsWith("Dispatch committed the create for ");
  if (spareSlot && path === comments && original(body)) {
    reply({ status: "committed_no_receipt" });
  } else if (typedCommit && path === comments && original(body) &&
      (scenario === "typed-commit-created" || replay)) {
    reply({
      status: replay ? "replayed" : "created",
      receipt: {
        id, body: canonical(body.body), issue_key: "FIXTURE-9", artifact_id: null,
        author: { kind: "session", id: ${JSON.stringify(second)}, proven: true },
      },
    });
  } else if (scenario === "typed-refusal") {
    reply({ status: "refused", code: "FORBIDDEN" });
    code = 1;
  } else if (scenario === "committed-cold" && !uncertaintyNotice) {
    reply({ status: "committed_no_receipt" });
  } else if (scenario === "committed-overlap" && !uncertaintyNotice) {
    if (phase === "first") {
      const release = Promise.withResolvers();
      const signal = AbortSignal.timeout(12_000);
      const watcher = watch(dir, { signal }, (_event, filename) => {
        if (filename === "release-commit") release.resolve();
      });
      signal.addEventListener("abort", () => release.reject(Error("The overlapping caller did not finish")), { once: true });
      try {
        writeFileSync(join(dir, "commit-ready"), "");
        if (!existsSync(join(dir, "release-commit"))) await release.promise;
      } finally {
        watcher.close();
      }
      reply({ status: "committed_no_receipt" });
    } else {
      reply({ status: "refused", code: "TRANSACTION_TIMEOUT" });
      code = 1;
    }
  } else if (previous.length === 0 && loseFirst && !currentWarning) {
    stderr("The create committed before the response was lost");
    code = 1;
  } else if (scenario === "committed") {
    reply({ status: "committed_no_receipt" });
  } else if (scenario === "in-flight") {
    reply({ status: "in_flight" });
  } else {
    const receipt = comment
      ? { id, body: canonical(body.body) }
      : { id, ...body, kind: "doc" };
    reply(typed ? { status: replay ? "replayed" : "created", receipt } : receipt);
  }
}
return code;
}

if (import.meta.main) {
  process.exitCode = await invoke(process.argv.slice(2), process.env, () => Bun.stdin.text(), console.log, console.error);
}
`;

const probe = `
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { dispatchBackend } from ${JSON.stringify(`${lib}ledger-dispatch.ts`)};
import { openLedger } from ${JSON.stringify(`${lib}ledger.ts`)};
import { newEntry } from ${JSON.stringify(`${lib}entry.ts`)};
import { sendFailure } from ${JSON.stringify(`${lib}failure-delivery.ts`)};
import { deliverFailure, reportUsingLedger } from ${JSON.stringify(`${lib}failure-report.ts`)};
import { deliverReportDocument } from ${JSON.stringify(`${lib}report-document.ts`)};
import { wakeDayReports } from ${JSON.stringify(`${lib}wake-day-reports.ts`)};
import { flushWakeReports } from ${JSON.stringify(`${lib}report-planned-delivery.ts`)};
import { reportUnknownDispatchCreate } from ${JSON.stringify(`${lib}report-unknown-create.ts`)};
import { runReportPath } from ${JSON.stringify(`${lib}run-report-file.ts`)};
import { withWakeDeadline } from ${JSON.stringify(`${lib}wake-deadline.ts`)};
import { pendingReports, prepareWakeReports, retryWakeReports, sendWakeReport } from ${JSON.stringify(`${lib}wake-reports.ts`)};
import { WakeState } from ${JSON.stringify(`${lib}wake-state.ts`)};
const scenario = process.env.FIXTURE_CASE;
if (process.env.FIXTURE_DISPATCH_IN_PROCESS === "1") {
  const { invoke } = await import(join(process.env.FIXTURE_DIR, "dispatch.ts"));
  const spawn = Bun.spawn;
  Bun.spawn = (...args) => {
    const options = args[0];
    if (Array.isArray(options) || options.cmd[0] !== "dispatch") {
      return Reflect.apply(spawn, Bun, args);
    }
    const stdout = [];
    const stderr = [];
    const exited = invoke(
      options.cmd.slice(1),
      options.env ?? process.env,
      () => options.stdin instanceof Blob ? options.stdin.text() : "",
      (line) => stdout.push(line),
      (line) => stderr.push(line),
    ).catch((error) => {
      stderr.push(String(error));
      return 1;
    });
    function stream(lines) {
      return new ReadableStream({
        async start(controller) {
          await exited;
          if (lines.length) controller.enqueue(Buffer.from(lines.join("\\n") + "\\n"));
          controller.close();
        },
      });
    }
    return { exited, stdout: stream(stdout), stderr: stream(stderr), kill() {} };
  };
}
if (scenario === "committed-overlap" && process.env.FIXTURE_PHASE === "contender") {
  const spawn = Bun.spawn;
  Bun.spawn = (...args) => {
    const command = args[0];
    if (Array.isArray(command) && command[0] === "flock") {
      const timeout = command.indexOf("--timeout");
      if (timeout >= 0) {
        // Probe the real held lock without waiting for the production timeout.
        command.splice(timeout, 2, "--nonblock");
      }
    }
    return Reflect.apply(spawn, Bun, args);
  };
}
const ledgerPath = process.env.FIXTURE_DIR + "/ledger.md";
const config = { owner: { email: "owner@example.com", github: "example-owner" }, ledger: ledgerPath, report_to: ${JSON.stringify(issue)} };
if (scenario.startsWith("legacy-") || scenario.startsWith("batch-")) config.report_ceiling = 1;
const ledger = openLedger(ledgerPath);
const fiveMinutes = 5 * 60_000;
let now = Number(process.env.FIXTURE_CLOCK ?? Math.floor(Date.now() / fiveMinutes) * fiveMinutes + 1000);
Date.now = () => now;
const at = new Date(now).toISOString();
const failure = { type: "missed_event", kind: "questions", at, item: ${JSON.stringify(item)}, key: "missed-event-3", message: "The fixture item missed its event." };
const stateDir = join(process.env.XDG_STATE_HOME, "legion", "owner-proxy");
const append = (fields) => {
  const session = process.env.OMP_SESSION_ID;
  return ledger.append(newEntry({ ...fields, at: new Date(++now).toISOString(), session, actor: session }));
};
const runReportWake = (state) => withWakeDeadline({ deadlineMs: 90000 }, async () => {
  prepareWakeReports(state.at);
  await retryWakeReports(state);
  await flushWakeReports(state);
});
const wakeReports = async (withPlan = false) => {
  const state = new WakeState({
    now: new Date(now), records: await ledger.readDays(), config, sources: [], alwaysAsk: [],
    append,
    report: (failure, previous) => deliverFailure(config, failure, undefined, sendFailure, previous),
  });
  if (withPlan) await runReportWake(state);
  else await retryWakeReports(state);
};
const historicalOmission = (original) => ({
  type: "report", kind: "proxy", state: "reported", failure_at: original.at,
  failure_type: original.type, failure_kind: original.kind, failure_item: original.item,
  failure_session: original.session, message: original.message,
  failure_key: original.key, attempted_key: original.key, owner_delivered: false,
  delivery_route: "local", delivery_errors: [], delivery_pending: [], delivery_omitted: true,
});
if (scenario === "zero-notice-cut" && process.env.FIXTURE_PHASE === "notice-recovery") {
  await wakeReports();
  console.log(JSON.stringify({ pid: process.pid }));
} else if (scenario.startsWith("uncertainty-budget-")) {
  const loseLedgerAppend = scenario.endsWith("-append-error");
  config.report_ceiling = scenario.endsWith("-migrated-spare") ? 3 : loseLedgerAppend ? 2 : 1;
  const original = { key: "known-commit-before-wake", target: "dispatch://FIXTURE/artifact/known-commit", committed: true };
  const cold = process.env.FIXTURE_PHASE === "cold";
  const migrated = scenario.includes("-migrated");
  const requestsPath = join(process.env.FIXTURE_DIR, "requests.jsonl");
  const readCalls = async () => (await Bun.file(requestsPath).text()).trimEnd().split("\\n").map(JSON.parse);
  let seedError;
  let before;
  if (!cold) {
    process.env.FIXTURE_PHASE = "seed";
    seedError = migrated
      ? (await reportUsingLedger(config, failure, undefined, ledger)).errors.join("\\n")
      : await reportUnknownDispatchCreate(config, original).catch((error) => String(error));
    before = await readCalls();
    now += fiveMinutes;
  }
  process.env.FIXTURE_PHASE = "later";
  process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
  config.report_to = "dispatch://OTHER-9";
  const duringFlush = scenario.endsWith("-flush");
  const competing = { ...failure, type: "cannot_judge", key: "competing-cause", message: "The competing cause was due." };
  const wake = async (withCause) => {
    const marker = join(process.env.FIXTURE_DIR, "ordinary-write-" + now);
    process.env.FIXTURE_WRITE_MARKER = marker;
    const state = new WakeState({
      now: new Date(now), records: await ledger.readDays(), config, sources: [], alwaysAsk: [],
      async append(fields) {
        if (withCause && loseLedgerAppend && fields.owner_delivered && fields.delivery_destination === ${JSON.stringify(issue)}) {
          throw Error("The migrated receipt ledger append failed");
        }
        return append(fields);
      },
      async report(pending, previous) {
        const result = await deliverFailure(config, pending, undefined, sendFailure, previous);
        if (withCause && duringFlush && pending.key && result.ownerDelivered) {
          await reportUnknownDispatchCreate(config, original);
        }
        return result;
      },
    });
    await withWakeDeadline({ deadlineMs: 90000 }, async () => {
      prepareWakeReports(state.at);
      await retryWakeReports(state);
      if (withCause) {
        await sendWakeReport(state, { ...competing, at: state.at });
        if (!duringFlush && config.report_ceiling === 1) {
          await sendWakeReport(state, {
            ...competing,
            at: state.at,
            item: "dispatch://FIXTURE-1/ask/00000000-0000-0000-0000-000000000004",
            key: "second-competing-cause",
            message: "The second competing cause was due.",
          });
        }
        if (!duringFlush && !migrated) await reportUnknownDispatchCreate(config, original);
      }
      const ordinary = await state.append({ type: "wake", kind: "proxy", cursor: 0 });
      await Bun.write(marker, ordinary.id);
      await flushWakeReports(state);
    });
  };
  if (cold) {
    await wake(false);
  } else {
    const coldWake = () => {
      const result = Bun.spawnSync([process.execPath, join(process.env.FIXTURE_DIR, "probe.ts")], {
        env: { ...process.env, FIXTURE_PHASE: "cold", FIXTURE_CLOCK: String(now) },
      });
      if (result.exitCode !== 0) throw Error(result.stderr.toString());
    };
    let wakeError;
    if (loseLedgerAppend) wakeError = await wake(true).catch((error) => String(error));
    else await wake(true);
    const after = await readCalls();
    now += fiveMinutes;
    coldWake();
    const afterCold = await readCalls();
    now += fiveMinutes;
    coldWake();
    console.log(JSON.stringify({ before, after, afterCold, seedError, wakeError }));
  }
} else if (["committed-cold", "committed-overlap"].includes(scenario)) {
  if (process.env.FIXTURE_PHASE !== "later") {
    const before = await reportUsingLedger(config, failure, undefined, ledger);
    console.log(JSON.stringify({ before }));
  } else {
    await wakeReports();
    console.log(JSON.stringify({ records: await ledger.readDays() }));
  }
} else if (scenario === "legacy-delay") {
  const original = await append(historicalOmission(failure));
  const [saved] = pendingReports([original]);
  now += 25 * 60 * 60_000;
  await wakeReports(true);
  console.log(JSON.stringify({ before: original, saved, after: (await ledger.readDays()).at(-1) }));
} else if (scenario.startsWith("legacy-")) {
  const owner = config.owner.github;
  const destination = config.report_to;
  const log = [];
  for (const suffix of ["matched", "ambiguous", "foreign", "confirmed"]) {
    const original = { ...failure, key: suffix, item: failure.item + "-" + suffix, session: process.env.OMP_SESSION_ID };
    const omitted = await append({ ...historicalOmission(original), message: undefined });
    if (suffix === "ambiguous") {
      for (const message of ["private ambiguous one", "private ambiguous two"]) {
        log.push(JSON.stringify({ type: "report", owner, destination, failure: { ...original, message } }));
      }
    } else {
      log.push(JSON.stringify({
        type: "report", owner: suffix === "foreign" ? "different-owner" : owner,
        destination, failure: { ...original, message: suffix + " original diagnostic" },
      }));
    }
    if (suffix === "confirmed") {
      await append({
        ...omitted, id: undefined, type: "report", report_retry_of: omitted.id, owner_delivered: true,
        owner_receipt: "earlier-receipt", delivery_pending: [], delivery_omitted: false,
      });
    }
  }
  if (scenario === "legacy-damaged") log.splice(1, 0, "PRIVATE_MALFORMED_REPORT_LINE");
  await mkdir(stateDir, { recursive: true, mode: 0o700 });
  const logPath = join(stateDir, "reports.jsonl");
  await Bun.write(logPath, log.join("\\n") + "\\n");
  await wakeReports(true);
  await wakeReports(true);
  console.log(JSON.stringify({ records: await ledger.readDays(), log: await Bun.file(logPath).text() }));
} else if (scenario === "crlf-new") {
  const before = await reportUsingLedger(config, { ...failure, message: ${JSON.stringify(carriageReturnText)} }, undefined, ledger);
  console.log(JSON.stringify({ before }));
} else if (scenario === "crlf-older") {
  const key = "fixture-old-carriage-return";
  const body = ${JSON.stringify(carriageReturnText)};
  await mkdir(stateDir, { recursive: true, mode: 0o700 });
  const saved = {
    type: "dispatch_create_attempt", origin: process.env.DISPATCH_URL, path: ${JSON.stringify(comments)}, key,
    session: process.env.OMP_SESSION_ID, body: { body: body + "\\n\\n<!-- owner-proxy-report:" + key + " -->" },
  };
  await Bun.write(join(stateDir, "reports.jsonl.dispatch-creates.jsonl"), JSON.stringify(saved) + "\\n");
  const delivery = { channel: "comment", issue: config.report_to, key, body };
  const captured = async () => sendFailure(delivery).catch((error) => ({ name: error.name, message: error.message }));
  const before = await captured();
  process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
  process.env.FIXTURE_PHASE = "later";
  const after = await captured();
  now += 23 * 60 * 60_000;
  process.env.FIXTURE_PHASE = "wrong-target";
  const wrongTarget = await captured();
  process.env.FIXTURE_PHASE = "later";
  const expired = await captured();
  console.log(JSON.stringify({ before, after, expired, wrongTarget }));
} else if (scenario === "typed-refusal") {
  const before = await deliverFailure(config, failure, undefined, sendFailure);
  process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
  now += fiveMinutes;
  await wakeReports();
  now += 23 * 60 * 60_000;
  await wakeReports();
  console.log(JSON.stringify({ before, records: await ledger.readDays() }));
} else if (scenario.startsWith("unreadable-attempt-")) {
  const path = ${JSON.stringify(comments)};
  const entry = {
    origin: process.env.DISPATCH_URL, path, key: "unrelated-fixture-key",
    type: scenario.endsWith("type") ? "dispatch_create_unreadable" : "dispatch_create_started",
    at: now,
  };
  if (scenario.endsWith("identity")) delete entry.path;
  await mkdir(stateDir, { recursive: true, mode: 0o700 });
  await Bun.write(join(stateDir, "reports.jsonl.dispatch-creates.jsonl"), JSON.stringify(entry) + "\\n");
  const delivery = { channel: "comment", issue: config.report_to, key: "fixture-other-key", body: failure.message };
  const before = await sendFailure(delivery).catch((error) => ({ message: error.message }));
  console.log(JSON.stringify({ before }));
} else if (scenario.startsWith("recover-")) {
  const doc = scenario.startsWith("recover-doc-");
  const caseName = scenario.replace(/^recover-(doc|day)-/, "");
  const day = process.env.FIXTURE_DAY ?? at.slice(0, 10);
  process.env.FIXTURE_HEADING = "# Owner proxy record " + day + "\\n";
  const projectLedger = openLedger("dispatch://FIXTURE");
  const dayReports = wakeDayReports(config, "dispatch://FIXTURE", projectLedger);
  const attempt = async () => {
    if (doc) return await deliverReportDocument(config, ${JSON.stringify(issue)}, ${JSON.stringify(fullList)}, "full-list-notice", at) ?? null;
    const backend = dispatchBackend("dispatch://FIXTURE");
    if (caseName === "non404" && process.env.FIXTURE_PHASE !== "first") await dayReports.recover();
    const result = await backend.insert({ markdown: "", token: "" }, day, "proxy", "fixture row")
      .catch((error) => ({ name: error.name, message: error.message }));
    if (caseName !== "non404" && result.name === "DispatchLedgerCreateUnknown") await dayReports.recover();
    return result;
  };
  if (process.env.FIXTURE_PHASE === "cold") {
    console.log(JSON.stringify(await attempt()));
  } else {
    process.env.FIXTURE_PHASE = caseName === "refused" ? "refuse" :
      caseName === "missing-receipt" ? "commit-no-receipt" : "first";
    const before = await attempt();
    process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
    const retained = caseName === "non404";
    now += (retained ? 1 : 25) * 60 * 60_000;
    process.env.FIXTURE_PHASE = caseName === "replacement-loss" ? "drop-replacement" : caseName;
    const after = await attempt();
    const restart = Bun.spawnSync([process.execPath, "--no-env-file", join(process.env.FIXTURE_DIR, "probe.ts")], {
      env: { ...process.env, FIXTURE_CLOCK: String(now + fiveMinutes), FIXTURE_DAY: day,
        FIXTURE_RECOVERY_PHASE: caseName === "replacement-loss" ? "recovered" : process.env.FIXTURE_PHASE,
        FIXTURE_PHASE: "cold",
        OMP_SESSION_ID: ${JSON.stringify(first)},
      },
    });
    if (restart.exitCode !== 0) throw Error(restart.stderr.toString());
    const recovered = JSON.parse(restart.stdout.toString());
    const unknown = Bun.file(runReportPath() + ".unknown-creates.jsonl");
    const reportJournal = await unknown.exists() ? (await unknown.text()).trimEnd().split("\\n").map(JSON.parse) : [];
    console.log(JSON.stringify({ before, after, recovered, reportJournal }));
  }
} else if (scenario.startsWith("artifact")) {
  const backend = dispatchBackend("dispatch://FIXTURE");
  const day = at.slice(0, 10);
  const snapshot = await backend.read(day);
  const before = await backend.insert(snapshot, day, "proxy", "fixture row");
  process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
  process.env.FIXTURE_PHASE = "later";
  const after = await backend.insert(snapshot, day, "proxy", "fixture row")
    .catch((error) => ({ name: error.name }));
  const createJournal = (await Bun.file(runReportPath() + ".dispatch-creates.jsonl").text())
    .trimEnd().split("\\n").map(JSON.parse);
  now += 23 * 60 * 60_000;
  const expired = scenario === "artifact-wrong-author"
    ? undefined
    : await backend.insert(snapshot, day, "proxy", "fixture row");
  console.log(JSON.stringify({ day, before, after, expired, createJournal }));
} else if (scenario === "batch-seed") {
  const rows = [];
  for (const index of [1, 2, 3, 4]) {
    rows.push(await append(historicalOmission({
      ...failure, item: failure.item + "-" + index, key: "unique-failure-" + index,
    })));
  }
  console.log(JSON.stringify(rows));
} else if (scenario === "overlap") {
  const receipt = await reportUsingLedger(config, failure, undefined, ledger);
  const delivered = (await ledger.readDays()).find((row) =>
    row.delivery_key === receipt.deliveryKey && row.owner_receipt === "receipt-1"
  );
  if (!delivered) throw new Error("Expected a confirmed report before appending the omission");
  now = Math.max(now, Date.parse(delivered.at));
  await append({ ...historicalOmission(failure), delivery_key: receipt.deliveryKey });
  const records = await ledger.readDays();
  await wakeReports(true);
  console.log(JSON.stringify({
    before: records,
    after: [...pendingReports(records)],
    reversed: [...pendingReports([...records].reverse())],
  }));
} else if (scenario.startsWith("zero-")) {
  const spawn = Bun.spawn;
  Bun.spawn = (...args) => {
    const command = Array.isArray(args[0]) ? args[0] : args[0].cmd;
    if (command[0] === "dispatch" && command.includes(${JSON.stringify(comments)}) && command.includes("POST")) {
      throw Error("Fixture stops after beforeSpawn and before a process can send the POST");
    }
    return Reflect.apply(spawn, Bun, args);
  };
  let before;
  try {
    before = await reportUsingLedger(config, failure, undefined, ledger);
  } finally {
    Bun.spawn = spawn;
  }
  const stateDir = join(process.env.XDG_STATE_HOME, "legion", "owner-proxy");
  const journal = await Bun.file(join(stateDir, "reports.jsonl.dispatch-creates.jsonl")).text();
  const entries = journal.trimEnd().split("\\n").map(JSON.parse);
  const original = entries.find(({ type }) => type === "dispatch_create_attempt");
  if (!entries.some(({ type, key }) => type === "dispatch_create_started" && key === original.key)) {
    throw Error("The fixture cut did not leave a beforeSpawn checkpoint");
  }
  const requests = Bun.file(join(process.env.FIXTURE_DIR, "requests.jsonl"));
  const preSend = await requests.exists() ? (await requests.text()).trimEnd().split("\\n").map(JSON.parse) : [];
  const firstPosts = preSend.filter(({ method }) => method === "POST").length;
  const session = ${JSON.stringify(second)};
  process.env.OMP_SESSION_ID = session;
  process.env.FIXTURE_PHASE = scenario === "zero-notice-cut" ? "notice-lost" : "later";
  if (scenario !== "zero-within") now += 24 * 60 * 60_000 + 60_000;
  if (scenario.startsWith("zero-planted-")) {
    await Bun.write(join(process.env.FIXTURE_DIR, "planted.json"), JSON.stringify({
      id: "planted-receipt",
      issue_key: "FIXTURE-9",
      artifact_id: null,
      body: original.body.body,
      actor: { kind: "session", id: original.session },
      author: {
        kind: "session",
        id: scenario === "zero-planted-exact" ? original.session : session,
        proven: true,
      },
    }));
  }
  const wake = async () => retryWakeReports(new WakeState({
    now: new Date(now),
    records: await ledger.readDays(),
    sources: [],
    config,
    alwaysAsk: [],
    append: (fields) => ledger.append(newEntry({ ...fields, at: new Date(++now).toISOString(), session, actor: session })),
    report: (failure, previous) => deliverFailure(config, failure, undefined, sendFailure, previous),
  }));
  await wake();
  let recoveryPid;
  if (scenario === "zero-notice-cut") {
    const restart = Bun.spawnSync([process.execPath, "--no-env-file", join(process.env.FIXTURE_DIR, "probe.ts")], {
      env: { ...process.env, FIXTURE_PHASE: "notice-recovery", FIXTURE_CLOCK: String(now) },
    });
    if (restart.exitCode !== 0) throw Error(restart.stderr.toString());
    recoveryPid = JSON.parse(restart.stdout.toString()).pid;
  } else {
    await wake();
  }
  const records = await ledger.readDays();
  const noticeJournal = scenario === "zero-notice-cut"
    ? (await Bun.file(runReportPath() + ".unknown-creates.jsonl").text()).trimEnd().split("\\n").map(JSON.parse)
    : undefined;
  console.log(JSON.stringify({
    before, records, firstPosts, originalKey: original.key, noticeJournal,
    ...(recoveryPid && { initialPid: process.pid, recoveryPid }),
  }));
} else if (scenario.startsWith("batch-") || scenario.startsWith("ordinary-")) {
  if (scenario === "ordinary-cutover") config.report_to = "dispatch://OTHER-9";
  const session = process.env.OMP_SESSION_ID;
  const state = new WakeState({
    now: new Date(now),
    records: await ledger.readDays(),
    sources: [],
    config,
    alwaysAsk: [],
    append: (fields) => ledger.append(newEntry({ ...fields, session, actor: session })),
    async report(failure, previous) {
      const attempt = await deliverFailure(config, failure, undefined, sendFailure, previous);
      if (scenario === "batch-cut" || scenario === "ordinary-cut") process.exit(92);
      return attempt;
    },
  });
  if (scenario === "ordinary-cut") await sendWakeReport(state, failure);
  else if (scenario.startsWith("batch-")) await runReportWake(state);
  else await retryWakeReports(state);
  console.log(JSON.stringify({ pending: [...pendingReports(await ledger.readDays())], records: await ledger.readDays() }));
} else if (scenario === "expired-reservation") {
  const delivery = { channel: "comment", issue: config.report_to, key: "replacement-budget", body: "fixture original" };
  const reservations = [];
  const attempt = async (label, allow) => sendFailure(delivery, () => {
    reservations.push(label);
    return allow;
  }).catch((error) => ({ name: error.name, message: error.message }));
  const before = await attempt("first original", true);
  now += 25 * 60 * 60_000;
  process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
  const denied = await attempt("new replacement", false);
  const deniedAgain = await attempt("saved unstarted replacement", false);
  const after = await attempt("first replacement POST", true);
  process.env.OMP_SESSION_ID = ${JSON.stringify(first)};
  const recovered = await attempt("started replacement replay", false);
  console.log(JSON.stringify({ before, after, recovered, denied, deniedAgain, reservations }));
} else {
  const before = await reportUsingLedger(config, failure, undefined, ledger);
  const [saved] = pendingReports(await ledger.readDays());
  process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
  process.env.FIXTURE_PHASE = "later";
  if (scenario.startsWith("expired")) {
    now += scenario === "expired-margin" ? 23 * 60 * 60_000 : 24 * 60 * 60_000 + 60_000;
  }
  if (scenario.startsWith("comment")) {
    saved.failure.message = "A later wake rendered a different description.";
    config.report_to = "dispatch://OTHER-9";
    config.owner.email = "replacement@example.com";
  }
  const after = saved && await reportUsingLedger(config, saved.failure, undefined, ledger, saved.previous, saved.retryOf);
  if (scenario.startsWith("typed-commit-")) {
    const original = [...pendingReports(await ledger.readDays())].find(({ failure }) => failure.type === "missed_event");
    process.env.FIXTURE_PHASE = "confirmed";
    const recovered = original && await reportUsingLedger(
      config, original.failure, undefined, ledger, original.previous, original.retryOf
    );
    const readRows = async (path) => {
      const file = Bun.file(path);
      return await file.exists() ? (await file.text()).trim().split("\\n").filter(Boolean).map(JSON.parse) : [];
    };
    const createJournal = await readRows(runReportPath() + ".dispatch-creates.jsonl");
    const reportJournal = await readRows(runReportPath());
    console.log(JSON.stringify({ before, after, recovered, createJournal, reportJournal }));
  } else if (scenario === "expired-resend-loss" || scenario === "expired-incomplete") {
    const [pending] = pendingReports(await ledger.readDays());
    process.env.OMP_SESSION_ID = ${JSON.stringify(first)};
    const recovered = pending && await reportUsingLedger(
      config, pending.failure, undefined, ledger, pending.previous, pending.retryOf
    );
    console.log(JSON.stringify({ before, after, recovered }));
  } else {
    console.log(JSON.stringify({ before, after, saved }));
  }
}
`;

interface DispatchRequest {
  method: string;
  path: string;
  key?: string;
  id?: string;
  replay?: boolean;
  beforeAdmission?: boolean;
  ordinaryWriteObserved?: boolean;
  body?: { actor?: { kind: string; id: string }; body?: string; content?: string; name?: string };
}

function fixture(dir: string, scenario: string) {
  writeFileSync(join(dir, "dispatch.ts"), dispatchFixture);
  writeFileSync(join(dir, "probe.ts"), probe);
  writeFileSync(
    join(dir, "dispatch"),
    '#!/bin/sh\nexec "$FIXTURE_BUN" "$FIXTURE_DIR/dispatch.ts" "$@"\n',
    { mode: 0o700 }
  );
  return {
    env: {
      ...attestDispatchFixture(dir, "http://127.0.0.1:32579"),
      ...bunCacheOff,
      FIXTURE_DISPATCH_IN_PROCESS: "1",
      FIXTURE_DIR: dir,
      FIXTURE_BUN: process.execPath,
      FIXTURE_CASE: scenario,
      PATH: `${dir}:${process.env.PATH}`,
      XDG_STATE_HOME: join(dir, "state"),
      OMP_SESSION_ID: first,
    },
    requests(): DispatchRequest[] {
      const path = join(dir, "requests.jsonl");
      return existsSync(path)
        ? readFileSync(path, "utf8")
            .trimEnd()
            .split("\n")
            .map((line) => JSON.parse(line))
        : [];
    },
  };
}

function run(scenario: string) {
  const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-failure-create-"));
  try {
    const { env, requests } = fixture(dir, scenario);
    const result = Bun.spawnSync([process.execPath, "--no-env-file", join(dir, "probe.ts")], {
      env,
    });
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    return { ...JSON.parse(result.stdout.toString()), requests: requests() } as {
      before: unknown;
      after?: unknown;
      reversed?: unknown;
      expired?: unknown;
      log?: string;
      wrongTarget?: unknown;
      saved?: unknown;
      records?: unknown[];
      firstPosts?: number;
      originalKey?: string;
      initialPid?: number;
      recoveryPid?: number;
      day?: string;
      requests: DispatchRequest[];
      afterCold?: DispatchRequest[];
      seedError?: string;
      wakeError?: string;
      recovered?: unknown;
      createJournal?: Record<string, unknown>[];
      reportJournal?: Record<string, unknown>[];
      noticeJournal?: Record<string, unknown>[];
    };
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

function expectSingleCreateAcrossRetry(posts: DispatchRequest[]) {
  expect(posts).toHaveLength(2);
  expect(posts[0]?.key).toBeTruthy();
  expect(posts[1]).toMatchObject({ key: posts[0]?.key, id: "receipt-1", replay: true });
  expect(posts[1]?.body).toEqual(posts[0]?.body);
  expect(posts[0]?.body?.actor).toEqual({ kind: "session", id: first });
}

test.each(["comment", "comment-replay", "comment-unreadable"] as const)(
  "a new session handles the receipt read before replaying the saved failure comment (%s)",
  (scenario) => {
    const { before, after, requests } = run(scenario);
    expect(before).toMatchObject({ ownerDelivered: false, pending: ["owner"] });
    const calls = requests.map(({ method, path }) => [method, path]);
    expect(calls.slice(0, 3)).toEqual([
      ["POST", comments],
      ["GET", comments],
      ["GET", comments],
    ]);
    expect(requests[0]).toMatchObject({
      method: "POST",
      key: expect.stringMatching(/^owner-proxy:[a-f0-9]{64}$/),
      id: "receipt-1",
      body: {
        actor: { kind: "session", id: first },
        body: expect.stringContaining("The fixture item missed its event."),
      },
    });
    const posts = requests.filter(({ method }) => method === "POST");
    if (scenario === "comment-replay") {
      expect(calls.slice(3)).toEqual([["POST", comments]]);
      expectSingleCreateAcrossRetry(posts);
    } else if (scenario === "comment-unreadable") {
      expect(posts).toHaveLength(2);
      expect(calls.slice(3)).toEqual([["POST", nextComments]]);
      expect(posts[1]?.body).toMatchObject({
        actor: { kind: "session", id: second },
        body: expect.stringContaining(
          `could not confirm a Dispatch create for ${issue} for ${item}`
        ),
      });
      expect(posts[1]?.key).not.toBe(posts[0]?.key);
    } else {
      expect(posts).toHaveLength(1);
      expect(calls).toHaveLength(3);
    }
    expect(after).toMatchObject(
      scenario === "comment-unreadable"
        ? { ownerDelivered: false, ownerUnknown: true, pending: ["owner"] }
        : { ownerDelivered: true, ownerReceipt: "receipt-1", pending: [] }
    );
  }
);

test.each(["doc", "day"])(
  "a complete document read after retention replaces a lost %s key across a restart",
  (kind) => {
    const path = kind === "doc" ? reportArtifacts : artifacts;
    const { after, recovered, requests } = run(`recover-${kind}-replacement-loss`);
    const posts = requests.filter((row) => row.method === "POST" && row.path === path);
    expect(posts).toHaveLength(3);
    const [original, replacement, retry] = posts;
    if (!replacement) throw new Error("No replacement POST was sent");
    expect(original).toMatchObject({ beforeAdmission: true, key: expect.any(String) });
    expect(replacement).toMatchObject({
      beforeAdmission: true,
      key: expect.any(String),
      body: { content: original?.body?.content, name: original?.body?.name },
    });
    expect(replacement?.key).not.toBe(original?.key);
    expect(retry).toMatchObject({ key: replacement?.key, body: replacement?.body });
    expect(requests[requests.indexOf(replacement) - 1]).toMatchObject({
      method: "GET",
      path: expect.stringContaining(`${path}/`),
    });
    if (kind === "doc") {
      expect(after).toMatchObject({ pending: ["owner"] });
      expect(recovered).toBeNull();
    } else {
      expect(after).toMatchObject({ status: "ambiguous" });
      expect(recovered).toEqual({ status: "stale" });
    }
  }
);

test.each([
  ["doc", "non404"],
  ["day", "non404"],
  ["doc", "late-status"],
  ["day", "late-status"],
  ["doc", "route-missing"],
  ["day", "route-missing"],
  ["doc", "deleted"],
  ["day", "deleted"],
  ["doc", "missing-version"],
  ["day", "missing-version"],
])("an incomplete %s receipt records one unknown notice across restart (%s)", (kind, scenario) => {
  const { after, recovered, requests, reportJournal } = run(`recover-${kind}-${scenario}`);
  const path = kind === "doc" ? reportArtifacts : artifacts;
  expect(requests.filter((row) => row.method === "POST" && row.path === path)).toHaveLength(1);
  for (const result of [after, recovered]) {
    expect(result).toMatchObject(
      kind === "doc" ? { pending: ["owner"] } : { name: "DispatchLedgerCreateUnknown" }
    );
  }
  const notices = requests.filter((row) => row.method === "POST" && row.path === comments);
  expect(notices).toHaveLength(1);
  expect(notices[0]?.body?.body).toContain("could not confirm");
  expect(reportJournal?.filter(({ type }) => type === "unknown_dispatch_create")).toHaveLength(1);
});

test.each(["doc", "day"])("a definite %s create refusal stays terminal after retention", (kind) => {
  const { after, recovered, requests, reportJournal } = run(`recover-${kind}-refused`);
  expect(requests.filter(({ method }) => method === "POST")).toHaveLength(1);
  expect(reportJournal).toEqual([]);
  for (const result of [after, recovered]) {
    expect(result).toMatchObject(
      kind === "doc"
        ? { refusalCode: "FORBIDDEN", pending: [] }
        : { name: "DispatchCreateRefused", message: expect.stringContaining("FORBIDDEN") }
    );
  }
});

test.each(["doc", "day"])(
  "a committed %s waits for its first-version receipt without resending",
  (kind) => {
    const { before, after, recovered, requests, reportJournal } = run(
      `recover-${kind}-missing-receipt`
    );
    const path = kind === "doc" ? reportArtifacts : artifacts;
    expect(requests.filter((row) => row.method === "POST" && row.path === path)).toHaveLength(1);
    expect(before).toMatchObject(
      kind === "doc" ? { pending: ["owner"] } : { name: "DispatchLedgerCreateUnknown" }
    );
    for (const result of [after, recovered]) {
      if (kind === "doc") expect(result).toBeNull();
      else expect(result).toEqual({ status: "stale" });
    }
    expect(reportJournal?.filter(({ type }) => type === "unknown_dispatch_create")).toMatchObject([
      { original: { committed: true } },
    ]);
  }
);

test.each(["created", "replayed"] as const)(
  "a typed %s with the wrong author records the commit before read-back",
  (status) => {
    const { before, after, recovered, requests, createJournal, reportJournal } = run(
      `typed-commit-${status}`
    );
    const posts = requests.filter(({ method }) => method === "POST");
    const original = posts.filter(({ body }) =>
      body?.body?.startsWith("Owner proxy reported missed_event ")
    );
    expect(original).toHaveLength(status === "created" ? 1 : 2);
    expect(original[0]?.key).toBeTruthy();
    if (status === "replayed") expectSingleCreateAcrossRetry(original);
    expect(status === "created" ? before : after).toMatchObject({
      ownerDelivered: false,
      ownerUnknown: true,
      pending: ["owner"],
    });
    expect(after).toMatchObject({ ownerDelivered: false, ownerUnknown: true, pending: ["owner"] });
    expect(recovered).toMatchObject({
      ownerDelivered: true,
      ownerReceipt: "receipt-1",
      pending: [],
    });
    expect(
      createJournal?.filter(
        (row) => row.type === "dispatch_create_committed" && row.key === original[0]?.key
      )
    ).toHaveLength(1);
    expect(reportJournal?.filter(({ state }) => state === "committed_unattributed")).toMatchObject([
      {
        type: "report",
        failure_type: "dispatch_committed_unattributed",
        failure_key: original[0]?.key,
        failure_item: item,
      },
    ]);
    const notices = posts.filter(({ body }) =>
      body?.body?.startsWith(`Dispatch committed the create for ${issue} for ${item}`)
    );
    expect(notices).toHaveLength(1);
    expect(posts).toHaveLength(original.length + 1);
    expect(notices[0]).toMatchObject({ path: comments, key: expect.any(String) });
    expect(notices[0]?.key).not.toBe(original[0]?.key);
  }
);

test("a project-day create replays its pinned request and stops posting at expiry", () => {
  const { day, before, after, expired, requests } = run("artifact");
  const read = `/api/v1/projects/FIXTURE/artifacts/owner-proxy-record-${day}-md`;
  expect(before).toMatchObject({ status: "ambiguous" });
  expect(after).toEqual({ status: "stale" });
  expectSingleCreateAcrossRetry(requests.filter(({ method }) => method === "POST"));
  const replay = requests.findIndex(({ replay }) => replay);
  expect(requests[replay - 1]).toEqual({ method: "GET", path: read });
  expect(requests.find(({ method }) => method === "POST")?.body).toMatchObject({
    name: `owner-proxy-record-${day}.md`,
    content: `# Owner proxy record ${day}\n`,
  });
  expect(expired).toEqual({ status: "stale" });
});

test.each(["confirmed", "wrong-author"] as const)(
  "a project-day restart checks the first version before confirming the create (%s)",
  (scenario) => {
    const { day, before, after, requests, createJournal } = run(`artifact-${scenario}`);
    expect(before).toMatchObject({ status: "ambiguous" });
    expect(after).toEqual(
      scenario === "confirmed" ? { status: "stale" } : { name: "DispatchLedgerCreateUnknown" }
    );
    const posts = requests.filter(({ method }) => method === "POST");
    expect(posts).toMatchObject([
      {
        path: artifacts,
        key: expect.stringMatching(/^owner-proxy:[a-f0-9]{64}$/),
        id: "receipt-1",
        body: {
          name: `owner-proxy-record-${day}.md`,
          content: `# Owner proxy record ${day}\n`,
          actor: { kind: "session", id: first },
        },
      },
    ]);
    expect(requests).toContainEqual({
      method: "GET",
      path: "/api/v1/artifacts/receipt-1/versions/1",
    });
    expect(createJournal?.filter(({ type }) => type === "dispatch_create_confirmed")).toEqual(
      scenario === "confirmed" ? [expect.objectContaining({ key: posts[0]?.key })] : []
    );
  }
);

test("an expired failure comment joins the existing receipt without a new POST", () => {
  const { after, requests } = run("expired-present");
  expect(requests.filter(({ method }) => method === "POST")).toHaveLength(1);
  expect(requests).toContainEqual({ method: "GET", path: comments });
  expect(after).toMatchObject({ ownerDelivered: true, ownerReceipt: "receipt-1", pending: [] });
});

test("a saved unstarted comment replacement still reserves budget before its first POST", () => {
  const result = run("expired-reservation");
  expect(result).toMatchObject({
    denied: { message: expect.stringContaining("queued for a later wake") },
    deniedAgain: { message: expect.stringContaining("queued for a later wake") },
    reservations: ["new replacement", "saved unstarted replacement", "first replacement POST"],
    recovered: "receipt-3",
  });
  const posts = result.requests.filter(({ method }) => method === "POST");
  expect(posts).toHaveLength(3);
  expect(posts[1]?.key).not.toBe(posts[0]?.key);
  expect(posts[2]).toMatchObject({ key: posts[1]?.key, body: posts[1]?.body });
});

test("a complete empty read after comment key expiry resends the saved body with a fresh key", () => {
  const { after, requests } = run("expired-missing");
  const posts = requests.filter(({ method }) => method === "POST");
  expect(posts).toHaveLength(2);
  const [original, resend] = posts;
  expect(original).toMatchObject({ beforeAdmission: true, key: expect.any(String) });
  expect(resend).toMatchObject({ path: comments, key: expect.any(String), id: "receipt-2" });
  expect(resend?.key).not.toBe(original?.key);
  expect(resend?.body?.body).toBe(original?.body?.body);
  expect(
    requests.slice(
      1,
      requests.findLastIndex(({ method }) => method === "POST")
    )
  ).toContainEqual({
    method: "GET",
    path: comments,
  });
  expect(after).toMatchObject({
    deliveryKey: original?.key,
    ownerDelivered: true,
    ownerReceipt: "receipt-2",
    pending: [],
  });
});

test("a failed replacement transmission reuses its new key on another wake", () => {
  const { after, recovered, requests } = run("expired-resend-loss");
  const posts = requests.filter(({ method }) => method === "POST");
  expect(posts).toMatchObject([
    { beforeAdmission: true, key: expect.any(String) },
    { beforeAdmission: true, key: expect.any(String) },
    { key: posts[1]?.key, body: posts[1]?.body, id: "receipt-3" },
  ]);
  expect(posts[1]?.key).not.toBe(posts[0]?.key);
  expect(posts[1]?.body?.body).toBe(posts[0]?.body?.body);
  expect(after).toMatchObject({ ownerDelivered: false, pending: ["owner"] });
  expect(recovered).toMatchObject({
    deliveryKey: posts[0]?.key,
    ownerDelivered: true,
    ownerReceipt: "receipt-3",
    pending: [],
  });
});

test("a complete absence during the replay margin keeps the report pending", () => {
  const { after, requests } = run("expired-margin");
  expect(requests.filter(({ method }) => method === "POST")).toHaveLength(1);
  expect(requests).toContainEqual({ method: "GET", path: comments });
  expect(after).toMatchObject({ ownerDelivered: false, pending: ["owner"] });
  expect(after).not.toHaveProperty("ownerUnknown");
});

test("an incomplete read after comment key expiry posts one uncertainty notice", () => {
  const { after, recovered, requests } = run("expired-incomplete");
  const posts = requests.filter(({ method }) => method === "POST");
  expect(posts).toHaveLength(2);
  expect(posts[0]).toMatchObject({ beforeAdmission: true, key: expect.any(String) });
  expect(posts[1]?.key).not.toBe(posts[0]?.key);
  expect(posts[1]?.body?.body).toContain("could not confirm");
  expect(after).toMatchObject({ ownerDelivered: false, ownerUnknown: true, pending: ["owner"] });
  expect(recovered).toMatchObject({
    ownerDelivered: false,
    ownerUnknown: true,
    pending: ["owner"],
  });
});

test.each([undefined, "FIXTURE"])(
  "startup requires report_to when report_project is %s",
  (project) => {
    const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-failure-start-"));
    try {
      const { env } = fixture(dir, "startup");
      const config = join(dir, "config.yaml");
      const ledger = join(dir, "ledger.md");
      writeFileSync(
        config,
        JSON.stringify({
          owner: { email: "owner@example.com", github: "example-owner" },
          model: "example-model",
          ledger,
          report_project: project,
          kinds: {
            approvals: "off",
            questions: "off",
            code_owner_reviews: "off",
            deployments: "off",
          },
        })
      );
      const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
        .pathname;
      const result = Bun.spawnSync([process.execPath, cli, "start", "--config", config], { env });
      expect(result.exitCode).not.toBe(0);
      expect(JSON.parse(result.stdout.toString())).toMatchObject({
        error: expect.stringMatching(/report_to/),
      });
      expect(existsSync(ledger)).toBe(false);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
);

test("a historical omitted report keeps its item and begins replay at its first admission", () => {
  const { before, saved, after, requests } = run("legacy-delay");
  expect(before).toMatchObject({ delivery_omitted: true, owner_delivered: false });
  expect(saved).toMatchObject({ failure: { item, message: "The fixture item missed its event." } });
  const posts = requests.filter(({ method }) => method === "POST");
  expect(posts).toHaveLength(1);
  expect(posts[0]?.body?.body).toContain(item);
  expect(after).toMatchObject({
    owner_delivered: true,
    owner_receipt: "receipt-1",
    delivery_pending: [],
  });
});

test.each(["committed", "in-flight"])(
  "a %s outcome keeps the original key and requires a receipt",
  (scenario) => {
    const { after, requests } = run(scenario);
    expectSingleCreateAcrossRetry(requests.filter(({ method }) => method === "POST"));
    expect(after).toMatchObject(
      scenario === "committed"
        ? { ownerDelivered: true, ownerReceipt: "receipt-1", pending: [] }
        : { ownerDelivered: false, pending: ["owner"] }
    );
  }
);

test("a committed comment with a failed receipt read stays read-only across a cold retry", () => {
  const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-committed-cold-"));
  try {
    const { env, requests } = fixture(dir, "committed-cold");
    const command = [process.execPath, "--no-env-file", join(dir, "probe.ts")];
    const time = Math.floor(Date.now() / (5 * 60_000)) * 5 * 60_000 + 1000;
    const invoke = (phase: "first" | "later", session: string, clock: number) => {
      const result = Bun.spawnSync(command, {
        env: { ...env, FIXTURE_PHASE: phase, OMP_SESSION_ID: session, FIXTURE_CLOCK: `${clock}` },
      });
      expect(result.exitCode, result.stderr.toString()).toBe(0);
      return JSON.parse(result.stdout.toString());
    };
    const { before } = invoke("first", first, time);
    expect(before).toMatchObject({ ownerDelivered: false, pending: ["owner"] });
    const original = requests();
    expect(original.map(({ method }) => method)).toEqual(["POST", "GET", "POST"]);
    expect(original[2]?.key).not.toBe(original[0]?.key);
    expect(original[2]?.body?.body).toContain("Dispatch committed the create");
    const { records } = invoke("later", second, time + 5 * 60_000);
    expect(requests()).toEqual([...original, { method: "GET", path: comments }]);
    expect(records.at(-1)).toMatchObject({ owner_delivered: true, owner_receipt: "receipt-1" });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test.each(["ordinary", "flush", "migrated"] as const)(
  "an uncertainty diagnostic retry preserves the report ceiling (%s)",
  (phase) => {
    const result = run(`uncertainty-budget-${phase}`);
    expect(result.seedError).toContain("gateway lost the diagnostic before Dispatch received it");
    const before = result.before as DispatchRequest[];
    expect(before.map(({ method, path }) => [method, path])).toEqual([
      ["POST", comments],
      ["GET", comments],
    ]);
    const [seed] = before;
    expect(seed?.beforeAdmission).toBe(true);
    expect(seed?.key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
    expect(seed?.body?.body).toContain(
      phase === "migrated"
        ? "Owner proxy reported missed_event"
        : "Dispatch committed the create for "
    );
    const firstWake = (result.after as DispatchRequest[]).slice(before.length);
    const secondWake = result.afterCold?.slice((result.after as DispatchRequest[]).length);
    const firstCreates = firstWake.filter(({ method }) => method === "POST");
    const secondCreates = secondWake?.filter(({ method }) => method === "POST");
    const newNotice = firstCreates[phase === "flush" ? 0 : 1];
    expect(newNotice?.key).not.toBe(seed?.key);
    if (phase !== "flush") {
      expect(newNotice?.body?.body).toContain("The second competing cause was due.");
    }
    const retry = {
      path: comments,
      key: seed?.key,
      body: seed?.body,
      replay: false,
      ordinaryWriteObserved: true,
    };
    const competing = {
      path: nextComments,
      key: expect.any(String),
      body: { body: expect.stringContaining("The competing cause was due.") },
      replay: false,
      ordinaryWriteObserved: true,
    };
    expect({ firstCreates, secondCreates }).toMatchObject(
      phase === "flush"
        ? { firstCreates: [competing], secondCreates: [retry] }
        : { firstCreates: [retry, competing], secondCreates: [] }
    );
    expect(result.requests.filter(({ method }) => method === "POST")).toHaveLength(3);
  }
);

test("a migrated commit discovered during flush waits for the next wake", () => {
  const result = run("uncertainty-budget-migrated-spare");
  const before = result.before as DispatchRequest[];
  const after = result.after as DispatchRequest[];
  const firstWake = after.slice(before.length).filter(({ method }) => method === "POST");
  const coldWake = result.afterCold?.slice(after.length).filter(({ method }) => method === "POST");
  expect(before.map(({ method, path }) => [method, path])).toEqual([
    ["POST", comments],
    ["GET", comments],
  ]);
  expect(before[0]?.beforeAdmission).toBe(true);
  expect(firstWake).toMatchObject([
    { path: comments, key: before[0]?.key, body: before[0]?.body, ordinaryWriteObserved: true },
    {
      path: nextComments,
      ordinaryWriteObserved: true,
      body: { body: expect.stringContaining("The competing cause was due.") },
    },
  ]);
  expect(coldWake).toMatchObject([
    {
      path: nextComments,
      ordinaryWriteObserved: true,
      body: { body: expect.stringContaining("Dispatch committed the create for ") },
    },
  ]);
  expect(coldWake?.[0]?.key).not.toBe(before[0]?.key);
  expect(result.requests.filter(({ method }) => method === "POST")).toHaveLength(4);
});

test("a migrated replay receipt append failure leaves an independent notice deliverable", () => {
  const result = run("uncertainty-budget-migrated-append-error");
  const before = result.before as DispatchRequest[];
  const after = result.after as DispatchRequest[];
  expect(result.wakeError).toContain("The migrated receipt ledger append failed");
  expect(after.slice(before.length).filter(({ method }) => method === "POST")).toMatchObject([
    { path: comments, key: before[0]?.key, body: before[0]?.body, ordinaryWriteObserved: true },
    { path: nextComments, body: { body: expect.stringContaining("The competing cause was due.") } },
  ]);
  expect(result.requests.filter(({ method }) => method === "POST")).toHaveLength(3);
});

test("overlapping failure comments cannot record a refusal ahead of a known commit", async () => {
  const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-committed-overlap-"));
  const { env, requests } = fixture(dir, "committed-overlap");
  const command = [process.execPath, "--no-env-file", join(dir, "probe.ts")];
  const time = Math.floor(Date.now() / (5 * 60_000)) * 5 * 60_000 + 1000;
  const release = join(dir, "release-commit");
  const ready = Promise.withResolvers<void>();
  const signal = AbortSignal.timeout(5_000);
  const watcher = watch(dir, { signal }, (_event, filename) => {
    if (filename === "commit-ready") ready.resolve();
  });
  signal.addEventListener("abort", () => ready.reject(new Error("The first POST did not start")), {
    once: true,
  });
  const original = Bun.spawn(command, {
    env: { ...env, FIXTURE_PHASE: "first", FIXTURE_CLOCK: `${time}` },
    stdout: "pipe",
    stderr: "pipe",
  });
  try {
    await ready.promise;
    watcher.close();
    expect(requests().map(({ method }) => method)).toEqual(["POST"]);
    const contender = Bun.spawnSync(command, {
      env: { ...env, FIXTURE_PHASE: "contender", OMP_SESSION_ID: second, FIXTURE_CLOCK: `${time}` },
    });
    expect(contender.exitCode, contender.stderr.toString()).toBe(0);
    expect(JSON.parse(contender.stdout.toString()).before).toMatchObject({
      ownerDelivered: false,
      pending: ["owner"],
      errors: [expect.stringContaining("Cannot lock owner proxy report file")],
    });
    expect(requests().map(({ method }) => method)).toEqual(["POST"]);
    writeFileSync(release, "");
    const [status, out, err] = await Promise.all([
      original.exited,
      new Response(original.stdout).text(),
      new Response(original.stderr).text(),
    ]);
    expect(status, err).toBe(0);
    const written = requests();
    expect(written.map(({ method }) => method)).toEqual(["POST", "GET", "POST"]);
    expect(written[2]?.key).not.toBe(written[0]?.key);
    expect(written[2]?.body?.body).toContain("Dispatch committed the create");
    expect(JSON.parse(out).before).toMatchObject({ ownerDelivered: false, pending: ["owner"] });
    const later = Bun.spawnSync(command, {
      env: {
        ...env,
        FIXTURE_PHASE: "later",
        OMP_SESSION_ID: second,
        FIXTURE_CLOCK: `${time + 5 * 60_000}`,
      },
    });
    expect(later.exitCode, later.stderr.toString()).toBe(0);
    expect(requests()).toEqual([...written, { method: "GET", path: comments }]);
    expect(JSON.parse(later.stdout.toString()).records.at(-1)).toMatchObject({
      owner_delivered: true,
      owner_receipt: "receipt-1",
    });
  } finally {
    watcher.close();
    if (original.exitCode === null) {
      writeFileSync(release, "");
      original.kill();
    }
    await original.exited;
    rmSync(dir, { recursive: true, force: true });
  }
});

test("the final planned notice covers four historical omissions and survives a lost response", () => {
  const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-failure-batch-"));
  try {
    const { env, requests } = fixture(dir, "batch-seed");
    const command = [process.execPath, "--no-env-file", join(dir, "probe.ts")];
    const interval = 5 * 60_000;
    const pinned = Math.floor(Date.now() / interval) * interval + 1000;
    const seeded = Bun.spawnSync(command, { env: { ...env, FIXTURE_CLOCK: `${pinned}` } });
    expect(seeded.exitCode, seeded.stderr.toString()).toBe(0);
    const original = JSON.parse(seeded.stdout.toString()) as {
      id: string;
      delivery_omitted: boolean;
    }[];
    expect(original).toHaveLength(4);
    expect(original.every((row) => row.delivery_omitted)).toBe(true);
    expect(requests()).toEqual([]);
    const cut = Bun.spawnSync(command, {
      env: {
        ...env,
        FIXTURE_CASE: "batch-cut",
        FIXTURE_CLOCK: `${pinned + interval}`,
      },
    });
    expect(cut.exitCode, cut.stderr.toString()).toBe(92);
    const sent = requests().filter(({ method }) => method === "POST");
    expect(sent).toHaveLength(1);
    for (const index of [1, 2, 3, 4]) expect(sent[0]?.body?.body).toContain(`${item}-${index}`);
    const resumed = Bun.spawnSync(command, {
      env: {
        ...env,
        FIXTURE_CASE: "batch-resume",
        FIXTURE_PHASE: "later",
        FIXTURE_CLOCK: `${pinned + interval}`,
        OMP_SESSION_ID: second,
      },
    });
    expect(resumed.exitCode, resumed.stderr.toString()).toBe(0);
    expect(requests().filter(({ method }) => method === "POST")).toEqual(sent);
    expect(requests().at(-1)).toEqual({ method: "GET", path: comments });
    const { pending, records } = JSON.parse(resumed.stdout.toString());
    expect(pending).toEqual([]);
    expect(records.at(-1)).toMatchObject({
      owner_delivered: true,
      owner_receipt: "receipt-1",
      report_batch_members: expect.arrayContaining(
        records
          .filter((row: { state: string }) => row.state === "observed")
          .map((row: { report_occurrence: string }) => row.report_occurrence)
      ),
    });
    for (const { id } of original) {
      expect(records).toContainEqual(
        expect.objectContaining({ state: "observed", report_batch_members: [id] })
      );
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("an ordinary failure survives a lost result before the ledger can record it", () => {
  const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-failure-cut-"));
  try {
    const { env, requests } = fixture(dir, "ordinary-cut");
    const command = [process.execPath, "--no-env-file", join(dir, "probe.ts")];
    const interval = 5 * 60_000;
    const pinned = Math.floor(Date.now() / interval) * interval + 1000;
    const cut = Bun.spawnSync(command, { env: { ...env, FIXTURE_CLOCK: `${pinned}` } });
    expect(cut.exitCode, cut.stderr.toString()).toBe(92);
    const original = requests();
    expect(original.filter(({ method }) => method === "POST")).toHaveLength(1);
    const nextEnv = {
      ...env,
      FIXTURE_CLOCK: `${pinned + interval}`,
      FIXTURE_PHASE: "later",
      OMP_SESSION_ID: second,
    };
    const cutover = Bun.spawnSync(command, {
      env: { ...nextEnv, FIXTURE_CASE: "ordinary-cutover" },
    });
    expect(cutover.exitCode, cutover.stderr.toString()).toBe(0);
    expect(JSON.parse(cutover.stdout.toString()).records).toEqual([]);
    expect(requests()).toEqual(original);
    const resumed = Bun.spawnSync(command, {
      env: { ...nextEnv, FIXTURE_CASE: "ordinary-resume" },
    });
    expect(resumed.exitCode, resumed.stderr.toString()).toBe(0);
    expect(requests()).toEqual([...original, { method: "GET", path: comments }]);
    expect(JSON.parse(resumed.stdout.toString()).records).toMatchObject([
      {
        failure_item: item,
        owner_delivered: true,
        owner_receipt: "receipt-1",
        delivery_pending: [],
      },
    ]);
    const settled = requests();
    const again = Bun.spawnSync(command, { env: { ...nextEnv, FIXTURE_CASE: "ordinary-resume" } });
    expect(again.exitCode, again.stderr.toString()).toBe(0);
    expect(requests()).toEqual(settled);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("an overlapping wake's receipt supersedes the late omission of the same report", () => {
  const { before, after, reversed, requests } = run("overlap");
  expect(before).toMatchObject([
    { owner_delivered: true, owner_receipt: "receipt-1", failure_item: item },
    { owner_delivered: false, delivery_omitted: true, failure_item: item },
  ]);
  expect(requests.filter(({ method }) => method === "POST")).toHaveLength(1);
  expect(after).toEqual([]);
  expect(reversed).toEqual([]);
});

test("a zero-send checkpoint inside the replay window makes one original POST", () => {
  const { firstPosts, originalKey, records, requests } = run("zero-within");
  expect(firstPosts).toBe(0);
  expect(originalKey).toBeTruthy();
  expect(requests.filter(({ method }) => method === "POST")).toMatchObject([
    { key: originalKey, id: "receipt-1", replay: false, body: { actor: { id: first } } },
  ]);
  const confirmed = records?.filter(
    (row) =>
      field(row, "type") === "report" &&
      field(row, "delivery_key") === originalKey &&
      field(row, "owner_receipt") === "receipt-1"
  );
  expect(confirmed).toMatchObject([{ owner_delivered: true, owner_receipt: "receipt-1" }]);
});

test.each(["zero-expired", "zero-planted-wrong"])(
  "a complete absent receipt replaces the expired zero-send key once (%s)",
  (scenario) => {
    const { firstPosts, originalKey, records, requests } = run(scenario);
    expect(firstPosts).toBe(0);
    expect(originalKey).toBeTruthy();
    const posts = requests.filter(({ method }) => method === "POST");
    expect(posts).toHaveLength(1);
    expect(posts[0]?.key).toBeTruthy();
    expect(posts[0]?.key).not.toBe(originalKey);
    expect(posts[0]?.body?.body).toContain(item);
    expect(
      records?.filter((row) => field(row, "delivery_key") === originalKey).at(-1)
    ).toMatchObject({
      owner_delivered: true,
      owner_receipt: "receipt-1",
    });
  }
);

test("an incomplete expired read replays one uncertainty notice in a fresh process after its response is lost", () => {
  const { firstPosts, originalKey, records, requests, noticeJournal, initialPid, recoveryPid } =
    run("zero-notice-cut");
  expect(initialPid).toBeGreaterThan(0);
  expect(recoveryPid).toBeGreaterThan(0);
  expect(recoveryPid).not.toBe(initialPid);
  expect(firstPosts).toBe(0);
  expect(originalKey).toBeTruthy();
  const posts = requests.filter(({ method }) => method === "POST");
  expect(posts).toHaveLength(2);
  expect(posts[0]?.key).toBeTruthy();
  expect(posts[0]?.key).not.toBe(originalKey);
  expect(posts[0]?.body?.body).toContain("could not confirm");
  expect(posts[1]).toMatchObject({ key: posts[0]?.key, id: posts[0]?.id, replay: true });
  expect(posts[1]?.body).toEqual(posts[0]?.body);
  expect(requests).toMatchObject([
    { method: "GET", path: comments, status: 200 },
    { method: "GET", path: comments, phase: "notice-lost", status: 503 },
    { method: "POST", path: comments, replay: false },
    { method: "GET", path: comments, phase: "notice-lost", status: 503 },
    { method: "GET", path: comments, phase: "notice-recovery", status: 503 },
    { method: "GET", path: comments, phase: "notice-recovery", status: 200 },
    { method: "POST", path: comments, replay: true },
  ]);
  expect(
    noticeJournal?.filter(({ type }) => type === "unknown_create_notice_receipt")
  ).toMatchObject([{ key: posts[0]?.key, receipt: posts[0]?.id }]);
  const unknown = records?.filter(
    (row) =>
      field(row, "type") === "report" &&
      field(row, "delivery_key") === originalKey &&
      field(row, "state") === "unknown"
  );
  expect(unknown).toMatchObject([{ owner_delivered: false, delivery_pending: ["owner"] }]);
});

test("an expired zero-send checkpoint joins a planted receipt by its writing session", () => {
  const { firstPosts, originalKey, records, requests } = run("zero-planted-exact");
  expect(firstPosts).toBe(0);
  expect(requests.filter(({ method }) => method === "POST")).toEqual([]);
  const confirmed = records?.filter(
    (row) =>
      field(row, "type") === "report" &&
      field(row, "delivery_key") === originalKey &&
      field(row, "owner_receipt") === "planted-receipt"
  );
  expect(confirmed).toMatchObject([{ owner_delivered: true, delivery_pending: [] }]);
});

test.each(["legacy-omission", "legacy-damaged"])(
  "base-shaped budget omissions reach the owner with scoped text or structured details (%s)",
  (scenario) => {
    const { requests, log } = run(scenario);
    const posts = requests.filter(({ method }) => method === "POST");
    const [batch] = posts.filter(({ body }) => body?.body?.includes(`${item}-matched`));
    expect(batch?.body?.body).toContain("matched original diagnostic");
    expect(batch?.body?.body).toContain(`${item}-ambiguous`);
    expect(batch?.body?.body).toContain(`${item}-foreign`);
    expect(batch?.body?.body).not.toContain("private ambiguous");
    expect(batch?.body?.body).not.toContain("foreign original diagnostic");
    expect(posts.some(({ body }) => body?.body?.includes(`${item}-confirmed`))).toBe(false);
    if (scenario === "legacy-damaged") {
      const notices = posts.filter(({ body }) => body?.body?.includes("reports.jsonl"));
      expect(notices).toHaveLength(1);
      expect(notices[0]?.body?.body).toMatch(/line 2\b/);
      expect(notices[0]?.body?.body).not.toContain("PRIVATE_MALFORMED_REPORT_LINE");
      expect(log).toContain("PRIVATE_MALFORMED_REPORT_LINE");
    } else {
      expect(posts).toHaveLength(1);
    }
  }
);

test("new carriage returns are normalized before the keyed comment is sent", () => {
  const { before, requests } = run("crlf-new");
  const posts = requests.filter(({ method }) => method === "POST");
  expect(posts).toHaveLength(1);
  expect(posts[0]?.body?.body).toContain("First line\nSecond line\nThird line");
  expect(posts[0]?.body?.body).not.toContain("\r");
  expect(before).toMatchObject({ ownerDelivered: true, ownerReceipt: "receipt-1" });
});

test("older carriage returns replay unchanged and use normalized scoped receipts", () => {
  const { before, after, expired, wrongTarget, requests } = run("crlf-older");
  const posts = requests.filter(({ method }) => method === "POST");
  expectSingleCreateAcrossRetry(posts);
  expect(posts[0]?.body?.body).toBe(
    `${carriageReturnText}\n\n<!-- owner-proxy-report:fixture-old-carriage-return -->`
  );
  expect(before).toMatchObject({ message: expect.stringContaining("no confirmed receipt") });
  expect(after).toBe("receipt-1");
  expect(expired).toBe("receipt-1");
  expect(wrongTarget).toMatchObject({ name: "DispatchCreateCommittedUnattributed" });
});

test("a definitive native refusal persists without further POSTs, read-back, or an unknown notice", () => {
  const { before, records, requests } = run("typed-refusal");
  expect(requests).toMatchObject([{ method: "POST", path: comments }]);
  expect(before).toMatchObject({ ownerDelivered: false, pending: [], refusalCode: "FORBIDDEN" });
  expect(records).toMatchObject([
    { type: "report", state: "refused", delivery_pending: [], delivery_refusal_code: "FORBIDDEN" },
  ]);
});

test.each(["unreadable-attempt-type", "unreadable-attempt-identity"])(
  "a syntactically valid but unreadable create checkpoint blocks new POSTs (%s)",
  (scenario) => {
    const { before, requests } = run(scenario);
    expect(requests).toEqual([]);
    expect(before).toMatchObject({ message: expect.stringMatching(/invalid.*dispatch create/i) });
  }
);
