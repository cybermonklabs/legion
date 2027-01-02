import sys
p=sys.argv[1]; s=open(p).read()
def one(a,b):
    global s
    assert s.count(a)==1,(a,s.count(a)); s=s.replace(a,b)
tests=["TestZRepairs","TestZRestoreForAll","TestZRestoreWithoutTheCommand"]
names=["cipherd_zz_repairs_test","cipherd_zz_restore_test","cipherd_zz_restore_control_test"]
last='    "TestEverySessionGetsItsPathAfterARestore",\n]\n'
one(last,last[:-2]+''.join('    "%s",\n'%t for t in tests)+']\n')
n='            "cipherd_session_repair_test",\n'
one(n+'        ],\n        _SESSION_MOVE_TESTS,',n+''.join('            "%s",\n'%x for x in names)+'        ],\n        _SESSION_MOVE_TESTS,')
f='        "session_without_a_path_live_test.go",\n'
one(f,f+'        "zz_batch_test.go",\n        "zz_full_test.go",\n        "zz_job_cadence_test.go",\n        "zz_job_more_test.go",\n        "zz_job_test.go",\n        "zz_repair_test.go",\n        "zz_stopped_test.go",\n')
i=s.index('name = "cipherd_test"'); e=s.index('\n)\n',i); d='        "//packages/envoy/internal/cipher/answer",\n'; j=s.index(d,i)
want=["internal/catchup","internal/catchup/listentry","internal/catchup/stores","internal/cipher/proof","internal/fanout/fanouttest","internal/fanout/look","internal/fanout/service","internal/fanout/signkey","internal/fanout/state","internal/id","internal/kvpublish","internal/logtest","internal/testport","cipheraddr","cipherclient","clock","nativeclient","natscred","natsversion","topology"]
s=s[:j]+''.join('        "//packages/envoy/%s",\n'%x for x in want if '"//packages/envoy/%s",\n'%x not in s[i:e])+s[j:]
k=s.index('"cipherd_session_move_back_test",\n')
j=s.rindex('        deadline = 60,\n',0,k); s=s[:j]+'        deadline = 3000,\n'+s[j+len('        deadline = 60,\n'):]
k=s.index('"cipherd_session_move_back_test",\n'); q=s.rindex('size = "small"',0,k); s=s[:q]+'size = "enormous"'+s[q+len('size = "small"'):]
k=s.index('_ENVOY_ADMIN = "//packages/envoy/cmd/envoy-admin"'); head,s=s[:k],s[k:]
one('            ":cipherd_test_native",\n','            ":cipherd_test_native",\n            ":cipherd_test_time_unit",\n')
one('                    "command": "cipherd-test-native",\n                },\n','                    "command": "cipherd-test-native",\n                },\n                {\n                    "binaries": [_CIPHERD_TIME_UNIT_BINARY],\n                    "command": "cipherd-test-time-unit",\n                },\n')
s=head+s
open(p,'w').write(s)
