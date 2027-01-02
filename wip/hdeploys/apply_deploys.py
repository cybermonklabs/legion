import pathlib,re,shutil,sys
here=pathlib.Path(__file__).parent; w=pathlib.Path(sys.argv[1]); e=w/'packages/envoy'; d=e/'internal/dispatch'
def sub(path,*pairs):
    text=path.read_text()
    for old,new in pairs:
        if text.count(old)!=1: sys.exit(f'{path}: {text.count(old)} of {old[:80]!r}')
        text=text.replace(old,new)
    path.write_text(text)
(e/'dispatchops/deploys').mkdir(parents=True,exist_ok=True)
shutil.copy(here/'deploys.go',e/'dispatchops/deploys/deploys.go')
shutil.copy(here/'deploy_operations.go',d/'api/delivery/deploy_operations.go')
shutil.copy(here/'deploys_test.go',d/'app/deploys_test.go')
for f in ('get','post'): (d/f'api/delivery/route_api_v2_deploys+{f}.go').unlink()
(d/'app/deploys.go').write_text('''package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

func deploys(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: delivery.DeployOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
''')
r=d/'api/delivery/results_deploys.go'; t=r.read_text()
def cut(start,end):
    global t
    a=t.index(start); b=t.index(end,a); t=t[:a]+t[b:]
cut('type DeployInput struct {','type deploysResponse struct {')
cut('type deploysV2Query struct {','func deployWriterOf(')
cut('func (s *Server) createDeployV2(','func (s *Server) recordDeploy(')
cut('func (s *Server) listDeploysV2(','func (s *Server) deploysIn(')
r.write_text(t)
sub(r,('func (s *Server) recordDeploy(r *http.Request, actor model.Actor, input DeployInput) (model.Deploy, bool, error) {\n\tctx := r.Context()\n',
       'func (s *Server) recordDeploy(ctx context.Context, actor model.Actor, input deploys.DeployInput) (model.Deploy, bool, error) {\n'),
      ('apiform.WarnLoneCR(r.Context(), "url"','apiform.WarnLoneCR(ctx, "url"'),
      ('apiform.WarnLoneCR(r.Context(), "config_fingerprint"','apiform.WarnLoneCR(ctx, "config_fingerprint"'),
      ('\t"github.com/sjawhar/envoy/commitid"\n','\t"github.com/sjawhar/envoy/commitid"\n\t"github.com/sjawhar/envoy/dispatchops/deploys"\n'))
r=d/'api/delivery/deploy_receipts.go'; t=r.read_text()
cut('type applyReceiptInput struct {','type deployKeyQuery struct {')
r.write_text(t)
sub(r,('func receiptOf(input applyReceiptInput)','func receiptOf(input deploys.ApplyReceiptInput)'),
      ('actor model.Actor, input DeployInput,','actor model.Actor, input deploys.DeployInput,'),
      ('\t"github.com/sjawhar/envoy/internal/dispatch/api/apicode"\n','\t"github.com/sjawhar/envoy/dispatchops/deploys"\n\t"github.com/sjawhar/envoy/internal/dispatch/api/apicode"\n'))
sub(d/'app/modules.go',('	{Name: core.ModuleV1Legacy, Build: rowsOf(api.V1LegacyBindings)},\n','	{Name: core.ModuleV1Legacy, Build: rowsOf(api.V1LegacyBindings)},\n	{Name: "deploys", Build: deploys, Served: []string{"GET /deploys", "POST /deploys"}},\n'))
sub(d/'app/humadoc/sets.go',('import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"\n','import (\n	"github.com/sjawhar/envoy/dispatchops/deploys"\n	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"\n)\n'),
    ('func Sets() []*routing.Set { return nil }','func Sets() []*routing.Set { return []*routing.Set{deploys.Operations} }'))
sub(d/'api/AGENTS.md',('`api/delivery/route_api_v2_deploys+post.go`','`packages/envoy/dispatchops/deploys/deploys.go`'))
sub(d/'api/testdata/issue_key_census_inputs.txt',('packages/envoy/dispatchwire/documents\n','packages/envoy/dispatchops/deploys\npackages/envoy/dispatchwire/documents\n'))
c=d/'api/testdata/issue_key_census/deploys.txt'; c.write_text(c.read_text().replace('delivery.DeployInput','deploys.DeployInput'))
sub(w/'.dispatch/architecture/dispatch-deploys.md',('  dispatch-lib: build\n','  dispatch-lib: build\n  dispatch-model: build\n'),('paths:\n','paths:\n  - packages/envoy/dispatchops/deploys\n'))
