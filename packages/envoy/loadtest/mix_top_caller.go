package main

import "fmt"

type mixTopCaller struct {
	Kind     string  `json:"kind"`
	Client   string  `json:"client"`
	Unnamed  bool    `json:"unnamed,omitempty"`
	Requests float64 `json:"requests"`
	Share    float64 `json:"share"`
}

type mixCallerID struct{ kind, caller, client string }

type mixCallerTallies map[mixKey]map[mixCallerID]map[string]float64

func (m mixCallerTallies) add(line requestLine) {
	key, client := mixKey{line.Method, line.Route}, parseUserAgent(line.UserAgent).Product
	id := mixCallerID{kind: line.CallerKind, caller: line.Caller}
	if line.Caller == "" {
		id.client = client
	}
	if m[key] == nil {
		m[key] = map[mixCallerID]map[string]float64{}
	}
	if m[key][id] == nil {
		m[key][id] = map[string]float64{}
	}
	m[key][id][client]++
}

func (m mixCallerTallies) top(key mixKey) *mixTopCaller {
	var all float64
	var top mixTopCaller
	for id, clients := range m[key] {
		caller := mixTopCaller{Kind: id.kind, Unnamed: id.caller == ""}
		most := 0.0
		for _, client := range sortedKeys(clients) {
			caller.Requests += clients[client]
			if clients[client] > most {
				most, caller.Client = clients[client], client
			}
		}
		all += caller.Requests
		if caller.Requests > top.Requests {
			top = caller
		}
	}
	if 2*top.Requests <= all {
		return nil
	}
	top.Share = top.Requests / all
	return &top
}

func (c mixTopCaller) words() string {
	if c.Unnamed {
		return fmt.Sprintf("the callers of kind `%s` with the client `%s`, which the log does not tell apart,", c.Kind, c.Client)
	}
	return fmt.Sprintf("a caller of kind `%s` with the client `%s`", c.Kind, c.Client)
}

type mixRouteTopCaller struct {
	Name string `json:"name"`
	mixTopCaller
}

func (s *mixSetup) topCallers() []mixRouteTopCaller {
	var out []mixRouteTopCaller
	for i := range s.doc.Routes {
		if r := &s.doc.Routes[i]; r.TopCaller != nil {
			out = append(out, mixRouteTopCaller{Name: mixEntryName(r.Method, r.Route, ""), mixTopCaller: *r.TopCaller})
		}
	}
	return out
}
