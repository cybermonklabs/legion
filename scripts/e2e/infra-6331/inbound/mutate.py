"""c-controller-inbound (INFRA-6331) control: a pi-envoy build whose context handler drops the
closed-issue feed card (controller.feed, "Closed CTL-") from every model request, while the card
stays in the session transcript. Run at the repository root; the pattern must occur once."""
from pathlib import Path
p = Path('packages/pi-envoy/extensions/envoy.ts')
s = p.read_text()
intro = '    pi.on("context", async (event, context) => {' + chr(10)
old = '''      if (!atStart.dispatch.enabled) return aged === undefined ? undefined : { messages: aged };
      return withDispatchFirstContext({
        recordStreamDispatchFirst,
        event,
        context,
        id,
        mainContext,
        aged,
      });'''
new = '''      const result = atStart.dispatch.enabled ? await withDispatchFirstContext({
        recordStreamDispatchFirst,
        event,
        context,
        id,
        mainContext,
        aged,
      }) : undefined;
      return { ...result, messages: (result?.messages ?? aged ?? event.messages).filter((message) =>
        !(message && message.customType === "envoy-message" && JSON.stringify(message.content ?? "").includes("controller.feed") && JSON.stringify(message.content ?? "").includes("Closed CTL-"))) };'''
assert s.count(intro) == 1 and s.count(old) == 1
p.write_text(s.replace(old, new, 1))
