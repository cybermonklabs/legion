import json, hashlib, hmac
def go(v): return json.dumps(v, separators=(",", ":")).replace("<", "\\u003c").replace(">", "\\u003e").replace("&", "\\u0026").encode()
h = lambda v: hashlib.sha256(go(v)).hexdigest()[:32]
rights = {"nats": {"pub": {"allow": sorted(["b.>", "a.*"])}, "sub": {"allow": ["c"], "deny": ["$SYS.>"]},
  "resp": {"max": 1, "ttl": 60 * 10**9}, "subs": -1, "data": -1, "payload": -1, "allowed_connection_types": ["STANDARD"]}}
key = bytes(range(32))
label = lambda kind, i: "envoy-%s:%s" % (kind, hmac.new(key, (kind + "\0" + i).encode(), hashlib.sha256).hexdigest()[:32])
assert label("person", "Ada.Example@example.com") == "envoy-person:194296d4135f8c2089d1a7c26563a026"
print(label("rights", h(rights))); print(h(sorted(["envoy-token:2", "envoy-person:1"])))
