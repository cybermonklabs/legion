package turnon

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Read makes every read of the turn-on read for in through src, keeping each read's error in the
// reading, where Judge fails the check it decides, so one failed read never hides another check.
// It reads the mark stores, envoy_fanout and ENVOY_NOTIFICATIONS by STREAM.INFO, each partition's
// end-reader durable by CONSUMER.INFO for the partition count fan-out's Deployment sets, every
// selector the series checks send, each policy by its display name, each expected owner's
// Deployment, and the marks-on object; only where the object reads absent, a first turn-on, it
// lists envoy_session_marks' mark.* records and envoy_fanout's mark-family keys. It keeps no state
// of an earlier read. Its error is ctx's, where ctx ended before the reads did.
func Read(ctx context.Context, src Sources, in Inputs) (Reading, error) {
	r := Reading{Inputs: in, Series: map[string]SeriesAnswer{}}
	r.Marks = readStream(ctx, src.NATS, marksStream)
	r.Ends = readStream(ctx, src.NATS, endsStream)
	r.Fanout = readStream(ctx, src.NATS, fanoutStream)
	r.Notifications = readStream(ctx, src.NATS, notificationsStream)
	r.FanoutEnv, r.FanoutEnvErr = src.Deployment.FanoutEnv(ctx)
	if partitions, err := partitionsOf(r.FanoutEnv, r.FanoutEnvErr); err == nil {
		for p := range partitions {
			info, err := src.NATS.ConsumerInfo(ctx, endsStream, scan.ReaderDurable(native.EndsBucket, p))
			r.EndReaders = append(r.EndReaders, ConsumerReading{Partition: p, Info: info, Err: err})
		}
	}
	for _, s := range seriesSelectors(in.HubRelease) {
		samples, err := src.Series.Select(ctx, s)
		r.Series[s.String()] = SeriesAnswer{Samples: samples, Err: err}
	}
	r.PolicySelectors = map[string]SeriesAnswer{}
	for _, name := range PolicyNames() {
		policies, err := src.Policies.Policies(ctx, name)
		r.Policies = append(r.Policies, PolicyReading{DisplayName: name, Policies: policies, Err: err})
		for _, p := range policies {
			for _, c := range p.Conditions {
				selectors, err := querySelectors(c.Query)
				if err != nil {
					continue
				}
				for _, s := range selectors {
					query := s.withStack(in.Stack)
					if _, read := r.PolicySelectors[query]; !read {
						samples, err := src.Series.Query(ctx, query)
						r.PolicySelectors[query] = SeriesAnswer{Samples: samples, Err: err}
					}
				}
			}
		}
	}
	for _, owner := range in.Owners.Expected() {
		labels, err := src.Owners.OwnerLabels(ctx, owner)
		r.Owners = append(r.Owners, OwnerReading{Owner: owner, Labels: labels, Err: err})
	}
	r.Object, r.ObjectErr = readObject(ctx, src.MarksObject)
	if r.Object == ObjectAbsent {
		for _, listing := range plantedListings() {
			if listing.Stream == marksStream {
				listing.Keys, listing.Err = src.NATS.ListRecords(ctx, listing.Stream, listing.Filter)
			} else {
				listing.Keys, listing.Err = src.NATS.ListKeys(ctx, listing.Stream, listing.Filter)
			}
			r.Planted = append(r.Planted, listing)
		}
	}
	return r, ctx.Err()
}

func readStream(ctx context.Context, stores StoreReader, stream string) StreamReading {
	info, err := stores.StreamInfo(ctx, stream)
	return StreamReading{Info: info, Err: err}
}

// readObject is the marks-on object's state: absent on a 404, present on a found object, and
// unreadable on every other answer, a setting of none among them, since none names no object a
// turn-on could create.
func readObject(ctx context.Context, reader *marksobject.Reader) (ObjectState, error) {
	state, err := reader.Read(ctx)
	switch {
	case err != nil:
		return ObjectUnreadable, err
	case state == marksobject.Absent:
		return ObjectAbsent, nil
	case state == marksobject.Present:
		return ObjectPresent, nil
	}
	return ObjectUnreadable, fmt.Errorf("the marks-on object's read answered %s", state)
}

// seriesSelectors are the selectors the series checks send on the hub of release.
func seriesSelectors(release string) []Selector {
	job := func(name, job string) Selector { return Selector{Name: name, Labels: map[string]string{jobLabel: job}} }
	fanout, roles := FanoutJob(release), RolesJob(release)
	selectors := []Selector{job("up", fanout)}
	for _, name := range ReplicaSeries() {
		selectors = append(selectors, job(name, fanout))
	}
	for _, name := range PartitionSeries() {
		selectors = append(selectors, job(name, fanout))
	}
	selectors = append(selectors, job("up", roles), job(RolesReadySeries, roles), Selector{Name: RolesLegacySeries})
	for _, listener := range ListenerJobs(release) {
		selectors = append(selectors, job("up", listener), job(ListenerPrivateSeries, listener))
	}
	return selectors
}
