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
}
G
go test -tags testhooks -count=1 -run TestSize ./infra/core; status=$?
diff <(cat /tmp/flat.conf) infra/core/testdata/default-render-main.golden > /tmp/flat.diff; echo "flat against main's golden: $(grep -c '^[<>]' /tmp/flat.diff) lines differ"
echo "BEGIN FILE"; cat /tmp/session.conf; echo "END FILE"
exit $status
