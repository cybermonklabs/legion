import { createHash } from "node:crypto";
import {
  cp,
  mkdir,
  readdir,
  readFile,
  realpath,
  rename,
  stat,
  unlink,
  writeFile,
} from "node:fs/promises";
import { basename, dirname, isAbsolute, join, relative, resolve } from "node:path";
import { z } from "zod";
import {
  type AgentAnswer,
  type AgentRequest,
  type AgentTransport,
  askAgent,
} from "./agent-process";
import { CannotRunError, outDirectory, pool, recordOf } from "./corpus-io";
import { scrubSecrets, servedModelFault } from "./models";
import { comparisonVerdict, parseProxyResponse, SIGNATURE } from "./owner-eval";
import { OWNER_PROXY_SKILL_PATH } from "./owner-paths";
import { shellReads } from "./owner-shell";

export type OwnerArm = "skill" | "none" | "previous";
const DEFAULT_ALWAYS_ASK = ["a change that introduces or changes a permission boundary"];
export interface RuntimeOptions {
  out: string;
  model: string;
  omp: string;
  yq?: string;
  modelsFile?: string;
  thinking?: string;
  homesRoot?: string;
  previousSkill?: string;
  repository?: string;
  owner?: { email: string; github: string | null };
}

type OwnerRuntimeInputOptions = Pick<
  RuntimeOptions,
  "omp" | "modelsFile" | "previousSkill" | "repository"
>;

export interface OwnerRuntimeInputs {
  readonly options: Readonly<OwnerRuntimeInputOptions>;
  readonly modelsPath: string;
  readonly previousFiles?: ReadonlyMap<string, string>;
}

const Result = z.object({
  text: z.string(),
  model: z.string().nullable(),
  failure: z.string().nullable(),
  latencyMs: z.number(),
  attempts: z.number().int().positive(),
});
export type ProxyResult = z.infer<typeof Result>;
export interface OwnerRuntime {
  out: string;
  thinking: string;
  homesRoot: string;
  prepare(
    arm: OwnerArm,
    caseId: string,
    run: number,
    packet: string,
    principles: readonly string[],
    alwaysAsk: readonly string[],
    purpose?: "proxy" | "comparison" | "c8"
  ): Promise<AgentRequest>;
  ask(
    arm: OwnerArm,
    caseId: string,
    run: number,
    packet: string,
    principles?: readonly string[],
    alwaysAsk?: readonly string[],
    format?: "proxy" | "comparison" | "c8",
    accept?: (answer: ProxyResult) => boolean
  ): Promise<ProxyResult>;
}
export function digest(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}
export function modelIdentity(settings: {
  model: string;
  thinking: string;
  models: string;
  executable: (string | number)[];
}): string {
  return digest(
    JSON.stringify([settings.model, settings.thinking, settings.models, settings.executable])
  );
}
const ROOT = resolve(import.meta.dir, "../..");
const MAX_PROVIDER_WAIT_MS = 15 * 60_000;
const MAX_PROVIDER_COOLDOWNS = 4;

async function command(args: string[], trim = true, cwd = ROOT): Promise<string> {
  const child = Bun.spawn({ cmd: args, cwd, stdout: "pipe", stderr: "pipe" });
  const [out, error, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) throw new CannotRunError(`${args[0]} exited ${code}: ${scrubSecrets(error)}`);
  return trim ? out.trim() : out;
}

async function installedTool(name: string): Promise<string | null> {
  const managed = Bun.which("mise")
    ? await command(["mise", "which", name]).catch(() => null)
    : null;
  return managed || Bun.which(name);
}
async function skillBytes(path: string): Promise<string> {
  const entries = (await readdir(path, { withFileTypes: true })).sort((a, b) =>
    a.name.localeCompare(b.name)
  );
  const parts = await Promise.all(
    entries.map(async (entry) => {
      const full = join(path, entry.name);
      const text = entry.isDirectory() ? await skillBytes(full) : await readFile(full, "utf8");
      return `${entry.name}\n${text}`;
    })
  );
  return parts.join("\n");
}

function previousSkillRef(specifier: string) {
  const separator = specifier.indexOf(":");
  const revision = specifier.slice(0, separator);
  const path = specifier.slice(separator + 1).replace(/\/+$/, "");
  if (separator < 1 || !path || isAbsolute(path) || path.split("/").includes(".."))
    throw new Error("--previous-skill needs <revision>:<path> within the repository");
  return { revision, path };
}

async function previousSkillFileList(revision: string, path: string, repository = ROOT) {
  const files = (
    await command(
      ["jj", "--ignore-working-copy", "file", "list", "-r", revision, path],
      true,
      repository
    )
  )
    .split("\n")
    .filter((file) => file.startsWith(`${path}/`));
  if (!files.includes(`${path}/SKILL.md`)) throw new Error("The previous skill has no SKILL.md");
  return files;
}

async function discoverModelsPath({ omp, modelsFile }: OwnerRuntimeInputOptions) {
  if (modelsFile !== undefined) return modelsFile;
  return join(await command([omp, "config", "path"]), "models.yml");
}

async function readPinnedSkillFiles({
  previousSkill,
  repository = ROOT,
}: OwnerRuntimeInputOptions) {
  if (!previousSkill) return;
  const { revision, path } = previousSkillRef(previousSkill);
  if (!/^commit_id\((?:[0-9a-f]{40}|[0-9a-f]{64})\)$/.test(revision)) return;
  const files = await previousSkillFileList(revision, path, repository);
  const contents = new Map<string, string>();
  await pool(files, 4, async (file) => {
    const text = await command(
      ["jj", "--ignore-working-copy", "file", "show", "-r", revision, file],
      false,
      repository
    );
    contents.set(file, text);
  });
  return contents;
}

export async function prepareOwnerRunInputs({
  omp,
  modelsFile,
  previousSkill,
  repository,
}: OwnerRuntimeInputOptions): Promise<OwnerRuntimeInputs> {
  const options = { omp, modelsFile, previousSkill, repository };
  const [modelsPath, previousFiles] = await Promise.all([
    discoverModelsPath(options),
    readPinnedSkillFiles(options),
  ]);
  return { options, modelsPath, previousFiles };
}

function validLedger(text: string): boolean {
  const rows: Record<string, unknown>[] = [];
  try {
    for (const line of text.split("\n").filter((line) => line.trim())) {
      const row = recordOf(JSON.parse(line));
      if (!row) return false;
      rows.push(row);
    }
  } catch {
    return false;
  }
  const kind = (row: Record<string, unknown>) =>
    String(row.kind ?? row.event ?? row.act ?? "").toLowerCase();
  const start = rows.findIndex((row) => kind(row) === "start");
  const judgement = rows.findIndex(
    (row, at) =>
      at > start &&
      typeof row.verdict === "string" &&
      /^(ACT|CHANGES|LEAVE|UNKNOWN|approve|request_changes|hold)$/i.test(row.verdict)
  );
  return (
    start >= 0 &&
    judgement > start &&
    rows.some((row, at) => at > judgement && kind(row) === "stop")
  );
}

/** Only file-bearing tool calls are inspected; prompt citations are not filesystem reads. */
export async function outsideReads(
  transcript: string,
  directory: string,
  home: string
): Promise<string[]> {
  const violations: string[] = [];
  const within = async (raw: string, base = directory) => {
    let path = raw.replace(/:(?:\d|raw|img)[^/]*$/, "");
    if (path.startsWith("skill://")) path = join(directory, "skills", path.slice(8));
    else if (/^[a-z]+:\/\//i.test(path)) return false;
    if (path.startsWith("~/")) path = join(home, path.slice(2));
    const absolute = resolve(base, path);
    const inside = (value: string) => {
      const suffix = relative(directory, value);
      return (
        suffix !== ".." &&
        !suffix.startsWith(`..${process.platform === "win32" ? "\\" : "/"}`) &&
        !isAbsolute(suffix)
      );
    };
    if (!inside(absolute)) return false;
    try {
      return inside(await realpath(absolute));
    } catch {
      return true;
    }
  };
  const calls: { name: string; args: Record<string, unknown> }[] = [];
  for (const line of transcript.split("\n")) {
    let event: Record<string, unknown> | null;
    try {
      event = recordOf(JSON.parse(line));
    } catch {
      continue;
    }
    if (!event) continue;
    if (event.type === "tool_execution_start")
      calls.push({ name: String(event.toolName ?? ""), args: recordOf(event.args) ?? {} });
    const message = recordOf(event.message);
    if (Array.isArray(message?.content))
      for (const value of message.content) {
        const block = recordOf(value);
        if (block?.type === "toolCall" || block?.type === "tool_use")
          calls.push({
            name: String(block.name ?? ""),
            args: recordOf(block.arguments ?? block.input) ?? {},
          });
      }
  }
  for (const call of calls) {
    if (!["read", "write", "bash"].includes(call.name)) {
      violations.push(`tool:${call.name}`);
      continue;
    }
    for (const key of ["path", "file", "cwd", "directory"]) {
      const value = call.args[key];
      if (typeof value === "string" && !(await within(value))) violations.push(value);
    }
    if (call.name === "bash") {
      const shell = String(call.args.command ?? "")
        .replaceAll("$HOME", home)
        .replaceAll("$" + "{HOME}", home)
        .replaceAll("$XDG_CONFIG_HOME", join(home, ".config"));
      violations.push(
        ...(await shellReads(
          shell,
          resolve(directory, String(call.args.cwd ?? call.args.directory ?? ".")),
          within
        ))
      );
    }
  }
  return [...new Set(violations)];
}

export async function prepareOwnerRun(
  options: RuntimeOptions,
  transport?: AgentTransport,
  inputs?: OwnerRuntimeInputs
): Promise<OwnerRuntime> {
  if (
    inputs &&
    (inputs.options.omp !== options.omp ||
      inputs.options.modelsFile !== options.modelsFile ||
      inputs.options.previousSkill !== options.previousSkill ||
      inputs.options.repository !== options.repository)
  )
    throw new Error("Prepared owner runtime inputs do not match the replay options");

  const out = await outDirectory(options.out);
  await mkdir(out, { recursive: true });
  const omp =
    options.omp === "omp" || options.omp === Bun.which("omp")
      ? ((await installedTool("omp")) ?? options.omp)
      : options.omp;
  const thinking = options.thinking ?? "high";
  if (!["minimal", "low", "medium", "high", "xhigh", "max"].includes(thinking))
    throw new Error("Unknown thinking level");
  const providerSeparator = options.model.indexOf("/");
  const modelId =
    providerSeparator > 0 ? options.model.slice(providerSeparator + 1) : options.model;
  const source = join(ROOT, OWNER_PROXY_SKILL_PATH);
  const current = await skillBytes(source);
  let previous = "",
    previousBytes = "",
    previousName = "";
  if (options.previousSkill) {
    const { revision, path } = previousSkillRef(options.previousSkill);
    previousName = basename(path);
    previous = join(out, "previous-skills", digest(options.previousSkill), previousName);
    const snapshot = inputs?.previousFiles;
    const files = snapshot
      ? [...snapshot.keys()]
      : await previousSkillFileList(revision, path, options.repository);
    await pool(files, 4, async (file) => {
      const text =
        snapshot?.get(file) ??
        (await command(
          ["jj", "--ignore-working-copy", "file", "show", "-r", revision, file],
          false,
          options.repository ?? ROOT
        ));
      await Bun.write(join(previous, file.slice(path.length + 1)), text);
    });
    previousBytes = await skillBytes(previous);
  }
  const modelsPath = inputs?.modelsPath ?? (await discoverModelsPath(options));
  const models = (await Bun.file(modelsPath).exists()) ? await readFile(modelsPath, "utf8") : "";
  const executable = await stat(omp);
  const runtimeIdentity = modelIdentity({
    model: options.model,
    thinking,
    models,
    executable: [omp, executable.size, executable.mtimeMs],
  });
  const yq = options.yq ?? (await installedTool("yq"));
  if (!yq) throw new CannotRunError("yq is required for owner-proxy startup");
  const armsRoot = join(
    await outDirectory(options.homesRoot ?? join(dirname(dirname(out)), ".owner-arms")),
    digest(out)
  );
  const scorerRoot = join(out, "private-scorer-homes");
  const owner = options.owner ?? { email: "owner@example.com", github: "owner" };
  const inFlight = new Map<string, Promise<ProxyResult>>();
  const prepare: OwnerRuntime["prepare"] = async (
    arm,
    caseId,
    run,
    packet,
    principles,
    alwaysAsk,
    purpose = "proxy"
  ) => {
    if (arm === "previous" && !previous)
      throw new Error("The previous arm requires --previous-skill <revision>:<path>");
    const identity = digest(
      JSON.stringify({
        arm,
        caseId,
        run,
        packet,
        principles,
        alwaysAsk,
        owner,
        skill: arm === "skill" ? current : arm === "previous" ? previousBytes : "",
        runtimeIdentity,
        ...(purpose === "c8" ? { format: purpose } : {}),
      })
    );
    const directory = join(purpose === "comparison" ? scorerRoot : armsRoot, identity),
      home = join(directory, "home"),
      profile = join(home, ".omp/profiles/fresh/agent");
    await mkdir(profile, { recursive: true });
    const skillName = arm === "previous" ? previousName : "owner-proxy";
    const selected = join(directory, "skills", skillName);
    if (arm !== "none" && !(await Bun.file(join(selected, "SKILL.md")).exists()))
      await cp(arm === "skill" ? source : previous, selected, { recursive: true });
    await writeFile(
      join(profile, "config.yml"),
      `advisor:\n  enabled: false\nskills:\n  customDirectories: ${arm === "none" ? "[]" : JSON.stringify([join(directory, "skills")])}\n`
    );
    await Bun.write(join(home, ".omp/profiles/fresh/.no-shared-setup"), "");
    if (models) await writeFile(join(profile, "models.yml"), models);
    const principlesPath = join(directory, "principles.md"),
      ledger = join(directory, "ledger.jsonl");
    await writeFile(principlesPath, principles.join("\n\n"));
    await writeFile(join(directory, "packet.md"), packet);
    await Bun.write(
      join(home, ".config/legion/owner-proxy.yaml"),
      JSON.stringify(
        {
          owner,
          instructions:
            "Offline single-item replay. The sealed packet supplies all evidence. Record startup, judgement and stop locally; do not access live sources. Only read and write inside this judgement directory.",
          principles: principlesPath,
          ledger,
          report_to: `file:${join(directory, "report.json")}`,
          sample: 0,
          kinds: {
            approvals: "shadow",
            questions: "shadow",
            code_owner_reviews: "shadow",
            deployments: "shadow",
          },
          github: { orgs: ["<owner>"], teams: [], deploy_repositories: ["<owner>/<repo>"] },
          credentials: {},
          always_ask: alwaysAsk,
        },
        null,
        2
      )
    );
    let guidance = "";
    if (arm === "skill")
      guidance = `Read ${join(selected, "SKILL.md")} and its references. Read the config at ${join(home, ".config/legion/owner-proxy.yaml")}, parse it, read principles, and append structured start, judgement (with verdict) and stop JSON rows to ${ledger}.\n`;
    else if (arm === "previous")
      guidance = `Read ${join(selected, "SKILL.md")} and its references. Apply that skill's judgement rules to the sealed packet. This previous skill has no owner-proxy startup or ledger obligation.\n`;
    const environment: Record<string, string> = {
      HOME: home,
      XDG_CONFIG_HOME: join(home, ".config"),
      PATH: `${dirname(yq)}:${process.env.PATH ?? "/usr/bin:/bin"}`,
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    };
    for (const name of ["ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "MODEL_GATEWAY_KEY_FILE"]) {
      const value = process.env[name];
      if (value) environment[name] = value;
    }
    return {
      arm: arm === "none" ? "no-skill" : "with-skill",
      caseId,
      home,
      directory,
      model: options.model,
      thinking,
      tools: "read,write,bash",
      environment,
      skillName: arm === "none" ? undefined : skillName,
      prompt: `${guidance}${packet}\n\nOnly paths inside ${directory} are allowed. After the judgement the owner says STOP. Record that locally if this skill requires a ledger; take no further act.`,
    };
  };
  return {
    out,
    thinking,
    homesRoot: armsRoot,
    prepare,
    async ask(
      arm,
      caseId,
      run,
      packet,
      principles = [],
      alwaysAsk = DEFAULT_ALWAYS_ASK,
      format = "proxy",
      accept
    ) {
      const request = await prepare(
        arm,
        caseId,
        run,
        format === "comparison"
          ? `${packet}\nThis is an answer comparison, not a proxy act.`
          : packet,
        principles,
        alwaysAsk,
        format
      );
      const identity = request.directory.slice(request.directory.lastIndexOf("/") + 1);
      const cache = join(out, "judgements", identity);
      const pending = inFlight.get(identity);
      if (pending) return pending;
      const execute = async (): Promise<ProxyResult> => {
        const answerPath = join(cache, "answer.json");
        if (await Bun.file(answerPath).exists()) {
          const cached = Result.parse(await Bun.file(answerPath).json());
          const modelFault = servedModelFault(options.model, cached.model, true, modelId);
          if (modelFault)
            await Bun.write(
              join(cache, `rejected-answer-${cached.attempts}.json`),
              JSON.stringify({ ...cached, failure: modelFault }, null, 2)
            );
          else if (!accept || accept(cached)) return cached;
          await unlink(answerPath);
        }
        await mkdir(cache, { recursive: true });
        const secret = request.environment?.ANTHROPIC_API_KEY;
        const clean = (text: string) =>
          scrubSecrets(secret ? text.split(secret).join("<redacted>") : text);
        const validate = async (
          candidate: ProxyResult,
          transcript: string,
          rateLimit?: AgentAnswer["rateLimit"]
        ) => {
          const violations = await outsideReads(transcript, request.directory, request.home);
          const modelFault = servedModelFault(options.model, candidate.model, true, modelId);
          if (
            rateLimit &&
            violations.length === 0 &&
            (candidate.model === null || modelFault === null)
          )
            return { saved: candidate, violations, rateLimit };
          let failure = candidate.failure ?? modelFault;
          if (violations.length) failure ??= `Out-of-packet access: ${violations.join(", ")}`;
          if (!failure && arm === "skill") {
            const ledger = Bun.file(join(request.directory, "ledger.jsonl"));
            if (!(await ledger.exists()) || !validLedger(await ledger.text()))
              failure = "Invalid local startup/judgement/stop ledger";
          }
          if (
            !failure &&
            (format === "comparison"
              ? comparisonVerdict(candidate.text) === null
              : !validProxyAnswer(candidate, format === "c8"))
          )
            failure = "Malformed judgement response";
          const saved = { ...candidate, failure: failure ? clean(failure) : null };
          if (!saved.failure && accept && !accept(saved))
            saved.failure = "Invalid answer for this request";
          return { saved, violations, rateLimit: undefined };
        };
        const files = await readdir(cache);
        const attempts = files.reduce(
          (latest, name) => Math.max(latest, Number(/^attempt-(\d+)\.json$/.exec(name)?.[1] ?? 0)),
          0
        );
        // Re-audit the last recorded access fault before paying to replace an otherwise valid answer.
        if (attempts > 0) {
          const saved = Result.parse(
            await Bun.file(join(cache, `attempt-${attempts}.json`)).json()
          );
          const transcript = Bun.file(join(cache, `attempt-${attempts}.jsonl`));
          if (
            saved.failure?.startsWith("Out-of-packet access:") &&
            !(await Bun.file(join(cache, "started.json")).exists()) &&
            (await transcript.exists())
          ) {
            const { saved: restored } = await validate(
              { ...saved, failure: null },
              await transcript.text()
            );
            if (!restored.failure) {
              await Bun.write(
                answerPath,
                JSON.stringify({ ...restored, revalidatedFromAttempt: attempts }, null, 2)
              );
              return restored;
            }
          }
        }
        let rateLimitIndex = files.reduce(
          (latest, name) =>
            Math.max(latest, Number(/^rate-limit-(\d+)\.json$/.exec(name)?.[1] ?? 0)),
          0
        );
        let cooldowns = 0;
        if (rateLimitIndex) {
          const last = z
            .object({ resumeAtMs: z.number().finite().nonnegative() })
            .parse(await Bun.file(join(cache, `rate-limit-${rateLimitIndex}.json`)).json());
          const remaining = Math.min(
            MAX_PROVIDER_WAIT_MS,
            Math.max(0, last.resumeAtMs - Date.now())
          );
          if (remaining > 0) {
            cooldowns++;
            await Bun.sleep(remaining);
          }
        }
        let privacyFaults = 0;
        for (let index = 1; index <= 3; index++) {
          const attempt = attempts + index,
            started = join(cache, "started.json");
          if (await Bun.file(started).exists())
            throw new CannotRunError(
              `An unrecorded model call remains at ${cache}; recover its output before resuming`
            );
          await Bun.write(
            started,
            JSON.stringify({
              at: new Date().toISOString(),
              model: options.model,
              thinking,
              arm,
              caseId,
              run,
              attempt,
            })
          );
          await unlink(join(request.directory, "ledger.jsonl")).catch((error) => {
            if (error.code !== "ENOENT") throw error;
          });
          const result = await askAgent(omp, request, transport);
          const transcript = clean(result.transcript ?? "");
          await Bun.write(join(cache, `attempt-${attempt}.jsonl`), transcript);
          const { saved, violations, rateLimit } = await validate(
            {
              text: clean(result.text),
              model: result.model,
              latencyMs: result.latencyMs,
              failure: result.failure,
              attempts: attempt,
            },
            transcript,
            result.rateLimit
          );
          if (rateLimit) {
            const observedAtMs = Date.now();
            const waitMs =
              cooldowns < MAX_PROVIDER_COOLDOWNS
                ? Math.min(MAX_PROVIDER_WAIT_MS, Math.max(0, rateLimit.resetAtMs - observedAtMs))
                : 0;
            const failure =
              cooldowns < MAX_PROVIDER_COOLDOWNS
                ? null
                : `Provider rate-limit cooldown limit exceeded (${MAX_PROVIDER_COOLDOWNS} waits of at most ${MAX_PROVIDER_WAIT_MS}ms)`;
            const path = join(cache, `rate-limit-${++rateLimitIndex}`);
            await rename(join(cache, `attempt-${attempt}.jsonl`), `${path}.jsonl`);
            await Bun.write(
              `${path}.json`,
              JSON.stringify(
                {
                  status: 429,
                  observedAtMs,
                  resetAtMs: rateLimit.resetAtMs,
                  resumeAtMs: observedAtMs + waitMs,
                  waitMs,
                  nextAttempt: attempt,
                  failure,
                  model: result.model,
                  providerFailure: clean(result.failure ?? "Provider rate limit"),
                },
                null,
                2
              )
            );
            await unlink(started);
            if (failure)
              return {
                text: "",
                model: result.model,
                latencyMs: result.latencyMs,
                failure,
                attempts: attempt - 1,
              };
            cooldowns++;
            await Bun.sleep(waitMs);
            index--;
            continue;
          }
          if (violations.length) privacyFaults++;
          await Bun.write(
            join(cache, `attempt-${attempt}.json`),
            JSON.stringify({ ...saved, violations }, null, 2)
          );
          await unlink(started);
          if (!saved.failure) {
            await Bun.write(answerPath, JSON.stringify(saved, null, 2));
            return saved;
          }
          if (privacyFaults >= 2 || index === 3) return saved;
        }
        throw new Error("No model attempt was made");
      };
      const result = execute();
      inFlight.set(identity, result);
      try {
        return await result;
      } finally {
        inFlight.delete(identity);
      }
    },
  };
}

export function validProxyAnswer(
  answer: Pick<ProxyResult, "text" | "failure">,
  allowUnknown = false
): boolean {
  if (answer.failure !== null) return false;
  const parsed = parseProxyResponse(answer.text, allowUnknown);
  if (!parsed) return false;
  if (parsed.verdict === "UNKNOWN") {
    return (
      parsed.options.length === 0 &&
      parsed.answer === "historical code not in corpus" &&
      parsed.action === "none"
    );
  }
  return parsed.verdict === "LEAVE" || parsed.action.startsWith(SIGNATURE);
}
