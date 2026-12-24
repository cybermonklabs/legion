import { readFileSync, realpathSync, statSync } from "node:fs";
import { mkdir, rename, writeFile } from "node:fs/promises";
import path from "node:path";
import { isStepRole } from "@legion/contracts";
import { SESSION_ID_PATH_SEGMENT } from "@legion/envoy-client/dispatch-session-directory";
import { killGroup } from "@legion/envoy-client/process-group";

const UUID = "[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}";
export const JJ_CONFIG_PATH_TIMEOUT_MS = 10_000;
const TOP_LEVEL_TRANSCRIPT = new RegExp(`^\\d{4}-\\d{2}-\\d{2}T[\\d-]+Z_(${UUID})\\.jsonl$`);
const ATTRIBUTION_OVERLAY = /^omp-attribution-.*\.toml$/;
const ISSUE_KEY = /^[A-Z][A-Z0-9]{1,9}-[0-9]+$/;
const PANE_EMAIL = /^[^\s\p{Cc}"'\\@]+@[^\s\p{Cc}"'\\]+$/u;
const FIRST_RAW_CODE = 0x20;
const DEL_CODE = 0x7f;
const CONTROLLER_ROLE = "controller";
const JJ_REVERT_PARTS = [
  `'Revert "' ++ description.first_line() ++ '"' ++ "\\n"`,
  `"\\n"`,
  `"This reverts commit " ++ commit_id ++ ".\\n"`,
];
const HOLDS_ROLE_LINE = `trailers.any(|t| t.key() == "Legion-Role")`;

type Trailer = readonly [key: string, value: string];

export function sessionIdFromTranscript(sessionFile: string): string | undefined {
  return TOP_LEVEL_TRANSCRIPT.exec(path.basename(sessionFile))?.[1];
}

export function resolvedWorkspace(workspace: string | undefined): string | undefined {
  if (!workspace) return undefined;
  try {
    return realpathSync(workspace);
  } catch {
    return undefined;
  }
}

export function resolvedRepository(workspace: string | undefined): string | undefined {
  const root = resolvedWorkspace(workspace);
  if (root === undefined) return undefined;
  const store = path.join(root, ".jj", "repo");
  try {
    const named = statSync(store).isDirectory() ? store : readFileSync(store, "utf8").trim();
    return named === "" ? undefined : realpathSync(path.resolve(path.join(root, ".jj"), named));
  } catch {
    return undefined;
  }
}

function tomlBasicString(value: string): string | undefined {
  for (let at = 0; at < value.length; at += 1) {
    const code = value.charCodeAt(at);
    if (code < FIRST_RAW_CODE || code === DEL_CODE) return undefined;
  }
  return `"${value.replaceAll("\\", "\\\\").replaceAll('"', '\\"')}"`;
}

function isTrailerRole(role: string | undefined): role is string {
  return role !== undefined && (isStepRole(role) || role === CONTROLLER_ROLE);
}

function isPaneEmail(email: string | undefined): email is string {
  return email !== undefined && PANE_EMAIL.test(email);
}

function commitTrailers(trailers: readonly Trailer[]): string {
  return `commit_trailers = '"${trailers.map(([key, value]) => `${key}: ${value}`).join("\\n")}"'\n`;
}

function templatesTable(pair: readonly Trailer[], email: string | undefined): string {
  const revert = [
    ...JJ_REVERT_PARTS,
    `"\\n"`,
    ...pair.map(([key, value]) => `"${key}: ${value}\\n"`),
  ];
  const legionSource =
    email === undefined ? HOLDS_ROLE_LINE : `(${HOLDS_ROLE_LINE} || author.email() == "${email}")`;
  const missing = pair.map(([key, value]) => {
    const held = `trailers.any(|t| t.key() == "${key}" && t.value() == "${value}")`;
    return `    if(!${held}, "${key}: ${value}\\n"),\n`;
  });
  return (
    "[templates]\n" +
    commitTrailers(pair) +
    `revert_description = '''\nconcat(\n${revert.map((part) => `  ${part},\n`).join("")})\n'''\n` +
    `duplicate_description = '''\nconcat(\n  description,\n  if(description && ${legionSource}, concat(\n` +
    `    if(!trailers, "\\n"),\n${missing.join("")}  )),\n)\n'''\n`
  );
}

function scopeTable(
  pair: readonly Trailer[],
  issueKey: string | undefined,
  repository: string | undefined
): string {
  if (issueKey === undefined || !ISSUE_KEY.test(issueKey) || !repository) return "";
  const scopedTo = tomlBasicString(repository);
  if (scopedTo === undefined) return "";
  return (
    `\n[[--scope]]\n--when.repositories = [${scopedTo}]\n[--scope.templates]\n` +
    commitTrailers([...pair, ["Dispatch", issueKey]])
  );
}

function withoutOverlays(chain: string): string {
  return chain
    .split(":")
    .filter((entry) => entry && !ATTRIBUTION_OVERLAY.test(path.basename(entry)))
    .join(":");
}

export async function userConfigChain(
  timeoutMs = JJ_CONFIG_PATH_TIMEOUT_MS,
  env: NodeJS.ProcessEnv = process.env,
  giveUp?: AbortSignal
): Promise<string | undefined> {
  try {
    const child = Bun.spawn(["jj", "config", "path", "--user"], {
      detached: true,
      env,
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
    const exited = child.exited.finally(() => killGroup(child.pid));
    const completed = Promise.all([
      exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    const stdout = await new Promise<string | undefined>((resolve) => {
      const stop = () => {
        clearTimeout(timer);
        killGroup(child.pid);
        resolve(undefined);
      };
      const timer = setTimeout(stop, timeoutMs);
      if (giveUp?.aborted) stop();
      giveUp?.addEventListener("abort", stop, { once: true });
      void completed.then(
        ([code, output]) => {
          clearTimeout(timer);
          giveUp?.removeEventListener("abort", stop);
          resolve(code === 0 ? output : undefined);
        },
        () => {
          clearTimeout(timer);
          giveUp?.removeEventListener("abort", stop);
          resolve(undefined);
        }
      );
    });
    if (stdout === undefined) return undefined;
    const paths = stdout.split("\n").filter(Boolean);
    return paths.length > 0 ? paths.join(":") : undefined;
  } catch {
    return undefined;
  }
}

export interface PaneAttribution {
  readonly issueKey?: string;
  readonly repository?: string;
  readonly role?: string;
  readonly email?: string;
}

export async function exportJjSessionAttribution(
  sessionId: string,
  stateDir: string,
  options: PaneAttribution & {
    env?: NodeJS.ProcessEnv;
    resolveBase?: () => Promise<string | undefined>;
  } = {}
): Promise<string | undefined> {
  const {
    issueKey,
    repository,
    role,
    email,
    env = process.env,
    resolveBase = userConfigChain,
  } = options;
  if (!SESSION_ID_PATH_SEGMENT.test(sessionId)) return undefined;
  const overlay = path.join(stateDir, `omp-attribution-${sessionId}.toml`);
  // biome-ignore-start lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access
  const active = env["JJ_CONFIG"];
  if (active?.split(":").includes(overlay)) return active;
  const base = (active ? withoutOverlays(active) : "") || (await resolveBase());
  if (!base) return undefined;
  const pair: Trailer[] = [["Omp-Session", sessionId]];
  if (isTrailerRole(role)) pair.push(["Legion-Role", role]);
  const contents =
    templatesTable(pair, isPaneEmail(email) ? email : undefined) +
    scopeTable(pair, issueKey, repository);
  try {
    await mkdir(stateDir, { recursive: true });
    const tmp = `${overlay}.${process.pid}.tmp`;
    await writeFile(tmp, contents);
    await rename(tmp, overlay);
    const chain = `${base}:${overlay}`;
    env["JJ_CONFIG"] = chain;
    return chain;
  } catch {
    env["JJ_CONFIG"] = base;
    return undefined;
  }
  // biome-ignore-end lint/complexity/useLiteralKeys: see above
}

export function paneAttributionOptions(env: NodeJS.ProcessEnv): PaneAttribution {
  // biome-ignore-start lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access
  const issueKey = env["LEGION_ISSUE_TRAILER"];
  const repository = resolvedRepository(env["LEGION_WORKSPACE"]);
  const role = env["LEGION_ROLE"];
  const email = env["JJ_EMAIL"];
  // biome-ignore-end lint/complexity/useLiteralKeys: see above
  return {
    ...(issueKey ? { issueKey } : {}),
    ...(repository ? { repository } : {}),
    ...(isTrailerRole(role) ? { role } : {}),
    ...(isPaneEmail(email) ? { email } : {}),
  };
}
