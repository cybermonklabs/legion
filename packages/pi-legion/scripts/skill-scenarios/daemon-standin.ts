#!/usr/bin/env bun
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { appendFile } from "node:fs/promises";
import path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import {
  LegionControllerGrantRequest,
  LegionControllerNoticeRequest,
  LegionControllerNoticeResponse,
  LegionHealthResponse,
  LegionStateResponse,
} from "@legion/contracts/legion-api";
import { type ZodSafeParseResult, z } from "zod";
import pkg from "../../package.json";
import { badRequestPath, goPathSegments } from "./go-request-path";
import { LaunchAnswer, positive, type StandinLogLine } from "./scored-runs-contracts";

const GRANT_TTL_MS = 60_000;
const USAGE =
  "usage: bun daemon-standin.ts <port> <log file> <boot token file> <project key> controller [--label <checkout>] [--notices <launch answer>]";

function refuse(message: string): never {
  console.error(message);
  process.exit(2);
}

const words = Bun.argv.slice(2);
const firstOption = words.findIndex((word) => word.startsWith("--"));
const positional = firstOption < 0 ? words : words.slice(0, firstOption);
const [portArg, logFile, bootTokenFile, project, form, ...rest] = positional;
if (form !== "controller" || rest.length > 0) refuse(USAGE);
const options: { notices?: string; label?: string } = {};
const optionWords = firstOption < 0 ? [] : words.slice(firstOption);
const take = (option: string): string => {
  const value = optionWords.shift();
  if (value === undefined || value.startsWith("--")) refuse(`${option} needs a value; ${USAGE}`);
  return value;
};
while (optionWords.length > 0) {
  const option = optionWords.shift() ?? "";
  switch (option) {
    case "--label":
      options.label = take(option);
      break;
    case "--notices":
      options.notices = take(option);
      break;
    default:
      refuse(`${option} is no option of the stand-in; ${USAGE}`);
  }
}

const startedAt = new Date().toISOString();

const LabelPlugin = z.object({
  legion: z.object({ daemonApiVersion: positive.optional() }).optional(),
});

const DAEMON_CONTRACT = String(
  options.label === undefined ? daemonContract(pkg, import.meta.dir) : labelContract(options.label)
);

function labelContract(checkout: string): number {
  const plugin = path.join(checkout, "packages", "pi-legion");
  const file = path.join(plugin, "package.json");
  try {
    return daemonContract(LabelPlugin.parse(JSON.parse(readFileSync(file, "utf8"))), plugin);
  } catch (error) {
    refuse(`--label ${checkout}: its plugin states no contract (${file}): ${error}`);
  }
}

const STATE = LegionStateResponse.parse({
  daemon: { project, schemaVersion: 1, boots: 1, firstBootAt: startedAt, startedAt },
  admission: { cap: 0, active: [], waiting: [], trees: [], blocked: [] },
  issues: {},
  pendingStatusWrites: [],
  heldOutboxRows: [],
  strandedClaims: [],
  wakesWaiting: [],
  capabilities: [],
  repositories: { live: [], withoutWebhookApp: [], caches: [] },
  settings: { worker_boot_timeout_seconds: 120 },
  consumers: [],
});

const HEALTH = LegionHealthResponse.parse({ status: "ok", project });

const DAEMON_CONTRACT_HEADER = "Legion-Daemon-Contract";

let bootText: string;
try {
  bootText = await Bun.file(bootTokenFile).text();
} catch (error) {
  refuse(`boot token file ${bootTokenFile} cannot be read: ${error}`);
}
const expectedBootToken = bootText.trim();
if (expectedBootToken.length === 0) refuse(`boot token file ${bootTokenFile} is empty`);

const grants = new Map<string, { readonly expiresAt: number }>();

function json(status: number, body: unknown): Response {
  return Response.json(body, { status });
}

function forbidden(message: string): Response {
  return json(403, { error: message });
}

function failure(status: number, code: string, message: string): Response {
  return json(status, { code, error: message });
}

function stringField(body: unknown, key: string): string | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const value = (body as Record<string, unknown>)[key];
  return typeof value === "string" ? value : undefined;
}

function parseBody<T>(
  schema: string,
  result: ZodSafeParseResult<T>
): { readonly data: T } | { readonly refusal: Response } {
  return result.success
    ? { data: result.data }
    : { refusal: json(400, { error: `the body is no ${schema}: ${result.error.message}` }) };
}

function resolveGrant(grantId: string): Response | undefined {
  const grant = grants.get(grantId);
  if (!grant || grant.expiresAt <= Date.now()) return forbidden("Invalid or expired grant");
  return undefined;
}

interface Answer {
  readonly response: Response;
  readonly mintedGrantId?: string;
}

async function handle(route: string, body: unknown): Promise<Answer> {
  switch (route) {
    case "/legion/v1/grants": {
      const parsed = parseBody(
        "LegionControllerGrantRequest",
        LegionControllerGrantRequest.safeParse(body)
      );
      if ("refusal" in parsed) return { response: parsed.refusal };
      if (parsed.data.secret !== expectedBootToken) {
        return { response: forbidden("Invalid session secret") };
      }
      const grantId = randomUUID();
      const expiresAt = Date.now() + GRANT_TTL_MS;
      grants.set(grantId, { expiresAt });
      return {
        response: json(200, { grantId, expiresAt: new Date(expiresAt).toISOString() }),
        mintedGrantId: grantId,
      };
    }
    case "/legion/v1/controller/notice":
      return { response: await controllerNotice(body) };
    default:
      return { response: json(404, { error: `no route for ${route}` }) };
  }
}

const OUTBOX_NUMBER_MOST = 9_223_372_036_854_775_807n;

function outboxKeyRow(key: string): { id: bigint; row: string | undefined } | undefined {
  const parts = /^legion-outbox:([1-9][0-9]*)(?::([1-9][0-9]*)(?::r([1-9][0-9]*))?)?$/.exec(key);
  if (parts?.[1] === undefined) return undefined;
  const id = BigInt(parts[1]);
  if (parts.slice(1).some((part) => part !== undefined && BigInt(part) > OUTBOX_NUMBER_MOST)) {
    return undefined;
  }
  return { id, row: parts[2] === undefined ? undefined : `legion-outbox:${parts[1]}:${parts[2]}` };
}

async function controllerNotice(body: unknown): Promise<Response> {
  const parsed = parseBody(
    "LegionControllerNoticeRequest",
    LegionControllerNoticeRequest.safeParse(body)
  );
  if ("refusal" in parsed) return parsed.refusal;
  const { grantId, key } = parsed.data;
  const asked = outboxKeyRow(key);
  if (asked === undefined) {
    return failure(
      400,
      "INVALID_KEY",
      "key must be an outbox key, legion-outbox:<id>:<created_at>"
    );
  }
  const refused = resolveGrant(grantId);
  if (refused) return refused;
  let published: LaunchAnswer["published"] = [];
  if (options.notices !== undefined) {
    try {
      published = LaunchAnswer.parse(JSON.parse(await Bun.file(options.notices).text())).published;
    } catch (error) {
      return failure(
        500,
        "NOTICE_READ_FAILED",
        `the launch answer --notices names, ${options.notices}, cannot be read: ${error}`
      );
    }
  }
  const kept = published.find((each) =>
    asked.row === undefined
      ? outboxKeyRow(each.key)?.id === asked.id
      : outboxKeyRow(each.key)?.row === asked.row
  );
  if (kept?.issue === undefined || kept.notice === undefined) {
    return failure(
      404,
      "NOTICE_NOT_FOUND",
      `this daemon published no notice to its project's controller under ${key}, or no longer keeps it`
    );
  }
  return json(
    200,
    LegionControllerNoticeResponse.parse({ issue: kept.issue, notice: kept.notice })
  );
}

async function answer(method: string, route: string, body: unknown): Promise<Answer> {
  if (goPathSegments(route) === undefined) return { response: badRequestPath() };
  if (method === "POST") return handle(route, body);
  if (method === "GET" && route === "/healthz") {
    return {
      response: Response.json(HEALTH, { headers: { [DAEMON_CONTRACT_HEADER]: DAEMON_CONTRACT } }),
    };
  }
  if (method === "GET" && route === "/legion/v1/state") return { response: json(200, STATE) };
  return { response: json(404, { error: `no route for ${method} ${route}` }) };
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: Number(portArg),
  idleTimeout: 0,
  async fetch(request) {
    const route = new URL(request.url).pathname;
    let body: unknown;
    if (request.method === "POST") {
      try {
        body = await request.json();
      } catch {
        body = undefined;
      }
    }
    const { response, mintedGrantId } = await answer(request.method, route, body);
    const grantId = stringField(body, "grantId");
    const sessionId = stringField(body, "sessionId");
    const line: StandinLogLine = {
      at: new Date().toISOString(),
      path: route,
      status: response.status,
      ...(grantId === undefined ? {} : { grantId }),
      ...(sessionId === undefined ? {} : { sessionId }),
      ...(mintedGrantId === undefined ? {} : { mintedGrantId }),
    };
    await appendFile(logFile, `${JSON.stringify(line)}\n`);
    return response;
  },
});

console.log(`listening on http://127.0.0.1:${server.port}`);
