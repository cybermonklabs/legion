import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { createServer, type Server, type Socket } from "node:net";
import { join } from "node:path";
import { cleanEnvironment, command, jsonl, lines, Process, record, Rpc, until, type Json } from "./host-records-runtime";
import type { Model } from "./host-records-model";

export type Rig = { root: string; work: string; listener: string; dispatch: string; nats: string; localNats: string; database: string; databaseFile: string; claude: string; plugin: string; basePlugin?: string; legion: string; agentToken: string };
export class Host {
  readonly id: string;
  readonly run: string;
  readonly root: string;
  generation = 0;
  process?: Process;
  url = "";
  pod?: string;
  uid?: string;
  server?: Server;
  rpc?: Rpc;
  launcherSocket?: Socket;
  active = false;
  readonly pods: Json[] = [];
  image?: string;
  transcriptPath?: string;
  forkFrom?: string;
  constructor(readonly rig: Rig, readonly model: Model, readonly dir: string, readonly placement: "local" | "pod", readonly terminal = false, id = randomUUID(), run = randomUUID(), sharedRoot?: string) {
    this.run = run;
    this.id = id;
    this.root = sharedRoot ?? (placement === "pod" ? "/proof/session" : mkdtempSync("/tmp/hr-"));
    mkdirSync(dir, { recursive: true });
  }
  kubectl(...args: string[]): Promise<string> {
    assert(process.env.HOST_RECORDS_KUBECONFIG && process.env.HOST_RECORDS_KUBE_CONTEXT, "The kind driver must supply its own kubeconfig and context");
    return command(["kubectl", "--kubeconfig", process.env.HOST_RECORDS_KUBECONFIG!, "--context", process.env.HOST_RECORDS_KUBE_CONTEXT!, "-n", "legion", ...args]);
  }
  launch(resume: boolean, plugin = this.rig.plugin): Json {
    return { session: this.id, run: this.run, root: this.root, plugin: this.placement === "pod" ? "/opt/legion/claude-envoy" : plugin,
      model: this.model.url, listener: this.rig.listener, nats: this.rig.nats, dispatch: this.rig.dispatch, agentToken: this.rig.agentToken,
      resume, forkFrom: this.forkFrom, terminal: this.terminal, bun: this.placement === "pod" ? "/usr/local/bin/bun" : process.execPath,
      claude: this.placement === "pod" ? "/proof/claude/node_modules/.bin/claude" : this.rig.claude,
      legion: this.placement === "pod" ? "/opt/legion/bin/legion" : this.rig.legion, bind: "127.0.0.1", controlPort: this.placement === "pod" ? 8787 : 0 };
  }
  async start(resume = false, plugin = this.rig.plugin): Promise<void> {
    this.generation += 1;
    if (this.placement === "local") {
      this.process = new Process([process.execPath, join(this.rig.root, "scripts/e2e/lib/host-records-agent.ts")], join(this.dir, `launch-${this.generation}`), cleanEnvironment({ HOST_RECORDS_LAUNCH_JSON: JSON.stringify(this.launch(resume, plugin)), HOST_RECORDS_RUN: this.run }));
      const ready = await until("the real host control endpoint", () => this.process!.rows.find((row) => row.ready === true), 120_000);
      this.url = `http://127.0.0.1:${ready.port}`;
    } else await this.startPod(resume);
    this.active = true;
    if (this.terminal) await until("the actual terminal prompt", async () => (await this.state()).prompt ? true : undefined, 120_000);
    await this.prompt(`HOST-RECORDS-START-${this.generation}`);
    await until("the packed plugin registration", async () => {
      const answer = await fetch(`${this.rig.listener}/v1/registry/${this.id}`, { signal: AbortSignal.timeout(3000) });
      return answer.ok ? true : undefined;
    }, 120_000);
    await until("the completed real startup row", async () => jsonl(await this.file("transcript")).some((row) => row.type === "user" && JSON.stringify(row.message).includes(`HOST-RECORDS-START-${this.generation}`)) ? true : undefined, 120_000);
    this.transcriptPath = (await this.state()).transcript;
  }
  async startPod(resume: boolean): Promise<void> {
    const image = this.image ?? process.env.HOST_RECORDS_IMAGE;
    assert(image && (/@sha256:[0-9a-f]{64}$/.test(image) || image === process.env.HOST_RECORDS_VERIFIED_LOCAL_IMAGE), "The candidate image must have a verified digest or a source-bound local image ID");
    const advertise = process.env.HOST_RECORDS_ADVERTISE_HOST;
    assert(advertise, "The native VM address must be reachable from kind");
    const connected = Promise.withResolvers<void>();
    this.server = createServer((socket) => {
      this.launcherSocket = socket;
      let first = true;
      lines(socket, (line) => {
        const row = JSON.parse(line);
        if (!first) return;
        first = false;
        assert.equal(row.type, "launcher_hello");
        assert.equal(row.token, this.run);
        this.uid = row.podUid;
        record(join(this.dir, "launcher-hello.jsonl"), { ...row, token: "[run-local token]" });
        socket.write(`${JSON.stringify({ type: "launcher_hello_ack" })}\n`);
        this.rpc = new Rpc(socket, join(this.dir, `launcher-${this.generation}.jsonl`));
        connected.resolve();
      });
    });
    const listening = Promise.withResolvers<void>();
    this.server.once("error", listening.reject);
    this.server.listen(0, "0.0.0.0", listening.resolve);
    await listening.promise;
    const address = this.server.address();
    assert(address && typeof address !== "string");
    const name = `host-records-${this.run.slice(0, 8)}-${this.generation}`;
    this.pod = name;
    const source = readFileSync(join(this.rig.root, "scripts/e2e/lib/host-records-agent.ts"), "utf8");
    const dsn = new URL(readFileSync(this.rig.databaseFile, "utf8").trim());
    assert(process.env.HOST_RECORDS_SESSION_PG_HOST && process.env.HOST_RECORDS_SESSION_PG_PORT, "The isolated PostgreSQL pod address is required");
    dsn.hostname = process.env.HOST_RECORDS_SESSION_PG_HOST!;
    dsn.port = process.env.HOST_RECORDS_SESSION_PG_PORT!;
    const config = { apiVersion: "v1", kind: "ConfigMap", metadata: { name }, data: { "agent.ts": source, dsn: dsn.toString() } };
    const configFile = join(this.dir, `config-${this.generation}.json`);
    writeFileSync(configFile, JSON.stringify(config), { mode: 0o600 });
    await this.kubectl("create", "-f", configFile);
    const sandbox = { apiVersion: "agents.x-k8s.io/v1beta1", kind: "Sandbox", metadata: { name }, spec: { operatingMode: "Running", podTemplate: { metadata: { labels: { "host-records-run": this.run } }, spec: {
      restartPolicy: "Never", automountServiceAccountToken: false, runtimeClassName: "gvisor", terminationGracePeriodSeconds: 1,
      securityContext: { runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000 },
      volumes: [{ name: "disk", emptyDir: {} }, { name: "driver", configMap: { name } }],
      containers: [{ name: "roles", image, imagePullPolicy: "IfNotPresent", resources: { requests: { cpu: "1", memory: "2Gi" }, limits: { cpu: "2", memory: "4Gi" } },
        volumeMounts: [{ name: "disk", mountPath: "/proof" }, { name: "driver", mountPath: "/driver", readOnly: true }],
        env: [{ name: "POD_UID", valueFrom: { fieldRef: { fieldPath: "metadata.uid" } } }],
        command: ["/bin/bash", "-c", "mkdir -p /proof/private /proof/claude; cp /opt/legion/claude-code/package*.json /proof/claude/; printf '%s' \"$1\" > /proof/token; cd /proof/claude && npm ci --ignore-scripts --no-audit --no-fund && exec legion launcher --connect \"$2\" --sandbox \"$3\" --pod-uid \"$POD_UID\" --token-file /proof/token --role implementer --private-dir /proof/private", "host-records", this.run, `tcp://${advertise}:${address.port}`, name] }] } } } };
    const manifest = join(this.dir, `sandbox-${this.generation}.json`);
    writeFileSync(manifest, JSON.stringify(sandbox));
    await this.kubectl("create", "-f", manifest);
    const deadline = setTimeout(() => connected.reject(new Error("The real pod launcher did not connect in 180 seconds")), 180_000);
    try { await connected.promise; } finally { clearTimeout(deadline); }
    const podList = JSON.parse(await this.kubectl("get", "pods", "-l", `host-records-run=${this.run}`, "-o", "json"));
    const pod = podList.items.find((item: Json) => item.metadata.uid === this.uid);
    assert(pod, "The launcher's actual pod UID was not in the isolated cluster");
    this.pod = pod.metadata.name;
    this.url = "http://127.0.0.1:8787";
    const launch = this.launch(resume);
    const transcript = resume ? await this.sqlTranscriptPath() : undefined;
    const start = { type: "launcher_start", id: randomUUID(), generation: this.generation, claim: this.run,
      argv: ["/usr/local/bin/bun", "/driver/agent.ts"], env: [`HOST_RECORDS_LAUNCH_JSON=${JSON.stringify(launch)}`, `LEGION_CLAUDE_SESSION_ID=${this.id}`, "CLAUDE_CONFIG_DIR=/proof/session/config", "LEGION_HOST_RECORDS_PROOF_DIR=/proof/session/proof", "OMP_SESSION_STORAGE=sql", "OMP_SESSION_SQL_DSN_FILE=/driver/dsn", "OMP_SESSION_SQL_CREATE_TABLE=1", "PATH=/opt/legion/bin:/usr/local/bin:/usr/bin:/bin", "HOME=/proof/session/home"], ...(transcript ? { resumeFile: transcript } : {}) };
    const answer = await this.rpc!.call(start);
    assert.equal(answer.ok, true, answer.error);
    this.pods.push({ generation: this.generation, uid: this.uid, pod: this.pod, image: pod.spec.containers[0].image, imageID: pod.status.containerStatuses?.[0]?.imageID });
    writeFileSync(join(this.dir, "pods.json"), JSON.stringify(this.pods, null, 2));
    await until("the actual pod host endpoint", async () => { try { return (await this.state()).session === this.id ? true : undefined; } catch { return undefined; } }, 120_000);
  }
  async request(path: string, body?: Json): Promise<Response> {
    if (this.placement === "pod") {
      const raw = await this.kubectl("exec", this.pod!, "-c", "roles", "--", "curl", "-sS", "--max-time", "90", "-X", body === undefined ? "GET" : "POST", "-H", `x-host-records-run: ${this.run}`, "-H", "content-type: application/json", ...(body === undefined ? [] : ["--data-binary", JSON.stringify(body)]), "-w", "\n%{http_code}", `${this.url}${path}`);
      const split = raw.lastIndexOf("\n");
      return new Response(raw.slice(0, split), { status: Number(raw.slice(split + 1)) });
    }
    return fetch(`${this.url}${path}`, { method: body === undefined ? "GET" : "POST", headers: { "x-host-records-run": this.run, "content-type": "application/json" }, ...(body === undefined ? {} : { body: JSON.stringify(body) }), signal: AbortSignal.timeout(90_000) });
  }
  async state(): Promise<Json> { const response = await this.request("/state"); assert(response.ok); return response.json(); }
  async prompt(content: string): Promise<void> { assert((await this.request("/prompt", { content })).ok); }
  async control(operation: string, action = "hold", eventId?: string): Promise<void> { assert((await this.request("/control", { operation, action, ...(eventId ? { eventId } : {}) })).ok); }
  async clearControl(): Promise<void> { assert((await this.request("/clear-control", {})).ok); }
  async signal(signal: "SIGSTOP" | "SIGCONT"): Promise<void> { const answer = await this.request("/signal", { signal }); assert(answer.ok, await answer.clone().text()); }
  async periodicOnly(): Promise<void> { assert((await this.request("/keeper-control", { requestedSave: "periodic-only" })).ok); }
  async socket(kind: string, body: Json): Promise<Json> { const answer = await this.request("/socket", { kind, body }); assert(answer.ok, await answer.clone().text()); return answer.json(); }
  async file(name: string): Promise<string> { const answer = await this.request(`/files?name=${encodeURIComponent(name)}`); if (answer.status === 404) return ""; assert(answer.ok); return answer.text(); }
  async sql(sql: string): Promise<Json[]> {
    const dsn = readFileSync(this.rig.databaseFile, "utf8").trim();
    const url = new URL(dsn);
    return jsonl(await command(["psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", sql], undefined, cleanEnvironment({ PGHOST: url.hostname, PGPORT: url.port || "5432", PGUSER: decodeURIComponent(url.username), PGPASSWORD: decodeURIComponent(url.password), PGDATABASE: url.pathname.slice(1) })));
  }
  async sqlTranscriptPath(): Promise<string> {
    const rows = await this.sql(`select row_to_json(t) from (select path from public.omp_session_files where right(path,43)='/${this.id}.jsonl') t`);
    assert.equal(rows.length, 1); return rows[0]!.path;
  }
  async stored(name: "transcript" | "records"): Promise<string> {
    if (this.placement === "local") {
      if (this.active) return this.file(name);
      const path = name === "transcript" ? this.localTranscript() : join(this.root, "config", `envoy-host-records-${this.id}.jsonl`);
      return existsSync(path) ? readFileSync(path, "utf8") : "";
    }
    const path = name === "transcript" ? await this.sqlTranscriptPath() : `/proof/session/config/envoy-host-records-${this.id}.jsonl`;
    const escaped = path.replaceAll("'", "''");
    const rows = await this.sql(`select row_to_json(t) from (select kind,start_offset,content from (select 0 kind,0::bigint start_offset,content from public.omp_session_files where path='${escaped}' union all select 1,start_offset,content from public.omp_session_files_parts where path='${escaped}') p order by kind,start_offset) t`);
    return rows.map((row) => row.content).join("");
  }
  async capture(label: string): Promise<void> {
    for (const name of ["transcript", "records", "events", "output"]) writeFileSync(join(this.dir, `${label}-${name}.jsonl`), await this.file(name), { mode: 0o600 });
    if (this.placement === "pod") for (const name of ["transcript", "records"] as const) writeFileSync(join(this.dir, `${label}-sql-${name}.jsonl`), await this.stored(name), { mode: 0o600 });
  }
  localTranscript(): string {
    if (this.transcriptPath) return this.transcriptPath;
    const projects = join(this.root, "config", "projects");
    const paths = readdirSync(projects).map((name) => join(projects, name, `${this.id}.jsonl`)).filter(existsSync);
    assert.equal(paths.length, 1);
    return paths[0]!;
  }
  async replaceStored(name: "transcript" | "records", content?: string): Promise<void> {
    const path = name === "transcript" ? this.placement === "pod" ? await this.sqlTranscriptPath() : this.localTranscript() : join(this.root, "config", `envoy-host-records-${this.id}.jsonl`);
    if (this.placement === "local") {
      if (content === undefined) rmSync(path); else writeFileSync(path, content);
      return;
    }
    const quoted = path.replaceAll("'", "''");
    const body = content?.replaceAll("'", "''");
    await this.sql(`begin; delete from public.omp_session_files_parts where path='${quoted}'; ${content === undefined ? `delete from public.omp_session_files where path='${quoted}';` : `update public.omp_session_files set content='${body}',byte_len=${Buffer.byteLength(content)} where path='${quoted}';`} commit;`);
  }
  async killExecutables(): Promise<void> {
    if (this.placement === "local") {
      const run = this.run;
      const pids = readdirSync("/proc").filter((name) => /^\d+$/.test(name)).flatMap((name) => {
        try { return readFileSync(`/proc/${name}/environ`, "utf8").split("\0").includes(`HOST_RECORDS_RUN=${run}`) ? [Number(name)] : []; }
        catch (error) { if (["ENOENT", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? "")) return []; throw error; }
      });
      record(join(this.dir, "killed-executables.jsonl"), { at: Date.now(), pids });
      for (const pid of pids) try { process.kill(pid, "SIGKILL"); } catch (error) { if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error; }
      await this.process!.exited;
      await until("the real Claude and plugin executables to end", () => pids.every((pid) => {
        try { const raw = readFileSync(`/proc/${pid}/stat`, "utf8"); return ["Z", "X"].includes(raw.slice(raw.lastIndexOf(")") + 2).split(" ")[0]!); }
        catch (error) { if ((error as NodeJS.ErrnoException).code === "ENOENT") return true; throw error; }
      }) ? true : undefined);
      return;
    }
    const script = `const fs=require("fs");const p=[];for(const n of fs.readdirSync("/proc")){if(!/^\\d+$/.test(n))continue;try{if(fs.readFileSync("/proc/"+n+"/environ","utf8").split("\\0").includes("HOST_RECORDS_RUN="+process.argv[1]))p.push(+n)}catch(e){if(e.code!=="ENOENT"&&e.code!=="ESRCH")throw e}}console.log(JSON.stringify({at:Date.now(),pids:p}));for(const n of p)try{process.kill(n,"SIGKILL")}catch(e){if(e.code!=="ESRCH")throw e}`;
    const killed = await this.kubectl("exec", this.pod!, "-c", "roles", "--", "node", "-e", script, this.run);
    writeFileSync(join(this.dir, `killed-${this.generation}.json`), killed);
  }
  async kill(deleteDisk = true): Promise<void> {
    if (this.placement === "local") { await this.killExecutables(); this.active = false; return; }
    if (this.pod) {
      writeFileSync(join(this.dir, `pod-${this.generation}.log`), await this.kubectl("logs", this.pod, "-c", "roles"));
      await this.killExecutables();
      if (deleteDisk) {
        const sandbox = `host-records-${this.run.slice(0, 8)}-${this.generation}`;
        await this.kubectl("delete", "sandbox", sandbox, "--wait=false");
        await this.kubectl("delete", "pod", this.pod, "--grace-period=0", "--force=true", "--wait=true", "--timeout=120s");
        await this.kubectl("delete", "configmap", sandbox);
      }
    }
    this.launcherSocket?.destroy();
    const closed = Promise.withResolvers<void>();
    if (this.server) this.server.close(() => closed.resolve()); else closed.resolve();
    await closed.promise;
    this.active = false;
  }
}
