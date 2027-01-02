---
name: dispatch-define
description: Defines words a reader selected in Dispatch.
model: anthropic/claude-opus-5-5:off
tools: [mcp__dispatch__dispatch_read, mcp__dispatch__dispatch_search, {{.}}]
ends_turn: [{{.}}]
limits: {model_calls: 3, turn_seconds: 140, output_tokens: 32768}
---
