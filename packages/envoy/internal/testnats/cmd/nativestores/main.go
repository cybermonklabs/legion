// Command nativestores makes what Envoy's native mail needs on the servers of a local run and what no released program makes
// yet: the mailboxes, the records of moves, the log's subjects for lists, refused messages and notices, the role service's stores and, while no fan-out
// runs, fan-out's places. A run that uses it does not show that a deployment has any of them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	copies    = 3
	lossValue = "0123456789abcdef0123456789abcdef"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "nativestores: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("nativestores", flag.ContinueOnError)
	servers := flags.String("servers", "", "the run's own NATS servers, comma-separated")
	seedFile := flags.String("seed-file", "", "the seed of a user that may do everything")
	private := flags.String("private", "", "with open: the private projects, comma-separated")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *servers == "" || *seedFile == "" || flags.NArg() != 1 {
		return errors.New("usage: nativestores -servers <urls> -seed-file <file> [-private <projects>] await | stores | log | open | places | placed")
	}
	option, err := nats.NkeyOptionFromSeed(*seedFile)
	if err != nil {
		return err
	}
	conn, err := nats.Connect(*servers, option, nats.Name("nativestores"))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(20 * time.Second))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	switch step := flags.Arg(0); step {
	case "await":
		return awaitServers(ctx, js)
	case "stores":
		return makeStores(js)
	case "log":
		return widenLog(ctx, js)
	case "open":
		return open(ctx, conn, strings.Split(*servers, ","), *seedFile, *private)
	case "places":
		return places(ctx, conn, js)
	case "placed":
		return awaitPlaces(ctx, js)
	default:
		return fmt.Errorf("no step %q", step)
	}
}

func awaitServers(ctx context.Context, js nats.JetStreamContext) error {
	const trial = "NATIVESTORES_TRIAL"
	for {
		_, err := js.AddStream(&nats.StreamConfig{Name: trial, Subjects: []string{"nativestores.trial"}, Storage: nats.FileStorage, Replicas: copies})
		if err == nil {
			err = js.DeleteStream(trial)
		}
		if err == nil {
			fmt.Printf("the servers hold a stream in %d copies\n", copies)
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the servers took no stream in %d copies: %w", copies, err)
		case <-time.After(time.Second):
		}
	}
}

func makeStores(js nats.JetStreamContext) error {
	mailboxes := fanouttest.MailboxStream(1<<30, id.New())
	mailboxes.Subjects = []string{native.SessionMailboxPrefix + ">", native.MailboxFencePrefix + ">"}
	wanted := []nats.StreamConfig{mailboxes, {
		Name: "KV_" + native.TransfersBucket, Subjects: []string{"$KV." + native.TransfersBucket + ".>"}, MaxMsgsPerSubject: 1,
	}}
	for name, config := range rolestoretest.Configs() {
		if name != bus.Stream {
			wanted = append(wanted, config)
		}
	}
	slices.SortFunc(wanted, func(a, b nats.StreamConfig) int { return strings.Compare(a.Name, b.Name) })
	for _, config := range wanted {
		switch _, err := js.StreamInfo(config.Name); {
		case err == nil:
			fmt.Printf("%s stands already\n", config.Name)
			continue
		case !errors.Is(err, nats.ErrStreamNotFound):
			return fmt.Errorf("read %s: %w", config.Name, err)
		}
		config.Replicas = copies
		config.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
		if _, err := js.AddStream(&config); err != nil {
			return fmt.Errorf("make %s: %w", config.Name, err)
		}
		fmt.Printf("%s made by hand\n", config.Name)
	}
	return nil
}

func widenLog(ctx context.Context, js nats.JetStreamContext) error {
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		return fmt.Errorf("read the log that the listener made: %w", err)
	}
	fmt.Printf("the listener's log has %d copies and the identity %q\n", info.Config.Replicas, info.Config.Metadata[bus.StreamIDMetadataKey])
	config := info.Config
	for _, lane := range []string{native.SessionListPrefix + "*", native.DeadLetterPrefix + "*.*", native.NoticePrefix + ">"} {
		if slices.ContainsFunc(config.Subjects, func(held string) bool { return bus.SubjectContains(held, lane) }) {
			fmt.Printf("the log takes %s already\n", lane)
			continue
		}
		config.Subjects = append(slices.DeleteFunc(slices.Clone(config.Subjects), func(held string) bool { return bus.SubjectContains(lane, held) }), lane)
		fmt.Printf("the log takes %s, by hand\n", lane)
	}
	config.DenyDelete, config.DenyPurge = true, true
	config.Replicas = copies
	if _, err := js.UpdateStream(&config); err != nil {
		return fmt.Errorf("give the log its further subjects: %w", err)
	}
	for {
		info, err = js.StreamInfo(bus.Stream)
		if err == nil && info.Cluster != nil && info.Cluster.Leader != "" && len(info.Cluster.Replicas) == copies-1 &&
			!slices.ContainsFunc(info.Cluster.Replicas, func(p *nats.PeerInfo) bool { return !p.Current || p.Offline }) {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the log did not reach %d copies: %w", copies, errors.Join(err, ctx.Err()))
		case <-time.After(500 * time.Millisecond):
		}
	}
	fmt.Printf("the log has %d copies\n", copies)
	return nil
}

func open(ctx context.Context, conn *nats.Conn, servers []string, seedFile, private string) error {
	for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		value, err := roles.EncodeGroup(key, roles.Group{Side: roles.GroupService, Number: 1})
		if err != nil {
			return err
		}
		for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
			if _, err := kvpublish.Put(ctx, conn, "$KV."+bucket+"."+key, value); err != nil {
				return fmt.Errorf("give the role group %s to the role service in %s: %w", key, bucket, err)
			}
		}
	}
	seed, err := os.ReadFile(seedFile)
	if err != nil {
		return err
	}
	writer, err := bus.ConnectPrivateProjects(servers, bus.WithName("nativestores-private-projects"), bus.WithEnvironment(testnats.SeedOnly(strings.TrimSpace(string(seed)))))
	if err != nil {
		return err
	}
	defer writer.Close()
	if !writer.AwaitConnected(ctx) {
		return errors.New("the private projects' writer did not reach the servers")
	}
	listed := map[string]bus.ProjectPrivacy{}
	for project := range strings.SplitSeq(private, ",") {
		if project != "" {
			listed[project] = bus.ProjectPrivacy{Explained: true, Newest: 1, NewestState: "committed"}
		}
	}
	if _, err := writer.Sync(ctx, func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) { return listed, nil }); err != nil {
		return fmt.Errorf("write the list of private projects: %w", err)
	}
	fmt.Printf("both role groups are with the role service, and the list of private projects holds %d\n", len(listed))
	return nil
}

func places(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) error {
	ids := map[string]string{}
	for _, stream := range []string{bus.Stream, native.MailboxStream} {
		info, err := js.StreamInfo(stream)
		if err != nil {
			return fmt.Errorf("read %s: %w", stream, err)
		}
		if ids[stream] = info.Config.Metadata[bus.StreamIDMetadataKey]; ids[stream] == "" {
			return fmt.Errorf("%s has no identity", stream)
		}
	}
	put := func(key string, keyErr error, encode func() ([]byte, error)) error {
		if keyErr != nil {
			return keyErr
		}
		value, err := encode()
		if err != nil {
			return err
		}
		_, err = kvpublish.Put(ctx, conn, "$KV."+native.FanoutBucket+"."+key, value)
		return err
	}
	for store, stream := range map[string]string{native.FanoutLossStoreLog: bus.Stream, native.FanoutLossStoreMailboxes: native.MailboxStream} {
		key, err := native.FanoutLossKey(store)
		if err := put(key, err, native.FanoutLoss{Value: lossValue, At: 1, StreamID: ids[stream]}.Encode); err != nil {
			return fmt.Errorf("write the loss value of %s: %w", stream, err)
		}
	}
	logName, mailboxName := ids[bus.Stream]+"."+lossValue, ids[native.MailboxStream]+"."+lossValue
	place := native.FanoutPlace{LogID: logName, Began: &native.FanoutBegan{LogID: logName}, MailboxID: mailboxName}
	for slice := range native.FanoutSlices {
		key, err := native.FanoutPlaceKey(slice)
		if err := put(key, err, place.Encode); err != nil {
			return fmt.Errorf("write fan-out's place %d: %w", slice, err)
		}
	}
	fmt.Printf("fan-out's %d places stand by hand, as no fan-out runs\n", native.FanoutSlices)
	return nil
}

func awaitPlaces(ctx context.Context, js nats.JetStreamContext) error {
	for slice := range native.FanoutSlices {
		key, err := native.FanoutPlaceKey(slice)
		if err != nil {
			return err
		}
		for {
			_, err := js.GetLastMsg("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key)
			if err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("fan-out stored no %s: %w", key, err)
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	fmt.Printf("fan-out has stored the places of its %d slices\n", native.FanoutSlices)
	return nil
}
