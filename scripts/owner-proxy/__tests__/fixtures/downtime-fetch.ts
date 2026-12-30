export function downtimeFixtureFetch(realFetch: typeof fetch): typeof fetch {
  return Object.assign(
    async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
      const url = new URL(String(input));
      if (url.hostname === "metadata.google.internal") {
        return Response.json({ access_token: "fixture-workload-token" });
      }
      if (url.hostname === "us-central1-pubsub.googleapis.com") {
        return Response.json({ messageIds: ["fixture-publication"] });
      }
      return realFetch(input, init);
    },
    { preconnect: realFetch.preconnect }
  );
}
