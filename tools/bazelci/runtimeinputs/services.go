package runtimeinputs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Inspect returns the object docker inspect prints for one container, decoded with
// json.Decoder.UseNumber.
type Inspect func(containerID string) (map[string]any, error)

// resourceKeys are the HostConfig keys that bound what a service may use, in Docker's case.
var resourceKeys = [...]string{
	"ShmSize", "Memory", "MemorySwap", "NanoCpus", "CpuQuota", "CpuPeriod",
	"PidsLimit", "CapAdd", "CapDrop", "SecurityOpt", "Privileged", "ReadonlyRootfs",
}

var (
	// pinnedReference is an image reference that ends in a digest; like Python's $, its $ allows
	// one final newline.
	pinnedReference = regexp.MustCompile(`@sha256:[0-9a-f]{64}\n?$`)
	pinnedImage     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Services returns the values whose identities are LEGION_SERVICE_IMAGES and
// LEGION_SERVICE_SETTINGS.
//
// services are the job's service containers by name, each an object whose "id" is the id of its
// container, which inspect reads; extraImages and extraSettings are the inputs of services the job
// starts itself, by name, taken as they are. A name in services that is also in either extra is
// an error, and so is a running service whose image is not pinned by digest. A service's settings
// are its command, entrypoint, sorted environment, user, working directory, health check and
// resource limits. Nothing about how a test reaches a service (its container id, hostname, ports,
// network or address) is an input.
func Services(services map[string]any, inspect Inspect, extraImages, extraSettings map[string]any) (map[string]any, map[string]any, error) {
	imageInputs := make(map[string]any, len(extraImages)+len(services))
	maps.Copy(imageInputs, extraImages)
	settingInputs := make(map[string]any, len(extraSettings)+len(services))
	maps.Copy(settingInputs, extraSettings)
	for _, name := range slices.Sorted(maps.Keys(services)) {
		_, isImage := imageInputs[name]
		_, isSetting := settingInputs[name]
		if isImage || isSetting {
			return nil, nil, fmt.Errorf("duplicate service input: %s", name)
		}
		service, _ := services[name].(map[string]any)
		id, ok := service["id"].(string)
		if !ok {
			return nil, nil, fmt.Errorf("%s: the service has no container id", name)
		}
		container, err := inspect(id)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		config, ok := container["Config"].(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("%s: the container has no Config object", name)
		}
		reference, _ := config["Image"].(string)
		image, _ := container["Image"].(string)
		if !pinnedReference.MatchString(reference) || !pinnedImage.MatchString(image) {
			return nil, nil, fmt.Errorf("%s: the running service has no pinned image digest", name)
		}
		imageInputs[name] = map[string]any{"reference": reference, "platform_image": image}
		host, ok := container["HostConfig"].(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("%s: the container has no HostConfig object", name)
		}
		environment, err := sortedEnvironment(config["Env"])
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		resources := make(map[string]any, len(resourceKeys))
		for _, key := range resourceKeys {
			resources[key] = host[key]
		}
		settingInputs[name] = map[string]any{
			"command":           config["Cmd"],
			"entrypoint":        config["Entrypoint"],
			"environment":       environment,
			"user":              valueOr(config, "User", ""),
			"working_directory": valueOr(config, "WorkingDir", ""),
			"healthcheck":       config["Healthcheck"],
			"resources":         resources,
		}
	}
	return map[string]any{"schema": 1, "images": imageInputs}, map[string]any{"schema": 1, "settings": settingInputs}, nil
}

// valueOr returns object[key], or fallback when the key is absent: a key present with null stays
// null.
func valueOr(object map[string]any, key string, fallback any) any {
	if value, ok := object[key]; ok {
		return value
	}
	return fallback
}

// sortedEnvironment returns a container's environment sorted, and [] for none.
func sortedEnvironment(env any) ([]string, error) {
	if isFalse(env) {
		return []string{}, nil
	}
	list, ok := env.([]any)
	if !ok {
		return nil, errors.New("the container's Env is not a list")
	}
	sorted := make([]string, len(list))
	for i, item := range list {
		if sorted[i], ok = item.(string); !ok {
			return nil, errors.New("the container's Env holds a value that is not a string")
		}
	}
	slices.Sort(sorted)
	return sorted, nil
}

// isFalse reports whether Python reads a decoded JSON value as false: null, false, a zero, "",
// [] or {}.
func isFalse(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case bool:
		return !v
	case json.Number:
		f, err := strconv.ParseFloat(string(v), 64)
		return err == nil && f == 0
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

// ParseObject decodes a JSON object given as a command-line value, as the Python encoder read
// one: empty text, and a value Python reads as false (null, {}, [], "", 0 or false), are the empty
// object. Numbers are json.Number.
func ParseObject(text string) (map[string]any, error) {
	if text == "" {
		return map[string]any{}, nil
	}
	value, err := decode(strings.NewReader(text))
	if err != nil {
		return nil, err
	}
	if isFalse(value) {
		return map[string]any{}, nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("the value is not a JSON object")
	}
	return object, nil
}

// DockerInspect is the Inspect that runs docker inspect --type container.
func DockerInspect(containerID string) (map[string]any, error) {
	out, err := output("docker", "inspect", "--type", "container", containerID)
	if err != nil {
		return nil, err
	}
	value, err := decode(strings.NewReader(out))
	if err != nil {
		return nil, fmt.Errorf("docker inspect %s: %w", containerID, err)
	}
	containers, _ := value.([]any)
	if len(containers) == 0 {
		return nil, fmt.Errorf("docker inspect %s printed no container", containerID)
	}
	container, ok := containers[0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("docker inspect %s printed no container object", containerID)
	}
	return container, nil
}

// decode reads exactly one JSON value, numbers as json.Number, so that an integer keeps all its
// digits and stays apart from a float.
func decode(r io.Reader) (any, error) {
	decoder := json.NewDecoder(r)
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return value, nil
}
