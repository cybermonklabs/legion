import { expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { sessionMail } from "../test/confirmed-host";
import { rowProbe, settle, settleUntil } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { start, useNativeRows } from "../test/native-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";

useNativeRows();

const OLD = "notifications.team.alpha";
const NEW = "notifications.team.bravo";
const ROLE = "deployer";
const say = (what: string, value: unknown) =>
  console.log(`RESULT ${what}: ${JSON.stringify(value, (_, v) => (typeof v === "bigint" ? `${v}` : v))}`);

async function moving(label: string, before: (host: Awaited<ReturnType<typeof start>>["host"]) => Promise<void>) {
  const envoy = new StandInEnvoy("legacy");
  let isMoving = false;
  const calls: { path: string; topics?: readonly string[]; role?: unknown; status: string }[] = [];
  const { host } = await start(label, envoy, {
    meets: (path, body) => {
      const refused = isMoving && path === "/v1/interests/subscribe";
      calls.push({ path, topics: body.topics, role: (body as { role?: unknown }).role, status: refused ? "503 path_elsewhere" : "answered" });
      if (!refused) return undefined;
      return Promise.resolve(
        Response.json(
          { error: `${body.session_id} moves to another path, or is on one, and this listener does not serve it there: try again`, reason: "path_elsewhere" },
          { status: 503 }
        )
      );
    },
  });
  await until("the registration at the listener", rowProbe(() => host.registrations.length > 0));
  await before(host);
  calls.length = 0;
  isMoving = true;
  return { envoy, host, calls };
}

async function toNative({ envoy, host }: Awaited<ReturnType<typeof moving>>) {
  await envoy.moveToNative();
  await until("the session to open its mail", rowProbe(() => envoy.libraries.length > 0));
  await settle();
  return host;
}

test(
  "a topic that the listener refuses in a move",
  inRow(async () => {
    const all = await moving("zz-follow", async (host) => {
      await host.follow(OLD);
    });
    const { envoy, host, calls } = all;
    const answer = await host.follow(NEW);
    say("the agent follows a new topic in the move and is answered", answer.content);
    say("the details of that answer", answer.details);
    say("the calls of the program for it", calls);
    calls.length = 0;
    await host.beat();
    await settle();
    say("the calls of its next heartbeat", calls);
    calls.length = 0;
    await toNative(all);
    const whole = await envoy.library.options.host.wholeList();
    say("the whole list that it gives to native, with no new ask", whole);
    say("the changes that it gives to native", envoy.library.changes);
    say("its calls to the listener since", calls);
    say("the agent was shown", host.shown("").map(({ content }) => content));
    expect(whole.map(({ topic }) => topic)).toContain(NEW);
    expect(whole.map(({ topic }) => topic)).toContain(OLD);
    expect(await envoy.library.give("m-1", sessionMail("on the new topic"))).toBe("handled");
  })
);

test(
  "the program sends in a move",
  inRow(async () => {
    const all = await moving("zz-send", async () => undefined);
    const { host, calls } = all;
    await host.beat();
    calls.length = 0;
    const agent = await host.callTool("envoy_send", { session_id: "ses_other", message: "in the move" });
    say("the agent sends to another agent in the move and is answered", agent.content);
    const role = await host.callTool("envoy_publish", { topic: "notifications.role.reviewer", message: "in the move" });
    say("the agent sends to a role in the move and is answered", role.content);
    say("the calls of the program", calls);
    expect(calls.map(({ path }) => path)).toEqual(expect.arrayContaining(["/v1/messages/send", "/v1/messages/publish"]));
  })
);

for (const [order, settlesFirst] of [["straight after a refused heartbeat", false], ["once the refused heartbeat has settled", true]] as const) {
  test(
    `a role that it holds before the move and that nobody takes, native ${order}`,
    inRow(async () => {
      const all = await moving(`zz-role-kept-${settlesFirst}`, async (host) => {
        const taken = await host.takeRole(ROLE);
        say("before the move the agent takes the role", taken.content);
      });
      const { envoy, host, calls } = all;
      await host.beat();
      if (settlesFirst) await settle();
      say(`${order}: the calls of a heartbeat in the move`, calls);
      calls.length = 0;
      await toNative(all);
      const asks = () => envoy.library.wanted.length + envoy.library.taken.length;
      await settleUntil(() => asks() > 0);
      say(`${order}: on native, before any further heartbeat, the program has asked for the role`, { wanted: envoy.library.wanted, taken: envoy.library.taken, calls });
      for (let beat = 1; beat <= 3 && asks() === 0; beat++) {
        await host.beat();
        await settleUntil(() => asks() > 0);
        say(`${order}: on native, after heartbeat ${beat}, the program has asked for the role`, { wanted: envoy.library.wanted, taken: envoy.library.taken, calls });
      }
      say(`${order}: the holder that it names`, (await host.getRole(ROLE)).details);
      say(`${order}: the agent was shown`, host.shown("").map(({ content }) => content));
      expect(envoy.library.wanted.map(({ role }) => role)).toEqual([ROLE]);
    })
  );
}

test(
  "a role that another agent takes in the move",
  inRow(async () => {
    const all = await moving("zz-role-lost", async (host) => {
      await host.takeRole(ROLE);
    });
    const { envoy, host } = all;
    envoy.roleAnswer = { kind: "lost", holder: "ses_other" };
    await host.beat();
    await settle();
    say("in the move, before native, the agent was shown", host.shown("").map(({ content }) => content));
    await toNative(all);
    await settleUntil(() => host.shown(ROLE).length > 0);
    say("on native the program asks, and hears that another holds it", { wanted: envoy.library.wanted, taken: envoy.library.taken, released: envoy.library.released });
    say("the agent was shown", host.shown("").map(({ content }) => content));
    expect(envoy.library.taken).toEqual([]);
    expect(host.shown(ROLE).length).toBeGreaterThan(0);
  })
);
