import { asObject, field, stringField } from "./json.ts";

export type Mode = "off" | "shadow" | "decide";

export interface GraphConfig {
  mode: Mode;
  /** False when the owner's config has no `kinds.graph_items`: the kind reads as off. */
  declared: boolean;
  /** The name the graph writes for the owner, which `ctx open --owner` and `--waiting-on` take. */
  person: string;
  /** The ctx server every ctx call of this kind goes to (`CTX_SERVER`). */
  server: string;
  /** The graph tree's git repository, `<owner>/<repo>`, read for record history. */
  repository: string;
  /** The key of the config's `records: dispatch://KEY`. */
  recordsProject: string;
  ownerEmail: string;
  ownerGithub: string;
  /** How long one graph item may wait for its verdict. */
  verdictDueMs: number;
  /** The Google Cloud project whose metrics give the cost line, `""` when the owner names none. */
  metricsProject: string;
}

export class GraphConfigError extends Error {}

const MODES: readonly Mode[] = ["off", "shadow", "decide"];
const UNIT_MS: Record<string, number> = { s: 1_000, m: 60_000, h: 3_600_000, d: 86_400_000 };

/** A duration written `<n>s`, `<n>m`, `<n>h` or `<n>d`, in milliseconds. */
export function parseDuration(text: string): number {
  const match = /^(\d+)([smhd])$/.exec(text.trim());
  if (match === null)
    throw new GraphConfigError(`${JSON.stringify(text)} is not a duration such as 24h`);
  return Number(match[1]) * (UNIT_MS[match[2] as string] as number);
}

/** True when `value` is one of the modes a kind takes. */
export function isMode(value: unknown): value is Mode {
  return MODES.some((mode) => mode === value);
}

/**
 * The graph_items part of a parsed owner-proxy config. The kind takes its mode from
 * `kinds.graph_items` alone, since a graph record belongs to no Dispatch project, and an owner's
 * config written before the kind existed reads as off.
 */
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

  let recordsProject = "";
  if (raw.records !== undefined || mode !== "off") {
    const match = /^dispatch:\/\/([A-Z][A-Z0-9]*)$/.exec(stringField(raw, "records"));
    if (match === null) throw new GraphConfigError("records must be dispatch://<KEY>");
    recordsProject = match[1] as string;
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

  // The kind matches asks to the owner by email and review requests by login.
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
