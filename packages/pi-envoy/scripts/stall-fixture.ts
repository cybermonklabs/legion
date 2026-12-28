import { appendFileSync } from "node:fs";
import { logger } from "@oh-my-pi/pi-utils";

const logPath = process.env.STALL_FIXTURE_LOG ?? "";
const wedgeAt = Number(process.env.STALL_FIXTURE_WEDGE_AT ?? "0");

const record = (line: string): void => {
  if (logPath === "") return;
  appendFileSync(logPath, `${line}\n`);
};

const realFetch = globalThis.fetch;
type FetchInput = Parameters<typeof fetch>[0];
let registrations = 0;
globalThis.fetch = (async (input: FetchInput, init?: RequestInit): Promise<Response> => {
  const method = init?.method ?? (input instanceof Request ? input.method : "GET");
  const href = input instanceof Request ? input.url : String(input);
  const path = new URL(href, "http://fixture.invalid").pathname;
  if (method.toUpperCase() !== "POST" || path !== "/v1/interests/subscribe") {
    return await realFetch(input, init);
  }
  registrations += 1;
  if (registrations === wedgeAt) {
    record(`registration ${registrations} wedged`);
    await new Promise<never>(() => {});
  }
  record(`registration ${registrations}`);
  return await realFetch(input, init);
}) as typeof fetch;

logger.registerLogSink((event) => {
  if (event.level === "warn") record(`warn ${event.message}`);
});

export default function stallFixture(): void {
  record("fixture loaded");
}
