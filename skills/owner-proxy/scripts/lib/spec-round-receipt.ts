import type { ProxyEntry } from "./entry.ts";

export type SpecVersionSet = Record<string, string[]>;

export interface HistoricalRoundReceipt extends ProxyEntry {
  type: "round";
  kind: "approvals" | "questions";
  measurement: "historical";
  state: "met" | "unmet" | "unmeasured";
  owner_answers: number;
  owner_answer_refs: { ref: string; at: string }[];
  total: number;
  disagreements: number;
  confidence: number;
  disagreement_limit: number;
  upper_disagreement: number | null;
  measured_at: string;
  report: string;
  platform_run: string;
  config_at?: string;
  spec_guidance_at?: string;
  spec_versions?: { previous?: SpecVersionSet; current: SpecVersionSet };
  excluded_cases?: number;
  scheduled_at?: string;
}
