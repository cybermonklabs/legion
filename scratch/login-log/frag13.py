p="packages/envoy/.changes/unreleased/INFRA-9351-Added-20270102-031000.yaml"
o="It says who asked, whether the connection was let in or why not, the NATS account, a hash of the connection's rights and one of its labels, both by a key that the login's database holds, the session's path, and how long the login can last."
n="It says what kind of credential asked, and whether the connection was let in or why not. Of a connection that was let in it also has the name and the user, the NATS account, a hash of its rights and one of its labels, both by a key that the login's database holds, the session's path, and how long the login can last. A refused one has no name in it."
for r in ("w-log/","login-log/fix3tree/"):
    s=open(r+p).read(); assert s.count(o)==1,r; open(r+p,"w").write(s.replace(o,n))
