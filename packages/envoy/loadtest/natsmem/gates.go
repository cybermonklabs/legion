package main

import (
	"context"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const requiredServerVersion = "2.15.3"

// buildCommit may be stamped with -ldflags=-X=main.buildCommit=<full git revision>.
var buildCommit string

func rigRevision(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if buildCommit != "" {
		return buildCommit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return "unknown"
}

func (c Config) serverListGate() error {
	clients := list(c.NATSURL)
	if len(clients) != 3 || len(c.Servers) != 3 {
		return fmt.Errorf("require exactly three client/monitor/profile slots; found %d clients and %d monitor/profile slots", len(clients), len(c.Servers))
	}
	seenClients, monitors, profiles := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, server := range c.Servers {
		client := strings.TrimRight(clients[i], "/")
		monitor := strings.TrimRight(server.MonitorURL, "/")
		profile := strings.TrimRight(server.ProfileURL, "/")
		if client == "" || monitor == "" || profile == "" || seenClients[client] || monitors[monitor] || profiles[profile] {
			return fmt.Errorf("slot %d: require three distinct, nonempty client, monitor and profile URLs (found duplicate or empty endpoint)", i+1)
		}
		seenClients[client], monitors[monitor], profiles[profile] = true, true, true
	}
	if c.Replicas != 3 {
		return fmt.Errorf("require three measured-stream replicas, found %d", c.Replicas)
	}
	return nil
}

// gateServers independently dials each single URL. Discovery/reconnect cannot substitute another
// member for a slot. Pprof has no identity endpoint: its mapping is explicitly supplied by the
// operator/supervisor, and the owned Job configuration must independently prove that mapping.
func (r *rig) gateServers(ctx context.Context) (GateReadings, error) {
	out := GateReadings{RequiredVersion: requiredServerVersion, ProfileBinding: "operator/supervisor-supplied slot binding; pprof identity is not independently observed; Job configuration must prove profile-port mapping"}
	if err := r.cfg.serverListGate(); err != nil {
		return out, err
	}
	clients := list(r.cfg.NATSURL)
	seenNames, seenIDs := map[string]bool{}, map[string]bool{}
	for i, server := range r.cfg.Servers {
		v, err := r.readVarz(ctx, server)
		if err != nil {
			return out, err
		}
		reading := ServerGate{Slot: i + 1, MonitorName: v.Name, MonitorID: v.ID, MonitorVersion: v.Version, ProfileSlot: i + 1}
		out.Servers = append(out.Servers, reading)
		if v.Version != requiredServerVersion {
			return out, fmt.Errorf("slot %d monitor server %q reports nats-server %q; require %s", i+1, v.Name, v.Version, requiredServerVersion)
		}
		if v.Name == "" || v.ID == "" || seenNames[v.Name] || seenIDs[v.ID] {
			return out, fmt.Errorf("slot %d: require distinct server names and IDs, found name=%q id=%q", i+1, v.Name, v.ID)
		}
		seenNames[v.Name], seenIDs[v.ID] = true, true
		nc, err := nats.Connect(clients[i], nats.Name(fmt.Sprintf("natsmem-gate-slot-%d", i+1)), nats.NoReconnect(), nats.DontRandomize(), nats.Timeout(apiTimeout))
		if err != nil {
			return out, fmt.Errorf("dial single client slot %d: %w", i+1, err)
		}
		reading.ClientName, reading.ClientID, reading.ClientVersion = nc.ConnectedServerName(), nc.ConnectedServerId(), nc.ConnectedServerVersion()
		reading.MaxPayload = nc.MaxPayload()
		nc.Close()
		out.Servers[i] = reading
		if reading.ClientName != v.Name || reading.ClientID != v.ID || reading.ClientVersion != requiredServerVersion {
			return out, fmt.Errorf("slot %d client/monitor identity mismatch: %+v", i+1, reading)
		}
	}
	out.Passed = true
	return out, nil
}

func (r *rig) gateStream(info *jetstream.StreamInfo) (StreamGate, error) {
	reading := StreamGate{Replicas: info.Config.Replicas, MaxAge: info.Config.MaxAge.String(), DuplicateWindow: info.Config.Duplicates.String(), MaxMsgSize: info.Config.MaxMsgSize}
	if info.Cluster != nil {
		reading.Servers = append(reading.Servers, info.Cluster.Leader)
		for _, replica := range info.Cluster.Replicas {
			reading.Servers = append(reading.Servers, replica.Name)
		}
	}
	slices.Sort(reading.Servers)
	wanted := slices.Clone(r.names)
	slices.Sort(wanted)
	if reading.Replicas != 3 || len(reading.Servers) != 3 || !slices.Equal(reading.Servers, wanted) {
		return reading, fmt.Errorf("measured stream reports replicas=%d servers=%v, require three on %v", reading.Replicas, reading.Servers, wanted)
	}
	if info.Config.MaxAge != r.cfg.PerID.Window || info.Config.Duplicates != r.cfg.PerID.Window {
		return reading, fmt.Errorf("measured stream reports MaxAge=%s duplicate window=%s, require both %s", info.Config.MaxAge, info.Config.Duplicates, r.cfg.PerID.Window)
	}
	reading.Passed = true
	return reading, nil
}
