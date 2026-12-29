import {
  prepareRepair,
  type RepairContext,
  type RepairOperation,
  RepairRefused,
  sameLogin,
  text,
  time,
} from "./daily-review-repair-contract.ts";
import { asObject, field } from "./json.ts";

const runURL = /^https:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/actions\/runs\/([1-9]\d*)$/;

export async function releasedDeployment(ctx: RepairContext, newerRun: string) {
  const { config, original, delivery } = ctx;
  const [, repo, run] = runURL.exec(original.item) ?? [];
  const [, nextRepo, nextRun] = runURL.exec(newerRun) ?? [];
  const saved = asObject(field(original.receipt, "deployment"));
  const revision =
    typeof original.revision === "object" ? field(original.revision, "run_id") : original.revision;
  if (
    !repo ||
    !run ||
    nextRepo !== repo ||
    !nextRun ||
    nextRun === run ||
    String(revision) !== run ||
    !saved ||
    !Number.isSafeInteger(saved.id) ||
    !text(saved.environment)
  ) {
    throw new RepairRefused(
      "The recorded deployment and newer run are not bound to the same repository"
    );
  }
  const recipientIssue = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/.exec(config.report_to ?? "")?.[1];
  if (!recipientIssue)
    throw new RepairRefused("A deployment repair needs a Dispatch issue for its owner notice");
  const operation: RepairOperation<{ released?: string }> = {
    notice: {
      source: "dispatch",
      path: `/api/v1/issues/${recipientIssue}/comments`,
      link: `dispatch://${recipientIssue}`,
      recipient: `person:${config.owner.email}`,
      newerRun,
    },
    async read() {
      const request = (path: string) =>
        delivery.request({ source: "github", path: `/repos/${repo}${path}` });
      const [before, after, approvals, statuses] = await Promise.all([
        request(`/actions/runs/${run}`),
        request(`/actions/runs/${nextRun}`),
        request(`/actions/runs/${run}/approval_history`),
        request(`/deployments/${saved.id}/statuses`),
      ]);
      if (
        field(before, "html_url") !== original.item ||
        field(after, "html_url") !== newerRun ||
        field(before, "workflow_id") !== field(after, "workflow_id") ||
        typeof field(before, "workflow_id") !== "number" ||
        !Number.isSafeInteger(field(before, "run_number")) ||
        !Number.isSafeInteger(field(after, "run_number")) ||
        Number(field(after, "run_number")) <= Number(field(before, "run_number")) ||
        !Array.isArray(approvals) ||
        !Array.isArray(statuses)
      )
        return {};
      const approved = approvals.some((row) => {
        const environments = field(row, "environments");
        return (
          field(row, "state") === "approved" &&
          sameLogin(field(field(row, "user"), "login"), config.owner.github) &&
          Array.isArray(environments) &&
          environments.some((environment) => field(environment, "name") === saved.environment)
        );
      });
      const status = statuses.find(
        (row) =>
          field(row, "environment") === saved.environment &&
          ["in_progress", "success", "failure", "error"].includes(String(field(row, "state"))) &&
          String(field(row, "log_url")).startsWith(`${original.item}/job/`)
      );
      const at = field(status, "created_at");
      return approved && time(at) ? { released: at } : {};
    },
    current(value) {
      return !!value.released;
    },
    match(value) {
      if (value.released) return { id: String(saved.id), at: value.released, link: original.item };
    },
  };
  return prepareRepair(operation, await operation.read());
}
