import { randomUUID } from "node:crypto";
import { captureCommand, dispatchApiAnswer, getOk } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { field } from "./json.ts";

const metadata =
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token";
const publish =
  "https://us-central1-pubsub.googleapis.com/v1/projects/theorem-agent-infra/topics/owner-proxy-downtime:publish";
type Action = "start" | "stop";
type Marker = { action: Action | "route"; nonce: string; reportTo: string };
const issueKey = /^[A-Z][A-Z0-9]*-[1-9][0-9]*$/;
const dispatchOptions = () => ({
  timeoutMs: 10_000,
  env: { ...process.env, DISPATCH_TOKEN_BROKER: "1" },
});

function lifecycleIssue(config: ProxyConfig): string {
  const issue = process.env.OWNER_PROXY_DOWNTIME_ISSUE?.replace(/^dispatch:\/\//, "");
  if (!issue || !issueKey.test(issue)) {
    throw new Error("OWNER_PROXY_DOWNTIME_ISSUE must name a Dispatch issue");
  }
  if (
    !config.ledger.startsWith("dispatch://") &&
    config.report_project &&
    !issue.startsWith(`${config.report_project}-`)
  ) {
    throw new Error("The downtime issue must be in the file ledger's report_project");
  }
  return issue;
}

function reportDestination(config: ProxyConfig): string {
  const reportTo = config.report_to?.replace(/^dispatch:\/\//, "");
  if (reportTo !== undefined && !issueKey.test(reportTo)) {
    throw new Error("report_to must name a Dispatch issue");
  }
  return reportTo ?? "-";
}

async function writeMarker(
  issue: string,
  owner: string,
  action: Marker["action"],
  reportTo: string
) {
  const nonce = randomUUID();
  const marker = await captureCommand(
    ["dispatch", "comment", "--issue", issue, "--clear-mentions", "--body-file", "-"],
    { ...dispatchOptions(), stdin: `owner-proxy ${owner} ${action} ${nonce} ${reportTo}` }
  );
  if (marker.code !== 0) throw new Error(`Dispatch lifecycle marker exited ${marker.code}`);
  return nonce;
}

function readMarker(
  event: unknown,
  issue: string,
  owner: string,
  session: string
): Marker | undefined {
  if (field(event, "type") !== "comment.created" || field(event, "issue_key") !== issue) return;
  const actor = field(event, "actor");
  if (
    field(actor, "kind") !== "session" ||
    field(actor, "id") !== session ||
    field(actor, "proven") !== true
  )
    return;
  const act = field(actor, "act");
  if (act && (field(act, "session") !== session || field(act, "session_proven") !== true)) return;
  const body = field(field(event, "payload"), "body");
  const prefix = `owner-proxy ${owner} `;
  if (typeof body !== "string" || !body.startsWith(prefix)) return;
  const match = /^(start|stop|route) ([0-9a-f-]{36}) (-|[A-Z][A-Z0-9]*-[1-9][0-9]*)$/.exec(
    body.slice(prefix.length)
  );
  if (!match) return;
  const [, action, nonce, reportTo] = match;
  if (
    action &&
    nonce &&
    reportTo &&
    (action === "start" || action === "stop" || action === "route")
  ) {
    return { action, nonce, reportTo };
  }
}

async function readLatestMarkers(issue: string, owner: string, session: string) {
  let route: Marker | undefined;
  let lifecycle: Marker | undefined;
  let before: number | undefined;
  const limit = 50;
  for (;;) {
    const path = `/api/v1/issues/${issue}/events?order=desc&limit=${limit}${before === undefined ? "" : `&before=${before}`}`;
    const events = await getOk(async (target) => {
      const result = await captureCommand(["dispatch", "api", "--path", target], dispatchOptions());
      return dispatchApiAnswer(result.code, result.stdout, result.stderr);
    }, path);
    if (!Array.isArray(events)) throw new Error("Dispatch did not return an issue event list");
    for (const event of events) {
      const marker = readMarker(event, issue, owner, session);
      if (!marker) continue;
      route ??= marker;
      if (marker.action !== "route") lifecycle ??= marker;
      if (route && lifecycle) return { route, lifecycle };
    }
    if (events.length < limit) return { route, lifecycle };
    const next = field(events.at(-1), "seq");
    if (
      typeof next !== "number" ||
      !Number.isSafeInteger(next) ||
      next < 1 ||
      (before !== undefined && next >= before)
    ) {
      throw new Error("Dispatch issue event page did not advance");
    }
    before = next;
  }
}

export async function requestDowntime(config: ProxyConfig, action: Action) {
  const issue = lifecycleIssue(config);
  const owner = config.owner.github.toLowerCase();
  const nonce = await writeMarker(issue, owner, action, reportDestination(config));
  await publishDowntime(owner, nonce);
}

export async function refreshDowntime(config: ProxyConfig, session: string) {
  const issue = lifecycleIssue(config);
  const owner = config.owner.github.toLowerCase();
  const reportTo = reportDestination(config);
  const { lifecycle, route } = await readLatestMarkers(issue, owner, session);
  if (route?.reportTo !== reportTo) await writeMarker(issue, owner, "route", reportTo);
  if (lifecycle?.action === "start") await publishDowntime(owner, lifecycle.nonce);
}

async function publishDowntime(owner: string, nonce: string) {
  const identity = await fetch(metadata, {
    headers: { "Metadata-Flavor": "Google" },
    signal: AbortSignal.timeout(5_000),
    redirect: "error",
  });
  if (!identity.ok) throw new Error(`Workload identity returned HTTP ${identity.status}`);
  const token = field(await identity.json(), "access_token");
  if (typeof token !== "string" || !token) throw new Error("Workload identity returned no token");

  const response = await fetch(publish, {
    method: "POST",
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    body: JSON.stringify({
      messages: [
        {
          orderingKey: owner,
          data: Buffer.from(JSON.stringify({ owner, nonce })).toString("base64"),
        },
      ],
    }),
    signal: AbortSignal.timeout(5_000),
    redirect: "error",
  });
  if (!response.ok) throw new Error(`Downtime request publish returned HTTP ${response.status}`);
  const ids = field(await response.json(), "messageIds");
  if (!Array.isArray(ids) || ids.length !== 1 || typeof ids[0] !== "string" || !ids[0]) {
    throw new Error("Pub/Sub returned no downtime request receipt");
  }
}
