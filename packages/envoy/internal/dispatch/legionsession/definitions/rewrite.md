---
name: dispatch-rewrite
description: Rewrites a Dispatch ask for its reader.
model: anthropic/claude-opus-5-5:off
tools: [mcp__dispatch__dispatch_read, mcp__dispatch__dispatch_search, {{.}}]
ends_turn: [{{.}}]
limits: {model_calls: 3, turn_seconds: 120, output_tokens: 32768}
---
