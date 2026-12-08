package main

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// noTestServices is the tag bazel/go/defs.bzl gives a go_test whose selected tests need no running
// server (NO_TEST_SERVICES there): it names no services, and each server URL is empty in its env.
// The inventory puts such a member in the no-service class (rule 8 of bazel/services-inventory.sh).
const noTestServices = "no-test-services"

// missingServiceMarks are the words of the repository's skips of a test that finds no service: the
// variables that give a test its server's URL (bazel/go/defs.bzl's services, and the two NATS URLs
// a test once read from the job), which daemon testdb's SkipMessage ("LEGION_TEST_PG_DSN is unset,
// so there is no Postgres to test against…"), Dispatch's and the broker's storetest ("<variable>
// must be set to run Postgres-backed … tests") and testdb's own rows name, and the words of those
// messages. Envoy testdb and SkipOutsideCI fail on GitHub Actions rather than skip, which a failed
// case already refuses.
var missingServiceMarks = []string{
	"LEGION_TEST_PG_DSN", "DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL", "DISPATCH_PG_STAT_DATABASE_URL",
	"LEGION_TEST_NATS_URL", "LEGION_TEST_NATS_MONITOR_URL",
	"no Postgres to test against", "Postgres-backed",
}

// missingServiceMark is the first mark of missingServiceMarks a skip's reason holds, "" for none.
func missingServiceMark(reason string) string {
	for _, mark := range missingServiceMarks {
		if strings.Contains(reason, mark) {
			return mark
		}
	}
	return ""
}

// checkNoService answers what refuses a result of a no-service member as evidence that its tests
// need no service, and marks the result as such evidence when nothing does. A result counts only
// where the BEP shows the tag, so bazel/go/defs.bzl gave every server URL of the action's env
// empty. The tag says nothing of the job, so the result counts only from a job whose workflow (as
// --workflows holds it) declares no services and whose jobs API shows no Initialize containers
// step: no service container was declared or started on the job's GitHub surface. That shows
// nothing of a server a script of the job might start, and the record claims no more. The result
// must have passed, and its test.xml must show a case that ran, none that failed, and none that
// skipped for want of a service: a test that finds no database or NATS skips or fails, so either
// would let a target that opens a database pass as one that needs none. A skip for another reason
// (a platform or a tool the runner lacks) stays, named in the record. A result from a run before
// the tag is no evidence either way. A result that started a server, wrapped or by any line of its
// services-start.jsonl (an embedded NATS server's, a process it started itself, or a preparation),
// contradicts the class: it has no start at all.
func checkNoService(meas *measurement, where string) []string {
	if meas.moved {
		return []string{where + " is in the no-service class, and it ran wrapped in a service_test that starts servers for it"}
	}
	if meas.res.Log != "" {
		s, found, err := readTiming(filepath.Join(meas.art.Dir, "testlogs", outputsDir(meas.res.Log), "services-start.jsonl"))
		if err != nil {
			return []string{fmt.Sprintf("%s: %v", where, err)}
		}
		if found && len(s.Lines) > 0 {
			parts := slices.SortedFunc(maps.Keys(s.First), func(x, y string) int { return cmp.Compare(s.First[x], s.First[y]) })
			for i, part := range parts {
				parts[i] = fmt.Sprintf("%s at line %d", part, s.First[part])
			}
			return []string{fmt.Sprintf("%s is in the no-service class, and its services-start.jsonl holds a server's start (%s): its tests started a server", where, strings.Join(parts, ", "))}
		}
	}
	if !meas.tagged {
		return nil
	}
	ran := fmt.Sprintf("%s ran tagged %s, with every server URL empty in its env,", where, noTestServices)
	if meas.res.Status != "PASSED" {
		return []string{fmt.Sprintf("%s and its result is %s: a target that needs no service passes without one", ran, meas.res.Status)}
	}
	if meas.res.XML == "" {
		return []string{ran + " and its BEP TestResult names no test.xml, so no case of it is shown to have run"}
	}
	c, err := readCases(filepath.Join(meas.art.Dir, "testlogs", meas.res.XML))
	if err != nil {
		return []string{fmt.Sprintf("%s and its test.xml cannot be read: %v", ran, err)}
	}
	var problems []string
	if len(c.Failed) > 0 {
		problems = append(problems, fmt.Sprintf("%s and its test.xml shows %s failed", ran, strings.Join(slices.Sorted(maps.Keys(c.Failed)), ", ")))
	}
	meas.unrelatedSkips = nil
	for _, name := range slices.Sorted(maps.Keys(c.Skipped)) {
		// The mark alone is named, never the reason: a skip's text may hold a server's URL.
		if mark := missingServiceMark(c.Skipped[name]); mark != "" {
			problems = append(problems, fmt.Sprintf("%s and its test.xml shows %s skipped, its reason naming %s: a test that finds no database or NATS skips, so that skip cannot show that the target needs no service", ran, name, mark))
		} else {
			meas.unrelatedSkips = append(meas.unrelatedSkips, name)
		}
	}
	if len(c.Ran) == 0 {
		problems = append(problems, ran+" and its test.xml shows no case that ran")
	}
	if len(problems) > 0 {
		return problems
	}
	// A job that declared or started service containers may have given the action a server by a
	// URL the tag does not empty, and an artifact that maps to no job or no workflow job shows no
	// job at all: neither result is refused, and neither shows that the target needs no service.
	if job, wf := meas.art.Job, meas.art.Workflow; job != nil && wf != nil && len(wf.Services) == 0 && !job.startedContainers() {
		meas.noService = true
	} else {
		meas.serviceJob = true
	}
	return nil
}

// decideNoService needs two results in each configuration selected with no-test-services.
// Historical untagged configurations remain diagnostic, not additional proof requirements.
// This result minimum is separate from the owned-start round minimum; no bar applies.
func decideNoService(d decision, actions []*action) decision {
	var short, unrelated []string
	measured := false
	for _, a := range actions {
		if a.Key.Label != d.Member.Label {
			continue
		}
		if len(a.Configs) == 0 {
			d.Status, d.Reason = "not measured", "no executed result in the runs read"+a.Key.suffix()
			return d
		}
		for _, c := range a.Configs {
			if !c.NoServiceRequired {
				continue
			}
			measured = true
			n, inServiceJobs := 0, 0
			for _, meas := range c.Results {
				if meas.serviceJob {
					inServiceJobs++
				}
				if meas.noService {
					n++
					for _, name := range meas.unrelatedSkips {
						addOnce(&unrelated, name)
					}
				}
			}
			if n < minNoServiceResults {
				line := fmt.Sprintf("%s%s has %s that ran tagged %s in a job with no service container on its GitHub surface and passed with a case run and no missing-service skip, of %d executed", c.Config, a.Key.suffix(), plural(n, "result"), noTestServices, len(c.Results))
				if inServiceJobs > 0 {
					line += fmt.Sprintf(" (%d more did so in a job whose workflow declares services or whose jobs API shows an %s step, or in no job the workflows and the jobs API name)", inServiceJobs, containersStep)
				}
				short = append(short, line)
			}
		}
	}
	switch {
	case !measured:
		d.Status, d.Reason = "not measured", "0 results that ran tagged "+noTestServices+": no selected configuration carries the tag"
	case len(short) > 0:
		d.Status, d.Reason = "not measured", strings.Join(short, "; ")
	default:
		d.Status = "needs no service"
		d.Reason = "tagged " + noTestServices + ", which empties every server URL in its env; in each configuration its tests passed in a job whose workflow declares no services and whose jobs API shows no " + containersStep + " step (no service container was declared or started on its GitHub surface; a server a job script starts is not read), with a case run, none failed, none skipped for want of a service and no line in its services-start.jsonl: it has no start to measure"
		if len(unrelated) > 0 {
			slices.Sort(unrelated)
			d.Reason += "; skipped for a reason that names no service: " + strings.Join(unrelated, ", ")
		}
	}
	return d
}
