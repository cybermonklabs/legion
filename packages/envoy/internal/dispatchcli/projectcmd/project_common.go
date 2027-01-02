package projectcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
	"github.com/spf13/cobra"
)

const (
	projectSource       = "Dispatch API"
	projectNoInput      = "None. The command does not read stdin."
	projectPageLimit    = 50
	projectPageLimitMax = 200
)

var projectFields = []string{"key", "name", "open_asks", "gated_steps", "/gated_steps/-", "default_repository", "proven_sessions", "created_at", "default_assignee"}

var architectureSourceFields = []string{"project", "repo", "branch", "enabled", "created_by", "/created_by/kind", "/created_by/id", "/created_by/login", "created_at", "last_sync_at", "last_commit", "last_error", "components"}

var (
	architectureOwner = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	architectureName  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

type projectRow struct {
	Key               string  `json:"key"`
	Name              string  `json:"name"`
	ProvenSessions    bool    `json:"proven_sessions"`
	CreatedAt         string  `json:"created_at"`
	DefaultAssignee   *string `json:"default_assignee"`
	DefaultRepository *string `json:"default_repository"`
}

type projectPage[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

type architectureSource struct {
	Repo       string  `json:"repo"`
	Branch     string  `json:"branch"`
	LastSyncAt *string `json:"last_sync_at"`
	LastCommit *string `json:"last_commit"`
	LastError  *string `json:"last_error"`
	Components int     `json:"components"`
}

type projectArg struct {
	name  string
	value any
}

func projectArgsPreview(x dispatchcli.Exec, args ...projectArg) error {
	var b bytes.Buffer
	b.WriteString("{")
	for i, arg := range args {
		if i > 0 {
			b.WriteString(",")
		}
		var value bytes.Buffer
		enc := json.NewEncoder(&value)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(arg.value); err != nil {
			return err
		}
		name, err := json.Marshal(arg.name)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "\n  %s: %s", name, bytes.TrimSpace(value.Bytes()))
	}
	if len(args) > 0 {
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return x.Print(clikit.Composite, b.Bytes(), b.String())
}

func projectGivenArgs(x dispatchcli.Exec, flags ...string) []projectArg {
	var args []projectArg
	for _, flag := range flags {
		f := x.Command().Flags().Lookup(flag)
		if f == nil || !f.Changed {
			continue
		}
		var value any = f.Value.String()
		if n, err := strconv.Atoi(f.Value.String()); err == nil && f.Value.Type() == "int" {
			value = n
		}
		if f.Value.Type() == "bool" {
			value = f.Value.String() == "true"
		}
		args = append(args, projectArg{name: strings.ReplaceAll(flag, "-", "_"), value: value})
	}
	return args
}

func projectPageFlags(cmd *cobra.Command, noun string) {
	cmd.Flags().Int("limit", projectPageLimit, fmt.Sprintf("Maximum %s in one page, from 1 to %d", noun, projectPageLimitMax))
	cmd.Flags().Int("offset", 0, fmt.Sprintf("Skip this many %s", noun))
	cmd.Flags().Bool("all", false, fmt.Sprintf("Read every one of the %s, in pages of %d, and print them with their total", noun, wholelist.PageSize))
}

func projectWantsAll(x dispatchcli.Exec) (bool, error) {
	flags := x.Command().Flags()
	all, _ := flags.GetBool("all")
	if all && (flags.Changed("limit") || flags.Changed("offset")) {
		return false, clikit.Usage("--all reads every row, so it takes no --limit or --offset.")
	}
	return all, nil
}

func projectPageQuery(x dispatchcli.Exec) (url.Values, error) {
	flags := x.Command().Flags()
	limit, _ := flags.GetInt("limit")
	offset, _ := flags.GetInt("offset")
	if limit < 1 || limit > projectPageLimitMax {
		return nil, clikit.Usage(fmt.Sprintf("--limit must be from 1 to %d.", projectPageLimitMax))
	}
	if offset < 0 {
		return nil, clikit.Usage("--offset must be zero or greater.")
	}
	query := url.Values{"limit": {strconv.Itoa(limit)}}
	if offset > 0 {
		query.Set("offset", strconv.Itoa(offset))
	}
	return query, nil
}

func projectReadAll(ctx context.Context, x dispatchcli.Exec, step string, path map[string]string, key string) ([]json.RawMessage, []byte, error) {
	read := func(ctx context.Context, limit, offset int) (wholelist.Page[json.RawMessage], error) {
		var page wholelist.Page[json.RawMessage]
		query := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
		_, err := x.Step(ctx, step, dispatchcli.StepInput{Path: path, Query: query}, &page)
		return page, err
	}
	keyOf := func(row json.RawMessage) string {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(row, &fields)
		return string(fields[key])
	}
	rows, err := wholelist.Read(ctx, read, keyOf, wholelist.KeptChanging)
	if err != nil {
		return nil, nil, err
	}
	body, err := json.Marshal(struct {
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}{rows, len(rows)})
	if err != nil {
		return nil, nil, err
	}
	return rows, append(body, '\n'), nil
}

func projectRowsOf[T any](raw []json.RawMessage) ([]T, error) {
	rows := make([]T, 0, len(raw))
	for _, r := range raw {
		var row T
		if err := json.Unmarshal(r, &row); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func projectNextPage(offset, count, total int) string {
	if count > 0 && offset+count < total {
		return fmt.Sprintf("\nNext page: offset %d.", offset+count)
	}
	return ""
}

func projectFlag(x dispatchcli.Exec, name string) (string, bool) {
	f := x.Command().Flags().Lookup(name)
	if f == nil || !f.Changed {
		return "", false
	}
	return f.Value.String(), true
}

func architectureRepoProblem(repo string) error {
	owner, name, found := strings.Cut(repo, "/")
	if found && architectureOwner.MatchString(owner) && architectureName.MatchString(name) && name != "." && name != ".." {
		return nil
	}
	return clikit.Usage("--repo is not a repository: give it as owner/name, such as acme/infra.")
}

func architectureComponents(n int) string {
	if n == 1 {
		return "1 component"
	}
	return strconv.Itoa(n) + " components"
}

func projectValueOr(value *string, missing string) string {
	if value == nil {
		return missing
	}
	return *value
}
