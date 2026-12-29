export const SEND_ORDER_HEADER = "x-standin-send-order";

export const SEND_ORDER_LAUNCH_ENV = "LEGION_TEST_SEND_ORDER_LAUNCH";

export interface SendOrder {
  readonly launch: number;
  readonly thread: string;
  readonly call: number;
}

export function formatSendOrder({ launch, thread, call }: SendOrder): string {
  return `${launch}:${thread}:${call}`;
}

export function parseSendOrder(value: string): SendOrder | undefined {
  const [, launchText, thread, callText] = /^(\d+):([0-9a-f-]{36}):(\d+)$/.exec(value) ?? [];
  if (thread === undefined) return undefined;
  const launch = Number(launchText);
  const call = Number(callText);
  if (!Number.isSafeInteger(launch) || !Number.isSafeInteger(call) || call < 1) return undefined;
  return { launch, thread, call };
}

export function inSendOrder<
  Recorded extends { readonly path: string; readonly sendOrder?: SendOrder },
>(requests: readonly Recorded[], keep: (request: Recorded) => boolean): Recorded[] {
  const threads = new Map<number, string>();
  const sent = requests.flatMap((request) => {
    if (!keep(request)) return [];
    const order = request.sendOrder;
    if (order === undefined) {
      throw new Error(
        `the stand-in recorded ${request.path} with no ${SEND_ORDER_HEADER} header, so the order in which Oh My Pi sent it is not known`
      );
    }
    const first = threads.get(order.launch) ?? order.thread;
    if (first !== order.thread) {
      throw new Error(
        `two threads of Oh My Pi, such as a subagent's and its parent's, sent requests in launch ${order.launch} of the pane (${first} and ${order.thread}), so the order of ${request.path} among them is not known`
      );
    }
    threads.set(order.launch, first);
    return [{ request, order }];
  });
  sent.sort(
    (one, other) => one.order.launch - other.order.launch || one.order.call - other.order.call
  );
  return sent.map(({ request }) => request);
}
