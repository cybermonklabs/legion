export interface Options {
  base: string;
  natsUrl: string;
  busFile: string;
  stateFile: string;
  project: string;
  agentToken: string;
  databaseUrl: string;
  databaseName: string;
}

export interface ParsedOptions {
  bus?: string;
  dispatch?: string;
  nats?: string;
  project?: string;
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
    stateFile: values.state ?? "",
  } satisfies Options);
}
