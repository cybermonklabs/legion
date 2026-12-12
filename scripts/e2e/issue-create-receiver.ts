// Credential and CLI half of issue_create_receiver_e2e_test.go. Credentials stay on stdin or
// in private scratch. Stdout holds only structured evidence; no upstream diagnostic is printed.
import { createHash, generateKeyPairSync } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { z } from "zod";
import { DEVICE_LOGIN_FILE_VAR } from "../../packages/cipher-client/src/device-login-file";
import {
  BROKER_URL_VAR,
  brokerTokenClient,
  IDENTITY_DEVICE_LOGIN,
  IDENTITY_KUBERNETES,
  IDENTITY_VAR,
  KEY_DIR_VAR,
  MACHINE_TOKEN_FILE_VAR,
  ROLE_KEY_FILE,
} from "../../packages/cipher-client/src/environment";
import { PERSON_TRADE_VAR } from "../../packages/cipher-client/src/signins";
import type { BrokerTokenClient } from "../../packages/cipher-client/src/token-client";

const input = z
  .object({
    root: z.string(),
    private: z.string(),
    dispatch: z.string(),
    proxy: z.string(),
    broker: z.string(),
    person: z.string(),
    cookie: z.string(),
    apiToken: z.string(),
    registrarToken: z.string(),
    podEnrollment: z.string(),
    roleSubjectFile: z.string(),
    setting: z.string().optional(),
  })
  .parse(await Bun.stdin.json());
const cli = join(input.root, "packages/envoy-client/bin/dispatch.ts");
const secretFile = join(input.private, "secrets.json");
const issueSchema = z.object({
  key: z.string(),
  title: z.string(),
  parent: z.string().nullable().optional(),
});
const tokenSchema = z.object({ id: z.string(), name: z.string(), scopes: z.array(z.string()) });
const objectSchema = z.object({
  code: z.string().optional(),
  error: z.string().optional(),
  detail: z.string().optional(),
  record_id: z.string().optional(),
  dispatch_scopes: z.array(z.string()).nullable().optional(),
  token: z.string().optional(),
  id: z.string().optional(),
  scopes: z.array(z.string()).optional(),
  key: z.string().optional(),
  issues: z.array(issueSchema).optional(),
  total: z.number().optional(),
});
const wireSchema = z.object({
  status: z.number(),
  code: z.string(),
  names_scope: z.boolean(),
  path: z.string().optional(),
});
type Wire = z.infer<typeof wireSchema>;
type Env = Record<string, string>;
const secrets = new Set<string>();
if (process.argv[2] !== "seed") {
  for (const secret of z.array(z.string()).parse(JSON.parse(await readFile(secretFile, "utf8"))))
    secrets.add(secret);
}
let failures = 0;
let stage = "client-setup";
const clients: BrokerTokenClient[] = [];
function record(assertion: string, ok: boolean, evidence: unknown = {}): void {
  if (!ok) failures++;
  console.log(JSON.stringify({ assertion, ok, evidence }));
}
function need(ok: unknown, assertion: string): asserts ok {
  if (!ok) {
    record(assertion, false);
    throw new Error("receiver prerequisite failed");
  }
}
async function keepSecret(secret: string): Promise<void> {
  if (secret) secrets.add(secret);
  await writeFile(secretFile, JSON.stringify([...secrets]), { mode: 0o600 });
}
async function privateJSON(name: string, value: unknown): Promise<void> {
  await writeFile(join(input.private, name), JSON.stringify(value), { mode: 0o600 });
}
async function request(target: string, method: string, headers: HeadersInit, body?: unknown) {
  const response = await fetch(target, {
    method,
    headers: {
      ...Object.fromEntries(new Headers(headers)),
      ...(body === undefined ? {} : { "Content-Type": "application/json" }),
    },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    signal: AbortSignal.timeout(30_000),
    redirect: "manual",
  });
  const text = await response.text();
  const data: unknown = text === "" ? {} : JSON.parse(text);
  return { response, data };
}
async function browser(method: string, path: string, body?: unknown) {
  return request(input.proxy + path, method, { Cookie: input.cookie, Origin: input.proxy }, body);
}
function environment(session: string): Env {
  return {
    PATH: process.env.PATH ?? "",
    HOME: input.private,
    TMPDIR: input.private,
    XDG_CONFIG_HOME: input.private,
    XDG_DATA_HOME: input.private,
    DISPATCH_URL: input.proxy,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: session,
  };
}
function personEnvironment(): Env {
  return {
    ...environment("receiver-person"),
    DISPATCH_TOKEN_BROKER: "1",
    [BROKER_URL_VAR]: input.broker,
    [IDENTITY_VAR]: IDENTITY_DEVICE_LOGIN,
    [DEVICE_LOGIN_FILE_VAR]: join(input.private, "person-login.json"),
  };
}
function roleEnvironment(): Env {
  return {
    ...environment("receiver-role"),
    DISPATCH_TOKEN_BROKER: "1",
    [BROKER_URL_VAR]: input.broker,
    [IDENTITY_VAR]: IDENTITY_KUBERNETES,
    [MACHINE_TOKEN_FILE_VAR]: input.roleSubjectFile,
    [KEY_DIR_VAR]: join(input.private, "role-key"),
    [PERSON_TRADE_VAR]: "off",
  };
}
async function runCLI(args: string[], env: Env, approve?: (code: string) => Promise<void>) {
  const child = Bun.spawn([process.execPath, cli, ...args], {
    cwd: input.private,
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  let stdout = "";
  let approved = false;
  const timer = setTimeout(() => child.kill(), 90_000);
  const read = (async () => {
    const reader = child.stdout.getReader();
    const decoder = new TextDecoder();
    try {
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        stdout += decoder.decode(value, { stream: true });
        const code = /and enter the code ([A-Z0-9]+-[A-Z0-9]+)/.exec(stdout)?.[1];
        if (approve && code && !approved) {
          approved = true;
          await approve(code);
        }
      }
    } catch {
      child.kill();
      throw new Error("CLI sign-in failed; output withheld");
    }
  })();
  const stderr = new Response(child.stderr).text();
  try {
    const [exit] = await Promise.all([child.exited, read]);
    return { exit, text: stdout + (await stderr) };
  } finally {
    clearTimeout(timer);
    if (child.exitCode === null) {
      child.kill();
      await child.exited;
    }
  }
}
async function brokerClient(env: Env, session: string) {
  const made = await brokerTokenClient(env, session);
  need(made, "real-broker-client-configured");
  clients.push(made.client);
  const token = await made.client.token(AbortSignal.timeout(30_000), { waitForReady: true });
  await keepSecret(token.accessToken);
  return made.client;
}
async function authenticated(
  client: BrokerTokenClient | string,
  method: string,
  path: string,
  body?: unknown
) {
  if (typeof client === "string")
    return request(input.dispatch + path, method, { Authorization: `Bearer ${client}` }, body);
  const token = await client.token(AbortSignal.timeout(30_000));
  await keepSecret(token.accessToken);
  const proof = await client.key.proof({
    method,
    url: input.proxy + path,
    accessToken: token.accessToken,
  });
  return request(
    input.dispatch + path,
    method,
    { Authorization: `DPoP ${token.accessToken}`, DPoP: proof },
    body
  );
}
async function introspect(client: BrokerTokenClient, label: string, expected: string[]) {
  const token = await client.token(AbortSignal.timeout(30_000));
  const response = await fetch(`${input.broker}/v1/oauth/introspect`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${input.apiToken}`,
      "Content-Type": "application/x-www-form-urlencoded",
    },
    body: new URLSearchParams({ token: token.accessToken }),
    signal: AbortSignal.timeout(30_000),
  });
  const data = z
    .object({
      scope: z.string().optional(),
      active: z.boolean(),
      person: z.string().optional(),
      session: z.string().optional(),
    })
    .parse(await response.json());
  const scopes = data.scope?.split(" ").filter(Boolean).sort() ?? [];
  const ok =
    response.status === 200 &&
    data.active &&
    JSON.stringify(scopes) === JSON.stringify([...expected].sort()) &&
    data.person === input.person;
  record(`${label}-real-credential-scopes`, ok, {
    status: response.status,
    scopes,
    session: data.session,
  });
  need(ok, `${label}-credential-prerequisite`);
}
async function whoami(
  label: string,
  client?: BrokerTokenClient | string,
  expected?: string[],
  fatalScopeMismatch = true
) {
  const answer =
    client === undefined
      ? await browser("GET", "/api/v1/whoami")
      : await authenticated(client, "GET", "/api/v1/whoami");
  const identity = z
    .object({
      kind: z.enum(["user", "agent"]),
      login: z.string().optional(),
      owner: z.string().nullable().optional(),
      scopes: z.array(z.string()),
      session: z.string().nullable().optional(),
    })
    .parse(answer.data);
  const scopes = [...identity.scopes].sort();
  const samePerson = (identity.kind === "user" ? identity.login : identity.owner) === input.person;
  const exactScopes =
    expected === undefined || JSON.stringify(scopes) === JSON.stringify([...expected].sort());
  const validIdentity = answer.response.status === 200 && samePerson;
  record(`${label}-whoami`, validIdentity && exactScopes, {
    status: answer.response.status,
    kind: identity.kind,
    person: identity.kind === "user" ? identity.login : identity.owner,
    scopes,
    session: identity.session,
  });
  need(validIdentity, `${label}-whoami-prerequisite`);
  if (fatalScopeMismatch) need(exactScopes, `${label}-whoami-prerequisite`);
}
async function listIssues() {
  const { response, data } = await browser("GET", "/api/v1/issues?project=RCVR&limit=200");
  const page = objectSchema.parse(data);
  need(
    response.status === 200 && page.issues && page.total !== undefined && page.total <= 200,
    "read-whole-issue-list-after-operation"
  );
  return page.issues.map((issue) => ({
    key: issue.key,
    title: issue.title,
    parent: issue.parent ?? null,
  }));
}
async function unrelatedPublicProjectRead() {
  const { response, data } = await browser("GET", "/api/v1/projects");
  const projects = z.array(z.object({ key: z.string() })).safeParse(data);
  const projectKeys = projects.success ? projects.data.map((project) => project.key) : [];
  record("unrelated-public-project-read", response.status === 200 && projectKeys.includes("RCVR"), {
    status: response.status,
    project_keys: projectKeys,
  });
}
async function counts() {
  const response = await fetch(`${input.proxy}/__receiver/counts`, {
    signal: AbortSignal.timeout(30_000),
  });
  need(response.status === 200, "read-durable-issue-link-event-counts");
  return z.record(z.string(), z.number()).parse(await response.json());
}
async function cliCreates() {
  const response = await fetch(`${input.proxy}/__receiver/creates`, {
    signal: AbortSignal.timeout(30_000),
  });
  need(response.status === 200, "read-actual-cli-wire-results");
  return z.array(wireSchema).parse(await response.json());
}

async function seed() {
  stage = "real-cli-sign-in";
  // The Go fixture obtained the browser cookie through OIDC. The CLI gets its own consented
  // credential: person+p0 alone, never the browser's implicitly complete model scope set.
  const login = await runCLI(
    [
      "login",
      "--device",
      "--person",
      input.person,
      "--scope",
      "person,p0",
      "--reason",
      "Receiver permission check",
    ],
    personEnvironment(),
    async (code) => {
      const lookup = await browser("POST", "/api/v1/credential-requests/machine-lookup", { code });
      const pending = objectSchema.parse(lookup.data);
      need(lookup.response.status === 200 && pending.record_id, "real-consent-lookup");
      need(
        JSON.stringify(pending.dispatch_scopes?.slice().sort()) ===
          JSON.stringify(["p0", "person"]),
        "real-consent-requested-person-p0-only"
      );
      const approved = await browser(
        "POST",
        `/api/v1/credential-requests/${pending.record_id}/approve`,
        { code, scopes: ["person", "p0"] }
      );
      need(approved.response.status === 200, "real-consent-approve-person-p0-only");
    }
  );
  need(login.exit === 0, "real-dispatch-login-completes");
  const loginFile = z
    .object({ key: z.string(), refresh_token: z.string(), access_token: z.string().optional() })
    .parse(JSON.parse(await readFile(join(input.private, "person-login.json"), "utf8")));
  for (const value of [loginFile.key, loginFile.refresh_token, loginFile.access_token])
    if (value) await keepSecret(value);
  const person = await brokerClient(personEnvironment(), "receiver-person");
  await introspect(person, "person", ["person", "p0"]);
  await whoami("minting-browser");
  await whoami("consented-person", person, ["person", "p0"]);

  stage = "real-personal-token-mint";
  // Mint as the same person's real OIDC browser session: the token API requires approve,
  // which a consented Dispatch CLI sign-in intentionally cannot hold.
  // All pre-migration rows are actual API mints, including a credential holding no scope.
  for (const [name, scopes] of [
    ["p0-only", ["p0"]],
    ["person-only", ["person"]],
    ["no-scopes", []],
    ["person-approve", ["person", "approve"]],
    ["all-old", ["person", "approve", "p0"]],
  ] as const) {
    const minted = await browser("POST", "/api/v1/me/agent-tokens", { name, scopes });
    const token = objectSchema.parse(minted.data);
    need(minted.response.status === 201 && token.token, `real-api-mint-${name}`);
    await keepSecret(token.token);
    need(JSON.stringify(token.scopes) === JSON.stringify(scopes), `real-api-stores-${name}-scopes`);
    if (name === "p0-only") {
      await writeFile(join(input.private, "p0-token"), token.token, { mode: 0o600 });
      await privateJSON("p0-token-metadata.json", { id: token.id, name, scopes });
    }
    record(`real-api-mint-${name}`, true, {
      status: minted.response.status,
      id: token.id,
      name,
      scopes: token.scopes,
    });
  }
  const project = await browser("POST", "/api/v1/projects", {
    key: "RCVR",
    name: "Receiver proof",
    default_assignee: input.person,
  });
  need(project.response.status === 201, "real-api-create-public-project");
  const parent = await browser("POST", "/api/v1/issues", {
    project: "RCVR",
    title: "Receiver proof parent",
    force: true,
  });
  const afterParent = await listIssues();
  const parentIssue = objectSchema.parse(parent.data);
  need(
    parent.response.status === 201 &&
      parentIssue.key &&
      afterParent.some((issue) => issue.key === parentIssue.key),
    "seed-parent-is-visible"
  );
  record("seed-parent-is-visible", true, {
    status: parent.response.status,
    code: parentIssue.code ?? "",
    issues_after: afterParent,
  });
  await privateJSON("parent.json", { key: parentIssue.key });

  stage = "real-issue-pod-registration";
  const roleDirectory = join(input.private, "role-key");
  await mkdir(roleDirectory, { mode: 0o700 });
  const { privateKey, publicKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const pem = privateKey.export({ type: "pkcs8", format: "pem" }).toString();
  await keepSecret(pem);
  await writeFile(join(roleDirectory, ROLE_KEY_FILE), pem, { mode: 0o600 });
  const jwk = publicKey.export({ format: "jwk" });
  const thumbprint = createHash("sha256")
    .update(JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y }))
    .digest("base64url");
  const registered = await request(
    `${input.broker}/v1/oauth/exchange/pod-sessions`,
    "POST",
    { Authorization: `Bearer ${input.registrarToken}` },
    { pod_token: input.podEnrollment, session: "receiver-role", thumbprint, generation: 1 }
  );
  need(
    registered.response.status === 200 || registered.response.status === 201,
    "real-broker-register-role-key"
  );
  const role = await brokerClient(roleEnvironment(), "receiver-role");
  await introspect(role, "issue-pod", []);
  await unrelatedPublicProjectRead();
}

async function matrix() {
  stage = "receiver-matrix";
  const person = await brokerClient(personEnvironment(), "receiver-person");
  const role = await brokerClient(roleEnvironment(), "receiver-role");
  await introspect(person, "person", ["person", "p0"]);
  await introspect(role, "issue-pod", []);
  const personal = await readFile(join(input.private, "p0-token"), "utf8");
  await keepSecret(personal);
  // Dispatch scope mismatches still fail the run, but a valid identity reaches create probes.
  await whoami("minting-browser");
  await whoami(
    "consented-person",
    person,
    [
      "inbox",
      "asks",
      "messages",
      "people",
      "subscribers",
      "documents",
      "comments",
      "credentials",
      "claims",
      "results",
      "issue-create",
      "p0",
    ],
    false
  );
  await whoami("personal-p0", personal, ["p0"], false);
  await whoami("issue-pod", role, [], false);
  const meta = tokenSchema.parse(
    JSON.parse(await readFile(join(input.private, "p0-token-metadata.json"), "utf8"))
  );
  const listed = await browser("GET", "/api/v1/me/agent-tokens");
  const tokenRows = z.array(tokenSchema).parse(listed.data);
  const ownedToken = tokenRows.find((row) => row.id === meta.id);
  need(listed.response.status === 200 && ownedToken, "personal-token-ownership-prerequisite");
  record("personal-token-is-owned-and-p0-alone", JSON.stringify(ownedToken.scopes) === '["p0"]', {
    status: listed.response.status,
    id: ownedToken.id,
    scopes: ownedToken.scopes,
  });
  const parent = z
    .object({ key: z.string() })
    .parse(JSON.parse(await readFile(join(input.private, "parent.json"), "utf8"))).key;
  let serial = 0;
  const rows = [
    { name: "person", client: person, env: personEnvironment(), session: "receiver-person" },
    {
      name: "p0-only",
      client: personal,
      env: {
        ...environment("receiver-personal"),
        DISPATCH_TOKEN_FILE: join(input.private, "p0-token"),
      },
      session: "receiver-personal",
    },
    { name: "issue-pod", client: role, env: roleEnvironment(), session: "receiver-role" },
  ];
  for (const row of rows) {
    for (const path of ["v1", "v2", "cli-external"]) {
      for (const child of [false, true]) {
        serial++;
        const title = `Receiver ${input.setting} ${row.name} ${path} ${child ? "child" : "root"}`;
        const [beforeList, beforeCounts] = await Promise.all([listIssues(), counts()]);
        const want = input.setting === "on" && row.name !== "person" ? 403 : 201;
        let wire: Wire;
        let cliOK = true;
        if (path === "cli-external") {
          const mark = (await cliCreates()).length;
          const args = [
            "issue",
            "--project",
            "RCVR",
            "--title",
            title,
            "--external",
            `example/receiver#${input.setting === "unset" ? 100 : input.setting === "off" ? 200 : 300}${serial}`,
            "--force",
          ];
          if (child) args.push("--parent", parent);
          const ran = await runCLI(args, row.env);
          const sent = (await cliCreates()).slice(mark);
          wire = sent[0] ?? { status: 0, code: "", names_scope: false };
          cliOK =
            sent.length === 1 &&
            (want === 201
              ? ran.exit === 0
              : ran.exit !== 0 &&
                ran.text.includes("ISSUE_CREATE_SCOPE_REQUIRED") &&
                ran.text.includes("issue-create"));
        } else {
          const body = {
            project: "RCVR",
            title,
            force: true,
            ...(child ? { parent } : {}),
            actor: { kind: "session", id: row.session },
          };
          const sent = await authenticated(row.client, "POST", `/api/${path}/issues`, body);
          const answer = objectSchema.parse(sent.data);
          wire = {
            status: sent.response.status,
            code: answer.code ?? "",
            names_scope: String(answer.error ?? answer.detail ?? "").includes("issue-create"),
          };
        }
        // Always read after each operation, including unexpected success under a control.
        const [afterList, afterCounts] = await Promise.all([listIssues(), counts()]);
        const created = afterList.filter(
          (issue) => !beforeList.some((before) => before.key === issue.key)
        );
        const untouched =
          JSON.stringify(beforeList) === JSON.stringify(afterList) &&
          JSON.stringify(beforeCounts) === JSON.stringify(afterCounts);
        const outcome =
          want === 201
            ? created.length === 1 &&
              created[0]?.title === title &&
              created[0]?.parent === (child ? parent : null)
            : wire.code === "ISSUE_CREATE_SCOPE_REQUIRED" && wire.names_scope && untouched;
        record(
          `${input.setting}-${row.name}-${path}-${child ? "child" : "root"}`,
          wire.status === want && outcome && cliOK,
          {
            ...wire,
            expected_status: want,
            cli_ok: cliOK,
            before_counts: beforeCounts,
            after_counts: afterCounts,
            issues_after: afterList,
          }
        );
      }
    }
  }
  await unrelatedPublicProjectRead();
}

try {
  if (process.argv[2] === "seed") await seed();
  else if (process.argv[2] === "matrix") await matrix();
  else need(false, "known-driver-mode");
} catch {
  record(`${stage}-completed`, false);
} finally {
  for (const client of clients) client.close();
}
process.exitCode = failures === 0 ? 0 : 1;
