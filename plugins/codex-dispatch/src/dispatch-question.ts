import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, unlinkSync, writeFileSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import { findsCredentialPaths, ownDispatchCommand } from "@legion/envoy-client/codex-command-env";
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings";
import { z } from "zod";
import manifest from "../.codex-plugin/plugin.json" with { type: "json" };

const MAX_ANCESTORS = 16;

function procComm(pid: number): string | undefined {
  try {
    return readFileSync(`/proc/${pid}/comm`, "utf8").trim();
  } catch {
    return undefined;
  }
}

function procParent(pid: number): number | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const parent = Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]);
    return Number.isInteger(parent) ? parent : undefined;
  } catch {
    return undefined;
  }
}

export function codexProcessId(
  readComm: (pid: number) => string | undefined = procComm,
  readParent: (pid: number) => number | undefined = procParent,
  processParent = process.ppid
): number {
  let pid: number | undefined = processParent;
  for (let step = 0; pid !== undefined && pid > 1 && step < MAX_ANCESTORS; step++) {
    if (readComm(pid) === "codex") return pid;
    pid = readParent(pid);
  }
  return processParent;
}

const settings = [
  "HOME",
  ...manifest.mcpServers.dispatch.env_vars.filter(
    (name) => !name.startsWith("HOST_ABI_") && name !== "PLUGIN_DATA"
  ),
];
const defaults = ["PATH", "USER", "TMPDIR", "TEMP", "TMP", "LANG", "LC_ALL"];
function picked(names: string[], env: Readonly<Record<string, string | undefined>>) {
  const result: Record<string, string> = {};
  for (const name of names) {
    const v = env[name];
    if (v !== undefined) result[name] = v;
  }
  return result;
}
function processStart(pid: number): string | undefined {
  try {
    if (process.platform === "linux") {
      const raw = readFileSync(`/proc/${pid}/stat`, "utf8");
      const fields = raw.slice(raw.lastIndexOf(")") + 2).split(" ");
      return fields[0] === "Z" ? undefined : fields[19];
    }
    return (
      execFileSync("/bin/ps", ["-p", String(pid), "-o", "lstart="], {
        encoding: "utf8",
        timeout: 1000,
        env: { LC_ALL: "C", TZ: "UTC" },
        stdio: ["ignore", "pipe", "ignore"],
      }).trim() || undefined
    );
  } catch {
    return undefined;
  }
}
function key(session: string) {
  return createHash("sha256")
    .update(JSON.stringify([session, picked(settings, process.env)]))
    .digest("hex");
}
const owner = z.object({
  pid: z.number().int().positive(),
  started: z.string().min(1),
  defaults: z.record(z.string(), z.string()),
});
function directory(data: string) {
  return join(data, "dispatch-servers", String(codexProcessId()));
}
export function publishQuestionSettings(data: string, session: string, signal: AbortSignal) {
  if (signal.aborted || !isAbsolute(data)) return;
  const pid = process.pid,
    started = processStart(pid);
  if (!started) return;
  const dir = directory(data);
  const name = join(dir, `${key(session)}.${pid}.json`);
  try {
    mkdirSync(dir, { recursive: true, mode: 0o700 });
    writeFileSync(name, JSON.stringify({ pid, started, defaults: picked(defaults, process.env) }), {
      mode: 0o600,
      flag: "wx",
    });
  } catch {
    return;
  }
  signal.addEventListener(
    "abort",
    () => {
      try {
        unlinkSync(name);
      } catch {}
    },
    { once: true }
  );
}
function matchingServer(data: string, session: string) {
  const dir = directory(data),
    prefix = key(session) + ".";
  let names: string[];
  try {
    names = readdirSync(dir);
  } catch {
    return;
  }
  for (const name of names) {
    if (!name.startsWith(prefix)) continue;
    try {
      const record = owner.parse(JSON.parse(readFileSync(join(dir, name), "utf8")));
      if (name !== `${prefix}${record.pid}.json` || processStart(record.pid) !== record.started)
        continue;
      return { ...picked(settings, process.env), ...picked(defaults, record.defaults) };
    } catch {}
  }
  return;
}
const askInput = z.object({
  tool_name: z.enum([
    "request_user_input",
    "request_user_input_async",
    "send_message_to_user_async",
  ]),
  session_id: z.string().min(1),
  cwd: z.string().optional(),
});
export async function noNativeAsk(raw: unknown) {
  const parsed = askInput.safeParse(raw);
  const data = process.env["PLUGIN_DATA"],
    pluginDirectory = process.env["PLUGIN_ROOT"];
  if (
    !parsed.success ||
    !data ||
    !isAbsolute(data) ||
    !pluginDirectory ||
    !isAbsolute(pluginDirectory)
  )
    return;
  const { session_id: sessionId, tool_name: tool, cwd = process.cwd() } = parsed.data;
  const baseEnv = matchingServer(data, sessionId);
  if (!baseEnv || !findsCredentialPaths(baseEnv)) return;
  const home = baseEnv["CODEX_HOME"] || join(baseEnv["HOME"] ?? "", ".codex");
  if (!isAbsolute(home)) return;
  const file = sessionConfigFile("codex", baseEnv);
  const { env, isPinned } = await ownDispatchCommand(file, {
    baseEnv,
    home,
    sessionId,
    pluginDirectory,
  });
  const { dispatch } = await sessionDispatchSettings(file, env, {
    cwd: isPinned ? cwd : pluginDirectory,
    session: sessionId,
    tokenFiles: true,
  });
  if (!dispatch.enabled) return;
  try {
    await dispatch.credential.headers(
      "GET",
      `${dispatch.url}/api/v1/whoami`,
      sessionId,
      AbortSignal.timeout(15000)
    );
  } catch {
    return;
  }
  if (!matchingServer(data, sessionId)) return;
  const instead =
    tool === "send_message_to_user_async"
      ? "ask the person with `dispatch ask` instead, and give an update with `dispatch comment`. If that cannot post it, write to the person in your reply."
      : "ask the person with `dispatch ask` instead. If that cannot post the question, ask the person in your reply.";
  process.stdout.write(
    JSON.stringify({
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "deny",
        permissionDecisionReason: `${tool} is off because Dispatch is on in this directory: ${instead}`,
      },
    })
  );
}
