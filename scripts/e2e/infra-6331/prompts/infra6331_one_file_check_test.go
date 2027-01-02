package prompts

// c-one-file of INFRA-6331's Verification v112, run at the candidate head.
//
// "At the head, list packages/daemon/internal/prompts/roles/. For each role and each composition
// the daemon builds for it, print the part files that Compose joins, and add each part the runtime
// appends to a launch (runtime/backend.go's PromptPart). Name the files each role's own text comes
// from, and each file under roles/ that no launch joins. Compare each composed prompt, byte for
// byte, with its part files joined whole in that order."
//
// Scratch test: the check driver copies it into packages/daemon/internal/prompts of the checkout
// under test. It is not one of the repository's own tests.
//
// A role's own text is the part of its composition that `mode: replace` takes out (Legion's role
// text), common to every kind of the role. The architect's kind parts (architect-root.md,
// architect-child.md) and the controller's launch parts are named separately.

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type infra6331Launch struct {
	name     string
	role     string
	kind     string
	parts    []string
	replaced []string
	appended string
	path     string
	dir      string
	review   Review
	command  bool
}

func infra6331Composer(t *testing.T, review Review, byCommand bool) (*Composer, string) {
	t.Helper()
	dir := t.TempDir()
	c, err := NewFor(dir, Options{Review: review, TaskByCommand: byCommand})
	if err != nil {
		t.Fatalf("NewFor(%s, taskByCommand=%v): %v", review, byCommand, err)
	}
	sub := partsDir
	if byCommand {
		sub = "roles-task-by-command"
	}
	return c, filepath.Join(dir, "prompts", sub)
}

// infra6331Appends lists "" and each PromptPart that runtime/backend.go appends for the role.
func infra6331Appends(role claim.Role) []string {
	appends := []string{""}
	for _, info := range runtime.Backends {
		if info.PromptPart != "" && slices.Contains(info.Roles, role) {
			appends = append(appends, info.PromptPart)
		}
	}
	sort.Strings(appends)
	return appends
}

// infra6331Resolve keeps the lines a deployment keeps, independently of keepLines: a line that ends
// " <!-- review_on_github: <word> -->" or " <!-- task_by_command: <word> -->" stays, without its
// marker, only when the word is the deployment's.
func infra6331Resolve(body []byte, review Review, byCommand bool) []byte {
	want := map[string]string{"review_on_github": string(review), "task_by_command": "no"}
	if byCommand {
		want["task_by_command"] = "yes"
	}
	words := map[string][]string{"review_on_github": {"approve", "comment"}, "task_by_command": {"yes", "no"}}
	var out bytes.Buffer
	for _, line := range strings.SplitAfter(string(body), "\n") {
		text, newline := strings.CutSuffix(line, "\n")
		keep := true
		for marker, word := range want {
			for _, candidate := range words[marker] {
				suffix := " <!-- " + marker + ": " + candidate + " -->"
				if strings.HasSuffix(text, suffix) {
					keep = candidate == word
					text = strings.TrimSuffix(text, suffix)
				}
			}
		}
		if !keep {
			continue
		}
		out.WriteString(text)
		if newline {
			out.WriteString("\n")
		}
	}
	return out.Bytes()
}

func TestInfra6331OneFile(t *testing.T) {
	entries, err := os.ReadDir(partsDir)
	if err != nil {
		t.Fatalf("read %s: %v", partsDir, err)
	}
	var files []string
	for _, entry := range entries {
		if entry.IsDir() {
			t.Errorf("FAIL: %s/%s/ is a directory; each part is one file under roles/", partsDir, entry.Name())
			continue
		}
		files = append(files, entry.Name())
	}
	sort.Strings(files)
	t.Logf("roles/ holds %d files: %s", len(files), strings.Join(files, " "))
	if _, err := os.Stat(filepath.Join(partsDir, "core")); err == nil {
		t.Errorf("FAIL: %s/core exists", partsDir)
	}

	var launches []infra6331Launch
	joined := map[string]bool{}
	add := func(l infra6331Launch) {
		for _, part := range l.parts {
			joined[part] = true
		}
		if l.appended != "" {
			joined[l.appended] = true
		}
		launches = append(launches, l)
	}

	for _, review := range []Review{ReviewApprove, ReviewComment} {
		c, dir := infra6331Composer(t, review, false)
		for _, role := range ComposedRoles() {
			kinds := map[string]bool{"worker": false}
			if role == claim.RoleArchitect {
				kinds = map[string]bool{"root": true, "child": false}
			}
			rparts := replacedParts()
			if role == claim.RoleArchitect {
				rparts = architectReplacedParts()
			}
			replaced, err := c.ComposeReplaced(role)
			if err != nil {
				t.Fatalf("ComposeReplaced(%s): %v", role, err)
			}
			for kind, isRoot := range kinds {
				got, err := c.Compose(role, isRoot)
				if err != nil {
					t.Fatalf("Compose(%s, root=%v): %v", role, isRoot, err)
				}
				for _, appended := range infra6331Appends(role) {
					add(infra6331Launch{name: fmt.Sprintf("%s %s %s append=%q", review, role, kind, appended), role: string(role),
						kind: kind, parts: composeParts(role, isRoot), replaced: rparts, appended: appended,
						path: got.RolePromptPaths[0], dir: dir, review: review})
				}
			}
			for _, appended := range infra6331Appends(role) {
				add(infra6331Launch{name: fmt.Sprintf("%s %s replace append=%q", review, role, appended), role: string(role),
					kind: "replace", parts: rparts, appended: appended, path: replaced.RolePromptPaths[0], dir: dir, review: review})
			}
		}
		for _, headless := range []bool{true, false} {
			launchPart := controllerLaunchPart(headless)
			paths, err := c.ControllerPromptPaths(headless)
			if err != nil {
				t.Fatalf("ControllerPromptPaths(%v): %v", headless, err)
			}
			add(infra6331Launch{name: fmt.Sprintf("%s controller %s", review, launchPart), role: "controller", kind: launchPart,
				parts: controllerParts(headless), replaced: controllerReplacedParts(headless), path: paths[0], dir: dir, review: review})
			rpaths, err := c.ControllerReplacedPromptPaths(headless)
			if err != nil {
				t.Fatalf("ControllerReplacedPromptPaths(%v): %v", headless, err)
			}
			add(infra6331Launch{name: fmt.Sprintf("%s controller replace %s", review, launchPart), role: "controller", kind: "replace",
				parts: controllerReplacedParts(headless), path: rpaths[0], dir: dir, review: review})
		}
		// A plan's own step: the runtime joins pod, the step's own part, the plan's file and common,
		// in that order, with no composed file (runtime.composePrompt concatenates them).
		for _, typ := range plan.BuiltinTypes() {
			step, err := c.ComposeStep(typ, filepath.Join(t.TempDir(), "plan-step.md"))
			if err != nil {
				t.Fatalf("ComposeStep(%s): %v", typ, err)
			}
			var names []string
			for _, p := range step.RolePromptPaths {
				if rel, ok := strings.CutPrefix(p, dir+"/"); ok {
					names = append(names, rel)
					joined[rel] = true
				} else {
					names = append(names, "<the plan's file>")
				}
			}
			t.Logf("%s step %s joins %s", review, typ, strings.Join(names, " + "))
		}
	}
	// The implementer alone is composed for an agent that reads its task with a command.
	cc, cdir := infra6331Composer(t, ReviewApprove, true)
	got, err := cc.Compose(claim.RoleImplementer, false)
	if err != nil {
		t.Fatalf("task-by-command Compose(implementer): %v", err)
	}
	for _, appended := range infra6331Appends(claim.RoleImplementer) {
		add(infra6331Launch{name: fmt.Sprintf("task-by-command implementer worker append=%q", appended), role: "implementer",
			kind: "worker", parts: composeParts(claim.RoleImplementer, false), replaced: replacedParts(), appended: appended,
			path: got.RolePromptPaths[0], dir: cdir, review: ReviewApprove, command: true})
	}

	// Own text: for each role, the parts Compose joins that replace takes out, common to every kind.
	roleText := map[string]map[string][]string{}
	for _, l := range launches {
		if l.kind == "replace" || l.command {
			continue
		}
		var text []string
		for _, part := range l.parts {
			if !slices.Contains(l.replaced, part) {
				text = append(text, part)
			}
		}
		if roleText[l.role] == nil {
			roleText[l.role] = map[string][]string{}
		}
		roleText[l.role][l.kind] = text
	}
	for _, role := range slices.Sorted(maps.Keys(roleText)) {
		var own []string
		first := true
		for _, text := range roleText[role] {
			if first {
				own = slices.Clone(text)
				first = false
				continue
			}
			own = slices.DeleteFunc(own, func(p string) bool { return !slices.Contains(text, p) })
		}
		var kindParts []string
		for kind, text := range roleText[role] {
			for _, p := range text {
				if !slices.Contains(own, p) {
					kindParts = append(kindParts, kind+":"+p)
				}
			}
		}
		sort.Strings(kindParts)
		if len(own) != 1 {
			t.Errorf("FAIL: the %s's own text comes from %d files: %v", role, len(own), own)
		}
		t.Logf("own text of the %s: %v; kind parts: %v", role, own, kindParts)
	}

	for _, file := range files {
		if !joined[file] {
			t.Errorf("FAIL: roles/%s is joined by no composition and appended by no launch", file)
		} else {
			t.Logf("roles/%s is joined or appended", file)
		}
	}

	compared := 0
	for _, l := range launches {
		body, err := os.ReadFile(l.path)
		if err != nil {
			t.Fatalf("read the composed prompt %s: %v", l.path, err)
		}
		// Each piece is the part file under roles/ with the deployment's lines kept, joined whole. Where
		// the Composer also writes the part as a file, that file must be the same bytes. The
		// task-by-command Composer writes only claude-mechanics.md as a part file (newComposer), so a
		// part it does not write is read from roles/ alone.
		var pieces [][]byte
		for _, part := range append(slices.Clone(l.parts), l.appended) {
			if part == "" {
				continue
			}
			source, err := os.ReadFile(filepath.Join(partsDir, part))
			if err != nil {
				t.Errorf("FAIL: %s: read roles/%s: %v", l.name, part, err)
				continue
			}
			want := infra6331Resolve(source, l.review, l.command)
			written, err := os.ReadFile(filepath.Join(l.dir, part))
			switch {
			case err == nil && !bytes.Equal(written, want):
				t.Errorf("FAIL: %s: the written part %s is not roles/%s with the deployment's lines kept", l.name, part, part)
			case err != nil && !(l.command && os.IsNotExist(err)):
				t.Errorf("FAIL: %s: read the written part %s: %v", l.name, part, err)
			}
			if part != l.appended {
				pieces = append(pieces, want)
			}
		}
		if want := bytes.Join(pieces, []byte("\n")); !bytes.Equal(body, want) {
			t.Errorf("FAIL: %s: the composed prompt is not its part files joined whole (%d bytes composed, %d joined)",
				l.name, len(body), len(want))
		}
		compared++
		t.Logf("%s joins %s, runtime append %q, %d bytes", l.name, strings.Join(l.parts, " + "), l.appended, len(body))
	}
	t.Logf("%d launch compositions, %d byte comparisons, %d files under roles/", len(launches), compared, len(files))
}
