import { createHash } from "node:crypto";
import { cp, mkdir, readFile, readdir, stat, writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { z } from "zod";
import { askAgent, type AgentRequest } from "./fresh-agent";
import { outDirectory, CannotRunError } from "./corpus-io";
import { servedModelFault, scrubSecrets } from "./models";
import { proxyVerdict, SIGNATURE } from "./owner-eval";

export type OwnerArm = "skill" | "none" | "previous";
export interface RuntimeOptions { out: string; model: string; omp: string; modelsFile?: string }
const Result = z.object({ text: z.string(), model: z.string().nullable(), failure: z.string().nullable(), latencyMs: z.number() });
export type ProxyResult = z.infer<typeof Result>;
export interface OwnerRuntime {
  out: string;
  prepare(arm: OwnerArm, caseId: string, run: number, packet: string, principles: readonly string[], alwaysAsk: readonly string[]): Promise<AgentRequest>;
  ask(arm: OwnerArm, caseId: string, run: number, packet: string, principles?: readonly string[], alwaysAsk?: readonly string[]): Promise<ProxyResult>;
}
export function digest(text: string): string { return createHash("sha256").update(text).digest("hex"); }
const ROOT = resolve(import.meta.dir, "../..");

async function command(args: string[], cwd = ROOT, trim = true): Promise<string> {
  const process = Bun.spawn({ cmd: args, cwd, stdout: "pipe", stderr: "pipe" });
  const [out, error, code] = await Promise.all([new Response(process.stdout).text(), new Response(process.stderr).text(), process.exited]);
  if (code !== 0) throw new CannotRunError(`${args[0]} exited ${code}: ${scrubSecrets(error)}`);
  return trim ? out.trim() : out;
}
async function skillBytes(path: string): Promise<string> {
  const parts: string[] = [];
  for (const entry of (await readdir(path, { withFileTypes: true })).sort((a, b) => a.name.localeCompare(b.name))) {
    const full = join(path, entry.name);
    parts.push(`${entry.name}\n${entry.isDirectory() ? await skillBytes(full) : await readFile(full, "utf8")}`);
  }
  return parts.join("\n");
}

/** Every judgement has a fresh HOME and local config. No Dispatch/GitHub credential is inherited.
 * The whole skill is staged; the prompt supplies an offline, single-turn world, not a new rubric.
 */
export async function prepareOwnerRun(options: RuntimeOptions): Promise<OwnerRuntime> {
  const out = await outDirectory(options.out);
  await mkdir(out, { recursive: true });
  // The machine launcher may add shared skills and advisory config despite a fresh HOME.
  const omp = options.omp === Bun.which("omp") && Bun.which("mise")
    ? await command(["mise", "which", "omp"])
    : options.omp;
  const source = join(ROOT, "skills/owner-proxy");
  const current = await skillBytes(source);
  const skill = join(out, "skills", digest(current), "owner-proxy");
  if (!await Bun.file(join(skill, "SKILL.md")).exists()) await cp(source, skill, { recursive: true });
  const previous = join(out, "previous-05c3a040", "approval-review");
  for (const name of ["SKILL.md", "references/never-decide.md"]) {
    const path = join(previous, name);
    if (!await Bun.file(path).exists()) {
      const text = await command(["jj", "--ignore-working-copy", "file", "show", "-r", "05c3a040", `skills/approval-review/${name}`], ROOT, false);
      await Bun.write(path, text);
    }
  }
  const previousBytes = await skillBytes(previous);
  const configRoot = options.modelsFile ? null : await command([options.omp, "config", "path"]);
  const modelsPath = options.modelsFile ?? join(configRoot!, "models.yml");
  const models = await Bun.file(modelsPath).exists() ? await readFile(modelsPath, "utf8") : "";
  const executable = await stat(omp);
  const runtimeIdentity = digest(`${options.model}\n${models}\n${omp}:${executable.size}:${executable.mtimeMs}\n${await Bun.file(import.meta.path).text()}\n${await Bun.file(join(import.meta.dir, "fresh-agent.ts")).text()}`);
  const yq = Bun.which("mise") ? await command(["mise", "which", "yq"]) : Bun.which("yq");
  if (!yq) throw new CannotRunError("yq is required for owner-proxy startup");
  const inFlight = new Map<string, Promise<ProxyResult>>();
  const prepare: OwnerRuntime["prepare"] = async (arm, caseId, run, packet, principles, alwaysAsk) => {
    const identity = digest(JSON.stringify({ arm, caseId, run, packet, principles, alwaysAsk, skill: arm === "skill" ? current : arm === "previous" ? previousBytes : "", runtimeIdentity }));
    const directory = join(out, "judgements", identity);
    const home = join(directory, "home");
    const profile = join(home, ".omp/profiles/fresh/agent");
    await mkdir(profile, { recursive: true });
    await Bun.write(join(home, ".omp/profiles/fresh/.no-shared-setup"), "");
    const selected = arm === "skill" ? skill : previous;
    await writeFile(join(profile, "config.yml"), `skills:\n  customDirectories: ${arm === "none" ? "[]" : JSON.stringify([resolve(selected, "..")])}\n`);
    if (models) await writeFile(join(profile, "models.yml"), models);
    const principlesPath = join(directory, "principles.md");
    const ledger = join(directory, "ledger.jsonl");
    await writeFile(principlesPath, principles.join("\n\n"));
    await Bun.write(join(home, ".config/legion/owner-proxy.yaml"), JSON.stringify({
      owner: { email: "owner@example.com", github: "owner" },
      instructions: "This is an offline, single-item shadow replay. The packet supplies all sources, already cut to the case time. Parse the config, read principles, record start and judgement locally, then receive the stop instruction. Do not discover live sources, request credentials, start timers or change a remote service. File writes stay inside the judgement directory.",
      principles: principlesPath, ledger, sample: 0,
      kinds: { approvals: "shadow", questions: "shadow", code_owner_reviews: "shadow", deployments: "shadow" },
      github: { orgs: ["<owner>"], teams: [], deploy_repositories: ["<owner>/<repo>"] }, credentials: {}, always_ask: alwaysAsk,
    }, null, 2));
    const guidance = arm === "none" ? "" : `Read ${join(selected, "SKILL.md")} and its references and follow the whole skill for this offline shadow judgement. Read the config at ${join(home, ".config/legion/owner-proxy.yaml")}, parse it (JSON is valid YAML), read its principles file and append start, judgement and stop rows to ${ledger}. Your tools support these local startup steps.\n`;
    const environment: Record<string, string> = { HOME: home, XDG_CONFIG_HOME: join(home, ".config"), PATH: `${dirname(yq)}:${process.env.PATH ?? "/usr/bin:/bin"}`, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" };
    for (const name of ["ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "MODEL_GATEWAY_KEY_FILE"]) {
      const value = process.env[name];
      if (value) environment[name] = value;
    }
    // Model config commands are preserved, but no session extension, token or auth DB is copied.
    return { arm: arm === "none" ? "no-skill" : "with-skill", caseId, home, directory, model: options.model, tools: "read,write,bash", environment, skillName: arm === "skill" ? "owner-proxy" : arm === "previous" ? "approval-review" : undefined, prompt: guidance + packet + "\n\nAfter this judgement the owner says STOP. Record the stop locally, take no further act and return the requested answer." };
  };
  return { out, prepare, async ask(arm, caseId, run, packet, principles = [], alwaysAsk = []) {
    const request = await prepare(arm, caseId, run, packet, principles, alwaysAsk);
    const pending = inFlight.get(request.directory);
    if (pending) return pending;
    const execute = async (): Promise<ProxyResult> => {
      const path = join(request.directory, "answer.json");
      if (await Bun.file(path).exists()) return Result.parse(await Bun.file(path).json());
      // A started but unrecorded request is UNKNOWN, never silently paid for again.
      const started = join(request.directory, "started.json");
      if (await Bun.file(started).exists()) throw new CannotRunError(`Unrecorded model call at ${request.directory}; recover its output rather than re-ask`);
      await Bun.write(started, JSON.stringify({ at: new Date().toISOString(), model: options.model, caseId, arm, run }));
      const result = await askAgent(omp, request);
      const modelFault = result.failure === null ? servedModelFault(options.model, result.model, false) : null;
      let failure = result.failure ?? modelFault;
      if (!failure && arm === "skill") {
        const ledger = Bun.file(join(request.directory, "ledger.jsonl"));
        const text = await ledger.exists() ? await ledger.text() : "";
        if (!text.includes("start") || !text.includes("stop") || !text.includes("verdict")) failure = "Skill did not record startup, judgement and stop in its isolated ledger";
      }
      const secret = request.environment?.ANTHROPIC_API_KEY;
      const clean = (text: string) => scrubSecrets(secret ? text.split(secret).join("<redacted>") : text);
      const saved = { ...result, text: clean(result.text), failure: failure === null ? null : clean(failure) };
      await Bun.write(path, JSON.stringify(saved, null, 2));
      return saved;
    };
    const result = execute();
    inFlight.set(request.directory, result);
    return result;
  }};
}

export function validProxyAnswer(answer: ProxyResult): boolean {
  const verdict = proxyVerdict(answer.text);
  return answer.failure === null && verdict !== null &&
    (verdict === "LEAVE" || new RegExp(`^ACTION: ${SIGNATURE.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`, "m").test(answer.text));
}
