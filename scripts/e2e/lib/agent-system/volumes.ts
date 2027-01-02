import { chmodSync, existsSync, mkdirSync, readFileSync, renameSync, rmSync, symlinkSync } from "node:fs";
import { writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import type { Api, Kube } from "./api";

type File = { text: Buffer; mode: number };
type Files = Map<string, File>;
type Token = { text: string; renewAt: number };

const fromBase64 = (text: string) => Buffer.from(text, "base64");

export function fieldOf(pod: Kube, path: string, ip: string): string {
  const [, map, key] = /^metadata\.(labels|annotations)\['(.+)'\]$/.exec(path) ?? [];
  if (map) return pod.metadata[map]?.[key] ?? "";
  if (path === "status.podIP" || path === "status.podIPs" || path === "status.hostIP") return ip;
  return path.split(".").reduce((at, name) => at?.[name], pod) ?? "";
}

/** The volumes of one pod, as directories. */
export class Volumes {
  private readonly tokens = new Map<string, Token>();
  private readonly written = new Map<string, string>();
  constructor(
    private readonly api: Api,
    private readonly pod: Kube,
    private readonly directory: string,
    private readonly ip: string
  ) {}

  readonly paths = new Map<string, string>();

  /** True when a change of this Secret or ConfigMap changes a file of the pod. */
  uses(kind: "secret" | "configMap", name: string): boolean {
    return (this.pod.spec.volumes ?? []).some((volume: Kube) =>
      [volume, ...(volume.projected?.sources ?? [])].some((source: Kube) => {
        const own = source[kind];
        return own && (own.secretName ?? own.name) === name;
      })
    );
  }

  private async token(volume: string, source: Kube): Promise<File> {
    const key = `${volume}/${source.path}`;
    const held = this.tokens.get(key);
    if (held && Date.now() < held.renewAt) return { text: Buffer.from(held.text), mode: 0 };
    const { namespace, name, uid } = this.pod.metadata;
    const account = this.pod.spec.serviceAccountName ?? "default";
    const seconds = Math.max(600, source.expirationSeconds ?? 3600);
    const asked = await this.api.call(
      "POST",
      `/api/v1/namespaces/${namespace}/serviceaccounts/${account}/token`,
      {
        apiVersion: "authentication.k8s.io/v1",
        kind: "TokenRequest",
        spec: {
          audiences: source.audience ? [source.audience] : [],
          expirationSeconds: seconds,
          boundObjectRef: { apiVersion: "v1", kind: "Pod", name, uid },
        },
      }
    );
    const text: string = asked.status.token;
    this.tokens.set(key, { text, renewAt: Date.now() + seconds * 800 });
    return { text: Buffer.from(text), mode: 0 };
  }

  private async take(volume: string, kind: string, source: Kube, files: Files) {
    if (kind === "serviceAccountToken") {
      files.set(source.path, { ...(await this.token(volume, source)) });
      return;
    }
    if (kind === "downwardAPI") {
      for (const item of source.items ?? [])
        files.set(item.path, {
          text: Buffer.from(fieldOf(this.pod, item.fieldRef?.fieldPath ?? "", this.ip)),
          mode: item.mode ?? 0,
        });
      return;
    }
    const secret = kind === "secret";
    const name = source.secretName ?? source.name;
    const at = `/api/v1/namespaces/${this.pod.metadata.namespace}/${secret ? "secrets" : "configmaps"}/${name}`;
    const object = await this.api.find(at);
    if (!object) {
      if (source.optional) return;
      throw new Error(`${secret ? "secret" : "configmap"} "${name}" not found`);
    }
    const data = new Map<string, Buffer>();
    for (const [key, text] of Object.entries<string>(object.data ?? {}))
      data.set(key, secret ? fromBase64(text) : Buffer.from(text));
    for (const [key, text] of Object.entries<string>(object.binaryData ?? {}))
      data.set(key, fromBase64(text));
    const items = source.items ?? [...data.keys()].map((key) => ({ key, path: key }));
    for (const { key, path, mode } of items) {
      const text = data.get(key);
      if (text) files.set(path, { text, mode: mode ?? 0 });
      else if (!source.optional) throw new Error(`${name} has no key ${key}`);
    }
  }

  private async filesOf(volume: Kube): Promise<{ files: Files; mode: number } | undefined> {
    const files: Files = new Map();
    for (const kind of ["secret", "configMap", "downwardAPI"])
      if (volume[kind]) {
        await this.take(volume.name, kind, volume[kind], files);
        return { files, mode: volume[kind].defaultMode ?? 0o644 };
      }
    if (!volume.projected) return undefined;
    for (const source of volume.projected.sources ?? [])
      for (const [kind, own] of Object.entries(source))
        await this.take(volume.name, kind, own, files);
    return { files, mode: volume.projected.defaultMode ?? 0o644 };
  }

  private place(name: string, files: Files, mode: number) {
    const root = join(this.directory, name);
    const digest = new Bun.CryptoHasher("sha256");
    for (const [path, file] of files) digest.update(`${path}\0${file.mode}\0`).update(file.text);
    const mark = digest.digest("hex").slice(0, 16);
    const before = this.written.get(name);
    if (before === mark) return;
    const own = `..${mark}`;
    for (const [path, file] of files) {
      const at = join(root, own, path);
      mkdirSync(dirname(at), { recursive: true });
      writeFileSync(at, file.text);
      chmodSync(at, file.mode || mode);
    }
    mkdirSync(join(root, own), { recursive: true });
    symlinkSync(own, join(root, "..data.new"));
    renameSync(join(root, "..data.new"), join(root, "..data"));
    for (const path of files.keys()) {
      const [first] = path.split("/");
      if (!existsSync(join(root, first))) {
        rmSync(join(root, first), { force: true });
        symlinkSync(join("..data", first), join(root, first));
      }
    }
    this.written.set(name, mark);
    if (before) rmSync(join(root, `..${before}`), { recursive: true, force: true });
  }

  private async diskOf(claim: string): Promise<string> {
    const { namespace } = this.pod.metadata;
    const at = `/api/v1/namespaces/${namespace}/persistentvolumeclaims/${claim}`;
    const held = await this.api.find(at);
    if (held?.status?.phase !== "Bound") throw new Error(`the claim ${claim} is not bound`);
    const disk = await this.api.get(`/api/v1/persistentvolumes/${held.spec.volumeName}`);
    return disk.spec.hostPath.path;
  }

  /** Makes each volume, or writes the files that changed since. */
  async write(changed = false) {
    for (const volume of this.pod.spec.volumes ?? []) {
      const filled = await this.filesOf(volume);
      if (filled) {
        this.paths.set(volume.name, join(this.directory, volume.name));
        this.place(volume.name, filled.files, filled.mode);
        continue;
      }
      if (changed) continue;
      const claim = volume.ephemeral
        ? `${this.pod.metadata.name}-${volume.name}`
        : volume.persistentVolumeClaim?.claimName;
      const path = claim
        ? await this.diskOf(claim)
        : (volume.hostPath?.path ?? join(this.directory, volume.name));
      mkdirSync(path, { recursive: true });
      if (volume.emptyDir) chmodSync(path, 0o777);
      this.paths.set(volume.name, path);
    }
  }

  renewAt(): number {
    return Math.min(...[...this.tokens.values()].map((token) => token.renewAt));
  }

  text = (volume: string, path: string) =>
    readFileSync(join(this.paths.get(volume) ?? "", path), "utf8");
}
