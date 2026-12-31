import { isDeepStrictEqual } from "node:util";
import { authenticatedAct, credentialEnv } from "./act-request.ts";
import { captureCommand, captureKeyedDispatchCreate, dispatchApiAnswer } from "./commands.ts";
import { credentialFor, loadConfig, type ProxyConfig } from "./config.ts";
import {
  RepairRefused,
  type ReviewRepairDelivery,
  type ReviewRepairRequest,
} from "./daily-review-repair-contract.ts";
import {
  recordRepairOutcome,
  repairWriteCommitted,
  repairWriteRefusal,
  replayRepairWrite,
} from "./daily-review-repair-journal.ts";
import { decodeDispatchCreateOutcome } from "./dispatch-create-outcome.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject, stringField } from "./json.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { requireCurrentLedger, withLedgerLocationLock } from "./lifecycle-location.ts";

const timeoutMs = 30_000;

async function dispatchRepairPost(
  ledger: Ledger,
  attempt: ProxyEntry,
  path: string,
  body: Record<string, unknown>,
  env: NodeJS.ProcessEnv
) {
  const result = await captureKeyedDispatchCreate(path, attempt.id, body, {
    timeoutMs,
    env,
    keyedOutcome: true,
  });
  if (result.dispatchRefusal) throw new RepairRefused(result.dispatchRefusal.reason);
  if (result.dispatchPostOmitted)
    throw new Error("Dispatch repair write omitted by the wake limit");
  const outcome = decodeDispatchCreateOutcome(result);
  switch (outcome.status) {
    case "created":
    case "replayed":
      await recordRepairOutcome(ledger, attempt, { stage: "committed" });
      return outcome.receipt;
    case "committed_no_receipt":
      await recordRepairOutcome(ledger, attempt, { stage: "committed" });
      return null;
    case "refused": {
      const reason = `Dispatch refused the repair write (${outcome.code})`;
      await recordRepairOutcome(ledger, attempt, { stage: "refused", reason });
      throw new RepairRefused(reason);
    }
    case "in_flight":
      return null;
    case "uncertain":
      throw new Error("Dispatch repair write has no proven outcome");
  }
}

export function dailyReviewRepairDelivery(
  config: ProxyConfig,
  review: Pick<ReviewRepairDelivery, "readComments">,
  ledger: Ledger
): ReviewRepairDelivery {
  const session =
    process.env.OMP_SESSION_ID ??
    process.env.ENVOY_SESSION_ID ??
    process.env.CLAUDE_CODE_SESSION_ID ??
    "";
  return {
    session,
    readComments: review.readComments,
    async request(input) {
      const method = input.body ? (input.method ?? "POST") : "GET";
      const body = input.body && JSON.stringify(input.body);
      if (input.authority === "owner") {
        const repo = /^\/repos\/([\w.-]+\/[\w.-]+)\//.exec(input.path)?.[1];
        const secret = credentialFor(config, input.source, "write", repo?.split("/")[0]);
        const history = await ledger.readDays();
        const attempt =
          input.source === "dispatch"
            ? history.find(
                (row) =>
                  row.type === "review_repair_attempt" &&
                  row.stage === "repair" &&
                  row.id === input.key
              )
            : undefined;
        const boundSession = input.source === "dispatch" ? attempt?.session : session;
        const start = history.findLast((row) => row.type === "start");
        const status = history.findLast(
          (row) =>
            row.type === "grant_status" &&
            row.start_id === start?.id &&
            row.config_at === config.changed_at
        );
        const grant = secret && stringField(status?.write_grants, secret);
        if (!secret || !grant || !boundSession || !body || (input.source === "github" && !repo)) {
          throw new RepairRefused("No released owner write grant for this repair");
        }
        const env = { ...process.env };
        delete env[credentialEnv];
        const result = await captureCommand(
          [
            "agent-secrets",
            "--grant",
            grant,
            `${secret}=${credentialEnv}`,
            "--reason",
            "Apply one recorded owner correction.",
            "--",
            process.execPath,
            import.meta.path,
          ],
          {
            timeoutMs,
            env,
            stdin: JSON.stringify({ ...input, session: boundSession, configPath: config.path }),
          }
        );
        if (result.code !== 0) {
          const refusal = attempt && repairWriteRefusal(await ledger.readDays(), attempt);
          if (refusal) throw new RepairRefused(refusal);
          throw new Error(`Broker repair write has no response (exit ${result.code ?? "timeout"})`);
        }
        return JSON.parse(result.stdout);
      }
      if (input.source === "dispatch") {
        if (input.body) {
          if (!input.key || input.authority !== "session" || method !== "POST")
            throw new RepairRefused("A Dispatch repair notice must use its keyed session request");
          const records = await ledger.readDays();
          const attempt = records.find(
            (row) =>
              row.id === input.key && row.type === "review_repair_attempt" && row.stage === "notice"
          );
          const actor = asObject(input.body.actor);
          if (
            !attempt ||
            !replayRepairWrite(attempt, input) ||
            !isDeepStrictEqual(actor, { kind: "session", id: attempt.session }) ||
            stopIsCurrent(records)
          )
            throw new Error("No bound Dispatch notice attempt for this write");
          const refusal = repairWriteRefusal(records, attempt);
          if (refusal) throw new RepairRefused(refusal);
          if (repairWriteCommitted(records, attempt)) return null;
          const env = {
            ...process.env,
            DISPATCH_SESSION_ID: attempt.session,
            ENVOY_SESSION_ID: attempt.session,
          };
          return dispatchRepairPost(ledger, attempt, input.path, input.body, env);
        }
        const result = await captureCommand(["dispatch", "api", "--path", input.path], {
          timeoutMs,
        });
        const answer = dispatchApiAnswer(result.code, result.stdout, result.stderr);
        if (answer.status !== 200)
          throw new Error(`Dispatch ${method} ${input.path} answered ${answer.status}`);
        return answer.body;
      }
      const result = await captureCommand(
        [
          "gh",
          "api",
          "--hostname",
          "github.com",
          "--method",
          method,
          input.path,
          ...(body ? ["--input", "-"] : []),
        ],
        { timeoutMs, stdin: body }
      );
      if (result.code !== 0)
        throw new Error(
          `GitHub ${method} ${input.path} has no response (exit ${result.code ?? "timeout"})`
        );
      return JSON.parse(result.stdout);
    },
  };
}

async function withOwnerCredential(
  input: ReviewRepairRequest & { session: string; configPath: string }
) {
  const bearer = process.env[credentialEnv]?.trim();
  if (!bearer || !input.session || !input.body || !input.key)
    throw new Error("Missing released owner repair input");
  const config = loadConfig(input.configPath);
  const ledger = openLedger(requireCurrentLedger(config));
  const records = await ledger.readDays();
  const attempt = records.find(
    (row) =>
      row.id === input.key &&
      row.type === "review_repair_attempt" &&
      row.stage === "repair" &&
      row.session === input.session
  );
  const { session: _session, configPath: _configPath, ...write } = input;
  const sent = records.find(
    (row) =>
      row.type === "review_repair_attempt" &&
      row.stage === "sending" &&
      row.attempt_id === attempt?.id
  );
  if (
    !attempt ||
    !isDeepStrictEqual(attempt.write_request, write) ||
    stopIsCurrent(records) ||
    (input.source === "dispatch" && !replayRepairWrite(attempt, write)) ||
    (sent && input.source !== "dispatch")
  ) {
    throw new Error("No fresh bound repair attempt for the worker");
  }
  if (input.source === "dispatch" && repairWriteCommitted(records, attempt)) return null;
  const auth = await authenticatedAct(config, input.source, bearer, input.session);
  if (!auth.tokenId?.trim()) throw new Error("The repair credential did not identify its token");

  if (sent) {
    if (
      sent.session !== input.session ||
      sent.judge_session !== input.session ||
      sent.token_id !== auth.tokenId ||
      !isDeepStrictEqual(sent.write_request, write)
    ) {
      throw new Error("The repair replay credential differs from the recorded sender");
    }
  } else {
    const { id: _id, at: _at, ...fields } = attempt;
    await ledger.append(
      newEntry({
        ...fields,
        stage: "sending",
        attempt_id: attempt.id,
        judge_session: input.session,
        token_id: auth.tokenId,
      }),
      { ifLatest: attempt.id, ifRunning: true }
    );
  }
  const fresh = await ledger.readDays();
  if (stopIsCurrent(fresh)) throw new Error("The proxy stopped before the repair write");
  if (input.source === "dispatch") {
    if (input.method !== undefined && input.method !== "POST")
      throw new RepairRefused("A Dispatch owner repair must use its keyed POST");
    const refusal = repairWriteRefusal(fresh, attempt);
    if (refusal) throw new RepairRefused(refusal);
    if (repairWriteCommitted(fresh, attempt)) return null;
    const env: NodeJS.ProcessEnv = {
      ...process.env,
      DISPATCH_TOKEN: bearer,
      DISPATCH_SESSION_ID: input.session,
    };
    for (const name of [
      credentialEnv,
      "DISPATCH_HOST",
      "CLAUDE_CODE_CHILD_SESSION",
      "CODEX_THREAD_ID",
      "LEGION_CODEX_THREAD_FILE",
      "LEGION_CODEX_PANE_RECEIPT",
      "DISPATCH_TOKEN_BROKER",
      "DISPATCH_TOKEN_BROKER_READ",
      "DISPATCH_TOKEN_BROKER_AS_OF",
      "DISPATCH_TOKEN_FILE",
      "DISPATCH_BROKER_TOKEN_FILE",
      "DISPATCH_BROKER_DPOP_KEY_FILE",
    ]) {
      delete env[name];
    }
    const separator = input.path.includes("?") ? "&" : "?";
    const path = `${input.path}${separator}session=${encodeURIComponent(input.session)}`;
    return dispatchRepairPost(ledger, attempt, path, input.body, env);
  }
  const response = await auth.request(input.path, {
    path: input.path,
    method: input.method ?? "POST",
    body: input.body,
  });
  if (!response.ok) throw new Error(`Owner repair write answered ${response.status}`);
  return response.json();
}

if (import.meta.main) {
  try {
    const input: Parameters<typeof withOwnerCredential>[0] = JSON.parse(await Bun.stdin.text());
    const response = await withLedgerLocationLock(input.configPath, false, () =>
      withOwnerCredential(input)
    );
    console.log(JSON.stringify(response));
  } catch (error) {
    console.error(error instanceof Error ? error.message : "Owner repair command failed");
    process.exitCode = 1;
  }
}
