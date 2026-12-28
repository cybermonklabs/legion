package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type zzForms struct {
	score, matches string
	keyword        relatedStatement
}

func zzNow() zzForms {
	return zzForms{duplicateScoreQuery, relatedKeywordMatchesQuery, relatedKeywordStatement}
}

func (f zzForms) use() {
	duplicateScoreQuery, relatedKeywordMatchesQuery, relatedKeywordStatement = f.score, f.matches, f.keyword
}

func (f zzForms) sums() string {
	sum := func(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))[:16] }
	return strings.Join([]string{sum(f.score), sum(f.matches), sum(f.keyword.plain), sum(f.keyword.excluding)}, " ")
}

func zzOld(t *testing.T) zzForms {
	t.Helper()
	swap := func(text string, pairs ...string) string {
		for at := 0; at < len(pairs); at += 2 {
			if strings.Count(text, pairs[at]) != 1 {
				t.Fatalf("%d of %q", strings.Count(text, pairs[at]), pairs[at])
			}
			text = strings.Replace(text, pairs[at], pairs[at+1], 1)
		}
		return text
	}
	page := []string{"\n  offset 0) txt on true", "\n  ) txt on true", "\n  offset 0) src on true", "\n  ) src on true"}
	return zzForms{
		score: swap(duplicateScoreQuery, `   cross join lateral (select s.kind, s.id from search_items s
                        where s.search @@ w.tq and (s.kind = 'issue' or s.kind = 'document') and s.project_key = $1
                       offset 0) s
`, `    join search_items s on s.search @@ w.tq
   where (s.kind = 'issue' or s.kind = 'document') and s.project_key = $1
`),
		matches: swap(relatedKeywordMatchesQuery, `     cross join lateral (select s.kind, s.id, s.written_at, s.node_kind, s.node_id from search_items s
                          where s.search @@ w.tq and `, `      join search_items s on s.search @@ w.tq
     where `, relatedRawStatusCommentExclusion+`
                         offset 0) s
`, relatedRawStatusCommentExclusion+`
`),
		keyword: relatedStatement{plain: swap(relatedKeywordStatement.plain, page...), excluding: swap(relatedKeywordStatement.excluding, page...)},
	}
}

func TestZZSums(t *testing.T) { t.Logf("SUMS own %s", zzNow().sums()) }

func TestZZTime(t *testing.T) {
	_, database, deps := newTestServer(t, testServerOptions{})
	began := time.Now()
	filler, err := strconv.Atoi(os.Getenv("ZZ_FILLER"))
	if err != nil {
		t.Fatal(err)
	}
	seedNearCopyPlanCorpus(t, database, filler)
	var spoken []string
	for k := range 30 {
		spoken = append(spoken, nearCopyPlanWord(k))
	}
	for project, comments := range map[string]int{nearCopyPlanProject: 300, "OTH1": 60, "OTH2": 20} {
		foreign := map[string]string{nearCopyPlanProject: "OTH2", "OTH1": "OTH2", "OTH2": "OTH1"}[project]
		seedExec(t, database, "write status comments that name issues of two projects", `
			insert into comments (issue_key, author, body)
			select $1::text || '-' || (1 + n % 10), jsonb_build_object('kind', 'system', 'id', $2::text),
			       E'Dispatch changed the issues below.\n\n- ' || $1 || '-' || (1 + n % 7) || ' moved from `+"`' || ($4::text[])[1 + n % 30] || '` to `done`\n- '"+`
			         || $3::text || '-' || (1 + n % 5) || ' moved from `+"`' || ($4::text[])[1 + (n + 11) % 30] || '` to `done`'"+`
			  from generate_series(1, $5::int) n`, project, contracts.DispatchStatusCommentActor, foreign, spoken, comments)
	}
	drainSearchItems(t, context.Background(), database)
	seedExec(t, database, "count the comments", "analyze search_items, comments")
	t.Logf("STEP seeded %v", time.Since(began))
	served := directServer(deps)
	now, old := zzNow(), zzOld(t)
	t.Logf("SUMS rebuilt %s", old.sums())
	defer now.use()
	texts := map[string][]string{}
	for k := range 28 {
		texts["common"] = append(texts["common"], nearCopyPlanWord(k))
	}
	texts["everywhere"] = append([]string{"survey", "notes"}, texts["common"][:26]...)
	texts["few"] = []string{nearCopyPlanWord(3), nearCopyPlanWord(9), nearCopyPlanWord(41)}
	for at := range 6 {
		project := []string{nearCopyPlanProject, "OTH1", "OTH2"}[at/2]
		viewer := []model.Viewer{everyProjectViewer, {Open: true, AnyPrivate: true, Sees: []string{project}}}[at%2]
		reader := []string{"all", "one"}[at%2]
		ctx := withHeldViewer(context.Background(), viewer)
		for _, kind := range []string{"common", "everywhere", "few"} {
			words := texts[kind]
			title, text := strings.Join(words[:2], " "), strings.Join(words, " ")+"."
			var gate, check [2][]time.Duration
			var answers [2]string
			var candidates, results, comments, naming int
			for run := range 22 {
				form := run % 2
				[]zzForms{old, now}[form].use()
				at := time.Now()
				read, err := served.readDuplicateCandidates(ctx, model.Actor{}, viewer, project, title, text, nil, time.Minute, 0)
				if err != nil {
					t.Fatal(err)
				}
				gateTook := time.Since(at)
				at = time.Now()
				pick := &relatedPick{ready: make(chan struct{}), matched: make(chan struct{})}
				found, err := served.relatedKeywordSearch(ctx, project, text, title, relatedExclusion{}, nil, false, pick)
				if err != nil {
					t.Fatal(err)
				}
				checkTook := time.Since(at)
				t.Logf("STEP %s %s run %d gate %v (%d) check %v", project, kind, run, gateTook, len(read), checkTook)
				<-pick.matched
				comments, naming = 0, 0
				for _, offer := range found.Results {
					if offer.Kind != "comment" {
						continue
					}
					comments++
					if regexp.MustCompile(`OTH[12]-|GATE-`).MatchString(strings.ReplaceAll(offer.Snippet, project+"-", "")) {
						naming++
					}
				}
				var pairs []string
				for index, id := range pick.matches.ids {
					pairs = append(pairs, fmt.Sprint(pick.matches.kinds[index], " ", id, " ", pick.matches.ranks[index]))
				}
				slices.Sort(pairs)
				line, err := json.Marshal([]any{read, found.Results, found.Total, found.Reachable, pairs})
				if err != nil {
					t.Fatal(err)
				}
				candidates, results = len(read), len(found.Results)
				if run < 2 {
					answers[form] = string(line)
					continue
				}
				if string(line) != answers[form] {
					t.Errorf("TIME %s %s %s: form %d answers differently on run %d", project, kind, reader, form, run)
				}
				gate[form], check[form] = append(gate[form], gateTook), append(check[form], checkTook)
			}
			if answers[0] != answers[1] {
				t.Errorf("TIME %s %s %s: the forms answer differently:\n%.1500s\n%.1500s", project, kind, reader, answers[0], answers[1])
			}
			if reader == "one" && naming > 0 {
				t.Errorf("TIME %s %s one: %d offers name an issue its reader may not read", project, kind, naming)
			}
			for form := range gate {
				slices.Sort(gate[form])
				slices.Sort(check[form])
			}
			t.Logf("TIME %-4s %-10s %s gate old %v new %v (max %v, %v; %d candidates); check old %v new %v (max %v, %v; %d results, %d status comments, %d naming a foreign issue); same answer %t, %d bytes",
				project, kind, reader, gate[0][5], gate[1][5], gate[0][9], gate[1][9], candidates, check[0][5], check[1][5], check[0][9], check[1][9], results, comments, naming,
				answers[0] == answers[1], len(answers[0]))
		}
	}
}

func TestZZHidden(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.database.TextVersionsReachMargin = asOfReachMargin
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	visible := rig.issue(t, brokerTestProject, "Child in the same project", nil)
	for index, body := range []string{
		"Dispatch changed the issues below.\n\n- " + hidden + " moved from `triage` to `done` (`include_children`)\n- " + visible + " moved from `in_progress` to `done` (`include_children`)",
		"Dispatch reopened " + hidden + " because " + parent + ".\n\n- " + hidden + " moved from `triage` to `todo`",
		"Dispatch reopened " + visible + " because " + hidden + ".\n\n- " + visible + " moved from `backlog` to `todo`",
	} {
		storeLegacyStatusComment(t, rig, parent, body)
		posted := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": fmt.Sprintf("%s\n\nCopy %d.", body, index)})
		requireTaken(t, "post the same text as a person", posted, http.StatusCreated)
	}
	awaitBackgroundWrites(t, rig.served)
	safeHorizon(t, rig.served)
	cut := databaseCut(t, rig.database)
	fillTextVersionsPast(t, rig.database, cut)
	rig.makePrivate(t)
	drainSearchItems(t, t.Context(), rig.database)
	answers, err := os.Create(os.Getenv("ZZ_HIDDEN"))
	if err != nil {
		t.Fatal(err)
	}
	defer answers.Close()
	uuids := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	varies := regexp.MustCompile(`"(took_ms|search_id|as_of|edited_at|created_at|updated_at)":("[^"]*"|[0-9]+)|20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9:.%A]+Z?`)
	names := map[string]string{}
	keep := func(what string, body string) {
		body = uuids.ReplaceAllStringFunc(body, func(id string) string {
			if names[id] == "" {
				names[id] = fmt.Sprintf("id%d", len(names)+1)
			}
			return names[id]
		})
		fmt.Fprintf(answers, "%s\t%s\n", what, varies.ReplaceAllString(body, "T"))
	}
	statuses := 0
	for _, query := range []string{"moved", "triage", "in_progress", "in_progress -triage", "-triage", "issue", "reopened because", "dispatch changed", hidden, visible, "\"moved from\""} {
		for _, mode := range []string{"keywords_only=true", "keywords_only=false"} {
			for _, kind := range []string{"", "&kind=comment"} {
				path := "/api/v1/search?" + mode + kind + "&limit=20&q=" + url.QueryEscape(query)
				for _, at := range []string{path, withAsOf(t, path, cut)} {
					when := "present"
					if at != path {
						when = "cut"
					}
					for _, reader := range []string{"all", "one"} {
						answer := rig.asPerson(t, http.MethodGet, at, nil)
						if reader == "one" {
							answer = rig.send(t, scopedToken, http.MethodGet, at, nil)
						}
						if answer.Code != http.StatusOK {
							statuses++
						}
						keep(strings.Join([]string{query, mode, kind, when, reader, fmt.Sprint(answer.Code)}, "|"), strings.TrimSpace(answer.Body.String()))
					}
				}
			}
		}
		for _, reader := range []string{"all", "one"} {
			path, check := "/api/v1/projects/"+brokerTestProject+"/related", map[string]any{"text": query, "keywords_only": true}
			answer := rig.asPerson(t, http.MethodPost, path, check)
			if reader == "one" {
				answer = rig.send(t, scopedToken, http.MethodPost, path, check)
			}
			if answer.Code != http.StatusOK {
				statuses++
			}
			offered := strings.TrimSpace(answer.Body.String())
			keep(query+"|related|"+reader, string(offered))
		}
	}
	t.Logf("TIME hidden: %d answers were not 200", statuses)
}
