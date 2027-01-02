import {
  appendFileSync,
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createConnection, createServer, type Server } from "node:net";
import { join } from "node:path";
import type { Api, Kube } from "./api";
import { ApiError } from "./api";
import { tell } from "./processes";
import { fieldOf, Volumes } from "./volumes";

export const nodeName = "agent-system";
export const provisioner = "agent-system.legion.dev/disk";

/**
 * A Service. A pod reaches one whose ports differ from those of its pods through an address of its
 * own, so that the far side can tell the pods apart; any other name is this machine's own address.
 */
type Service = { names: string[]; relays: { port: number; to: number }[] };
export type NodeSettings = {
  api: Api;
  directory: string;
  /** The port and certificate at which the API server reads the logs of containers. */
  logs: { port: number; cert: string; key: string };
  /** Files and directories that stand over those of the image: path to source. */
  over: Record<string, string>;
  /** Paths that no pod has but the one with which the daemon tests the image: that test wants the plugins. */
  gone: string[];
  /** A second worker image: a pod whose container names it has this directory as its /opt/legion. */
  second?: { image: string; legion: string };
  env: Record<string, string>;
  /** Names of programs outside the cluster, which run on this machine too. */
  hosts: string[];
  /** The entry point of each image, by a part of its name. */
  entrypoints: [RegExp, string[]][];
};

const podScript = join(import.meta.dir, "pod.sh");
const now = () => new Date().toISOString().replace(/\.\d+Z$/, "Z");

function expanded(text: string, env: Record<string, string>): string {
  return text.replace(/\$\$|\$\(([A-Za-z_][A-Za-z0-9_.-]*)\)/g, (whole, name) =>
    whole === "$$" ? "$" : (env[name] ?? whole)
  );
}

function childrenOf(parent: number): { pid: number; name: string }[] {
  return readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .flatMap((pid) => {
      try {
        const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
        const end = stat.lastIndexOf(")");
        const own = Number(stat.slice(end + 2).split(" ")[1]) === parent;
        return own ? [{ pid: Number(pid), name: stat.slice(stat.indexOf("(") + 1, end) }] : [];
      } catch {
        return [];
      }
    });
}

type State = { waiting?: Kube; running?: Kube; terminated?: Kube };
/** The first process of a container, once it has become the container's command. */
function commandUnder(top: number): number | undefined {
  const [first] = childrenOf(top);
  const users = (pid: number) => readlinkSync(`/proc/${pid}/ns/user`);
  try {
    return first && users(first.pid) !== users(top) ? first.pid : undefined;
  } catch {
    return undefined;
  }
}

/** Top is the unshare above the first process of a container. */
type Held = { top: number; first: number; env: Record<string, string>; cwd: string };

class Container {
  state: State = { waiting: { reason: "PodInitializing" } };
  last: State = {};
  restarts = 0;
  ready = false;
  held: Held | undefined;
  private process: Bun.Subprocess | undefined;
  private first = 0;
  private id = "";

  constructor(
    private readonly pod: PodRun,
    readonly spec: Kube
  ) {}

  get log() {
    return join(this.pod.logs, `${this.spec.name}.log`);
  }

  private async env(): Promise<Record<string, string>> {
    const { pod, settings, ip } = this.pod;
    const env: Record<string, string> = {
      ...settings.env,
      HOSTNAME: pod.metadata.name,
      KUBERNETES_SERVICE_HOST: "127.0.0.1",
      KUBERNETES_SERVICE_PORT: new URL(settings.api.server).port,
    };
    const base = `/api/v1/namespaces/${pod.metadata.namespace}`;
    for (const each of this.spec.envFrom ?? []) {
      const source = each.secretRef ?? each.configMapRef;
      const kind = each.secretRef ? "secrets" : "configmaps";
      const object = await settings.api.find(`${base}/${kind}/${source.name}`);
      for (const [key, text] of Object.entries<string>(object?.data ?? {}))
        env[`${each.prefix ?? ""}${key}`] = each.secretRef ? atob(text) : text;
    }
    for (const { name, value, valueFrom } of this.spec.env ?? []) {
      const ref = valueFrom?.secretKeyRef ?? valueFrom?.configMapKeyRef;
      if (ref) {
        const kind = valueFrom.secretKeyRef ? "secrets" : "configmaps";
        const object = await settings.api.find(`${base}/${kind}/${ref.name}`);
        const text = object?.data?.[ref.key];
        if (text !== undefined) env[name] = valueFrom.secretKeyRef ? atob(text) : text;
        else if (!ref.optional) throw new Error(`${ref.name} has no key ${ref.key}`);
      } else if (valueFrom) env[name] = fieldOf(pod, valueFrom.fieldRef?.fieldPath ?? "", ip);
      else env[name] = expanded(value ?? "", env);
    }
    return env;
  }

  private mounts(): string {
    const { volumes, settings, directory } = this.pod;
    const second = settings.second?.image === this.spec.image ? settings.second : undefined;
    const probes = this.pod.pod.metadata.name.startsWith("legion-probe-");
    const gone = second || probes ? [] : settings.gone;
    const files = second
      ? {
          "/opt/legion": second.legion,
          ...Object.fromEntries(
            Object.entries(settings.over).filter(([path]) => !path.startsWith("/opt/legion/"))
          ),
        }
      : settings.over;
    const over = Object.entries(files)
      .filter(([path]) => !gone.includes(path))
      .map(([path, source]) => ({ path, source, how: "ro" }));
    const own = (this.spec.volumeMounts ?? []).map((mount: Kube) => {
      const root = volumes.paths.get(mount.name);
      if (!root) throw new Error(`the pod has no volume ${mount.name}`);
      const source = mount.subPath ? join(root, mount.subPath) : root;
      if (!existsSync(source)) mkdirSync(source, { recursive: true });
      return {
        path: mount.mountPath,
        source: realpathSync(source),
        how: mount.readOnly ? "ro" : "rw",
      };
    });
    const depth = ({ path }: { path: string }) => path.split("/").filter(Boolean).length;
    return [
      ...over,
      ...gone.map((path) => ({ path, source: "-", how: "gone" })),
      { path: "/etc/hosts", source: join(directory, "hosts"), how: "ro" },
      { path: "/etc/hostname", source: join(directory, "hostname"), how: "ro" },
      ...own.toSorted((a: { path: string }, b: { path: string }) => depth(a) - depth(b)),
    ]
      .map(({ path, source, how }) => `${source}\t${path}\t${how}\n`)
      .join("");
  }

  private async keep(stream: ReadableStream<Uint8Array>, name: string) {
    const decoder = new TextDecoder();
    let rest = "";
    for await (const bytes of stream) {
      const lines = (rest + decoder.decode(bytes, { stream: true })).split("\n");
      rest = lines.pop() ?? "";
      const at = new Date().toISOString();
      if (lines.length > 0)
        appendFileSync(this.log, lines.map((line) => `${at} ${name} F ${line}\n`).join(""));
    }
    if (rest) appendFileSync(this.log, `${new Date().toISOString()} ${name} F ${rest}\n`);
  }

  private entrypoint(): string[] {
    const { entrypoints } = this.pod.settings;
    return entrypoints.find(([image]) => image.test(this.spec.image))?.[1] ?? ["legion"];
  }

  /** Runs the container once and gives its exit code. */
  async run(): Promise<number> {
    const env = await this.env();
    const cwd = this.spec.workingDir ?? env.HOME ?? "/";
    const at = join(this.pod.directory, "containers", `${this.spec.name}-${this.restarts}`);
    mkdirSync(at, { recursive: true });
    writeFileSync(join(at, "mounts"), this.mounts());
    const words = [...(this.spec.command ?? this.entrypoint()), ...(this.spec.args ?? [])];
    const command = words.map((word: string) => expanded(word, env));
    this.id = `agent-system://${Bun.randomUUIDv7()}`;
    const child = Bun.spawn(
      ["/usr/bin/unshare", "-Urmpf", "--kill-child=SIGKILL", podScript, at, cwd, ...command],
      { env, stdin: null, stdout: "pipe", stderr: "pipe" }
    );
    this.process = child;
    const logs = Promise.all([
      this.keep(child.stdout, "stdout"),
      this.keep(child.stderr, "stderr"),
    ]);
    const begun = () => (existsSync(join(at, "ready")) ? commandUnder(child.pid) : undefined);
    let first = begun();
    for (; !first && child.exitCode === null && !child.signalCode; first = begun())
      await Bun.sleep(20);
    const startedAt = now();
    if (first) this.held = { top: child.pid, first, env, cwd };
    this.first ||= Date.now();
    this.state = { running: { startedAt } };
    this.ready = !this.spec.readinessProbe;
    if (this.spec.readinessProbe) void this.probe(child);
    await this.pod.tell();
    await child.exited;
    await Promise.race([logs, Bun.sleep(1000)]);
    const signal = child.signalCode ? (osSignals[child.signalCode] ?? 0) : 0;
    const exitCode = child.exitCode ?? 128 + signal;
    const reason = exitCode === 0 ? "Completed" : "Error";
    const finishedAt = now();
    this.held = undefined;
    this.ready = false;
    this.last = this.state;
    this.state = {
      terminated: { exitCode, reason, startedAt, finishedAt, containerID: this.id },
    };
    rmSync(at, { recursive: true, force: true });
    return exitCode;
  }

  private async probe(child: Bun.Subprocess) {
    const probe = {
      periodSeconds: 10,
      timeoutSeconds: 1,
      failureThreshold: 3,
      ...this.spec.readinessProbe,
    };
    const { httpGet, tcpSocket, exec, periodSeconds, timeoutSeconds, failureThreshold } = probe;
    let failures = 0;
    while (child.exitCode === null && !child.signalCode) {
      let good = false;
      try {
        const named = (port: unknown) =>
          this.spec.ports?.find(({ name }: Kube) => name === port)?.containerPort ?? port;
        if (httpGet) {
          const host = httpGet.host ?? "127.0.0.1";
          const url = `http://${host}:${named(httpGet.port)}${httpGet.path ?? "/"}`;
          good =
            (await fetch(url, { signal: AbortSignal.timeout(timeoutSeconds * 1000) })).status < 400;
        } else if (tcpSocket) {
          const socket = await Bun.connect({
            hostname: "127.0.0.1",
            port: Number(named(tcpSocket.port)),
            socket: { data() {} },
          });
          socket.end();
          good = true;
        } else if (exec && this.held) {
          const inside = Bun.spawn(entering(this.held, exec.command), {
            env: this.held.env,
            stdio: ["ignore", "ignore", "ignore"],
          });
          good = (await inside.exited) === 0;
        }
      } catch {}
      failures = good ? 0 : failures + 1;
      const ready = good || (this.ready && failures < failureThreshold);
      if (ready !== this.ready) {
        this.ready = ready && child.exitCode === null;
        await this.pod.tell();
      }
      await Bun.sleep(ready ? periodSeconds * 1000 : 500);
    }
  }

  signal(name: "SIGTERM" | "SIGKILL") {
    const child = this.process;
    if (!child || child.exitCode !== null || child.signalCode) return;
    for (const { pid } of childrenOf(child.pid))
      try {
        process.kill(pid, name);
      } catch {}
  }

  get runs() {
    return this.process !== undefined && this.process.exitCode === null && !this.process.signalCode;
  }

  status(): Kube {
    const { name, image } = this.spec;
    const { state, last, ready, restarts } = this;
    return {
      name,
      image,
      imageID: image,
      containerID: this.id,
      state,
      lastState: last.terminated ? last : {},
      ready: ready || (state.terminated?.exitCode === 0 && this.pod.isInit(name)),
      started: state.running !== undefined,
      restartCount: restarts,
    };
  }

  /** Runs the container, again and again where the pod's policy says so. */
  async runByPolicy(policy: string, first?: () => void): Promise<number> {
    for (let wait = 10_000; ; wait = Math.min(wait * 2, 300_000)) {
      const began = Date.now();
      const code = await this.run().catch((error) => {
        this.state = { waiting: { reason: "CreateContainerError", message: `${error}` } };
        appendFileSync(this.log, `${new Date().toISOString()} stderr F ${error}\n`);
        return 128;
      });
      first?.();
      if (this.pod.ending || policy === "Never" || (policy === "OnFailure" && code === 0)) {
        await this.pod.tell();
        return code;
      }
      if (Date.now() - began > 600_000) wait = 10_000;
      await this.pod.tell();
      const pause = this.restarts === 0 ? 0 : wait;
      if (pause > 0) {
        this.last = { terminated: this.state.terminated };
        this.state = { waiting: { reason: "CrashLoopBackOff", message: `back-off ${pause} ms` } };
        await this.pod.tell();
        for (const end = Date.now() + pause; Date.now() < end && !this.pod.ending; )
          await Bun.sleep(100);
      }
      if (this.pod.ending) return code;
      if (this.state.terminated) this.last = { terminated: this.state.terminated };
      this.restarts++;
    }
  }
}

const osSignals: Record<string, number> = {
  SIGHUP: 1,
  SIGINT: 2,
  SIGQUIT: 3,
  SIGABRT: 6,
  SIGKILL: 9,
  SIGSEGV: 11,
  SIGTERM: 15,
};

/** The words that start a command in a running container. */
export function entering({ top, first, cwd }: Held, command: string[]): string[] {
  const inside = [
    "-t",
    `${top}`,
    "-U",
    "--preserve-credentials",
    "-m",
    `--pid=/proc/${first}/ns/pid`,
  ];
  return [
    ...["/usr/bin/nsenter", ...inside, "--"],
    ...["/usr/bin/nsenter", "-t", "1", "-U", "--preserve-credentials", "--"],
    ...["/usr/bin/env", "-C", cwd, "--", ...command],
  ];
}

class PodRun {
  readonly directory: string;
  readonly logs: string;
  readonly volumes: Volumes;
  ending = false;
  private readonly init: Container[];
  private readonly main: Container[];
  private readonly relays = new Map<number, Server>();
  private readonly startTime = now();
  private initialized = false;
  private phase = "Pending";
  private telling = Promise.resolve();

  constructor(
    readonly settings: NodeSettings,
    readonly pod: Kube,
    readonly ip: string,
    private readonly services: ReadonlyMap<string, Service>
  ) {
    const { uid, namespace, name } = pod.metadata;
    this.directory = join(settings.directory, "pods", uid);
    this.logs = join(settings.directory, "logs", `${namespace}_${name}_${uid}`);
    mkdirSync(this.directory, { recursive: true });
    mkdirSync(this.logs, { recursive: true });
    this.volumes = new Volumes(settings.api, pod, join(this.directory, "volumes"), ip);
    this.init = (pod.spec.initContainers ?? []).map((spec: Kube) => new Container(this, spec));
    this.main = pod.spec.containers.map((spec: Kube) => new Container(this, spec));
    writeFileSync(join(this.directory, "hostname"), `${name}\n`);
    this.meetServices();
  }

  isInit = (name: string) => this.init.some(({ spec }) => spec.name === name);

  /** Writes the names that the pod knows and opens a relay for each Service that needs one. */
  meetServices() {
    const services = [...this.services.values()];
    const direct = services
      .filter(({ relays }) => relays.length === 0)
      .flatMap(({ names }) => names);
    const own = services.filter(({ relays }) => relays.length > 0);
    const text = [
      "127.0.0.1 localhost",
      ...[...this.settings.hosts, ...direct].map((name) => `127.0.0.1 ${name}`),
      ...own.flatMap(({ names }) => names).map((name) => `${this.ip} ${name}`),
      `${this.ip} ${this.pod.metadata.name}`,
    ].join("\n");
    writeFileSync(join(this.directory, "hosts"), `${text}\n`);
    for (const { port, to } of own.flatMap(({ relays }) => relays)) {
      if (this.relays.has(port)) continue;
      const relay = createServer({ allowHalfOpen: true }, (near) => {
        const ends = { host: "127.0.0.1", port: to, localAddress: this.ip, allowHalfOpen: true };
        const far = createConnection(ends);
        near.pipe(far).pipe(near);
        near.on("error", () => far.destroy()).on("close", () => far.destroy());
        far.on("error", () => near.destroy()).on("close", () => near.destroy());
      });
      relay.on("error", (error) => tell(`relay ${this.ip}:${port}: ${error}`));
      this.relays.set(port, relay.listen(port, this.ip));
    }
  }

  async begin() {
    const { metadata, spec } = this.pod;
    for (let said = ""; !this.ending; await Bun.sleep(300))
      try {
        await this.volumes.write();
        break;
      } catch (error) {
        if (`${error}` !== said) tell(`pod ${metadata.name} waits: ${error}`);
        said = `${error}`;
      }
    const policy = spec.restartPolicy ?? "Always";
    for (const container of this.init) {
      if (this.ending) return;
      if (container.spec.restartPolicy === "Always") {
        void container.runByPolicy("Always");
        while (!container.ready && !this.ending) await Bun.sleep(50);
        continue;
      }
      const code = await container.runByPolicy(policy === "Never" ? "Never" : "OnFailure");
      if (code !== 0) {
        this.phase = "Failed";
        return this.tell();
      }
    }
    if (this.ending) return;
    this.initialized = true;
    this.phase = "Running";
    const codes = await Promise.all(this.main.map((container) => container.runByPolicy(policy)));
    if (this.ending) return;
    this.phase = codes.every((code) => code === 0) ? "Succeeded" : "Failed";
    await this.tell();
  }

  async refresh() {
    try {
      await this.volumes.write(true);
    } catch (error) {
      tell(`pod ${this.pod.metadata.name} keeps its files: ${error}`);
    }
  }

  /** Writes what the pod does now to the API server and for the commands that enter it. */
  tell(): Promise<void> {
    this.telling = this.telling.then(async () => {
      const { metadata } = this.pod;
      const all = [...this.init, ...this.main];
      const held = Object.fromEntries(all.flatMap((c) => (c.held ? [[c.spec.name, c.held]] : [])));
      const file = join(
        this.settings.directory,
        "running",
        `${metadata.namespace}_${metadata.name}.json`
      );
      const main = this.main[0].spec.name;
      writeFileSync(file, JSON.stringify({ uid: metadata.uid, main, held }), { mode: 0o600 });
      const ready = this.main.every((container) => container.ready);
      const condition = (type: string, good: boolean) => ({
        type,
        status: good ? "True" : "False",
        ...(good ? {} : { reason: "ContainersNotReady" }),
        lastTransitionTime: this.changed(type, good),
      });
      const status = {
        phase: this.phase,
        podIP: this.ip,
        podIPs: [{ ip: this.ip }],
        hostIP: "127.0.0.1",
        hostIPs: [{ ip: "127.0.0.1" }],
        startTime: this.startTime,
        conditions: [
          condition("PodReadyToStartContainers", true),
          condition("Initialized", this.initialized),
          condition("ContainersReady", ready),
          condition("Ready", ready),
        ],
        initContainerStatuses: this.init.map((container) => container.status()),
        containerStatuses: this.main.map((container) => container.status()),
      };
      const at = `/api/v1/namespaces/${metadata.namespace}/pods/${metadata.name}/status`;
      try {
        await this.settings.api.patch(at, { metadata: { uid: metadata.uid }, status });
      } catch (error) {
        if (!(error instanceof ApiError) || ![404, 409].includes(error.status))
          tell(`status of ${metadata.name}: ${error}`);
      }
    });
    return this.telling;
  }

  private readonly since = new Map<string, { good: boolean; at: string }>();
  private changed(type: string, good: boolean): string {
    const held = this.since.get(type);
    if (held?.good === good) return held.at;
    const at = now();
    this.since.set(type, { good, at });
    return at;
  }

  /** Ends each container as the kubelet does, then the pod itself. */
  async end(seconds: number, gone: boolean) {
    if (this.ending) return;
    this.ending = true;
    const all = [...this.main, ...this.init];
    if (seconds > 0) for (const container of all) container.signal("SIGTERM");
    for (const end = Date.now() + seconds * 1000; Date.now() < end; await Bun.sleep(50))
      if (!all.some((container) => container.runs)) break;
    while (all.some((container) => container.runs)) {
      for (const container of all) container.signal("SIGKILL");
      await Bun.sleep(100);
    }
    for (const relay of this.relays.values()) relay.close();
    const { metadata } = this.pod;
    await this.tell();
    rmSync(
      join(this.settings.directory, "running", `${metadata.namespace}_${metadata.name}.json`),
      { force: true }
    );
    if (!gone)
      await this.settings.api
        .call("DELETE", `/api/v1/namespaces/${metadata.namespace}/pods/${metadata.name}`, {
          apiVersion: "v1",
          kind: "DeleteOptions",
          gracePeriodSeconds: 0,
          preconditions: { uid: metadata.uid },
        })
        .catch((error) => {
          if (!(error instanceof ApiError) || ![404, 409].includes(error.status)) throw error;
        });
    await remove(this.directory);
  }

  logOf(container: string) {
    return join(this.logs, `${container}.log`);
  }
  get name() {
    return `${this.pod.metadata.namespace}/${this.pod.metadata.name}`;
  }
  get first(): string {
    return this.main[0].spec.name;
  }
}

async function remove(directory: string) {
  const open = Bun.spawn(["chmod", "-R", "u+rwX", directory], {
    stdio: ["ignore", "ignore", "ignore"],
  });
  await open.exited;
  rmSync(directory, { recursive: true, force: true });
}

function readLog(file: string, query: URLSearchParams): string {
  if (!existsSync(file)) return "";
  const since = query.get("sinceTime")
    ? Date.parse(query.get("sinceTime") ?? "")
    : Date.now() - Number(query.get("sinceSeconds") ?? Number.POSITIVE_INFINITY) * 1000;
  let lines = readFileSync(file, "utf8").split("\n").filter(Boolean);
  lines = lines.filter((line) => Date.parse(line.slice(0, 24)) >= since);
  const tail = query.get("tailLines");
  if (tail !== null) lines = Number(tail) === 0 ? [] : lines.slice(-Number(tail));
  const stamped = query.get("timestamps") === "true";
  const text = lines
    .map((line) => {
      const [at, , , ...words] = line.split(" ");
      return `${stamped ? `${at} ` : ""}${words.join(" ")}\n`;
    })
    .join("");
  const limit = Number(query.get("limitBytes") ?? 0);
  return limit > 0 ? text.slice(0, limit) : text;
}

/** One node of the cluster: it runs each pod as a tree of processes of this machine. */
export class Node {
  private readonly pods = new Map<string, PodRun>();
  private readonly ended = new Map<string, PodRun>();
  private readonly services = new Map<string, Service>();
  private address = 0;

  constructor(private readonly settings: NodeSettings) {}

  private nextAddress(): string {
    this.address++;
    return `127.0.${1 + Math.floor(this.address / 250)}.${1 + (this.address % 250)}`;
  }

  async start() {
    const { api, directory, logs } = this.settings;
    for (const name of ["pods", "logs", "running", "disks"])
      mkdirSync(join(directory, name), { recursive: true });
    chmodSync(directory, 0o700);
    const room = { cpu: "512", memory: "4Ti", "ephemeral-storage": "100Ti", pods: "1000" };
    await api.make("/api/v1/nodes", {
      apiVersion: "v1",
      kind: "Node",
      metadata: {
        name: nodeName,
        labels: {
          "kubernetes.io/hostname": nodeName,
          "kubernetes.io/os": "linux",
          "kubernetes.io/arch": "amd64",
        },
      },
    });
    const at = now();
    await api.patch(`/api/v1/nodes/${nodeName}/status`, {
      status: {
        capacity: room,
        allocatable: room,
        addresses: [{ type: "InternalIP", address: "127.0.0.1" }],
        daemonEndpoints: { kubeletEndpoint: { Port: logs.port } },
        conditions: [
          {
            type: "Ready",
            status: "True",
            reason: "KubeletReady",
            lastHeartbeatTime: at,
            lastTransitionTime: at,
          },
        ],
        nodeInfo: {
          architecture: "amd64",
          bootID: "agent-system",
          containerRuntimeVersion: "agent-system://1",
          kernelVersion: "0",
          kubeProxyVersion: "",
          kubeletVersion: "v1.36.2",
          machineID: "agent-system",
          operatingSystem: "linux",
          osImage: "agent-system",
          systemUUID: "agent-system",
        },
      },
    });
    await api.patch(
      `/api/v1/nodes/${nodeName}`,
      { spec: { taints: null } },
      "application/merge-patch+json"
    );
    this.serveLogs();
    void api.follow("/api/v1/services", (service, gone) => {
      const { uid, name, namespace } = service.metadata;
      const long = `${name}.${namespace}.svc`;
      const ports = (service.spec.ports ?? []).map(({ port, targetPort }: Kube) => ({
        port,
        to: Number(targetPort) || port,
      }));
      const differs = ports.some(({ port, to }: { port: number; to: number }) => port !== to);
      if (gone) this.services.delete(uid);
      else
        this.services.set(uid, {
          names: [long, `${long}.cluster.local`],
          relays: differs ? ports : [],
        });
      for (const pod of this.pods.values()) pod.meetServices();
    });
    void api.follow(`/api/v1/pods?fieldSelector=spec.nodeName%3D${nodeName}`, (pod, gone) =>
      this.meet(pod, gone)
    );
    for (const [kind, path] of [
      ["secret", "secrets"],
      ["configMap", "configmaps"],
    ] as const)
      void api.follow(`/api/v1/${path}`, ({ metadata }, gone) => {
        if (gone) return;
        for (const own of this.pods.values())
          if (
            own.pod.metadata.namespace === metadata.namespace &&
            own.volumes.uses(kind, metadata.name)
          )
            void own.refresh();
      });
    void api.follow("/api/v1/persistentvolumeclaims", (claim, gone) => {
      if (!gone) this.makeDisk(claim).catch((error) => tell(`disk: ${error}`));
    });
    void api.follow("/api/v1/persistentvolumes", async (disk, gone) => {
      if (gone) await remove(disk.spec.hostPath.path);
      else if (disk.status?.phase === "Released")
        await api.call("DELETE", `/api/v1/persistentvolumes/${disk.metadata.name}`).catch(() => {});
    });
    setInterval(() => {
      for (const pod of this.pods.values())
        if (pod.volumes.renewAt() < Date.now()) void pod.refresh();
    }, 5000);
  }

  private meet(pod: Kube, gone: boolean) {
    const { uid, name, deletionTimestamp, deletionGracePeriodSeconds } = pod.metadata;
    const held = this.pods.get(uid);
    if (gone || deletionTimestamp) {
      if (!held) return;
      const seconds = gone ? 0 : (deletionGracePeriodSeconds ?? 30);
      void held.end(seconds, gone).finally(() => {
        this.pods.delete(uid);
        this.ended.set(uid, held);
      });
      return;
    }
    if (held || ["Succeeded", "Failed"].includes(pod.status?.phase)) return;
    const ip = this.nextAddress();
    const own = new PodRun(this.settings, pod, ip, this.services);
    this.pods.set(uid, own);
    own.begin().catch((error) => tell(`pod ${name}: ${error}`));
  }

  private async makeDisk(claim: Kube) {
    const { api, directory } = this.settings;
    const { namespace, name, uid, annotations } = claim.metadata;
    if (
      claim.spec.volumeName ||
      annotations?.["volume.kubernetes.io/storage-provisioner"] !== provisioner
    )
      return;
    await api.make("/api/v1/persistentvolumes", {
      apiVersion: "v1",
      kind: "PersistentVolume",
      metadata: {
        name: `disk-${uid}`,
        annotations: { "pv.kubernetes.io/provisioned-by": provisioner },
      },
      spec: {
        accessModes: claim.spec.accessModes,
        capacity: { storage: claim.spec.resources.requests.storage },
        claimRef: { apiVersion: "v1", kind: "PersistentVolumeClaim", namespace, name, uid },
        hostPath: { path: join(directory, "disks", uid) },
        persistentVolumeReclaimPolicy: "Delete",
        storageClassName: claim.spec.storageClassName,
      },
    });
  }

  private serveLogs() {
    const { port, cert, key } = this.settings.logs;
    const find = (namespace: string, name: string) =>
      [...this.pods.values()].findLast((pod) => pod.name === `${namespace}/${name}`);
    Bun.serve({
      hostname: "127.0.0.1",
      port,
      idleTimeout: 0,
      tls: { cert: readFileSync(cert), key: readFileSync(key) },
      fetch(request) {
        const url = new URL(request.url);
        const [, kind, namespace, name, container] = url.pathname.split("/");
        const pod = kind === "containerLogs" ? find(namespace, name) : undefined;
        if (!pod) return new Response("there is no such pod here", { status: 404 });
        const file = pod.logOf(container || pod.first);
        const first = readLog(file, url.searchParams);
        if (url.searchParams.get("follow") !== "true") return new Response(first);
        let read = existsSync(file) ? Bun.file(file).size : 0;
        const more = async function* () {
          yield first;
          while (!pod.ending && !request.signal.aborted) {
            const { size } = Bun.file(file);
            if (size > read) {
              const text = await Bun.file(file).slice(read, size).text();
              read = size;
              yield text.replace(/^\S+ \S+ F /gm, "");
            }
            await Bun.sleep(200);
          }
        };
        return new Response(more() as unknown as BodyInit);
      },
    });
  }

  async end() {
    await Promise.all([...this.pods.values()].map((pod) => pod.end(0, true)));
  }
}
