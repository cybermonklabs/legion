import { afterEach, expect, mock, setSystemTime, spyOn, test } from "bun:test";
import { chmod, readdir } from "node:fs/promises";
import { basename, join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { prepareOwnerRun } from "../owner-runtime";
import { yqFixture } from "./runtime-tools";

const directory = temporaryDirectory("owner-rate-limit-", { removeInBackground: true });
afterEach(() => {
  mock.restore();
  setSystemTime();
});

type Mode =
  | "recovered"
  | "forever"
  | "ordinary"
  | "fallback"
  | "privacy"
  | "resume"
  | "within-worker";
async function fixture(mode: Mode) {
  const root = join(directory, mode),
    counter = join(root, "calls"),
    clock = join(root, "clock");
  let now = Date.now();
  setSystemTime(new Date(now));
  await Bun.write(clock, String(now));
  const executable = join(root, "agent.js");
  await Bun.write(
    executable,
    `#!${process.execPath}
import {join} from 'node:path';
const counter=${JSON.stringify(counter)}, clock=${JSON.stringify(clock)}, mode=${JSON.stringify(mode)};
const n=await Bun.file(counter).exists()?Number(await Bun.file(counter).text())+1:1;
await Bun.write(counter,String(n));
const now=Number(await Bun.file(clock).text());
if(mode==='ordinary'&&n===1){console.error('fixture ordinary fault');process.exit(1);}
const limited=mode==='forever'||mode==='privacy'||(mode==='recovered'?n<=3:n===(mode==='ordinary'?2:1));
if(limited){
 if(mode==='privacy')console.log(JSON.stringify({type:'tool_execution_start',toolName:'read',args:{path:'/private/label'}}));
 const delay=mode==='forever'?6000000:600000;
 console.log(JSON.stringify({type:'turn_end',message:{role:'assistant',content:[],model:'test-model',stopReason:'error',timestamp:now,errorStatus:429,errorRetryAfterMs:delay,errorMessage:'429 rate_limit_error: retry after '+delay/1000+' s'}}));
 console.log(JSON.stringify({type:'auto_retry_end',success:mode==='within-worker',attempt:1,kind:'transient',...(mode==='within-worker'?{}:{resetAtMs:now+delay,finalError:'Provider requested '+delay+'ms wait, exceeds retry.maxDelayMs (300000ms). Original error: 429 rate_limit_error'})}));
 if(mode!=='within-worker')process.exit(0);
}
const config=await Bun.file(join(process.env.HOME,'.config/legion/owner-proxy.yaml')).json();
await Bun.write(config.ledger,[{kind:'start'},{kind:'judgement',verdict:'ACT'},{kind:'stop'}].map(JSON.stringify).join('\\n')+'\\n');
console.log(JSON.stringify({type:'message_end',message:{role:'assistant',model:mode==='fallback'?'fallback-model':'test-model',content:[{type:'text',text:'VERDICT: ACT\\nANSWER: Proceed\\nOPTIONS: []\\nACTION: Written by the owner\\'s proxy, an agent that acts for the owner. Proceed.\\nBASIS: packet'}]}}));
`
  );
  await chmod(executable, 0o700);
  const options = {
    out: join(root, "out"),
    homesRoot: join(root, "homes"),
    omp: executable,
    yq: await yqFixture(root),
    modelsFile: join(root, "no-models"),
    model: "test-model",
  };
  const runtime = await prepareOwnerRun(options);
  const request = await runtime.prepare("skill", "limited", 0, "Judge", [], []);
  const cache = join(runtime.out, "judgements", basename(request.directory));
  const waits: number[] = [];
  const advance = async (delay: number | Date) => {
    if (typeof delay !== "number") throw new Error("Expected a millisecond delay");
    waits.push(delay);
    now += delay;
    setSystemTime(new Date(now));
    await Bun.write(clock, String(now));
  };
  return { runtime, options, counter, cache, waits, advance };
}

test("long provider cooldowns are recorded and awaited without consuming judgement attempts", async () => {
  const run = await fixture("recovered");
  spyOn(Bun, "sleep").mockImplementation(run.advance);
  const answer = await run.runtime.ask("skill", "limited", 0, "Judge", [], []);
  expect(answer.failure).toBeNull();
  expect(answer.attempts).toBe(1);
  expect(run.waits).toEqual([600000, 600000, 600000]);
  expect(await Bun.file(run.counter).text()).toBe("4");
  for (const index of [1, 2, 3]) {
    const refusal = await Bun.file(join(run.cache, `rate-limit-${index}.json`)).json();
    expect(refusal.status).toBe(429);
    expect(refusal.nextAttempt).toBe(1);
    expect(refusal.resumeAtMs).toBe(refusal.resetAtMs);
    expect(await Bun.file(join(run.cache, `rate-limit-${index}.jsonl`)).text()).toContain(
      '"errorStatus":429'
    );
  }
  expect((await readdir(run.cache)).filter((name) => /^attempt-\d+\.json$/.test(name))).toEqual([
    "attempt-1.json",
  ]);
  expect((await Bun.file(join(run.cache, "answer.json")).json()).attempts).toBe(1);
  expect(await run.runtime.ask("skill", "limited", 0, "Judge", [], [])).toEqual(answer);
  expect(await Bun.file(run.counter).text()).toBe("4");
});

test("repeated rate limits cap each wait and end with a named fault after four cooldowns", async () => {
  const run = await fixture("forever");
  spyOn(Bun, "sleep").mockImplementation(run.advance);
  const answer = await run.runtime.ask("skill", "limited", 0, "Judge", [], []);
  expect(answer.failure).toContain("Provider rate-limit cooldown limit exceeded");
  expect(answer.attempts).toBe(0);
  expect(run.waits).toEqual([900000, 900000, 900000, 900000]);
  expect(await Bun.file(run.counter).text()).toBe("5");
  expect(await Bun.file(join(run.cache, "rate-limit-5.json")).exists()).toBe(true);
  expect(await Bun.file(join(run.cache, "answer.json")).exists()).toBe(false);
  expect((await readdir(run.cache)).some((name) => /^attempt-\d+\.json$/.test(name))).toBe(false);
});

test("a normal fault still consumes an attempt when a later provider refusal does not", async () => {
  const run = await fixture("ordinary");
  spyOn(Bun, "sleep").mockImplementation(run.advance);
  const answer = await run.runtime.ask("skill", "limited", 0, "Judge", [], []);
  expect(answer.failure).toBeNull();
  expect(answer.attempts).toBe(2);
  expect(run.waits).toEqual([600000]);
  expect(await Bun.file(run.counter).text()).toBe("3");
});

test("rate-limit recovery never accepts an answer served by a fallback model", async () => {
  const run = await fixture("fallback");
  spyOn(Bun, "sleep").mockImplementation(run.advance);
  const answer = await run.runtime.ask("skill", "limited", 0, "Judge", [], []);
  expect(answer.failure).toContain("fallback-model");
  expect(answer.attempts).toBe(3);
  expect(run.waits).toEqual([600000]);
  expect(await Bun.file(join(run.cache, "answer.json")).exists()).toBe(false);
});

test("out-of-packet access remains an attempt even when the same worker ends rate-limited", async () => {
  const run = await fixture("privacy");
  spyOn(Bun, "sleep").mockImplementation(run.advance);
  const answer = await run.runtime.ask("skill", "limited", 0, "Judge", [], []);
  expect(answer.failure).not.toBeNull();
  expect(answer.attempts).toBe(2);
  expect(run.waits).toEqual([]);
  expect(await Bun.file(run.counter).text()).toBe("2");
});

test("a resumed judgement honours a recorded cooldown before starting another worker", async () => {
  const run = await fixture("resume");
  const sleep = spyOn(Bun, "sleep").mockRejectedValueOnce(new Error("Interrupted wait"));
  await expect(run.runtime.ask("skill", "limited", 0, "Judge", [], [])).rejects.toThrow(
    "Interrupted wait"
  );
  expect(await Bun.file(run.counter).text()).toBe("1");
  expect(await Bun.file(join(run.cache, "started.json")).exists()).toBe(false);
  sleep.mockImplementation(run.advance);
  const resumed = await prepareOwnerRun(run.options);
  const answer = await resumed.ask("skill", "limited", 0, "Judge", [], []);
  expect(answer.failure).toBeNull();
  expect(answer.attempts).toBe(1);
  expect(run.waits).toEqual([600000]);
  expect(await Bun.file(run.counter).text()).toBe("2");
});

test("a worker that handles its own rate limit and returns an answer needs no extra cooldown", async () => {
  const run = await fixture("within-worker");
  spyOn(Bun, "sleep").mockImplementation(run.advance);
  const answer = await run.runtime.ask("skill", "limited", 0, "Judge", [], []);
  expect(answer.failure).toBeNull();
  expect(answer.attempts).toBe(1);
  expect(run.waits).toEqual([]);
  expect(await Bun.file(run.counter).text()).toBe("1");
});
