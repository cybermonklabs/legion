package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type jsonStream struct {
	ctx   context.Context
	out   io.Writer
	count int
	err   error
}

func (s *jsonStream) Write(body []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := s.out.Write(body)
	s.count += n
	s.err = err
	return n, err
}

func (s *jsonStream) encode(body any) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return jsonv2.MarshalWrite(s, body, json.DefaultOptionsV1())
}

func streamJSONLine(ctx context.Context, out io.Writer, body any) error {
	stream := &jsonStream{ctx: ctx, out: out}
	if err := stream.encode(body); err != nil {
		return err
	}
	_, err := stream.Write([]byte{'\n'})
	return err
}

func writeStreamingJSON(w http.ResponseWriter, r *http.Request, status int, body any) {
	var tagged, coded bool
	for layer := w; ; {
		switch writer := layer.(type) {
		case *taggingWriter:
			tagged = true
		case *compressingWriter:
			coded = true
		case *pastAnswer:
			var err error
			if body, err = writer.streamed(body); err != nil {
				writer.misnamed(writer.route, err.Error())
				writer.refuse()
				return
			}
		}
		inner, ok := layer.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		layer = inner.Unwrap()
	}
	header := w.Header()
	header.Set("Content-Type", "application/json")
	if tagged && status == http.StatusOK && header.Get("ETag") == "" {
		tag, err := streamedTag(r.Context(), header, coded, body)
		if err != nil {
			abortStream(w, r, err)
		}
		if setAnswerValidator(header, r.Header.Values("If-None-Match"), tag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.WriteHeader(status)
	if err := streamJSONLine(r.Context(), w, body); err != nil {
		abortStream(w, r, err)
	}
}

func writeEventsJSON(w http.ResponseWriter, r *http.Request, body any) {
	if wantsDisplayTrees(r) {
		writeStreamingJSON(w, r, http.StatusOK, body)
		return
	}
	WriteJSON(w, http.StatusOK, body)
}

type writerAnswer struct {
	io.Writer
	header http.Header
}

func (w writerAnswer) Header() http.Header { return w.header }
func (writerAnswer) WriteHeader(int)       {}

func streamedTag(ctx context.Context, header http.Header, coded bool, body any) (string, error) {
	hash := sha256.New()
	if !coded {
		err := streamJSONLine(ctx, hash, body)
		return quotedTag(hash.Sum(nil)), err
	}
	coding := &compressingWriter{ResponseWriter: writerAnswer{Writer: &jsonStream{ctx: ctx, out: hash}, header: header.Clone()}}
	defer coding.release()
	if err := streamJSONLine(ctx, coding, body); err != nil {
		return "", err
	}
	err := coding.finish()
	return quotedTag(hash.Sum(nil)), err
}

func abortStream(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() == nil || !accesslog.MarkClosedByClient(w) {
		slog.Warn("dispatch: a streamed answer ended before its last byte", "error", err)
		accesslog.NoteStreamEnd(r.Context(), accesslog.StreamEndWrite)
	}
	panic(http.ErrAbortHandler)
}

func (a *pastAnswer) streamed(body any) (any, error) {
	a.streaming = true
	if err := asof.WriteHeaders(a.Header(), a.route, a.absent, a.cut, a.members); err != nil {
		return nil, err
	}
	if len(a.members) == 0 {
		return body, nil
	}
	switch events := body.(type) {
	case []model.Event:
		return withoutPayloadMembers(events, a.members, func(event *model.Event) *model.Event { return event })
	case []scopedEvent:
		return withoutPayloadMembers(events, a.members, func(event *scopedEvent) *model.Event { return &event.Event })
	}
	return nil, fmt.Errorf("asof: a streamed %T leaves out no member", body)
}

func withoutPayloadMembers[T any](events []T, members []string, eventOf func(*T) *model.Event) ([]T, error) {
	byEvent := map[string][]string{}
	for _, member := range members {
		position, below, _ := strings.Cut(strings.TrimPrefix(member, "/"), "/")
		path, ok := strings.CutPrefix(below, "payload/")
		if !ok {
			return nil, fmt.Errorf("asof: a streamed event list leaves out %s, which is no payload member", member)
		}
		byEvent[position] = append(byEvent[position], "/"+path)
	}
	kept := slices.Clone(events)
	for position, paths := range byEvent {
		index, err := strconv.Atoi(position)
		if err != nil || index < 0 || index >= len(kept) {
			return nil, fmt.Errorf("asof: a streamed event list has no event %q", position)
		}
		event := eventOf(&kept[index])
		raw, ok := event.Payload.(json.RawMessage)
		if !ok {
			return nil, fmt.Errorf("asof: event %d has no raw payload", event.ID)
		}
		omitted, err := asof.OmitAbsent(raw, paths)
		if err != nil {
			return nil, err
		}
		event.Payload = json.RawMessage(omitted)
	}
	return kept, nil
}

func (s *server) writePastStreamingList(w http.ResponseWriter, r *http.Request, cut asof.Cut, body any) {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "as_of=%s\n", cut)
	if err := streamJSONLine(r.Context(), hash, body); err != nil {
		abortStream(w, r, err)
	}
	if answerNotModified(w, r, s.listETag(hash, true)) {
		return
	}
	writeStreamingJSON(w, r, http.StatusOK, body)
}

const keptStreamBytes = 1 << 20

type keptStream struct {
	http.ResponseWriter
	held []byte
	over bool
}

func (k *keptStream) Write(body []byte) (int, error) {
	k.over = k.over || len(k.held)+len(body) > keptStreamBytes
	if k.over {
		k.held = nil
	} else {
		if len(k.held)+len(body) > cap(k.held) {
			grown := make([]byte, len(k.held), min(max(2*cap(k.held), len(k.held)+len(body)), keptStreamBytes))
			copy(grown, k.held)
			k.held = grown
		}
		k.held = append(k.held, body...)
	}
	return k.ResponseWriter.Write(body)
}

func (k *keptStream) Unwrap() http.ResponseWriter { return k.ResponseWriter }

func (s *server) writeStreamingList(w http.ResponseWriter, r *http.Request, key listAnswerKey, body any, ownerHeld bool) {
	if !ownerHeld || s.listAnswers == nil {
		writeStreamingJSON(w, r, http.StatusOK, body)
		return
	}
	kept := &keptStream{ResponseWriter: w}
	if !key.gzip {
		writeStreamingJSON(kept, r, http.StatusOK, body)
	} else {
		coding := &compressingWriter{ResponseWriter: kept}
		defer coding.release()
		writeStreamingJSON(coding, r, http.StatusOK, body)
		gzipped := coding.gzip != nil
		if err := coding.finish(); err != nil {
			abortStream(w, r, err)
		}
		if !gzipped {
			return
		}
	}
	if !kept.over {
		s.listAnswers.keep(key, kept.held)
	}
}
