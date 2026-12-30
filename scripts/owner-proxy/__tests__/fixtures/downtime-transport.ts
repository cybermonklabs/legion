import { downtimeFixtureFetch } from "./downtime-fetch.ts";

globalThis.fetch = downtimeFixtureFetch(globalThis.fetch);
