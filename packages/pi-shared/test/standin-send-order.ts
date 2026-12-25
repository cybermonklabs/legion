export const SEND_ORDER_HEADER = "x-standin-send-order";

export const SEND_ORDER_LAUNCH_ENV = "LEGION_TEST_SEND_ORDER_LAUNCH";

/**
 * Where a request stands among those that one pane's Oh My Pi sent: the pane's launch of Oh My Pi
 * that sent it (launches run one after another), the process that the extension found itself in,
 * and its `fetch` call in that process. The stand-in records a request when it has read its body,
 * and two requests in flight at once reach it in either order, so only this says which was sent
 * first.
 */
export interface SendOrder {
  readonly launch: number;
  readonly process: string;
  readonly call: number;
}

export function parseSendOrder(value: string): SendOrder | undefined {
  const match = /^(\d+):([0-9a-f-]{36}):(\d+)$/.exec(value);
  if (match === null) return undefined;
  const launch = Number(match[1]);
  const call = Number(match[3]);
  if (!Number.isSafeInteger(launch) || !Number.isSafeInteger(call) || call < 1) return undefined;
  return { launch, process: match[2], call };
}

/**
 * The requests that `keep` selects, in the order in which Oh My Pi sent them. A selected request
 * that came with no send order, or a launch whose requests came from two processes, has no known
 * place, and is refused rather than placed by guess.
 */
export function inSendOrder<
  Recorded extends { readonly path: string; readonly sendOrder?: SendOrder },
>(requests: readonly Recorded[], keep: (request: Recorded) => boolean): Recorded[] {
  const processes = new Map<number, string>();
  const sent = requests.flatMap((request) => {
    if (!keep(request)) return [];
    const order = request.sendOrder;
    if (order === undefined) {
      throw new Error(
        `the stand-in recorded ${request.path} with no ${SEND_ORDER_HEADER} header, so the order in which Oh My Pi sent it is not known`
      );
    }
    const first = processes.get(order.launch) ?? order.process;
    if (first !== order.process) {
      throw new Error(
        `two Oh My Pi processes sent requests in launch ${order.launch} of the pane (${first} and ${order.process}), so the order of ${request.path} among them is not known`
      );
    }
    processes.set(order.launch, first);
    return [{ request, order }];
  });
  sent.sort(
    (one, other) => one.order.launch - other.order.launch || one.order.call - other.order.call
  );
  return sent.map(({ request }) => request);
}
