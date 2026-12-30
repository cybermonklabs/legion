import { isDeepStrictEqual } from "node:util";
import { captureCommand } from "./commands.ts";
import { KINDS, type Kind, type ProxyConfig } from "./config.ts";
import { modeForGrantRequests } from "./config-mode.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { planGrants, requestGrant } from "./lifecycle-grants.ts";
import { type GrantReceipt, grantRequestsFor, liveGrants } from "./lifecycle-status.ts";
import type { WakeState } from "./wake-state.ts";

const DAY_MS = 24 * 60 * 60_000;
const TIMEOUT_MS = 30_000;
const run = (command: string[]) => captureCommand(command, { timeoutMs: TIMEOUT_MS });

export function configuredDispatchDecide(kind: "approvals" | "questions", config?: ProxyConfig) {
  return (
    config?.kinds[kind] === "decide" ||
    Object.values(config?.projects ?? {}).some((project) => project.kinds?.[kind] === "decide")
  );
}

function expires(grant: GrantReceipt): number {
  return grant.expires_at === null ? Infinity : Date.parse(grant.expires_at);
}

async function usableGrant(grants: GrantReceipt[]) {
  let unavailable = false;
  let refused: { grant: GrantReceipt; detail: string } | undefined;
  for (const grant of grants.sort((a, b) => expires(b) - expires(a))) {
    const result = await run([
      "agent-secrets",
      "--grant",
      grant.grant_id,
      `${grant.secret}=OWNER_PROXY_GRANT_CHECK`,
      "--reason",
      "Check the owner proxy's write grant before scheduling work.",
      "--",
      "/bin/true",
    ]);
    if (result.code === 0 && !result.timedOut) return { grant, unavailable: false };
    if (result.code === 78 && !result.timedOut) refused ??= { grant, detail: result.stderr.trim() };
    else unavailable = true;
  }
  return { unavailable, refused };
}

export async function refreshWriteGrants(
  state: WakeState,
  config: ProxyConfig,
  start: ProxyEntry,
  readProjects: () => Promise<Readonly<Record<string, string>>>
): Promise<void> {
  const records = state.records as ProxyEntry[];
  const mode = (kind: Kind, project?: string) =>
    modeForGrantRequests(config, records, kind, project);
  const previous = records.findLast(
    (entry) => entry.type === "grant_status" && entry.start_id === start.id
  );
  const latest = { ...asObject(previous?.last_live_grants) };
  const holds: Partial<Record<Kind, string>> = {};
  const usable: Record<string, string> = {};
  const expiries: Record<string, string | null> = {};
  const denied: Array<{
    secret: string;
    reason: string;
    kind: Kind;
    unknown: boolean;
    predecessor?: string;
  }> = [];
  const persist = async () => {
    if (
      previous?.config_at === config.changed_at &&
      isDeepStrictEqual(holds, previous.write_holds) &&
      isDeepStrictEqual(usable, previous.write_grants) &&
      isDeepStrictEqual(expiries, previous.write_grant_expiries) &&
      isDeepStrictEqual(latest, previous.last_live_grants)
    )
      return;
    await state.append({
      type: "grant_status",
      kind: "proxy",
      start_id: start.id,
      config_at: config.changed_at,
      write_holds: holds,
      write_grants: usable,
      write_grant_expiries: expiries,
      last_live_grants: latest,
    });
  };
  let repos: Readonly<Record<string, string>>;
  try {
    repos = await readProjects();
  } catch (error) {
    const reason = `Write grant scope could not be read: ${String(error)}`;
    for (const kind of KINDS) holds[kind] = reason;
    await persist();
    await state.report({
      type: "grant_unavailable",
      key: `grant_scope:${start.id}`,
      message: reason,
    });
    return;
  }
  const plan = planGrants(config, mode, repos, records);
  const observed = await liveGrants(start, records, plan.size > 0, state.runtime.session);
  const now = state.runtime.now.valueOf();
  const receipts = observed.grants?.filter((grant) => expires(grant) > now) ?? [];
  const checked = new Map<string, GrantReceipt>();
  for (const [secret, { writeKinds }] of plan) {
    if (writeKinds.size === 0) continue;
    const candidates = receipts.filter((grant) => grant.secret === secret);
    const { grant, unavailable, refused } = await usableGrant(candidates);
    if (grant) {
      checked.set(secret, grant);
      latest[secret] = grant.grant_id;
      usable[secret] = grant.grant_id;
      expiries[secret] = grant.expires_at;
      continue;
    }
    const unknown = observed.grants === null || unavailable;
    const reason = unknown
      ? `Could not verify the write grant for ${secret}`
      : `No usable write grant for ${secret}${refused?.detail ? `: ${refused.detail}` : ""}`;
    for (const kind of writeKinds) holds[kind] = reason;
    const kind = [...writeKinds][0];
    if (kind) denied.push({ secret, reason, kind, unknown, predecessor: refused?.grant.grant_id });
  }
  if (checked.size || denied.length || previous) await persist();
  if (!observed.grants) {
    await state.report({
      type: "grant_unavailable",
      key: `grant_read:${start.id}`,
      message: observed.grants_error ?? "The broker grant list could not be read.",
    });
    return;
  }
  const requests = grantRequestsFor(start, records);
  for (const { secret, reason, kind, unknown, predecessor: rejected } of denied) {
    const predecessor =
      rejected ?? latest[secret] ?? requests.findLast((entry) => entry.secret === secret)?.grant_id;
    const renewalOf = typeof predecessor === "string" ? predecessor : start.id;
    const renewal = unknown ? "" : await renew(secret, renewalOf, rejected);
    await state.report({
      type: unknown ? "grant_unavailable" : "grant_lost",
      key: `grant_${unknown ? "unavailable" : "lost"}:${secret}:${renewalOf}`,
      kind,
      message: `${reason}. The affected writes are in shadow.${renewal}`,
    });
  }
  const longest = new Map<string, GrantReceipt>();
  for (const grant of receipts) {
    const prior = longest.get(grant.secret);
    if (!prior || expires(grant) > expires(prior)) longest.set(grant.secret, grant);
  }
  for (const [secret, grant] of longest) {
    const write = plan.get(secret)?.writeKinds.size;
    const live = write ? checked.get(secret) : grant;
    if (!live || expires(live) - now >= DAY_MS) continue;
    const renewal = write ? await renew(secret, live.grant_id, live.grant_id) : "";
    await state.report({
      type: "grant_expiring",
      key: `grant_expiring:${live.grant_id}`,
      message: `The grant for ${secret} expires at ${live.expires_at}.${renewal}`,
    });
  }
  async function renew(secret: string, renewalOf: string, replaces?: string): Promise<string> {
    const prior = records.findLast(
      (entry) =>
        entry.type === "grant_request" &&
        entry.start_id === start.id &&
        entry.secret === secret &&
        entry.renewal_of === renewalOf
    );
    const pending = requests.findLast(
      (entry) =>
        entry.secret === secret &&
        typeof entry.request_id === "string" &&
        (observed.pending?.includes(entry.request_id) ?? entry.state === "pending")
    );
    const already = prior ?? pending;
    if (already) return renewalMessage(already);
    const permissions = plan.get(secret)?.permissions;
    if (!permissions) return "";
    const rows = await requestGrant(config, secret, permissions, run, replaces);
    for (const row of rows) {
      await state.append({
        ...row,
        type: "grant_request",
        kind: "proxy",
        start_id: start.id,
        renewal_of: renewalOf,
      });
    }
    return renewalMessage(rows[0]);
  }
}

function renewalMessage(receipt: { request_id?: unknown; state?: unknown } | undefined): string {
  return typeof receipt?.request_id === "string"
    ? ` Broker request ${receipt.request_id} is ${String(receipt.state)}.`
    : " The broker returned no renewal receipt.";
}
