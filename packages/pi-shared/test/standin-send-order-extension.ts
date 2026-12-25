import { randomUUID } from "node:crypto";
import { SEND_ORDER_HEADER, SEND_ORDER_LAUNCH_ENV } from "./standin-send-order";

const named = process.env[SEND_ORDER_LAUNCH_ENV];
if (named === undefined || !/^\d+$/.test(named) || !Number.isSafeInteger(Number(named))) {
  throw new Error(`${SEND_ORDER_LAUNCH_ENV} names no launch of this pane's Oh My Pi: ${named}`);
}
const sender = `${named}:${randomUUID()}`;

const unnumbered = globalThis.fetch;
let calls = 0;

function numbered(input: string | URL | Request, init?: RequestInit): Promise<Response> {
  calls += 1;
  const order = `${sender}:${calls}`;
  if (input instanceof Request) {
    const request = new Request(input, init);
    request.headers.set(SEND_ORDER_HEADER, order);
    return unnumbered(request);
  }
  const headers = new Headers(init?.headers);
  headers.set(SEND_ORDER_HEADER, order);
  return unnumbered(input, { ...init, headers });
}

// Replaced when the module loads, before any later extension's module can keep the global.
globalThis.fetch = Object.assign(numbered, unnumbered);

export default function standinSendOrder(): void {}
