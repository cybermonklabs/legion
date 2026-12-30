import { createSign } from "node:crypto";
import { writeSync } from "node:fs";

export type AppRole = "implement" | "review";
export type AppLogins = Partial<Record<AppRole, string>>;
const appRoles: readonly AppRole[] = ["implement", "review"];
const roleWrites: Record<AppRole, string> = { implement: "contents", review: "pull_requests" };

const appCredentialFields = ["token_command", "private_key_command"] as const;

export interface AppCredentialSource {
  readonly appId: string;
  readonly kind: (typeof appCredentialFields)[number];
  readonly command: string;
}

function member(value: unknown, key: string): unknown {
  if (value === null || typeof value !== "object" || !(key in value)) return undefined;
  return Object.getOwnPropertyDescriptor(value, key)?.value;
}

export function appCredentialSources(
  text: string,
  roles: readonly AppRole[] = appRoles
): Partial<Record<AppRole, AppCredentialSource>> {
  const apps = member(Bun.YAML.parse(text), "github_apps");
  if (apps === undefined || apps === null || typeof apps !== "object") {
    throw new Error("the config has no github_apps");
  }
  const oneApp = member(apps, "one_app_for_both_roles") === true;
  const source = (asked: AppRole): AppCredentialSource => {
    const role =
      asked === "review" && oneApp && member(apps, "review") === undefined ? "implement" : asked;
    const app = member(apps, role);
    const appId = member(app, "app_id");
    if (typeof appId !== "string" && typeof appId !== "number") {
      throw new Error(`github_apps.${role}.app_id is not set`);
    }
    const configured = appCredentialFields.filter((field) => {
      const command = member(app, field);
      return typeof command === "string" && command !== "";
    });
    if (configured.length === 0) {
      throw new Error(
        `github_apps.${role} names its credential without a token_command or a private_key_command, the two sources this reads`
      );
    }
    if (configured.length > 1) {
      throw new Error(
        `github_apps.${role} names both a token_command and a private_key_command: an App configures exactly one credential source`
      );
    }
    const field = configured[0];
    return { appId: String(appId), kind: field, command: member(app, field) as string };
  };
  return Object.fromEntries(roles.map((role) => [role, source(role)]));
}

const natsSeedVariables = ["NATS_NKEY_SEED", "NATS_DAEMON_NKEY_SEED"];

const outputLimit = 1 << 20;
const commandLimitMs = 35 * 60 * 1000;
const DEFAULT_DRAIN_LIMIT_MS = 5000;
const MAX_DRAIN_LIMIT_MS = 2 ** 31 - 1;
let drainLimitMs = DEFAULT_DRAIN_LIMIT_MS;
const tokenPattern = /(gh[opsur]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})/g;
const loginPattern = /^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$/;
const unknownSecretPattern = /UNKNOWN_SECRET|does not serve a secret by this name to this session/;

export function redactTokens(text: string): string {
  return text.replace(tokenPattern, "[redacted]");
}

function writeAll(fd: number, text: string): void {
  const bytes = Buffer.from(text, "utf8");
  for (let written = 0; written < bytes.length; ) {
    let count: number;
    try {
      count = writeSync(fd, bytes, written);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "EAGAIN") return;
      Bun.sleepSync(1);
      continue;
    }
    if (count === 0) return;
    written += count;
  }
}

async function runCredentialCommand(
  field: string,
  command: string,
  kind: AppCredentialSource["kind"]
): Promise<string> {
  const env: Record<string, string | undefined> = { ...process.env };
  for (const name of natsSeedVariables) delete env[name];
  if (kind === "token_command") {
    for (const name of Object.keys(env)) {
      if (name.startsWith("LEGION_GITHUB_")) delete env[name];
    }
    env.LEGION_GITHUB_OWNER = "";
    env.LEGION_GITHUB_READ_ONLY = "";
  }
  let child: Bun.Subprocess<"ignore", "pipe", "pipe">;
  try {
    child = Bun.spawn(["sh", "-c", command], {
      env,
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
      detached: true,
    });
  } catch (error) {
    throw new Error(
      `${field} could not run: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  const drainWait = Promise.withResolvers<false>();
  let ended = "";
  const end = (why: string) => {
    if (ended !== "") return;
    ended = why;
    try {
      process.kill(-child.pid, "SIGKILL");
    } catch {
      child.kill("SIGKILL");
    }
    drainWait.resolve(false);
  };
  const deadline = setTimeout(
    () => end(`did not finish within ${commandLimitMs / 60000} minutes`),
    commandLimitMs
  );
  const decoder = new TextDecoder();
  let stderr = "";
  let stderrBytes = 0;
  let pendingLine = "";
  let blockedMs = 0;
  const relayLine = (line: string) => {
    const clean = redactTokens(line);
    const before = performance.now();
    writeAll(2, clean);
    blockedMs += performance.now() - before;
    stderr += clean;
  };
  const relay = (async () => {
    for await (const chunk of child.stderr) {
      if (ended !== "") continue;
      stderrBytes += chunk.byteLength;
      if (stderrBytes > outputLimit) {
        pendingLine = "";
        end(`wrote more than ${outputLimit} bytes to stderr`);
        continue;
      }
      pendingLine += decoder.decode(chunk, { stream: true });
      let newline = pendingLine.indexOf("\n");
      while (newline >= 0) {
        relayLine(pendingLine.slice(0, newline + 1));
        pendingLine = pendingLine.slice(newline + 1);
        newline = pendingLine.indexOf("\n");
      }
    }
    if (pendingLine !== "" && ended === "") relayLine(pendingLine);
  })();
  const chunks: Uint8Array[] = [];
  let size = 0;
  const collect = (async () => {
    for await (const chunk of child.stdout) {
      size += chunk.length;
      if (size > outputLimit) {
        end(`printed more than ${outputLimit} bytes, which no credential is`);
        continue;
      }
      chunks.push(chunk);
    }
  })();
  const status = await child.exited;
  const exitedAt = performance.now();
  const blockedAtExit = blockedMs;
  let drainTimer: ReturnType<typeof setTimeout> | undefined;
  const armDrain = (ms: number) => {
    drainTimer = setTimeout(() => {
      const left = exitedAt + drainLimitMs + (blockedMs - blockedAtExit) - performance.now();
      if (left <= 0) drainWait.resolve(false);
      else armDrain(left);
    }, ms);
  };
  armDrain(drainLimitMs);
  const drained = await Promise.race([
    Promise.all([relay, collect]).then(() => true),
    drainWait.promise,
  ]);
  clearTimeout(drainTimer);
  clearTimeout(deadline);
  if (!drained) end("exited while a process it started still held its output open");
  if (ended !== "") throw new Error(`${field} ${ended}`);
  if (status !== 0) {
    const failed = `${field} failed (exit ${status})`;
    throw new Error(stderr.trim() === "" ? failed : `${failed}: ${stderr.trim()}`);
  }
  return Buffer.concat(chunks).toString("utf8");
}

export function firstInstallationToken(output: string, field: string, now: Date): string {
  let release: unknown;
  try {
    release = JSON.parse(output.trim());
  } catch {
    release = undefined;
  }
  const installations = member(release, "installations");
  if (installations === null || typeof installations !== "object" || installations === undefined) {
    throw new Error(
      `${field} printed no release (want {"installations":{"<account>":{"installation_id":…,"token":…,"expires_at":…}}})`
    );
  }
  const owners = Object.keys(installations).sort((a, b) =>
    a.toLowerCase() < b.toLowerCase() ? -1 : a.toLowerCase() > b.toLowerCase() ? 1 : 0
  );
  if (owners.length === 0) throw new Error(`${field} released no installation`);
  for (const owner of owners) {
    if (!loginPattern.test(owner) || owner.search(tokenPattern) !== -1) {
      throw new Error(`${field} released an installation whose account is not a GitHub login`);
    }
    const entry = member(installations, owner);
    const id = member(entry, "installation_id");
    if (typeof id !== "number" && typeof id !== "string") {
      throw new Error(`${field} released ${owner}'s installation with no installation id`);
    }
    const token = member(entry, "token");
    const expires = member(entry, "expires_at");
    const at = typeof expires === "string" ? Date.parse(expires) : Number.NaN;
    if (typeof token !== "string" || token === "" || Number.isNaN(at)) {
      throw new Error(
        `${field} released ${owner}'s installation without a token and an RFC 3339 expires_at`
      );
    }
    if (at <= now.getTime()) {
      throw new Error(
        `${field} released ${owner}'s installation with a token that expired at ${expires}`
      );
    }
  }
  return member(member(installations, owners[0]), "token") as string;
}

async function githubRead(
  read: string,
  url: string,
  credential: string,
  init: RequestInit = {},
  scheme: "token" | "Bearer" = "token"
) {
  let response: Response;
  let body: string;
  try {
    response = await fetch(url, {
      ...init,
      headers: {
        Authorization: `${scheme} ${credential}`,
        Accept: "application/vnd.github+json",
        "User-Agent": "legion-e2e",
        ...(init.body === undefined ? {} : { "Content-Type": "application/json" }),
      },
      signal: AbortSignal.timeout(30_000),
    });
    body = await response.text();
  } catch (error) {
    const cause = error instanceof Error ? error.message : String(error);
    throw new Error(`${read}: GitHub did not answer (${cause})`);
  }
  const head = redactTokens(body.split(credential).join("<credential>")).slice(0, 300);
  if (!response.ok) throw new Error(`${read} answered ${response.status}: ${head}`);
  try {
    return { answer: JSON.parse(body) as unknown, head };
  } catch {
    return { answer: undefined, head };
  }
}

function appJwt(key: string, appId: string, now: Date, app: string, field: string): string {
  const part = (value: object) => Buffer.from(JSON.stringify(value), "utf8").toString("base64url");
  const issued = Math.floor(now.getTime() / 1000) - 60;
  const signed = `${part({ alg: "RS256", typ: "JWT" })}.${part({
    iss: appId,
    iat: issued,
    exp: issued + 9 * 60,
  })}`;
  try {
    return `${signed}.${createSign("RSA-SHA256").update(signed).sign(key, "base64url")}`;
  } catch {
    throw new Error(`${app}: ${field} printed no private key an App JWT can be signed with`);
  }
}

async function mintedInstallationToken(
  source: AppCredentialSource,
  app: string,
  field: string,
  base: string,
  now: () => Date
): Promise<string> {
  let key: string;
  try {
    key = (await runCredentialCommand(field, source.command, source.kind)).trim();
  } catch (error) {
    throw new Error(`${app}: ${error instanceof Error ? error.message : String(error)}`);
  }
  if (key === "") throw new Error(`${app}: ${field} produced empty output`);
  const jwt = appJwt(key, source.appId, now(), app, field);
  const read = `GET /app/installations as ${app}`;
  const listed = await githubRead(read, `${base}/app/installations`, jwt, {}, "Bearer");
  if (!Array.isArray(listed.answer)) {
    throw new Error(`${read} answered no list of installations: ${listed.head}`);
  }
  if (listed.answer.length === 0) {
    throw new Error(`${read} answered no installation: an App installed nowhere mints no token`);
  }
  const installation = member(listed.answer[0], "id");
  if (typeof installation !== "number" && typeof installation !== "string") {
    throw new Error(`${read} answered an installation with no id: ${listed.head}`);
  }
  const mint = `POST /app/installations/${installation}/access_tokens as ${app}`;
  const minted = await githubRead(
    mint,
    `${base}/app/installations/${encodeURIComponent(String(installation))}/access_tokens`,
    jwt,
    { method: "POST", body: JSON.stringify({ permissions: { metadata: "read" } }) },
    "Bearer"
  );
  const token = member(minted.answer, "token");
  if (typeof token !== "string" || token === "") {
    throw new Error(`${mint} answered no installation token: ${minted.head}`);
  }
  return token;
}

export async function appLogin(
  role: AppRole,
  source: AppCredentialSource,
  api: string,
  now: () => Date = () => new Date()
): Promise<string> {
  const app = `the ${role} App (app_id ${source.appId})`;
  const field = `github_apps.${role}.${source.kind}`;
  const base = api.replace(/\/+$/, "");
  const gave = source.kind === "token_command" ? `${field} released` : `${field}'s key minted`;
  let token: string;
  if (source.kind === "private_key_command") {
    token = await mintedInstallationToken(source, app, field, base, now);
  } else {
    try {
      token = firstInstallationToken(
        await runCredentialCommand(field, source.command, source.kind),
        field,
        now()
      );
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
      if (unknownSecretPattern.test(reason)) {
        const fix =
          role === "implement"
            ? "set LEGION_E2E_IMPLEMENT_APP_SECRET to the name of a github-app secret this deployment's broker holds for that App"
            : "the review App's credential is its own key rather than a broker secret, so set LEGION_E2E_REVIEW_APP_KEY_COMMAND to a command that prints that App's PEM private key and give the App the private_key_command that reads it";
        throw new Error(
          `${app}: the secrets broker serves no github-app secret under the name ${field} gives (UNKNOWN_SECRET): ${fix}`
        );
      }
      throw new Error(`${app}: ${reason}`);
    }
  }
  const viewer = await githubRead(`GraphQL viewer as ${app}`, `${base}/graphql`, token, {
    method: "POST",
    body: JSON.stringify({ query: "{viewer{login}}" }),
  });
  const login = member(member(member(viewer.answer, "data"), "viewer"), "login");
  if (typeof login !== "string" || login === "") {
    throw new Error(`GraphQL viewer as ${app} answered no login: ${viewer.head}`);
  }
  const slug = login.endsWith("[bot]") ? login.slice(0, -"[bot]".length) : "";
  if (slug === "") {
    throw new Error(`${app}: ${gave} a token that acts as ${login}, not an App's bot`);
  }
  const read = `GET /apps/${slug} as ${app}`;
  const { answer, head } = await githubRead(
    read,
    `${base}/apps/${encodeURIComponent(slug)}`,
    token
  );
  const id = member(answer, "id");
  if (typeof id !== "number" && typeof id !== "string") {
    throw new Error(`${read} answered no App id: ${head}`);
  }
  if (String(id) !== source.appId) {
    throw new Error(
      `${read} answered App id ${id}, want ${source.appId}: ${gave} another App's token`
    );
  }
  const permission = roleWrites[role];
  const granted = member(member(answer, "permissions"), permission);
  if (granted !== "write" && granted !== "admin") {
    throw new Error(
      `${read} answered permissions.${permission} ${JSON.stringify(granted ?? null)}, want write: the ${role} role's work needs it, so the App is not the ${role} App`
    );
  }
  return login;
}

function oneAppForBothRoles(text: string): boolean {
  return member(member(Bun.YAML.parse(text), "github_apps"), "one_app_for_both_roles") === true;
}

export async function appLogins(
  configPath: string,
  api: string,
  roles: readonly AppRole[] = appRoles
): Promise<AppLogins> {
  const text = await Bun.file(configPath).text();
  const sources = appCredentialSources(text, roles);
  const logins: AppLogins = {};
  for (const role of roles) {
    const source = sources[role];
    if (source !== undefined) logins[role] = await appLogin(role, source, api);
  }
  if (
    logins.implement !== undefined &&
    logins.implement === logins.review &&
    !oneAppForBothRoles(text)
  ) {
    throw new Error(
      `both github_apps roles are the App ${logins.review}: the workflow needs two, unless github_apps.one_app_for_both_roles is true`
    );
  }
  return logins;
}

function parseRoles(value: string): AppRole[] | undefined {
  const roles = value.split(",");
  const known = (role: string): role is AppRole => (appRoles as readonly string[]).includes(role);
  if (!roles.every(known) || new Set(roles).size !== roles.length) return undefined;
  return roles.filter(known);
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  let roles: AppRole[] | undefined = [...appRoles];
  if (args[0] === "--roles") {
    roles = parseRoles(args[1] ?? "");
    args.splice(0, 2);
  }
  const [configPath, api = "https://api.github.com"] = args;
  if (roles === undefined || configPath === undefined || configPath === "") {
    writeAll(
      2,
      "usage: bun scripts/e2e/lib/app-logins.ts [--roles <role>[,<role>]] <legion.yaml> [<GitHub API URL>]\n"
    );
    process.exit(2);
  }
  const drain = process.env.APP_LOGINS_DRAIN_MS;
  if (drain !== undefined) {
    if (!/^[1-9][0-9]{0,9}$/.test(drain) || Number(drain) > MAX_DRAIN_LIMIT_MS) {
      writeAll(
        2,
        `app-logins: APP_LOGINS_DRAIN_MS is '${drain}', not a whole number of milliseconds from 1 to ${MAX_DRAIN_LIMIT_MS}\n`
      );
      process.exit(2);
    }
    drainLimitMs = Number(drain);
  }
  try {
    writeAll(1, `${JSON.stringify(await appLogins(configPath, api, roles))}\n`);
    process.exit(0);
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    writeAll(2, `app-logins: ${message}\n`);
    process.exit(1);
  }
}
