import { spawn } from "node:child_process";
import { mkdirSync, openSync, readdirSync, readFileSync, rmSync, statSync } from "node:fs";
import { join } from "node:path";
import { type Json, get as read, post as write } from "./server.ts";

/** A failure of the trial's own machinery, which says nothing about a program under test. */
export class TrialFault extends Error {}

/** Asks one of the trial's own servers; a failure to do so is the trial's, not a program's. */
export async function ofTrial<T>(ask: () => Promise<T>): Promise<T> {
  try {
    return await ask();
  } catch (error) {
    throw new TrialFault(String(error), { cause: error });
  }
}

const get = (url: string) => ofTrial(() => read(url));
const post = (url: string, body: Json) => ofTrial(() => write(url, body));

/** Waits for `milliseconds`. */
export function sleep(milliseconds: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, milliseconds);
  return promise;
}

/**
 * Asks `check` again until it gives a value, and fails after `seconds`. A failed check counts as no value, but for a
 * failure of the trial itself.
 */
export async function until<T>(
  what: string,
  seconds: number,
  check: () => Promise<T | undefined | false | null>
): Promise<T> {
  const deadline = Date.now() + seconds * 1000;
  let last = "";
  while (Date.now() < deadline) {
    try {
      const value = await check();
      if (value !== undefined && value !== false && value !== null) return value;
    } catch (error) {
      if (error instanceof TrialFault) throw error;
      last = `: ${String(error)}`;
    }
    await sleep(200);
  }
  throw new Error(`${what} did not come within ${seconds} s${last}`);
}

/** One machine of the trial: a supervisor process that starts and kills programs and opens links it can cut. */
export class Machine {
  readonly name: string;
  readonly url: string;
  readonly address: string;

  constructor(name: string, url: string) {
    this.name = name;
    this.url = url;
    this.address = new URL(url).hostname;
  }

  /** Starts the supervisor of a machine on this host, and waits for its port. */
  static async local(name: string, directory: string, key: string): Promise<Machine> {
    mkdirSync(directory, { recursive: true, mode: 0o700 });
    const portFile = join(directory, "host.port");
    rmSync(portFile, { force: true });
    const output = openSync(join(directory, "host.log"), "a");
    const program = join(import.meta.dirname, "host.ts");
    const flags = [
      "--dir",
      directory,
      "--host",
      "127.0.0.1",
      "--port",
      "0",
      "--port-file",
      portFile,
      "--key",
      key,
    ];
    const child = spawn(process.execPath, [program, ...flags], {
      stdio: ["ignore", output, output],
    });
    process.once("exit", () => child.kill("SIGTERM"));
    const port = await until(`the port of machine ${name}`, 20, async () =>
      readFileSync(portFile, "utf8")
    );
    return new Machine(name, `http://127.0.0.1:${port}/${key}`);
  }

  /** The name of the host that the machine runs on. */
  async hostname(): Promise<string> {
    return String((await get(`${this.url}/machine`))["hostname"]);
  }

  /**
   * Copies the files below `directory` to the machine, where every program finds them at `../inputs`. The held-back
   * checks stay with the driver.
   */
  async give(directory: string): Promise<void> {
    const files = readdirSync(directory, { recursive: true, withFileTypes: true }).filter((entry) =>
      entry.isFile()
    );
    const body: Json = {};
    for (const entry of files) {
      const file = join(entry.parentPath, entry.name);
      if (entry.parentPath.endsWith("/check")) continue;
      body[file.slice(directory.length + 1)] = {
        text: readFileSync(file, "utf8"),
        mode: statSync(file).mode & 0o777,
      };
    }
    await post(`${this.url}/inputs`, body);
  }

  /** Starts a program, in place of an earlier one of the same name. */
  async start(
    name: string,
    argv: readonly string[],
    env: Record<string, string> = {}
  ): Promise<void> {
    await post(`${this.url}/programs/${name}`, { argv, env });
  }

  /** Kills a program and everything that it started with SIGKILL, and waits for their end. */
  async kill(name: string): Promise<void> {
    await post(`${this.url}/programs/${name}/kill`, {});
  }

  /** Asks a program to end by itself, and waits for its end. */
  async stop(name: string): Promise<void> {
    await post(`${this.url}/programs/${name}/stop`, {});
  }

  /** Reads whether a program runs, and how it ended. */
  status(name: string): Promise<Json> {
    return get(`${this.url}/programs/${name}`);
  }

  /** The SHA-256 hashes of files of the machine, by their absolute paths. */
  hashes(files: readonly string[]): Promise<Json> {
    return post(`${this.url}/hashes`, { files });
  }

  /** Reads a file below the machine's directory; a file that is not there reads as undefined. */
  async file(path: string): Promise<string | undefined> {
    return ((await get(`${this.url}/files/${path}`))["text"] as string | null) ?? undefined;
  }

  /** Waits until a program that records its port in the file `port` listens, and gives its base URL. */
  async listening(name: string, key: string, seconds = 60): Promise<string> {
    const port = await until(`the port of ${name} on ${this.name}`, seconds, () =>
      this.file(`${name}/port`)
    );
    return `http://${this.address}:${port}/${key}`;
  }

  /** Opens a link: a port of this machine's 127.0.0.1 that carries TCP to `host` and `port`. */
  async link(name: string, host: string, port: number): Promise<number> {
    return Number((await post(`${this.url}/links/${name}`, { host, port }))["port"]);
  }

  /**
   * Cuts a link. With `both`, its connections stay open and carry nothing. With `replies`, requests still pass, and
   * every reply is thrown away.
   */
  async cut(name: string, direction: "both" | "replies"): Promise<void> {
    await post(`${this.url}/links/${name}/cut`, { direction });
  }
}
