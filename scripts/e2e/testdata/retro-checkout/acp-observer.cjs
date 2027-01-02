'use strict';

// Test-only preload for the real installed Claude adapter. Do not enable on real work.
const adapter = '/opt/legion/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js';
const observation = process.env.CHECKOUT643_ACP_OBSERVATION;
if (process.argv[1] === adapter && observation) {
  const fs = require('node:fs');
  const { StringDecoder } = require('node:string_decoder');
  const decoder = new StringDecoder('utf8');
  const generation = process.env.LEGION_GENERATION;
  const workspace = process.env.LEGION_WORKSPACE;
  const cwd = fs.readlinkSync('/proc/self/cwd');
  const stat = fs.readFileSync('/proc/self/stat', 'utf8');
  const startTime = stat.slice(stat.lastIndexOf(') ') + 2).split(' ')[19];
  const review = process.env.LEGION_REVIEW_HEAD;
  const PID = process.pid;
  fs.writeFileSync(`${observation}.start`, JSON.stringify({ generation, workspace, cwd, PID, startTime, review }) + '\n', { flag: 'wx', mode: 0o644 });
  const emit = process.stdin.emit;
  let pending = '';
  let discard = false;
  process.stdin.emit = function instrument(event, ...args) {
    if (event === 'data' && args[0] != null) {
      const chunk = typeof args[0] === 'string' ? args[0] : decoder.write(args[0]);
      for (const [index, part] of chunk.split('\n').entries()) {
        if (index > 0) {
          if (!discard) {
            let request;
            try { request = JSON.parse(pending); } catch { /* no observation for malformed data */ }
            const method = request?.method;
            const cwd = request?.params?.cwd;
            if (method === 'session/prompt') {
              fs.writeFileSync(`${observation}.forbidden`, 'unexpected ACP prompt\n', { flag: 'wx', mode: 0o644 });
              process.exit(73);
            }
            if ((method === 'session/new' || method === 'session/load') && typeof cwd === 'string') {
              const text = request?.params?._meta?.systemPrompt?.append;
              const receipt = typeof text === 'string' && /\bcheckout630-original-report\b/.test(text);
              const producer = typeof text === 'string' && /\boriginal-producer\b/.test(text);
              const pull = typeof text === 'string' && /\boctocat\/Hello-World#5\b/i.test(text);
              const expected = process.env.CHECKOUT643_EXPECT_REVIEW;
              const wrong = process.env.CHECKOUT643_FORBID_REVISION;
              const original = typeof text === 'string' && /^[0-9a-f]{40}$/.test(expected) &&
                /^[0-9a-f]{40}$/.test(wrong) && text.includes(expected) && !text.includes(wrong);
              fs.appendFileSync(`${observation}.sessions`, JSON.stringify({ generation, method, cwd, receipt, producer, pull, original }) + '\n', { mode: 0o644 });
            }
          }
          pending = '';
          discard = false;
        }
        if (!discard && pending.length + part.length <= 1024 * 1024) pending += part;
        else { discard = true; pending = ''; }
      }
    }
    return Reflect.apply(emit, this, [event, ...args]);
  };
}
