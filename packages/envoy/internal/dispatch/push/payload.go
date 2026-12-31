package push

import (
	"encoding/json"
	"errors"
	"html"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/push/webpush"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const maxWaitingIDs = 50

type waitingForPerson struct {
	pairs      map[string]WaitingPair
	ids        []string
	checked    bool
	membership error
}

func populateWaiting(people map[string]*waitingForPerson, pairs []WaitingPair) {
	for _, pair := range pairs {
		if p := people[pair.Login]; p != nil {
			p.pairs[pair.AskID] = pair
		}
	}
	for _, p := range people {
		p.ids = make([]string, 0, len(p.pairs))
		for id := range p.pairs {
			p.ids = append(p.ids, id)
		}
		slices.Sort(p.ids)
		p.ids = p.ids[:min(len(p.ids), maxWaitingIDs)]
	}
}

type notification struct {
	Title    string           `json:"title"`
	Body     string           `json:"body"`
	Navigate string           `json:"navigate"`
	Tag      string           `json:"tag"`
	Lang     string           `json:"lang"`
	Silent   bool             `json:"silent"`
	Mutable  bool             `json:"mutable"`
	Data     notificationData `json:"data"`
}

type notificationData struct {
	Title               string   `json:"title"`
	Body                string   `json:"body"`
	AskID               string   `json:"ask_id"`
	RecipientLogin      string   `json:"recipient_login"`
	ArtifactID          *string  `json:"artifact_id,omitempty"`
	ApprovalArtifactIDs []string `json:"approval_artifact_ids,omitempty"`
	Waiting             []string `json:"waiting"`
	Complete            bool     `json:"complete"`
	AsOf                string   `json:"as_of"`
	FoundAt             string   `json:"found_at"`
	Navigate            string   `json:"navigate"`
}

type message struct {
	WebPush      int          `json:"web_push"`
	Mutable      bool         `json:"mutable"`
	Notification notification `json:"notification"`
}

func (s *Sender) payload(pair WaitingPair, person *waitingForPerson, origin string, found time.Time) ([]byte, error) {
	if !slices.Contains(s.cfg.ServedOrigins, origin) || slices.Contains(s.cfg.FormerOrigins, origin) {
		origin = s.cfg.CanonicalOrigin
	}
	origin = strings.TrimRight(origin, "/")
	var title, navigate string
	var artifactID *string
	switch {
	case pair.IssueKey != nil && pair.IssueTitle != nil:
		title = *pair.IssueKey + ": " + *pair.IssueTitle
		navigate = origin + "/issues/" + url.PathEscape(*pair.IssueKey) + "/asks/" + url.PathEscape(pair.AskID)
	case pair.DocumentName != nil && pair.ProjectKey == "":
		title = "Agent: " + *pair.DocumentName
		navigate = origin + "/?item=" + url.QueryEscape(pair.AskID)
		artifactID = pair.ArtifactID
	case pair.DocumentName != nil && pair.DocumentSlug != nil:
		title = pair.ProjectKey + ": " + *pair.DocumentName
		navigate = origin + "/projects/" + url.PathEscape(pair.ProjectKey) + "/documents/" + url.PathEscape(*pair.DocumentSlug) + "?ask=" + url.QueryEscape(pair.AskID)
		artifactID = pair.ArtifactID
	default:
		return nil, errors.New("push ask has no notification address")
	}
	m := message{
		WebPush: 8030,
		Mutable: true,
		Notification: notification{
			Title:    "Dispatch",
			Body:     "Open Dispatch to see what needs your attention.",
			Navigate: origin,
			Tag:      "dispatch-push",
			Lang:     "en",
			Mutable:  true,
			Data: notificationData{
				Title:               firstRunes(title, 200),
				Body:                plainQuestion(pair.Question),
				AskID:               pair.AskID,
				RecipientLogin:      pair.Login,
				ArtifactID:          artifactID,
				ApprovalArtifactIDs: pair.ApprovalArtifactIDs,
				Waiting:             person.ids,
				Complete:            len(person.ids) == len(person.pairs),
				AsOf:                pair.AsOf.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
				FoundAt:             found.UTC().Format(time.RFC3339Nano),
				Navigate:            navigate,
			},
		},
	}
	payload, err := json.Marshal(m)
	if err != nil || len(payload) <= webpush.MaxPlaintextSize {
		return payload, err
	}
	over := len(payload) - webpush.MaxPlaintextSize
	data := &m.Notification.Data
	if data.Complete {
		over++
	}
	data.Complete = false
	keep := len(data.Waiting)
	for keep > 0 && over > 0 {
		keep--
		over -= len(data.Waiting[keep]) + 2
		if keep > 0 {
			over--
		}
	}
	if over > 0 {
		return nil, errors.New("push payload exceeds the record limit without waiting IDs")
	}
	data.Waiting = data.Waiting[:keep]
	return json.Marshal(m)
}

func firstRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

var questionParser = goldmark.New(goldmark.WithExtensions(extension.GFM)).Parser()

func plainQuestion(question string) string {
	source := []byte(question)
	var plain strings.Builder
	left := 120
	appendText := func(part string) {
		for _, r := range part {
			if left == 0 {
				return
			}
			plain.WriteRune(r)
			left--
		}
	}
	root := questionParser.Parse(text.NewReader(source))
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			if node.Type() == ast.TypeBlock && node.NextSibling() != nil {
				appendText("\n")
			}
		} else {
			switch n := node.(type) {
			case *ast.Text:
				value := n.Value(source)
				if n.Parent().Kind() == ast.KindCodeSpan {
					appendText(string(value))
				} else {
					appendText(html.UnescapeString(string(util.UnescapePunctuations(value))))
				}
				if n.HardLineBreak() || n.SoftLineBreak() {
					appendText("\n")
				}
			case *ast.String:
				appendText(string(n.Value))
			case *ast.AutoLink:
				appendText(string(n.Label(source)))
			case *ast.RawHTML:
				for i := 0; i < n.Segments.Len() && left > 0; i++ {
					segment := n.Segments.At(i)
					appendText(string(segment.Value(source)))
				}
			case *ast.CodeBlock, *ast.FencedCodeBlock, *ast.HTMLBlock:
				for i := 0; i < node.Lines().Len() && left > 0; i++ {
					segment := node.Lines().At(i)
					appendText(string(segment.Value(source)))
				}
				if block, ok := n.(*ast.HTMLBlock); ok && block.HasClosure() && left > 0 {
					appendText(string(block.ClosureLine.Value(source)))
				}
			}
		}
		if left == 0 {
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return plain.String()
}
