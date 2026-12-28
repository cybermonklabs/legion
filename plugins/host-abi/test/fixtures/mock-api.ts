/**
 * Minimal mock Anthropic API server for offline Claude Code plugin testing.
 *
 * Returns canned responses to /v1/messages after a configurable delay,
 * giving plugins enough time to start, handshake, and write results.
 *
 * Usage: bun run test/fixtures/mock-api.ts
 * Env:   MOCK_API_DELAY_MS – response delay in ms (default: 3000)
 *
 * Writes the port number to stdout on the first line.
 */

const delayMs = Number(process.env["MOCK_API_DELAY_MS"] ?? "3000");

const server = Bun.serve({
  port: 0,
  async fetch(req) {
    const url = new URL(req.url);
    if (url.pathname === "/v1/messages") {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, delayMs);
      await promise;
      return new Response(
        JSON.stringify({
          id: "msg_test_fixture",
          type: "message",
          role: "assistant",
          content: [{ type: "text", text: "ok" }],
          model: "claude-sonnet-4-20250514",
          stop_reason: "end_turn",
          stop_sequence: null,
          usage: { input_tokens: 10, output_tokens: 1 },
        }),
        { headers: { "content-type": "application/json" } },
      );
    }
    // Catch-all for bootstrap, orgs, etc.
    return new Response("{}", {
      status: 200,
      headers: { "content-type": "application/json" },
    });
  },
});

process.stdout.write(String(server.port) + "\n");
