#!/usr/bin/env bun
/** forward-logs.ts <job> <dir> <namespace> <project>: every Cloud Logging page of the last 30 days.
 * Write each pod's lines to <dir>/<pod>.log; print pod, first timestamp and file, tab-separated,
 * in first-seen order. Retry HTTP 429 after 60 seconds; other failures exit 1. A pod name that is
 * not one path segment (path-segment.ts) is refused, exit 1, before its file is opened.
 * lib.sh supplies SKILL_TOOL_METADATA_ENDPOINT and SKILL_TOOL_LOGGING_ENDPOINT. */
import { closeSync, openSync, writeSync } from "node:fs";
import path from "node:path";
import { segmentRefusal } from "./path-segment";

function object(value: unknown, source: string): Record<string, unknown> {
  if (!value || typeof value !== "object" || Array.isArray(value)) {
    throw new Error(`${source} is no JSON object`);
  }
  return value as Record<string, unknown>;
}

/** A fresh access token from the metadata server; every failure names the metadata server. */
async function metadataToken(metadata: string): Promise<string> {
  const url = `${metadata}/computeMetadata/v1/instance/service-accounts/default/token`;
  const init = { headers: { "Metadata-Flavor": "Google" }, signal: AbortSignal.timeout(30_000) };
  const failed = (error: unknown): never => {
    const message = error instanceof Error ? error.message : String(error);
    throw new Error(`the metadata server's token request failed: ${message}`);
  };
  const response = await fetch(url, init).catch(failed);
  if (!response.ok) {
    throw new Error(`the metadata server answered ${response.status} to the token request`);
  }
  const token = object(await response.json().catch(failed), "metadata answer").access_token;
  if (typeof token !== "string") throw new Error("metadata answer has no access_token");
  return token;
}

async function main() {
  const [job, out, namespace, project] = process.argv.slice(2);
  if (!job || !out || !namespace || !project) {
    throw new Error("usage: forward-logs.ts <job> <dir> <namespace> <project>");
  }
  const metadata = process.env.SKILL_TOOL_METADATA_ENDPOINT;
  const logging = process.env.SKILL_TOOL_LOGGING_ENDPOINT;
  if (!metadata || !logging) {
    throw new Error("lib.sh must export the metadata and logging endpoints");
  }
  const since = new Date(Date.now() - 30 * 86_400_000).toISOString().replace(/\.\d+Z$/, "Z");
  const filter =
    `resource.type="k8s_container" resource.labels.namespace_name="${namespace}" ` +
    `labels."k8s-pod/job-name"="${job}" timestamp>="${since}"`;
  const pods = new Map<string, { first: string; file: string; fd: number }>();
  let page = "";
  for (;;) {
    const token = await metadataToken(metadata);
    const response = await fetch(`${logging}/v2/entries:list`, {
      method: "POST",
      headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
      body: JSON.stringify({
        resourceNames: [`projects/${project}`],
        filter,
        orderBy: "timestamp asc",
        pageSize: 1000,
        ...(page ? { pageToken: page } : {}),
      }),
      signal: AbortSignal.timeout(120_000),
    });
    if (response.status === 429) {
      await response.arrayBuffer();
      await Bun.sleep(60_000);
      continue;
    }
    if (!response.ok) {
      const body = Buffer.from(await response.arrayBuffer())
        .subarray(0, 300)
        .toString("utf8");
      throw new Error(
        `Cloud Logging answered ${response.status} for ${job}: ${JSON.stringify(body)}`
      );
    }
    const answer = object(await response.json(), "Cloud Logging answer");
    const entries = answer.entries ?? [];
    if (!Array.isArray(entries)) throw new Error("Cloud Logging entries is no array");
    for (const value of entries) {
      const entry = object(value, "Cloud Logging entry");
      const labels = object(object(entry.resource, "log resource").labels, "log labels");
      const name = labels.pod_name;
      if (typeof name !== "string") throw new Error("log entry has no pod_name");
      const refusal = segmentRefusal("Cloud Logging names the pod", name);
      if (refusal) throw new Error(refusal);
      const text = entry.textPayload ?? JSON.stringify(entry.jsonPayload ?? {});
      if (typeof text !== "string") throw new Error(`log text of ${name} is no string`);
      let pod = pods.get(name);
      if (!pod) {
        const file = path.resolve(out, `${name}.log`);
        pod = { first: String(entry.timestamp ?? ""), file, fd: openSync(file, "w") };
        pods.set(name, pod);
      }
      writeSync(pod.fd, `${text.replace(/\n+$/, "")}\n`);
    }
    page = typeof answer.nextPageToken === "string" ? answer.nextPageToken : "";
    if (!page) break;
  }
  for (const [name, pod] of pods) {
    closeSync(pod.fd);
    console.log(`${name}\t${pod.first}\t${pod.file}`);
  }
}

try {
  await main();
} catch (error) {
  const message = error instanceof Error ? error.message : String(error);
  console.error(`forward-collect.sh: ${message.replace(/\r?\n/g, " ")}`);
  process.exitCode = 1;
}
