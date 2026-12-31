import { downtimeFixtureFetch } from "./downtime-fetch.ts";

globalThis.fetch = downtimeFixtureFetch(globalThis.fetch);

const postClock = process.env.FIXTURE_POST_CLOCK;
if (postClock !== undefined) Date.now = () => Number(postClock);
