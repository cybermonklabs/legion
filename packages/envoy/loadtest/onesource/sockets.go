package onesource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/dispatchwire/live"
)

const (
	frameSync   = 0
	frameAuth   = 2
	frameStatus = 8

	roomWithin = 30 * time.Second
	roomEvery  = 20 * time.Millisecond
	roomRest   = 500 * time.Millisecond

	versionOf = `select max(number) from artifact_versions where artifact_id = $1::uuid`
	editMark  = "x"
)

func (s *Shop) version(ctx context.Context, document string) (number int, err error) {
	var newest *int
	if err = s.stored(ctx, versionOf, []any{&newest}, document); err == nil && newest != nil {
		number = *newest
	}
	return number, err
}

func (s *Shop) settled(ctx context.Context, document string, had int) (int, error) {
	for end := time.Now().Add(roomWithin); time.Now().Before(end); {
		if now, err := s.version(ctx, document); err != nil || now > had {
			return now, err
		}
		if err := pause(ctx, roomEvery); err != nil {
			return 0, err
		}
	}
	return 0, Refuse("the document has no new version after its edit")
}

func (s *Shop) dial(ctx context.Context, person, base, path string) (*websocket.Conn, error) {
	header := http.Header{}
	if err := s.Client.People.Set(ctx, header, base, person, true); err != nil {
		return nil, Fail("signing in", err)
	}
	conn, response, err := websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(base, "http")+path, header)
	if response != nil && response.StatusCode != http.StatusSwitchingProtocols {
		return nil, Fail("opening a socket", refused{Status: Status(response.StatusCode)})
	}
	if err != nil {
		return nil, Fail("opening a socket", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(requestWithin))
	return conn, nil
}

func heard(step Word, err error) error {
	if closed, by := errors.AsType[*websocket.CloseError](err); by {
		return Refuse(step + Word(fmt.Sprintf(": the server closed the socket with %d", closed.Code)))
	}
	if late, by := errors.AsType[net.Error](err); by && late.Timeout() {
		return Refuse(step + ": the server said nothing in time")
	}
	return Fail(step, err)
}

type room struct {
	conn     *websocket.Conn
	document string
	doc      *crdt.Doc
}

func (r *room) write(tag uint64, payload []byte) error {
	return r.conn.WriteMessage(websocket.BinaryMessage, encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString(r.document)
		e.WriteVarUint(tag)
		e.WriteRaw(payload)
	}))
}

func (r *room) until(done func(tag uint64, kind int, rest []byte) bool) error {
	for {
		_, message, err := r.conn.ReadMessage()
		if err != nil {
			return err
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			return err
		}
		tag, err := decoder.ReadVarUint()
		if err != nil {
			return err
		}
		kind, rest := 0, decoder.RemainingBytes()
		if tag == frameSync {
			if kind, _, err = ygsync.ReadSyncMessage(rest); err != nil {
				return err
			}
			reply, err := ygsync.ApplySyncMessage(r.doc, rest, r)
			if err == nil && reply != nil {
				err = r.write(frameSync, reply)
			}
			if err != nil {
				return err
			}
		}
		if done(tag, kind, rest) {
			return nil
		}
	}
}

func (s *Shop) enter(ctx context.Context, document string) (*room, error) {
	schema, err := s.schema(ctx)
	if err != nil {
		return nil, err
	}
	version := strconv.Itoa(schema.Version)
	conn, err := s.dial(ctx, s.Person, s.whole().Rooms, "/ws/doc/"+document+"?schema_version="+version+"&schema_creatable="+version)
	if err != nil {
		return nil, err
	}
	r := &room{conn: conn, document: document, doc: crdt.New()}
	err = r.write(frameAuth, encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(0)
		e.WriteVarString(version)
	}))
	if err == nil {
		err = r.write(frameSync, ygsync.EncodeSyncStep1(r.doc))
	}
	if err == nil {
		err = r.until(func(tag uint64, kind int, _ []byte) bool { return tag == frameSync && kind == ygsync.MsgSyncStep2 })
	}
	if err != nil {
		_ = conn.Close()
		return nil, heard("entering the room of a document", err)
	}
	return r, nil
}

func (r *room) edit() error {
	var update []byte
	stop := r.doc.OnUpdate(func(encoded []byte, _ any) { update = slices.Clone(encoded) })
	defer stop()
	fragment := r.doc.GetXmlFragment("prosemirror")
	r.doc.Transact(func(txn *crdt.Transaction) {
		for _, child := range fragment.Children() {
			paragraph, is := child.(*crdt.YXmlElement)
			if !is || paragraph.NodeName != "paragraph" || len(paragraph.Children()) == 0 {
				continue
			}
			run, is := paragraph.Children()[0].(*crdt.YXmlText)
			if !is {
				continue
			}
			if strings.HasPrefix(run.ToString(), editMark) {
				run.Delete(txn, 0, len(editMark))
			} else {
				run.Insert(txn, 0, editMark, nil)
			}
			return
		}
	}, r)
	if update == nil {
		return Refuse("the document has no paragraph to edit")
	}
	if err := r.write(frameSync, ygsync.EncodeUpdate(update)); err != nil {
		return Fail("an edit in a room", err)
	}
	taken := false
	if err := r.until(func(tag uint64, _ int, rest []byte) bool {
		taken = len(rest) > 0 && rest[0] == 1
		return tag == frameStatus
	}); err != nil {
		return heard("the answer to an edit in a room", err)
	}
	if !taken {
		return Refuse("the server did not take the edit")
	}
	return nil
}

func (s *Shop) editSettles(ctx context.Context) (Call, error) {
	if s.whole().Rooms == "" {
		return Call{}, Refuse("no server answers for the rooms of the documents")
	}
	had, err := s.version(ctx, s.Marked)
	if err != nil {
		return Call{}, err
	}
	r, err := s.enter(ctx, s.Marked)
	if err != nil {
		return Call{}, err
	}
	return Call{Act: func(ctx context.Context) (Answer, error) {
		defer func() { _ = r.conn.Close() }()
		began := time.Now()
		if err := r.edit(); err != nil {
			return Answer{}, err
		}
		if _, err := s.settled(ctx, s.Marked, had); err != nil {
			return Answer{}, err
		}
		took := time.Since(began)
		return Answer{Took: took}, pause(ctx, roomRest)
	}}, nil
}

func followsEvents(ctx context.Context, s *Shop, n int) ([]Call, error) {
	viewer, issue := s.whole().People[0], s.issue()
	var project string
	if err := s.stored(ctx, `select project_key from issues where key = $1`, []any{&project}, issue); err != nil {
		return nil, err
	}
	file, err := s.made(ctx, s.proven(either(post("", "/api/v1/agents/"+s.Session+"/artifacts", attached{newName() + ".txt", plainWords}))))
	if err != nil {
		return nil, err
	}
	question, err := s.made(ctx, s.proven(post("", onDocument(file, "asks"), s.agent(map[string]any{"question": plainWords}))))
	if err != nil {
		return nil, err
	}
	s.later(s.proven(s.closing(question)))
	access := Call{Method: http.MethodPut, Path: "/api/v2/projects/" + project + "/access/persons/" + viewer, Person: s.Person}
	if err := s.does(ctx, get(viewer, "/api/v2/me/inbox"), access); err != nil {
		return nil, err
	}
	access.Method = http.MethodDelete
	s.later(access)
	kind := func(ctx context.Context, kind string) (Answer, error) {
		done, err := s.whole().DB.Exec(ctx, `update people set member_kind = $2 where email = $1`, viewer, kind)
		if err == nil && done.RowsAffected() != 1 {
			err = Refuse("the copy does not know the program's own person")
		}
		return Answer{}, err
	}
	s.later(Call{Act: func(ctx context.Context) (Answer, error) { return kind(ctx, "full") }})
	if _, err := kind(ctx, "restricted"); err != nil {
		return nil, err
	}
	cites := map[string]string{"body": plainWords + ": dispatch://" + issue + "/ask/" + question}
	return rightBefore(func(s *Shop, ctx context.Context) (Call, error) {
		var since int64
		err := s.stored(ctx, `select max(id) from events`, []any{&since})
		if err != nil {
			return Call{}, err
		}
		call := post(s.Person, onIssue(issue, "comments"), cites)
		answer, err := s.Client.Do(ctx, call)
		if err != nil {
			return Call{}, err
		}
		s.Made(call, answer)
		return Call{Act: func(ctx context.Context) (Answer, error) { return s.replay(ctx, viewer, since) }}, nil
	})(ctx, s, n)
}

func (s *Shop) replay(ctx context.Context, viewer string, since int64) (Answer, error) {
	began := time.Now()
	conn, err := s.dial(ctx, viewer, s.Client.Base, "/ws/live?web_build=dev")
	if err != nil {
		return Answer{}, err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "events", "view": map[string]string{"kind": "events"}, "resume": map[string]string{"since": strconv.FormatInt(since, 10)}}); err != nil {
		return Answer{}, Fail("following the events", err)
	}
	for {
		var frame live.LiveEventFrame
		if err := conn.ReadJSON(&frame); err != nil {
			return Answer{}, heard("the next event", err)
		}
		if frame.Type == "error" || frame.Type == "ended" {
			return Answer{}, Refuse("the server ended the events")
		}
		var event struct {
			Type string `json:"type"`
		}
		if frame.Type == "event" && json.Unmarshal(frame.Event, &event) == nil && event.Type == "comment.created" {
			return Answer{Took: time.Since(began)}, nil
		}
	}
}
