package changeplan

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

// Post is a comment or an ask on an issue, as the person reads it: its id, its kind (comment,
// reply, suggestion or ask), its issue, the thread a reply is in ("comment:<id>" or "ask:<id>"),
// who wrote it, its words, its state, when it was written, and for an ask the person asked, its
// option labels, whether it takes several, and when its question was last edited ("null" when
// never).
type Post struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Issue    string    `json:"issue"`
	In       string    `json:"in,omitempty"`
	Author   string    `json:"author"`
	Body     string    `json:"body"`
	State    string    `json:"state"`
	At       time.Time `json:"at"`
	AskedOf  string    `json:"asked_of,omitempty"`
	Options  []string  `json:"options,omitempty"`
	Multiple bool      `json:"multiple,omitempty"`
	EditedAt string    `json:"edited_at,omitempty"`
}

const (
	postsShown = 15
	postWords  = 300
)

func (p *planner) thread(key string) ([]Post, error) {
	if posts, read := p.threads[key]; read {
		return posts, nil
	}
	posts, err := p.source.Thread(p.ctx, key)
	if err != nil {
		return nil, err
	}
	p.threads[key] = posts
	return posts, nil
}

func (p *planner) contextIssues() []string {
	var keys []string
	for _, key := range append(append([]string{p.request.Issue}, p.named...), p.targets...) {
		if key != "" && p.issues[key] != nil && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys[:min(len(keys), 5)]
}

func (p *planner) postTargets(keep func(Post) bool) ([]target, error) {
	var found []target
	read := 0
	for _, key := range p.contextIssues() {
		posts, err := p.thread(key)
		if err != nil {
			return nil, err
		}
		read += len(posts)
		posts = slices.SortedFunc(slices.Values(posts), func(a, b Post) int { return b.At.Compare(a.At) })
		for _, post := range posts {
			if len(found) == postsShown {
				break
			}
			if !keep(post) {
				continue
			}
			by, err := p.author(post)
			if err != nil {
				return nil, err
			}
			about := map[string]any{"kind": post.Kind, "on": key, "by": by, "says": cut(post.Body, postWords), "state": post.State}
			if post.Kind == "ask" {
				about["options"] = post.Options
				if post.AskedOf != "" {
					about["asked_of"] = p.personName(post.AskedOf)
				}
			}
			found = append(found, target{id: p.alias(post.ID), issue: key, about: about, post: post})
		}
	}
	if err := p.source.Note(p.ctx, "Read "+counted(read, "comment and ask")); err != nil {
		return nil, err
	}
	return found, nil
}

func (p *planner) alias(id string) string {
	at := slices.Index(p.aliases, id)
	if at < 0 {
		p.aliases = append(p.aliases, id)
		at = len(p.aliases) - 1
	}
	return "post" + strconv.Itoa(at+1)
}

func (p *planner) author(post Post) (string, error) {
	if strings.Contains(post.Author, "@") {
		return p.personName(post.Author), nil
	}
	for _, issue := range []string{post.Issue, ""} {
		agents, err := p.agentsOf(issue)
		if err != nil {
			return "", err
		}
		for _, agent := range agents {
			if agent.ID == post.Author {
				return strings.TrimSpace(agent.Title + " (agent, " + cmpOr(agent.Role, "no role") + ")"), nil
			}
		}
	}
	return post.Author, nil
}

func (p *planner) agentsOf(issue string) ([]Agent, error) {
	if agents, read := p.agents[issue]; read {
		return agents, nil
	}
	agents, err := p.source.Agents(p.ctx, issue)
	if err != nil {
		return nil, err
	}
	p.agents[issue] = agents
	return agents, nil
}

func cut(words string, most int) string {
	if runes := []rune(words); len(runes) > most {
		return string(runes[:most]) + "…"
	}
	return words
}

func (p *planner) postName(t target) string {
	by := t.about.(map[string]any)["by"]
	switch t.post.Kind {
	case "ask":
		return "the ask on " + t.issue
	default:
		return "the comment by " + by.(string) + " on " + t.issue
	}
}

func (p *planner) askedOf(t target) map[string]agentloop.Question {
	options := map[string]string{anyone: "`request` names nobody to answer, such as: ask whether ..., or ask the assignee or the owner of the issue."}
	for _, person := range p.people {
		options[person.Email] = strings.TrimSpace(person.Name + " " + person.Email)
	}
	return map[string]agentloop.Question{"to": choice(options, "Whom does `request` ask to answer its question on issue `ask_on.%s`? Answer any when it names no one, or names the issue's assignee or owner without a name.", t.id)}
}

func (p *planner) answerOptions(t target) map[string]agentloop.Question {
	options := map[string]string{none: "`request` gives its answer only in words of its own, choosing none of the options."}
	for i, label := range t.post.Options {
		options[strconv.Itoa(i+1)] = label
	}
	return map[string]agentloop.Question{"option": choice(options, "Which option of ask `asks.%s` does `request` choose as its answer?", t.id)}
}
