import {
  ConfigError,
  durationMs,
  mapping,
  nonemptyString,
  optionalMapping,
  optionalString,
} from "./config-values.ts";

export type Credential = string | { read?: string; write?: string };
export type CredentialPermission = "read" | "write";

export interface Credentials {
  dispatch?: Credential;
  github?: string | Record<string, Credential>;
  grant_ttl: number;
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
  { credentials }: { credentials: Credentials },
  source: "dispatch" | "github",
  permission: CredentialPermission,
  organization?: string
): string | undefined {
  const github = credentials.github;
  const credential =
    source === "dispatch"
      ? credentials.dispatch
      : typeof github === "string"
        ? github
        : organization
          ? github?.[organization]
          : undefined;
  if (typeof credential === "string") return credential;
  return credential?.[permission] ?? (permission === "read" ? credential?.write : undefined);
}

export function credentialsOf(value: unknown): Credentials {
  const raw = optionalMapping(value, "credentials");
  let github: Credentials["github"];
  if (typeof raw.github === "string") {
    github = nonemptyString(raw.github, "credentials.github");
  } else if (raw.github !== undefined) {
    const byOrganization = mapping(raw.github, "credentials.github");
    github = Object.fromEntries(
      Object.entries(byOrganization).map(([org, secret]) => [
        org,
        credentialOf(secret, `credentials.github.${org}`),
      ])
    );
  }
  return {
    dispatch:
      raw.dispatch === undefined ? undefined : credentialOf(raw.dispatch, "credentials.dispatch"),
    github,
    grant_ttl: durationMs(raw.grant_ttl, "credentials.grant_ttl", 604_800_000),
  };
}
