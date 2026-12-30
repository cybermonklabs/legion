package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"golang.org/x/sync/errgroup"
)

type openDocsStoredRead func(ctx context.Context, id string) (*crdt.Doc, error)

func openDocsStoredFrom(pool *pgxpool.Pool) openDocsStoredRead {
	return func(ctx context.Context, id string) (*crdt.Doc, error) {
		rows, err := pool.Query(ctx, `select update from doc_updates where artifact_id = $1 order by version`, id)
		if err != nil {
			return nil, fmt.Errorf("read document %s's stored updates: %w", id, err)
		}
		updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			return nil, fmt.Errorf("read document %s's stored updates: %w", id, err)
		}
		doc := crdt.New()
		for _, update := range updates {
			if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
				return nil, fmt.Errorf("apply document %s's stored updates: %w", id, err)
			}
		}
		return doc, nil
	}
}

func (dr *openDocsDrive) collectMarkers(ctx context.Context, sockets []*openDocsDriveSocket) (openDocsMarkersFile, error) {
	deadline := time.Now().Add(openDocsMarkersDeadline)
	openDocsAwait(ctx, deadline, func() bool {
		return !slices.ContainsFunc(sockets, (*openDocsDriveSocket).awaitsAnswers)
	})
	file := openDocsMarkersFile{Nonce: dr.markers.nonce, Documents: make([]openDocsMarkersDocument, len(dr.docs))}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(openDocsSeedWorkers)
	for d := range dr.docs {
		g.Go(func() error {
			var before openDocsMarkersDocument
			for {
				document, err := dr.readCopies(gctx, d, sockets, before)
				if err == nil && len(openDocsCopyFaults(document, dr.markers.nonce)) == 0 ||
					!time.Now().Before(deadline) || !sleepUntil(gctx, time.Now().Add(openDocsMarkersPoll)) {
					file.Documents[d] = document
					return err
				}
				if err == nil {
					before = document
					continue
				}
				for _, process := range document.Serving {
					before.notRead(process, err)
				}
			}
		})
	}
	if err := errors.Join(g.Wait(), ctx.Err()); err != nil {
		return file, fmt.Errorf("the run ended before its markers were counted: %w", err)
	}
	return file, nil
}

func (dr *openDocsDrive) readCopies(ctx context.Context, d int, sockets []*openDocsDriveSocket, before openDocsMarkersDocument) (openDocsMarkersDocument, error) {
	document := dr.markers.document(d, dr.docs[d].id)
	document.Sockets = dr.docs[d].sockets
	faulty := openDocsFaultyCopies(before, dr.markers.nonce)
	document.Serving = openDocsServing(d, sockets, before.Unread, faulty)
	at := time.Now()
	stored, err := dr.stored(ctx, document.ID)
	if err != nil {
		return document, err
	}
	add := func(source, process string, at time.Time, doc *crdt.Doc) {
		document.Copies = append(document.Copies, openDocsMarkerCopy{
			Source: source, Process: process, ReadAt: at.UTC().Format(time.RFC3339Nano),
			StateVector: openDocsStateVector(doc), Markers: openDocsMarkersIn(openDocsText(doc), dr.markers.nonce),
		})
	}
	keep := func(read func(openDocsMarkerCopy) bool) bool {
		i := slices.IndexFunc(faulty, read)
		if i >= 0 {
			document.Copies = append(document.Copies, faulty[i])
		}
		return i >= 0
	}
	add("stored", "", at, stored)
	for _, process := range document.Serving {
		at := time.Now()
		base, live, err := dr.liveCopy(ctx, d, process, sockets)
		switch {
		case err == nil:
			add("live "+base, process, at, live)
		case errors.Is(err, errOpenDocsPageLeft) && keep(func(c openDocsMarkerCopy) bool { return c.live() && c.Process == process }):
		default:
			document.notRead(process, err)
		}
	}
	for _, s := range sockets {
		c := s.page(d)
		if c == nil {
			keep(func(c openDocsMarkerCopy) bool { return c.Source == "socket "+s.login })
			continue
		}
		if why := c.ahead(); why != "" {
			if document.LeftOut == nil {
				document.LeftOut = map[string]string{}
			}
			document.LeftOut[s.login] = why
			continue
		}
		add("socket "+s.login, c.process, time.Now(), c.ydoc)
	}
	return document, nil
}

func (doc *openDocsMarkersDocument) notRead(process string, why error) {
	if doc.Unread == nil {
		doc.Unread = map[string]string{}
	}
	doc.Unread[process] = why.Error()
}

func (c *editorConn) ahead() string {
	switch {
	case c.refused.Load():
		return "an update of it was refused"
	case c.awaitsAnswer():
		return "an update of it has no answer"
	}
	return ""
}

func (s *openDocsDriveSocket) page(d int) *editorConn {
	if c := s.current.Load(); s.doc == d && c != nil && c.synced.Load() {
		return c
	}
	return nil
}

func openDocsServing(d int, sockets []*openDocsDriveSocket, unread map[string]string, faulty []openDocsMarkerCopy) []string {
	serving := slices.AppendSeq([]string{}, maps.Keys(unread))
	for _, c := range faulty {
		if c.live() {
			serving = append(serving, c.Process)
		}
	}
	for _, s := range sockets {
		if c := s.page(d); c != nil {
			serving = append(serving, c.process)
		}
	}
	slices.Sort(serving)
	return slices.Compact(serving)
}

var errOpenDocsPageLeft = errors.New("its last page of the document left before its copy was read")

func (dr *openDocsDrive) liveCopy(ctx context.Context, d int, process string, sockets []*openDocsDriveSocket) (base string, live *crdt.Doc, err error) {
	var page *editorConn
	at := slices.IndexFunc(sockets, func(s *openDocsDriveSocket) bool {
		page = s.page(d)
		return page != nil && page.process == process
	})
	if at < 0 {
		return "", nil, errOpenDocsPageLeft
	}
	base = dr.targets.base(process)
	reader, err := sockets[at].dial(ctx, base, &editorDoc{artifactID: dr.docs[d].id}, newEditorStats())
	if err != nil {
		return "", nil, fmt.Errorf("open a socket at %s: %w", base, err)
	}
	defer openDocsCloseCleanly(reader)
	if reader.process != process {
		return "", nil, fmt.Errorf("%s answers as process %s", base, reader.process)
	}
	openDocsAwait(ctx, time.Now().Add(openDocsLiveReadWait), func() bool { return reader.synced.Load() || reader.over() })
	if !reader.synced.Load() {
		return "", nil, fmt.Errorf("%s sent no copy of the document", base)
	}
	if page.over() {
		return "", nil, errors.New("its page of the document left while its copy was read")
	}
	return base, reader.ydoc, nil
}

func openDocsAwait(ctx context.Context, until time.Time, done func() bool) {
	for !done() && time.Now().Before(until) {
		if !sleepUntil(ctx, time.Now().Add(openDocsHoldPoll)) {
			return
		}
	}
}

func openDocsText(doc *crdt.Doc) string { return doc.GetXmlFragment(proofFragment).ToXML() }

func openDocsStateVector(doc *crdt.Doc) map[string]uint64 {
	vector := map[string]uint64{}
	for client, clock := range doc.StateVector() {
		if clock > 0 {
			vector[strconv.FormatUint(uint64(client), 10)] = clock
		}
	}
	return vector
}

func openDocsCopyFaults(doc openDocsMarkersDocument, nonce int64) []string {
	faults := openDocsLiveFaults(doc)
	if len(doc.Copies) < 2 {
		faults = append(faults, fmt.Sprintf("document %s: %d copies, so nothing to compare", doc.ID, len(doc.Copies)))
	} else if sources := openDocsDiffering(doc.Copies); len(sources) > 0 {
		faults = append(faults, fmt.Sprintf("document %s: the state vectors of %s differ from that of %s", doc.ID, strings.Join(sources, ", "), doc.Copies[0].Source))
	}
	for _, c := range doc.Copies {
		faults = append(faults, openDocsCopyCountFaults(doc, nonce, c)...)
	}
	return faults
}

func openDocsCopyCountFaults(doc openDocsMarkersDocument, nonce int64, c openDocsMarkerCopy) []string {
	return openDocsCountFaults(doc, nonce, "the copy "+c.Source, c.Markers, func(marker int64) bool {
		acknowledged, err := time.Parse(time.RFC3339Nano, doc.AcknowledgedAt[marker])
		read, readErr := time.Parse(time.RFC3339Nano, c.ReadAt)
		return err != nil || readErr != nil || acknowledged.Before(read)
	})
}

func openDocsFaultyCopies(doc openDocsMarkersDocument, nonce int64) []openDocsMarkerCopy {
	var faulty []openDocsMarkerCopy
	for _, c := range doc.Copies {
		if !maps.Equal(c.StateVector, doc.Copies[0].StateVector) || len(openDocsCopyCountFaults(doc, nonce, c)) > 0 {
			faulty = append(faulty, c)
		}
	}
	return faulty
}

func openDocsLiveFaults(doc openDocsMarkersDocument) []string {
	if len(doc.Serving) == 0 {
		return []string{"document " + doc.ID + ": no process serves its sockets"}
	}
	var faults []string
	for _, process := range doc.Serving {
		if !slices.ContainsFunc(doc.Copies, func(c openDocsMarkerCopy) bool { return c.live() && c.Process == process }) {
			why := doc.Unread[process]
			if why == "" {
				why = "the file names no reason"
			}
			faults = append(faults, fmt.Sprintf("document %s: process %s has no live copy: %s", doc.ID, process, why))
		}
	}
	return faults
}

func openDocsDiffering(copies []openDocsMarkerCopy) []string {
	var sources []string
	for _, c := range copies {
		if !maps.Equal(c.StateVector, copies[0].StateVector) {
			sources = append(sources, c.Source)
		}
	}
	return sources
}
