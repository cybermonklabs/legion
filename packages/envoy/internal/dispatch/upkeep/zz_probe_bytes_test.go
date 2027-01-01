package upkeep_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

type probeText struct{ name, title, body string }

func probeTexts() []probeText {
	const family, flag = "👩‍👩‍👧‍👦", "🇩🇪"
	exact := func(title, unit string, runes int) string {
		left := runes - len([]rune(title)) - 2
		return strings.Repeat("x", left%len([]rune(unit))) + strings.Repeat(unit, left/len([]rune(unit)))
	}
	return []probeText{
		{"plain", "Plain", "A body."},
		{"emoji", "Ship it 🚀" + family, "Body " + flag + " and " + family + "\n\n👍🏽 end 🏁"},
		{"combining, not composed", "Cafe\u0301 A\u030a", "e\u0301 o\u0308 n\u0303 \u1112\u1161\u11ab"},
		{"composed", "Caf\u00e9 \u00c5", "\u00e9 \u00f6 \u00f1 \ud55c"},
		{"many marks on one letter", "Z\u0351\u036b\u0343\u036a\u0302", strings.Repeat("a\u0300\u0301\u0302", 50)},
		{"empty body", "Empty body 🚀", ""},
		{"blank body", "Blank body", " \t\r\n\v\f \n"},
		{"no-break spaces", "No-break spaces", "\u00a0\u00a0"},
		{"wide spaces", "Wide spaces", "\u3000\u2003\u2028"},
		{"zero-width only", "Zero width", "\u200b\ufeff\u200d"},
		{"one mark alone", "Mark alone", "\u0301"},
		{"spaces kept", "  padded title  ", "\n\n  first line\ttab\r\nsecond\rthird  \n\n"},
		{"quotes and escapes", `It's "q" \n \x41 $1 $$ %s {}`, `E'\n' \\ '' "" $2 {"a":"b\u0041"} <b>&amp;</b> --`},
		{"right to left", "\u202eשלום\u202c", "مرحبا \u200f \u061c עולם"},
		{"four-byte edges", "\U00010000 \U0010ffff", "\ufffd \ufffe \U0001f600"},
		{"one below the cut", "Cut 🚀", exact("Cut 🚀", "é🚀", 31999)},
		{"at the cut", "Cut 🚀", exact("Cut 🚀", "é🚀", 32000)},
		{"one above the cut", "Cut 🚀", exact("Cut 🚀", "é🚀", 32001)},
		{"a family across the cut", "Cut", strings.Repeat("y", 32000-5-3) + family + " tail"},
		{"one mebibyte of emojis", "Large", strings.Repeat("🚀e\u0301", 1<<17)},
	}
}

func TestProbeTheQueueHoldsTheSameBytes(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	paths := []string{"version", "replaced", "repair", "settled"}
	texts := probeTexts()
	issues := map[string]model.Issue{}
	for i := range texts {
		for _, path := range paths {
			issues[fmt.Sprint(path, i)] = f.create(t, fmt.Sprintf("Start %s %d", path, i), "Small.")
		}
	}
	drain(t, w, f)
	set := func(issue model.Issue, title, body string) {
		exec(t, f.Pool, `update issues set title = $2 where key = $1`, issue.Key, title)
		exec(t, f.Pool, `update artifact_versions set markdown = $2 where artifact_id = $1`, issue.PrimaryArtifactID, body)
	}
	for i, x := range texts {
		set(issues[fmt.Sprint("version", i)], x.title, x.body)
		set(issues[fmt.Sprint("replaced", i)], x.title, x.body)
		set(issues[fmt.Sprint("replaced", i)], x.title+"!", "Later "+x.body)
		settled := issues[fmt.Sprint("settled", i)]
		set(settled, x.title, x.body)
		saveVector(t, f, settled.Key, currentText(t, f, settled.Key))
		exec(t, f.Pool, `update embeddings set text_snapshot = 'An older text.' where kind = 'issue' and id = $1`, settled.Key)
		set(settled, x.title+"?", x.body)
		set(settled, x.title, x.body)
	}
	exec(t, f.Pool, `update search_upkeep_state set marking = false where id`)
	for i, x := range texts {
		set(issues[fmt.Sprint("repair", i)], x.title, x.body)
	}
	exec(t, f.Pool, `update search_upkeep_state set marking = true where id`)
	for i := range texts {
		repair := issues[fmt.Sprint("repair", i)]
		exec(t, f.Pool, `insert into search_upkeep_marks (source, key, title, version_id)
			select 'issue_text', $1, 'An edit from before', id from artifact_versions where artifact_id = $2 order by number desc limit 1`, repair.Key, repair.PrimaryArtifactID)
	}
	exec(t, f.Pool, `create table probe_writes (n bigint generated always as identity, place text, id text, hash text, body bytea);
		create function probe_write() returns trigger language plpgsql as $$ begin
			insert into public.probe_writes (place, id, hash, body) values (tg_table_name, new.id, new.content_hash, convert_to(new.text_snapshot, 'UTF8'));
			return null; end $$;
		create trigger probe_write after insert or update on embedding_queue for each row execute function probe_write();
		create trigger probe_write after insert or update on embeddings for each row execute function probe_write()`)
	drain(t, w, f)
	for i, x := range texts {
		want := x.title + "\n\n" + x.body
		if strings.Trim(x.body, " \t\r\n\v\f") == "" {
			want = x.title
		}
		for _, path := range paths {
			key := issues[fmt.Sprint(path, i)].Key
			rows, err := f.Pool.Query(t.Context(), `select place, hash, body from probe_writes where id = $1 order by n`, key)
			must(t, err)
			type write struct {
				Place, Hash string
				Body        []byte
			}
			writes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[write])
			must(t, err)
			var line []string
			found := false
			for _, one := range writes {
				own := "own"
				if hash(string(one.Body)) != one.Hash {
					own = "WRONG"
					t.Errorf("%s, %s: a text of %d bytes was written with the hash of another text", x.name, path, len(one.Body))
				}
				found = found || string(one.Body) == want
				line = append(line, fmt.Sprintf("%s:%d:%s:%s", one.Place, len(one.Body), hash(string(one.Body))[:16], own))
			}
			t.Logf("BYTES|%s|%s|%s", x.name, path, strings.Join(line, " "))
			if !found && !strings.Contains(x.name, "spaces") || len(writes) == 0 {
				t.Errorf("%s, %s: no write holds the %d bytes that the edit wrote: %v", x.name, path, len(want), line)
			}
		}
	}
	if n := number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources); n != 0 {
		t.Errorf("%d marks left", n)
	}
}
