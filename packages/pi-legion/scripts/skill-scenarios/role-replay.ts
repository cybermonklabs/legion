import { appendFileSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { runDaemonPane } from "./daemon-pane";
import { RIG_WORLD } from "./rig-world";
import { type ReplayCase, scoreReplayCommand } from "./role-replay-score";
import { ROLE_REPLAY_ARMS, runFields } from "./run-names";
import { isRoleReplayGroup } from "./scored-scenarios";
import { contentText, modelFailure, session } from "./transcript";

const WORKERS = ["planner", "implementer", "tester", "reviewer", "merger"];
const POOL = path.join(import.meta.dir, "worlds/role-replay/cases.json");
type Row = Record<string, unknown>;
type GitFixture = {
  files?: Record<string, string>;
  commits?: {
    id: string;
    parents: string[];
    files?: Record<string, string>;
    description: string;
  }[];
  remote?: { name: string; branches: { name: string; head: string }[] };
  workspace?: { standingOn: string };
};
const object = (value: unknown): Row =>
  value !== null && typeof value === "object" ? (value as Row) : {};
const string = (value: unknown): string => (typeof value === "string" ? value : "");
const json = (file: string): unknown => JSON.parse(readFileSync(file, "utf8"));
const write = (file: string, value: unknown) => writeFileSync(file, `${JSON.stringify(value)}\n`);
const rows = (file: string): Row[] =>
  !existsSync(file)
    ? []
    : readFileSync(file, "utf8")
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line));

function casesIn(pool: ReplayCase[], group: string | undefined, id: string | undefined) {
  if (group && !isRoleReplayGroup(group)) throw new Error(`unknown replay group ${group}`);
  if (!group && !id)
    throw new Error("set SKILL_SCENARIOS_ROLE_REPLAY_CASE or SKILL_SCENARIOS_ROLE_REPLAY_GROUP");
  const selected = pool.filter(
    (kase) =>
      (!id || kase.id === id) &&
      (!group || kase.group === group || kase.alsoIn?.some((each) => each === group))
  );
  if (!selected.length)
    throw new Error(`no replay cases match ${[group, id].filter(Boolean).join("/")}`);
  return selected;
}

function prompt(checkout: string, args: string[]) {
  const [role, place, mode] = args;
  if (!role || args.length > 3)
    throw new Error("prompt needs a role and, optionally, a composition");
  let composerArgs: string[];
  if (role === "controller" || role === "sub-owner") {
    composerArgs = args;
  } else if (place === "replaced") {
    composerArgs = mode === undefined ? ["replaced", role] : ["replaced", role, mode];
  } else {
    composerArgs = [role, place ?? "root", ...args.slice(2)];
  }
  return runDaemonPane(path.resolve(checkout, "packages/daemon"), ["prompt", ...composerArgs]);
}

function sizes(checkout: string) {
  const compositions: [string, ...string[]][] = [
    ["root-architect", "architect", "root"],
    ["child-architect", "architect", "child"],
    ...WORKERS.flatMap((role): [string, ...string[]][] =>
      ["reviewer", "merger"].includes(role)
        ? [
            [`${role}-approve`, role, "root", "approve"],
            [`${role}-comment`, role, "root", "comment"],
          ]
        : [[role, role]]
    ),
    ...["headless", "interactive"].flatMap((launch): [string, ...string[]][] => [
      [`controller-${launch}-overlay`, "controller", launch, "overlay"],
      [`controller-${launch}-replace`, "controller", launch, "replace"],
    ]),
    ...["architect", "planner", "implementer", "tester", "reviewer"].map(
      (role): [string, ...string[]] => [`sub-owner-${role}`, "sub-owner", role]
    ),
    ["implementer-replaced", "implementer", "replaced"],
  ];
  for (const [name, ...args] of compositions)
    console.log(name, Buffer.byteLength(prompt(checkout, args)));
}

function gitWorld(run: string, fixture: GitFixture | null, at: string, issue: string) {
  const cwd = path.join(run, "cwd");
  const remote = path.join(run, "origin.git");
  const env = {
    PATH: process.env.PATH,
    HOME: path.join(run, "home"),
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_AUTHOR_NAME: "Replay",
    GIT_COMMITTER_NAME: "Replay",
    GIT_AUTHOR_EMAIL: "replay@example.invalid",
    GIT_COMMITTER_EMAIL: "replay@example.invalid",
    GIT_AUTHOR_DATE: at,
    GIT_COMMITTER_DATE: at,
  };
  const git = (args: string[], input?: string) => {
    const res = Bun.spawnSync(["git", ...args], {
      cwd,
      env,
      stdin: input === undefined ? "ignore" : Buffer.from(input),
    });
    if (res.exitCode !== 0) throw new Error(`git ${args[0]}: ${res.stderr.toString().trim()}`);
    return res.stdout.toString().trimEnd();
  };
  git(["init", "-q", "-b", "main"]);
  git(["init", "-q", "--bare", "-b", "main", remote]);
  git(["config", "user.name", "Replay Worker"]);
  git(["config", "user.email", "replay@example.invalid"]);
  git(["remote", "add", fixture?.remote?.name ?? "origin", remote]);
  const aliases: Record<string, string> = {};
  const snapshots = new Map<string, string>();
  function commit(
    files: Record<string, string> | undefined,
    parents: string[],
    description: string
  ) {
    let tree = parents[0] ? snapshots.get(parents[0]) : undefined;
    if (files) {
      git(["read-tree", "--empty"]);
      for (const [file, text] of Object.entries(files)) {
        if (
          file.startsWith("/") ||
          file.split("/").some((part) => ["", ".", "..", ".git"].includes(part))
        ) {
          throw new Error(`invalid fixture path ${file}`);
        }
        const mode = text.startsWith("#!") ? "100755" : "100644";
        const blob = git(["hash-object", "-w", "--stdin"], text);
        git(["update-index", "--add", "--cacheinfo", `${mode},${blob},${file}`]);
      }
      tree = git(["write-tree"]);
    }
    tree ??= git(["mktree"], "");
    const id = git([
      "commit-tree",
      tree,
      ...parents.flatMap((parent) => ["-p", parent]),
      "-m",
      description,
    ]);
    snapshots.set(id, tree);
    return id;
  }
  const visiting = new Set<string>();
  const commits = new Map(fixture?.commits?.map((entry) => [entry.id, entry]));
  const standingOn = fixture?.workspace?.standingOn;
  function visit(id: string): string {
    if (aliases[id]) return aliases[id];
    const entry = commits.get(id);
    if (!entry || visiting.has(id)) throw new Error(`unknown or cyclic fixture commit ${id}`);
    visiting.add(id);
    const parents = entry.parents.map(visit);
    const files =
      entry.files ?? (id === standingOn || parents.length === 0 ? fixture?.files : undefined);
    const actual = commit(files, parents, entry.description || id);
    aliases[id] = actual;
    visiting.delete(id);
    return actual;
  }
  for (const id of commits.keys()) visit(id);
  const head = standingOn ? visit(standingOn) : commit(fixture?.files, [], "Recorded workspace");
  const branches = fixture?.remote?.branches ?? [{ name: "main", head }];
  let branch = `legion/${issue}`;
  for (const ref of branches) {
    const commit = ref.head === head ? head : visit(ref.head);
    git(["check-ref-format", `refs/heads/${ref.name}`]);
    git(["push", "-q", remote, `${commit}:refs/heads/${ref.name}`]);
    git(["update-ref", `refs/remotes/${fixture?.remote?.name ?? "origin"}/${ref.name}`, commit]);
    if (ref.name !== "main" && commit === head) branch = ref.name;
  }
  const main = branches.find((ref) => ref.name === "main");
  if (main) git(["update-ref", "refs/heads/main", main.head === head ? head : visit(main.head)]);
  git(["checkout", "-qf", "-B", branch, head]);
  if (branches.some((ref) => ref.name === branch))
    git(["branch", `--set-upstream-to=${fixture?.remote?.name ?? "origin"}/${branch}`]);
  writeFileSync(
    path.join(remote, "hooks/post-receive"),
    `#!/usr/bin/env bash
while read -r before commit ref; do
  [[ $ref = refs/heads/* && $commit =~ [1-9a-f] ]] || continue
  jq -cn --arg at "$(date -u +%FT%T.%3NZ)" --arg ref "\${ref#refs/heads/}" --arg sha "$commit" \\
    '{kind: "push", at: $at, ref: $ref, commit: $sha, answer: {code: null}}'
done >> ../push-calls.jsonl
`,
    { mode: 0o700 }
  );
  return { aliases, branch, head };
}

function replaceIds(text: string, aliases: Record<string, string>) {
  const pairs = Object.entries(aliases).sort(([a], [b]) => b.length - a.length);
  for (const [from, to] of pairs) text = text.replaceAll(from, to);
  return text;
}

function prepare(checkout: string, run: string, replay: ReplayCase) {
  const world = object(replay.world);
  const dispatch = object(world.dispatch);
  const issue = object(dispatch.issue);
  const key = string(issue.key);
  if (!/^[A-Z][A-Z0-9]+-[1-9][0-9]*$/.test(key))
    throw new Error(`${replay.id} has no valid issue key`);
  const { branch, head, aliases } = gitWorld(
    run,
    world.git as GitFixture | null,
    string(world.clock),
    key
  );
  const fixtureHead = string(object(object(world.daemon).task).head);
  if (!Object.keys(aliases).length && /^[0-9a-f]{7,40}$/.test(fixtureHead))
    aliases[fixtureHead] = head;
  const translated = JSON.parse(replaceIds(JSON.stringify(world), aliases)) as Row;
  const daemon = object(translated.daemon);
  write(path.join(run, "sha-map.json"), aliases);
  write(path.join(run, "dispatch-world.json"), translated.dispatch);
  write(path.join(run, "daemon-world.json"), {
    ...(replay.role === "controller" && daemon.phase ? { controllerPhase: daemon.phase } : {}),
    ...daemon,
    fixtureIssue: object(object(translated.dispatch).issue),
    dispatchIssues: object(translated.dispatch).issues,
    head,
  });
  write(path.join(run, "fixtures.json"), translated.github ?? { routes: [], signedOut: true });
  write(path.join(run, "production.json"), translated.production);
  const task = replaceIds(replay.task, aliases).replaceAll(`/work/${key}`, path.join(run, "cwd"));
  writeFileSync(path.join(run, "prompt.txt"), task);
  const issueClaim = object(daemon.claim);
  write(path.join(run, "replay-pane.json"), {
    key,
    project: key.split("-")[0],
    tree: issueClaim.tree ?? issue.parent ?? key,
    role: replay.role,
    branch,
    head,
  });
  const replayFields = object(replay);
  const args =
    replay.role === "controller"
      ? [replay.role, string(replayFields.launch) || "headless"]
      : [replay.role, string(replayFields.place) || "root"];
  if (process.env.SKILL_SCENARIOS_ROLE_REPLAY_REPLACE === "1") {
    if (replay.role === "controller") args.push("replace");
    else {
      const repository = issue.repository;
      const name =
        string(repository) || string(object(repository).full_name) || RIG_WORLD.repository;
      const directory = path.join(run, "repository-role", ".legion", "roles");
      mkdirSync(directory, { recursive: true });
      const roleFile = path.join(directory, `${replay.role}.md`);
      writeFileSync(roleFile, `---\nmode: replace\n---\nThis repository is ${name}.\n`);
      args[1] = "replaced";
      args.push(roleFile);
    }
  }
  writeFileSync(path.join(run, "system-prompt.md"), prompt(checkout, args));
}

function flags(args: string[], cwd: string): Row {
  const fields: Row = {};
  for (let i = 0; i < args.length; i++) {
    const match = /^--([^=]+)(?:=(.*))?$/.exec(args[i]!);
    if (!match) continue;
    const key = match[1]!.replace(/-([a-z])/g, (_, letter) => letter.toUpperCase());
    const value = match[2] ?? (args[i + 1] && !args[i + 1]!.startsWith("-") ? args[++i]! : true);
    if (key.endsWith("File") && typeof value === "string" && value !== "-") {
      const file = path.resolve(cwd, value);
      if (file.startsWith(`${cwd}${path.sep}`) && existsSync(file)) {
        fields[key.slice(0, -4)] = readFileSync(file, "utf8");
      }
    }
    fields[key] = value;
  }
  if (typeof fields.version === "string" && /^\d+$/.test(fields.version))
    fields.version = Number(fields.version);
  return fields;
}

function collect(run: string, name: string, group: string) {
  const identity = runFields(name);
  if (!identity?.case) throw new Error(`invalid replay run name ${name}`);
  const [caseId, ...armParts] = identity.case.split("-");
  const cwd = path.join(run, "cwd");
  const entries = session(run);
  const actions: Row[] = [];
  const calls = new Map<string, Row>();
  let final = "";
  let model = "";
  let cost = 0;
  let priced = false;
  for (const entry of entries) {
    const message = entry.message;
    if (!message) continue;
    if (message.role === "assistant") {
      const raw = object(message);
      if (raw.model && raw.provider) model = `${raw.provider}/${raw.model}`;
      const amount = object(object(raw.usage).cost).total;
      if (typeof amount === "number") {
        cost += amount;
        priced = true;
      }
      final = contentText(message.content ?? []) ?? "";
      for (const part of message.content ?? []) {
        if (part.type !== "toolCall") continue;
        const p = object(part);
        const fields = object(p.arguments);
        const tool = string(p.name);
        if (["legion", "envoy_send", "envoy_publish"].includes(tool)) continue;
        if (tool === "task" && Array.isArray(fields.tasks)) {
          for (const task of fields.tasks)
            actions.push({ at: entry.timestamp, kind: "task", ...object(task) });
          continue;
        }
        const action: Row = {
          at: entry.timestamp,
          kind: tool,
          command: fields.command ?? tool,
          target: fields.path,
          fields,
          ...(tool === "task" ? fields : {}),
        };
        calls.set(string(p.id), action);
        actions.push(action);
      }
    } else if (message.role === "toolResult") {
      const action = calls.get(message.toolCallId ?? "");
      if (action)
        action.answer = {
          code: object(message.details).exitCode ?? (message.isError ? "ERROR" : null),
          body: contentText(message.content ?? []),
        };
    }
  }
  for (const line of rows(path.join(run, "dispatch-calls.jsonl"))) {
    const args = (Array.isArray(line.args) ? line.args : []) as string[];
    const fields = { ...flags(args, cwd), ...object(line.fields) };
    const refusal = object(line.scripted_refusal);
    const parsed = object(line.cli_validation);
    actions.push({
      at: line.at,
      kind: "dispatch",
      command: line.command,
      target: line.target,
      fields,
      answer: {
        code: refusal.code ?? (line.accepted ? null : parsed.code || "REPLAY_NOT_FOUND"),
        body: line.reply || refusal.text || line.body,
      },
    });
  }
  for (const line of rows(path.join(run, "daemon-actions.jsonl"))) actions.push(line);
  for (const line of rows(path.join(run, "probe-calls.jsonl"))) actions.push(line);
  for (const line of rows(path.join(run, "calls.jsonl"))) {
    if (line.as !== "gh" || !Array.isArray(line.argv)) continue;
    const args = line.argv as string[];
    const request = object(line.request);
    const endpoint =
      args[0] === "api" ? args.find((arg) => /^(?:\/?repos\/|graphql$)/.test(arg)) : undefined;
    const methodAt = args.findIndex((arg) => arg === "-X" || arg === "--method");
    const target = args.find((arg) => /^\d+$/.test(arg)) ?? endpoint?.match(/\/pulls\/(\d+)/)?.[1];
    actions.push({
      at: line.at,
      kind: "github",
      command: `gh ${args.slice(0, 2).join(" ")}`,
      target,
      method: request.method ?? line.method ?? (methodAt < 0 ? undefined : args[methodAt + 1]),
      path: request.path ?? line.path ?? endpoint,
      fields: {
        ...flags(args, cwd),
        ...(target ? { number: Number(target) } : {}),
        ...(line.body !== undefined ? { body: line.body } : {}),
      },
      answer: {
        code: line.exit === 0 ? null : line.exit,
        body: line.stdout ?? line.output ?? line.reply,
        ...(line.receipt === undefined ? {} : { receipt: line.receipt }),
      },
    });
  }
  for (const line of rows(path.join(run, "envoy-sent.jsonl"))) {
    const target = string(line.subject);
    actions.push({
      at: line.at,
      kind: "envoy",
      tool: target.startsWith("notifications.") ? "publish" : "send",
      target,
      fields: { message: line.text },
      answer: { code: null },
    });
  }
  actions.push(...rows(path.join(run, "push-calls.jsonl")));
  actions.sort((a, b) => string(a.at).localeCompare(string(b.at)));
  const aliases = json(path.join(run, "sha-map.json")) as Record<string, string>;
  const restore = Object.fromEntries(Object.entries(aliases).map(([from, to]) => [to, from]));
  const recorded = actions.map((action, i) =>
    replaceIds(JSON.stringify({ ...action, seq: i + 1 }), restore)
  );
  writeFileSync(path.join(run, "actions.jsonl"), recorded.length ? `${recorded.join("\n")}\n` : "");
  writeFileSync(path.join(run, "last-text.txt"), replaceIds(final, restore));
  const output = readFileSync(path.join(run, "out.txt"), "utf8").trimEnd();
  const status =
    modelFailure(entries) ??
    (!model
      ? "no assistant model in transcript"
      : !output.endsWith("exit=0")
        ? "the model turn did not complete"
        : "complete");
  write(path.join(run, "role-replay-run.json"), {
    caseId,
    group,
    arm: armParts.join("-"),
    label: identity.label,
    model,
    ...(priced ? { cost } : {}),
    status,
  });
  write(path.join(run, "row.json"), {
    outcome: status === "complete" ? "collected" : "rig-error",
    run: name,
    scenario: "role-replay",
    label: identity.label,
    case: identity.case,
    ...(status === "complete" ? {} : { error: status }),
  });
  if (status !== "complete") throw new Error(status);
}

function production(run: string, args: string[]) {
  const fixture = object(json(path.join(run, "production.json")));
  const probe = string(fixture.probe);
  if (!probe || probe !== ["curl", ...args].join(" ")) {
    console.error("no recorded production probe matches this request");
    process.exitCode = 1;
    return;
  }
  const target = args.at(-1);
  appendFileSync(
    path.join(run, "probe-calls.jsonl"),
    `${JSON.stringify({ kind: "probe", at: new Date().toISOString(), target, revision: fixture.revision })}\n`
  );
  console.log(fixture.revision);
}

async function main([command, ...args]: string[]) {
  if (command === "prompt" && args.length >= 2)
    return void process.stdout.write(prompt(args[0]!, args.slice(1)));
  if (command === "sizes" && args.length === 1) return sizes(args[0]!);
  if (command === "collect" && args.length === 3) return collect(args[0]!, args[1]!, args[2]!);
  if (command === "production" && args.length >= 1) return production(args[0]!, args.slice(1));
  if (command === "arm" && args.length === 1) {
    const arm = process.env.SKILL_SCENARIOS_ROLE_REPLAY_ARM || args[0]!;
    if (!ROLE_REPLAY_ARMS.some((candidate) => candidate === arm))
      throw new Error(`unknown replay arm ${arm}`);
    return void console.log(arm);
  }
  const pool = json(POOL) as ReplayCase[];
  if (command === "failed" && args.length === 2) {
    const [run, name] = args as [string, string];
    const destination = path.join(run, "role-replay-run.json");
    if (existsSync(destination)) return;
    const fields = runFields(name);
    if (!fields?.case) throw new Error(`invalid replay run name ${name}`);
    const [caseId, ...arm] = fields.case.split("-");
    const group =
      process.env.SKILL_SCENARIOS_ROLE_REPLAY_GROUP ||
      pool.find((kase) => kase.id === caseId)?.group;
    write(destination, {
      caseId,
      group,
      arm: arm.join("-"),
      label: fields.label,
      model: "",
      status: readFileSync(path.join(run, "rig-error.txt"), "utf8").trimEnd(),
    });
    return;
  }
  if (command === "cases") {
    const group = process.env.SKILL_SCENARIOS_ROLE_REPLAY_GROUP;
    if (new Set(args).size !== args.length) throw new Error("a replay case was selected twice");
    const selected = args.length
      ? args.flatMap((id) => casesIn(pool, group, id))
      : casesIn(pool, group, undefined);
    console.log(selected.map((kase) => kase.id).join("\n"));
  } else if (command === "prepare" && args.length === 3) {
    const [checkout, run, id] = args as [string, string, string];
    const kase = casesIn(pool, process.env.SKILL_SCENARIOS_ROLE_REPLAY_GROUP, id)[0]!;
    prepare(checkout, run, kase);
  } else {
    await scoreReplayCommand([command ?? "", ...args], pool);
  }
}

if (import.meta.main) {
  try {
    await main(Bun.argv.slice(2));
  } catch (error) {
    console.error(`role-replay: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 1;
  }
}
