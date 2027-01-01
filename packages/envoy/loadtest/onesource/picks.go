package onesource

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"

	"github.com/jackc/pgx/v5"
)

// Picks are the items that a run has chosen, in the form in which its record keeps them. A login
// stands in it as a fingerprint with the run's own salt.
type Picks struct {
	Salt   string `json:"salt"`
	Reader string `json:"reader"`
	Times  Times  `json:"times"`
	Stock  Stock  `json:"stock"`
	Items  []Pick `json:"items"`

	Sessions []string `json:"sessions_with_answers,omitempty"`
}

// Pick is one item of a list.
type Pick struct {
	List     Word     `json:"list"`
	Place    string   `json:"place"`
	ID       string   `json:"id,omitempty"`
	Who      string   `json:"who,omitempty"`
	Largest  bool     `json:"largest,omitempty"`
	Sessions []string `json:"sessions,omitempty"`
}

func (p *Picks) print(login string) string {
	if login == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(p.Salt + "\x00" + login))
	return hex.EncodeToString(sum[:12])
}

func (c *Chosen) picks() (*Picks, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, Fail("the salt of the record", err)
	}
	p := &Picks{Salt: hex.EncodeToString(salt), Times: c.Times, Stock: c.Stock, Sessions: c.Sessions}
	p.Reader = p.print(c.Reader)
	for _, all := range [][]Asked{c.Asked, c.Others} {
		for _, one := range all {
			p.Items = append(p.Items, Pick{List: one.List.Name, Place: one.Target.Place, ID: one.Target.ID, Who: p.print(one.Target.Who), Largest: one.Target.Largest, Sessions: one.Target.sessions})
		}
	}
	return p, nil
}

const everybody = `select email from people union select author ->> 'id' from comments where author ->> 'kind' = 'user' and author ->> 'id' is not null`

func (p *Picks) chosen(ctx context.Context, db *pgx.Conn) (*Chosen, error) {
	logins, err := column(ctx, db, everybody)
	if err != nil {
		return nil, Fail("the people of the copy", err)
	}
	by := map[string]string{"": ""}
	for _, login := range logins {
		by[p.print(login)] = login
	}
	c := &Chosen{Reader: by[p.Reader], Times: p.Times, Stock: p.Stock, Sessions: p.Sessions}
	if c.Reader == "" {
		return nil, Refuse("the person who reads is not on this clone")
	}
	lists, others := map[Word]List{}, map[Word]bool{}
	for _, list := range Lists(c.Reader) {
		lists[list.Name] = list
	}
	for _, list := range Others(c.Reader) {
		lists[list.Name], others[list.Name] = list, true
	}
	for _, one := range p.Items {
		list, known := lists[one.List]
		who, there := by[one.Who]
		if !known || !there {
			return nil, Refuse("an item that the record names is not on this clone")
		}
		asked := Asked{list, Target{Place: one.Place, ID: one.ID, Who: who, Largest: one.Largest, sessions: one.Sessions}}
		if others[one.List] {
			c.Others = append(c.Others, asked)
		} else {
			c.Asked = append(c.Asked, asked)
		}
	}
	return c, worded(ctx, db, c.Others)
}
