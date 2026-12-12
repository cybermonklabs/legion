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
	"unicode/utf8"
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
// starts itself, by name, taken as they are. dockerImages names preloaded pinned images,
// whose defaults inspectImage reads and merges with same-name run settings. A name shared by a
// job service and another input, or by extraImages and dockerImages, is an error.
// A running service's settings are its command, entrypoint, sorted environment, user, working directory, health check and
// resource limits. Nothing about how a test reaches a service (its container id, hostname, ports,
// network or address) is an input.
func Services(services map[string]any, inspect Inspect, extraImages, extraSettings, dockerImages map[string]any, inspectImage Inspect) (map[string]any, map[string]any, error) {
	imageInputs := make(map[string]any, len(extraImages)+len(services)+len(dockerImages))
	maps.Copy(imageInputs, extraImages)
	settingInputs := make(map[string]any, len(extraSettings)+len(services)+len(dockerImages))
	maps.Copy(settingInputs, extraSettings)
	for _, name := range slices.Sorted(maps.Keys(dockerImages)) {
		_, extra := imageInputs[name]
		_, job := services[name]
		if extra || job {
			return nil, nil, fmt.Errorf("duplicate service input: %s", name)
		}
		reference, ok := dockerImages[name].(string)
		if !ok || !strictReference.MatchString(reference) {
			return nil, nil, fmt.Errorf("%s: the Docker image reference must end with a pinned sha256 digest", name)
		}
		image, err := inspectImage(reference)
		if err != nil {
			return nil, nil, inspectionError(err)
		}
		digest, _ := image["Id"].(string)
		if !pinnedImage.MatchString(digest) {
			return nil, nil, fmt.Errorf("%s: the inspected Docker image has no platform sha256 digest", name)
		}
		config, ok := image["Config"].(map[string]any)
		if !ok && !isFalse(image["Config"]) {
			return nil, nil, errors.New("Docker image has no Config object")
		}
		environment, err := sortedEnvironment(config["Env"])
		if err != nil {
			return nil, nil, err
		}
		defaults := map[string]any{
			"environment": environment, "entrypoint": config["Entrypoint"], "command": config["Cmd"],
			"user": valueOr(config, "User", ""), "working_directory": valueOr(config, "WorkingDir", ""),
			"architecture": image["Architecture"], "os": image["Os"],
		}
		imageInputs[name] = map[string]any{"reference": reference, "platform_image": digest}
		if run, exists := settingInputs[name]; exists {
			settingInputs[name] = map[string]any{"image": defaults, "run": run}
		} else {
			settingInputs[name] = defaults
		}
	}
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
			return nil, nil, inspectionError(err)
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
		settingInputs[name] = map[string]any{
			"command":           config["Cmd"],
			"entrypoint":        config["Entrypoint"],
			"environment":       environment,
			"user":              valueOr(config, "User", ""),
			"working_directory": valueOr(config, "WorkingDir", ""),
			"healthcheck":       config["Healthcheck"],
			"resources":         selectFields(host, resourceKeys[:], true),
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

// ParseObject decodes a JSON object given as a command-line value. Empty text and a value Python
// reads as false (null, {}, [], "", 0 or false) are the empty object. Numbers are json.Number.
// JSON must contain valid UTF-8 and paired UTF-16 surrogate escapes.
func ParseObject(text string) (map[string]any, error) {
	if text == "" {
		return map[string]any{}, nil
	}
	value, err := decode(text)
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
	value, err := decode(out)
	if err != nil {
		return nil, errors.New("could not decode Docker inspection")
	}
	containers, _ := value.([]any)
	if len(containers) == 0 {
		return nil, errors.New("Docker inspection printed no object")
	}
	container, ok := containers[0].(map[string]any)
	if !ok {
		return nil, errors.New("Docker inspection printed no object")
	}
	return container, nil
}

var strictReference = regexp.MustCompile(`^[^@\t-\r\x1c-\x1f\x85\pZ]+@sha256:[0-9a-f]{64}$`)

// DockerImageInspect reads a preloaded platform image, not a running container.
func DockerImageInspect(reference string) (map[string]any, error) {
	out, err := output("docker", "image", "inspect", reference)
	if err != nil {
		return nil, err
	}
	value, err := decode(out)
	if err != nil {
		return nil, errors.New("could not decode Docker image inspection")
	}
	images, _ := value.([]any)
	if len(images) == 0 {
		return nil, errors.New("Docker image inspection printed no object")
	}
	image, ok := images[0].(map[string]any)
	if !ok {
		return nil, errors.New("Docker image inspection printed no object")
	}
	return image, nil
}

// decode rejects ill-formed Unicode before encoding/json can replace it with U+FFFD, then reads
// exactly one JSON value, numbers as json.Number, so an integer keeps all its digits and stays
// apart from a float. JSON syntax and trailing data are checked by the standard decoder.
func decode(text string) (any, error) {
	if !utf8.ValidString(text) {
		return nil, errors.New("JSON contains invalid UTF-8")
	}
	inString := false
	for i := 0; i < len(text); i++ {
		if text[i] == '"' {
			inString = !inString
			continue
		}
		if !inString || text[i] != '\\' {
			continue
		}
		i++
		if i >= len(text) || text[i] != 'u' || len(text)-i < 5 {
			continue
		}
		code, err := strconv.ParseUint(text[i+1:i+5], 16, 16)
		if err != nil {
			continue
		}
		i += 4
		if code < 0xd800 || code > 0xdfff {
			continue
		}
		if code <= 0xdbff && len(text)-i >= 7 && text[i+1:i+3] == `\u` {
			low, err := strconv.ParseUint(text[i+3:i+7], 16, 16)
			if err == nil && low >= 0xdc00 && low <= 0xdfff {
				i += 6
				continue
			}
		}
		return nil, fmt.Errorf("JSON contains an unpaired UTF-16 surrogate escape at byte %d", i-5)
	}
	decoder := json.NewDecoder(strings.NewReader(text))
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
