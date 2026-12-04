/** The one request helper that presents a broker credential a caller already holds.
 *
 *  A secrets broker's access token is presented to Dispatch under RFC 9449's DPoP scheme: the
 *  header `Authorization: DPoP <token>` and a header `DPoP` whose proof the token's key signed for
 *  this one method and URL (packages/envoy/internal/ciphertoken). Three Dispatch harness scripts
 *  hold such a token and send requests with it: `packages/dispatch/e2e/acceptance/broker-session.ts`
 *  (the shell drivers of `e2e/acceptance`), `packages/dispatch/e2e/read-token-live.ts` (the live
 *  proof of the read-only tokens) and `packages/dispatch/e2e/acceptance/outside-agent-probe.ts`.
 *  Each sends its requests through `brokerCredentialRequest`, so the header, the fresh proof and
 *  the deadline are one body.
 *
 *  What it does not do is get a token. A trade at the broker, a device login and the minting of a
 *  token for a test are each another job, and each stays with the script that needs it. */

/** The key a held token is bound to, reduced to what a request needs of it: one proof for one
 *  method and URL, signed beside the token whose hash the proof carries. The cipher client's own
 *  `DpopKey` has this shape, and so does a key `packages/dispatch/e2e/acceptance/broker-session.ts`
 *  reads from a file, so this module imports no source of either. */
export interface ProofKey {
  proof(input: {
    readonly accessToken: string;
    readonly method: string;
    readonly url: string;
  }): Promise<string>;
}

/** A broker access token and the key it is bound to. */
export interface HeldCredential {
  readonly accessToken: string;
  readonly key: ProofKey;
}

/** The headers that authenticate one request: what a caller adds to its own headers. */
export type Presenter = (
  method: string,
  url: string,
  deadline: AbortSignal
) => Promise<Readonly<Record<string, string>>>;

/** `Authorization` and a fresh `DPoP` proof for `method url`, which present `credential` for that
 *  one request and no other. A caller that opens a socket asks for these headers too: the relay
 *  socket of `packages/dispatch/e2e/acceptance/outside-agent-probe.ts` is authenticated by the
 *  upgrade request's. */
export async function brokerProofHeaders(
  credential: HeldCredential,
  method: string,
  url: string
): Promise<Record<string, string>> {
  return {
    Authorization: `DPoP ${credential.accessToken}`,
    DPoP: await credential.key.proof({ accessToken: credential.accessToken, method, url }),
  };
}

/** A `Presenter` that presents `credential` itself, for a caller that holds its token. A caller
 *  whose credential trades for a token on its own (`packages/dispatch/e2e/read-token-live.ts` for
 *  a pod) passes its own `Presenter` instead. */
export function holding(credential: HeldCredential): Presenter {
  return (method, url) => brokerProofHeaders(credential, method, url);
}

export interface BrokerCredentialRequest {
  readonly method: string;
  readonly url: string;
  readonly presenter: Presenter;
  /** The request's JSON body, already serialised; the request names its type. Absent for none. */
  readonly body?: string | undefined;
  /** Headers of the caller's own, which the credential's two headers override. */
  readonly headers?: Readonly<Record<string, string>> | undefined;
  /** Ends the request, and the making of the credential's headers, when it fires. */
  readonly deadline?: AbortSignal | undefined;
}

/** Sends `method url` presenting the caller's credential, with a proof made for this request. The
 *  answer is the `Response`, whose body the caller reads as it needs it. A request that carries a
 *  `deadline` ends at it, whichever of the credential's making and the answer is still waiting. */
export async function brokerCredentialRequest(request: BrokerCredentialRequest): Promise<Response> {
  const deadline = request.deadline ?? new AbortController().signal;
  const presented = await request.presenter(request.method, request.url, deadline);
  return await fetch(request.url, {
    ...(request.body === undefined ? {} : { body: request.body }),
    headers: {
      ...(request.body === undefined ? {} : { "Content-Type": "application/json" }),
      ...request.headers,
      ...presented,
    },
    method: request.method,
    ...(request.deadline === undefined ? {} : { signal: request.deadline }),
  });
}
