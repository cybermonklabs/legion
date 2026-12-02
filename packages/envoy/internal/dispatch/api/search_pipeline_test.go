package api

import (
	"context"
	"reflect"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// searchPipelineCommit is the build's commit every version test here holds fixed, so each change
// it makes is the setting's alone.
const searchPipelineCommit = "0123456789abcdef0123456789abcdef01234567"

const (
	// searchPipelineQueryDeployment and searchPipelineNextQueryDeployment are the deployments the
	// two embedders send a query to (DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT and
	// DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT), each a Fast deployment beside the Pro one that
	// embeds the passages, which share one space (RC5 of dispatch://INFRA-5538).
	searchPipelineQueryDeployment     = "embed-v-5-fast"
	searchPipelineNextQueryDeployment = "embed-v-5-large-fast"
	// searchPipelineNextFloor is the next embedder's floor, the one fitted for its set (RC7).
	searchPipelineNextFloor = 0.31
	// The quotas the two embedders' services are configured with
	// (DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE and DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE). The
	// current embedder's is no input of the pipeline version and is set here all the same, so
	// the base is a whole configuration.
	searchPipelineTokensPerMinute     = 300_000
	searchPipelineNextTokensPerMinute = 600_000
)

// pipelineKey is key with the deployment its queries go to, the floor search reads its set at
// and the tokens a minute its service is configured with, the three settings of an embedder the
// vector set tests' own keys leave unset.
func pipelineKey(key vectorsets.Key, queryDeployment string, floor float64, tokensPerMinute int) *vectorsets.Key {
	key.QueryDeployment, key.Floor, key.TokensPerMinute = queryDeployment, floor, tokensPerMinute
	return &key
}

// searchPipelineSetup is the embedders the settings test changes one row of: a current embedder
// at main's text, size and floor with a query deployment of its own, and a next embedder beside
// it at another model, query deployment, size, text, floor and quota. Its current key is main's,
// so vectorsets.Register gives it the embeddings store's set and a server of it searches as main
// does; no key names a client, so a search of such a server answers keyword-only, which records
// its pipeline version as every other search does.
var searchPipelineSetup = vectorsets.Setup{
	Current: pipelineKey(mainCurrentKey, searchPipelineQueryDeployment, vectorsets.DefaultFloor, searchPipelineTokensPerMinute),
	Next:    pipelineKey(nextSetKey, searchPipelineNextQueryDeployment, searchPipelineNextFloor, searchPipelineNextTokensPerMinute),
}

// searchPipelineBase is the fixed inputs the version tests change one field of at a time: the
// inputs searchPipelineSetup's keys give a build at searchPipelineCommit.
var searchPipelineBase = searchPipelineInputsOfKeys(searchPipelineCommit, searchPipelineSetup)

// searchPipelineChanges is one change of each input of the pipeline version, by the field it
// changes: the build's commit and each setting search reads. A field added to
// searchPipelineInputs for a new setting search reads adds its row here.
var searchPipelineChanges = map[string]func(*searchPipelineInputs){
	"BuildCommit": func(inputs *searchPipelineInputs) { inputs.BuildCommit = "fedcba9876543210fedcba9876543210fedcba98" },
	"EmbedderIdentity": func(inputs *searchPipelineInputs) {
		inputs.EmbedderIdentity = "azure:example.openai.azure.com/text-embedding-3-large"
	},
	"EmbedderQueryDeployment": func(inputs *searchPipelineInputs) { inputs.EmbedderQueryDeployment = "embed-v-5-fast-2" },
	"EmbedderSize":            func(inputs *searchPipelineInputs) { inputs.EmbedderSize = 1024 },
	"EmbedderTextVersion":     func(inputs *searchPipelineInputs) { inputs.EmbedderTextVersion = 2 },
	"EmbedderFloor":           func(inputs *searchPipelineInputs) { inputs.EmbedderFloor = 0.3 },
	"NextEmbedderIdentity": func(inputs *searchPipelineInputs) {
		inputs.NextEmbedderIdentity = "azure:other.services.ai.azure.com/embed-v-5-0"
	},
	"NextEmbedderQueryDeployment": func(inputs *searchPipelineInputs) {
		inputs.NextEmbedderQueryDeployment = "embed-v-5-large-fast-2"
	},
	"NextEmbedderSize":        func(inputs *searchPipelineInputs) { inputs.NextEmbedderSize = 768 },
	"NextEmbedderTextVersion": func(inputs *searchPipelineInputs) { inputs.NextEmbedderTextVersion = 1 },
	"NextEmbedderFloor":       func(inputs *searchPipelineInputs) { inputs.NextEmbedderFloor = 0.4 },
	"NextEmbedderTokensPerMinute": func(inputs *searchPipelineInputs) {
		inputs.NextEmbedderTokensPerMinute = searchPipelineNextTokensPerMinute / 2
	},
}

// The pipeline version reads every input: walked by reflect, each field of searchPipelineInputs
// has a row of searchPipelineChanges, and the base with that one field changed, and no other, has
// another version than the base. A field with no row fails, and so does a row naming no field.
func TestEachPipelineInputChangesTheVersion(t *testing.T) {
	t.Parallel()
	fields := reflect.TypeFor[searchPipelineInputs]()
	base := reflect.ValueOf(searchPipelineBase)
	for index := range fields.NumField() {
		name := fields.Field(index).Name
		change, held := searchPipelineChanges[name]
		if !held {
			t.Errorf("the pipeline input %s has no row of searchPipelineChanges: a change of it alone is not shown to change the version", name)
			continue
		}
		changed := searchPipelineBase
		change(&changed)
		for other := range fields.NumField() {
			same := reflect.DeepEqual(base.Field(other).Interface(), reflect.ValueOf(changed).Field(other).Interface())
			if (other == index) == same {
				t.Errorf("the row of %s changes %s: want it to change its own field and no other", name, fields.Field(other).Name)
			}
		}
		if searchPipelineVersion(changed) == searchPipelineVersion(searchPipelineBase) {
			t.Errorf("a change of %s alone leaves the pipeline version %s", name, searchPipelineVersion(searchPipelineBase))
		}
	}
	for name := range searchPipelineChanges {
		if _, field := fields.FieldByName(name); !field {
			t.Errorf("searchPipelineChanges holds a row of %s, which is no field of searchPipelineInputs", name)
		}
	}
}

// searchEmbedderSetting is one row of the spec's table of settings that search reads (RC5 of
// dispatch://INFRA-5538), by the rows that name it, with the change of the configured embedders
// it stands for. recorded says the test also runs a server of the changed setting and reads the
// version the record of a search on it names.
type searchEmbedderSetting struct {
	rows     string
	change   func(vectorsets.Setup) vectorsets.Setup
	recorded bool
}

// withCurrentKey is setup with change made to a copy of its current embedder's key, so the base
// setup every row shares is never changed.
func withCurrentKey(setup vectorsets.Setup, change func(*vectorsets.Key)) vectorsets.Setup {
	key := *setup.Current
	change(&key)
	setup.Current = &key
	return setup
}

// withNextKey is setup with change made to a copy of its next embedder's key.
func withNextKey(setup vectorsets.Setup, change func(*vectorsets.Key)) vectorsets.Setup {
	key := *setup.Next
	change(&key)
	setup.Next = &key
	return setup
}

// searchEmbedderSettings is one change of each setting of an embedder the pipeline version
// names: the current embedder's identity, query deployment, size, text version and floor, the
// next embedder's own five, and the next embedder's tokens a minute. The current embedder's
// tokens a minute has no row: it is no input, which the test holds to below
// (searchPipelineInputs).
var searchEmbedderSettings = []searchEmbedderSetting{
	{rows: "DISPATCH_EMBEDDER, DISPATCH_AZURE_EMBED_ENDPOINT and DISPATCH_AZURE_EMBED_DEPLOYMENT, the current embedder's identity",
		change: func(setup vectorsets.Setup) vectorsets.Setup {
			return withCurrentKey(setup, func(key *vectorsets.Key) {
				key.Identity = "azure:embed.example.services.ai.azure.com/embed-v-5-pro"
			})
		}},
	{rows: "DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT", recorded: true,
		change: func(setup vectorsets.Setup) vectorsets.Setup {
			return withCurrentKey(setup, func(key *vectorsets.Key) { key.QueryDeployment = "embed-v-5-fast-2" })
		}},
	{rows: "DISPATCH_EMBED_SIZE", change: func(setup vectorsets.Setup) vectorsets.Setup {
		return withCurrentKey(setup, func(key *vectorsets.Key) { key.Dimension = 1024 })
	}},
	{rows: "DISPATCH_EMBED_TEXT_VERSION", change: func(setup vectorsets.Setup) vectorsets.Setup {
		return withCurrentKey(setup, func(key *vectorsets.Key) { key.TextVersion = itemblocks.TextTwo })
	}},
	{rows: "DISPATCH_EMBED_FLOOR", recorded: true, change: func(setup vectorsets.Setup) vectorsets.Setup {
		return withCurrentKey(setup, func(key *vectorsets.Key) { key.Floor = 0.3 })
	}},
	{rows: "DISPATCH_NEXT_EMBEDDER, DISPATCH_NEXT_AZURE_EMBED_ENDPOINT and DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT, the next embedder's identity",
		change: func(setup vectorsets.Setup) vectorsets.Setup {
			return withNextKey(setup, func(key *vectorsets.Key) {
				key.Identity = "azure:other.services.ai.azure.com/embed-v-5-0"
			})
		}},
	{rows: "DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT", change: func(setup vectorsets.Setup) vectorsets.Setup {
		return withNextKey(setup, func(key *vectorsets.Key) { key.QueryDeployment = "embed-v-5-large-fast-2" })
	}},
	{rows: "DISPATCH_NEXT_EMBED_SIZE", change: func(setup vectorsets.Setup) vectorsets.Setup {
		return withNextKey(setup, func(key *vectorsets.Key) { key.Dimension = 768 })
	}},
	{rows: "DISPATCH_NEXT_EMBED_TEXT_VERSION", change: func(setup vectorsets.Setup) vectorsets.Setup {
		return withNextKey(setup, func(key *vectorsets.Key) { key.TextVersion = itemblocks.TextOne })
	}},
	{rows: "DISPATCH_NEXT_EMBED_FLOOR", change: func(setup vectorsets.Setup) vectorsets.Setup {
		return withNextKey(setup, func(key *vectorsets.Key) { key.Floor = 0.4 })
	}},
	{rows: "DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE", recorded: true, change: func(setup vectorsets.Setup) vectorsets.Setup {
		return withNextKey(setup, func(key *vectorsets.Key) { key.TokensPerMinute = searchPipelineNextTokensPerMinute / 2 })
	}},
}

// recordedPipelineVersion is the pipeline version the record of one search names, on a server
// built at searchPipelineCommit whose process registered setup, over a database of its own. The
// search is a keyword-only one, no key of these setups naming a client: the version is the
// server's own, computed once when it registers, and every search it handles records it.
func recordedPipelineVersion(t *testing.T, what string, setup vectorsets.Setup) string {
	t.Helper()
	database := storetest.Open(t)
	sets, err := vectorsets.Register(context.Background(), database, setup)
	if err != nil {
		t.Fatalf("register the vector sets of %s: %v", what, err)
	}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, vectorSets: sets, buildCommit: searchPipelineCommit})
	id := searchIDOf(t, "a search of "+what, serveSearch(handler, searchAs("/api/v1/search?q=lighthouse", "alice", "")))
	served.detached.wait()
	return oneSearchRecord(t, database, "id = $1::uuid", id).PipelineVersion
}

// RC5 and the check cc-version: each setting of an embedder the pipeline version names changes
// that version, one setting at a time with the build's commit fixed. A change of the floor
// alone, of the query deployment alone and of the next embedder's tokens a minute alone also
// change the version that the record of a search names, read from a server of each.
func TestEachEmbedderSettingChangesThePipelineVersion(t *testing.T) {
	t.Parallel()
	base := searchPipelineVersion(searchPipelineBase)
	recorded := ""
	for _, setting := range searchEmbedderSettings {
		changed := searchPipelineInputsOfKeys(searchPipelineCommit, setting.change(searchPipelineSetup))
		if changed == searchPipelineBase {
			t.Errorf("a change of %s reaches no input of the pipeline version: the inputs are %+v either way", setting.rows, changed)
			continue
		}
		if version := searchPipelineVersion(changed); version == base {
			t.Errorf("a change of %s alone leaves the pipeline version %s", setting.rows, base)
		}
		if !setting.recorded {
			continue
		}
		if recorded == "" {
			recorded = recordedPipelineVersion(t, "the configured embedders", searchPipelineSetup)
			if recorded != base {
				t.Fatalf("a search records the pipeline version %s, want %s, the version of the embedders its process registered", recorded, base)
			}
		}
		got := recordedPipelineVersion(t, "the embedders with "+setting.rows+" changed", setting.change(searchPipelineSetup))
		if got == recorded {
			t.Errorf("with %s changed a search still records the pipeline version %s", setting.rows, recorded)
		}
		if want := searchPipelineVersion(changed); got != want {
			t.Errorf("with %s changed a search records the pipeline version %s, want %s, the version of the changed settings", setting.rows, got, want)
		}
	}
	// The current embedder's tokens a minute is left out, by the decision of the issue's
	// architect (dispatch://INFRA-5538/comment/0a0058bc-113b-4808-af01-93184da04c3d): RC5 names
	// the next embedder's rows whole and not that one, and no search reads it.
	ownQuota := withCurrentKey(searchPipelineSetup, func(key *vectorsets.Key) { key.TokensPerMinute = searchPipelineTokensPerMinute / 2 })
	if version := searchPipelineVersion(searchPipelineInputsOfKeys(searchPipelineCommit, ownQuota)); version != base {
		t.Errorf("a change of DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE alone gives the pipeline version %s, want %s: no search reads the current embedder's quota", version, base)
	}
}

// Equal inputs give one version, however they were built, and a version is 16 lower-case hex
// characters. The inputs written out here are what searchPipelineSetup's keys give, field by
// field: each setting of the current embedder and of the next one reaches its own input.
func TestEqualPipelineInputsGiveOneVersion(t *testing.T) {
	t.Parallel()
	again := searchPipelineInputs{
		BuildCommit:                 searchPipelineCommit,
		EmbedderIdentity:            embed.BedrockModel,
		EmbedderQueryDeployment:     searchPipelineQueryDeployment,
		EmbedderSize:                embed.DefaultDimension,
		EmbedderTextVersion:         1,
		EmbedderFloor:               vectorsets.DefaultFloor,
		NextEmbedderIdentity:        nextSetIdentity,
		NextEmbedderQueryDeployment: searchPipelineNextQueryDeployment,
		NextEmbedderSize:            nextSetSize,
		NextEmbedderTextVersion:     2,
		NextEmbedderFloor:           searchPipelineNextFloor,
		NextEmbedderTokensPerMinute: searchPipelineNextTokensPerMinute,
	}
	if again != searchPipelineBase {
		t.Fatalf("the inputs of the test's embedders are %+v, want %+v, the settings those keys name", searchPipelineBase, again)
	}
	if first, second := searchPipelineVersion(searchPipelineBase), searchPipelineVersion(again); first != second {
		t.Fatalf("two equal inputs give the versions %s and %s, want one", first, second)
	}
	for _, inputs := range []searchPipelineInputs{searchPipelineBase, {}} {
		if version := searchPipelineVersion(inputs); !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(version) {
			t.Errorf("the version of %+v is %q, want 16 lower-case hex characters", inputs, version)
		}
	}
}

// A search's record names the pipeline version of the server that ran it: on a server stamped
// with a commit and running fakeEmbedder, the version of that commit and of the embedder its
// process registered, at main's size, text version and floor.
func TestASearchRecordsThePipelineVersionOfItsServer(t *testing.T) {
	t.Parallel()
	const commit = "89abcdef0123456789abcdef0123456789abcdef"
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{buildCommit: commit, embedder: &fakeEmbedder{}})
	createInteractionIssue(t, handler, "PIPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	id := searchIDOf(t, "a search on a stamped server", serveSearch(handler, searchAs("/api/v1/search?q=lighthouse", "alice", "")))
	served.detached.wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	want := searchPipelineVersion(searchPipelineInputs{
		BuildCommit: commit, EmbedderIdentity: embed.BedrockModel, EmbedderSize: embed.DefaultDimension,
		EmbedderTextVersion: 1, EmbedderFloor: vectorsets.DefaultFloor,
	})
	if record.PipelineVersion != want {
		t.Fatalf("the record names the pipeline version %q, want %q, the version of the server's commit, embedder and text", record.PipelineVersion, want)
	}
	if other := searchPipelineVersion(searchPipelineInputs{}); record.PipelineVersion == other {
		t.Fatalf("the record names %q, the version of an unstamped server with no embedder", other)
	}
}
