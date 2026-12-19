package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/google/uuid"
)

// postset posts each body of -bodies in name order, one at a time, as its event (the file name
// before the first "-"), under a delivery GUID made from -prefix and the name, so a second postset
// with the same prefix (and -redelivery) is GitHub's redelivery of the same deliveries, and writes
// each answer as a sentLine of class "set".
func postset(args []string) error {
	fs := flag.NewFlagSet("postset", flag.ExitOnError)
	url := fs.String("url", "", "the listener's GitHub webhook URL")
	secret := fs.String("secret", "", "the listener's GitHub webhook secret")
	dirs := fs.String("bodies", "", "the comma-separated directories of bodies, <event>-<rest>.json")
	prefix := fs.String("prefix", "", "the prefix each delivery GUID is made from")
	out := fs.String("out", "", "the answers file")
	redelivery := fs.Bool("redelivery", false, "mark each send a redelivery")
	gap := fs.Duration("gap", 200*time.Millisecond, "the pause after each answer")
	_ = fs.Parse(args)
	var bodies []delivery
	for _, dir := range list(*dirs) {
		read, err := readBodyFiles(dir, "*.json", "")
		if err != nil {
			return err
		}
		bodies = append(bodies, read...)
	}
	if len(bodies) == 0 {
		return fmt.Errorf("no body in %s", *dirs)
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	s := sender{url: *url, secret: *secret, client: &http.Client{}, keepAnswer: true}
	for _, d := range bodies {
		guid := uuid.NewSHA1(uuid.NameSpaceURL, []byte("cilanehub/"+*prefix+"/"+d.name)).String()
		line := s.post("set", d, guid, *redelivery)
		b, _ := json.Marshal(line)
		if _, err := f.Write(append(b, '\n')); err != nil {
			return err
		}
		fmt.Printf("postset: %s %s %s -> %d %q %s\n", line.Event, d.name, guid, line.Status, line.Answer, line.Err)
		time.Sleep(*gap)
	}
	return nil
}
