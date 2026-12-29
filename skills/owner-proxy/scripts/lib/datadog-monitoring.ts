import { asObject, field } from "./json.ts";

const root = "https://api.us3.datadoghq.com";
const seriesPath = "/api/v2/series";
const downtimePath = "/api/v2/downtime";
const pageSize = 30;

type DatadogFetch = (url: URL, init: RequestInit) => Promise<Response>;

export function datadogMonitoring(
  keys: { intake?: string; downtime?: string },
  send: DatadogFetch = fetch
) {
  async function request(method: string, path: string, body?: unknown, query?: URLSearchParams) {
    const url = new URL(path, root);
    if (query) url.search = query.toString();
    const response = await send(url, {
      method,
      redirect: "error",
      signal: AbortSignal.timeout(10_000),
      headers: {
        ...(path === seriesPath
          ? { "DD-API-KEY": keys.intake ?? "" }
          : { Authorization: `Bearer ${keys.downtime}` }),
        ...(body !== undefined && { "Content-Type": "application/json" }),
      },
      ...(body !== undefined && { body: JSON.stringify(body) }),
    });
    if (!response.ok) {
      await response.body?.cancel();
      throw new Error(`Datadog ${method} ${path} returned HTTP ${response.status}`);
    }
    return response.status === 204 ? undefined : (response.json() as Promise<unknown>);
  }

  function ownerDowntime(owner: string) {
    if (!keys.downtime) throw new Error("A Datadog token with monitors_downtime is required");
    if (!/^[a-z0-9](?:[a-z0-9-]{0,37}[a-z0-9])?$/.test(owner))
      throw new Error("Invalid owner GitHub login");
    const tag = `owner-proxy:${owner}`;
    const message = `Owner requested stop of owner-proxy-${owner}`;
    const attributes = {
      message,
      monitor_identifier: { monitor_tags: [tag] },
      scope: "*",
      mute_first_recovery_notification: true,
      notify_end_types: [],
    };
    async function findActive() {
      const ids: string[] = [];
      for (let offset = 0; ; offset += pageSize) {
        const page = field(
          await request(
            "GET",
            downtimePath,
            undefined,
            new URLSearchParams({
              current_only: "true",
              "page[offset]": String(offset),
              "page[limit]": String(pageSize),
            })
          ),
          "data"
        );
        if (!Array.isArray(page)) throw new Error("Datadog did not return a downtime list");
        for (const row of page as unknown[]) {
          const candidate = asObject(field(row, "attributes"));
          const tags = field(candidate?.monitor_identifier, "monitor_tags");
          const id = field(row, "id");
          if (
            candidate?.message === message &&
            candidate.status === "active" &&
            candidate.scope === "*" &&
            Array.isArray(tags) &&
            tags.length === 1 &&
            tags[0] === tag &&
            typeof id === "string" &&
            id
          )
            ids.push(id);
        }
        if (page.length < pageSize) return ids;
      }
    }
    return { attributes, findActive };
  }

  return {
    async heartbeat(series: unknown) {
      const response = await request("POST", seriesPath, series);
      const errors = field(response, "errors");
      if (Array.isArray(errors) && errors.length) throw new Error("Datadog rejected the heartbeat");
    },
    async stop(owner: string) {
      const { attributes, findActive } = ownerDowntime(owner);
      if ((await findActive()).length) return;
      const data = field(
        await request("POST", downtimePath, { data: { attributes, type: "downtime" } }),
        "data"
      );
      if (typeof field(data, "id") !== "string") throw new Error("Datadog returned no downtime ID");
    },
    async start(owner: string) {
      const { findActive } = ownerDowntime(owner);
      for (const id of await findActive())
        await request("DELETE", `${downtimePath}/${encodeURIComponent(id)}`);
    },
  };
}

if (import.meta.main) {
  try {
    const client = datadogMonitoring({
      intake: process.env.DD_API_KEY,
      downtime: process.env.DD_DOWNTIME_TOKEN,
    });
    const op = Bun.argv[2];
    switch (op) {
      case "heartbeat":
        await client.heartbeat(await Bun.stdin.json());
        break;
      case "start":
      case "stop": {
        const owner = Bun.argv[3];
        if (!owner) throw new Error("Missing GitHub login");
        await client[op](owner);
        break;
      }
      default:
        throw new Error("Unknown Datadog monitoring action");
    }
  } catch (error) {
    console.error(error instanceof Error ? error.message : "Datadog request failed");
    process.exitCode = 1;
  }
}
