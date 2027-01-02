// Command nativestores does on the servers of a local run what an operator does by hand on a deployment's, or what no released
// program does yet. A run that uses it does not show that a deployment has any of it. Each step prints what it made by hand.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const copies = 3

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
	mailboxes := flags.String("mailboxes", "", "with stores: the file that declares the mailboxes")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *servers == "" || *seedFile == "" || flags.NArg() != 1 {
		return errors.New("usage: nativestores -servers <urls> -seed-file <file> [-mailboxes <file>] await | stores | log | roles-to-listener | roles-to-service | placed")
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
		return makeStores(js, *mailboxes)
	case "log":
		return widenLog(ctx, js)
	case "roles-to-listener":
		return giveRoles(js, roles.GroupListener)
	case "roles-to-service":
		return giveRoles(js, roles.GroupService)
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

func makeStores(js nats.JetStreamContext, declared string) error {
	raw, err := os.ReadFile(declared)
	if err != nil {
		return fmt.Errorf("read the declared mailboxes: %w", err)
	}
	var row struct {
		Config nats.StreamConfig `json:"config"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return fmt.Errorf("read the declared mailboxes of %s: %w", declared, err)
	}
	mailboxes := row.Config
	if mailboxes.Name != native.MailboxStream || mailboxes.RePublish == nil {
		return fmt.Errorf("%s declares %q, or no live copies", declared, mailboxes.Name)
	}
	mailboxes.MaxBytes = 1 << 30
	// The role service's own store takes the mailboxes of roles, and two stores cannot take one subject.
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
		metadata := map[string]string{bus.StreamIDMetadataKey: id.New()}
		maps.Copy(metadata, config.Metadata)
		config.Metadata = metadata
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
	return awaitCopies(ctx, js)
}

func awaitCopies(ctx context.Context, js nats.JetStreamContext) error {
	for {
		info, err := js.StreamInfo(bus.Stream)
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

// giveRoles names who serves both groups of roles. A session on the relay reads no mailbox of a role, so the listener has to serve its roles.
// Each write names the revision that it replaces, since a reader takes no other.
func giveRoles(js nats.JetStreamContext, side roles.GroupSide) error {
	for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		buckets := []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket}
		group, replaces := roles.Group{Side: side, Number: 1}, map[string]uint64{}
		for _, bucket := range buckets {
			stored, err := js.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key)
			if errors.Is(err, nats.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read who serves the role group %s in %s: %w", key, bucket, err)
			}
			before, err := roles.DecodeGroup(key, stored.Data)
			if err != nil {
				return fmt.Errorf("read who serves the role group %s in %s: %w", key, bucket, err)
			}
			group.Number, replaces[bucket] = max(group.Number, before.Number+1), stored.Sequence
		}
		value, err := roles.EncodeGroup(key, group)
		if err != nil {
			return err
		}
		for _, bucket := range buckets {
			if _, err := js.PublishMsg(&nats.Msg{Subject: "$KV." + bucket + "." + key, Data: value, Header: nats.Header{
				nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(replaces[bucket], 10)},
			}}); err != nil {
				return fmt.Errorf("give the role group %s to %s in %s: %w", key, side, bucket, err)
			}
		}
		fmt.Printf("the role group %s is with %s, as number %d\n", key, side, group.Number)
	}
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
