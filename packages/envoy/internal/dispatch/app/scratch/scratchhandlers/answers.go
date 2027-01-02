//go:build testhooks

package scratchhandlers

import (
	"context"
	"io"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Missing is the name that no palette and no paint with coats has.
const Missing = "missing"

func readPalette(_ context.Context, in *scratchops.ReadPaletteInput) (*routing.Raw, error) {
	return paletteOf(in.Name, in.Download)
}

func readPaletteRow(server *core.Server, w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	palette, err := paletteOf(r.PathValue("name"), queryField[bool](request, "Download"))
	if err != nil {
		server.WriteHandlerError(w, r, err)
		return
	}
	for name, value := range map[string]string{
		"Content-Type": palette.ContentType, "ETag": palette.ETag,
		"Cache-Control": palette.CacheControl, "Content-Disposition": palette.ContentDisposition,
	} {
		if value != "" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(palette.Status)
	_, _ = w.Write(palette.Body)
}

func paletteOf(name string, download bool) (*routing.Raw, error) {
	switch {
	case name == Missing:
		return nil, apicode.Refuse(apicode.NotFound, "no palette has that name")
	case download:
		return &routing.Raw{
			Status: http.StatusOK, ContentType: "text/plain; charset=utf-8", ETag: `"palette-1"`, CacheControl: "private, no-cache",
			ContentDisposition: `attachment; filename="palette.txt"`, Body: []byte("red & <blue>\n"),
		}, nil
	}
	return &routing.Raw{Status: http.StatusOK, ContentType: "application/json", Body: []byte("{ \"hues\": [\"red & <blue>\"] }\n")}, nil
}

func watchCoats(_ context.Context, in *scratchops.WatchCoatsInput) (*routing.Stream, error) {
	coats, err := coatsAfter(in.Name, in.LastEventID)
	if err != nil {
		return nil, err
	}
	return &routing.Stream{Body: func(ctx huma.Context) {
		ctx.SetHeader("Content-Type", "text/event-stream")
		ctx.SetHeader("Cache-Control", "no-cache")
		ctx.SetStatus(http.StatusOK)
		writeCoats(ctx.BodyWriter().(http.ResponseWriter), coats)
	}}, nil
}

func watchCoatsRow(server *core.Server, w http.ResponseWriter, r *http.Request) {
	coats, err := coatsAfter(r.PathValue("name"), r.Header.Get("Last-Event-ID"))
	if err != nil {
		server.WriteHandlerError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	writeCoats(w, coats)
}

func coatsAfter(name, lastEventID string) ([]string, error) {
	if name == Missing {
		return nil, apicode.Refuse(apicode.NotFound, "no paint has that name")
	}
	coats := []string{"id: 1\ndata: primer\n\n", "id: 2\ndata: red & <blue>\n\n", "id: 3\ndata: varnish\n\n"}
	seen, err := strconv.Atoi(lastEventID)
	if err != nil || seen < 0 {
		seen = 0
	}
	return coats[min(seen, len(coats)):], nil
}

func writeCoats(w http.ResponseWriter, coats []string) {
	stream := http.NewResponseController(w)
	if stream.Flush() != nil {
		return
	}
	for _, coat := range coats {
		if _, err := io.WriteString(w, coat); err != nil {
			return
		}
		if stream.Flush() != nil {
			return
		}
	}
}
