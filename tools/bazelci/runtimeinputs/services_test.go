package runtimeinputs

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

const postgresInspect = `{"Id":"1111111111111111111111111111111111111111111111111111111111111111","Name":"/a1b2c3_postgres","Image":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","Config":{"Hostname":"1111111111","Image":"postgres:17@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","Cmd":["postgres","-c","fsync=off"],"Entrypoint":["docker-entrypoint.sh"],"Env":["POSTGRES_PASSWORD=postgres","PATH=/usr/local/bin:/usr/bin","LANG=en_US.utf8","GREETING=caf\u00e9 \u2603 \ud83d\ude00 <&>","lower=after-upper"],"User":"","WorkingDir":"","Healthcheck":{"Test":["CMD-SHELL","pg_isready"],"Interval":1000000000,"Timeout":5000000000,"Retries":30},"ExposedPorts":{"5432/tcp":{}}},"HostConfig":{"ShmSize":67108864,"Memory":0,"MemorySwap":0,"NanoCpus":0,"CpuQuota":0,"CpuPeriod":0,"PidsLimit":null,"CapAdd":null,"CapDrop":null,"SecurityOpt":null,"Privileged":false,"ReadonlyRootfs":false,"NetworkMode":"github_network_1","PortBindings":{"5432/tcp":[{"HostIp":"","HostPort":"49153"}]}},"NetworkSettings":{"Ports":{"5432/tcp":[{"HostIp":"0.0.0.0","HostPort":"49153"}]},"Networks":{"github_network_1":{"IPAddress":"172.18.0.2","Aliases":["postgres"]}}}}`
const natsInspect = `{"Id":"2222222222222222222222222222222222222222222222222222222222222222","Name":"/a1b2c3_nats","Image":"sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","Config":{"Hostname":"2222222222","Image":"nats:2@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd","Cmd":null,"Env":null,"User":null,"Healthcheck":{},"Labels":{"x":"y"}},"HostConfig":{"shmsize":1,"Memory":9007199254740993,"NanoCpus":1500000000,"CpuQuota":-1,"CpuPeriod":1.5e9,"CapAdd":["SYS_PTRACE"],"SecurityOpt":["seccomp=unconfined"],"Privileged":true,"PortBindings":{}},"NetworkSettings":{"Networks":{"github_network_1":{"IPAddress":"172.18.0.3"}}}}`
const jobServices = `{"postgres":{"id":"1111111111111111111111111111111111111111111111111111111111111111","network":"github_network_1","ports":{"5432":"49153"}},"nats":{"id":"2222222222222222222222222222222222222222222222222222222222222222","network":"github_network_1","ports":{}}}`
const extraImages = `{"bazel-remote":{"reference":"example/bazel-remote@sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","platform_image":"sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"}}`
const extraSettings = `{"bazel-remote":{"command":["--max_size=5"],"ratio":0.25,"limits":{},"proxy":null,"big":12345678901234567890}}`
const pythonServiceImages = "v1:sha256:3073a6c5bfc7c5d9cf8113ca118a56f848853fc88c09e1cafbf7d5e84487bee2"
const pythonServiceSettings = "v1:sha256:da952d6f71a9f6046bbed0d6eb390a3c7a38319e9e476c05825e083693e60189"
const pythonEmptyImages = "v1:sha256:4b4d8605d0074a86b8a11a3ac17d0a1efd190678beee66105d3efd5166d47b5b"
const pythonEmptySettings = "v1:sha256:2d65379d1cef2371518899afef5a91e830146a01d9435d992980533293316a21"

func object(t *testing.T, text string) map[string]any {
	t.Helper()
	value, err := ParseObject(text)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func serviceFixture(t *testing.T) (map[string]any, map[string]map[string]any) {
	t.Helper()
	return object(t, jobServices), map[string]map[string]any{
		strings.Repeat("1", 64): object(t, postgresInspect),
		strings.Repeat("2", 64): object(t, natsInspect),
	}
}

func inspector(t *testing.T, containers map[string]map[string]any, calls *[]string) Inspect {
	t.Helper()
	return func(id string) (map[string]any, error) {
		*calls = append(*calls, id)
		container, ok := containers[id]
		if !ok {
			t.Fatalf("unexpected container %q", id)
		}
		return container, nil
	}
}

func assertIdentity(t *testing.T, value any, want string) {
	t.Helper()
	got, err := inputidentity.Identity(value)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		canonical, _ := inputidentity.Canonical(value)
		t.Errorf("identity %s, want Python's %s; canonical %s", got, want, canonical)
	}
}

func TestServicesMatchPythonProjection(t *testing.T) {
	services, containers := serviceFixture(t)
	imagesExtra, settingsExtra := object(t, extraImages), object(t, extraSettings)
	imagesBefore, settingsBefore := maps.Clone(imagesExtra), maps.Clone(settingsExtra)
	var calls []string
	images, settings, err := Services(services, inspector(t, containers, &calls), imagesExtra, settingsExtra, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertIdentity(t, images, pythonServiceImages)
	assertIdentity(t, settings, pythonServiceSettings)
	wantCalls := []string{strings.Repeat("2", 64), strings.Repeat("1", 64)}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Errorf("inspect calls %v, want sorted service order %v", calls, wantCalls)
	}
	if !reflect.DeepEqual(imagesBefore, imagesExtra) || !reflect.DeepEqual(settingsBefore, settingsExtra) {
		t.Error("Services changed the extra inputs")
	}
	canonical, err := inputidentity.Canonical(settings)
	if err != nil {
		t.Fatal(err)
	}
	if string(canonical) != pythonSettingsCanonical {
		t.Errorf("service projection:\n got %s\nwant %s", canonical, pythonSettingsCanonical)
	}
}

func TestConnectionCoordinatesDoNotChangeServiceInputs(t *testing.T) {
	services, containers := serviceFixture(t)
	moved := map[string]map[string]any{}
	for _, c := range []struct{ name, old, next string }{
		{"postgres", "1", "3"}, {"nats", "2", "4"},
	} {
		id := strings.Repeat(c.next, 64)
		container := containers[strings.Repeat(c.old, 64)]
		container["Id"], container["Name"] = id, "/z9y8x7_"+c.name
		container["Config"].(map[string]any)["Hostname"] = id[:10]
		host := container["HostConfig"].(map[string]any)
		host["NetworkMode"] = "github_network_2"
		host["PortBindings"] = object(t, `{"5432/tcp":[{"HostIp":"127.0.0.1","HostPort":"50000"}]}`)
		container["NetworkSettings"] = object(t, `{"Networks":{"github_network_2":{"IPAddress":"10.0.0.9"}}}`)
		moved[id] = container
		services[c.name] = map[string]any{"id": id, "network": "github_network_2", "ports": map[string]any{"5432": "50000"}}
	}
	var calls []string
	images, settings, err := Services(services, inspector(t, moved, &calls), object(t, extraImages), object(t, extraSettings), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertIdentity(t, images, pythonServiceImages)
	assertIdentity(t, settings, pythonServiceSettings)
}

func TestEmptyServicesKeepEmptyObjects(t *testing.T) {
	images, settings, err := Services(nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertIdentity(t, images, pythonEmptyImages)
	assertIdentity(t, settings, pythonEmptySettings)
	for _, value := range []map[string]any{images, settings} {
		canonical, err := inputidentity.Canonical(value)
		if err != nil || strings.Contains(string(canonical), "null") {
			t.Errorf("empty service value is not an empty object: %s, %v", canonical, err)
		}
	}
}

func TestUnpinnedAndMalformedImageDigestsFail(t *testing.T) {
	for _, c := range []struct{ reference, image string }{
		{"postgres:17", "sha256:" + strings.Repeat("a", 64)},
		{"postgres@sha256:" + strings.Repeat("A", 64), "sha256:" + strings.Repeat("a", 64)},
		{"postgres@sha256:" + strings.Repeat("b", 63), "sha256:" + strings.Repeat("a", 64)},
		{"postgres@sha256:" + strings.Repeat("b", 64) + "suffix", "sha256:" + strings.Repeat("a", 64)},
		{"postgres@sha256:" + strings.Repeat("b", 64), "sha256:" + strings.Repeat("A", 64)},
		{"postgres@sha256:" + strings.Repeat("b", 64), "sha256:" + strings.Repeat("a", 64) + "\n"},
	} {
		container := object(t, postgresInspect)
		container["Config"].(map[string]any)["Image"] = c.reference
		container["Image"] = c.image
		_, _, err := Services(map[string]any{"postgres": map[string]any{"id": "id"}}, func(string) (map[string]any, error) { return container, nil }, nil, nil, nil, nil)
		if err == nil || err.Error() != "postgres: the running service has no pinned image digest" {
			t.Errorf("reference %q, image %q: %v", c.reference, c.image, err)
		}
	}
}

func TestReferenceAllowsPythonsFinalNewline(t *testing.T) {
	container := object(t, postgresInspect)
	config := container["Config"].(map[string]any)
	config["Image"] = config["Image"].(string) + "\n"
	_, _, err := Services(map[string]any{"postgres": map[string]any{"id": "id"}}, func(string) (map[string]any, error) { return container, nil }, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
}

func TestDuplicateExtrasFailBeforeInspect(t *testing.T) {
	for _, c := range []struct{ images, settings map[string]any }{
		{map[string]any{"postgres": nil}, nil}, {nil, map[string]any{"postgres": nil}},
	} {
		_, _, err := Services(map[string]any{"postgres": map[string]any{"id": "id"}}, func(string) (map[string]any, error) {
			t.Fatal("inspected a duplicate service")
			return nil, nil
		}, c.images, c.settings, nil, nil)
		if err == nil || err.Error() != "duplicate service input: postgres" {
			t.Errorf("got %v, want the duplicate name", err)
		}
	}
	// The Python encoder allows the same extra name to provide both its image and settings.
	if _, _, err := Services(nil, nil, object(t, extraImages), object(t, extraSettings), nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestInspectFailureIsReturned(t *testing.T) {
	failure := errors.New("inspect failed")
	_, _, err := Services(map[string]any{"postgres": map[string]any{"id": "id"}}, func(string) (map[string]any, error) { return nil, failure }, nil, nil, nil, nil)
	if !errors.Is(err, failure) {
		t.Errorf("got %v, want inspect error", err)
	}
}

func TestAbsentAndNullSettingsStayDistinct(t *testing.T) {
	container := object(t, natsInspect)
	var calls []string
	_, settings, err := Services(map[string]any{"nats": map[string]any{"id": "id"}}, inspector(t, map[string]map[string]any{"id": container}, &calls), nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	projected := settings["settings"].(map[string]any)["nats"].(map[string]any)
	if projected["user"] != nil || projected["working_directory"] != "" || projected["entrypoint"] != nil {
		t.Errorf("null and absent defaults changed: %#v", projected)
	}
	if health, ok := projected["healthcheck"].(map[string]any); !ok || health == nil || len(health) != 0 {
		t.Errorf("empty healthcheck changed: %#v", projected["healthcheck"])
	}
	resources := projected["resources"].(map[string]any)
	if resources["ShmSize"] != nil || len(resources) != len(resourceKeys) {
		t.Errorf("HostConfig key case or absent fields changed: %#v", resources)
	}
	if resources["Memory"] != json.Number("9007199254740993") {
		t.Errorf("integer precision lost: %#v", resources["Memory"])
	}
}

func TestParseObjectPreservesNumbersAndFalseValues(t *testing.T) {
	for _, text := range []string{"", "{}", "null", "false", "0", "-0.0", "1e-400", `""`, "[]"} {
		value, err := ParseObject(text)
		if err != nil || value == nil || len(value) != 0 {
			t.Errorf("ParseObject(%q) = %#v, %v; want {}", text, value, err)
		}
	}
	value := object(t, `{"big":9007199254740993,"float":1.0,"empty":{},"null":null,"duplicate":1,"duplicate":2}`)
	if value["big"] != json.Number("9007199254740993") || value["float"] != json.Number("1.0") || value["duplicate"] != json.Number("2") {
		t.Errorf("decoded value lost number precision, kind or last duplicate: %#v", value)
	}
	for _, text := range []string{" ", "{", "{} {}", "{}]", "true", "1", `"object"`, "[1]"} {
		if _, err := ParseObject(text); err == nil {
			t.Errorf("ParseObject(%q) accepted invalid object input", text)
		}
	}
}

func TestParseObjectRejectsIllFormedUnicode(t *testing.T) {
	for _, c := range []struct{ name, text string }{
		{"lone_high", `{"value":"\ud800"}`},
		{"last_high", `{"value":"\udbff"}`},
		{"lone_low", `{"value":"\udc00"}`},
		{"last_low", `{"value":"\udfff"}`},
		{"high_key", `{"\ud800":1}`},
		{"low_key", `{"\udfff":1}`},
		{"invalid_utf8_string", "{\"value\":\"\xff\"}"},
		{"invalid_utf8_key", "{\"\xff\":1}"},
		{"invalid_utf8_after_value", "{}\xff"},
		{"overlong_utf8", "{\"value\":\"\xc0\xaf\"}"},
		{"utf8_encoded_surrogate", "{\"value\":\"\xed\xa0\x80\"}"},
		{"truncated_utf8", "{\"value\":\"\xf0\x9f\x98\"}"},
		{"high_then_high", `{"value":"\ud800\ud800"}`},
		{"low_then_high", `{"value":"\udc00\ud800"}`},
		{"below_low_boundary", `{"value":"\ud800\udbff"}`},
		{"above_low_boundary", `{"value":"\udbff\ue000"}`},
		{"high_then_bmp", `{"value":"\ud800\u0000"}`},
		{"high_then_literal", `{"value":"\ud800x\udc00"}`},
		{"high_then_replacement", `{"value":"\ud800\ufffd"}`},
		{"high_then_escaped_backslash", `{"value":"\ud800\\udc00"}`},
		{"literal_high_then_low", `{"value":"\\ud800\udc00"}`},
		{"backslash_then_next_string", `{"value":"\\","next":"\ud800"}`},
		{"separate_strings", `{"value":["\ud800","\udc00"]}`},
		{"pair_then_high", `{"value":"\ud800\udc00\ud800"}`},
		{"pair_then_low", `{"value":"\ud800\udc00\udc00"}`},
		{"overwritten_value", `{"value":"\ud800","value":"�"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			value, err := ParseObject(c.text)
			if err == nil || value != nil || !strings.Contains(err.Error(), "UTF") {
				t.Errorf("ParseObject(%q) = %#v, %v; want a Unicode error and no value", c.text, value, err)
			}
		})
	}
}

func TestParseObjectUnicodeIdentities(t *testing.T) {
	identities := map[string]string{}
	for _, c := range []struct{ name, text, canonical string }{
		{"astral_pair", `{"value":"\ud83d\ude00"}`, `{"value":"\ud83d\ude00"}`},
		{"literal_astral", `{"value":"😀"}`, `{"value":"\ud83d\ude00"}`},
		{"mixed_case_pair", `{"value":"\uD83d\uDe00"}`, `{"value":"\ud83d\ude00"}`},
		{"first_pair", `{"value":"\ud800\udc00"}`, `{"value":"\ud800\udc00"}`},
		{"last_pair", `{"value":"\udbff\udfff"}`, `{"value":"\udbff\udfff"}`},
		{"below_surrogates", `{"value":"\ud7ff"}`, `{"value":"\ud7ff"}`},
		{"above_surrogates", `{"value":"\ue000"}`, `{"value":"\ue000"}`},
		{"literal_replacement", `{"value":"�"}`, `{"value":"\ufffd"}`},
		{"escaped_replacement", `{"value":"\ufffd"}`, `{"value":"\ufffd"}`},
		{"literal_high_escape", `{"value":"\\ud800"}`, `{"value":"\\ud800"}`},
		{"literal_low_escape", `{"value":"\\udc00"}`, `{"value":"\\udc00"}`},
		{"literal_pair_escapes", `{"value":"\\ud800\\udc00"}`, `{"value":"\\ud800\\udc00"}`},
		{"backslash_then_pair", `{"value":"\\\ud83d\ude00"}`, `{"value":"\\\ud83d\ude00"}`},
		{"quote_then_pair", `{"value":"\"\ud83d\ude00"}`, `{"value":"\"\ud83d\ude00"}`},
		{"quote_then_literal_escape", `{"value":"\"\\ud800"}`, `{"value":"\"\\ud800"}`},
		{"pair_key", `{"\ud83d\ude00":1}`, `{"\ud83d\ude00":1}`},
		{"literal_astral_key", `{"😀":1}`, `{"\ud83d\ude00":1}`},
		{"replacement_key", `{"\ufffd":1}`, `{"\ufffd":1}`},
		{"literal_escape_key", `{"\\ud800":1}`, `{"\\ud800":1}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			value := object(t, c.text)
			canonical, err := inputidentity.Canonical(value)
			if err != nil {
				t.Fatal(err)
			}
			if string(canonical) != c.canonical {
				t.Errorf("canonical %s, want %s", canonical, c.canonical)
			}
			identity, err := inputidentity.Identity(value)
			if err != nil {
				t.Fatal(err)
			}
			if previous, ok := identities[identity]; ok && previous != c.canonical {
				t.Errorf("distinct Unicode values share identity %s: %s and %s", identity, previous, c.canonical)
			}
			identities[identity] = c.canonical
		})
	}
}

func TestDockerJSONIngressUnicode(t *testing.T) {
	root := t.TempDir()
	binary := root + "/docker"
	writeFixture(t, binary, "#!/bin/sh\ncase \"$1\" in\ninspect) file=container ;;\nimage) file=image ;;\nversion) file=version ;;\ninfo) file=info ;;\n*) exit 9 ;;\nesac\nexec /bin/cat \"$FAKE_DOCKER_JSON_DIR/$file.json\"\n", 0o755)
	t.Setenv("PATH", root)
	t.Setenv("FAKE_DOCKER_JSON_DIR", root)
	host := Host{Path: root}
	for _, c := range []struct{ name, text, value string }{
		{"pair", `"\ud83d\ude00"`, "😀"},
		{"replacement", `"�"`, "�"},
		{"escaped_replacement", `"\ufffd"`, "�"},
		{"literal_escape", `"\\ud800"`, `\ud800`},
		{"high", `"\ud800"`, ""},
		{"low", `"\udc00"`, ""},
		{"invalid_utf8", "\"\xff\"", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, probe := range []string{"container", "image", "version", "info"} {
				document := `{"Version":` + c.text + `,"ServerVersion":` + c.text + `}`
				if probe == "container" || probe == "image" {
					document = "[" + document + "]"
				}
				writeFixture(t, root+"/"+probe+".json", document, 0o644)
			}
			for _, ingress := range []struct {
				name string
				read func() (map[string]any, error)
			}{
				{"container", func() (map[string]any, error) { return DockerInspect("excluded-container-id") }},
				{"image", func() (map[string]any, error) { return DockerImageInspect("excluded-credential") }},
			} {
				t.Run(ingress.name, func(t *testing.T) {
					value, err := ingress.read()
					if c.value == "" {
						if err == nil || value != nil {
							t.Fatalf("accepted ill-formed Docker JSON: %#v, %v", value, err)
						}
						for _, sensitive := range []string{"excluded-container-id", "excluded-credential", c.text} {
							if strings.Contains(err.Error(), sensitive) {
								t.Fatal("Docker decode error exposed its input")
							}
						}
					} else if err != nil || value["Version"] != c.value {
						t.Fatalf("Docker Unicode value changed: %#v, %v", value, err)
					}
				})
			}
			value, err := newRunner(host).dockerDaemon(binary)
			if c.value == "" {
				if err == nil || value != nil || err.Error() != "cannot decode Docker engine inputs" {
					t.Fatalf("accepted ill-formed daemon JSON: %#v, %v", value, err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				engine := value.(map[string]any)
				if engine["version"].(map[string]any)["Version"] != c.value || engine["settings"].(map[string]any)["ServerVersion"] != c.value {
					t.Fatal("daemon Unicode value changed")
				}
			}
			if c.value == "" {
				// A valid version must not hide malformed JSON in the second daemon probe.
				writeFixture(t, root+"/version.json", "{}", 0o644)
				if value, err := newRunner(host).dockerDaemon(binary); err == nil || value != nil {
					t.Fatalf("accepted ill-formed Docker info JSON: %#v, %v", value, err)
				}
			}
		})
	}
}

// The Python encoder's exact canonical projection of postgresInspect, natsInspect and the extras.
const pythonSettingsCanonical = `{"schema":1,"settings":{"bazel-remote":{"big":12345678901234567890,"command":["--max_size=5"],"limits":{},"proxy":null,"ratio":0.25},"nats":{"command":null,"entrypoint":null,"environment":[],"healthcheck":{},"resources":{"CapAdd":["SYS_PTRACE"],"CapDrop":null,"CpuPeriod":1500000000.0,"CpuQuota":-1,"Memory":9007199254740993,"MemorySwap":null,"NanoCpus":1500000000,"PidsLimit":null,"Privileged":true,"ReadonlyRootfs":null,"SecurityOpt":["seccomp=unconfined"],"ShmSize":null},"user":null,"working_directory":""},"postgres":{"command":["postgres","-c","fsync=off"],"entrypoint":["docker-entrypoint.sh"],"environment":["GREETING=caf\u00e9 \u2603 \ud83d\ude00 <&>","LANG=en_US.utf8","PATH=/usr/local/bin:/usr/bin","POSTGRES_PASSWORD=postgres","lower=after-upper"],"healthcheck":{"Interval":1000000000,"Retries":30,"Test":["CMD-SHELL","pg_isready"],"Timeout":5000000000},"resources":{"CapAdd":null,"CapDrop":null,"CpuPeriod":0,"CpuQuota":0,"Memory":0,"MemorySwap":0,"NanoCpus":0,"PidsLimit":null,"Privileged":false,"ReadonlyRootfs":false,"SecurityOpt":null,"ShmSize":67108864},"user":"","working_directory":""}}}`

func TestNamedDockerImages(t *testing.T) {
	reference := "example/judge@sha256:" + strings.Repeat("a", 64)
	document := object(t, `{"Id":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","Architecture":"amd64","Os":"linux","Config":{"Env":["MODE=test","LANG=C"],"Entrypoint":["/judge"],"Cmd":["run"],"User":"1000","WorkingDir":"/work","Hostname":"excluded-id","Labels":{"endpoint":"excluded-address"}},"Created":"excluded-time","NetworkSettings":{"IPAddress":"excluded-address"}}`)
	run := object(t, `{"cpus":"2","memory":"4g","read_only":true,"integer":9007199254740993,"null":null}`)
	compute := func(ref any, image map[string]any, run map[string]any) (map[string]any, map[string]any) {
		t.Helper()
		images, settings, err := Services(nil, nil, nil, run, map[string]any{"judge": ref}, func(string) (map[string]any, error) { return image, nil })
		if err != nil {
			t.Fatal(err)
		}
		return images, settings
	}
	extras := map[string]any{"judge": run}
	images, settings := compute(reference, document, extras)
	image := images["images"].(map[string]any)["judge"].(map[string]any)
	if image["reference"] != reference || image["platform_image"] != document["Id"] {
		t.Fatal("reference or platform digest omitted")
	}
	merged := settings["settings"].(map[string]any)["judge"].(map[string]any)
	if !reflect.DeepEqual(merged["run"], run) {
		t.Fatal("effective run settings lost")
	}
	defaults := merged["image"].(map[string]any)
	if !reflect.DeepEqual(defaults["environment"], []string{"LANG=C", "MODE=test"}) || !reflect.DeepEqual(defaults["entrypoint"], []any{"/judge"}) || !reflect.DeepEqual(defaults["command"], []any{"run"}) || defaults["user"] != "1000" || defaults["working_directory"] != "/work" || defaults["architecture"] != "amd64" || defaults["os"] != "linux" {
		t.Fatalf("wrong inspected defaults: %#v", defaults)
	}
	if !reflect.DeepEqual(extras["judge"], run) {
		t.Fatal("mutated caller run map")
	}
	beforeImages, beforeSettings := identityOf(t, images), identityOf(t, settings)
	document["Config"].(map[string]any)["Env"] = []any{"LANG=C", "MODE=test"}
	document["Created"], document["NetworkSettings"] = "different excluded time", map[string]any{"IPAddress": "different excluded address"}
	reorderedImages, reorderedSettings := compute(reference, document, extras)
	if identityOf(t, reorderedImages) != beforeImages || identityOf(t, reorderedSettings) != beforeSettings {
		t.Fatal("ordering/coordinates/metadata affected image inputs")
	}
	encoded, err := inputidentity.Canonical(settings)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "excluded-") {
		t.Fatal("image defaults retained unrelated metadata")
	}
	clone := func(value map[string]any) map[string]any {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return object(t, string(data))
	}
	changedImages, _ := compute(strings.Replace(reference, strings.Repeat("a", 64), strings.Repeat("c", 64), 1), document, extras)
	if identityOf(t, changedImages) == beforeImages {
		t.Fatal("reference digest mutation omitted")
	}
	changed := clone(document)
	changed["Id"] = "sha256:" + strings.Repeat("d", 64)
	changedImages, _ = compute(reference, changed, extras)
	if identityOf(t, changedImages) == beforeImages {
		t.Fatal("platform digest mutation omitted")
	}
	for _, mutation := range []struct {
		field string
		value any
	}{
		{"Env", []any{"MODE=changed"}}, {"Entrypoint", []any{"/other"}}, {"Cmd", []any{"other"}}, {"User", "2000"}, {"WorkingDir", "/other"},
	} {
		changed := clone(document)
		changed["Config"].(map[string]any)[mutation.field] = mutation.value
		_, result := compute(reference, changed, extras)
		if identityOf(t, result) == beforeSettings {
			t.Errorf("image default %s omitted", mutation.field)
		}
	}
	for _, field := range []string{"Architecture", "Os"} {
		changed := clone(document)
		changed[field] = "changed"
		_, result := compute(reference, changed, extras)
		if identityOf(t, result) == beforeSettings {
			t.Errorf("image %s omitted", field)
		}
	}
	for _, mutation := range []struct {
		field string
		value any
	}{{"cpus", "4"}, {"memory", "8g"}, {"read_only", false}, {"integer", json.Number("9007199254740994")}, {"null", map[string]any{}}} {
		changed := clone(run)
		changed[mutation.field] = mutation.value
		_, result := compute(reference, document, map[string]any{"judge": changed})
		if identityOf(t, result) == beforeSettings {
			t.Errorf("run setting %s omitted", mutation.field)
		}
	}
	_, plain := compute(reference, document, nil)
	if !reflect.DeepEqual(plain["settings"].(map[string]any)["judge"], defaults) {
		t.Fatal("defaults-only projection changed")
	}
	for _, value := range []any{"example/judge:latest", "example/judge@sha256:" + strings.Repeat("A", 64), "example/judge@sha256:" + strings.Repeat("a", 63), reference + "\n", "bad name" + reference, "bad\u2003name" + reference, nil} {
		_, _, err := Services(nil, nil, nil, nil, map[string]any{"judge": value}, func(string) (map[string]any, error) { t.Fatal("inspected invalid image reference"); return nil, nil })
		if err == nil || !strings.Contains(err.Error(), "pinned sha256") {
			t.Errorf("invalid reference %q: %v", value, err)
		}
	}
	for _, digest := range []any{"not-a-digest", "sha256:" + strings.Repeat("A", 64), nil} {
		_, _, err := Services(nil, nil, nil, nil, map[string]any{"judge": reference}, func(string) (map[string]any, error) { return map[string]any{"Id": digest}, nil })
		if err == nil || !strings.Contains(err.Error(), "platform sha256") {
			t.Errorf("invalid platform %v: %v", digest, err)
		}
	}
	_, _, err = Services(nil, nil, map[string]any{"judge": nil}, nil, map[string]any{"judge": reference}, func(string) (map[string]any, error) { t.Fatal("inspected duplicate extra image"); return nil, nil })
	if err == nil || !strings.Contains(err.Error(), "duplicate service input: judge") {
		t.Fatalf("duplicate named image: %v", err)
	}
	_, _, err = Services(map[string]any{"judge": map[string]any{"id": "excluded-id"}}, nil, nil, nil, map[string]any{"judge": reference}, func(string) (map[string]any, error) { t.Fatal("inspected duplicate named/job image"); return nil, nil })
	if err == nil || !strings.Contains(err.Error(), "duplicate service input: judge") {
		t.Fatalf("named/job collision: %v", err)
	}
	nullImage := clone(document)
	nullImage["Config"] = map[string]any{"User": nil}
	_, nullSettings := compute(reference, nullImage, nil)
	projected := nullSettings["settings"].(map[string]any)["judge"].(map[string]any)
	if projected["user"] != nil || projected["working_directory"] != "" {
		t.Fatal("null versus absent image defaults changed")
	}
}
