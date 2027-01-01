export interface RelayedGitHubRequest {
  pid: number;
  run: number;
  method: string;
  url: string;
  requestHeaders: Record<string, string>;
}

const origin = process.env.GITHUB_WIRE_WAKE_ORIGIN ?? "";
if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(origin)) {
  throw new Error("The GitHub wire child requires a loopback origin");
}
export const sendToWireFixture = globalThis.fetch;

export const githubWireFetch: typeof fetch = Object.assign(
  (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
    const request = new Request(input, init);
    const relay: RelayedGitHubRequest = {
      pid: process.pid,
      run: Number(process.env.GITHUB_WIRE_WAKE_RUN),
      method: request.method,
      url: request.url,
      requestHeaders: Object.fromEntries(request.headers),
    };
    return sendToWireFixture(`${origin}/github`, {
      method: "POST",
      body: JSON.stringify(relay),
      redirect: "manual",
      signal: request.signal,
    });
  },
  { preconnect: () => {} }
);
