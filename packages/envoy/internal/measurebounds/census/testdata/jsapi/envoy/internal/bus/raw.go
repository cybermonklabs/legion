package bus

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/nats-io/nats.go"
)

func jsAPI(kind, stream string) string {
	return "$JS.API." + kind + "." + stream
}

// subjectsRequest answers a JetStream API subject where it answers no error, and "" with its
// error: a function of the module that answers such a subject.
func subjectsRequest(stream string) (string, []byte, error) {
	if stream == "" {
		return "", nil, errors.New("no stream")
	}
	return jsAPI("STREAM.INFO", stream), []byte("{}"), nil
}

// subjectsPage is a site, which writes its line: the subject that subjectsRequest answers is a
// JetStream API one.
func subjectsPage(ctx context.Context, conn *nats.Conn, stream string) error {
	subject, request, err := subjectsRequest(stream)
	if err != nil {
		return err
	}
	_, err = conn.RequestWithContext(ctx, subject, request)
	eventline.APIError("subjectsPage", "STREAM.INFO", err)
	return err
}

// JetStreamAPI builds its subjects on a prefix its caller gives, which the census cannot read.
type JetStreamAPI struct {
	Requests interface {
		RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
	}
	Prefix string
}

func (api JetStreamAPI) subject(kind, stream string) string {
	prefix := api.Prefix
	if prefix == "" {
		prefix = "$JS.API"
	}
	return prefix + "." + kind + "." + stream
}

// subjectListed writes its line on a request whose subject the census cannot read: UNTRACED.
func subjectListed(ctx context.Context, api JetStreamAPI, stream string) error {
	_, err := api.Requests.RequestWithContext(ctx, api.subject("STREAM.INFO", stream), nil)
	eventline.APIError("subjectListed", "STREAM.INFO", err)
	return err
}

// putRecord writes a line on a request whose subject the census reads as a bucket's: STRAY.
func putRecord(ctx context.Context, conn *nats.Conn, key string) error {
	_, err := conn.RequestWithContext(ctx, "$KV.bucket."+key, nil)
	eventline.APIError("putRecord", "STREAM.INFO", err)
	return err
}
