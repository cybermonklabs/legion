import { captureCommand } from "../../lib/commands.ts";
import { field, stringField } from "../../lib/json.ts";
import { login } from "./github-source.ts";

const api = ["gh", "api"];
const userName = /^[a-z\d](?:[a-z\d-]*[a-z\d])?(?:\[bot\])?$/i;

export class AgentGitHub {
  constructor(
    readonly repository: string,
    readonly owner: string,
    private command = captureCommand
  ) {}

  private call(cmd: string[]) {
    return this.command([...api, ...cmd], { timeoutMs: 45_000 });
  }

  async query(query: string, variables: string[] = []): Promise<unknown> {
    const [owner, name] = this.repository.split("/");
    const result = await this.call([
      "graphql",
      "--hostname",
      "github.com",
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

  async writer(permission: "actions" | "comment"): Promise<string | undefined> {
    const data = await this.query(`query($owner:String!,$name:String!){
      viewer{login}
      repository(owner:$owner,name:$name){nameWithOwner viewerPermission}
    }`);
    const user = login(field(data, "viewer"));
    if (!userName.test(user) || user === this.owner.toLowerCase()) return;
    const repository = field(data, "repository");
    if (stringField(repository, "nameWithOwner").toLowerCase() !== this.repository) return;
    const access = stringField(repository, "viewerPermission");
    const roles =
      permission === "actions"
        ? ["ADMIN", "MAINTAIN", "WRITE"]
        : ["ADMIN", "MAINTAIN", "WRITE", "TRIAGE", "READ"];
    if (roles.includes(access)) return user;
  }

  async post(endpoint: string, body?: { body: string }): Promise<unknown> {
    const input = body ? ["--raw-field", `body=${body.body}`] : [];
    const result = await this.call([
      "--hostname",
      "github.com",
      "--method",
      "POST",
      `repos/${this.repository}${endpoint}`,
      ...input,
    ]);
    if (result.code !== 0 || result.timedOut)
      throw new Error(`GitHub did not confirm POST ${endpoint}`);
    return result.stdout.trim() ? JSON.parse(result.stdout) : undefined;
  }
}
