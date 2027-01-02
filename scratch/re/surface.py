import os,sys
sys.argv,base=[sys.argv[0]],sys.argv[1]
R=os.environ["TMPDIR"]+"/re/"
exec(open(R+"m/mk.py").read())
b="packages/envoy/cmd/dispatch/BUILD.bazel"
s=show(base,b).decode()
a='            name = "dispatch_settings_readers_test",'; assert s.count(a)==1
k=s.index("] + [",s.index(a)); head,s=s[:k],s[k:]; a=""
s=head+('''    dict(
        cases = ["TestSurfaceEditorCode", "TestTheServerGivesItsCodecToDocumentsAndTheAPI", "TestOffIsTheGoCode", "TestOnWithoutTheEditorsCodeRefusesToStart", "TestTheInstancesFitBesideGosMemoryLimit"],
        rule = dict(
            name = "dispatch_editor_surface_test",
            size = "medium",
            timeout = "moderate",
            of = "dispatch_openapi_document_test",
            data = [
                ":dispatch_editor",
                ":dispatch_test_plain",
            ],
            deadline = 250,
            env = {"ENVOY_TEST_BINARIES": json.encode([{
                "binaries": [
                    _PLAIN_BINARY["binaries"][0],
                    {"flags": [], "path": "$(rlocationpath :dispatch_editor)"},
                ],
                "command": "envoy-dispatch",
            }])},
            services = ["postgres"],
            shared = True,
        ),
    ),
''')+s
t=tree(base,{b:s.encode(),"packages/envoy/cmd/dispatch/editor_surface_test.go":open(R+"surface_test.go","rb").read()})
print(commit(t,[base],"scratch: the built server with the editor's code on (INFRA-8402)"))
