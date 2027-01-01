import { readFileSync } from "node:fs";
import type { EvidenceNames, Service } from "./request-evidence";

export const services = ["dispatch", "github", "broker"] as const;

export interface Upstream {
  origin: string;
  proxy?: string;
  ca?: string;
}

interface Worker {
  worker: string;
  session: string;
}

export interface RequestConfig {
  log: string;
  port: number;
  timeoutMs: number;
  names: EvidenceNames;
  upstreams: Partial<Record<Service, Upstream>>;
  workers: ReadonlyMap<string, Worker>;
  credentials: Partial<Record<Service, ReadonlyMap<string, string>>>;
  proxyCredentials: ReadonlySet<string>;
}

class ConfigError extends Error {}

function record(value: unknown, field: string): Record<string, unknown> {
  if (!value || typeof value !== "object" || Array.isArray(value))
    throw new ConfigError(`Expected an object in ${field}`);
  return value as Record<string, unknown>;
}

function list(value: unknown, field: string): unknown[] {
  if (!Array.isArray(value)) throw new ConfigError(`Expected an array in ${field}`);
  return value;
}

function text(value: unknown, field: string): string {
  if (typeof value !== "string" || !value) throw new ConfigError(`Expected text in ${field}`);
  return value;
}

function integer(value: unknown, field: string, min: number, max: number) {
  if (typeof value !== "number" || !Number.isInteger(value) || value < min || value > max)
    throw new ConfigError(`Invalid ${field}`);
  return value;
}

function label(value: unknown, field: string) {
  const name = text(value, field);
  if (!/^[A-Za-z0-9_.@/-]{1,128}$/.test(name)) throw new ConfigError(`Invalid ${field}`);
  return name;
}

function fromEnv(value: unknown, field: string) {
  const name = text(value, field);
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) throw new ConfigError(`Invalid ${field}`);
  const found = process.env[name];
  if (!found) throw new ConfigError(`Missing value for ${field}`);
  return found;
}

function url(value: unknown, field: string, allowUserInfo = false) {
  const parsed = URL.parse(text(value, field));
  if (
    !parsed ||
    !["http:", "https:"].includes(parsed.protocol) ||
    (!allowUserInfo && (parsed.username || parsed.password)) ||
    parsed.pathname !== "/" ||
    parsed.search ||
    parsed.hash
  ) {
    throw new ConfigError(`Expected an HTTP(S) origin in ${field}`);
  }
  return parsed;
}

function retainProxyCredentials(proxy: URL, values: Set<string>) {
  for (const encoded of [proxy.username, proxy.password]) {
    if (!encoded) continue;
    values.add(encoded);
    try {
      values.add(decodeURIComponent(encoded));
    } catch {
      // The wire form is still available when the value cannot be decoded.
    }
  }
}

export function loadRequestConfig(path: string): RequestConfig {
  let config: Record<string, unknown>;
  try {
    config = record(JSON.parse(readFileSync(path, "utf8")), "config");
  } catch {
    throw new ConfigError("Cannot read config as a JSON object");
  }
  const upstreams: RequestConfig["upstreams"] = {};
  const proxyCredentials = new Set<string>();
  for (const [name, value] of Object.entries(record(config.upstreams, "upstreams"))) {
    const service = services.find((service) => service === name);
    if (!service) throw new ConfigError("Unknown service in upstreams");
    const settings = record(value, "upstream");
    const origin = url(settings.origin, "upstream.origin");
    const proxy =
      settings.proxyEnv === undefined
        ? undefined
        : url(fromEnv(settings.proxyEnv, "upstream.proxyEnv"), "upstream proxy", true);
    if (origin.protocol === "http:" && (origin.hostname !== "127.0.0.1" || proxy)) {
      throw new ConfigError("An upstream must use HTTPS or direct loopback HTTP");
    }
    let ca: string | undefined;
    if (settings.caFileEnv !== undefined) {
      const caFile = fromEnv(settings.caFileEnv, "upstream.caFileEnv");
      try {
        ca = readFileSync(caFile, "utf8");
      } catch {
        throw new ConfigError("Cannot read upstream CA file");
      }
    }
    if (proxy) retainProxyCredentials(proxy, proxyCredentials);
    upstreams[service] = { origin: origin.origin, proxy: proxy?.href, ca };
  }
  if (!Object.keys(upstreams).length) throw new ConfigError("Configure at least one upstream");

  const workers = new Map<string, Worker>();
  for (const entry of list(config.workers, "workers")) {
    const worker = record(entry, "worker");
    const key = fromEnv(worker.ingressKeyEnv, "worker.ingressKeyEnv");
    if (!/^[A-Za-z0-9_-]{16,}$/.test(key) || workers.has(key))
      throw new ConfigError("Each worker needs a unique ingress key");
    workers.set(key, {
      worker: label(worker.worker, "worker.worker"),
      session: label(worker.session, "worker.session"),
    });
  }
  if (!workers.size) throw new ConfigError("Configure at least one worker");

  const credentials: Partial<Record<Service, Map<string, string>>> = {};
  for (const entry of list(config.credentials ?? [], "credentials")) {
    const credential = record(entry, "credential");
    const service = services.find((service) => service === credential.service);
    if (!service || !upstreams[service])
      throw new ConfigError("Credential service has no upstream");
    const value = fromEnv(credential.env, "credential.env");
    credentials[service] ??= new Map();
    const mapped = credentials[service];
    if (mapped.has(value))
      throw new ConfigError("Each service credential value needs a single identity");
    mapped.set(value, label(credential.id, "credential.id"));
  }

  const brokerSecrets = new Map<string, string>();
  for (const entry of list(config.brokerSecrets ?? [], "brokerSecrets")) {
    const secret = record(entry, "broker secret");
    const name = label(secret.name, "broker secret name");
    if (brokerSecrets.has(name)) throw new ConfigError("Each broker secret needs one identity");
    brokerSecrets.set(name, label(secret.id, "broker secret identity"));
  }
  return {
    log: text(config.log, "log"),
    port: integer(config.port ?? 0, "port", 0, 65535),
    timeoutMs: integer(config.timeoutMs ?? 120000, "timeoutMs", 1, 300000),
    names: {
      projects: new Set(
        list(config.projects ?? [], "projects").map((project) => label(project, "project"))
      ),
      repositories: new Set(
        list(config.repositories ?? [], "repositories").map((repository) =>
          label(repository, "repository")
        )
      ),
      brokerSecrets,
    },
    upstreams,
    workers,
    credentials,
    proxyCredentials,
  };
}

export function startupMessage(error: unknown) {
  return error instanceof ConfigError ? error.message : "Cannot open private log or start recorder";
}
