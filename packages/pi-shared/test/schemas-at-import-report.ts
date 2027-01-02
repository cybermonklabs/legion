// What schemas-at-import.ts prints and the checks read. It imports nothing, so that the probe
// loads no module before it watches zod.
export const REPORT_MARKER = "schemas-at-import ";

export interface ImportReport {
  readonly definitions: readonly BuiltDefinition[];
  readonly lazy: readonly string[];
}

export interface BuiltDefinition {
  readonly file: string;
  readonly name: string;
  readonly schemas: number;
}
