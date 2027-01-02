package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type role struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Session string `json:"session"`
	Stream  int    `json:"stream"`
	Epoch   uint64 `json:"epoch"`
}

type state struct {
	Roles      []*role   `json:"roles"`
	Identities [4]string `json:"identities"`
	Leases     int       `json:"leases"`
	PerStream  int       `json:"per_stream"`
}

type options struct {
	dir      string
	urls     []string
	monitors []string
	stores   []string
	pids     string

	fill      float64
	roles     int
	leases    int
	meanBytes int

	layout  string
	steps   string
	label   string
	try     time.Duration
	reads   int
	lists   int
	both    int
	places  int
	limit   time.Duration
	warm    bool
	all     string
	rawRate int

	olds     []string
	messages int
	tries    int
	sizes    string
	hows     string
	delay    time.Duration
	pace     time.Duration
	answerIn time.Duration
}

const project = "ZZP"

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	if len(os.Args) < 2 {
		log.Fatal("usage: zzpages seed|check|lead|ladder|drop|size [flags]")
	}
	o := options{}
	set := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	set.StringVar(&o.dir, "dir", "/work/zz", "")
	urls := set.String("urls", "nats://127.0.0.1:4221,nats://127.0.0.1:4222,nats://127.0.0.1:4223", "")
	monitors := set.String("monitors", "http://127.0.0.1:8221,http://127.0.0.1:8222,http://127.0.0.1:8223", "")
	set.Float64Var(&o.fill, "fill", 0.95, "")
	set.IntVar(&o.roles, "roles", 2027, "")
	set.IntVar(&o.leases, "leases", 25000, "")
	set.IntVar(&o.meanBytes, "bytes", 2700, "")
	set.StringVar(&o.layout, "layout", "quiet", "")
	set.StringVar(&o.steps, "steps", "0,1,8,32,128,256,2x256", "")
	set.StringVar(&o.label, "label", "base", "")
	set.DurationVar(&o.try, "try", time.Second, "")
	set.IntVar(&o.reads, "reads", 0, "")
	set.IntVar(&o.lists, "lists", 0, "")
	set.IntVar(&o.both, "both", 0, "")
	set.IntVar(&o.places, "places", 256, "")
	set.DurationVar(&o.limit, "limit", 5*time.Minute, "")
	set.BoolVar(&o.warm, "warm", true, "")
	set.StringVar(&o.all, "all", "", "")
	set.IntVar(&o.rawRate, "rawrate", 10, "")
	olds := set.String("olds", "nats://127.0.0.1:4321,nats://127.0.0.1:4322,nats://127.0.0.1:4323", "")
	set.IntVar(&o.messages, "messages", 60000, "")
	set.IntVar(&moveHolders, "held", 500, "")
	set.IntVar(&moveAwake, "awake", 300, "")
	set.IntVar(&o.tries, "tries", 10, "")
	set.StringVar(&o.sizes, "sizes", "10,50,200", "")
	set.StringVar(&o.hows, "hows", "one,16,many", "")
	set.DurationVar(&o.delay, "delay", 0, "")
	set.DurationVar(&o.pace, "pace", 0, "")
	set.DurationVar(&o.answerIn, "answerin", 250*time.Millisecond, "")
	_ = set.Parse(os.Args[2:])
	o.olds = strings.Split(*olds, ",")
	o.urls, o.monitors = strings.Split(*urls, ","), strings.Split(*monitors, ",")
	for i := range o.urls {
		o.stores = append(o.stores, filepath.Join(o.dir, fmt.Sprintf("n%d", i+1)))
	}
	var err error
	switch os.Args[1] {
	case "size":
		err = size(o)
	case "seed":
		err = seed(o)
	case "check":
		err = check(o)
	case "lead":
		err = lead(o)
	case "drop":
		err = drop(o)
	case "moveseed":
		err = moveSeed(o)
	case "move":
		err = move(o)
	case "note":
		err = note(o)
	case "ladder":
		err = ladder(o)
	default:
		err = fmt.Errorf("no command %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
}

func (o options) statePath() string { return filepath.Join(o.dir, "state.json") }

func (o options) load() (*state, error) {
	raw, err := os.ReadFile(o.statePath())
	if err != nil {
		return nil, err
	}
	s := &state{}
	return s, json.Unmarshal(raw, s)
}

func (o options) save(s *state) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(o.statePath(), raw, 0o644)
}
