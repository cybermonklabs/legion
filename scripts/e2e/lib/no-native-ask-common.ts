import { mkdir, readFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { blocks, type Fields, fields, text } from "./live-conversation-runtime";

export type Stack = {
  url: string;
  listener: string;
  nats: string;
  person: string;
  issue: string;
  tokenFile: string;
};

export type Rig = {
  root: string;
  work: string;
  stack: Stack;
  path: string;
};

export function requireCase(condition: unknown, message: string): asserts condition {
  if (!condition) throw new Error(message);
}

export function envValue(name: string): string {
  const value = process.env[name];
  requireCase(value, `Set ${name}`);
  return value;
}

export function quote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

export async function sessionEnv(rig: Rig, directory: string, dispatch: boolean) {
  const config = join(directory, "home/.config/legion/envoy.json");
  for (const path of [dirname(config), join(directory, "tmp"), join(directory, "cwd")]) {
    await mkdir(path, { recursive: true, mode: 0o700 });
  }
  await Bun.write(
    config,
    JSON.stringify({
      envoy: { url: rig.stack.listener, natsUrls: [rig.stack.nats] },
      dispatch: dispatch ? { enabled: true, serverUrl: rig.stack.url } : { enabled: false },
    })
  );
  return {
    PATH: rig.path,
    HOME: join(directory, "home"),
    TMPDIR: join(directory, "tmp"),
    ENVOY_CONFIG_FILE: config,
    ENVOY_URL: rig.stack.listener,
    ENVOY_NATS_URL: rig.stack.nats,
    ENVOY_HEARTBEAT_MS: "1000",
    TERM: "xterm-256color",
    LANG: "C.UTF-8",
    LEGION_ISSUE: rig.stack.issue,
    ...(dispatch ? { DISPATCH_URL: rig.stack.url, DISPATCH_TOKEN_FILE: rig.stack.tokenFile } : {}),
  };
}

export function askCommand(rig: Rig, marker: string): string {
  return `dispatch ask --issue ${quote(rig.stack.issue)} --question ${quote(marker)} --option 'Blue: The blue card.' --option 'Green: The green card.'`;
}

export async function inbox(rig: Rig, marker: string, expected: boolean): Promise<string> {
  const response = await fetch(`${rig.stack.url}/api/v1/inbox`, {
    headers: { "X-Dispatch-User": rig.stack.person },
    signal: AbortSignal.timeout(20_000),
  });
  requireCase(response.ok, `Dispatch Inbox returned HTTP ${response.status}`);
  const rows: unknown = await response.json();
  requireCase(Array.isArray(rows), "Dispatch Inbox did not return its ask list");
  const matches = blocks(rows).filter(
    (row) =>
      (row.question ?? fields(row.ask).question) === marker &&
      fields(row.issue).key === rig.stack.issue
  );
  requireCase(
    matches.length === Number(expected),
    `Dispatch Inbox has ${matches.length} asks for ${marker}, expected ${Number(expected)}`
  );
  if (!expected) return "inbox=absent";
  const id = text(matches[0]?.id ?? fields(matches[0]?.ask).id);
  requireCase(id, "Dispatch Inbox returned an ask without an ID");
  return `inbox=${id}`;
}

export type Case = { name: string; run(): Promise<string> };

export async function report(cases: Case[]): Promise<void> {
  requireCase(cases.length, "No cases were selected");
  let failures = 0;
  for (const { name, run } of cases) {
    try {
      console.log(`PASS ${name} ${await run()}`);
    } catch (error) {
      failures++;
      const message = error instanceof Error ? error.message : String(error);
      console.error(`FAIL ${name} ${message.replaceAll(/\s+/gu, " ")}`);
    }
  }
  if (failures) process.exitCode = 1;
}

export async function removeHook(file: string, matcher: string): Promise<void> {
  const contents: Fields = fields(JSON.parse(await readFile(file, "utf8")));
  const hooks = fields(contents.hooks);
  const before = blocks(hooks.PreToolUse);
  const after = before.filter((entry) => entry.matcher !== matcher);
  requireCase(
    before.length - after.length === 1,
    `Expected one PreToolUse matcher ${matcher} in ${file}`
  );
  hooks.PreToolUse = after;
  await Bun.write(file, `${JSON.stringify(contents, null, 2)}\n`);
}
