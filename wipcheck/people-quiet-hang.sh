#!/usr/bin/env bash
# people-quiet-hang.sh COUNT: the tester's case of two new copies whose change goes silent, COUNT times; at a hang of 60 s the stacks of both copies and the sessions of the server. On this checkout alone
set -uo pipefail
printf 'QUIET_HEAD %s\n' "$(git rev-parse HEAD)"
git cat-file -e f6c7bb2859f81f891d4209bfe5842c6e2fa7d580 2>/dev/null || git fetch -q --depth=1 origin f6c7bb2859f81f891d4209bfe5842c6e2fa7d580
base64 -d > packages/envoy/cmd/cipherd/tester_v6_live_test.go <<'X'
Ly9nbzpidWlsZCB1bml4CgpwYWNrYWdlIG1haW4KCmltcG9ydCAoCgkiY29udGV4dCIKCSJmbXQi
CgkibmV0L2h0dHAiCgkic2xpY2VzIgoJInN0cmluZ3MiCgkidGVzdGluZyIKCSJ0aW1lIgoKCSJn
aXRodWIuY29tL3NqYXdoYXIvZW52b3kvaW50ZXJuYWwvdGVzdHdhaXQiCikKCmZ1bmMgKHIgKnJv
bGxvdXQpIHRlc3RlclNlc3Npb25zKHQgKnRlc3RpbmcuVCkgewoJdC5IZWxwZXIoKQoJZm9yIGkg
Oj0gcmFuZ2UgNiB7CgkJcCA6PSByLnNlc3Npb24odCwgZm10LlNwcmludGYoInNlc18lZCIsIGkp
KQoJCXRva2VuLCBwYXRoLCBwcm9ibGVtIDo9IHAudG9rZW4odCwgci5icm9rZXJzWzBdKQoJCWlm
IHBhdGggIT0gIm5hdGl2ZSIgfHwgcHJvYmxlbSAhPSAiIiB7CgkJCXQuRmF0YWxmKCJTRVRVUCB0
aGUgdG9rZW4gb2YgJXMgbmFtZXMgJXEgYW5kICVxIiwgcC5uYW1lLCBwYXRoLCBwcm9ibGVtKQoJ
CX0KCQlyLnNlc3Npb25zLCByLnRva2VucyA9IGFwcGVuZChyLnNlc3Npb25zLCBwKSwgYXBwZW5k
KHIudG9rZW5zLCB0b2tlbikKCX0KfQoKZnVuYyBUZXN0VGVzdGVyVHdvTmV3Q29waWVzQXRPbmNl
KHQgKnRlc3RpbmcuVCkgewoJZm9yIF8sIHNpbGVudCA6PSByYW5nZSBbXWJvb2x7ZmFsc2UsIHRy
dWV9IHsKCQl0LlJ1bihmbXQuU3ByaW50Zigic2lsZW50LSV0Iiwgc2lsZW50KSwgZnVuYyh0ICp0
ZXN0aW5nLlQpIHsKCQkJciA6PSBuZXdSb2xsb3V0KHQsIGxvZ2luQ2hhbmdlLCB0cnVlLCAyKQoJ
CQl2YXIgYmVndW4gPC1jaGFuIHN0cnVjdHt9CgkJCWlmIHNpbGVudCB7CgkJCQliZWd1biA9IHIu
cmVhZHMuZ29TaWxlbnRBdChyLmNoYW5nZS5zcWwsIHRydWUpCgkJCX0KCQkJd2FpdHMgOj0gci53
YXRjaFdhaXRzKHQpCgkJCXIuc3RhcnRUaGlyZCh0KQoJCQlmb3VydGggOj0gc3RhcnRCcm9rZXIo
dCwgYnJva2VyT3B0aW9uc3tCaW5hcnk6IHIuYmluYXJ5LCBFbnY6IHNsaWNlcy5Db25jYXQoci5l
bnYsIHIuc2V0dGluZ3MpLCBOb1dhaXRGb3JMaXN0ZW5pbmc6IHRydWV9KQoJCQlyZWFkeSwgc3Bv
a2UgOj0gZmFsc2UsIGZhbHNlCgkJCXIuc2lnbkluV2hpbGUodCwgZnVuYygpIGJvb2wgewoJCQkJ
c2VsZWN0IHsKCQkJCWNhc2UgPC1mb3VydGguRXhpdGVkOgoJCQkJCXQuRmF0YWxmKCJVTk1FVCB0
aGUgZm91cnRoIGNvcHkgZW5kZWQ6XG4lcyIsIGZvdXJ0aC5Mb2coKSkKCQkJCWRlZmF1bHQ6CgkJ
CQl9CgkJCQlpZiByZWZ1c2VkLCByZWFzb25zIDo9IGRlY2lzaW9ucyh0LCBmb3VydGgsICJyZWZ1
c2VkIik7ICFyZWFkeSAmJiByZWZ1c2VkID4gMCB7CgkJCQkJdC5GYXRhbGYoIlVOTUVUIHRoZSBm
b3VydGggY29weSByZWZ1c2VkICV2IGJlZm9yZSBpdCB3YXMgcmVhZHkiLCByZWFzb25zKQoJCQkJ
fQoJCQkJYWRkciwgXywgbGlzdGVucyA6PSBsaXN0ZW5pbmdJbihmb3VydGguTG9nKCkpCgkJCQlo
ZWFsdGh5IDo9IGxpc3RlbnMgJiYgc3RhdHVzT2YodCwgaHR0cC5NZXRob2RHZXQsICJodHRwOi8v
IithZGRyKyIvaGVhbHRoeiIpID09IGh0dHAuU3RhdHVzT0sKCQkJCWlmIGhlYWx0aHkgJiYgIXJl
YWR5ICYmICFyLmNoYW5nZS5tYWRlKHQsIHIud2F0Y2gpIHsKCQkJCQl0LkZhdGFsZigiVU5NRVQg
dGhlIGZvdXJ0aCBjb3B5IGlzIHJlYWR5IGJlZm9yZSB0aGUgY2hhbmdlIikKCQkJCX0KCQkJCXJl
YWR5ID0gcmVhZHkgfHwgaGVhbHRoeQoJCQkJaWYgc2lsZW50ICYmICFzcG9rZSAmJiB0aW1lLlNp
bmNlKHIuYmVnYW4pID4gc2lsZW5jZUxhc3RzIHsKCQkJCQlyLnJlYWRzLnNwZWFrKCkKCQkJCQlz
cG9rZSA9IHRydWUKCQkJCX0KCQkJCWlmIHRpbWUuU2luY2Uoci5iZWdhbikgPiAyKnRpbWUuTWlu
dXRlIHsKCQkJCQl0LkZhdGFsZigiVU5NRVQgdGhpcmQgcmVhZHkgJXQsIGZvdXJ0aCByZWFkeSAl
dCBhZnRlciB0d28gbWludXRlc1xuJXNcbiVzIiwgci53YXMsIHJlYWR5LCByLnRoaXJkLkxvZygp
LCBmb3VydGguTG9nKCkpCgkJCQl9CgkJCQlyZXR1cm4gIShyZWFkeSAmJiByLndhcyAmJiAoIXNp
bGVudCB8fCBzcG9rZSkpCgkJCX0pCgkJCWlmIHNpbGVudCB7CgkJCQl0ZXN0d2FpdC5SZWNlaXZl
KHQsICJ0aGUgY2hhbmdlIHRvIGdvIHNpbGVudCIsIGJlZ3VuKQoJCQl9CgkJCXIuYnJva2VycyA9
IGFwcGVuZChyLmJyb2tlcnMsIGZvdXJ0aCkKCQkJci5yZXF1aXJlQWxsU2VydmUodCkKCQkJci5y
ZXF1aXJlTm9ib2R5S2VwdE91dCh0LCB3YWl0cygpKQoJCQlmb3IgXywgcmVmdXNlZCA6PSByYW5n
ZSByLnJlZnVzZWQgewoJCQkJdC5Mb2dmKCJSRUZVU0VEICVzICV2IiwgcmVmdXNlZC5zZXNzaW9u
LCByZWZ1c2VkLmVycikKCQkJfQoJCQlpZiBnb3QgOj0gY291bnRSb3dzKHQsIHIud2F0Y2gsIGBz
ZWxlY3QgY291bnQoKikgZnJvbSBuYXRzX2xvZ2luX3NjaGVtYV9taWdyYXRpb25zIHdoZXJlIHZl
cnNpb24gPSA5MDAxYCk7IGdvdCAhPSAxIHx8ICFyLmNoYW5nZS5tYWRlKHQsIHIud2F0Y2gpIHsK
CQkJCXQuRXJyb3JmKCJVTk1FVCB0aGUgY2hhbmdlIGlzIHJlY29yZGVkICVkIHRpbWVzLCBtYWRl
ICV0IiwgZ290LCByLmNoYW5nZS5tYWRlKHQsIHIud2F0Y2gpKQoJCQl9CgkJCXQuTG9nZigiU0VF
TiBzaWxlbnQgJXQ6ICVkIHNpZ24taW5zLCAlZCByZWZ1c2VkLCBmb3VyIGNvcGllcyBzZXJ2ZSAl
cyBhZnRlciB0aGUgc3RhcnQiLCBzaWxlbnQsIHIuc2lnbklucywgbGVuKHIucmVmdXNlZCksIHRp
bWUuU2luY2Uoci5iZWdhbikpCgkJfSkKCX0KfQoKZnVuYyBUZXN0VGVzdGVyVGhlT2xkQ29waWVz
RW5kV2hpbGVBTmV3T25lV2FpdHModCAqdGVzdGluZy5UKSB7CglyIDo9IG5ld1JvbGxvdXQodCwg
bG9naW5DaGFuZ2UsIHRydWUsIDIpCglob2xkZXIsIGVyciA6PSBjb25uZWN0VG8odCwgci50YWJs
ZXMpLkJlZ2luKHQuQ29udGV4dCgpKQoJaWYgZXJyICE9IG5pbCB7CgkJdC5GYXRhbChlcnIpCgl9
CglkZWZlciBmdW5jKCkgeyBfID0gaG9sZGVyLlJvbGxiYWNrKGNvbnRleHQuV2l0aG91dENhbmNl
bCh0LkNvbnRleHQoKSkpIH0oKQoJaWYgXywgZXJyIDo9IGhvbGRlci5FeGVjKHQuQ29udGV4dCgp
LCBgbG9jayB0YWJsZSBzZXNzaW9uX3BhdGhfY2hhbmdlcyBpbiBhY2Nlc3Mgc2hhcmUgbW9kZWAp
OyBlcnIgIT0gbmlsIHsKCQl0LkZhdGFsKGVycikKCX0KCXdhaXRzIDo9IHIud2F0Y2hXYWl0cyh0
KQoJci5zdGFydFRoaXJkKHQpCglwZW5kaW5nIDo9IHRpbWUuVGltZXt9CglyLnNpZ25JbldoaWxl
KHQsIGZ1bmMoKSBib29sIHsKCQlhZGRyLCBfLCBsaXN0ZW5zIDo9IGxpc3RlbmluZ0luKHIudGhp
cmQuTG9nKCkpCgkJaWYgcGVuZGluZy5Jc1plcm8oKSAmJiBsaXN0ZW5zICYmIHN0cmluZ3MuQ29u
dGFpbnMoci50aGlyZC5Mb2coKSwgYCJzdGF0ZSI6Im1pZ3JhdGluZyJgKSB7CgkJCWlmIHN0YXR1
cyA6PSBzdGF0dXNPZih0LCBodHRwLk1ldGhvZEdldCwgImh0dHA6Ly8iK2FkZHIrIi9oZWFsdGh6
Iik7IHN0YXR1cyAhPSBodHRwLlN0YXR1c1NlcnZpY2VVbmF2YWlsYWJsZSB7CgkJCQl0LkZhdGFs
ZigiVU5NRVQgL2hlYWx0aHogb2YgdGhlIGNvcHkgdGhhdCB3YWl0cyBhbnN3ZXJzICVkLCB3YW50
IDUwMyIsIHN0YXR1cykKCQkJfQoJCQlwZW5kaW5nID0gdGltZS5Ob3coKQoJCX0KCQlpZiB0aW1l
LlNpbmNlKHIuYmVnYW4pID4gNDAqdGltZS5TZWNvbmQgJiYgcGVuZGluZy5Jc1plcm8oKSB7CgkJ
CXQuRmF0YWxmKCJTRVRVUCB0aGUgdGhpcmQgY29weSBuZXZlciB3YWl0ZWQ6XG4lcyIsIHIudGhp
cmQuTG9nKCkpCgkJfQoJCXJldHVybiBwZW5kaW5nLklzWmVybygpIHx8IHRpbWUuU2luY2UocGVu
ZGluZykgPCAxMip0aW1lLlNlY29uZAoJfSkKCWlmIHIud2FzIHsKCQl0LkZhdGFsKCJVTk1FVCB0
aGUgdGhpcmQgY29weSB3YXMgcmVhZHkgd2hpbGUgdHdvIG90aGVycyBzZXJ2ZWQgYW5kIGl0cyBj
aGFuZ2Ugd2FzIGR1ZSIpCgl9CglyLnJlcXVpcmVOb2JvZHlLZXB0T3V0KHQsIHdhaXRzKCkpCglm
b3IgXywgYnJva2VyIDo9IHJhbmdlIHIuYnJva2VycyB7CgkJc3RvcEJyb2tlcih0LCBicm9rZXIp
Cgl9CglyLmJyb2tlcnMgPSBuaWwKCWVuZGVkIDo9IHRpbWUuTm93KCkKCXIuYXdhaXRIZWFsdGh5
QWxvbmUodCkKCXQuTG9nZigiU0VFTiBoZWFsdGh5ICVzIGFmdGVyIHRoZSBsYXN0IG90aGVyIGNv
cHkgZW5kZWQiLCB0aW1lLlNpbmNlKGVuZGVkKSkKCXIucmVxdWlyZU9wZXJhdG9yV2hpbGUodCwg
ZnVuYygpIGJvb2wgeyByZXR1cm4gdGltZS5TaW5jZShlbmRlZCkgPCAyNSp0aW1lLlNlY29uZCB9
KQoJaWYgZXJyIDo9IGhvbGRlci5Sb2xsYmFjayh0LkNvbnRleHQoKSk7IGVyciAhPSBuaWwgewoJ
CXQuRmF0YWwoZXJyKQoJfQoJci5yZXF1aXJlU2Vzc2lvbnNHZXRJbih0KQoJdC5Mb2dmKCJTRUVO
IHNlc3Npb25zIGdldCBpbiAlcyBhZnRlciB0aGUgbGFzdCBvdGhlciBjb3B5IGVuZGVkIiwgdGlt
ZS5TaW5jZShlbmRlZCkpCn0KCmZ1bmMgVGVzdFRlc3RlclRoZUZpcnN0Um9sbG91dE9mVGhpc1Jl
bGVhc2UodCAqdGVzdGluZy5UKSB7CgliZWZvcmUgOj0gcmVsZWFzZUJlZm9yZSh0KQoJZm9yIF8s
IG93biA6PSByYW5nZSBbXWJvb2x7dHJ1ZSwgZmFsc2V9IHsKCQl0LlJ1bihmbXQuU3ByaW50Zigi
b3duLWRhdGFiYXNlLSV0Iiwgb3duKSwgZnVuYyh0ICp0ZXN0aW5nLlQpIHsKCQkJciA6PSBuZXdS
b2xsb3V0KHQsIGxvZ2luQ2hhbmdlLCBvd24sIDApCgkJCWlmIF8sIGVyciA6PSByLndhdGNoLkV4
ZWModC5Db250ZXh0KCksIGBkcm9wIHRhYmxlIGxvZ2luX2NvcGllczsgZGVsZXRlIGZyb20gbmF0
c19sb2dpbl9zY2hlbWFfbWlncmF0aW9ucyB3aGVyZSB2ZXJzaW9uID0gNGApOyBlcnIgIT0gbmls
IHsKCQkJCXQuRmF0YWxmKCJTRVRVUCAldiIsIGVycikKCQkJfQoJCQloZWFkIDo9IHIuYmluYXJ5
CgkJCXIuYmluYXJ5ID0gYmVmb3JlCgkJCXNlcnZpbmcgOj0gc2xpY2VzLkNsb25lKHIuc2V0dGlu
Z3NbOmxlbihyLnNldHRpbmdzKS0yXSkKCQkJci5zdGFydCh0LCBzZXJ2aW5nLCBzZXJ2aW5nKQoJ
CQlyLnRlc3RlclNlc3Npb25zKHQpCgkJCWlmIG1hZGUgOj0gY291bnRSb3dzKHQsIHIud2F0Y2gs
IGBzZWxlY3QgY291bnQoKikgZnJvbSBuYXRzX2xvZ2luX3NjaGVtYV9taWdyYXRpb25zIHdoZXJl
IHZlcnNpb24gPSA0YCk7IG1hZGUgIT0gMCB8fCByLmNoYW5nZS5tYWRlKHQsIHIud2F0Y2gpIHsK
CQkJCXQuRmF0YWxmKCJTRVRVUCB0aGUgcmVsZWFzZSBiZWZvcmUgbWFkZSB0aGlzIHJlbGVhc2Un
cyB0YWJsZXMiKQoJCQl9CgkJCXIuYmluYXJ5ID0gaGVhZAoJCQlzaWxlbnQgOj0gci5yZWFkcy5n
b1NpbGVudEF0KCJjcmVhdGUgdGFibGUgbG9naW5fY29waWVzIiwgdHJ1ZSkKCQkJc3Bva2UgOj0g
ZmFsc2UKCQkJd2FpdHMgOj0gci53YXRjaFdhaXRzKHQpCgkJCXIuc3RhcnRUaGlyZCh0KQoJCQly
LnNpZ25JbldoaWxlKHQsIGZ1bmMoKSBib29sIHsKCQkJCWlmICFzcG9rZSAmJiB0aW1lLlNpbmNl
KHIuYmVnYW4pID4gc2lsZW5jZUxhc3RzIHsKCQkJCQlyLnJlYWRzLnNwZWFrKCkKCQkJCQlzcG9r
ZSA9IHRydWUKCQkJCX0KCQkJCWlmIHRpbWUuU2luY2Uoci5iZWdhbikgPiAyKnRpbWUuTWludXRl
IHsKCQkJCQl0LkZhdGFsZigiVU5NRVQgdGhlIG5ldyBjb3B5IGlzIG5vdCByZWFkeSBhZnRlciB0
d28gbWludXRlczpcbiVzIiwgci50aGlyZC5Mb2coKSkKCQkJCX0KCQkJCXJldHVybiAhc3Bva2Ug
fHwgIXIud2FzCgkJCX0pCgkJCXRlc3R3YWl0LlJlY2VpdmUodCwgInRoZSBmaXJzdCBjaGFuZ2Ug
dG8gZ28gc2lsZW50Iiwgc2lsZW50KQoJCQlyLnJlcXVpcmVBbGxTZXJ2ZSh0KQoJCQlyLnJlcXVp
cmVOb2JvZHlLZXB0T3V0KHQsIHdhaXRzKCkpCgkJCWlmIGdvdCA6PSBjb3VudFJvd3ModCwgci53
YXRjaCwgYHNlbGVjdCBjb3VudCgqKSBmcm9tIG5hdHNfbG9naW5fc2NoZW1hX21pZ3JhdGlvbnMg
d2hlcmUgdmVyc2lvbiBpbiAoNCwgOTAwMSlgKTsgZ290ICE9IDIgewoJCQkJdC5FcnJvcmYoIlVO
TUVUICVkIG9mIHRoZSB0d28gY2hhbmdlcyBhcmUgcmVjb3JkZWQiLCBnb3QpCgkJCX0KCQkJdC5M
b2dmKCJTRUVOIG93biBkYXRhYmFzZSAldDogJWQgc2lnbi1pbnMsICVkIHJlZnVzZWQsIGFsbCBz
ZXJ2ZSAlcyBhZnRlciB0aGUgc3RhcnQiLCBvd24sIHIuc2lnbklucywgbGVuKHIucmVmdXNlZCks
IHRpbWUuU2luY2Uoci5iZWdhbikpCgkJfSkKCX0KfQoKZnVuYyBUZXN0VGVzdGVyVGhlT2xkQ29w
aWVzRW5kQW5kVGhlRGF0YWJhc2VHb2VzQXdheVdoaWxlQUNoYW5nZUlzRHVlKHQgKnRlc3Rpbmcu
VCkgewoJciA6PSBuZXdSb2xsb3V0KHQsIGxvZ2luQ2hhbmdlLCB0cnVlLCAyKQoJaG9sZGVyLCBl
cnIgOj0gY29ubmVjdFRvKHQsIHIudGFibGVzKS5CZWdpbih0LkNvbnRleHQoKSkKCWlmIGVyciAh
PSBuaWwgewoJCXQuRmF0YWwoZXJyKQoJfQoJZGVmZXIgZnVuYygpIHsgXyA9IGhvbGRlci5Sb2xs
YmFjayhjb250ZXh0LldpdGhvdXRDYW5jZWwodC5Db250ZXh0KCkpKSB9KCkKCWlmIF8sIGVyciA6
PSBob2xkZXIuRXhlYyh0LkNvbnRleHQoKSwgYGxvY2sgdGFibGUgc2Vzc2lvbl9wYXRoX2NoYW5n
ZXMgaW4gYWNjZXNzIHNoYXJlIG1vZGVgKTsgZXJyICE9IG5pbCB7CgkJdC5GYXRhbChlcnIpCgl9
CglyLnN0YXJ0VGhpcmQodCkKCXRlc3R3YWl0LkV2ZW50dWFsbHkodCwgInRoZSB0aGlyZCBjb3B5
IHRvIGtub3cgdGhhdCBhIGNoYW5nZSBpcyBkdWUiLCBmdW5jKCkgYm9vbCB7CgkJXywgXywgbGlz
dGVucyA6PSBsaXN0ZW5pbmdJbihyLnRoaXJkLkxvZygpKQoJCXJldHVybiBsaXN0ZW5zICYmIHN0
cmluZ3MuQ29udGFpbnMoci50aGlyZC5Mb2coKSwgYCJzdGF0ZSI6Im1pZ3JhdGluZyJgKQoJfSkK
CXRlc3R3YWl0LlBhdXNlKDMgKiB0aW1lLlNlY29uZCkKCXIucmVhZHMuZ29TaWxlbnQoKQoJZm9y
IF8sIGJyb2tlciA6PSByYW5nZSByLmJyb2tlcnMgewoJCXN0b3BCcm9rZXIodCwgYnJva2VyKQoJ
fQoJci5icm9rZXJzID0gbmlsCglhd2F5IDo9IHRpbWUuTm93KCkKCWluIDo9IHRpbWUuRHVyYXRp
b24oMCkKCWZvciB0aW1lLlNpbmNlKGF3YXkpIDwgNzUqdGltZS5TZWNvbmQgewoJCWlmIHIudGhp
cmRJc0hlYWx0aHkodCkgJiYgci5jb25uZWN0QWNjb3VudCh0LCBwYXRoT3BlcmF0b3IpID09IG5p
bCB7CgkJCWluID0gdGltZS5TaW5jZShhd2F5KQoJCQlicmVhawoJCX0KCQl0ZXN0d2FpdC5QYXVz
ZSg1MDAgKiB0aW1lLk1pbGxpc2Vjb25kKQoJfQoJaWYgaW4gPT0gMCB7CgkJdC5FcnJvcmYoIlVO
TUVUIG5vIGNvcHkgbGV0IHRoZSBvcGVyYXRvciBpbiBmb3IgJXMgd2hpbGUgdGhlIGRhdGFiYXNl
IHdhcyBhd2F5IGFuZCBubyBvdGhlciBjb3B5IHNlcnZlZDpcbiVzIiwgdGltZS5TaW5jZShhd2F5
KSwgci50aGlyZC5Mb2coKSkKCX0gZWxzZSB7CgkJdC5Mb2dmKCJTRUVOIHRoZSBvcGVyYXRvciBn
b3QgaW4gJXMgYWZ0ZXIgdGhlIGRhdGFiYXNlIHdlbnQgYXdheSIsIGluKQoJfQoJaWYgZXJyIDo9
IGhvbGRlci5Sb2xsYmFjayh0LkNvbnRleHQoKSk7IGVyciAhPSBuaWwgewoJCXQuRmF0YWwoZXJy
KQoJfQoJci5yZWFkcy5zcGVhaygpCgliYWNrIDo9IHRpbWUuTm93KCkKCXRlc3R3YWl0LkV2ZW50
dWFsbHkodCwgInRoZSB0aGlyZCBjb3B5IHRvIGJlIGhlYWx0aHkgb25jZSB0aGUgZGF0YWJhc2Ug
aXMgYmFjayIsIGZ1bmMoKSBib29sIHsKCQlyZXR1cm4gci50aGlyZElzSGVhbHRoeSh0KSAmJiBy
LmNvbm5lY3RBY2NvdW50KHQsIHBhdGhPcGVyYXRvcikgPT0gbmlsCgl9KQoJci5yZXF1aXJlU2Vz
c2lvbnNHZXRJbih0KQoJdC5Mb2dmKCJTRUVOIHRoZSBvcGVyYXRvciBhbmQgYSBzZXNzaW9uIGdl
dCBpbiAlcyBhZnRlciB0aGUgZGF0YWJhc2UgaXMgYmFjayIsIHRpbWUuU2luY2UoYmFjaykpCn0K
X
python3 -I - <<'P'
p='packages/envoy/cmd/cipherd/tester_v6_live_test.go'; s=open(p).read()
a='				if time.Since(r.began) > 2*time.Minute {\n'
assert s.count(a)>=1
s=s.replace(a,'''				if time.Since(r.began) > time.Minute {
					var sessions string
					if err := r.watch.QueryRow(t.Context(), `select string_agg(format('%s %s %s/%s query %ss change %ss start %ss locks[%s]: %s', a.pid, a.state, a.wait_event_type, a.wait_event,
						round(extract(epoch from clock_timestamp()-a.query_start)), round(extract(epoch from clock_timestamp()-a.state_change)), round(extract(epoch from clock_timestamp()-a.backend_start)),
						(select string_agg(l.locktype||' '||l.mode||' '||l.granted||' '||coalesce(l.relation::regclass::text,'')||coalesce(l.objid::text,''), ', ') from pg_locks l where l.pid = a.pid and l.locktype <> 'virtualxid'),
						regexp_replace(left(a.query,160), '\\\\s+', ' ', 'g')), E'\\n') from pg_stat_activity a where a.datname = current_database()`).Scan(&sessions); err != nil {
						t.Logf("HANG %v", err)
					}
					t.Logf("HANG ready third %t fourth %t spoke %t\\n%s\\nHANGEND", r.was, ready, spoke, sessions)
					_ = r.third.Cmd.Process.Signal(syscall.SIGQUIT)
					_ = fourth.Cmd.Process.Signal(syscall.SIGQUIT)
					time.Sleep(3 * time.Second)
				}
'''.replace('\\\\\\\\s','\\\\s')+a.replace('2*time.Minute','time.Minute'),1)
s=s.replace('	"strings"\n','	"strings"\n	"syscall"\n',1)
open(p,'w').write(s)
P
[ -z "${QUIET_WITH_FAULT:-}" ] || git apply "packages/envoy/internal/cipher/sessionpath/testdata/mutants/$QUIET_WITH_FAULT.patch" || exit 1
[ -z "${QUIET_HANG_CUT:-}" ] || python3 -I - <<'P' || exit 1
p='packages/envoy/cmd/cipherd/session_paths_held_live_test.go'; s=open(p).read()
def sub(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
sub('	statements := map[string]string{}\n','	statements, bound := map[string]string{}, ""\n')
sub('			if read := d.take(statements[string(name)]); read != nil {\n','			bound = statements[string(name)]\n			if read := d.take(bound); read != nil {\n')
sub('		d.silencedBy(message, true)\n','''		if message[0] == 'E' && strings.Contains(bound, "pg_advisory_xact_lock") {
			d.mu.Lock()
			ends := d.ends
			d.ends = nil
			d.mu.Unlock()
			if ends != nil {
				time.Sleep(20 * time.Millisecond)
				d.goSilent()
				close(ends.begun)
			}
		}
		d.silencedBy(message, true)
''')
if '	"time"\n' not in s: sub('	"testing"\n','	"testing"\n	"time"\n')
open(p,'w').write(s)
P
gofmt -l packages/envoy/cmd/cipherd
go -C packages/envoy vet -tags testhooks ./cmd/cipherd 2>&1 | grep -v '^#'; printf 'QUIET_VET_hang_EXIT %d\n' "${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count="$1" -failfast -v -timeout 14m -run '^TestTesterTwoNewCopiesAtOnce$/^silent-true$' ./cmd/cipherd >/tmp/hang.log 2>&1; rc=$?
printf 'QUIET_HANG_PASSED %d FAILED %d\n' "$(grep -c '^    --- PASS' /tmp/hang.log)" "$(grep -c '^    --- FAIL' /tmp/hang.log)"
if [ "$rc" != 0 ]; then
  sed -n '/HANG ready/,/HANGEND/p' /tmp/hang.log | cut -c1-900 | sed 's/^/HANGDB /'
  grep -aE '"severity"' /tmp/hang.log | grep -avE '"outcome":"(admitted|accepted)' | cut -c1-500 | tail -60 | sed 's/^/HANGLOG /'
  awk '/^goroutine [0-9]+ /{p=1} /^$/{if(p)print "HANGST"; p=0} p{print "HANGST " $0}' /tmp/hang.log | cut -c1-220 | head -2600
fi
printf 'QUIET_HANG_EXIT %d\n' "$rc"; exit "$rc"
