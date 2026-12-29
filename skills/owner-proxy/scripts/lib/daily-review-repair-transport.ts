import { captureCommand, dispatchApiAnswer } from "./commands.ts";
import { credentialFor, type ProxyConfig } from "./config.ts";
import {
  type ReviewRepairDelivery,
  type ReviewRepairRequest,
  sameLogin,
  text,
} from "./daily-review-repair-contract.ts";
import { field } from "./json.ts";

const credentialEnv = "OWNER_PROXY_REPAIR_BEARER";
const timeoutMs = 30_000;

export function dailyReviewRepairDelivery(
  config: ProxyConfig,
  review: Pick<ReviewRepairDelivery, "readComments">
): ReviewRepairDelivery {
  const session =
    process.env.OMP_SESSION_ID ??
    process.env.ENVOY_SESSION_ID ??
    process.env.CLAUDE_CODE_SESSION_ID ??
    "";
  return {
    session,
    readComments: review.readComments,
    async request(input) {
      const method = input.body ? (input.method ?? "POST") : "GET";
      const body = input.body && JSON.stringify(input.body);
      if (input.authority === "owner") {
        const repo = /^\/repos\/([\w.-]+\/[\w.-]+)\//.exec(input.path)?.[1];
        const secret = credentialFor(config, input.source, "write", repo?.split("/")[0]);
        if (!secret || !session || !body || (input.source === "github" && !repo)) {
          throw new Error("No configured broker credential or session for this repair write");
        }
        const live = {
          ...input,
          session,
          expected: input.source === "dispatch" ? config.owner.email : config.owner.github,
        };
        const result = await captureCommand(
          [
            "agent-secrets",
            `${secret}=${credentialEnv}`,
            "--wait",
            "0s",
            "--ttl",
            `${config.credentials.grant_ttl / 1_000}s`,
            ...(repo ? ["--target", repo] : []),
            "--reason",
            "Apply an authenticated owner correction at its confirmed source.",
            "--",
            process.execPath,
            import.meta.path,
          ],
          { timeoutMs, stdin: JSON.stringify(live) }
        );
        if (result.code !== 0)
          throw new Error(`Broker repair write has no response (exit ${result.code ?? "timeout"})`);
        return JSON.parse(result.stdout);
      }
      if (input.source === "dispatch") {
        const result = await captureCommand(
          [
            "dispatch",
            "api",
            "--path",
            input.path,
            ...(body ? ["--method", method, "--body-file", "-"] : []),
          ],
          { timeoutMs, stdin: body }
        );
        const answer = dispatchApiAnswer(result.code, result.stdout, result.stderr);
        if (answer.status !== 200)
          throw new Error(`Dispatch ${method} ${input.path} answered ${answer.status}`);
        return answer.body;
      }
      const result = await captureCommand(
        [
          "gh",
          "api",
          "--hostname",
          "github.com",
          "--method",
          method,
          input.path,
          ...(body ? ["--input", "-"] : []),
        ],
        { timeoutMs, stdin: body }
      );
      if (result.code !== 0)
        throw new Error(
          `GitHub ${method} ${input.path} has no response (exit ${result.code ?? "timeout"})`
        );
      return JSON.parse(result.stdout);
    },
  };
}

async function withOwnerCredential(
  input: ReviewRepairRequest & { session: string; expected: string }
) {
  const bearer = process.env[credentialEnv]?.trim();
  const server = input.source === "github" ? "https://api.github.com" : process.env.DISPATCH_URL;
  if (!bearer || !server || !input.session || !input.body || !input.key || !text(input.expected))
    throw new Error("Missing owner write input");
  const origin = new URL(server);
  const target = new URL(input.path, origin);
  if (
    target.origin !== origin.origin ||
    origin.protocol !== "https:" ||
    origin.username ||
    origin.password
  ) {
    throw new Error("Invalid owner write origin");
  }
  const headers: Record<string, string> = {
    Authorization: `Bearer ${bearer}`,
    Accept: input.source === "github" ? "application/vnd.github+json" : "application/json",
    "User-Agent": "owner-proxy",
  };
  const whoami = await fetch(
    new URL(input.source === "dispatch" ? "/api/v1/whoami" : "/user", origin),
    {
      headers,
      redirect: "error",
      signal: AbortSignal.timeout(timeoutMs / 2),
    }
  );
  if (!whoami.ok) throw new Error("Cannot confirm the broker credential owner");
  const identity = await whoami.json();
  const owner = field(identity, input.source === "dispatch" ? "owner" : "login");
  if (!sameLogin(owner, input.expected)) throw new Error("Broker credential owner mismatch");
  if (input.source === "dispatch") {
    const scopes = field(identity, "scopes");
    const bound = field(identity, "session");
    if (
      field(identity, "kind") !== "agent" ||
      !Array.isArray(scopes) ||
      !scopes.includes("person") ||
      (target.pathname.endsWith("/reviews") && !scopes.includes("approve")) ||
      (text(bound) && bound !== input.session)
    ) {
      throw new Error("Broker credential cannot act for this owner and session");
    }
    target.searchParams.set("session", input.session);
    headers["X-Owner-Proxy-Judge-Session"] = input.session;
    headers["Idempotency-Key"] = input.key;
  }
  const response = await fetch(target, {
    method: input.method ?? "POST",
    redirect: "error",
    signal: AbortSignal.timeout(timeoutMs / 2),
    headers: { ...headers, "Content-Type": "application/json" },
    body: JSON.stringify(input.body),
  });
  if (!response.ok) throw new Error(`Owner repair write answered ${response.status}`);
  return response.json();
}

if (import.meta.main) {
  try {
    console.log(JSON.stringify(await withOwnerCredential(JSON.parse(await Bun.stdin.text()))));
  } catch {
    process.exitCode = 1;
  }
}
