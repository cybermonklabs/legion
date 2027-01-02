import { afterEach } from "bun:test";
import { censusChildEnvironment } from "./census-child-environment.ts";

export function censusServers(): (answer: (request: Request) => Response) => string {
  const servers: Array<{ stop: (force?: boolean) => void }> = [];
  afterEach(() => {
    for (const server of servers.splice(0)) server.stop(true);
  });
  return (answer) => {
    const server = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: answer });
    servers.push(server);
    return `http://127.0.0.1:${server.port}`;
  };
}

export async function runCensus(
  home: string,
  script: string,
  args: readonly string[],
  environment: Record<string, string> = {}
): Promise<{ stdout: string; stderr: string; exitCode: number }> {
  const census = Bun.spawn([process.execPath, script, ...args], {
    env: censusChildEnvironment(home, environment),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(census.stdout).text(),
    new Response(census.stderr).text(),
    census.exited,
  ]);
  return { stdout, stderr, exitCode };
}
