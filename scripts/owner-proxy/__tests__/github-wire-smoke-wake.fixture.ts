import { rename, writeFile } from "node:fs/promises";
import { resolve } from "node:path";
import { createReviewSource } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/source.ts";
import { createDeploymentSource } from "../../../skills/owner-proxy/scripts/kinds/deployments/source.ts";
import {
  type ProjectIndex,
  projectsForGitHub,
} from "../../../skills/owner-proxy/scripts/kinds/github/projects.ts";
import { githubRequest } from "../../../skills/owner-proxy/scripts/kinds/github/request.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import { registerSource } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { registerCommand, runCommand } from "../../../skills/owner-proxy/scripts/lib/cli.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { createLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fileBackend } from "../../../skills/owner-proxy/scripts/lib/ledger-file.ts";
import { wakeCommand } from "../../../skills/owner-proxy/scripts/lib/wake.ts";
import "./github-wire-wake-fetch.fixture.ts";

const bearer = process.env.GITHUB_WIRE_WAKE_BEARER;
if (!bearer) throw new Error("Missing GitHub wire fixture bearer");

const read: GitHubRead = (config, _repository, path, accept, _remainingMs, observe) => {
  let active: string | undefined;
  observe?.(() => active);
  return githubRequest(config.owner.github, bearer, path, accept, fetch, (route) => {
    active = route;
  });
};

function openFixtureLedger(path: string) {
  if (path !== resolve("ledger.md")) throw new Error("The smoke must use its private ledger");
  const backend = fileBackend(path);
  return createLedger({
    ...backend,
    async insert(snapshot, day, section, rendered) {
      const current = await backend.read(day);
      if (current.token !== snapshot.token) return { status: "stale" };
      const next = `${path}.next`;
      await writeFile(next, insertInDay(current.markdown, day, section, rendered), {
        flag: "wx",
        mode: 0o600,
      });
      await rename(next, path);
      return { status: "sent" };
    },
  });
}

let lookup: Promise<ProjectIndex> | undefined;
const projects = () => (lookup ??= projectsForGitHub());
registerSource({ kind: "code_owner_reviews", ...createReviewSource({ read, projects }) });
registerSource({ kind: "deployments", ...createDeploymentSource(read, projects) });
registerCommand("wake", (args, configPath) => wakeCommand(args, configPath, openFixtureLedger));
await runCommand(Bun.argv.slice(2));
