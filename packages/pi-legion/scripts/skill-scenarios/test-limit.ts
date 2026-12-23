import { fileLimit, onRowClock, ROW_MARGIN_MS, type Wait } from "@legion/test-fixtures/row-clock";

const ROW_WORK_MS = 60_000;

export function rowLimit(...waits: readonly Wait[]): number {
  return waits.reduce((sum, wait) => sum + wait.boundMs, ROW_WORK_MS + ROW_MARGIN_MS);
}

export function rowWithLimit(
  run: () => void | Promise<void>,
  ...waits: readonly Wait[]
): [() => Promise<void>, number] {
  const limitMs = rowLimit(...waits);
  return [() => onRowClock(limitMs, run), limitMs];
}

export function fileRowLimit(...waits: readonly Wait[]): number {
  return fileLimit(rowLimit(...waits));
}

export const PARSER_BUILD: Wait = {
  part: "a parser checkout, kept-build wait or cold Go build",
  boundMs: 900_000,
};

export const RIG_STEP: Wait = { part: "a rig.sh step", boundMs: 240_000 };

const JUDGE_ROW_WORK: Wait = { part: "a judge-omp row's normal work", boundMs: 5_446 };

const DOCKER_BOUND_MARGIN = 4.4;

const JUDGE_DOCKER_CALL: Wait = {
  part: "a Docker call of rig.sh judge-omp",
  boundMs: Math.ceil((DOCKER_BOUND_MARGIN * JUDGE_ROW_WORK.boundMs) / 1000) * 1000,
};

const JUDGE_STANDIN_OMP: Wait = { part: "the judge's stand-in omp", boundMs: 120_000 };

export const JUDGE_OMP: Wait = {
  part: "rig.sh judge-omp",
  boundMs: JUDGE_ROW_WORK.boundMs + JUDGE_DOCKER_CALL.boundMs + JUDGE_STANDIN_OMP.boundMs,
};

export const JUDGE_OMP_ENVIRONMENT: Readonly<Record<string, string>> = {
  SKILL_SCENARIOS_DOCKER_TIMEOUT: String(JUDGE_DOCKER_CALL.boundMs / 1000),
  SKILL_SCENARIOS_TIMEOUT: String(JUDGE_STANDIN_OMP.boundMs / 1000),
};

export const JUDGE_IMAGE_CALL: Wait = {
  part: "a Docker call of rig.sh judge-image",
  boundMs: 240_000,
};

export const JUDGE_IMAGE: Wait = {
  part: "rig.sh judge-image",
  boundMs: 4 * JUDGE_IMAGE_CALL.boundMs + 2 * 2_000,
};

export const JUDGE_IMAGE_ENVIRONMENT: Readonly<Record<string, string>> = {
  SKILL_SCENARIOS_DOCKER_TIMEOUT: String(JUDGE_IMAGE_CALL.boundMs / 1000),
};

export const VCS_COMMAND: Wait = { part: "a git or jj command", boundMs: 60_000 };

export const SCRIPT_RUN: Wait = { part: "a bun script", boundMs: 120_000 };

export const LABEL_CHECKOUTS: Wait = { part: "label-checkouts.sh", boundMs: 120_000 };
