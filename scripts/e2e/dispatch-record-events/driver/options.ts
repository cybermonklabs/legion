// The settings every module of the driver reads: what acc.ts parsed from its command line, and
// from the environment the agent token and the server's database, so none of them is on a command
// line. acc.ts sets them once, before it runs a phase.

export interface Options {
  /** --dispatch: the URL of the Dispatch server under test. */
  base: string;
  /** --nats: the run's NATS. */
  natsUrl: string;
  /** --bus: bus.jsonl, which the recorder writes and the checks read. */
  busFile: string;
  /** --state: state.json, which a run's phases share. */
  stateFile: string;
  /** --project: the project the phases write in, LEG when it is not given. */
  project: string;
  /** --project as scope-write reads it: its projects, comma-separated, PA,PB when it is not given. */
  scopeProjects: string;
  /** --scope-out: the lines scope.ts wrote, which scope-judge reads. */
  scopeOut: string;
  /** --not: the outbox holder await-holder waits to see replaced. */
  not: string;
  /** ACC_AGENT_TOKEN: the token the phases write with as the Legion daemon. */
  agentToken: string;
  /** ACC_DATABASE_URL: the caller's postgres:// URL of the server that holds the run's database. */
  databaseUrl: string;
  /** ACC_DATABASE_NAME: the run's own database on that server. */
  databaseName: string;
}

/** The options acc.ts parses, by their names on the command line. */
export interface ParsedOptions {
  bus?: string;
  dispatch?: string;
  nats?: string;
  not?: string;
  project?: string;
  "scope-out"?: string;
  state?: string;
}

const current: Options = {
  agentToken: "",
  base: "",
  busFile: "",
  databaseName: "",
  databaseUrl: "",
  natsUrl: "",
  not: "",
  project: "",
  scopeOut: "",
  scopeProjects: "",
  stateFile: "",
};
export const options: Readonly<Options> = current;

export function setOptions(values: ParsedOptions): void {
  Object.assign(current, {
    agentToken: process.env.ACC_AGENT_TOKEN ?? "",
    base: values.dispatch ?? "",
    busFile: values.bus ?? "",
    databaseName: process.env.ACC_DATABASE_NAME ?? "",
    databaseUrl: process.env.ACC_DATABASE_URL ?? "",
    natsUrl: values.nats ?? "",
    not: values.not ?? "",
    project: values.project ?? "LEG",
    scopeOut: values["scope-out"] ?? "",
    scopeProjects: values.project ?? "PA,PB",
    stateFile: values.state ?? "",
  } satisfies Options);
}
