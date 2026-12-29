import { randomUUID } from "node:crypto";
import { captureCommand } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { field } from "./json.ts";

const metadata = "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token";
const publish =
  "https://us-central1-pubsub.googleapis.com/v1/projects/theorem-agent-infra/topics/owner-proxy-downtime:publish";

export async function requestDowntime(config: ProxyConfig, action: "start" | "stop") {
  const issue = process.env.OWNER_PROXY_DOWNTIME_ISSUE?.replace(/^dispatch:\/\//, "");
  if (!issue) return;
  if (!/^[A-Z][A-Z0-9]*-[1-9][0-9]*$/.test(issue)) {
    throw new Error("OWNER_PROXY_DOWNTIME_ISSUE must name a Dispatch issue");
  }
  if (
    !config.ledger.startsWith("dispatch://") &&
    config.report_project &&
    !issue.startsWith(`${config.report_project}-`)
  ) {
    throw new Error("The downtime issue must be in the file ledger's report_project");
  }

  const identity = await fetch(metadata, {
    headers: { "Metadata-Flavor": "Google" },
    signal: AbortSignal.timeout(5_000),
    redirect: "error",
  });
  if (!identity.ok) throw new Error(`Workload identity returned HTTP ${identity.status}`);
  const token = field(await identity.json(), "access_token");
  if (typeof token !== "string" || !token) throw new Error("Workload identity returned no token");

  const owner = config.owner.github.toLowerCase();
  const nonce = randomUUID();
  const marker = await captureCommand(
    ["dispatch", "comment", "--issue", issue, "--clear-mentions", "--body-file", "-"],
    {
      timeoutMs: 10_000,
      stdin: `owner-proxy ${owner} ${action} ${nonce}`,
      env: { ...process.env, DISPATCH_TOKEN_BROKER: "1" },
    }
  );
  if (marker.code !== 0) throw new Error(`Dispatch lifecycle marker exited ${marker.code}`);

  const response = await fetch(publish, {
    method: "POST",
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    body: JSON.stringify({
      messages: [{ orderingKey: owner, data: Buffer.from(JSON.stringify({ owner, nonce })).toString("base64") }],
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
