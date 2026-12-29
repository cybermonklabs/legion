export interface Options {
  base: string;
  natsUrl: string;
  busFile: string;
  stateFile: string;
  project: string;
  scopeProjects: string;
  scopeOut: string;
  agentToken: string;
  databaseUrl: string;
  databaseName: string;
}

export interface ParsedOptions {
  bus?: string;
  dispatch?: string;
  nats?: string;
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
    project: values.project ?? "LEG",
    scopeOut: values["scope-out"] ?? "",
    scopeProjects: values.project ?? "PA,PB",
    stateFile: values.state ?? "",
  } satisfies Options);
}
