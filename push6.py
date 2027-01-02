from carry import *
up = dict(l.split() for l in open(S + '/up.out') if l.strip() and not l.startswith('loop'))
git('push', '-q', 'origin', *[f'{up[n]}:refs/heads/legion/INFRA-8402.small-texts-{n}' for n in ORDER])
print(up)
