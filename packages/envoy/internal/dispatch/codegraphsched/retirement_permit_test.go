package codegraphsched

import (
	"context"
	"testing"
)

type retirementPermitPorts struct {
	*fakePorts
	timing   string
	rename   func(Source)
	injected bool
}

func (p *retirementPermitPorts) CreateJob(ctx context.Context, request JobRequest, permit func() error) (Job, error) {
	if request.Kind != KindRetire || p.injected || p.timing == "same-path" {
		return p.fakePorts.CreateJob(ctx, request, permit)
	}
	p.injected = true
	return p.fakePorts.CreateJob(ctx, request, func() error {
		if p.timing == "before-permit" {
			p.rename(request.Source)
		}
		if err := permit(); err != nil {
			return err
		}
		if p.timing == "after-permit" {
			p.rename(request.Source)
		}
		return nil
	})
}

func TestRetirementRenameAtWriterPermit(t *testing.T) {
	for _, name := range []string{"before-permit", "after-permit", "same-path"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			const renamed = "github.com/example/renamed"
			ports := &retirementPermitPorts{fakePorts: f.ports, timing: name, rename: func(source Source) {
				source.Repo = renamed
				requireOK(t, f.admin.AddSource(f.ctx, source))
			}}
			f.current = New(f.db, ports, f.clock)
			f.tick()
			jobs := jobsOf(f.ports, KindRetire, engineA)
			if name == "before-permit" {
				if len(jobs) != 0 {
					t.Fatalf("rename before writer permit allowed stale retirement: retireJobs=%d", len(jobs))
				}
				f.tick()
				jobs = jobsOf(f.ports, KindRetire, engineA)
				if len(jobs) != 1 || jobs[0].Source.Repo != renamed {
					t.Fatalf("current storage did not progress after stale permit refusal: %+v", jobs)
				}
				return
			}
			if len(jobs) != 1 || jobs[0].Source.Repo != testRepo {
				t.Fatalf("the committed permit did not authorize the sealed request: %+v", jobs)
			}
			if name == "after-permit" {
				original := jobs[0]
				f.ports.finish(t, original, regionalSuccess())
				f.tick()
				jobs = jobsOf(f.ports, KindRetire, engineA)
				var currentRetired bool
				requireOK(t, f.db.QueryRow(f.ctx, `select retired_at is not null from codegraph_chains where test and chain_id = $1`, original.ChainID).Scan(&currentRetired))
				if currentRetired || len(jobs) != 2 || jobs[1].Source.Repo != renamed {
					t.Fatalf("old retirement was credited to renamed storage: retired=%t jobs=%+v", currentRetired, jobs)
				}
			}
		})
	}
}
