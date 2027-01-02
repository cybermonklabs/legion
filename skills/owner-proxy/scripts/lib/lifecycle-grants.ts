import { sourceScopeForMode } from "../kinds/registry.ts";
import type { CommandResult } from "./commands.ts";
import { credentialFor, type Kind, type Mode, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { indexProjectRepositories, projectInScope } from "./github-projects.ts";

type Permission = "read" | "write";

export interface GrantRequest {
  secret: string;
  permission: Permission;
  state: string;
  request_id?: string;
  grant_id?: string;
  detail?: string;
}

interface BrokerReceipt {
  state?: unknown;
  request_id?: unknown;
  grant_id?: unknown;
  detail?: unknown;
}

export type GrantPlan = ReadonlyMap<
  string,
  { permissions: Set<Permission>; writeKinds: Set<Kind> }
>;

export function planGrants(
  config: ProxyConfig,
  mode: (kind: Kind, project?: string) => Mode,
  projectRepos: Readonly<Record<string, string>>,
  records: readonly ProxyEntry[]
): GrantPlan {
  const requests = new Map<string, { permissions: Set<Permission>; writeKinds: Set<Kind> }>();
  const dispatchProjects = new Set<string | undefined>([
    undefined,
    ...Object.keys(config.projects),
  ]);
  for (const { type, kind, project } of records) {
    if (type === "round" && (kind === "approvals" || kind === "questions") && project)
      dispatchProjects.add(project);
  }
  function add(source: "dispatch" | "github", modes: Mode[], organization?: string, kind?: Kind) {
    const configuredOrg =
      organization && typeof config.credentials.github === "object"
        ? Object.keys(config.credentials.github).find((org) => org.toLowerCase() === organization)
        : organization;
    for (const [permission, needed] of [
      ["read", modes.some((value) => value !== "off")],
      ["write", modes.includes("decide")],
    ] as const) {
      const name = credentialFor(config, source, permission, configuredOrg);
      if (!name || !needed) continue;
      const request = requests.get(name) ?? { permissions: new Set(), writeKinds: new Set() };
      request.permissions.add(permission);
      if (permission === "write" && kind) request.writeKinds.add(kind);
      requests.set(name, request);
    }
  }
  for (const kind of ["approvals", "questions"] as const) {
    add(
      "dispatch",
      Array.from(dispatchProjects, (project) => mode(kind, project)),
      undefined,
      kind
    );
  }

  const github = config.credentials.github;
  if (github !== undefined) {
    const repos = indexProjectRepositories(projectRepos);
    const reviewMode = (project?: string) => mode("code_owner_reviews", project);
    const reviewScope = sourceScopeForMode(config, reviewMode);
    const reviewOrgs = new Set(config.github.orgs.map((org) => org.toLowerCase()));
    for (const org of reviewOrgs) {
      const modes = [reviewMode()];
      for (const repo of repos.keys()) {
        if (!repo.startsWith(`${org}/`)) continue;
        const binding = projectInScope(reviewScope, repos, repo);
        if (binding) modes.push(binding.mode);
      }
      add("github", modes, org, "code_owner_reviews");
      if (modes.some((value) => value !== "off")) add("dispatch", ["shadow"]);
    }
    const deploymentMode = (project?: string) => mode("deployments", project);
    const deploymentScope = sourceScopeForMode(config, deploymentMode);
    for (const value of config.github.deploy_repositories) {
      const repository = (typeof value === "string" ? value : value.repository).toLowerCase();
      const org = repository.split("/", 1)[0] ?? "";
      const binding = projectInScope(deploymentScope, repos, repository);
      if (binding) add("github", [binding.mode], org, "deployments");
    }
  }

  return requests;
}

export async function requestGrant(
  config: ProxyConfig,
  secret: string,
  permissions: ReadonlySet<Permission>,
  run: (command: string[]) => Promise<CommandResult>,
  replaces?: string
): Promise<GrantRequest[]> {
  const grants: GrantRequest[] = [];
  const command = [
    "agent-secrets",
    "request",
    secret,
    "--json",
    "--ttl",
    `${config.credentials.grant_ttl / 1000}s`,
    "--reason",
    `Owner proxy needs ${[...permissions].join(" and ")} access for its enabled kinds.`,
  ];
  if (replaces) command.push("--replaces", replaces);
  const result = await run(command);
  if (replaces && result.code === 78 && !result.timedOut) {
    return requestGrant(config, secret, permissions, run);
  }
  let receipt: BrokerReceipt | undefined;
  if (result.code === 0 || result.code === 75 || result.code === 77) {
    try {
      receipt = JSON.parse(result.stdout) as BrokerReceipt | undefined;
    } catch {
      receipt = undefined;
    }
  }
  const state = receipt?.state;
  const requestId = receipt?.request_id;
  const recorded = typeof state === "string" && typeof requestId === "string";
  for (const permission of permissions) {
    const grant: GrantRequest = {
      secret,
      permission,
      state: recorded ? state : "unavailable",
    };
    if (recorded) grant.request_id = requestId;
    if (typeof receipt?.grant_id === "string") grant.grant_id = receipt.grant_id;
    if (typeof receipt?.detail === "string") grant.detail = receipt.detail;
    if (!recorded)
      grant.detail = result.timedOut
        ? "Broker request timed out"
        : `Broker returned no request receipt (exit ${result.code})`;
    grants.push(grant);
  }
  return grants;
}

export async function requestGrants(
  config: ProxyConfig,
  mode: (kind: Kind, project?: string) => Mode,
  run: (command: string[]) => Promise<CommandResult>,
  projectRepos: Readonly<Record<string, string>>,
  records: readonly ProxyEntry[]
): Promise<GrantRequest[]> {
  const grants: GrantRequest[] = [];
  for (const [secret, { permissions }] of planGrants(config, mode, projectRepos, records)) {
    grants.push(...(await requestGrant(config, secret, permissions, run)));
  }
  return grants;
}
