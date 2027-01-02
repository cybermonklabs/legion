package main

import (
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
)

// campaignSQLProxy is the Auth Proxy each shape run connects through, nil in a dry run that connects
// directly. A size left empty is cluster.sh's default, and a fleet's own args come before CPU and Memory.
type campaignSQLProxy struct {
	Image          string `json:"image"`
	ServiceAccount string `json:"service_account"`
	AdminAddress   string `json:"admin_address"`
	Version        string `json:"version,omitempty"`
	CPU            string `json:"cpu,omitempty"`
	Memory         string `json:"memory,omitempty"`
	DriverCPU      string `json:"driver_cpu,omitempty"`
	DriverMemory   string `json:"driver_memory,omitempty"`
}

var (
	campaignProxyImage   = regexp.MustCompile(`^[a-z0-9.-]+\.[a-z]+(:[0-9]+)?/[a-z0-9._/-]+:[0-9][A-Za-z0-9_.-]{0,127}@sha256:[0-9a-f]{64}$`)
	campaignProxyAccount = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	campaignProxyCPU     = regexp.MustCompile(`^[1-9][0-9]?$`)
	campaignProxyMemory  = regexp.MustCompile(`^[1-9][0-9]{0,2}Gi$`)
)

func campaignSQLProxyFlags(fs *flag.FlagSet) *campaignSQLProxy {
	p := &campaignSQLProxy{}
	fs.StringVar(&p.Image, "sql-proxy-image", "", "Google's Cloud SQL Auth Proxy, which Dispatch's servers and the neighbour load of every shape run connect through as production's do, as REF:<version>@sha256:<digest>, an image that holds a shell (required without -dry-run; with -dry-run, none connects each run directly)")
	fs.StringVar(&p.ServiceAccount, "sql-proxy-service-account", "", "the namespace's ServiceAccount that the pods with a proxy run as, whose Google account may connect to the scratch instances (comes with -sql-proxy-image)")
	fs.StringVar(&p.AdminAddress, "sql-proxy-admin-address", "", "the IP address where the pods with a proxy reach sqladmin.googleapis.com (comes with -sql-proxy-image)")
	fs.StringVar(&p.Version, "sql-proxy-version", "", "the version of the Auth Proxy that production runs, as 2.26.2, to which shapes-report holds each run and which -sql-proxy-image's tag must name (required without -dry-run)")
	fs.StringVar(&p.CPU, "sql-proxy-cpu", "", "whole CPUs of the proxy beside each Dispatch server, but on a fleet whose args give --sql-proxy-cpu (default cluster.sh's)")
	fs.StringVar(&p.Memory, "sql-proxy-memory", "", "memory of the proxy beside each Dispatch server in whole Gi, but on a fleet whose args give --sql-proxy-memory (default cluster.sh's)")
	fs.StringVar(&p.DriverCPU, "driver-sql-proxy-cpu", "", "whole CPUs of the proxy beside the driver, which the neighbour load goes through (default cluster.sh's)")
	fs.StringVar(&p.DriverMemory, "driver-sql-proxy-memory", "", "memory of the proxy beside the driver in whole Gi (default cluster.sh's)")
	return p
}

// checked is p, or nil where a dry run gives none of it: a counted run that connected directly would
// count for no CPU line, so a campaign that is no dry run is refused without it.
func (p *campaignSQLProxy) checked(dryRun bool) (*campaignSQLProxy, error) {
	if p == nil || *p == (campaignSQLProxy{}) {
		if dryRun {
			return nil, nil
		}
		return nil, errors.New("-sql-proxy-image, -sql-proxy-service-account, -sql-proxy-admin-address and -sql-proxy-version are required: every counted run connects through the Cloud SQL Auth Proxy in production's version, and one that does not counts for no CPU line; only -dry-run goes without them")
	}
	if p.Image == "" && p.ServiceAccount == "" && p.AdminAddress == "" {
		for _, f := range []struct{ flag, value string }{{"sql-proxy-cpu", p.CPU}, {"sql-proxy-memory", p.Memory}, {"driver-sql-proxy-cpu", p.DriverCPU},
			{"driver-sql-proxy-memory", p.DriverMemory}, {"sql-proxy-version", p.Version}} {
			if f.value != "" {
				return nil, fmt.Errorf("-%s belongs to the Auth Proxy that -sql-proxy-image, -sql-proxy-service-account and -sql-proxy-admin-address give, and none of them is given", f.flag)
			}
		}
	}
	for _, f := range []struct{ flag, value string }{{"sql-proxy-image", p.Image}, {"sql-proxy-service-account", p.ServiceAccount}, {"sql-proxy-admin-address", p.AdminAddress}} {
		if f.value == "" {
			return nil, fmt.Errorf("-%s is required beside the other -sql-proxy flags: -sql-proxy-image, -sql-proxy-service-account and -sql-proxy-admin-address come together", f.flag)
		}
	}
	if p.Version == "" && !dryRun {
		return nil, errors.New("-sql-proxy-version is required: production's version of the Auth Proxy, to which shapes-report holds each run")
	}
	if !campaignProxyImage.MatchString(p.Image) {
		return nil, fmt.Errorf("-sql-proxy-image %q is not REF:<version>@sha256:<64 hex digits>: the tag names the version, and a pod runs an image by digest", p.Image)
	}
	if got := sqlProxyVersion(p.Image); p.Version != "" && got != p.Version {
		return nil, fmt.Errorf("-sql-proxy-image %s is version %s, and -sql-proxy-version, production's, is %s: every run would be void", p.Image, got, p.Version)
	}
	if !campaignProxyAccount.MatchString(p.ServiceAccount) {
		return nil, fmt.Errorf("-sql-proxy-service-account %q is not a ServiceAccount's name", p.ServiceAccount)
	}
	if _, err := netip.ParseAddr(p.AdminAddress); err != nil {
		return nil, fmt.Errorf("-sql-proxy-admin-address %q is not an IP address", p.AdminAddress)
	}
	for _, f := range []struct {
		flag, value, what string
		form              *regexp.Regexp
	}{{"sql-proxy-cpu", p.CPU, "a whole number of CPUs from 1 to 99", campaignProxyCPU}, {"driver-sql-proxy-cpu", p.DriverCPU, "a whole number of CPUs from 1 to 99", campaignProxyCPU},
		{"sql-proxy-memory", p.Memory, "a whole number of Gi", campaignProxyMemory}, {"driver-sql-proxy-memory", p.DriverMemory, "a whole number of Gi", campaignProxyMemory}} {
		if f.value != "" && !f.form.MatchString(f.value) {
			return nil, fmt.Errorf("-%s %q is not %s", f.flag, f.value, f.what)
		}
	}
	return p, nil
}

// fleetArgs is what a run of fleet gives cluster.sh for its servers and its proxy. cluster.sh refuses a
// flag given twice, and a proxy's size with no proxy, as in the dry run of a table made for the campaign.
func (p *campaignSQLProxy) fleetArgs(fleet tableFleet) []string {
	if p == nil {
		var args []string
		for i := 0; i+1 < len(fleet.Args); i += 2 {
			if !slices.Contains(tableFleetProxyFlags, fleet.Args[i]) {
				args = append(args, fleet.Args[i], fleet.Args[i+1])
			}
		}
		return args
	}
	args := append(slices.Clone(fleet.Args), "--sql-proxy-image", p.Image, "--sql-proxy-service-account", p.ServiceAccount, "--sql-proxy-admin-address", p.AdminAddress)
	for _, f := range []struct{ flag, value string }{{"--sql-proxy-cpu", p.CPU}, {"--sql-proxy-memory", p.Memory},
		{"--driver-sql-proxy-cpu", p.DriverCPU}, {"--driver-sql-proxy-memory", p.DriverMemory}} {
		if f.value != "" && !slices.Contains(fleet.Args, f.flag) {
			args = append(args, f.flag, f.value)
		}
	}
	return args
}

func (c *campaign) connectionLine() string {
	p := c.st.Config.SQLProxy
	if p == nil {
		return "Dispatch's servers and the neighbour load connected directly to each instance, not through production's Cloud SQL Auth Proxy, so none of this dry run's CPU figures is used."
	}
	line := "Dispatch's servers and the neighbour load connected through the Cloud SQL Auth Proxy, version " + sqlProxyVersion(p.Image) + " (`" + p.Image + "`)"
	if c.st.Config.DryRun {
		line += "; none of this dry run's CPU figures is used"
	}
	return line + "."
}
