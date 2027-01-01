package config

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const envPrefix = "ENVOY_INTAKE_BACKLOG_"

var (
	projectID  = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	pubsubID   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_~.%+\-]{2,254}$`)
	regionID   = regexp.MustCompile(`^[a-z]+(-[a-z]+)+[0-9]+$`)
	podScopeID = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
)

// Config holds the environment settings for the backlog evaluator or relay.
type Config struct {
	Project, Subscription, Bucket, Object, Port string
	Region, RelayTopic                          string
	Batched                                     bool
	CI, Other                                   WorkLane
	Pods                                        PodScope
}

// WorkLane identifies the topic and subscription used for native backlog readings.
type WorkLane struct {
	Topic, Subscription string
}

// PodScope limits Kubernetes count records to two containers in one namespace and cluster.
type PodScope struct {
	Cluster, Location, Namespace, Receiver, Listener string
}

// Read validates the environment for the selected backlog program mode.
func Read(env func(string) string, relay bool) (Config, error) {
	cfg := Config{
		Project:      env(envPrefix + "PROJECT"),
		Subscription: env(envPrefix + "SUBSCRIPTION"),
		Bucket:       env(envPrefix + "BUCKET"),
		Object:       env(envPrefix + "OBJECT"),
		Port:         env("PORT"),
		Region:       env(envPrefix + "REGION"),
		CI:           WorkLane{env(envPrefix + "CI_TOPIC"), env(envPrefix + "CI_SUBSCRIPTION")},
		Other:        WorkLane{env(envPrefix + "OTHER_TOPIC"), env(envPrefix + "OTHER_SUBSCRIPTION")},
	}
	if cfg.Port == "" {
		cfg.Port = "8080"
	}
	port, err := strconv.Atoi(cfg.Port)
	if err != nil || port < 1 || port > 65535 {
		return Config{}, errors.New("PORT must name a TCP port")
	}
	if !projectID.MatchString(cfg.Project) {
		return Config{}, fmt.Errorf("%sPROJECT must name the Google Cloud project", envPrefix)
	}
	name, sameProject := strings.CutPrefix(cfg.Subscription, "projects/"+cfg.Project+"/subscriptions/")
	if !sameProject || !pubsubID.MatchString(name) {
		return Config{}, fmt.Errorf("%sSUBSCRIPTION must name the dedicated subscription in the configured project", envPrefix)
	}
	if cfg.Region != "" && !regionID.MatchString(cfg.Region) {
		return Config{}, fmt.Errorf("%sREGION must name the Google Cloud region", envPrefix)
	}
	if cfg.Pods, err = readPodScope(env); err != nil {
		return Config{}, err
	}
	if relay {
		cfg.RelayTopic = env(envPrefix + "RELAY_TOPIC")
		topic, sameProject := strings.CutPrefix(cfg.RelayTopic, "projects/"+cfg.Project+"/topics/")
		if cfg.Region == "" || !sameProject || !pubsubID.MatchString(topic) {
			return Config{}, fmt.Errorf("configure %sREGION and a %sRELAY_TOPIC in the same project", envPrefix, envPrefix)
		}
		return cfg, nil
	}
	switch env(envPrefix + "BATCHED") {
	case "":
	case "1":
		cfg.Batched = true
		if cfg.Region == "" {
			return Config{}, fmt.Errorf("%sREGION is required for batched counts", envPrefix)
		}
	default:
		return Config{}, fmt.Errorf("%sBATCHED must be 1 when set", envPrefix)
	}
	if cfg.Bucket == "" || cfg.Object != "checkpoint.json" {
		return Config{}, fmt.Errorf("configure %sBUCKET and set %sOBJECT to checkpoint.json", envPrefix, envPrefix)
	}
	for _, ids := range []WorkLane{cfg.CI, cfg.Other} {
		if !pubsubID.MatchString(ids.Topic) || !pubsubID.MatchString(ids.Subscription) || name == ids.Subscription {
			return Config{}, errors.New("configure physical work topic and subscription IDs distinct from the count subscription")
		}
	}
	if cfg.CI.Topic == cfg.Other.Topic || cfg.CI.Subscription == cfg.Other.Subscription {
		return Config{}, errors.New("the two work lanes must have distinct topics and subscriptions")
	}
	return cfg, nil
}

func readPodScope(env func(string) string) (PodScope, error) {
	keys := []string{"KUBERNETES_CLUSTER", "KUBERNETES_LOCATION", "KUBERNETES_NAMESPACE", "RECEIVER_CONTAINER", "LISTENER_CONTAINER"}
	var values [5]string
	configured := false
	for i, key := range keys {
		values[i] = env(envPrefix + key)
		configured = configured || values[i] != ""
	}
	if !configured {
		return PodScope{}, nil
	}
	for i, key := range keys {
		if !podScopeID.MatchString(values[i]) {
			return PodScope{}, fmt.Errorf("%s%s must name a Kubernetes or GKE resource when a Kubernetes count scope is configured", envPrefix, key)
		}
	}
	if values[3] == values[4] {
		return PodScope{}, fmt.Errorf("%sRECEIVER_CONTAINER must differ from %sLISTENER_CONTAINER", envPrefix, envPrefix)
	}
	return PodScope{Cluster: values[0], Location: values[1], Namespace: values[2], Receiver: values[3], Listener: values[4]}, nil
}
