import {
  ConfigError,
  mapping,
  modeOf,
  nonemptyString,
  optionalMapping,
  stringList,
} from "./config-values.ts";
import type { Mode } from "./graph-config.ts";

export const KINDS = ["approvals", "questions", "code_owner_reviews", "deployments"] as const;
export type Kind = (typeof KINDS)[number];

export type Principles =
  | { path: string; document?: never; text?: never }
  | { path?: never; document: string; text?: never }
  | { path?: never; document?: never; text: string };

export type ProjectConfig = {
  kinds?: Partial<Record<Kind, Mode>>;
  instructions?: string;
  principles?: Principles;
};

export { instructionsOf, principlesOf, projectsOf };

export const PROJECT_KEY = /^[A-Z][A-Z0-9]*$/;

const SPEC_DOCUMENT =
  /^dispatch:\/\/(?:[A-Z][A-Z0-9]*(?:-\d+)?\/artifact\/[a-zA-Z0-9._-]+|[A-Z][A-Z0-9]*-\d+\/spec)$/;

export function specsOf(value: unknown): Record<string, string[]> {
  return Object.fromEntries(
    Object.entries(optionalMapping(value, "specs")).map(([key, references]) => {
      const field = `specs.${key}`;
      if (!PROJECT_KEY.test(key)) throw new ConfigError(`${field} must use a Dispatch project key`);
      return [
        key,
        stringList(references, field).map((value, index) => {
          const ref = value.trim();
          if (!SPEC_DOCUMENT.test(ref))
            throw new ConfigError(`${field}[${index}] must be a Dispatch document link`);
          return ref;
        }),
      ];
    })
  );
}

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
  return Object.fromEntries(
    Object.entries(projects).map(([key, value]) => {
      const field = `projects.${key}`;
      if (!PROJECT_KEY.test(key)) throw new ConfigError(`${field} must use a Dispatch project key`);
      const raw = mapping(value, field);
      const kinds: Partial<Record<Kind, Mode>> = {};
      for (const [name, mode] of Object.entries(optionalMapping(raw.kinds, `${field}.kinds`))) {
        const kind = KINDS.find((kind) => kind === name);
        if (kind === undefined)
          throw new ConfigError(`${field}.kinds.${name} is not a project kind`);
        kinds[kind] = modeOf(mode, `${field}.kinds.${kind}`);
      }
      return [
        key,
        {
          kinds: raw.kinds === undefined ? undefined : kinds,
          instructions: instructionsOf(raw.instructions, `${field}.instructions`),
          principles: principlesOf(raw.principles, `${field}.principles`),
        },
      ];
    })
  );
}
