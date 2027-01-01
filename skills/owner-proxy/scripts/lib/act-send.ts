import { dispatchActRouteFailure, prepareDispatchAct } from "../kinds/dispatch/acts.ts";
import { readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import {
  deploymentWriteSourceId,
  refreshDeploymentRejection,
} from "../kinds/github/act-deployment.ts";
import { prepareGitHubAct, refreshGitHubAct } from "../kinds/github/acts.ts";
import type { GitHubRead } from "../kinds/github/transport.ts";
import {
  ActAuthorityChanged,
  type InstructionRefusal,
  type ReleasedGrant,
  recheckGitHubSendAuthority,
  sendingAuthority,
} from "./act-authority.ts";
import {
  dispatchCheckpoint,
  recoverDispatchCheckpoint,
  sendDispatchCheckpoint,
} from "./act-dispatch-write.ts";
import { finishAct, reportAct } from "./act-finish.ts";
import { brokerCommand, writeCredential, writeGrant } from "./act-grant.ts";
import {
  attestedDispatchOrigin,
  authenticatedAct,
  credentialEnv,
  decodeActRead,
  dispatchOrigin,
} from "./act-request.ts";
import { sendGitHubReversal } from "./act-reverse.ts";
import {
  type ActResult,
  actResult,
  actText,
  authorizeAct,
  currentAct,
  currentActRevision,
  transitionAct,
} from "./act-state.ts";
import type { ActWrite, PreparedAct } from "./act-types.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { field, stringField } from "./json.ts";
import { recordedJudgeSample } from "./judge-records.ts";
import { type Ledger, LedgerConflictError, openLedger } from "./ledger.ts";
import { requireCurrentLedger, withLedgerLocationLock } from "./lifecycle-location.ts";
import { isolatedReportOrigin } from "./report-destination.ts";

export async function sendIntent(
  config: ProxyConfig,
  entry: ProxyEntry,
  session: string
): Promise<ActResult> {
  const { name, service } = writeCredential(config, entry);
  const ledger = openLedger(requireCurrentLedger(config));
  const grant = name && writeGrant(config, await ledger.readDays(), name);
  if (service === "dispatch" && grant) {
    const origin = isolatedReportOrigin();
    if (!origin)
      return cancelBeforeSend(
        config,
        ledger,
        entry,
        session,
        "Acts require an attested Dispatch origin"
      );
    const failure = await dispatchActRouteFailure(entry.kind, origin, (path) => {
      attestedDispatchOrigin(origin);
      return readAsDispatchOwner(config, path);
    });
    if (failure) return cancelBeforeSend(config, ledger, entry, session, failure);
  }
  const result =
    name &&
    grant &&
    (await brokerCommand(name, grant, ["send", config.path, name, grant, entry.id, session]));
  if (result && result.code === 0) return JSON.parse(result.stdout);
  const after = await ledger.readDays();
  const latest = after.findLast((row) => row.intent_id === entry.id);
  if (latest && latest.id !== entry.id) return actResult(latest);
  const lostGrant = !name || !grant || (result && result.code === 78);
  if (lostGrant) {
    return actResult(
      await transitionAct(ledger, entry, session, "cancelled", {
        reason: "The broker did not release the write grant",
        state: "final",
        mode: "shadow",
      })
    );
  }
  return cancelBeforeSend(
    config,
    ledger,
    entry,
    session,
    "The act failed before sending. The item needs a new judgement."
  );
}

export async function resumeDispatchIntent(
  config: ProxyConfig,
  entry: ProxyEntry,
  session: string
) {
  const ledger = openLedger(requireCurrentLedger(config));
  const options = { config, ledger, entry, session };
  if (
    entry.dispatch_key_outcome === "committed_no_receipt" ||
    entry.dispatch_key_outcome === "receipt"
  )
    return finishAct(options);
  const { name, service } = writeCredential(config, entry);
  const grant = name && writeGrant(config, await ledger.readDays(), name);
  if (service !== "dispatch" || !name || !grant || !entry.dispatch_write) return finishAct(options);
  const result = await brokerCommand(name, grant, [
    "recover_dispatch",
    config.path,
    name,
    grant,
    entry.id,
    session,
  ]);
  if (result.code === 0) return JSON.parse(result.stdout) as ActResult;
  const latest = (await ledger.readDays()).findLast(
    ({ intent_id }) => intent_id === entry.intent_id
  );
  return latest && latest.id !== entry.id ? actResult(latest) : finishAct(options);
}

async function cancelBeforeSend(
  config: ProxyConfig,
  ledger: Ledger,
  entry: ProxyEntry,
  session: string,
  reason: string,
  authorityCause?: InstructionRefusal
) {
  const retry = await transitionAct(ledger, entry, session, "cancelled", {
    reason,
    state: "retry",
    act_failure: "pre_send_failure",
    ...(authorityCause && { authority_cause: authorityCause }),
  });
  await reportAct({ config, ledger }, retry);
  return actResult(retry);
}

async function cancelPreparation(
  config: ProxyConfig,
  ledger: Ledger,
  entry: ProxyEntry,
  session: string,
  prepared: Exclude<PreparedAct, { status: "ready" }>,
  github: boolean
) {
  if (prepared.status === "rerun") {
    const row = await transitionAct(ledger, entry, session, "cancelled", {
      reason: prepared.reason,
      state: "final",
      act_failure: "pre_send_failure",
      write_observed_attempt: prepared.observed_attempt,
    });
    await reportAct({ config, ledger }, row);
    return actResult(row);
  }
  return actResult(
    await transitionAct(ledger, entry, session, "cancelled", {
      reason: prepared.reason,
      state: prepared.linked_item
        ? "waiting_linked_github"
        : prepared.status === "changed"
          ? "retry"
          : prepared.status === "wait" && github
            ? "waiting_dependency"
            : "final",
      ...(prepared.linked_item && { linked_item: prepared.linked_item }),
    })
  );
}

export async function reverseGitHub(
  config: ProxyConfig,
  source: ProxyEntry,
  write: ActWrite,
  session: string
) {
  const { name } = writeCredential(config, source);
  const grant =
    name && writeGrant(config, await openLedger(requireCurrentLedger(config)).readDays(), name);
  if (!name || !grant) return "The reversal has no live write grant";
  const command = await brokerCommand(name, grant, [
    "reverse",
    config.path,
    name,
    grant,
    source.id,
    session,
    JSON.stringify(write),
  ]);
  return command.code === 0
    ? stringField(JSON.parse(command.stdout), "status")
    : "The reversal outcome could not be determined";
}

async function runReleased(
  operation: string,
  path: string,
  grant: ReleasedGrant,
  id: string,
  session: string,
  token: string,
  reverse?: string
) {
  const config = loadConfig(path);
  const ledger = openLedger(requireCurrentLedger(config));
  const records = await ledger.readDays();
  const previous = records.find((row) => row.id === id);
  if (
    !previous ||
    !(operation === "reverse" || operation === "recover_dispatch"
      ? currentActRevision(records, previous)
      : currentAct(records, previous))
  )
    throw new LedgerConflictError("The act was replaced before credential release");
  const { service, name } = writeCredential(config, previous);
  if (name !== grant.name || writeGrant(config, records, grant.name) !== grant.id)
    throw new ActAuthorityChanged("The configured write grant changed before send.");
  if (operation === "recover_dispatch") {
    if (service !== "dispatch" || !["sending", "sent"].includes(previous.type))
      throw new Error("Only a saved Dispatch act can be recovered");
    return recoverDispatchCheckpoint(
      { config, ledger, entry: previous, session },
      records,
      grant,
      token
    );
  }
  if (operation === "reverse") {
    if (service !== "github" || typeof reverse !== "string")
      throw new Error("Missing GitHub reversal");
    return sendGitHubReversal(
      config,
      ledger,
      previous,
      records,
      JSON.parse(reverse),
      session,
      token,
      grant
    );
  }
  if (operation !== "send" || previous.type !== "intent" || previous.judge_session !== session)
    throw new Error("Only the original judge can send its pending intent");
  const sampled = recordedJudgeSample(records, previous);
  if (sampled !== false) return actResult(previous, sampled ? "sampled" : "pending");
  const authorization = await authorizeAct(config, records, previous);
  if ("reason" in authorization)
    return actResult(
      await transitionAct(ledger, previous, session, "cancelled", {
        reason: authorization.reason,
        state: "final",
      })
    );
  const auth = await authenticatedAct(config, service, token, session);
  const get = async (path: string) => decodeActRead(await auth.request(path));
  if (service === "dispatch") {
    const failure = await dispatchActRouteFailure(previous.kind, dispatchOrigin(), get);
    if (failure) return cancelBeforeSend(config, ledger, previous, session, failure);
  }
  const context = { config, entry: previous, records, text: actText(previous) };
  const readGitHub: GitHubRead = (_config, _repository, path) => auth.request(path);
  const prepared =
    service === "github"
      ? await prepareGitHubAct(context, readGitHub)
      : await prepareDispatchAct(context, get);
  if (prepared.status !== "ready")
    return cancelPreparation(config, ledger, previous, session, prepared, service === "github");
  const dispatch =
    service === "dispatch" ? dispatchCheckpoint(previous, prepared.write) : undefined;
  let sending: ProxyEntry;
  try {
    sending = await transitionAct(
      ledger,
      previous,
      session,
      "sending",
      {
        ...(auth.tokenId && { token_id: auth.tokenId }),
        grant_id: grant.id,
        mode_scope: authorization.scope,
        ...(dispatch && {
          source_event_head: auth.eventHead,
          dispatch_write: dispatch,
          dispatch_key_outcome: "unsettled",
        }),
        ...(previous.kind === "deployments" && {
          write_source_id: deploymentWriteSourceId(context),
        }),
      },
      {
        ifRunning: true,
        ifLatestItem: true,
        validateSnapshot: sendingAuthority(config, previous, grant, authorization.scope),
      }
    );
  } catch (error) {
    if (!(error instanceof ActAuthorityChanged)) throw error;
    return cancelBeforeSend(config, ledger, previous, session, error.message, error.cause);
  }
  if (dispatch)
    return sendDispatchCheckpoint({ config, ledger, entry: sending, session }, auth, dispatch);
  if (service === "github") {
    const refreshed = await refreshGitHubAct(context, prepared.write, readGitHub).catch(
      () => undefined
    );
    if (!refreshed)
      return cancelBeforeSend(
        config,
        ledger,
        sending,
        session,
        "The GitHub source could not be checked before sending."
      );
    if (refreshed.status !== "ready")
      return cancelPreparation(config, ledger, sending, session, refreshed, true);
    if (refreshed.observed_attempt !== undefined)
      sending = { ...sending, write_observed_attempt: refreshed.observed_attempt };
    if (previous.kind === "deployments" && prepared.write.body.state === "rejected") {
      const finalGate = await refreshDeploymentRejection(
        { ...context, entry: sending },
        prepared.write,
        readGitHub
      ).catch(() => false as const);
      if (finalGate !== true)
        return cancelPreparation(
          config,
          ledger,
          sending,
          session,
          finalGate || {
            status: "answered",
            reason:
              "The last source read did not confirm a valid replacement approval and pending gate.",
          },
          true
        );
    }
    try {
      await recheckGitHubSendAuthority(
        ledger,
        config,
        previous,
        sending,
        grant,
        authorization.scope
      );
    } catch (error) {
      const refusal =
        error instanceof ActAuthorityChanged
          ? error
          : new ActAuthorityChanged("The act's authority could not be confirmed before sending.");
      return cancelBeforeSend(config, ledger, sending, session, refusal.message, refusal.cause);
    }
  }
  let row = sending;
  try {
    const response = await auth.request(prepared.write.path, prepared.write);
    const acceptedAt =
      previous.kind === "deployments" && response.ok
        ? Date.parse(response.headers.get("date") ?? "")
        : NaN;
    let reviewId: number | undefined;
    if (response.ok && previous.kind === "code_owner_reviews") {
      const id = field(await response.json().catch(() => null), "id");
      if (typeof id === "number" && Number.isSafeInteger(id) && id > 0) reviewId = id;
    } else {
      await response.body?.cancel();
    }
    row = await transitionAct(ledger, sending, session, "sent", {
      http_status: response.status,
      ...(Number.isFinite(acceptedAt) && { write_accepted_at: new Date(acceptedAt).toISOString() }),
      ...(reviewId !== undefined && { write_source_id: String(reviewId) }),
    });
  } catch (error) {
    if (error instanceof LedgerConflictError) throw error;
  }
  return finishAct({
    config,
    ledger,
    entry: row,
    session,
    undo: (write, source) => reverseGitHub(config, source, write, session),
  });
}

export function runReleasedAct(
  operation: string,
  path: string,
  grant: ReleasedGrant,
  id: string,
  session: string,
  token: string,
  reverse?: string
) {
  return withLedgerLocationLock(path, false, () =>
    runReleased(operation, path, grant, id, session, token, reverse)
  );
}

if (import.meta.main) {
  const token = process.env[credentialEnv] ?? "";
  delete process.env[credentialEnv];
  try {
    const [operation, path, name, grant, id, session, reverse] = Bun.argv.slice(2);
    if (!operation || !path || !name || !grant || !id || !session)
      throw new Error("Missing bounded act arguments");
    const result = await runReleasedAct(
      operation,
      path,
      { name, id: grant },
      id,
      session,
      token,
      reverse
    );
    console.log(JSON.stringify(result));
  } catch {
    console.log(JSON.stringify({ error: "The one-call act could not complete" }));
    process.exitCode = 1;
  }
}
