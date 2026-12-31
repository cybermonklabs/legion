import { captureCommand, ghAnswer } from "./commands.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";

export async function github(path: string): Promise<unknown> {
  const env = { ...process.env };
  for (const key of ["GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"])
    delete env[key];
  const result = await captureCommand(
    ["gh", "api", "--hostname", "github.com", "--include", "--method", "GET", path],
    { env, timeoutMs: 30_000 }
  );
  const response = ghAnswer(result.stdout, result.code);
  if (response.status === 404 || response.status === 410)
    throw new UnreadableDispatchFact(`GitHub GET ${path} returned ${response.status}`);
  if (response.status < 200 || response.status >= 300)
    throw new Error(`GitHub GET ${path} returned ${response.status}`);
  if (typeof response.body === "string")
    throw new Error(`GitHub GET ${path} did not return a JSON review`);
  return response.body;
}
