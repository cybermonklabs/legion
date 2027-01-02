W='/legion/scratch/tmp/impl/roleend/wt/packages/'
def sub(path,pairs):
    p=W+path; s=open(p).read()
    for a,b in pairs:
        assert s.count(a)==1,(path,s.count(a),a[:80])
        s=s.replace(a,b)
    open(p,'w').write(s)
sub('envoy-client/src/host/saved-follows.ts',[
('import { open, rename, rm, writeFile } from "node:fs/promises";\n','import { open, rename, rm, writeFile } from "node:fs/promises";\nimport { isDeepStrictEqual } from "node:util";\n'),
('''  /** Saves the list. `followed` holds the topics that the agent itself followed through `envoy-agent`. */
  readonly save: (follows: FollowPayload, followed: readonly string[]) => Promise<void>;
''','''  /**
   * Saves the list, and answers false where `may` refuses it by what is saved by then. `followed` holds the topics
   * that the agent itself followed through `envoy-agent`.
   */
  readonly save: (
    follows: FollowPayload,
    followed: readonly string[],
    may: (now: Pick<RecordView, "records">) => boolean
  ) => Promise<boolean>;
  readonly read: () => Promise<Pick<RecordView, "records">>;
'''),
(''' * the saved topics those that the listener's row still has, and those that the agent followed there. What it
 * left there and the listener has not removed yet is owed as an unfollow. It answers true when it saved a list.
''',''' * the saved topics those that the listener's row still has or that were asked for since `envoy-agent` wrote its
 * file, and those that the agent followed there. What it left there and the listener has not removed yet is owed
 * as an unfollow. It answers true when it saved a list. Where another process of the session saves a follow or a
 * leave before the list is saved, the list is made again from what is saved then.
'''),
('{ file, session, row, save, log }: FollowsOfEnvoyAgent','{ file, session, row, save, read: readAgain, log }: FollowsOfEnvoyAgent'),
('''  const { state, position } = savedFollows(view);
  const topics = new Set(
    [...(state?.topics.filter(isKept) ?? []), ...followed].filter((topic) => !isIn(left, topic))
  );
  const dropped = new Set(state?.topics.filter((topic) => !topics.has(topic)));
  const keptOf = (times: Readonly<Record<string, number>>) =>
    Object.fromEntries(Object.entries(times).filter(([topic]) => !dropped.has(topic)));
  await save(
    {
      operation: "replace",
''','''  const writtenAt = askedFileTime(read.state) ?? Number.POSITIVE_INFINITY;
  const listFrom = (current: Pick<RecordView, "records">): FollowPayload => {
    const { state, position, lastAskAt } = savedFollows(current);
    const since = new Set(
      state?.topics.filter((topic) => (lastAskAt.get(topic) ?? 0) > writtenAt).flatMap(formsOf)
    );
    const saved = state?.topics.filter((topic) => isKept(topic) || isIn(since, topic)) ?? [];
    const topics = new Set(
      [...saved, ...followed].filter((topic) => !isIn(left, topic) || isIn(since, topic))
    );
    const dropped = new Set(state?.topics.filter((topic) => !topics.has(topic)));
    const keptOf = (times: Readonly<Record<string, number>>) =>
      Object.fromEntries(Object.entries(times).filter(([topic]) => !dropped.has(topic)));
    return {
      operation: "replace",
'''),
('''        (topic) => !isIn(again, topic) && !isRole(topic)
      ),
''','''        (topic) => !isIn(again, topic) && !isIn(since, topic) && !isRole(topic)
      ),
'''),
('''        : { since: keptOf(position.follows), ended: position.ended && { ...position.ended } }),
    },
    followed
  );
  await mark();
''','''        : { since: keptOf(position.follows), ended: position.ended && { ...position.ended } }),
    };
  };
  for (let follows = listFrom(view); ; follows = listFrom(await readAgain())) {
    const made = follows;
    if (await save(made, followed, (now) => isDeepStrictEqual(listFrom(now), made))) break;
  }
  await mark();
'''),
])
sub('claude-envoy/src/envoy-channel-server.ts',[('''        save: async (follows) => {
          await active.append([active.record("follow-change", follows)])
        },
''','''        save: async (follows, _followed, may) =>
          await active.appendIf([active.record("follow-change", follows)], may),
        read: active.read,
''')])
sub('pi-envoy/extensions/envoy.ts',[('''          await records.save("follow-change", follows);
        },
        log: (message, error) => logger.warn(`envoy: ${message}`''','''          await records.save("follow-change", follows);
          return true;
        },
        read: records.view,
        log: (message, error) => logger.warn(`envoy: ${message}`''')])
sub('envoy-client/src/host/saved-follows.test.ts',[('''        save,
        log: (message) => logged.push(message),
''','''        save: async (change) => {
          await save(change);
          return true;
        },
        read: async () => view(),
        log: (message) => logged.push(message),
''')])
