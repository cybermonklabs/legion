import { asObject, field, stringField } from "./json.ts";

export type Mode = "off" | "shadow" | "decide";

export interface GraphConfig {
  mode: Mode;
  declared: boolean;
  person: string;
  server: string;
  repository: string;
  recordsProject: string;
  ownerEmail: string;
  ownerGithub: string;
  verdictDueMs: number;
  metricsProject: string;
}

export class GraphConfigError extends Error {}

const MODES: readonly Mode[] = ["off", "shadow", "decide"];
const UNIT_MS: Record<string, number> = { s: 1_000, m: 60_000, h: 3_600_000, d: 86_400_000 };
const PROJECT_REF = /^dispatch:\/\/([A-Z][A-Z0-9]*)$/;

export function parseDuration(text: string): number {
  const match = /^(\d+)([smhd])$/.exec(text.trim());
  const ms = match ? Number(match[1]) * (UNIT_MS[match[2] as string] as number) : 0;
  if (!Number.isSafeInteger(ms) || ms <= 0) {
    throw new GraphConfigError(`${JSON.stringify(text)} is not a duration such as 24h`);
  }
  return ms;
}

export function isMode(value: unknown): value is Mode {
  return MODES.some((mode) => mode === value);
}

export function graphConfigOf(
  raw: Record<string, unknown>,
  parseDue: (value: string) => number
): GraphConfig {
  const kind = field(raw.kinds, "graph_items");
  const declared = kind !== undefined;
  const mode = declared ? kind : "off";
  if (!isMode(mode)) {
    throw new GraphConfigError("kinds.graph_items must be off, shadow or decide");
  }

  const recordRef = stringField(raw, raw.records === undefined ? "ledger" : "records");
  const recordsProject = PROJECT_REF.exec(recordRef)?.[1] ?? "";
  if (recordsProject === "" && (raw.records !== undefined || mode !== "off")) {
    throw new GraphConfigError("records must be dispatch://<KEY>");
  }

  for (const [key, project] of Object.entries(asObject(raw.projects) ?? {})) {
    if (field(field(project, "kinds"), "graph_items") !== undefined) {
      throw new GraphConfigError(
        `projects.${key}.kinds.graph_items: graph_items takes its mode from kinds.graph_items only`
      );
    }
  }

  const owner = raw.owner;
  const config: GraphConfig = {
    mode,
    declared,
    person: "",
    server: "",
    repository: "",
    recordsProject,
    ownerEmail: stringField(owner, "email"),
    ownerGithub: stringField(owner, "github"),
    verdictDueMs: 0,
    metricsProject: "",
  };
  if (mode === "off") return config;

  if (config.ownerEmail.trim() === "") {
    throw new GraphConfigError(`owner.email is required when kinds.graph_items is ${mode}`);
  }
  if (config.ownerGithub.trim() === "") {
    throw new GraphConfigError(`owner.github is required when kinds.graph_items is ${mode}`);
  }
  const graph = raw.graph;
  const person = stringField(graph, "person").trim();
  if (person === "") {
    throw new GraphConfigError(`graph.person is required when kinds.graph_items is ${mode}`);
  }
  const server = stringField(graph, "server");
  if (!/^https?:\/\/[^/\s]+/.test(server)) {
    throw new GraphConfigError("graph.server must be an http or https URL");
  }
  const repository = stringField(graph, "repository");
  if (!/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(repository)) {
    throw new GraphConfigError("graph.repository must be <owner>/<repo>");
  }
  const due = stringField(raw.due, "graph_item");
  if (due === "") {
    throw new GraphConfigError(`due.graph_item is required when kinds.graph_items is ${mode}`);
  }
  const metricsProject = field(graph, "metrics_project") ?? "";
  if (
    typeof metricsProject !== "string" ||
    (metricsProject !== "" && !/^[a-z][a-z0-9-]{4,28}[a-z0-9]$/.test(metricsProject))
  ) {
    throw new GraphConfigError("graph.metrics_project must be a Google Cloud project id");
  }
  return {
    ...config,
    person,
    server,
    repository,
    verdictDueMs: parseDue(due),
    metricsProject,
  };
}
