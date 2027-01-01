import { captureCommand } from "../../lib/commands.ts";
import { refuseDispatchDestination } from "../../lib/dispatch-visible-write.ts";
import { githubVisibleWrite } from "../../lib/github-visible-write.ts";
import { field, stringField } from "../../lib/json.ts";
import { isolatedReportOrigin } from "../../lib/report-destination.ts";
import { guardedFollowWrite } from "./before-spawn.ts";
import { login } from "./github-source.ts";
import { followWriteCancelled } from "./types.ts";

const api = ["gh", "api"];
const userName = /^[a-z\d](?:[a-z\d-]*[a-z\d])?(?:\[bot\])?$/i;

function httpStatus(stderr: string): number | undefined {
  const status = /^gh: [^\r\n]*\(HTTP ([45]\d{2})\)\r?$/m.exec(stderr)?.[1];
  return status ? Number(status) : undefined;
}

export interface AuditRefusal {
  scope: string;
  status: number;
}

type AuditLog = { pages: unknown; receipt: string } | { refusal: AuditRefusal };

export const captureFollowGitHubCommand: typeof captureCommand = (cmd, options) =>
  captureCommand(cmd, {
    ...options,
    async beforeSpawn() {
      const write = githubVisibleWrite(cmd, options.env?.GH_HOST ?? process.env.GH_HOST);
      const checkDestination = async () => {
        if (!write) return;
        const origin = isolatedReportOrigin(options.env);
        if (!origin || write.hostname !== new URL(origin).host)
          await refuseDispatchDestination(
            write.destination,
            `GitHub write to ${write.destination} requires the attested loopback hostname`
          );
      };
      await checkDestination();
      if (options.beforeSpawn) {
        await options.beforeSpawn();
        await checkDestination();
      }
    },
  });

export class AgentGitHub {
  private readonly hostname: string;

  constructor(
    readonly repository: string,
    readonly owner: string,
    private command = captureFollowGitHubCommand
  ) {
    const isolated = isolatedReportOrigin();
    this.hostname = isolated ? new URL(isolated).host : "github.com";
  }

  private call(cmd: string[], beforeSpawn?: () => Promise<void>) {
    return this.command([...api, ...cmd], {
      timeoutMs: 45_000,
      env: { ...process.env, GH_REPO: this.repository },
      beforeSpawn,
    });
  }

  async query(query: string, variables: string[] = []): Promise<unknown> {
    const [owner, name] = this.repository.split("/");
    const result = await this.call([
      "graphql",
      "--hostname",
      this.hostname,
      "-f",
      `query=${query}`,
      "-f",
      `owner=${owner}`,
      "-f",
      `name=${name}`,
      ...variables,
    ]);
    if (result.code !== 0 || result.timedOut)
      throw new Error(`GitHub GraphQL read failed for ${this.repository}`);
    const response: unknown = JSON.parse(result.stdout);
    if (field(response, "errors") || !field(response, "data"))
      throw new Error(`GitHub GraphQL returned no usable data for ${this.repository}`);
    return field(response, "data");
  }

  async writer(permission: "actions" | "comment" | "contents"): Promise<string | undefined> {
    const data = await this.query(`query($owner:String!,$name:String!){
      viewer{login}
      repository(owner:$owner,name:$name){nameWithOwner viewerPermission}
    }`);
    const user = login(field(data, "viewer"));
    if (!userName.test(user) || user === this.owner.toLowerCase()) return;
    const repository = field(data, "repository");
    if (stringField(repository, "nameWithOwner").toLowerCase() !== this.repository) return;
    if (field(repository, "viewerPermission") === null && user.endsWith("[bot]")) return user;
    const access = stringField(repository, "viewerPermission");
    const roles =
      permission === "comment"
        ? ["ADMIN", "MAINTAIN", "WRITE", "TRIAGE", "READ"]
        : ["ADMIN", "MAINTAIN", "WRITE"];
    if (roles.includes(access)) return user;
  }

  async post(
    endpoint: string,
    body?: { body: string },
    beforeWrite?: () => Promise<boolean>
  ): Promise<unknown> {
    const input = body ? ["--raw-field", `body=${body.body}`] : [];
    const result = await guardedFollowWrite(beforeWrite, (beforeSpawn) =>
      this.call(
        [
          "--hostname",
          this.hostname,
          "--method",
          "POST",
          `repos/${this.repository}${endpoint}`,
          ...input,
        ],
        beforeSpawn
      )
    );
    if (result === followWriteCancelled) return result;
    if (result.dispatchRefusal) {
      throw new Error(`GitHub refused POST ${endpoint}: ${result.dispatchRefusal.reason}`);
    }
    if (result.code !== 0 || result.timedOut) {
      const status = result.timedOut ? undefined : httpStatus(result.stderr);
      if (status && status < 500 && status !== 408)
        throw new Error(`GitHub refused POST ${endpoint} (HTTP ${status})`);
      throw new Error(`GitHub did not confirm POST ${endpoint}`);
    }
    return result.stdout.trim() ? JSON.parse(result.stdout) : undefined;
  }

  async auditLog(query: URLSearchParams): Promise<AuditLog | undefined> {
    const organization = this.repository.split("/")[0];
    const endpoint = `orgs/${organization}/audit-log?${query}`;
    try {
      const result = await this.call([
        "--hostname",
        this.hostname,
        "--method",
        "GET",
        "--paginate",
        "--slurp",
        endpoint,
      ]);
      if (result.timedOut) return;
      if (result.code !== 0) {
        const status = httpStatus(result.stderr);
        return status ? { refusal: { scope: this.repository, status } } : undefined;
      }
      return {
        pages: JSON.parse(result.stdout) as unknown,
        receipt: `https://api.github.com/${endpoint}`,
      };
    } catch {
      return;
    }
  }
}
