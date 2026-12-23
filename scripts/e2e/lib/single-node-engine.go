//go:build ignore

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/natsgrant"
)

const engine = "notifications.dispatch.engine."

type rules struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

type permissions struct {
	Publish   rules `json:"publish"`
	Subscribe rules `json:"subscribe"`
}

type user struct {
	NKey        string       `json:"nkey"`
	Permissions *permissions `json:"permissions,omitempty"`
}

func main() {
	var err error
	switch {
	case len(os.Args) == 3 && os.Args[1] == "render":
		err = render(os.Args[2])
	case len(os.Args) == 6 && os.Args[1] == "observe":
		err = observe(os.Args[2], os.Args[3], os.Args[4], os.Args[5])
	default:
		err = errors.New("usage: single-node-engine render RUN_DIR | observe NATS_URL RUN_DIR PROJECT ISSUE")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func render(dir string) error {
	daemon := natsgrant.Daemon()
	grant := &permissions{rules{daemon.Publish, daemon.PublishDeny}, rules{daemon.Subscribe, daemon.SubscribeDeny}}
	withoutEngine := &permissions{grant.Publish, rules{
		Allow: slices.DeleteFunc(slices.Clone(daemon.Subscribe), func(subject string) bool { return subject == engine+">" }),
		Deny:  daemon.SubscribeDeny,
	}}
	monitor := &permissions{rules{Deny: []string{">"}}, rules{Allow: []string{engine + ">"}}}
	users := make([]user, 0, 4)
	for _, entry := range []struct {
		name  string
		grant *permissions
	}{
		{"legacy", nil},
		{"daemon", grant},
		{"daemon-without-engine", withoutEngine},
		{"engine-monitor", monitor},
	} {
		key, err := nkeys.CreateUser()
		if err != nil {
			return err
		}
		public, err := key.PublicKey()
		if err != nil {
			return err
		}
		if entry.grant != nil {
			seed, err := key.Seed()
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, "nats-"+entry.name+".seed"), seed, 0600); err != nil {
				return err
			}
		}
		users = append(users, user{public, entry.grant})
	}
	config := struct {
		Authorization struct {
			Users []user `json:"users"`
		} `json:"authorization"`
		NoAuthUser string `json:"no_auth_user"`
	}{NoAuthUser: users[0].NKey}
	config.Authorization.Users = users
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	return out.Encode(config)
}

func observe(url, dir, project, issue string) error {
	subject := engine + project + ".>"
	connect := func(role string) (*nats.Conn, <-chan error, error) {
		key, err := nats.NkeyOptionFromSeed(filepath.Join(dir, "nats-"+role+".seed"))
		if err != nil {
			return nil, nil, err
		}
		problems := make(chan error, 1)
		nc, err := nats.Connect(url, key, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			select {
			case problems <- err:
			default:
			}
		}))
		return nc, problems, err
	}
	denied, problems, err := connect("daemon-without-engine")
	if err != nil {
		return err
	}
	defer denied.Close()
	if _, err := denied.SubscribeSync(subject); err != nil {
		return err
	}
	select {
	case err := <-problems:
		if !strings.Contains(strings.ToLower(err.Error()), "permissions violation for subscription") {
			return fmt.Errorf("the withheld engine grant did not cause a subscription refusal: %w", err)
		}
	case <-time.After(5 * time.Second):
		return fmt.Errorf("the withheld engine grant did not refuse %s", subject)
	}
	fmt.Println("the daemon credential without the engine grant was refused")

	type feed struct {
		role     string
		messages <-chan *nats.Msg
		problems <-chan error
	}
	var feeds []feed
	for _, role := range []string{"daemon", "engine-monitor"} {
		nc, problems, err := connect(role)
		if err != nil {
			return err
		}
		defer nc.Close()
		messages := make(chan *nats.Msg, 32)
		if _, err := nc.ChanSubscribe(subject, messages); err != nil {
			return fmt.Errorf("%s engine subscription: %w", role, err)
		}
		if err := nc.FlushTimeout(5 * time.Second); err != nil {
			return err
		}
		feeds = append(feeds, feed{role, messages, problems})
	}
	fmt.Println("engine subscriptions ready")
	deadline := time.NewTimer(45 * time.Second)
	defer deadline.Stop()
	var eventID string
	for _, feed := range feeds {
		for {
			var msg *nats.Msg
			select {
			case err := <-feed.problems:
				return fmt.Errorf("%s engine subscription: %w", feed.role, err)
			case <-deadline.C:
				return fmt.Errorf("%s received no Dispatch status fact for %s before the deadline", feed.role, issue)
			case msg = <-feed.messages:
			}
			body := msg.Data
			var outer struct {
				Source  string `json:"source"`
				Payload string `json:"payload"`
			}
			if json.Unmarshal(body, &outer) == nil && outer.Source == "dispatch" {
				body = []byte(outer.Payload)
			}
			var fact engineevent.IssueStatusChangedEngine
			if json.Unmarshal(body, &fact) == nil && fact.Type == "issue.status_changed" && fact.IssueKey == issue &&
				fact.Payload.NewStatus == "todo" && fact.EventID != "" && fact.Revision > 0 && fact.RunEpoch > 0 {
				if eventID != "" && fact.EventID != eventID {
					return fmt.Errorf("%s received status event %s, want %s", feed.role, fact.EventID, eventID)
				}
				eventID = fact.EventID
				fmt.Println(string(body))
				break
			}
		}
	}
	return nil
}
