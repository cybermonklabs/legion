package skewpostgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	noPassword      = "not read: no database password in the private copy of the env file"
	sampleStatement = "select datname, numbackends, xact_commit, tup_inserted, tup_returned from pg_stat_database where datname is not null order by datname"
	sampleHeader    = "datname\tnumbackends\txact_commit\ttup_inserted\ttup_returned\n"
)

func (w world) remove(ctx context.Context, o removeOptions, out *messages) int {
	ctx = context.WithoutCancel(ctx)
	if !w.namedDocker(ctx, out) {
		return 2
	}
	if verified(o.private, o.name) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			w.finalEvidence(ctx, o, out)
		}()
		timer := time.NewTimer(w.limits.finalHard)
		select {
		case <-done:
		case <-timer.C:
			out.say("the final evidence of %s took more than %s; removing it without it", o.name, seconds(w.limits.finalHard))
		}
		timer.Stop()
	}
	switch _, err := w.removeContainer(ctx, o.name); {
	case errors.Is(err, errNoContainer):
		out.say("no container %s to remove", o.name)
		return 0
	case err != nil:
		out.say("could not remove %s: %s", o.name, dockerReason(err, out.password()))
		return 1
	}
	gone, said := w.gone(ctx, o.name, out.password())
	out.say("%s", said)
	if !gone {
		return 1
	}
	return 0
}

func (w world) finalEvidence(ctx context.Context, o removeOptions, out *messages) {
	begin := time.Now()
	end := begin.Add(w.limits.final)
	noTime := "not read: no time left of the " + seconds(w.limits.final) + " removal budget"
	password, usable := privatePassword(o.private)
	if usable {
		out.keep(password)
	}
	missing, address := noPassword, ""
	if usable {
		missing = noTime
		if limit, ok := w.budget(end, w.limits.address); ok {
			found, err := call(ctx, limit, func(ctx context.Context) (string, error) { return w.docker.bridgeAddress(ctx, o.name) })
			if err != nil {
				missing = "cannot read the address of " + o.name + " on the Docker network bridge: " + dockerReason(err, password)
			} else {
				address = found
			}
		}
	}
	read := func(most time.Duration, do func(time.Duration) string) string {
		if address == "" {
			return unknown(missing)
		}
		limit, ok := w.budget(end, most)
		if !ok {
			return unknown(noTime)
		}
		return do(limit)
	}
	kernel := func(path string) func(time.Duration) string {
		return func(limit time.Duration) string {
			return w.value(ctx, limit, address, password, kernelRead(path))
		}
	}
	peak := read(w.limits.peak, kernel("/sys/fs/cgroup/memory.peak"))
	events := read(w.limits.events, kernel("/sys/fs/cgroup/memory.events"))
	sample := read(w.limits.final, func(limit time.Duration) string {
		return w.sample(ctx, limit, o.evidence, address, password, out)
	})
	elapsed := strconv.FormatInt(time.Since(begin).Milliseconds(), 10)
	content := "memory.peak=" + oneLine(peak) + "\nmemory.events=" + oneLine(events) +
		"\npg_stat_database=" + oneLine(sample) + "\nfinal_reads_ms=" + elapsed + "\n"
	if err := writeEvidence(o.evidence, "postgres-final.txt", content, password); err != nil {
		out.say("could not write the evidence postgres-final.txt: %v", err)
	}
}

func (w world) sample(ctx context.Context, limit time.Duration, evidence, address, password string, out *messages) string {
	rows, err := w.query(ctx, limit, address, password, sampleStatement)
	if err != nil {
		return unknown(queryReason(err, password))
	}
	if len(rows) == 0 {
		return unknown("pg_stat_database returned no rows")
	}
	var b strings.Builder
	b.WriteString("sample_utc\t" + time.Now().UTC().Format("2006-01-02T15:04:05Z") + "\n" + sampleHeader)
	for _, row := range rows {
		b.WriteString(strings.Join(row, "\t") + "\n")
	}
	if err := writeEvidence(evidence, "pg-stat-final.tsv", b.String(), password); err != nil {
		out.say("could not write the evidence pg-stat-final.tsv: %v", err)
		return unknown("could not write pg-stat-final.tsv")
	}
	return fmt.Sprintf("%d rows in pg-stat-final.tsv", len(rows))
}
