import { dispatchCreateKey } from "./commands.ts";
import type {
  ProxyFailure,
  ReportConfig,
  ReportDelivery,
  ReportProgress,
} from "./failure-report.ts";
import { reportDeliveryScope } from "./failure-report-plan.ts";
import { readReportRows, withRunReport } from "./run-report-file.ts";

export interface UnattributedNotice {
  failure: ProxyFailure;
  previous: ReportProgress;
  retryOf: string;
}

export async function stageUnattributedNotice(
  config: ReportConfig,
  failure: ProxyFailure,
  original: ReportDelivery
): Promise<UnattributedNotice> {
  const key = dispatchCreateKey("unknown-dispatch-create", original.issue, original.key);
  const target = failure.item ?? original.issue;
  const body = `Dispatch committed the create for ${target} without a receipt the owner proxy could verify.\n\nThe proxy will keep checking Dispatch for the original receipt.`;
  const scope = reportDeliveryScope(config, original.issue);
  const notice: ProxyFailure = {
    type: "dispatch_committed_unattributed",
    kind: "dispatch",
    key,
    item: target,
    at: failure.at,
    message: body,
  };
  await withRunReport(true, async (file) => {
    if (
      (await readReportRows(file)).some(
        (row) => row?.delivery_scope === scope && row.delivery_key === key
      )
    ) {
      return;
    }
    await file.writeFile(
      `${JSON.stringify({
        type: "report",
        kind: "proxy",
        state: "committed_unattributed",
        failure_type: notice.type,
        failure_key: original.key,
        failure_item: target,
        write_operation: "comment",
        owner: config.owner.github,
        destination: original.issue,
        failure: notice,
        delivery_scope: scope,
        delivery_key: key,
        delivery_body: body,
      })}\n`
    );
    await file.sync();
  });
  return {
    failure: notice,
    previous: {
      ownerDelivered: false,
      destination: original.issue,
      deliveryKey: key,
      deliveryBody: body,
      locallyRecorded: true,
      pending: ["owner"],
    },
    retryOf: key,
  };
}
