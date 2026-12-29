#!/usr/bin/env bash
# bigthree.sh ROUNDS BASELINE: bigprof.sh with the side "lists" in place of the one-connection control: the baseline's binary on the native path with its list, and no follower
set -euo pipefail
python3 - <<'P'
p='scripts/e2e/lib/login-dispatch-driver.go.txt'; s=open(p).read()
def sub(a,b):
    global s; assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
sub('[]string{"baseline", "candidate", "pool1"}','[]string{"baseline", "candidate", "lists"}')
sub('		if name == "baseline" {\n			binary','		if name == "baseline" || name == "lists" {\n			binary')
sub('		s.source = newFollowerSource(t, s.loginURL)\n','')
sub('''			"BROKER_NATS_LOGIN_DATABASE_URL="+s.loginURL, "BROKER_NATS_ACCESS_LIST_KEYS="+s.source.public,
			"BROKER_PROJECT_ACCESS_URL="+dispatch.URL,''','''			"BROKER_NATS_LOGIN_DATABASE_URL="+s.loginURL, "BROKER_PROJECT_ACCESS_URL="+dispatch.URL,''')
i=s.index('	near, far := slices.Clone(env), slices.Clone(env)\n')
s=s[:i]+'''	if candidate && name != "lists" {
		s.source = newFollowerSource(t, s.loginURL)
		env = append(env, "BROKER_NATS_ACCESS_LIST_KEYS="+s.source.public)
	}
'''+s[i:]
sub('''	if candidate {
		if _, err := s.source.apply(t.Context()); err != nil {''','''	if s.source != nil {
		if _, err := s.source.apply(t.Context()); err != nil {''')
open(p,'w').write(s)
P
exec bash wipcheck/bigprof.sh "$1" "$2"
