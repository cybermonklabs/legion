import type { FixtureCommandResult } from "./fixture-command-spawn.ts";

export async function dispatchRepairFixture(
  [command, ...args]: string[],
  stdin: string,
  env: NodeJS.ProcessEnv
): Promise<FixtureCommandResult> {
  const option = (name: string) => (args.includes(name) ? args[args.indexOf(name) + 1] : undefined);
  if (command === "comment" && option("--ref") === "dispatch://FIX-11") {
    const response = await fetch(new URL("/api/v1/issues/FIX-11/comments", env.DISPATCH_URL), {
      method: "POST",
      body: stdin,
    });
    if (!response.ok) return { code: 76 };
    return { code: 0, stdout: `${await response.text()}\n` };
  }
  const path = option("--path");
  if (command !== "api" || !path?.startsWith("/api/")) return { code: 74 };
  const method = option("--method") ?? "GET";
  const key = option("--idempotency-key");
  const typed = args.includes("--keyed-outcome");
  if (typed && (method !== "POST" || !key || option("--body-file") !== "-")) return { code: 75 };
  const target = new URL(path, env.DISPATCH_URL);
  if (
    typed &&
    target.searchParams.has("session") &&
    (target.searchParams.get("session") !== env.DISPATCH_SESSION_ID ||
      !env.DISPATCH_TOKEN ||
      env.OWNER_PROXY_ACT_CREDENTIAL)
  ) {
    return { code: 77 };
  }
  const response = await fetch(target, {
    method,
    headers: {
      "Fixture-Session": String(typed ? env.DISPATCH_SESSION_ID : env.OMP_SESSION_ID),
      ...(typed && { "Fixture-Keyed-Outcome": "1" }),
      ...(env.DISPATCH_TOKEN && { Authorization: `Bearer ${env.DISPATCH_TOKEN}` }),
      ...(key && { "Idempotency-Key": key }),
    },
    ...(method === "POST" && { body: stdin }),
  });
  if (typed && response.status === 409 && response.headers.get("Idempotency-Key") === key) {
    const { code } = (await response.json()) as { code?: string };
    if (code === "KEY_COMMITTED" || code === "KEY_IN_FLIGHT") {
      const status = code === "KEY_COMMITTED" ? "committed_no_receipt" : "in_flight";
      return { code: 0, stdout: `${JSON.stringify({ status })}\n` };
    }
    return { code: 76 };
  }
  if (typed && response.ok) {
    const status = response.headers.get("Idempotency-Replayed") === "?1" ? "replayed" : "created";
    return { code: 0, stdout: `${JSON.stringify({ status, receipt: await response.json() })}\n` };
  }
  if (typed && response.status === 403) {
    const reply = (await response.json().catch(() => null)) as { code?: string } | null;
    if (reply?.code === "FORBIDDEN") {
      return { code: 1, stdout: '{"status":"refused","code":"FORBIDDEN"}\n' };
    }
  }
  if (!response.ok) return { code: 1, stderr: `dispatch: status: ${response.status}\n` };
  return { code: 0, stdout: `${await response.text()}\n` };
}

if (import.meta.main) {
  const { code, stdout, stderr } = await dispatchRepairFixture(
    process.argv.slice(2),
    await Bun.stdin.text(),
    process.env
  );
  if (stdout) process.stdout.write(stdout);
  if (stderr) process.stderr.write(stderr);
  process.exitCode = code;
}
