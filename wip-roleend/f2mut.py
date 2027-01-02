import sys
p='/legion/scratch/tmp/impl/roleend/wt/packages/envoy-client/src/host/saved-follows.ts'
M={
 'may':('(now) => isDeepStrictEqual(listFrom(now), made)','() => true'),
 'since':('const writtenAt = askedFileTime(read.state) ?? Number.POSITIVE_INFINITY;','const writtenAt = Number.POSITIVE_INFINITY;'),
 'since-row':('isKept(topic) || isIn(since, topic)','isKept(topic)'),
 'since-left':('!isIn(left, topic) || isIn(since, topic)','!isIn(left, topic)'),
 'since-owed':('!isIn(again, topic) && !isIn(since, topic) && ','!isIn(again, topic) && '),
 'read-time':('return Math.min(askedFileTime(change.takenFrom) ?? savedAt, savedAt);','return savedAt;'),
}
a,b=M[sys.argv[1]]
s=open(p).read(); assert s.count(a)==1,(sys.argv[1],s.count(a)); open(p,'w').write(s.replace(a,b))
