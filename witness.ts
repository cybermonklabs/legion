const [tree, check, from, count, mode = "fanout-events"] = process.argv.slice(2);
const { searchServiceOrders } = await import(`${tree}/packages/envoy-client/test/native/session-mail/service-order-search.ts`);
let played = 0;
for (let seed = Number(from); seed < Number(from) + Number(count); seed++) {
  try {
    await searchServiceOrders({ seed, count: 1, steps: 48, mode, check });
    played++;
  } catch (error) {
    const said = String(error);
    if (!said.includes(`"check": "${check}"`)) throw error;
    console.log(`played=${played + 1}\n${said}`);
    process.exit(0);
  }
}
console.log(`none check=${check} from=${from} played=${played}`);
