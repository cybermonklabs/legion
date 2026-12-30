import { isDeepStrictEqual } from "node:util";
import { authenticatedAct, credentialEnv } from "./act-request.ts";
import { captureCommand, captureKeyedDispatchCreate, dispatchApiAnswer } from "./commands.ts";
import { credentialFor, loadConfig, type ProxyConfig } from "./config.ts";
import {
  RepairRefused,
  type ReviewRepairDelivery,
  type ReviewRepairRequest,
} from "./daily-review-repair-contract.ts";
import { replayRepairWrite } from "./daily-review-repair-journal.ts";
import { newEntry } from "./entry.ts";
import { stringField } from "./json.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { requireCurrentLedger, withLedgerLocationLock } from "./lifecycle-location.ts";

const timeoutMs = 30_000;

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
        const start = history.findLast((row) => row.type === "start");
        const status = history.findLast(
          (row) =>
            row.type === "grant_status" &&
            row.start_id === start?.id &&
            row.config_at === config.changed_at
        );
        const grant = secret && stringField(status?.write_grants, secret);
        if (!secret || !grant || !session || !body || (input.source === "github" && !repo)) {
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
          { timeoutMs, env, stdin: JSON.stringify({ ...input, session, configPath: config.path }) }
        );
        if (result.code !== 0)
          throw new Error(`Broker repair write has no response (exit ${result.code ?? "timeout"})`);
        return JSON.parse(result.stdout);
      }
      if (input.source === "dispatch") {
        if (input.body && (!input.key || input.authority !== "session" || method !== "POST"))
          throw new RepairRefused("A Dispatch repair notice must use its keyed session request");
        const result =
          input.body && input.key
            ? await captureKeyedDispatchCreate(input.path, input.key, input.body, { timeoutMs })
            : await captureCommand(["dispatch", "api", "--path", input.path], { timeoutMs });
        if (result.dispatchRefusal) throw new RepairRefused(result.dispatchRefusal.reason);
        if (result.dispatchPostOmitted)
          throw new Error("Dispatch repair notice omitted by the wake limit");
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
    (sent && !replayRepairWrite(attempt, write, input.session))
  ) {
    throw new Error("No fresh bound repair attempt for the worker");
  }
  const send: typeof fetch = Object.assign(
    async (url: Parameters<typeof fetch>[0], init?: RequestInit) => {
      const headers = new Headers(init?.headers);
      if (init?.method && input.source === "dispatch") headers.set("Idempotency-Key", attempt.id);
      return fetch(url, { ...init, headers });
    },
    { preconnect: fetch.preconnect }
  );
  const auth = await authenticatedAct(config, input.source, bearer, input.session, send);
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
  if (stopIsCurrent(await ledger.readDays()))
    throw new Error("The proxy stopped before the repair write");
  const path =
    input.source === "dispatch"
      ? `${input.path}${input.path.includes("?") ? "&" : "?"}session=${encodeURIComponent(input.session)}`
      : input.path;
  const response = await auth.request(path, {
    path,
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
