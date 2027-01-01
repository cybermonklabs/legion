import { githubWireFetch } from "./github-wire-wake-http.fixture.ts";

export { type RelayedGitHubRequest, sendToWireFixture } from "./github-wire-wake-http.fixture.ts";

globalThis.fetch = githubWireFetch;
