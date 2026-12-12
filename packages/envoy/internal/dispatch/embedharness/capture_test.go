package embedharness

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// The variables that configure a run of TestCaptureServiceAnswers, which
// packages/envoy/scripts/embed-capture.sh sets from its arguments. No server process reads any
// of them.
const (
	// captureEnv turns TestCaptureServiceAnswers on.
	captureEnv = "DISPATCH_EMBED_CAPTURE"
	// captureOutEnv is the directory the fixtures are written into, one directory a candidate.
	captureOutEnv = "DISPATCH_EMBED_CAPTURE_OUT"
	// captureCandidatesEnv is the candidates, one a line (parseCaptureCandidate).
	captureCandidatesEnv = "DISPATCH_EMBED_CAPTURE_CANDIDATES"
	// captureBurstCallsEnv and captureBurstConcurrencyEnv bound the burst that draws a throttled
	// answer: at most that many calls, that many at once.
	captureBurstCallsEnv       = "DISPATCH_EMBED_CAPTURE_BURST_CALLS"
	captureBurstConcurrencyEnv = "DISPATCH_EMBED_CAPTURE_BURST_CONCURRENCY"
)

const (
	defaultBurstCalls       = 1000
	defaultBurstConcurrency = 32
	// captureCallBound bounds one call of the capture, a burst's included.
	captureCallBound = 2 * time.Minute
	// captureBodyLimit bounds how much of an answer is read: far past any answer of the shapes
	// asked for, a passage batch's vectors included.
	captureBodyLimit = 64 << 20
	// fillerShown is the longest text a fixture records as it was sent: a longer one, a burst's
	// or a text past a model's limit, is the filler of fillerWords, and the fixture records it
	// as its length in runes (fillerText).
	fillerShown = 1000
	// googleMetadata is the metadata server a builds Job's pod reads its Google identity's token
	// and its project from.
	googleMetadata = "http://metadata.google.internal/computeMetadata/v1"
)

// The shapes of a candidate's answers, each a fixture file <candidate>/<shape>.json: a success
// answer for one query and for a batch of passages at the asked size, the throttled answer, and
// the answer to an input past the model's limit. A burst's answer of another failed status is
// burst-<status>.json beside them.
const (
	shapeQuery     = "query"
	shapePassages  = "passages"
	shapeThrottled = "throttled"
	shapeOverLimit = "over-limit"
)

// captureQuery and capturePassages are the texts of the two success shapes, and captureTitle a
// passage's title where a form takes one. They are the fixtures' own, and no deployment's.
const (
	captureQuery = "Where is my parcel?"
	captureTitle = "Parcel tracking"
)

var capturePassages = []string{
	"Parcels are scanned at the depot each morning before the vans are loaded.",
	"A delivery that finds nobody home is left at the nearest pickup point.",
	"Tracking numbers start with the depot's two-letter code.",
}

// fillerWords is the vocabulary a burst's texts and a text past a model's limit repeat: common
// English words, about one token each by any of the candidates' tokenizers [INFERENCE: no
// tokenizer was run on them].
var fillerWords = []string{"parcel", "delivery", "route"}

// filler is words words of fillerWords, joined by spaces.
func filler(words int) string {
	var text strings.Builder
	for index := range words {
		if index > 0 {
			text.WriteByte(' ')
		}
		text.WriteString(fillerWords[index%len(fillerWords)])
	}
	return text.String()
}

// fillerRunes is filler cut to about runes runes, at a word's end.
func fillerRunes(runes int) string {
	return filler(max(runes/7, 1))
}

// fillerText is how a fixture records a text: as it was sent, or, past fillerShown runes, as its
// length, since every such text is filler.
func fillerText(text string) string {
	if runes := utf8.RuneCountInString(text); runes > fillerShown {
		return fmt.Sprintf("<filler: %d runes of %q repeated>", runes, strings.Join(fillerWords, " "))
	}
	return text
}

// qwenQueryInstruction is Qwen3-Embedding's instruction before a query, from its model card
// (huggingface.co/Qwen/Qwen3-Embedding-8B); a passage carries none.
const qwenQueryInstruction = "Instruct: Given a web search query, retrieve relevant passages that answer the query\nQuery: "

// captureCandidate is one candidate of a capture, as a line of embed-capture.sh's --candidate
// gives it (parseCaptureCandidate). Endpoint, Deployment and EndpointID are the deployment's own
// names, which INFRA-5539 holds and the repository does not: a fixture records each as a
// placeholder (capturer.values).
type captureCandidate struct {
	Name, Form                       string
	Endpoint, Deployment, EndpointID string
	Location, Model                  string
	Size, LimitTokens                int
	// QueriesOnly is a deployment that serves queries alone, as Cohere Embed v5 Fast does: its
	// passages shape is not asked for, and its burst and its long text are queries.
	QueriesOnly bool
	// AskSize is whether the request asks for Size; false leaves the field out, for an endpoint
	// that refuses it, whose vectors a client then cuts itself.
	AskSize bool
}

// captureForm is the documented request of one service: who signs it, how many texts a call
// takes, the defaults of a candidate of it, and the URL and body of one call.
type captureForm struct {
	// required is the keys a candidate of the form must give, beyond name and form.
	required []string
	// google says the call is signed with the Job's Google identity's token; otherwise with the
	// keyless Azure sign-in.
	google bool
	// oneText says the service takes one text a call, so the passages shape is one call a passage.
	oneText bool
	// burstTexts and burstRunes are one call of the burst: that many texts of about that many
	// runes, the largest call a client of the form sends.
	burstTexts, burstRunes int
	size, limitTokens      int
	model                  string
	// request is one call of texts as input: its URL and body, each name of the deployment
	// written by name (the value sent, or a fixture's placeholder).
	request func(c captureCandidate, name func(string) string, host string, texts []string, input embed.InputType) (string, any)
}

// vertexPath is the path of a publisher model's method on Vertex AI.
func vertexPath(c captureCandidate, name func(string) string, method string) string {
	return "/v1/projects/" + name("project") + "/locations/" + c.Location + "/publishers/google/models/" + c.Model + ":" + method
}

// sized adds the asked size to body under key, where the candidate asks for it.
func sized(c captureCandidate, body map[string]any, key string) map[string]any {
	if c.AskSize {
		body[key] = c.Size
	}
	return body
}

// captureForms is each service's documented request, by the form a candidate names:
//
//   - cohere-azure, Cohere Embed on Azure AI Foundry, as embed.AzureClient sends it
//     (embed/azure.go): input_type query or document, dimensions, float encoding, up to 96 texts
//     and 320,000 bytes a call; the limit is Cohere Embed v4's context of 128,000 tokens
//     [INFERENCE: Embed v5's is not documented where this was written].
//   - gemini-001, Gemini Embedding 001 on Vertex AI's predict method: the task types
//     RETRIEVAL_QUERY and RETRIEVAL_DOCUMENT, outputDimensionality, one text a call of up to
//     2,048 tokens (Vertex AI, "Get text embeddings").
//   - gemini-2, Gemini Embedding 2 on Vertex AI's embedContent method: no task type, a query as
//     `task: search result | query: ` and a passage as `title: ... | text: `, one text a call of
//     up to 8,192 tokens (Vertex AI, "Get multimodal embeddings"); outputDimensionality at the
//     top of the body [INFERENCE: the page shows it as the SDK's output_dimensionality].
//   - qwen3-tei, Qwen3-Embedding on its dedicated Vertex AI endpoint, Text Embeddings Inference
//     in Model Garden's container: instances of inputs, the query instruction before a query,
//     up to 32 texts and 32,768 tokens a call (INFRA-5539's Design) [INFERENCE: the container's
//     form, and that it takes dimensions per instance].
//   - voyage, Voyage 4 or voyage-4-large on its Vertex AI endpoint, posted to the URL the
//     candidate gives whole, with the body of the hosted Voyage API's /embeddings: input_type
//     query or document, output_dimension, the model's name, the queue's batch of up to 96 texts
//     a call; 32,000 tokens a text [INFERENCE: the hosted API's body and limits, and no route is
//     assumed, since no Voyage endpoint stands yet].
var captureForms = map[string]captureForm{
	"cohere-azure": {
		required: []string{"endpoint", "deployment"}, burstTexts: 96, burstRunes: 3200, size: 1536, limitTokens: 128000,
		request: func(c captureCandidate, name func(string) string, _ string, texts []string, input embed.InputType) (string, any) {
			return name("endpoint") + "/embeddings?api-version=2024-05-01-preview", sized(c, map[string]any{
				"model": name("deployment"), "input": texts, "input_type": map[embed.InputType]string{embed.InputQuery: "query", embed.InputDocument: "document"}[input],
				"encoding_format": "float",
			}, "dimensions")
		},
	},
	"gemini-001": {
		required: []string{"location"}, google: true, oneText: true, burstTexts: 1, burstRunes: 8000, size: 1536, limitTokens: 2048,
		model: "gemini-embedding-001",
		request: func(c captureCandidate, name func(string) string, host string, texts []string, input embed.InputType) (string, any) {
			task := map[embed.InputType]string{embed.InputQuery: "RETRIEVAL_QUERY", embed.InputDocument: "RETRIEVAL_DOCUMENT"}[input]
			instances := make([]map[string]any, len(texts))
			for index, text := range texts {
				instances[index] = map[string]any{"content": text, "task_type": task}
			}
			return host + vertexPath(c, name, "predict"), map[string]any{"instances": instances, "parameters": sized(c, map[string]any{}, "outputDimensionality")}
		},
	},
	"gemini-2": {
		required: []string{"location"}, google: true, oneText: true, burstTexts: 1, burstRunes: 30000, size: 1536, limitTokens: 8192,
		model: "gemini-embedding-2",
		request: func(c captureCandidate, name func(string) string, host string, texts []string, input embed.InputType) (string, any) {
			parts := make([]map[string]any, len(texts))
			for index, text := range texts {
				if input == embed.InputQuery {
					text = "task: search result | query: " + text
				} else {
					text = "title: " + captureTitle + " | text: " + text
				}
				parts[index] = map[string]any{"text": text}
			}
			return host + vertexPath(c, name, "embedContent"), sized(c, map[string]any{"content": map[string]any{"parts": parts}}, "outputDimensionality")
		},
	},
	"qwen3-tei": {
		required: []string{"endpoint", "endpoint_id", "location"}, google: true, burstTexts: 32, burstRunes: 4000, size: 1536, limitTokens: 32768,
		request: func(c captureCandidate, name func(string) string, _ string, texts []string, input embed.InputType) (string, any) {
			instances := make([]map[string]any, len(texts))
			for index, text := range texts {
				if input == embed.InputQuery {
					text = qwenQueryInstruction + text
				}
				instances[index] = sized(c, map[string]any{"inputs": text}, "dimensions")
			}
			return name("endpoint") + "/v1/projects/" + name("project") + "/locations/" + c.Location + "/endpoints/" + name("endpoint_id") + ":predict",
				map[string]any{"instances": instances}
		},
	},
	"voyage": {
		required: []string{"endpoint", "model"}, google: true, burstTexts: 96, burstRunes: 3200, size: 1024, limitTokens: 32000,
		request: func(c captureCandidate, name func(string) string, _ string, texts []string, input embed.InputType) (string, any) {
			return name("endpoint"), sized(c, map[string]any{
				"model": c.Model, "input": texts, "input_type": map[embed.InputType]string{embed.InputQuery: "query", embed.InputDocument: "document"}[input],
			}, "output_dimension")
		},
	},
}

// parseCaptureCandidate reads one candidate: comma-separated key=value pairs, the keys name (a
// directory name, as candidateName allows), form (captureForms), endpoint, deployment,
// endpoint_id, location, model, size, limit_tokens, inputs (both, the default, or queries) and
// ask_size (true, the default, or false). It refuses a key it does not know or that repeats, a
// form it does not know, a key the form needs that is missing, and a number that is no positive
// whole number.
func parseCaptureCandidate(line string) (captureCandidate, error) {
	values := map[string]string{}
	for _, pair := range strings.Split(line, ",") {
		key, value, found := strings.Cut(strings.TrimSpace(pair), "=")
		if _, repeated := values[key]; !found || repeated {
			return captureCandidate{}, fmt.Errorf("capture candidate %q: expected key=value pairs, each key once", line)
		}
		if !slices.Contains([]string{"name", "form", "endpoint", "deployment", "endpoint_id", "location", "model", "size", "limit_tokens", "inputs", "ask_size"}, key) {
			return captureCandidate{}, fmt.Errorf("capture candidate %q: unknown key %s", line, key)
		}
		values[key] = value
	}
	form, known := captureForms[values["form"]]
	if !known {
		return captureCandidate{}, fmt.Errorf("capture candidate %q: form %q (expected one of %s)", line, values["form"], strings.Join(slices.Sorted(maps.Keys(captureForms)), ", "))
	}
	if !candidateName.MatchString(values["name"]) {
		return captureCandidate{}, fmt.Errorf("capture candidate %q: expected a name of letters, digits, underscores and hyphens", line)
	}
	for _, key := range form.required {
		if values[key] == "" {
			return captureCandidate{}, fmt.Errorf("capture candidate %s: form %s needs %s", values["name"], values["form"], key)
		}
	}
	candidate := captureCandidate{
		Name: values["name"], Form: values["form"], Endpoint: strings.TrimRight(values["endpoint"], "/"), Deployment: values["deployment"],
		EndpointID: values["endpoint_id"], Location: values["location"], Model: cmp.Or(values["model"], form.model),
		Size: form.size, LimitTokens: form.limitTokens, AskSize: true,
	}
	var err error
	if value, given := values["size"]; given {
		if candidate.Size, err = positive(value); err != nil {
			return captureCandidate{}, fmt.Errorf("capture candidate %s: size: %w", candidate.Name, err)
		}
	}
	if value, given := values["limit_tokens"]; given {
		if candidate.LimitTokens, err = positive(value); err != nil {
			return captureCandidate{}, fmt.Errorf("capture candidate %s: limit_tokens: %w", candidate.Name, err)
		}
	}
	switch values["inputs"] {
	case "", "both":
	case "queries":
		candidate.QueriesOnly = true
	default:
		return captureCandidate{}, fmt.Errorf("capture candidate %s: inputs %q (expected both or queries)", candidate.Name, values["inputs"])
	}
	if value, given := values["ask_size"]; given {
		if candidate.AskSize, err = strconv.ParseBool(value); err != nil {
			return captureCandidate{}, fmt.Errorf("capture candidate %s: ask_size: %w", candidate.Name, err)
		}
	}
	return candidate, nil
}

// captureDeps is what a capture calls through: the HTTP client, the two sign-ins, the Google
// project the Vertex AI paths name, and the host of a Vertex AI location.
type captureDeps struct {
	http                    *http.Client
	azure                   embed.TokenSource
	google                  embed.TokenSource
	project, projectNumber  string
	vertexHost              func(location string) string
	burstCalls, concurrency int
}

// vertexHostOf is the host Vertex AI answers a location on: aiplatform.googleapis.com for
// global, and <location>-aiplatform.googleapis.com for a region.
func vertexHostOf(location string) string {
	if location == "global" {
		return "https://aiplatform.googleapis.com"
	}
	return "https://" + location + "-aiplatform.googleapis.com"
}

// metadataTokens is the Job's Google identity's access token, read from the metadata server and
// kept until a minute before it expires.
type metadataTokens struct {
	http    *http.Client
	mu      sync.Mutex
	token   string
	expires time.Time
}

// Token answers the token, reading a new one where the one held is near its end.
func (m *metadataTokens) Token(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.token != "" && time.Until(m.expires) > time.Minute {
		return m.token, nil
	}
	body, err := metadataRead(ctx, m.http, "/instance/service-accounts/default/token")
	if err != nil {
		return "", err
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.AccessToken == "" {
		return "", errors.New("the metadata server's token answer holds no access token")
	}
	m.token, m.expires = answer.AccessToken, time.Now().Add(time.Duration(answer.ExpiresIn)*time.Second)
	return m.token, nil
}

// metadataRead is one read of the metadata server.
func metadataRead(ctx context.Context, client *http.Client, path string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, googleMetadata+path, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Metadata-Flavor", "Google")
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("read the metadata server's %s: %w", path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil || response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read the metadata server's %s: HTTP %s, %v", path, response.Status, err)
	}
	return body, nil
}

// capturedRequest is a call as a fixture records it: every name of the deployment a placeholder,
// and every text past fillerShown runes its length (fillerText).
type capturedRequest struct {
	Method string          `json:"method"`
	URL    string          `json:"url"`
	Body   json.RawMessage `json:"body"`
}

// capturedAnswer is the service's answer as a fixture records it: its status, the headers a
// client reads (capturedHeaders), how long it took, and its body, every name of the deployment a
// placeholder: the JSON it answered, or, for a body that is no JSON, its text as a JSON string.
type capturedAnswer struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	TookMS  int64             `json:"took_ms"`
	Body    json.RawMessage   `json:"body"`
}

// capturedHeaders are the answer headers a fixture keeps: the body's type and a throttle's wait.
var capturedHeaders = []string{"Content-Type", "Retry-After", "Retry-After-Ms"}

// exchange is one call and its answer.
type exchange struct {
	Request capturedRequest `json:"request"`
	Answer  capturedAnswer  `json:"answer"`
}

// burstRecord is how a throttled answer was drawn: the calls sent, at most concurrency at once,
// each of texts texts of about runes runes, and how many answers came back with each status.
type burstRecord struct {
	Calls       int            `json:"calls"`
	Concurrency int            `json:"concurrency"`
	Texts       int            `json:"texts"`
	Runes       int            `json:"runes"`
	Statuses    map[string]int `json:"statuses"`
}

// captureFixture is one fixture file: the candidate, its form, the shape, the asked size, the
// input type of its calls, the placeholders its requests hold, and its calls.
type captureFixture struct {
	Candidate    string       `json:"candidate"`
	Form         string       `json:"form"`
	Shape        string       `json:"shape"`
	Size         int          `json:"size"`
	Input        string       `json:"input"`
	CapturedAt   string       `json:"captured_at"`
	Placeholders []string     `json:"placeholders"`
	Exchanges    []exchange   `json:"exchanges"`
	Burst        *burstRecord `json:"burst,omitempty"`
}

// capturer is the capture of one candidate.
type capturer struct {
	deps      captureDeps
	candidate captureCandidate
	form      captureForm
	// values is each name of the deployment by its placeholder's name: what a request is sent
	// with, and what every fixture holds as {name} in its place.
	values map[string]string
}

func newCapturer(deps captureDeps, candidate captureCandidate) *capturer {
	values := map[string]string{"endpoint": candidate.Endpoint, "deployment": candidate.Deployment, "endpoint_id": candidate.EndpointID}
	form := captureForms[candidate.Form]
	if form.google {
		values["project"], values["project_number"] = deps.project, deps.projectNumber
	}
	for name, value := range values {
		if value == "" {
			delete(values, name)
		}
	}
	return &capturer{deps: deps, candidate: candidate, form: form, values: values}
}

// sent is a name of the deployment as a request is sent with it, and shown as a fixture holds it.
func (c *capturer) sent(name string) string  { return c.values[name] }
func (c *capturer) shown(name string) string { return "{" + name + "}" }

// redacted is text with each name of the deployment in its placeholder's place, the longest
// first, so that a name holding another is replaced whole.
func (c *capturer) redacted(text string) string {
	names := slices.Collect(maps.Keys(c.values))
	slices.SortFunc(names, func(a, b string) int { return len(c.values[b]) - len(c.values[a]) })
	for _, name := range names {
		text = strings.ReplaceAll(text, c.values[name], c.shown(name))
	}
	return text
}

// placeholders is the placeholders a fixture of the candidate holds, in order.
func (c *capturer) placeholders() []string {
	shown := make([]string, 0, len(c.values))
	for _, name := range slices.Sorted(maps.Keys(c.values)) {
		shown = append(shown, c.shown(name))
	}
	return shown
}

// host is the host a publisher model's call goes to.
func (c *capturer) host() string {
	if c.candidate.Location == "" {
		return ""
	}
	return c.deps.vertexHost(c.candidate.Location)
}

// call sends one call of texts as input and answers it as a fixture records it. A call that
// gets no answer is an error, and no fixture.
func (c *capturer) call(ctx context.Context, texts []string, input embed.InputType) (exchange, error) {
	target, body := c.form.request(c.candidate, c.sent, c.host(), texts, input)
	shownTexts := make([]string, len(texts))
	for index, text := range texts {
		shownTexts[index] = fillerText(text)
	}
	shownTarget, shownBody := c.form.request(c.candidate, c.shown, c.redacted(c.host()), shownTexts, input)
	payload, err := json.Marshal(body)
	if err != nil {
		return exchange{}, err
	}
	recorded, err := plainJSON(shownBody)
	if err != nil {
		return exchange{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, captureCallBound)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return exchange{}, fmt.Errorf("build the request: %s", c.redacted(err.Error()))
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	tokens := c.deps.azure
	if c.form.google {
		tokens = c.deps.google
	}
	if tokens == nil {
		return exchange{}, errors.New("no sign-in for this form: the Azure form needs the three --azure options, a Vertex AI form the Job's Google identity")
	}
	token, err := tokens.Token(ctx)
	if err != nil {
		return exchange{}, fmt.Errorf("sign in: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	started := time.Now()
	response, err := c.deps.http.Do(request)
	if err != nil {
		// net/http quotes the URL, which holds names of the deployment.
		return exchange{}, fmt.Errorf("the call: %s", c.redacted(err.Error()))
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, captureBodyLimit))
	took := time.Since(started)
	if err != nil {
		return exchange{}, fmt.Errorf("read the answer: %s", c.redacted(err.Error()))
	}
	answer := capturedAnswer{Status: response.StatusCode, TookMS: took.Milliseconds(), Headers: map[string]string{}}
	for _, header := range capturedHeaders {
		if value := response.Header.Get(header); value != "" {
			answer.Headers[strings.ToLower(header)] = c.redacted(value)
		}
	}
	if text := c.redacted(string(raw)); json.Valid([]byte(text)) {
		answer.Body = json.RawMessage(text)
	} else if answer.Body, err = plainJSON(text); err != nil {
		return exchange{}, err
	}
	return exchange{Request: capturedRequest{Method: http.MethodPost, URL: shownTarget, Body: recorded}, Answer: answer}, nil
}

// plainJSON is value as JSON with no HTML escaping, so that a fixture reads as the service wrote
// its answer, a placeholder's braces and a filler's marks included.
func plainJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

// inputOf is the input type of the candidate's passages shape, its burst and its long text:
// queries for a deployment that serves queries alone.
func (c *capturer) inputOf() embed.InputType {
	if c.candidate.QueriesOnly {
		return embed.InputQuery
	}
	return embed.InputDocument
}

// fixture is a fixture of shape with the candidate's facts.
func (c *capturer) fixture(shape string, input embed.InputType, exchanges ...exchange) captureFixture {
	return captureFixture{
		Candidate: c.candidate.Name, Form: c.candidate.Form, Shape: shape, Size: c.candidate.Size,
		Input:      map[embed.InputType]string{embed.InputQuery: "query", embed.InputDocument: "document"}[input],
		CapturedAt: time.Now().UTC().Format(time.RFC3339), Placeholders: c.placeholders(), Exchanges: exchanges,
	}
}

// burst sends calls of the form's largest batch, at most the deps' concurrency at once and their
// burstCalls in all, until one is answered 429, and answers that call, the first call answered
// each other failed status, and the record of the burst. No 429 in the whole burst is an error,
// with the record.
func (c *capturer) burst(ctx context.Context) (throttled exchange, others map[int]exchange, record burstRecord, err error) {
	input := c.inputOf()
	texts := make([]string, c.form.burstTexts)
	for index := range texts {
		texts[index] = fillerRunes(c.form.burstRunes)
	}
	record = burstRecord{Concurrency: c.deps.concurrency, Texts: len(texts), Runes: utf8.RuneCountInString(texts[0]), Statuses: map[string]int{}}
	others = map[int]exchange{}
	var (
		issued, sent atomic.Int64
		stop         atomic.Bool
		mu           sync.Mutex
		got          *exchange
		failures     int
		firstFailure error
		workers      sync.WaitGroup
	)
	for range c.deps.concurrency {
		workers.Go(func() {
			for !stop.Load() && int(issued.Add(1)) <= c.deps.burstCalls {
				answered, err := c.call(ctx, texts, input)
				sent.Add(1)
				mu.Lock()
				switch {
				case err != nil:
					failures++
					if firstFailure == nil {
						firstFailure = err
					}
				case answered.Answer.Status == http.StatusTooManyRequests:
					if got == nil {
						got = &answered
					}
					stop.Store(true)
				case answered.Answer.Status >= 300:
					if _, seen := others[answered.Answer.Status]; !seen {
						others[answered.Answer.Status] = answered
					}
				}
				if err == nil {
					record.Statuses[strconv.Itoa(answered.Answer.Status)]++
				}
				mu.Unlock()
			}
		})
	}
	workers.Wait()
	record.Calls = int(sent.Load())
	if failures > 0 {
		record.Statuses["no answer"] = failures
	}
	if got == nil {
		if firstFailure != nil {
			return exchange{}, others, record, fmt.Errorf("no call of %d was answered 429; %d got no answer, the first: %w", record.Calls, failures, firstFailure)
		}
		return exchange{}, others, record, fmt.Errorf("no call of %d was answered 429", record.Calls)
	}
	return *got, others, record, nil
}

// succeeded reports whether the service answered a call with a success status. A fixture of a
// success shape, the query's and the passages', holds such an answer alone: a client is written
// against it as what a call that worked gives back, and a 429 written there would satisfy the
// throttled shape's own check as well.
func succeeded(answered exchange) bool {
	return answered.Answer.Status >= 200 && answered.Answer.Status < 300
}

// capture asks for each shape of the candidate's answers and writes each into its fixture file
// under out/<candidate>/, and answers what it wrote and each shape it could not capture.
func capture(ctx context.Context, deps captureDeps, candidate captureCandidate, out string) (written []string, failures []error) {
	c := newCapturer(deps, candidate)
	directory := filepath.Join(out, candidate.Name)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return nil, []error{err}
	}
	write := func(name string, fixture captureFixture) {
		encoded, err := plainJSON(fixture)
		if err == nil {
			err = os.WriteFile(filepath.Join(directory, name+".json"), append(encoded, '\n'), 0o644)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: write %s: %w", candidate.Name, name, err))
			return
		}
		written = append(written, candidate.Name+"/"+name+".json")
	}
	failed := func(shape string, err error) {
		failures = append(failures, fmt.Errorf("%s: %s: %w", candidate.Name, shape, err))
	}

	switch answered, err := c.call(ctx, []string{captureQuery}, embed.InputQuery); {
	case err != nil:
		failed(shapeQuery, err)
	case !succeeded(answered):
		failed(shapeQuery, fmt.Errorf("the service answered %d, and this shape is a success answer", answered.Answer.Status))
	default:
		write(shapeQuery, c.fixture(shapeQuery, embed.InputQuery, answered))
	}
	if !candidate.QueriesOnly {
		calls := [][]string{capturePassages}
		if c.form.oneText {
			calls = calls[:0]
			for _, passage := range capturePassages {
				calls = append(calls, []string{passage})
			}
		}
		var exchanges []exchange
		for _, texts := range calls {
			answered, err := c.call(ctx, texts, embed.InputDocument)
			if err != nil {
				failed(shapePassages, err)
				exchanges = nil
				break
			}
			if !succeeded(answered) {
				failed(shapePassages, fmt.Errorf("the service answered %d, and this shape is a success answer", answered.Answer.Status))
				exchanges = nil
				break
			}
			exchanges = append(exchanges, answered)
		}
		if exchanges != nil {
			write(shapePassages, c.fixture(shapePassages, embed.InputDocument, exchanges...))
		}
	}
	// A text of the model's limit in words and some more is past it, at about a token a word.
	if answered, err := c.call(ctx, []string{filler(candidate.LimitTokens + 512)}, c.inputOf()); err != nil {
		failed(shapeOverLimit, err)
	} else {
		write(shapeOverLimit, c.fixture(shapeOverLimit, c.inputOf(), answered))
	}
	throttled, others, record, err := c.burst(ctx)
	for _, status := range slices.Sorted(maps.Keys(others)) {
		fixture := c.fixture("burst-"+strconv.Itoa(status), c.inputOf(), others[status])
		fixture.Burst = &record
		write(fixture.Shape, fixture)
	}
	if err != nil {
		failed(shapeThrottled, fmt.Errorf("%w (statuses %v)", err, record.Statuses))
	} else {
		fixture := c.fixture(shapeThrottled, c.inputOf(), throttled)
		fixture.Burst = &record
		write(shapeThrottled, fixture)
	}
	return written, failures
}

// TestCaptureServiceAnswers captures each candidate's answers, one fixture for each shape the
// output takes, before any measurement client of it is written (task 1 of dispatch://INFRA-5538's
// plan): a success answer for one query and for a batch of passages at the asked size, the
// throttled answer (Azure's 429, Vertex AI's 429 RESOURCE_EXHAUSTED) and the answer to an input
// past the model's limit, each request and its answer written to
// <DISPATCH_EMBED_CAPTURE_OUT>/<candidate>/<shape>.json. packages/envoy/scripts/embed-capture.sh
// runs it in a builds Job as the evaluation identity, and only with DISPATCH_EMBED_CAPTURE=1, so
// CI never runs it.
//
// It signs an Azure form's calls with the keyless Azure sign-in the script hands it
// (SignInFromEnvironment) and a Vertex AI form's with the Job's Google identity, read from the
// metadata server with the project its paths name. A fixture holds no credential and no name of
// the deployment: the endpoint, the deployment, the endpoint id and the project are each a
// placeholder, in the request and in the answer. It fails for each shape it could not capture,
// after writing every one it could.
func TestCaptureServiceAnswers(t *testing.T) {
	// Not parallel: calls to model services, a burst of them at their quota.
	if os.Getenv(captureEnv) != "1" {
		t.Skip(captureEnv + "=1 captures each candidate's answers (scripts/embed-capture.sh); CI leaves it unset")
	}
	out := os.Getenv(captureOutEnv)
	if info, err := os.Stat(out); err != nil || !info.IsDir() {
		t.Fatalf("%s=%q: expected the directory the fixtures go to", captureOutEnv, out)
	}
	var candidates []captureCandidate
	names := map[string]bool{}
	google := false
	for _, line := range strings.Split(os.Getenv(captureCandidatesEnv), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		candidate, err := parseCaptureCandidate(line)
		if err != nil {
			t.Fatal(err)
		}
		if names[candidate.Name] {
			t.Fatalf("capture candidate %s is named twice", candidate.Name)
		}
		names[candidate.Name] = true
		google = google || captureForms[candidate.Form].google
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		t.Fatalf("%s names no candidate", captureCandidatesEnv)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	deps := captureDeps{
		http: client, azure: signInFromEnv(t).AzureTokens, vertexHost: vertexHostOf,
		burstCalls: envInt(t, captureBurstCallsEnv, defaultBurstCalls), concurrency: envInt(t, captureBurstConcurrencyEnv, defaultBurstConcurrency),
	}
	ctx := context.Background()
	if google {
		deps.google = &metadataTokens{http: client}
		for _, read := range []struct {
			path  string
			value *string
		}{{"/project/project-id", &deps.project}, {"/project/numeric-project-id", &deps.projectNumber}} {
			body, err := metadataRead(ctx, client, read.path)
			if err != nil {
				t.Fatal(err)
			}
			*read.value = strings.TrimSpace(string(body))
		}
	}
	for _, candidate := range candidates {
		written, failures := capture(ctx, deps, candidate, out)
		t.Logf("%s (%s): wrote %s", candidate.Name, candidate.Form, strings.Join(written, ", "))
		for _, failure := range failures {
			t.Error(failure)
		}
	}
}

// standInTokens is a sign-in that answers one token, its own value.
type standInTokens string

func (s standInTokens) Token(context.Context) (string, error) { return string(s), nil }

// TestTheCaptureWritesEachShapeAndNoNameOfTheDeployment holds TestCaptureServiceAnswers' capture
// to a stand-in of Azure AI Foundry and of Vertex AI's predict method: each shape of each
// candidate is written, the throttled answer is the burst's first 429 and another failed status
// of the burst is a fixture of its own, a deployment serving queries alone has no passages shape,
// a one-text-a-call form answers its passages in one call each, a text past fillerShown runes is
// recorded by its length, and no fixture holds a sign-in's token or a name of the deployment,
// each name a placeholder in the request and in the answer.
func TestTheCaptureWritesEachShapeAndNoNameOfTheDeployment(t *testing.T) {
	t.Parallel()
	const deployment, fastDeployment, project, projectNumber = "eval-pro-of-the-test", "eval-fast-of-the-test", "project-of-the-test", "424242"
	// The deployment that answers every call 500, for the shapes that take a success answer alone.
	const failingDeployment = "eval-failing-of-the-test"
	const azureToken, googleToken = standInTokens("azure-stand-in"), standInTokens("google-stand-in")
	var azureBursts, googleBursts atomic.Int64
	vector := func(size int) []float64 {
		values := make([]float64, size)
		values[0] = 1
		return values
	}
	answer := func(w http.ResponseWriter, status int, body any, headers ...string) {
		for index := 0; index+1 < len(headers); index += 2 {
			w.Header().Set(headers[index], headers[index+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			answer(w, http.StatusBadRequest, map[string]any{"error": "no JSON"})
			return
		}
		switch {
		case r.URL.Path == "/models/embeddings":
			if r.Header.Get("Authorization") != "Bearer "+string(azureToken) {
				answer(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"code": "401"}})
				return
			}
			if body["model"] == failingDeployment {
				answer(w, http.StatusInternalServerError, map[string]any{"error": map[string]any{"code": "InternalServerError"}})
				return
			}
			inputs, _ := body["input"].([]any)
			if text, _ := inputs[0].(string); utf8.RuneCountInString(text) > 10000 {
				answer(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "invalid_request", "message": "the input is too long for " + body["model"].(string)}})
				return
			}
			if len(inputs) == 96 {
				switch n := azureBursts.Add(1); {
				case n == 2:
					answer(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]any{"code": "ServiceUnavailable"}})
					return
				case n >= 4:
					answer(w, http.StatusTooManyRequests, map[string]any{"error": map[string]any{"code": "429", "message": "the rate limit of " + body["model"].(string)}}, "Retry-After", "7")
					return
				}
			}
			size := int(body["dimensions"].(float64))
			data := make([]map[string]any, len(inputs))
			for index := range inputs {
				data[index] = map[string]any{"index": index, "embedding": vector(size)}
			}
			answer(w, http.StatusOK, map[string]any{"data": data, "model": body["model"]})
		case strings.HasSuffix(r.URL.Path, ":predict"):
			if r.Header.Get("Authorization") != "Bearer "+string(googleToken) {
				answer(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"code": 401}})
				return
			}
			instances, _ := body["instances"].([]any)
			content, _ := instances[0].(map[string]any)["content"].(string)
			if utf8.RuneCountInString(content) > 5000 && utf8.RuneCountInString(content) < 10000 && googleBursts.Add(1) >= 3 {
				answer(w, http.StatusTooManyRequests, map[string]any{"error": map[string]any{"code": 429, "status": "RESOURCE_EXHAUSTED",
					"message": "Quota exceeded in project " + projectNumber + " (" + project + ")"}})
				return
			}
			size := int(body["parameters"].(map[string]any)["outputDimensionality"].(float64))
			answer(w, http.StatusOK, map[string]any{"predictions": []any{map[string]any{"embeddings": map[string]any{"values": vector(size)}}}})
		default:
			answer(w, http.StatusNotFound, map[string]any{"error": "no route " + r.URL.Path})
		}
	}))
	t.Cleanup(server.Close)

	deps := captureDeps{
		http: server.Client(), azure: azureToken, google: googleToken, project: project, projectNumber: projectNumber,
		vertexHost: func(string) string { return server.URL }, burstCalls: 20, concurrency: 2,
	}
	out := t.TempDir()
	want := map[string][]string{}
	for _, row := range []struct {
		line   string
		shapes []string
	}{
		{"name=cohere-pro,form=cohere-azure,endpoint=" + server.URL + "/models,deployment=" + deployment + ",limit_tokens=2000",
			[]string{shapeQuery, shapePassages, shapeOverLimit, "burst-503", shapeThrottled}},
		{"name=cohere-fast,form=cohere-azure,endpoint=" + server.URL + "/models/,deployment=" + fastDeployment + ",inputs=queries,limit_tokens=2000",
			[]string{shapeQuery, shapeOverLimit, shapeThrottled}},
		{"name=gemini-001,form=gemini-001,location=us-west1", []string{shapeQuery, shapePassages, shapeOverLimit, shapeThrottled}},
	} {
		candidate, err := parseCaptureCandidate(row.line)
		if err != nil {
			t.Fatal(err)
		}
		written, failures := capture(context.Background(), deps, candidate, out)
		if len(failures) > 0 {
			t.Fatalf("%s: %v", candidate.Name, failures)
		}
		for _, shape := range row.shapes {
			want[candidate.Name] = append(want[candidate.Name], candidate.Name+"/"+shape+".json")
		}
		if !slices.Equal(written, want[candidate.Name]) {
			t.Errorf("%s wrote %v, want %v", candidate.Name, written, want[candidate.Name])
		}
	}

	read := func(name string) (captureFixture, string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		var fixture captureFixture
		if err := json.Unmarshal(raw, &fixture); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return fixture, string(raw)
	}
	for candidate, files := range want {
		for _, name := range files {
			_, raw := read(name)
			for _, secret := range []string{deployment, fastDeployment, project, projectNumber, string(azureToken), string(googleToken)} {
				if strings.Contains(raw, secret) {
					t.Errorf("%s holds %q", name, secret)
				}
			}
			if strings.HasPrefix(candidate, "cohere") && strings.Contains(raw, strings.TrimPrefix(server.URL, "http://")) {
				t.Errorf("%s holds the endpoint's address", name)
			}
		}
	}

	passages, _ := read("cohere-pro/passages.json")
	var sent struct {
		Model      string   `json:"model"`
		InputType  string   `json:"input_type"`
		Input      []string `json:"input"`
		Dimensions int      `json:"dimensions"`
	}
	if len(passages.Exchanges) != 1 {
		t.Fatalf("the Azure passages are %d calls, want one", len(passages.Exchanges))
	}
	if err := json.Unmarshal(passages.Exchanges[0].Request.Body, &sent); err != nil {
		t.Fatal(err)
	}
	if passages.Exchanges[0].Request.URL != "{endpoint}/embeddings?api-version=2024-05-01-preview" || sent.Model != "{deployment}" ||
		sent.InputType != "document" || !slices.Equal(sent.Input, capturePassages) || sent.Dimensions != 1536 ||
		passages.Exchanges[0].Answer.Status != http.StatusOK || !slices.Equal(passages.Placeholders, []string{"{deployment}", "{endpoint}"}) {
		t.Errorf("the Azure passages fixture is %+v with the body %+v", passages, sent)
	}
	throttled, raw := read("cohere-pro/throttled.json")
	if throttled.Exchanges[0].Answer.Status != http.StatusTooManyRequests || throttled.Exchanges[0].Answer.Headers["retry-after"] != "7" ||
		throttled.Burst == nil || throttled.Burst.Calls < 4 || throttled.Burst.Statuses["503"] != 1 || throttled.Burst.Texts != 96 ||
		!strings.Contains(raw, `<filler: `) || !strings.Contains(raw, "the rate limit of {deployment}") {
		t.Errorf("the Azure throttled fixture is %s", raw)
	}
	if burst, _ := read("cohere-pro/burst-503.json"); burst.Exchanges[0].Answer.Status != http.StatusServiceUnavailable {
		t.Errorf("the burst's 503 fixture answers %d", burst.Exchanges[0].Answer.Status)
	}
	if over, raw := read("cohere-pro/over-limit.json"); over.Exchanges[0].Answer.Status != http.StatusBadRequest || over.Input != "document" ||
		!strings.Contains(raw, "too long for {deployment}") || !strings.Contains(raw, `<filler: `) {
		t.Errorf("the Azure over-limit fixture is %s", raw)
	}
	if fast, raw := read("cohere-fast/over-limit.json"); fast.Input != "query" || !strings.Contains(raw, `"input_type":"query"`) {
		t.Errorf("the query deployment's over-limit fixture is %s", raw)
	}
	gemini, _ := read("gemini-001/passages.json")
	wantURL := server.URL + "/v1/projects/{project}/locations/us-west1/publishers/google/models/gemini-embedding-001:predict"
	if len(gemini.Exchanges) != len(capturePassages) || gemini.Exchanges[0].Request.URL != wantURL ||
		!strings.Contains(string(gemini.Exchanges[0].Request.Body), `"task_type":"RETRIEVAL_DOCUMENT"`) ||
		!strings.Contains(string(gemini.Exchanges[0].Request.Body), `"outputDimensionality":1536`) {
		t.Errorf("the Gemini passages fixture is %+v, want one call a passage to %s", gemini, wantURL)
	}
	if throttled, raw := read("gemini-001/throttled.json"); throttled.Exchanges[0].Answer.Status != http.StatusTooManyRequests ||
		!strings.Contains(raw, "RESOURCE_EXHAUSTED") || !strings.Contains(raw, "project {project_number} ({project})") {
		t.Errorf("the Gemini throttled fixture is %s", raw)
	}

	// A shape that stands for a success answer is written from one alone: a service answering 500
	// leaves no query.json and no passages.json, and the capture says so for each.
	failing, err := parseCaptureCandidate("name=cohere-failing,form=cohere-azure,endpoint=" + server.URL +
		"/models,deployment=" + failingDeployment + ",limit_tokens=2000")
	if err != nil {
		t.Fatal(err)
	}
	refused, refusals := capture(context.Background(), deps, failing, out)
	for _, shape := range []string{shapeQuery, shapePassages} {
		if slices.Contains(refused, failing.Name+"/"+shape+".json") {
			t.Errorf("the capture wrote %s from a 500 answer; it wrote %v", shape, refused)
		}
		if !strings.Contains(fmt.Sprint(refusals), failing.Name+": "+shape+": the service answered 500") {
			t.Errorf("the capture of a service answering 500 reports %v, want the %s shape named", refusals, shape)
		}
	}

	for name, line := range map[string]string{
		"an unknown form":         "name=a,form=bedrock",
		"a key the form needs":    "name=a,form=cohere-azure,endpoint=https://example.invalid/models",
		"an unknown key":          "name=a,form=gemini-001,location=us-west1,task=x",
		"a key twice":             "name=a,form=gemini-001,location=us-west1,location=global",
		"a size that is no count": "name=a,form=gemini-2,location=global,size=wide",
		"inputs of no kind":       "name=a,form=gemini-2,location=global,inputs=some",
		"a name no path holds":    "name=a/b,form=gemini-2,location=global",
	} {
		if _, err := parseCaptureCandidate(line); err == nil {
			t.Errorf("%s: %q was read", name, line)
		}
	}
}
