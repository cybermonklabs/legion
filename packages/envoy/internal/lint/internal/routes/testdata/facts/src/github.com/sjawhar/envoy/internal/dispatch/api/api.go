package api // want package:`\Q2 declarations: GET "/api/v1/users" (*api.server).listUsers; row POST "/items" (*api.server).createItemV2\E}$`

import "net/http"

// Version is what the packages that import this one name of it.
const Version = 2

type server struct{}

type callerRule struct{ Kind int }

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

type routeRow struct {
	Method  string
	Pattern string
	Caller  callerRule
	Handler http.HandlerFunc
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }

func (s *server) listUsers(w http.ResponseWriter, r *http.Request)    {}
func (s *server) createItemV2(w http.ResponseWriter, r *http.Request) {}
