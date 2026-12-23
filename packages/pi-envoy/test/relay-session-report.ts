import { appendFileSync } from "node:fs";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { logger } from "@oh-my-pi/pi-utils";
import "../scripts/role-takeover/host-stub";
import { createStandInHost, processSessionContext, standInListenerFetch } from "./stand-in-host";

export interface RelaySessionReport {
  readonly notices: readonly string[];
  readonly lines: readonly string[];
  readonly epochs: readonly string[];
}

export async function runRelaySession(options: {
  readonly session: string;
  readonly env: Record<string, string | undefined>;
  readonly cwd: string;
  readonly waitFor?: string;
  readonly epochs?: { readonly file: string; readonly count: number };
}): Promise<RelaySessionReport> {
  const originalEnv = { ...process.env };
  const realFetch = globalThis.fetch;
  const lines: string[] = [];
  const notices: string[] = [];
  const epochs: string[] = [];
  const stopLog = logger.registerLogSink((entry) => {
    if (entry.message.startsWith("envoy:")) lines.push(entry.message);
  });
  const { entries, handlers, pi } = createStandInHost();
  const context = processSessionContext({
    sessionID: options.session,
    cwd: options.cwd,
    entries,
    notify: (message) => void notices.push(message),
  });
  try {
    for (const key of Object.keys(process.env)) delete process.env[key];
    for (const [key, value] of Object.entries(options.env)) {
      if (value !== undefined) process.env[key] = value;
    }
    process.env.LEGION_PROOF_DEADLINE_MS = String(Date.now() + Math.floor(timeLeft() / 2));
    globalThis.fetch = standInListenerFetch((pathname, body, input, init) => {
      if (pathname === "/v1/oauth/token") return realFetch(input, init);
      if (pathname === "/v1/interests/subscribe") {
        const { delivery } = body;
        if (typeof delivery === "object" && delivery !== null && "epoch" in delivery) {
          const { epoch } = delivery;
          if (typeof epoch === "string" && !epochs.includes(epoch)) {
            epochs.push(epoch);
            if (options.epochs !== undefined) {
              appendFileSync(options.epochs.file, `${JSON.stringify(epoch)}\n`);
            }
          }
        }
      }
      return undefined;
    });
    // Load the extension after installing the environment its entry point reads.
    const { default: envoyExtension } = await import("../extensions/envoy");
    await envoyExtension(pi as unknown as PiApi);
    const start = handlers.get("session_start");
    if (start === undefined) throw new Error("the extension registered no session_start handler");
    await settled("the Envoy session to start", start({}, context));
    const { waitFor } = options;
    if (waitFor !== undefined) {
      await until(`a notice or a line with ${JSON.stringify(waitFor)}`, () =>
        [...notices, ...lines].some((text) => text.includes(waitFor))
      );
    }
    const awaited = options.epochs?.count ?? 0;
    if (awaited > 0) await until(`${awaited} registration epochs`, () => epochs.length >= awaited);
    return { notices, lines, epochs };
  } finally {
    try {
      await handlers.get("session_shutdown")?.({}, context);
    } finally {
      stopLog();
      globalThis.fetch = realFetch;
      for (const key of Object.keys(process.env)) delete process.env[key];
      Object.assign(process.env, originalEnv);
    }
  }
}
