import { homedir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { type Credentials, credentialsOf } from "./config-credentials.ts";
import {
  instructionsOf,
  KINDS,
  type Kind,
  type Principles,
  type ProjectConfig,
  principlesOf,
  projectsOf,
  specsOf,
} from "./config-projects.ts";
import {
  ConfigError,
  deploymentRepositories,
  durationMs,
  MAX_REPORT_ITEMS,
  MAX_REPORT_UNITS,
  mapping,
  modeOf,
  nonemptyString,
  optionalMapping,
  optionalReportLimit,
  optionalString,
  readConfigFile,
  stringList,
} from "./config-values.ts";
import { type GraphConfig, graphConfigOf, type Mode, parseDuration } from "./graph-config.ts";
import { REPORT_ISSUE } from "./report-destination.ts";

export { type Credential, type CredentialPermission, credentialFor } from "./config-credentials.ts";
export { effectiveMode, effectiveModeResult } from "./config-mode.ts";
export { KINDS, type Kind, PROJECT_KEY, type Principles } from "./config-projects.ts";
export { ConfigError } from "./config-values.ts";
export type { Mode } from "./graph-config.ts";

export class ReportDestinationConfigError extends ConfigError {}

type DeploymentRepository = string | { repository: string; preview_artifact?: string };

export interface ProxyConfig {
  path: string;
  changed_at: string;
  owner: { email: string; github: string };
  ledger: string;
  report_to: string;
  report_ceiling?: number;
  report_notice_items?: number;
  report_notice_units?: number;
  report_part_items?: number;
  learning: "off" | "propose";
  learning_to?: string;
  model: string;
  kinds: Record<Kind, Mode>;
  github: { orgs: string[]; teams: string[]; deploy_repositories: DeploymentRepository[] };
  credentials: Credentials;
  always_ask: string[];
  sample: number;
  shadow_minimum_answers: Record<Kind, number>;
  review_at: string;
  due: { approval: number; answer: number; code_owner_review: number; deployment: number };
  instructions?: string;
  principles?: Principles;
  specs: Record<string, string[]>;
  projects: Record<string, ProjectConfig>;
  graph: GraphConfig;
}
export function loadConfig(path?: string): ProxyConfig {
  const filename = resolve(
    path ??
      join(process.env.XDG_CONFIG_HOME || join(homedir(), ".config"), "legion", "owner-proxy.yaml")
  );
  try {
    const { raw, changed_at } = readConfigFile(filename);
    const destination = typeof raw.report_to === "string" ? raw.report_to.trim() : "";
    const file = destination.startsWith("file:") ? destination.slice(5).trim() : "";
    if (!REPORT_ISSUE.test(destination) && !file) {
      throw new ReportDestinationConfigError(
        "report_to must name a Dispatch issue or use file:<path>"
      );
    }
    const report_to = file ? `file:${resolve(dirname(filename), file)}` : destination;
    const report_ceiling = raw.report_ceiling === undefined ? 3 : raw.report_ceiling;
    if (
      typeof report_ceiling !== "number" ||
      !Number.isSafeInteger(report_ceiling) ||
      report_ceiling < 1
    ) {
      throw new ConfigError("report_ceiling must be a positive integer");
    }
    const learning = raw.learning === undefined ? "off" : raw.learning;
    if (learning !== "off" && learning !== "propose")
      throw new ConfigError("learning must be off or propose");
    const learningIssue =
      typeof raw.learning_to === "string"
        ? raw.learning_to.trim().replace(/^dispatch:\/\//, "")
        : "";
    if (
      (learning === "propose" || raw.learning_to !== undefined) &&
      !REPORT_ISSUE.test(`dispatch://${learningIssue}`)
    ) {
      throw new ConfigError(
        learning === "propose"
          ? "learning: propose requires learning_to to name a Dispatch issue"
          : "learning_to must name a Dispatch issue"
      );
    }
    const records =
      raw.records ??
      (/^dispatch:\/\/[A-Z][A-Z0-9]*$/.test(String(raw.ledger)) ? raw.ledger : undefined);
    const graph = graphConfigOf({ ...raw, records }, parseDuration);
    const owner = mapping(raw.owner, "owner");
    const github = optionalMapping(raw.github, "github");
    const configuredKinds = mapping(raw.kinds, "kinds");
    const kinds = Object.fromEntries(
      KINDS.map((kind) => [kind, modeOf(configuredKinds[kind], `kinds.${kind}`)])
    ) as Record<Kind, Mode>;
    const minimums = optionalMapping(raw.shadow_minimum_answers, "shadow_minimum_answers");
    const shadow_minimum_answers = {
      approvals: 20,
      questions: 20,
      code_owner_reviews: 10,
      deployments: 10,
    };
    for (const kind of KINDS) {
      const value = minimums[kind];
      if (value === undefined) continue;
      if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
        throw new ConfigError(`shadow_minimum_answers.${kind} must be a nonnegative integer`);
      }
      shadow_minimum_answers[kind] = value;
    }
    const sample = raw.sample === undefined ? 0.1 : raw.sample;
    if (typeof sample !== "number" || !Number.isFinite(sample) || sample < 0 || sample > 1) {
      throw new ConfigError("sample must be a number from 0 to 1");
    }
    const review_at = optionalString(raw.review_at, "review_at") ?? "03:00Z";
    if (!/^(?:[01]\d|2[0-3]):[0-5]\dZ$/.test(review_at)) {
      throw new ConfigError("review_at must be a UTC time such as 03:00Z");
    }
    const due = optionalMapping(raw.due, "due");
    const ledger = nonemptyString(raw.ledger === undefined ? raw.records : raw.ledger, "ledger");
    return {
      path: filename,
      changed_at,
      owner: {
        email: nonemptyString(owner.email, "owner.email"),
        github: nonemptyString(owner.github, "owner.github"),
      },
      ledger: ledger.startsWith("dispatch://") ? ledger : resolve(dirname(filename), ledger),
      model: nonemptyString(raw.model, "model"),
      report_to,
      report_ceiling,
      report_notice_items: optionalReportLimit(
        raw.report_notice_items,
        "report_notice_items",
        MAX_REPORT_ITEMS
      ),
      report_notice_units: optionalReportLimit(
        raw.report_notice_units,
        "report_notice_units",
        MAX_REPORT_UNITS
      ),
      report_part_items: optionalReportLimit(raw.report_part_items, "report_part_items"),
      learning,
      learning_to: learningIssue || undefined,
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
      specs: specsOf(raw.specs),
      projects: projectsOf(raw.projects),
      graph,
    };
  } catch (error) {
    if (error instanceof ReportDestinationConfigError) {
      throw new ReportDestinationConfigError(`${filename}: ${error.message}`, { cause: error });
    }
    throw new ConfigError(
      `${filename}: ${error instanceof Error ? error.message : String(error)}`,
      { cause: error }
    );
  }
}
