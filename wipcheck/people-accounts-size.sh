#!/usr/bin/env bash
# people-accounts-size.sh: the size of the first file with the step session, for the inputs of the step's golden, and what the verifier says of it.
# It takes away the package's other tests in this copy, since they still name the step that went.
cd packages/envoy || exit 1
go build ./natslayout/... ./infra/core || exit 1
cd infra/core && find . -maxdepth 1 -name '*_test.go' ! -name default_render_test.go ! -name export_test.go -delete && cd ../..
cat > infra/core/zz_size_test.go <<'G'
package core_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/verify"
)

const (
	calloutIssuer = "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G"
	calloutXKey   = "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL"
)

func authService() core.User {
	return core.User{Name: "example-auth", NKey: "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN",
		Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}, HasSeed: true}
}

func TestSize(t *testing.T) {
	header := []string{"Rendered by envoy-infra from hub-shaped placeholder inputs.", "Public keys only."}
	flat := defaultRenderInput(t)
	text, err := flat.Render(header)
	require.NoError(t, err)
	fmt.Println("SIZE without a step:", len(text))
	require.NoError(t, os.WriteFile("/tmp/flat.conf", []byte(text), 0o644))
	a := defaultRenderInput(t)
	a.Layout, a.EdgeMachines = natslayout.StepSession, []string{"example-edge"}
	in, err := natslayout.TopologyInputs(a.EdgeMachines)
	require.NoError(t, err)
	l, err := natslayout.Declared(natslayout.StepSession, in)
	require.NoError(t, err)
	text, err = core.UnverifiedRender(a, header, l)
	require.NoError(t, err)
	fmt.Println("SIZE with the step session:", len(text))
	require.NoError(t, os.WriteFile("/tmp/session.conf", []byte(text), 0o644))
	for _, r := range verify.Check(verify.InputFor(l, nil)) {
		fmt.Println("REFUSAL", r)
	}
	_, err = a.Render(header)
	fmt.Println("RENDER", err)
	size := func(name string, change func(*core.Authorization)) {
		for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepSession} {
			g := defaultRenderInput(t)
			g.Layout = step
			if step != natslayout.StepNone {
				g.EdgeMachines = []string{"example-edge"}
			}
			render := func() int {
				if step == natslayout.StepNone {
					text, err := g.Render(header)
					require.NoError(t, err)
					return len(text)
				}
				in, err := natslayout.TopologyInputs(g.EdgeMachines)
				require.NoError(t, err)
				l, err := natslayout.Declared(step, in)
				require.NoError(t, err)
				text, err := core.UnverifiedRender(g, header, l)
				require.NoError(t, err)
				return len(text)
			}
			before := render()
			change(&g)
			after := render()
			fmt.Printf("GROWTH %s, step %q: %d to %d, %d bytes more\n", name, step, before, after, after-before)
		}
	}
	user := func(name, nkey string, p core.Permissions) core.User {
		return core.User{Name: name, NKey: nkey, Publish: &p.Publish, Subscribe: &p.Subscribe, HasSeed: true}
	}
	size("one more project, its daemon signs in at the login service", func(*core.Authorization) {})
	size("one more project, its daemon is a user of the file", func(g *core.Authorization) {
		g.Users = append(g.Users, user("example-daemon-2", "UCKA5BQ7T62SA4THAXWQYT3TKRWD6SGKDXMPYZR2D7EQBYBTWA4RPYVW", core.DaemonPermissions()))
	})
	size("one more edge machine, its listener signs in at the login service", func(g *core.Authorization) {
		if g.Layout != natslayout.StepNone {
			g.EdgeMachines = append(g.EdgeMachines, "example-edge-2")
		}
	})
	size("one more edge machine, its listener is a user of the file", func(g *core.Authorization) {
		if g.Layout != natslayout.StepNone {
			g.EdgeMachines = append(g.EdgeMachines, "example-edge-2")
		}
		edge, err := core.EdgePermissions("example-edge-2", []string{"PRIV"})
		require.NoError(t, err)
		g.Users = append(g.Users, user("example-edge-2", "UCKA5BQ7T62SA4THAXWQYT3TKRWD6SGKDXMPYZR2D7EQBYBTWA4RPYVW", edge))
	})
}
G
go test -tags testhooks -count=1 -v -run TestSize ./infra/core; status=$?
diff <(cat /tmp/flat.conf) infra/core/testdata/default-render-main.golden > /tmp/flat.diff; echo "flat against main's golden: $(grep -c '^[<>]' /tmp/flat.diff) lines differ"
python3 - <<'P'
import difflib,re
a=open('infra/core/testdata/default-render-main.golden').read().split('\n'); b=open('/tmp/flat.conf').read().split('\n')
for l in difflib.unified_diff(a,b,'golden','flat',lineterm='',n=0):
    print('DIFF', l[:120])
for x,y in zip(a,b):
    if x!=y:
        w=re.findall(r'"[^"]*"',x); v=re.findall(r'"[^"]*"',y)
        print('LINE', x[:60].strip(), '| only golden', [s for s in w if s not in v][:12], '| only flat', [s for s in v if s not in w][:12])
P
echo "BEGIN FILE"; cat /tmp/session.conf; echo "END FILE"
exit $status
