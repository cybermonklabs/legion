package runtimeinputs

import (
	"bytes"
	"errors"
	"slices"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

var serverFields = []string{"Version", "ApiVersion", "MinAPIVersion", "GitCommit", "GoVersion", "Os", "Arch"}
var componentFields = []string{"ApiVersion", "Arch", "Experimental", "GitCommit", "GoVersion", "KernelVersion", "MinAPIVersion", "Os"}
var daemonFields = []string{
	"Architecture", "OSType", "KernelVersion", "OperatingSystem", "ServerVersion", "Driver",
	"CgroupDriver", "CgroupVersion", "DefaultRuntime", "InitBinary", "InitCommit", "ContainerdCommit",
	"RuncCommit", "LiveRestoreEnabled", "Isolation",
}

func selectFields(object map[string]any, fields []string, absent bool) map[string]any {
	result := make(map[string]any, len(fields))
	for _, key := range fields {
		value, ok := object[key]
		if ok || absent {
			result[key] = value
		}
	}
	return result
}

func (r *runner) dockerDaemon(binary string) (any, error) {
	if binary == "" {
		return nil, nil
	}
	documents := make([]map[string]any, 0, 2)
	for _, probe := range [][2]string{{"version", "{{json .Server}}"}, {"info", "{{json .}}"}} {
		stdout, _, err := command("", nil, binary, probe[0], "--format", probe[1])
		if err != nil {
			return nil, nil
		}
		value, err := decode(bytes.NewReader(stdout))
		if err != nil {
			return nil, errors.New("cannot decode Docker engine inputs")
		}
		if value == nil {
			return nil, nil
		}
		object, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("Docker engine input is not an object")
		}
		documents = append(documents, object)
	}
	return daemonInputs(documents[0], documents[1])
}

func daemonInputs(version, info map[string]any) (any, error) {
	server := selectFields(version, serverFields, true)
	type component struct {
		name      string
		canonical []byte
		value     map[string]any
	}
	components := []component{}
	if !isFalse(version["Components"]) {
		list, ok := version["Components"].([]any)
		if !ok {
			return nil, errors.New("Docker engine components are not a list")
		}
		for _, value := range list {
			object, ok := value.(map[string]any)
			if !ok {
				return nil, errors.New("Docker engine component is not an object")
			}
			details, _ := object["Details"].(map[string]any)
			projected := map[string]any{"Name": object["Name"], "Version": object["Version"], "Details": selectFields(details, componentFields, false)}
			encoded, err := inputidentity.Canonical(projected)
			if err != nil {
				return nil, err
			}
			name, _ := object["Name"].(string)
			components = append(components, component{name: name, canonical: encoded, value: projected})
		}
	}
	slices.SortFunc(components, func(a, b component) int {
		if a.name < b.name {
			return -1
		}
		if a.name > b.name {
			return 1
		}
		return bytes.Compare(a.canonical, b.canonical)
	})
	values := make([]any, len(components))
	for i, component := range components {
		values[i] = component.value
	}
	server["Components"] = values
	settings := selectFields(info, daemonFields, true)
	runtimes := map[string]any{}
	if !isFalse(info["Runtimes"]) {
		objects, ok := info["Runtimes"].(map[string]any)
		if !ok {
			return nil, errors.New("Docker engine runtimes are not an object")
		}
		for name, value := range objects {
			config, ok := value.(map[string]any)
			if !ok {
				return nil, errors.New("Docker engine runtime is not an object")
			}
			runtimes[name] = selectFields(config, []string{"path", "runtimeArgs", "runtimeType", "options"}, false)
		}
	}
	security, err := sortedEnvironment(info["SecurityOptions"])
	if err != nil {
		return nil, errors.New("Docker engine security options are not a string list")
	}
	settings["Runtimes"], settings["SecurityOptions"] = runtimes, security
	return map[string]any{"version": server, "settings": settings}, nil
}
