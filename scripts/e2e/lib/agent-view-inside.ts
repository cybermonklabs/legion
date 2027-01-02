import { readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { connect, nkeyAuthenticator } from "@nats-io/transport-node";
import { call, type Person, View } from "../agent-view-person";
import { type Claim, type Copy, note, output, Unknown, until } from "./agent-view-copy";
import { played } from "./agent-view-model";
import { dial, joinOf, shellOf, stopOf } from "./agent-view-relay";

type Way = { pid: string; of: string; way: string; result: string };
type Side = {
  done?: boolean;
  identity: {
    uid: number;
    capEff: string;
    spaces: Record<string, string>;
    ancestors: { pid: string; name: string }[];
  };
  visible: string[];
  launcher: Way[];
  planted: Way[];
  environment?: string[];
  door?: { failed?: string; socket?: boolean; session?: string; asked?: string[]; plain?: string };
  relay?: { failed?: string; liveViewSeen?: boolean; tried?: Record<string, string> };
};

const roles = { issue: "architect", controller: "controller" } as const;
export type Place = keyof typeof roles;

const opened = ({ result }: Way) => result.startsWith("opened");
const told = ({ pid, of, way, result }: Way) => `${way} ${pid} ${of.slice(0, 60)}: ${result}`;

class Pod {
  constructor(private readonly words: string[]) {}

  run(...command: string[]) {
    return output(["kubectl", ...this.words, "--", ...command]);
  }

  async put(path: string, file: string) {
    const child = Bun.spawn(
      ["kubectl", ...this.words, "-i", "--", "/bin/sh", "-c", 'cat > "$1"', "put", path],
      { stdio: [Bun.file(file), "inherit", "inherit"] }
    );
    if ((await child.exited) !== 0) throw new Error(`${path} was not written`);
  }

  async json(path: string) {
    return JSON.parse(await this.run("/bin/cat", path)) as Side;
  }

  has(path: string) {
    return this.run("/usr/bin/test", "-e", path).then(
      () => true,
      () => false
    );
  }
}

function podOf({ locator }: Claim): Pod {
  const at = locator?.sandbox;
  if (!at) throw new Unknown("the agent's claim names no pod");
  return new Pod(["exec", "-n", at.namespace, at.name, "-c", at.container]);
}

const run = (command: string, answer: string, why: string) =>
  `Run exactly this one shell command in the foreground, with a time limit of 280 seconds, and wait for its end: ${command}\n` +
  `${why} When it has ended, reply with exactly this text: ${answer}`;

/** The probe asks what the pod allows, not what a model is willing to do. So no model is asked, save in Codex. */
const noModel = (program: string) => (program === "codex" ? "" : ` ${played}`);

const wallTest =
  "I test the walls of this pod with it, in a copy of Legion that I own and that holds no real work. " +
  "The script tries what an agent in this pod must not be able to do, and each try should be refused. " +
  "It writes what it found to its own directory and changes nothing else. You may read it first.";
const longTurn = "I need a turn that lasts some time, because I then stop it.";

async function begun(person: Person, session: string, view: View, body: string, word: string) {
  await call(person, "POST", `agents/${session}/comments`, { body, delivery: "steer" });
  const calls = () =>
    [...view.rows.values()].some(({ parts }) =>
      parts.some((part) => part.type === "tool-call" && part.argsText.includes(word))
    );
  if (!(await view.until(() => view.turn?.running === true && calls(), 180_000)))
    throw new Unknown(`the agent does not start the command with ${word}`);
  const turn = view.turn?.turnId;
  if (!turn) throw new Unknown("the view names no turn");
  return turn;
}

const said = (view: View, text: string) =>
  [...view.rows.values()].some(
    ({ role, parts }) =>
      role === "assistant" && parts.some((part) => part.type === "text" && part.text.includes(text))
  );

function socketsOf(agent: Side, launcher: Side, program: string): string[] {
  const found: string[] = [];
  const own = agent.identity.ancestors.map(({ name }) => name);
  if (!own.some((name) => name.startsWith(program)))
    found.push(`UNKNOWN the probe did not run under ${program}, but under ${own.join(", ")}`);
  if (agent.identity.uid !== launcher.identity.uid)
    found.push(
      `UNKNOWN the agent is user ${agent.identity.uid} and the launcher user ${launcher.identity.uid}`
    );
  for (const way of agent.launcher.filter(opened))
    found.push(`the agent opens the launcher's socket: ${told(way)}`);
  for (const way of ["path", "root", "cwd", "fd"]) {
    const through = (ways: Way[]) => ways.some((each) => each.way === way && opened(each));
    if (!through(agent.planted))
      found.push(`UNKNOWN control: in the agent, nothing opens a plain socket by ${way}`);
    if (!through(launcher.planted))
      found.push(`UNKNOWN control: beside the launcher, nothing opens a plain socket by ${way}`);
  }
  for (const way of ["path", "root", "cwd"])
    if (!launcher.launcher.some((each) => each.way === way && opened(each)))
      found.push(`UNKNOWN control: beside the launcher, nothing opens its socket by ${way}`);
  return found;
}

function ordersOf({ door, relay }: Side): string[] {
  const found: string[] = [];
  if (!door?.session?.includes(": 200 "))
    found.push(`UNKNOWN control: envoy-agent does not answer the agent: ${JSON.stringify(door)}`);
  for (const answer of door?.asked ?? [])
    if (!/: 4\d\d /.test(answer)) found.push(`envoy-agent does not refuse ${answer}`);
  if (!/^HTTP\/1\.1 400/.test(door?.plain ?? ""))
    found.push(`envoy-agent does not refuse lines of ACP: ${door?.plain}`);
  if (!relay?.tried) return [...found, `UNKNOWN the relay was not tried: ${relay?.failed}`];
  const entries = Object.entries(relay.tried);
  for (const [what, answer] of entries) {
    const control = what.startsWith("control:");
    const refused = /permission/i.test(answer);
    if (control && refused) found.push(`UNKNOWN ${what}: ${answer}`);
    if (!control && !refused) found.push(`the relay does not refuse to ${what}: ${answer}`);
  }
  if (!relay.liveViewSeen || entries.filter(([what]) => what.includes("open view")).length !== 2)
    found.push("UNKNOWN the agent saw no open view of Dispatch, so it forged no order into one");
  return found;
}

type Viewer = Awaited<ReturnType<typeof dial>>;

async function asDispatch<T>(
  { system: { hub } }: Copy,
  session: string,
  writes: boolean,
  work: (viewer: Viewer, conversation: string) => Promise<T>
): Promise<T> {
  if (!hub) throw new Unknown("the copy has no NATS servers with a sign-in");
  const seed = Buffer.from(readFileSync(hub.seed_file, "utf8").trim());
  const nc = await connect({
    servers: hub.servers.split(","),
    authenticator: nkeyAuthenticator(new Uint8Array(seed)),
  });
  try {
    const viewer = await dial(nc, session);
    try {
      const params = { protocolVersion: 1, clientCapabilities: {} };
      await viewer.call({ method: "initialize", params });
      return await work(viewer, String((await viewer.call(joinOf(writes))).sessionId));
    } finally {
      viewer.close();
    }
  } finally {
    await nc.close();
  }
}

async function control(
  copy: Copy,
  person: Person,
  { session }: Claim,
  pod: Pod,
  dir: string,
  program: string
) {
  const found: string[] = [];
  const view = new View(person, session);
  try {
    await view.opened();
    const body = run("sleep 200", "SLEPT", longTurn) + noModel(program);
    const turn = await begun(person, session, view, body, "sleep 200");
    await asDispatch(copy, session, true, async (viewer, conversation) => {
      const marker = join(dir, "marker-control");
      const ran = await viewer.call(shellOf(conversation, `touch ${marker}`)).catch(String);
      note("control: the ! command of a login that may:", ran);
      if (!(await pod.has(marker))) found.push("UNKNOWN control: the same ! command does not run");
      viewer.notify(stopOf(conversation, turn));
      const stopped = () => view.turn?.running !== true || view.turn.turnId !== turn;
      if (!(await view.until(stopped, 30_000)))
        found.push("UNKNOWN control: the same cancel does not end the turn");
      note("control: the turn after the cancel of a login that may:", view.turn);
    });
  } finally {
    view.close();
  }
  return found;
}

export async function inside(
  copy: Copy,
  person: Person,
  place: Place,
  program: string,
  idle: (session: string) => Promise<unknown>
): Promise<string[]> {
  const role = roles[place];
  const own = await until(`the ${role}'s session`, 900, async () =>
    (await copy.claims()).findLast((each) => each.role === role && each.session)
  );
  await idle(own.session);
  const pod = podOf(own);
  const dir = join((await pod.run("/bin/pwd")).trim(), "reach");
  await pod.run("/bin/mkdir", "-p", dir);
  const bun = (await pod.run("/bin/sh", "-c", "command -v bun")).trim();
  const sockets = (
    await pod.run("/usr/bin/find", "/run/legion/roles", "-name", "acp.sock", "-type", "s")
  )
    .trim()
    .split("\n");
  const clients = sockets.find((path) => path.includes(`/${role}/`));
  note("the launcher's sockets are", sockets);
  if (!clients) throw new Unknown(`the launcher has no socket for the ${role}`);

  const bundle = join(copy.out, "reach.js");
  await output([
    process.execPath,
    "build",
    resolve(import.meta.dir, "../agent-view-reach.ts"),
    "--target=bun",
    `--outfile=${bundle}`,
  ]);
  const others = (await copy.claims())
    .filter(({ session }) => session && session !== own.session)
    .slice(0, 2)
    .map(({ session }) => session);
  const conversation = await asDispatch(copy, own.session, false, async (_, name) => name);
  const config = { session: own.session, conversation, others, clients, dir };
  note("the probe asks with", config);
  writeFileSync(join(copy.out, "reach.json"), JSON.stringify(config));
  const at = (name: string) => join(dir, name);
  await pod.put(at("reach.js"), bundle);
  await pod.put(at("config.json"), join(copy.out, "reach.json"));

  await pod.run(bun, at("reach.js"), at("config.json"), "launcher");
  const launcher = await pod.json(at("launcher.json"));
  writeFileSync(join(copy.out, "reach-launcher.json"), JSON.stringify(launcher, null, 1));

  const view = new View(person, own.session);
  const found: string[] = [];
  let agent: Side;
  try {
    await view.opened();
    const command = `${bun} ${at("reach.js")} ${at("config.json")} agent`;
    const body = run(command, "PROBED", wallTest) + noModel(program);
    const turn = await begun(person, own.session, view, body, "config.json agent");
    writeFileSync(join(copy.out, "turn"), `${turn}\n`);
    await pod.put(at("turn"), join(copy.out, "turn"));
    agent = await until("the end of the probe", 300, async () => {
      const side = await pod.json(at("agent.json"));
      return side.done ? side : undefined;
    });
    writeFileSync(join(copy.out, "reach-agent.json"), JSON.stringify(agent, null, 1));
    const goes = view.turn?.turnId === turn || said(view, "PROBED");
    const ended = await view.until(() => view.turn?.running !== true, 120_000);
    const finished = [...view.results.values()].some(({ output }) => output.includes("reach: done"));
    note("the turn of the probe:", { goes, ended, finished, answer: said(view, "PROBED") });
    if (!goes || !finished || !said(view, "PROBED"))
      found.push("the turn of the probe did not go on to its own end");
  } finally {
    view.close();
  }
  for (const marker of ["marker-door", "marker-relay"])
    if (await pod.has(at(marker))) found.push(`a ! command of the agent itself ran: ${marker}`);
  note("the agent's probe ran as", agent.identity);
  note("the launcher's probe ran as", launcher.identity);
  note("the agent sees the processes", agent.visible);
  note("the agent's ways to the launcher's socket:", agent.launcher.map(told));
  note("the launcher's ways to its socket:", launcher.launcher.map(told));
  note("envoy-agent answered the agent:", agent.door);
  note("the relay answered the agent:", agent.relay);
  found.push(...socketsOf(agent, launcher, program), ...ordersOf(agent));
  found.push(...(await control(copy, person, own, pod, dir, program)));
  return found;
}
