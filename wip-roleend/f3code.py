import sys
p='/legion/scratch/tmp/impl/roleend/wt/packages/envoy-client/src/host/session-mail-news.ts'
s=open(p).read()
a='''    const isOwnEnd = newest.get(topic)?.kind === "unfollow";
'''
assert s.count(a)==1
forms={
 'plain':'''    const isOwnEnd =
      newest.get(topic)?.kind === "unfollow" && saved?.topics.includes(topic) !== true;
''',
 'followed':'''    const isOwnEnd =
      newest.get(topic)?.kind === "unfollow" &&
      !topicForms(normalizeSubscriptionTopic(topic)).some((form) => saved?.topics.includes(form));
''',
 'ends':'''    const isOwnEnd =
      newest.get(topic)?.kind === "unfollow" &&
      !topicForms(normalizeSubscriptionTopic(topic)).some(
        (form) => saved?.topics.includes(form) && !staysFollowed(form)
      );
'''}
s=s.replace(a,forms[sys.argv[1]])
open(p,'w').write(s)
