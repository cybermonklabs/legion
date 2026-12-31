import { writeFileSync } from "node:fs";
import { appendFile } from "node:fs/promises";
import { join } from "node:path";
import type { CommandResult } from "../../../../skills/owner-proxy/scripts/lib/command-process.ts";

const artifact = "11111111-1111-4111-8111-111111111111";

export function ledgerSwitchSpec(directory: string, project: string, owner: string, at: string) {
  const path = join(directory, "approved-spec.json");
  const reads = `${path}.reads`;
  const event = (number: number) => ({
    seq: number,
    type: "artifact.approved",
    created_at: at,
    payload: {
      artifact_id: artifact,
      version: number,
      kind: "person",
      actor: { kind: "user", id: owner },
    },
  });
  const activate = (number: 1 | 2) => {
    writeFileSync(
      path,
      JSON.stringify({
        [`/api/v1/projects/${project}/artifacts/spec-md`]: {
          id: artifact,
          project,
          issue_key: null,
          slug: "spec-md",
          kind: "doc",
        },
        [`/api/v1/artifacts/${artifact}/events`]: number === 1 ? [event(1)] : [event(2), event(1)],
        [`/api/v1/artifacts/${artifact}/versions/${number}`]: {
          number,
          created_at: at,
          markdown: "Protect the rollback path.",
          blocks: [],
        },
      })
    );
  };
  activate(1);
  return { artifact, path, reads, activate };
}

export async function readLedgerSwitchSpec(fixture: string, cmd: string[]): Promise<CommandResult> {
  const [, command, flag, request] = cmd;
  if (!fixture || cmd.length !== 4 || command !== "api" || flag !== "--path" || !request) {
    return {
      code: 1,
      stdout: "",
      stderr: `Unexpected Dispatch command ${JSON.stringify(cmd)}`,
      timedOut: false,
    };
  }
  await appendFile(`${fixture}.reads`, `${request}\n`);
  const responses: Record<string, unknown> = await Bun.file(fixture).json();
  const path = request.split("?", 1)[0];
  if (!Object.hasOwn(responses, path)) {
    return { code: 1, stdout: "", stderr: `Unexpected guidance read: ${request}`, timedOut: false };
  }
  return { code: 0, stdout: JSON.stringify(responses[path]), stderr: "", timedOut: false };
}
