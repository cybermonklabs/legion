"""shared-prof.py DIR BASE NEW: differences of the CPU profiles of the first two known waves of two sides, in ms for one wave"""
import collections, glob, gzip, os, re, sys
D, base, new = sys.argv[1:4]
def fields(b):
    i = 0
    def var():
        nonlocal i
        n = s = 0
        while True:
            c = b[i]; i += 1; n |= (c & 127) << s; s += 7
            if c < 128: return n
    while i < len(b):
        k = var(); w = k & 7
        if w == 0: yield k >> 3, var()
        elif w == 2: n = var(); yield k >> 3, b[i:i+n]; i += n
        elif w == 1: i += 8
        elif w == 5: i += 4
def ints(v):
    if isinstance(v, int): return [v]
    out, n, s = [], 0, 0
    for c in v:
        n |= (c & 127) << s; s += 7
        if c < 128: out.append(n); n = s = 0
    return out
def side(name):
    flat, cum, total, files = collections.Counter(), collections.Counter(), 0, []
    for f in glob.glob(f'{D}/{name}@*.pb.gz'):
        if int(re.search(r'-(\d+)\.pb\.gz$', f)[1]) > 1: continue
        files.append(f); S, L, F, T = [], {}, {}, []
        for k, v in fields(gzip.open(f).read()):
            if k == 2:
                ids, vals = [], []
                for a, x in fields(v): (ids if a == 1 else vals if a == 2 else []).extend(ints(x))
                S.append((ids, vals))
            elif k == 4:
                lid, fn = 0, []
                for a, x in fields(v):
                    if a == 1: lid = x
                    elif a == 4: fn += [y for c, y in fields(x) if c == 1]
                L[lid] = fn
            elif k == 5:
                d = dict(fields(v)); F[d.get(1, 0)] = d.get(2, 0)
            elif k == 6: T.append(v.decode())
        for ids, vals in S:
            names = [T[F[x]] for l in ids for x in L[l]]; ms = vals[1] / 1e6 / 2; total += ms; flat[names[0]] += ms
            for n in set(names): cum[n] += ms
    return flat, cum, total, len(files)
a, b = side(base), side(new)
print(f'{base} {a[2]:.0f} ms in {a[3]} profiles, {new} {b[2]:.0f} ms in {b[3]} profiles, for one wave of both brokers')
for w, i in (('flat', 0), ('cumulative', 1)):
    print('--', w); dif = {n: b[i][n] - a[i][n] for n in set(a[i]) | set(b[i])}
    for n in sorted(dif, key=lambda n: -abs(dif[n]))[:25]: print(f'{dif[n]:+6.0f} {a[i][n]:6.0f} -> {b[i][n]:6.0f}  {n.replace("github.com/sjawhar/envoy/internal/", "")[:110]}')
print('-- named'); 
for n in sorted(set(a[1]) | set(b[1])):
    if re.search(r'natscallout\.(withRoleSends|statedRights|guard|admit|sign$|send|\(\*Service\)\.deliver\.func\d$|\(\*answerer\)\.(answer|send|refuse)|Decide$|decideSession$)|EncodeTokenAnswer|oauthwire\.Authority|introspectionAnswer|natsgrant\.(RoleSession|IsHoldCensus|IsConnectionCut|NamesSystemSubject)|VerifyConnectionProof$|ProtectedConsumers\)\.Deny|IntrospectReading$|jwt/v2\.\(\*ClaimsData\)\.encode$|runtime\.gcBgMarkWorker$', n): print(f'{b[1][n]-a[1][n]:+6.0f} {a[1][n]:6.0f} -> {b[1][n]:6.0f}  {n.replace("github.com/sjawhar/envoy/internal/", "")[:110]}')
