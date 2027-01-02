package onesource

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	stageAlone Word = "a request that no load sends"
	roomsRole       = "rooms"
	barModel        = "DISPATCH_COMMAND_BAR_MODEL_"
	wordsModel      = "DISPATCH_REWRITE_DEFINE_MODEL_"
)

var modelSettings = []string{"KIND", "ENDPOINT", "DEPLOYMENT", "KEY_FILE", "TOKENS_PER_MINUTE"}

func (s *Station) single(ctx context.Context, build Build, o *opened, pass Pass) (items []Item, err error) {
	tokens, err := OpenTokens(ctx, s.Dir, o.shop.Person)
	if err != nil {
		return nil, err
	}
	defer tokens.Close()
	shop, err := s.ofSingles(ctx, o, tokens)
	if err != nil {
		return nil, err
	}
	o.more = append(tokens.Settings(), "DISPATCH_ADMINS="+strings.ToLower(shop.Person))
	o.more = append(o.more, wordsLikeTheBar(s.Settings)...)
	if err := o.Restart(ctx); err != nil {
		return nil, Fail("the server for the requests that no load sends", err)
	}
	if rooms, none := s.Serve(ctx, build, roomsRole, o.tap.DSN(), o.more...); none != nil {
		s.Log.Say("no server answers for the rooms of the documents", Name("build", Word(build)), Failure("why", none))
	} else {
		shop.Rooms = rooms.Base
		defer func() { err = errors.Join(err, rooms.Stop()) }()
	}
	was := o.idle
	if err := o.Listen(ctx, s.Idle); err != nil {
		return nil, err
	}
	for text := range was {
		o.idle[text] = true
	}
	defer func() {
		if left, failed := shop.Clean(context.WithoutCancel(ctx)); failed != nil {
			s.Log.Say("some of what the requests made that no load sends is left", Failure("why", failed), Count("left", left))
		}
	}()
	alone := slices.DeleteFunc(Writes(), func(w Write) bool { return w.Alone == "" })
	last := slices.IndexFunc(alone, func(w Write) bool { return w.Name == eventsSeen })
	for _, some := range [][]Write{slices.Delete(slices.Clone(alone), last, last+1), alone[last : last+1]} {
		if some = slices.DeleteFunc(some, func(w Write) bool { return beyondNamed(w.Name) && beyondNamed("every request alone") }); len(some) == 0 {
			continue
		}
		found, err := o.Singles(ctx, s.Log, shop, some, pass)
		if err != nil {
			return nil, err
		}
		items = append(items, found...)
	}
	for _, item := range items {
		for id := range item.Plans {
			fmt.Printf("OF %s %s\n", id, item.Subject)
		}
		if item.Takes != nil {
			for id := range item.Takes.Calls {
				fmt.Printf("OF %s %s\n", id, item.Subject)
			}
			for id := range item.Takes.Within {
				fmt.Printf("OF %s %s\n", id, item.Subject)
			}
		}
	}
	return items, onDatabase(ctx, s.Database, func(db *pgx.Conn) error { return sayTexts(ctx, db) })
}

func (s *Station) ofSingles(ctx context.Context, o *opened, tokens *Tokens) (*Shop, error) {
	shop := &Shop{Client: o.Client, Documents: o.shop.Documents[:1], Person: o.shop.Person, People: o.shop.People, Session: o.shop.Session + "-alone", Marked: o.shop.Marked,
		Single: Single{Tokens: tokens, DB: o.DB, Reader: s.chosen.Reader, Taken: s.chosen.Stock.every(), Follower: s.chosen.Stock.Follower.Session}}
	s.Log.Say("the session with the most follows, when it was chosen", Count("facts", s.chosen.Stock.Follower.Facts))
	stand, err := shop.Level(ctx, s.Log, o.DB, s.chosen.Stock.Alone[0])
	if err != nil {
		return nil, err
	}
	shop.Issues = []string{stand.Issue}
	for _, one := range slices.Concat(s.chosen.Asked, s.chosen.Others) {
		shop.Taken = append(shop.Taken, one.Target.ID)
	}
	var status string
	if err := shop.stored(ctx, `select status from issues where key = $1`, []any{&status}, stand.Issue); err != nil {
		return nil, Fail("the issue for the requests that no load sends", err)
	}
	shop.later(shop.inStatus(stand.Issue, status))
	shop.later(Call{Act: shop.endsOutage})
	err = shop.stored(ctx, `select p.key from projects p where p.visibility = 'public' and not exists (select 1 from core_outage_items o where o.project = p.key and not o.ended)
		order by (select count(*) from issues i where i.project_key = p.key) desc, p.key limit 1`, []any{&shop.Project})
	if err != nil {
		return nil, Fail("the project for the requests that no load sends", err)
	}
	return shop, nil
}

func wordsLikeTheBar(settings []string) (more []string) {
	for _, one := range settings {
		name, of := strings.CutPrefix(one, barModel)
		if key, _, _ := strings.Cut(name, "="); of && slices.Contains(modelSettings, key) {
			more = append(more, wordsModel+name)
		}
	}
	return more
}

// Singles measures each of these requests by itself, in the rounds of Measure. One that the server refuses, or for
// which the copy has nothing, has no run, and the others go on.
func (b *Bench) Singles(ctx context.Context, log *Log, shop *Shop, requests []Write, pass Pass) ([]Item, error) {
	one := func(ctx context.Context, i int) (*Turn, error) {
		at := Item{Item: requests[i].Alone, Largest: true}
		turns, err := b.Writes(ctx, shop, requests[i:i+1], at, i)
		if err == nil {
			run, failed := turns[0].run, false
			turns[0].run = func(ctx context.Context, turn *Turn, runs int) (got part, err error) {
				if failed {
					return got, nil
				}
				got, err = run(ctx, turn, runs)
				failed = err != nil
				return got, leaves(log, requests[i].Name, err)
			}
			return turns[0], nil
		}
		at.Subject, at.Write, at.Limit = string(requests[i].Name), true, writeLimits.P95
		return &Turn{item: at, group: i, plans: map[string]Plan{}, run: func(context.Context, *Turn, int) (part, error) { return part{}, nil }}, leaves(log, requests[i].Name, err)
	}
	turns := make([]*Turn, len(requests))
	for i := range requests {
		var err error
		if turns[i], err = one(ctx, i); err != nil {
			return nil, err
		}
	}
	return b.Measure(ctx, turns, Pass{Against: pass.Against, Either: pass.Either, Sets: pass.Sets, AtStart: pass.AtStart}, func(ctx context.Context, group int) ([]*Turn, error) {
		turn, err := one(ctx, group)
		return []*Turn{turn}, err
	})
}

func leaves(log *Log, request Word, err error) error {
	if err == nil || !ofTheRequest(err) {
		return err
	}
	log.Say("a request that no load sends has no result", Name("subject", request), Failure("why", err))
	return nil
}

func ofTheRequest(err error) bool {
	if _, by := errors.AsType[*pgconn.PgError](err); by {
		return true
	}
	if no, by := errors.AsType[refused](err); by {
		return no.Status < http.StatusInternalServerError || no.code != ""
	}
	for err != nil {
		own, is := err.(failure)
		if !is {
			return false
		}
		if err = own.cause; err == nil {
			return true
		}
	}
	return false
}
