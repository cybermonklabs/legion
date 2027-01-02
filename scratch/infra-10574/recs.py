import glob,re,collections
B='packages/dispatch/e2e/__recordings__/'
c=collections.defaultdict(set)
for f in glob.glob(B+'**/*',recursive=True):
    try: t=open(f,errors='replace').read()
    except IsADirectoryError: continue
    for m in re.findall(r'/api/v[12]/(?:issues|artifacts)/[^/"? ]+/comments[^" ]{0,40}|/api/v[12]/comments/|/api/v[12]/reference-reads|/api/v2/issues/[^/"?]+/comment-threads|order=activity',t):
        k=re.sub(r'/(issues|artifacts)/[^/]+/',r'/\1/X/',m)
        c[k].add(f[len(B):])
for k,v in sorted(c.items()): print(len(v),k, sorted(v)[:2])
