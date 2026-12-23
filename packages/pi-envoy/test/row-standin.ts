import { afterAll } from "bun:test";
import { type Cleanup, type Request, serveStandin } from "@legion/pi-shared/test/omp-harness";

type Answer = Parameters<typeof serveStandin>[1];

interface RowStandin {
  readonly requests: Request[];
  readonly base: string;
}

export type StartRowStandin = (answer: Answer) => RowStandin;

export function createRowStandin(): StartRowStandin {
  const cleanup: Cleanup = [];
  let serve: RowStandin | undefined;
  let active: Answer | undefined;
  afterAll(async () => {
    for (const step of cleanup.splice(0).reverse()) await step();
  });
  return (answer: Answer) => {
    active = answer;
    serve ??= serveStandin(cleanup, (url, body, request) => {
      const row = active;
      if (row === undefined) throw new Error(`No stand-in case owns ${url.pathname}`);
      return row(url, body, request);
    });
    serve.requests.length = 0;
    return serve;
  };
}
