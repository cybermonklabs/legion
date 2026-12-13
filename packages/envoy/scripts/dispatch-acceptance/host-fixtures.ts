import { hostTool } from "@legion/test-fixtures/host-tools";
import { holdRefusedPort } from "@legion/test-fixtures/refused-port";

export const bash = hostTool("bash") ?? "bash";
export const curl = hostTool("curl") ?? "curl";

export interface Run {
  code: number;
  stdout: string;
  stderr: string;
}

/** The script's last line on stdout, its verdict. */
export function verdict(run: Run): string {
  return run.stdout.trimEnd().split("\n").at(-1) ?? "";
}

/** One fake a host of fakes serves: the port it answers on, the record of every request it
 *  answered, in the order it answered them, and its stop. */
export interface Fake<Entry> {
  port: number;
  seen(): Promise<Entry[]>;
  /** Stops the host, which closes the fake's connections. A host that has gone already, as one a
   *  row's timeout killed, stops at once. */
  stop(): Promise<void>;
}

/** The start of a fake from `config`, each in a host process of its own, a process beside the test
 *  process that runs `program` as `bun <program>`. The program serves the control server of
 *  `fake-host-server.ts`: it prints that server's port on 127.0.0.1 as its first line on stdout and
 *  nothing after it; `POST /` with the config starts its one fake and answers `{ port }`, and
 *  `GET /seen` answers that fake's record. It exits once its stdin closes, so it never outlives the
 *  test process. `what` names the host in every error. The edge-refusal tests start the stand-in
 *  edges of `outside-edge-refusals-edge.ts` this way.
 *
 *  A host serves one fake, never the fakes of other rows, because Bun's test runner, once a row
 *  passes its timeout, kills every process a row of the file started that is still running (it
 *  prints `killed N dangling processes`), whichever row started it. So a host shared by the rows
 *  of a file dies with the first row that times out, and every row after it fails: in a run of
 *  `outside-edge-refusals.test.ts` with one shared host, at a load of 690 to 930, one row's
 *  script ran 129 s past its 90 s limit, and the 76 rows after it each read
 *  `the stand-in edge host did not answer`. Each row stops its own host, so a timeout kills only
 *  the hosts of the rows still running. */
export function fakeHost<Config, Entry>(
  program: string,
  what: string
): (config: Config) => Promise<Fake<Entry>> {
  return async (config) => {
    const child = Bun.spawn([process.execPath, program], {
      stdin: "pipe",
      stdout: "pipe",
      stderr: "inherit",
    });
    const stop = async () => {
      child.kill();
      await child.exited;
    };
    try {
      // Its first line on stdout is its control server's port, and it prints nothing after it.
      const reader = child.stdout.getReader();
      const decoder = new TextDecoder();
      let printed = "";
      while (!printed.includes("\n")) {
        const { done, value } = await reader.read();
        if (done) break;
        printed += decoder.decode(value, { stream: true });
      }
      await reader.cancel();
      const controlPort = Number(printed.split("\n")[0]);
      if (!(controlPort > 0)) {
        throw new Error(`${what} printed no port: ${JSON.stringify(printed)}`);
      }
      const call = async (path: string, init?: RequestInit) => {
        const named = `${init?.method ?? "GET"} ${path}`;
        let response: Response;
        try {
          response = await fetch(`http://127.0.0.1:${controlPort}${path}`, init);
        } catch (error) {
          // A host that has died or refuses: Bun's own error names neither the host nor the call,
          // and the test runner prints it beneath this one as the cause.
          throw new Error(`${what} did not answer ${named}`, { cause: error });
        }
        if (!response.ok) {
          throw new Error(
            `${what} answered ${named} with ${response.status}: ${await response.text()}`
          );
        }
        return response;
      };
      const started = await call("/", { method: "POST", body: JSON.stringify(config) });
      const { port } = (await started.json()) as { port: number };
      return {
        port,
        async seen() {
          return (await (await call("/seen")).json()) as Entry[];
        },
        stop,
      };
    } catch (error) {
      await stop();
      throw error;
    }
  };
}

/** A port that refuses a connection: 127.0.0.1 and a port the kernel chose, which this process
 *  holds bound and never listening for the rest of its life (`holdRefusedPort`, never released),
 *  and the kernel frees however the process ends. Every connection to it is refused, and no other
 *  process can bind it meanwhile, with or without `SO_REUSEADDR` or `SO_REUSEPORT`, so the closed
 *  target never reads REACHED because another process listens there. */
export async function closedPort(): Promise<number> {
  return holdRefusedPort().port;
}
