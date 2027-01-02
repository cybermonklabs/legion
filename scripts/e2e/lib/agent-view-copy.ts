import { chmodSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import type { Person } from "../agent-view-person";

const scripts = resolve(import.meta.dir, "..");
const root = resolve(scripts, "../..");

export const now = () => new Date().toISOString();
export const note = (...words: unknown[]) =>
  console.log(now(), ...words.map((each) => (typeof each === "string" ? each : JSON.stringify(each))));

export class Unknown extends Error {}

export async function output(argv: string[], env: Record<string, string> = {}): Promise<string> {
  const child = Bun.spawn(argv, {
    cwd: root,
    env: { ...process.env, ...env },
    stdio: ["ignore", "pipe", "pipe"],
  });
  const [out, err] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if ((await child.exited) === 0) return out;
  throw new Error(`${argv.slice(1, 5).join(" ")}: ${(err.trim() || out.trim()).slice(-600)}`);
}

export async function until<T>(what: string, seconds: number, met: () => Promise<T | undefined>) {
  const end = Date.now() + seconds * 1000;
  let why = "";
  while (Date.now() < end) {
    try {
      const got = await met();
      if (got !== undefined) return got;
      why = "";
    } catch (error) {
      why = `: ${error instanceof Error ? error.message : error}`;
    }
    await Bun.sleep(1000);
  }
  throw new Unknown(`${what} did not come within ${seconds} s${why}`);
}

type System = {
  person: string;
  dispatch: { url: string };
  daemon: { config: string; operatorTokenFile: string };
  hub?: { servers: string; seed_file: string };
};
export type Claim = {
  token: string;
  role: string;
  session: string;
  generation: number;
  state: string;
  locator?: { sandbox?: { namespace: string; name: string; container: string } };
};
type Pod = { name: string; uid: string; phase: string; ending: number | null };

export function daemons(): number[] {
  return readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .flatMap((pid) => {
      try {
        const [program, verb] = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0");
        return /(^|\/)legion$/.test(program) && verb === "start" ? [Number(pid)] : [];
      } catch {
        return [];
      }
    });
}

export type Live = { pid: number; name: string; role: string };
export function agents(): Live[] {
  return readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .flatMap((pid) => {
      try {
        const name = readFileSync(`/proc/${pid}/comm`, "utf8").trim();
        if (!/^(omp|claude|codex)/.test(name)) return [];
        let role = "?";
        try {
          const env = readFileSync(`/proc/${pid}/environ`, "utf8").split("\0");
          role = env.find((each) => each.startsWith("LEGION_ROLE="))?.slice(12) || "none";
        } catch {}
        return [{ pid: Number(pid), name, role }];
      } catch {
        return [];
      }
    });
}

export class Copy {
  issue = "";
  readonly system: System;
  /** The logs of the copy's pods, while the copy runs. */
  readonly logs: string;

  constructor(readonly out: string) {
    const file = process.env.AGENT_SYSTEM;
    if (!file) throw new Unknown("AGENT_SYSTEM names no copy");
    this.system = JSON.parse(readFileSync(file, "utf8")) as System;
    this.logs = join(dirname(file), "node/logs");
  }

  runner(...words: string[]) {
    const run = join(this.out, "run");
    return output([process.execPath, join(scripts, "staging-run.ts"), ...words, "--run-dir", run]);
  }

  async staging<T>(...words: string[]): Promise<T> {
    const said = await output([process.execPath, join(scripts, "agent-staging.ts"), ...words], {
      STAGING_RUN_MANIFEST: join(this.out, "run/manifest.json"),
    });
    return (said.trim() ? JSON.parse(said) : null) as T;
  }

  order = (...words: string[]) => this.staging<unknown>("do", this.issue, ...words);
  pods = () => this.staging<Pod[]>("read", this.issue, "pods");
  running = () => this.staging<unknown[]>("read", this.issue, "agents");

  async pod(): Promise<Pod | undefined> {
    return (await this.pods()).find(({ phase, ending }) => phase === "Running" && ending === null);
  }

  async claims(): Promise<Claim[]> {
    const { bind } = Bun.YAML.parse(readFileSync(this.system.daemon.config, "utf8")) as {
      bind: string;
    };
    const token = readFileSync(this.system.daemon.operatorTokenFile, "utf8").trim();
    const answer = await fetch(`http://${bind}:13370/legion/v1/operator/claims`, {
      headers: { authorization: `Bearer ${token}` },
    });
    if (!answer.ok) throw new Error(`the daemon's claims: HTTP ${answer.status}`);
    return ((await answer.json()) as { claims: Claim[] }).claims;
  }

  person(file: string, name: string): Person {
    const token = `user ${name}`;
    writeFileSync(join(this.out, file), `${token}\n`);
    return { dispatch: this.system.dispatch.url, token };
  }
}

export function program(file: string, words: string[]): string {
  const quoted = words.map((word) => `'${word.replaceAll("'", "'\\''")}'`).join(" ");
  writeFileSync(file, `#!/bin/sh\nexec ${quoted} "$@"\n`);
  chmodSync(file, 0o755);
  return file;
}
