p='/legion/scratch/tmp/impl/roleend/wt/packages/envoy-client/src/host/session-mail-host.ts'
s=open(p).read()
a='''  const overtaken = changedOnRelay(before, newId);
  if (overtaken !== undefined) await append({ kind: "native-session", payload: overtaken });
'''
assert s.count(a)==1
s=s.replace(a,'''  const overtakenIn = (current: RecordView): string | undefined =>
    JSON.stringify(changedOnRelay(current, () => ""));
  for (let current = before; ; current = await view()) {
    const payload = changedOnRelay(current, newId);
    if (payload === undefined) break;
    const isStillSo = (now: RecordView): boolean => overtakenIn(now) === overtakenIn(current);
    if (await appendWhile(isStillSo, { kind: "native-session", payload })) break;
  }
''')
open(p,'w').write(s)
