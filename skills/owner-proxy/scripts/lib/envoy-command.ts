import { request } from "node:http";
import { basename } from "node:path";
import type { CommandResult } from "./commands.ts";
import { loopbackOrigin, readPrivateAttestation } from "./report-destination.ts";

type Env = Readonly<Record<string, string | undefined>>;

type EnvoyCommand = { role: string } | { target: string; message: string };

function commandOf(args: readonly string[], stdin?: string): EnvoyCommand {
  const [action, ...flags] = args;
  if (action === "role" && flags.length === 1 && flags[0] && !flags[0].startsWith("-"))
    return { role: flags[0] };
  const target = flags[2];
  if (
    action === "send" &&
    flags.length === 3 &&
    flags[0] === "--message-file" &&
    flags[1] === "-" &&
    target &&
    !target.startsWith("-") &&
    stdin !== undefined
  )
    return { target, message: stdin };
  throw new Error("Unsupported owner proxy Envoy operation");
}

function isolated(env: Env): boolean {
  return (
    env.NODE_ENV === "test" ||
    env.BUN_ENV === "test" ||
    env.OWNER_PROXY_ISOLATED_ENVOY_ATTESTATION !== undefined ||
    env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION !== undefined ||
    env.OWNER_PROXY_SHADOW_DISPATCH_ORIGIN !== undefined
  );
}

function liveAttested(env: Env): boolean {
  if (isolated(process.env) || isolated(env)) return false;
  const url = URL.parse(env.ENVOY_URL ?? "");
  const session = process.env.OMP_SESSION_ID;
  if (
    !url ||
    !["http:", "https:"].includes(url.protocol) ||
    env.ENVOY_URL !== url.origin ||
    process.env.ENVOY_URL !== url.origin ||
    !session ||
    session !== env.OMP_SESSION_ID
  )
    return false;
  return (
    readPrivateAttestation(process.env.OWNER_PROXY_LIVE_ENVOY_ATTESTATION, 512) ===
    `${session}\n${url.origin}`
  );
}

function result(code: number, stdout = "", stderr = ""): CommandResult {
  return { code, stdout, stderr, timedOut: false };
}

function fixtureRequest(
  origin: string,
  path: string,
  timeoutMs: number,
  body?: object
): Promise<{ status: number; text: string }> {
  const { promise, resolve, reject } = Promise.withResolvers<{ status: number; text: string }>();
  const outgoing = request(new URL(path, origin), {
    method: body ? "POST" : "GET",
    agent: false,
    signal: AbortSignal.timeout(timeoutMs),
    ...(body && { headers: { "content-type": "application/json" } }),
  });
  outgoing.on("response", async (response) => {
    try {
      const chunks: Buffer[] = [];
      for await (const chunk of response) chunks.push(chunk);
      resolve({ status: response.statusCode ?? 0, text: Buffer.concat(chunks).toString("utf8") });
    } catch (error) {
      reject(error);
    }
  });
  outgoing.on("error", reject);
  outgoing.end(body ? JSON.stringify(body) : undefined);
  return promise;
}

async function fixtureCommand(origin: string, command: EnvoyCommand, timeoutMs: number) {
  if ("role" in command) {
    const reply = await fixtureRequest(
      origin,
      `/v1/roles/${encodeURIComponent(command.role)}`,
      timeoutMs
    );
    if (reply.status !== 200) return result(1, "", reply.text);
    const holder = JSON.parse(reply.text)?.holder;
    return typeof holder === "string" && holder ? result(0, holder) : result(1);
  }
  const { target, message } = command;
  const direct = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(target);
  const path = direct ? "/v1/messages/send" : "/v1/messages/publish";
  const address = direct ? { target_session: target } : { topic: target };
  const reply = await fixtureRequest(origin, path, timeoutMs, { ...address, message });
  if (reply.status === 200) return result(0, reply.text);
  return result(
    1,
    "",
    `Fixture Envoy answered POST ${path} with HTTP ${reply.status}, ${reply.text}`
  );
}

export async function admitEnvoyCommand(
  cmd: readonly string[],
  env: Env,
  timeoutMs: number,
  stdin?: string
): Promise<CommandResult | undefined> {
  if (basename(cmd[0] ?? "") !== "envoy") return;
  const command = commandOf(cmd.slice(1), stdin);
  const origin = loopbackOrigin(process.env.OWNER_PROXY_ISOLATED_ENVOY_URL);
  const attested = readPrivateAttestation(process.env.OWNER_PROXY_ISOLATED_ENVOY_ATTESTATION);
  if (origin && origin === loopbackOrigin(attested)) {
    return fixtureCommand(origin, command, timeoutMs);
  }
  if (liveAttested(env)) return;
  return { ...result("role" in command ? 1 : 0), envoyStubbed: true };
}
