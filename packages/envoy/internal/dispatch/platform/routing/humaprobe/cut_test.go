package humaprobe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type cutText struct{ cut asof.Cut }

func (c *cutText) UnmarshalText(text []byte) (err error) {
	c.cut, err = asof.ParseCut(string(text))
	return err
}

func (cutText) Schema(huma.Registry) *huma.Schema { return &huma.Schema{Type: huma.TypeString} }

func (c cutText) String() string { return c.cut.String() }

type cutTyped struct {
	AsOf routing.Optional[cutText] `query:"as_of"`
}

// TestBodyAndCutWays tries a body format of ours, and an as_of that reads its text by ParseCut.
func TestBodyAndCutWays(t *testing.T) {
	cuts := served(t, bound[cutTyped](http.MethodGet, "/form"))
	for _, query := range []string{"", "as_of=2027-01-01T02:00:00.123456789%2B02:00", "as_of=2027-01-01T00:00:00,5Z", "as_of=0000-06-01T00:00:00Z", "as_of=2027-01-01", "as_of="} {
		fmt.Printf("EV way as_of as a type of ours ?%s => %s\n", query, send(cuts, http.MethodGet, "/api/v2/form?"+query, "", ""))
	}
	mux := http.NewServeMux()
	config := humaconfig.New(routing.NewRegistry(nil))
	ours := huma.Format{Marshal: config.Formats["application/json"].Marshal, Unmarshal: func(data []byte, into any) error {
		if bytes.Contains(data, []byte(`\u0000`)) {
			return errors.New("the body holds a NUL character")
		}
		return json.Unmarshal(data, into)
	}}
	config.Formats["application/json"], config.Formats["json"] = ours, ours
	config.FieldsOptionalByDefault, config.AllowAdditionalPropertiesByDefault = true, true
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		},
		Request: func(r *http.Request) *routing.Request {
			return &routing.Request{PathValue: r.PathValue, Headers: r.Header}
		},
	}
	if err := routing.Compose(humaconfig.API(mux, config), layer, []routing.Binding{bound[ChangeInput](http.MethodPatch, "/priorities/{id}")}); err != nil {
		t.Fatal(err)
	}
	for _, request := range [][2]string{
		{"application/json", `{"title":"a\u0000b"}`}, {"application/merge-patch+json", `{"title":"New"}`},
		{"application/merge-patch+json", `{"title":5}`}, {"text/plain", `{"title":"New"}`},
	} {
		fmt.Printf("EV way a body format of ours %s as %s => %s\n", request[1], request[0], clipped(send(mux, http.MethodPatch, "/api/v2/priorities/PRIO-1", request[0], request[1])))
	}
}
