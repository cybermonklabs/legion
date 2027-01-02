package wireprobe

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

type copiedPage struct {
	Items                []string
	Total, Limit, Offset int
}

func Run(ctx context.Context, x dispatchcli.Exec) error {
	var copied copiedPage
	if _, err := x.Step(ctx, "list", dispatchcli.StepInput{Query: url.Values{"limit": {"1"}}}, &copied); err != nil {
		return err
	}
	var loose map[string]any
	if _, err := x.Step(ctx, "read", dispatchcli.StepInput{Body: map[string]any{"a": 1}}, &loose); err != nil {
		return err
	}
	query := documents.LookupQuery{AsOf: "now"}.Values()
	query.Set("ref", "x")
	answer, err := x.Step(ctx, "read", dispatchcli.StepInput{Query: query}, nil)
	if err != nil {
		return err
	}
	var decoded map[string]any
	_ = json.Unmarshal(answer.Body, &decoded)
	if _, err := x.Raw(ctx, "GET", "/api/v2/me", nil, nil); err != nil {
		return err
	}
	var good dispatchwire.Page[json.RawMessage]
	if _, err := x.Step(ctx, "list", dispatchcli.StepInput{Query: documents.LookupQuery{Limit: 1}.Values()}, &good); err != nil {
		return err
	}
	_, err = readPage[copiedPage](ctx, x)
	return err
}

func readPage[T any](ctx context.Context, x dispatchcli.Exec) ([]T, error) {
	var page dispatchwire.Page[T]
	_, err := x.Step(ctx, "page", dispatchcli.StepInput{}, &page)
	return page.Items, err
}

func Upload(ctx context.Context, x dispatchcli.Exec) error {
	form := dispatchcli.Multipart{Files: []dispatchcli.FormFile{{Field: "file", Name: "a.png", ContentType: "image/png"}}}
	if _, err := x.Step(ctx, "upload", dispatchcli.StepInput{Body: &form}, nil); err != nil {
		return err
	}
	_, err := x.Step(ctx, "upload", dispatchcli.StepInput{Body: form}, nil)
	return err
}
