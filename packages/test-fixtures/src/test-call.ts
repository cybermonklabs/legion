/**
 * The mark of a request that a test writes itself. An API route that has ended answers only such a
 * request in a build for tests (`packages/envoy/internal/dispatch/testcall`), and refuses each other
 * one as production does. So give it to no client that a program under test sends its requests with.
 *
 * @internal
 */
export const testCall = { "X-Dispatch-Test-Call": "1" } as const;
