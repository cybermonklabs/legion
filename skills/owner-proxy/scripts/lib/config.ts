import { homedir } from "node:os";
import { join, resolve } from "node:path";
import {
  ConfigError,
  deploymentRepositories,
  durationMs,
  mapping,
  modeOf,
  nonemptyString,
  optionalMapping,
  optionalString,
  readConfigFile,
  stringList,
} from "./config-values.ts";
import { type GraphConfig, graphConfigOf, type Mode, parseDuration } from "./graph-config.ts";

export { effectiveMode, effectiveModeResult } from "./config-mode.ts";
export { ConfigError } from "./config-values.ts";
export type { Mode } from "./graph-config.ts";

export const KINDS = ["approvals", "questions", "code_owner_reviews", "deployments"] as const;
export type Kind = (typeof KINDS)[number];

export type Principles =
  | { path: string; document?: never; text?: never }
  | { path?: never; document: string; text?: never }
  | { path?: never; document?: never; text: string };

type ProjectConfig = {
  kinds?: Partial<Record<Kind, Mode>>;
  instructions?: string;
  principles?: Principles;
};

type DeploymentRepository = string | { repository: string; preview_artifact?: string };

export type Credential = string | { read?: string; write?: string };
export type CredentialPermission = "read" | "write";

export interface ProxyConfig {
  path: string;
  changed_at: string;
  owner: { email: string; github: string };
  ledger: string;
  report_to?: string;
  report_project?: string;
  model: string;
  kinds: Record<Kind, Mode>;
  github: { orgs: string[]; teams: string[]; deploy_repositories: DeploymentRepository[] };
  credentials: { dispatch?: Credential; github?: string | Record<string, Credential>; grant_ttl: number };
  always_ask: string[];
  sample: number;
  shadow_minimum_answers: Record<Kind, number>;
  review_at: string;
  due: { approval: number; answer: number; code_owner_review: number; deployment: number };
  instructions?: string;
  principles?: Principles;
  projects: Record<string, ProjectConfig>;
  graph: GraphConfig;
}

const PROJECT_KEY = /^[A-Z][A-Z0-9]*$/;

function principlesOf(value: unknown, field: string): Principles | undefined {
  if (value === undefined) return undefined;
  const entries = Object.entries(mapping(value, field));
  const [key, source] = entries[0] ?? [];
  if (entries.length !== 1 || (key !== "path" && key !== "document" && key !== "text")) {
    throw new ConfigError(`${field} must contain exactly one of path, document or text`);
  }
  const text = nonemptyString(source, `${field}.${key}`);
  if (key === "path") return { path: text };
  if (key === "document") return { document: text };
  return { text };
}

function instructionsOf(value: unknown, field: string): string | undefined {
  if (value !== undefined && typeof value !== "string") {
    throw new ConfigError(`${field} must be a string`);
  }
  return value;
}

function projectsOf(value: unknown): Record<string, ProjectConfig> {
  const projects = optionalMapping(value, "projects");
  return Object.fromEntries(Object.entries(projects).map(([key, value]) => {
    const field = `projects.${key}`;
    if (!PROJECT_KEY.test(key)) throw new ConfigError(`${field} must use a Dispatch project key`);
    const raw = mapping(value, field);
    const kinds: Partial<Record<Kind, Mode>> = {};
    for (const [name, mode] of Object.entries(optionalMapping(raw.kinds, `${field}.kinds`))) {
      const kind = KINDS.find((kind) => kind === name);
      if (kind === undefined) throw new ConfigError(`${field}.kinds.${name} is not a project kind`);
      kinds[kind] = modeOf(mode, `${field}.kinds.${kind}`);
    }
    return [key, {
      kinds: raw.kinds === undefined ? undefined : kinds,
      instructions: instructionsOf(raw.instructions, `${field}.instructions`),
      principles: principlesOf(raw.principles, `${field}.principles`),
    }];
  }));
}

function credentialOf(value: unknown, name: string): Credential {
  if (typeof value === "string") return nonemptyString(value, name);
  const fields = mapping(value, name);
  const read = optionalString(fields.read, `${name}.read`);
  const write = optionalString(fields.write, `${name}.write`);
  if (Object.keys(fields).some((key) => key !== "read" && key !== "write") || (!read && !write)) {
    throw new ConfigError(`${name} needs a secret name or a read/write mapping`);
  }
  return { read, write };
}

export function credentialFor(
  config: ProxyConfig, source: "dispatch" | "github", permission: CredentialPermission, organization?: string
): string | undefined {
  const github = config.credentials.github;
  const credential = source === "dispatch" ? config.credentials.dispatch :
    typeof github === "string" ? github : organization ? github?.[organization] : undefined;
  if (typeof credential === "string") return credential;
  return credential?.[permission] ?? (permission === "read" ? credential?.write : undefined);
}

function credentialsOf(value: unknown): ProxyConfig["credentials"] {
  const raw = optionalMapping(value, "credentials");
  let github: ProxyConfig["credentials"]["github"];
  if (typeof raw.github === "string") {
    github = nonemptyString(raw.github, "credentials.github");
  } else if (raw.github !== undefined) {
    const byOrganization = mapping(raw.github, "credentials.github");
    github = Object.fromEntries(Object.entries(byOrganization).map(([org, secret]) => [
      org, credentialOf(secret, `credentials.github.${org}`),
    ]));
  }
  return {
    dispatch: raw.dispatch === undefined ? undefined : credentialOf(raw.dispatch, "credentials.dispatch"),
    github,
    grant_ttl: durationMs(raw.grant_ttl, "credentials.grant_ttl", 604_800_000),
  };
}

export function loadConfig(path?: string): ProxyConfig {
  const filename = resolve(path ?? join(process.env.XDG_CONFIG_HOME || join(homedir(), ".config"), "legion", "owner-proxy.yaml"));
  try {
    const { raw, changed_at } = readConfigFile(filename);
    const records = raw.records ?? (/^dispatch:\/\/[A-Z][A-Z0-9]*$/.test(String(raw.ledger)) ? raw.ledger : undefined);
    const graph = graphConfigOf({ ...raw, records }, parseDuration);
    const owner = mapping(raw.owner, "owner");
    const github = optionalMapping(raw.github, "github");
    const configuredKinds = mapping(raw.kinds, "kinds");
    const kinds = Object.fromEntries(KINDS.map((kind) => [
      kind, modeOf(configuredKinds[kind], `kinds.${kind}`),
    ])) as Record<Kind, Mode>;
    const minimums = optionalMapping(raw.shadow_minimum_answers, "shadow_minimum_answers");
    const shadow_minimum_answers = { approvals: 20, questions: 20, code_owner_reviews: 10, deployments: 10 };
    for (const kind of KINDS) {
      const value = minimums[kind];
      if (value === undefined) continue;
      if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
        throw new ConfigError(`shadow_minimum_answers.${kind} must be a nonnegative integer`);
      }
      shadow_minimum_answers[kind] = value;
    }
    const sample = raw.sample === undefined ? 0.10 : raw.sample;
    if (typeof sample !== "number" || !Number.isFinite(sample) || sample < 0 || sample > 1) {
      throw new ConfigError("sample must be a number from 0 to 1");
    }
    const review_at = optionalString(raw.review_at, "review_at") ?? "03:00Z";
    if (!/^(?:[01]\d|2[0-3]):[0-5]\dZ$/.test(review_at)) {
      throw new ConfigError("review_at must be a UTC time such as 03:00Z");
    }
    const report_project = optionalString(raw.report_project, "report_project");
    if (report_project !== undefined && !PROJECT_KEY.test(report_project)) {
      throw new ConfigError("report_project must be a Dispatch project key");
    }
    const due = optionalMapping(raw.due, "due");
    return {
      path: filename,
      changed_at,
      owner: {
        email: nonemptyString(owner.email, "owner.email"),
        github: nonemptyString(owner.github, "owner.github"),
      },
      ledger: nonemptyString(raw.ledger === undefined ? raw.records : raw.ledger, "ledger"),
      model: nonemptyString(raw.model, "model"),
      report_to: optionalString(raw.report_to, "report_to"),
      report_project,
      kinds,
      github: {
        orgs: stringList(github.orgs, "github.orgs"),
        teams: stringList(github.teams, "github.teams"),
        deploy_repositories: deploymentRepositories(github.deploy_repositories),
      },
      credentials: credentialsOf(raw.credentials),
      always_ask: stringList(raw.always_ask, "always_ask"),
      sample,
      shadow_minimum_answers,
      review_at,
      due: {
        approval: durationMs(due.approval, "due.approval", 14_400_000),
        answer: durationMs(due.answer, "due.answer", 14_400_000),
        code_owner_review: durationMs(due.code_owner_review, "due.code_owner_review", 21_600_000),
        deployment: durationMs(due.deployment, "due.deployment", 7_200_000),
      },
      instructions: instructionsOf(raw.instructions, "instructions"),
      principles: principlesOf(raw.principles, "principles"),
      projects: projectsOf(raw.projects),
      graph,
    };
  } catch (error) {
    throw new ConfigError(`${filename}: ${error instanceof Error ? error.message : String(error)}`, { cause: error });
  }
}
