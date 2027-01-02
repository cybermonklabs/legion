import { appendFileSync, existsSync, mkdirSync, openSync, readFileSync } from "node:fs";
import { SQL } from "bun";

const need = (name: string) => {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is unset`);
  return value;
};
export const work = need("WORK");
export const databaseURL = need("DATABASE_URL");
const root = need("ROOT");
mkdirSync(`${work}/logs`, { recursive: true });
mkdirSync(`${work}/web-dist`, { recursive: true });
export const sql = new SQL(databaseURL, { max: 6, idleTimeout: 0, connectionTimeout: 30 });
const began = Date.now();
export function say(line: string) {
  const text = `[${((Date.now() - began) / 1000).toFixed(1)}s] ${line}`;
  console.log(text);
  appendFileSync(`${work}/drive.log`, `${text}\n`);
}
export const failures: string[] = [];
export function check(what: string, ok: boolean, detail = "") {
  say(`${ok ? "ok  " : "FAIL"} ${what}${detail ? `: ${detail}` : ""}`);
  if (!ok) failures.push(`${what}: ${detail}`);
}
export const sleep = (ms: number) => Bun.sleep(ms);

const token = "0123456789abcdef0123456789abcdef0123456789abcdef";
const key = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff";
const children: Bun.Subprocess[] = [];
process.on("exit", () => children.forEach((child) => child.kill("SIGKILL")));

function spawn(name: string, command: string[], env: Record<string, string>) {
  const log = openSync(`${work}/logs/${name}.log`, "a");
  const child = Bun.spawn(command, { env, stdin: "ignore", stdout: log, stderr: log });
  children.push(child);
  return child;
}

export class Server {
  child: Bun.Subprocess | undefined;
  cookie = "";
  url: string;
  constructor(
    readonly name: string,
    readonly binary: string,
    readonly port: number,
    readonly extra: Record<string, string> = {}
  ) {
    this.url = `http://127.0.0.1:${port}`;
  }
  ready = false;
  get up() {
    return this.child !== undefined && this.ready;
  }
  environment(extra: Record<string, string>) {
    return {
      PATH: process.env.PATH ?? "",
      TMPDIR: work,
      HOME: "/nonexistent",
      DATABASE_URL: databaseURL,
      DISPATCH_AGENT_TOKEN: token,
      DISPATCH_DEV_SIGNIN: "1",
      DISPATCH_DEV_SIGNIN_SHARED_KEY: key,
      DISPATCH_DEV_EMBEDDER: "1",
      DISPATCH_IDENTITY: "cookie",
      DISPATCH_INSECURE_COOKIE: "1",
      DISPATCH_LISTEN_HOST: "127.0.0.1",
      DISPATCH_PORT: String(this.port),
      DISPATCH_SERVER_URL: this.url,
      DISPATCH_WEB_DIST: `${work}/web-dist`,
      ENVOY_ACCOUNT_TOKEN_FILE: `${root}/packages/dispatch/e2e/fake-listener-account-token`,
      ENVOY_MACHINE_ID: "dispatch-local",
      ENVOY_URL: `http://127.0.0.1:${stubPort}`,
      NATS_URLS: natsURL,
      ...this.extra,
      ...extra,
    };
  }
  // The deployment's own step: the migrate command of this build, while another build serves.
  // 20270101135900_agreements_wait_for_key_fill refuses while the release before is in its key fill.
  async keyFillEnds() {
    for (let n = 0; n < 1500; n++) {
      const [{ open }] = await sql`select coalesce(string_agg(step, ', '), '') as open from unnest(array['artifact_versions', 'artifacts', 'asks', 'answer_agreements', 'decision_keeps']) step
        where exists (select from key_fills where started_at is not null and done_at is distinct from started_at) and not exists (select from key_fills where table_name = step and done_at is not null)`;
      if (!open) return;
      if (n === 0) say(`the key fill of the build before goes on: ${open}`);
      await sleep(200);
    }
    throw new Error("the key fill of the build before did not end in 300 s");
  }
  async migrate() {
    await this.keyFillEnds();
    const began = Date.now();
    const child = spawn(`${this.name}-migrate`, [this.binary, "migrate"], this.environment({}));
    const code = await child.exited;
    const log = readFileSync(`${work}/logs/${this.name}-migrate.log`, "utf8");
    if (code !== 0) throw new Error(`${this.name} migrate exited ${code}: ${log.slice(-3000)}`);
    return { began, ended: Date.now(), log };
  }
  async start(extra: Record<string, string> = {}) {
    const began = Date.now();
    this.child = spawn(this.name, [this.binary], this.environment(extra));
    const child = this.child;
    for (;;) {
      if (child.exitCode !== null) throw new Error(`${this.name} exited ${child.exitCode}: ${readFileSync(`${work}/logs/${this.name}.log`, "utf8").slice(-3000)}`);
      const answer = await fetch(`${this.url}/readyz`).catch(() => undefined);
      if (answer?.ok) break;
      if (Date.now() - began > 600_000) throw new Error(`${this.name} not ready after 600 s`);
      await sleep(200);
    }
    const signed = await fetch(`${this.url}/auth/_dev/signin?login=alice@example.com`, { redirect: "manual" });
    this.cookie = signed.headers.getSetCookie().map((line) => line.split(";")[0]).join("; ");
    if (!this.cookie.includes("dsession")) throw new Error(`${this.name} gave no session cookie: ${signed.status}`);
    this.ready = true;
    say(`${this.name} ready after ${Date.now() - began} ms`);
  }
  async stop(signal: "SIGTERM" | "SIGKILL" = "SIGTERM") {
    const child = this.child;
    if (!child) return;
    this.child = undefined;
    this.ready = false;
    child.kill(signal);
    await child.exited;
    say(`${this.name} stopped with ${signal}`);
  }
  async call(method: string, path: string, body?: unknown) {
    const response = await fetch(this.url + path, {
      method,
      headers: { Cookie: this.cookie, Origin: this.url, "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await response.text();
    let json: any;
    try {
      json = JSON.parse(text);
    } catch {}
    return { status: response.status, text, json };
  }
  async must(method: string, path: string, body?: unknown) {
    const answer = await this.call(method, path, body);
    if (answer.status >= 300) throw new Error(`${this.name} ${method} ${path} answered ${answer.status}: ${answer.text.slice(0, 600)}`);
    return answer.json;
  }
}

let natsURL = "";
let stubPort = 0;
export async function startBus(natsd: string, port: number) {
  stubPort = port;
  spawn("stub", ["bun", `${import.meta.dir}/stub-envoy.ts`], { PATH: process.env.PATH ?? "", HOME: work, STUB_PORT: String(port) });
  spawn("nats", [natsd, "-envoy-stream", "-p", "-1", "-store_dir", `${work}/nats`], { PATH: process.env.PATH ?? "", HOME: work });
  for (let n = 0; ; n++) {
    const log = existsSync(`${work}/logs/nats.log`) ? readFileSync(`${work}/logs/nats.log`, "utf8") : "";
    const address = log.match(/Listening for client connections on (\S+:\d+)/)?.[1];
    if (address && log.includes("natsd: provisioned ENVOY_NOTIFICATIONS")) {
      natsURL = `nats://${address}`;
      return;
    }
    if (n > 300) throw new Error(`natsd: ${log}`);
    await sleep(200);
  }
}
