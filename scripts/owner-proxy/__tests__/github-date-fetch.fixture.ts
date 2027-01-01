globalThis.fetch = Object.assign(
  async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
    const request = new Request(input, init);
    if (request.method !== "GET" || request.headers.get("Authorization") !== "Bearer fixture") {
      throw new Error(`Unexpected GitHub fixture request ${request.method} ${request.url}`);
    }
    switch (request.url) {
      case "https://api.github.com/user":
        return Response.json(
          { login: "owner" },
          { headers: { Date: "Thu, 08 Jan 2026 12:00:00 GMT" } }
        );
      case "https://api.github.com/repos/example/managed/pulls?state=open":
        return Response.json([{ number: 23 }], {
          headers: {
            Date: "Wed, 07 Jan 2026 12:00:00 GMT",
            Link: '<https://api.github.com/repos/example/managed/pulls?state=open&page=2>; rel="next"',
          },
        });
      default:
        throw new Error(`Unexpected GitHub fixture URL ${request.url}`);
    }
  },
  { preconnect: () => {} }
);
