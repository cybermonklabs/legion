package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

// These four fixtures are unmodified native GitHub-hosted runner captures.
// The original command line remains the first line, outside the JSON payload.
func dockerCapture(t *testing.T, command, arch string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "docker-"+command+"-"+arch+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	header, payload, ok := bytes.Cut(data, []byte("\n"))
	want := "# command: 'docker' '" + command + "' '--format' '{{json .}}'"
	if !ok || string(header) != want {
		t.Fatalf("capture has no original command: %q", header)
	}
	return payload
}

func identityOf(t *testing.T, value any) string {
	t.Helper()
	identity, err := inputidentity.Identity(value)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func jsonBytes(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func testDockerRecordNativeArchitecturesPreserveFullServer(t *testing.T) {
	identities := make(map[string]string)
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			version := dockerCapture(t, "version", arch)
			value, err := dockerRecord(version, dockerCapture(t, "info", arch))
			if err != nil {
				t.Fatal(err)
			}
			record := value.(map[string]any)
			server := record["server"].(map[string]any)
			if server["Arch"] != arch || server["Version"] != "28.0.4" || server["KernelVersion"] != "7.0.0-1020-azure" {
				t.Fatalf("wrong native server: %#v", server)
			}
			components := server["Components"].([]any)
			if len(components) != 4 || components[1].(map[string]any)["Version"] != "v2.4.2" {
				t.Fatalf("lost native server components: %#v", components)
			}
			original, err := decodeObject(version)
			if err != nil || !reflect.DeepEqual(server, original["Server"]) {
				t.Fatalf("full Server object was not preserved: %v", err)
			}
			if record["storage_driver"] != "overlay2" || record["cgroup_driver"] != "systemd" || record["containerd_image_store"] != false {
				t.Fatalf("wrong native storage properties: %#v", record)
			}
			identities[arch] = identityOf(t, value)
		})
	}
	if identities["amd64"] == identities["arm64"] {
		t.Fatal("different native server architectures shared an identity")
	}
}

func TestDockerRecordExcludesEphemeralAndClientFields(t *testing.T) {
	versionJSON := dockerCapture(t, "version", "amd64")
	infoJSON := dockerCapture(t, "info", "amd64")
	before, err := dockerRecord(versionJSON, infoJSON)
	if err != nil {
		t.Fatal(err)
	}
	version, _ := decodeObject(versionJSON)
	info, _ := decodeObject(infoJSON)
	version["Client"] = map[string]any{"Version": "unrelated-client"}
	for _, key := range []string{"ID", "Name", "SystemTime", "DockerRootDir", "Containers", "NCPU", "MemTotal", "Swarm", "RegistryConfig", "ClientInfo", "Containerd"} {
		info[key] = "changed ephemeral or unrelated value"
	}
	after, err := dockerRecord(jsonBytes(t, version), jsonBytes(t, info))
	if err != nil || identityOf(t, before) != identityOf(t, after) {
		t.Fatalf("unrelated Docker data changed its identity: %v", err)
	}
}

func TestDockerRecordBindsServerAndStorageChanges(t *testing.T) {
	versionJSON := dockerCapture(t, "version", "amd64")
	infoJSON := dockerCapture(t, "info", "amd64")
	before, err := dockerRecord(versionJSON, infoJSON)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"component", "new_server_field", "storage", "cgroup", "containerd"} {
		t.Run(field, func(t *testing.T) {
			version, _ := decodeObject(versionJSON)
			info, _ := decodeObject(infoJSON)
			server := version["Server"].(map[string]any)
			switch field {
			case "component":
				server["Components"].([]any)[1].(map[string]any)["Version"] = "changed"
			case "new_server_field":
				server["FutureServerField"] = map[string]any{"enabled": true}
			case "storage":
				info["Driver"] = "vfs"
			case "cgroup":
				info["CgroupDriver"] = "cgroupfs"
			case "containerd":
				// Synthetic modification of the native info fixture; not a
				// claim that this image-store mode was captured on a runner.
				info["DriverStatus"] = []any{[]any{"driver-type", "io.containerd.snapshotter.v1"}}
			}
			after, err := dockerRecord(jsonBytes(t, version), jsonBytes(t, info))
			if err != nil || identityOf(t, before) == identityOf(t, after) {
				t.Fatalf("result-deciding Docker change was lost: %v", err)
			}
		})
	}
}

func TestDockerRecordRefusesMissingOrMalformedDaemonData(t *testing.T) {
	version := dockerCapture(t, "version", "arm64")
	info := dockerCapture(t, "info", "arm64")
	for _, test := range []struct{ version, info []byte }{
		{[]byte(`{"Client":{"Version":"28"}}`), info},
		{[]byte(`{"Server":null}`), info}, {nil, info}, {version, nil},
		{append(bytes.Clone(version), []byte(` {}`)...), info},
		{version, []byte(`{"Driver":"overlay2"}`)},
		{version, []byte(`{"Driver":"overlay2","CgroupDriver":"systemd","DriverStatus":[["driver-type"]]}`)},
		{[]byte(`{"Server":{"Version":""}}`), info},
		{[]byte(`{"Server":{"Version":28}}`), info},
	} {
		if _, err := dockerRecord(test.version, test.info); err == nil {
			t.Fatal("accepted incomplete or malformed daemon data")
		}
	}
}
