import { field } from "./json.ts";

const intakeURL = new URL("https://api.us3.datadoghq.com/api/v2/series");

type DatadogFetch = (url: URL, init: RequestInit) => Promise<Response>;

export function datadogMonitoring(keys: { intake?: string }, send: DatadogFetch = fetch) {
  return {
    async heartbeat(series: unknown) {
      const response = await send(intakeURL, {
        method: "POST",
        redirect: "error",
        signal: AbortSignal.timeout(10_000),
        headers: { "DD-API-KEY": keys.intake ?? "", "Content-Type": "application/json" },
        body: JSON.stringify(series),
      });
      if (!response.ok) {
        await response.body?.cancel();
        throw new Error(`Datadog POST ${intakeURL.pathname} returned HTTP ${response.status}`);
      }
      const errors = response.status === 204 ? undefined : field(await response.json(), "errors");
      if (Array.isArray(errors) && errors.length) throw new Error("Datadog rejected the heartbeat");
    },
  };
}

if (import.meta.main) {
  try {
    if (Bun.argv[2] !== "heartbeat") throw new Error("Unknown Datadog monitoring action");
    await datadogMonitoring({ intake: process.env.DD_API_KEY }).heartbeat(await Bun.stdin.json());
  } catch (error) {
    console.error(error instanceof Error ? error.message : "Datadog request failed");
    process.exitCode = 1;
  }
}
