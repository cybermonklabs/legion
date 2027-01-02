//go:build testhooks

package delivery

import (
	"strconv"

	"github.com/sjawhar/envoy/attributiontext"
)

// pullRequestReadingSQL is the SQL of the functions that store the last reading of the commits in the item of a pull request, and
// that move or end it with its head row. GitHub can cut off a list of commits that replaces another, so the keys that it lacks
// stay with the item until a whole read.
func pullRequestReadingSQL() string {
	return `
create function public.store_pull_request_commit_keys(p_repo text, p_number integer, p_head text, p_base text, p_keys text[], p_trailer_keys text[], p_version integer) returns void
    language plpgsql
    set search_path to pg_catalog, public, pg_temp
    as $$
declare
    v_item text := regexp_replace(lower(p_repo), '\.git$', '');
    v_gone text[];
begin
    if not exists (select from public.pull_request_heads h
        where h.repo = p_repo and h.number = p_number and (p_head is null or h.head_sha = p_head and h.base_ref = p_base)) then
        return;
    end if;
    if p_head is not null then
        insert into public.pull_request_items (repo, number) values (v_item, p_number) on conflict do nothing;
    end if;
    select array(select unnest(` + itemReadingKeys + ` || ` + itemReadingTrailerKeys + `) except select unnest(p_keys || p_trailer_keys)) into v_gone
    from public.pull_request_items i where i.repo = v_item and i.number = p_number
        and (i.commit_reading_head, i.commit_reading_base, i.commit_reading_version, ` + itemReadingKeys + `, ` + itemReadingTrailerKeys + `)
            is distinct from (p_head, p_base, p_version, coalesce(p_keys, '{}'), coalesce(p_trailer_keys, '{}'));
    if not found then
        return;
    end if;
    update public.pull_request_items i
    set commit_reading_head = p_head, commit_reading_base = p_base, commit_reading_version = p_version,
        commit_reading_keys = coalesce(p_keys, '{}'), commit_reading_trailer_keys = coalesce(p_trailer_keys, '{}')
    where i.repo = v_item and i.number = p_number;
    perform public.maintain_pull_request_item_claims(jsonb_build_array(jsonb_build_object('repo', v_item, 'number', p_number, 'head_sha', '', 'own_issue_keys', v_gone)), true);
end
$$;

create function public.pull_request_heads_reading_leaves() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
declare
    v_item text := regexp_replace(lower(old.repo), '\.git$', '');
    v_reading record;
begin
    if tg_op = 'UPDATE' and (regexp_replace(lower(new.repo), '\.git$', ''), new.number) is not distinct from (v_item, old.number) then
        return null;
    end if;
    select i.commit_reading_head as head, i.commit_reading_base as base, i.commit_reading_version as version,
        ` + itemReadingKeys + ` as keys,
        ` + itemReadingTrailerKeys + ` as trailer_keys,
        tg_op = 'UPDATE'
            or (i.commit_reading_head, i.commit_reading_base, i.commit_reading_version) is not distinct from (h.head_sha, h.base_ref, ` + strconv.Itoa(attributiontext.Version) + `)
            or not coalesce(` + itemClaimInputsWhole + ` and not ` + itemClaimInputsDiffer + `, false) as kept
    into v_reading
    from public.pull_request_items i cross join lateral (select i.own_inputs) s cross join (select old.*) h
    where i.repo = v_item and i.number = old.number and i.commit_reading_head is not null;
    if not found then
        return null;
    end if;
    update public.pull_request_items i set commit_reading_head = null where i.repo = v_item and i.number = old.number;
    if v_reading.kept then
        perform public.maintain_pull_request_item_claims(jsonb_build_array(jsonb_build_object('repo', v_item, 'number', old.number, 'head_sha', '', 'own_issue_keys', v_reading.keys || v_reading.trailer_keys)), true);
    end if;
    if tg_op = 'UPDATE' then
        insert into public.pull_request_items (repo, number) values (regexp_replace(lower(new.repo), '\.git$', ''), new.number) on conflict do nothing;
        update public.pull_request_items i
        set commit_reading_head = v_reading.head, commit_reading_base = v_reading.base, commit_reading_version = v_reading.version,
            commit_reading_keys = v_reading.keys, commit_reading_trailer_keys = v_reading.trailer_keys
        where i.repo = regexp_replace(lower(new.repo), '\.git$', '') and i.number = new.number;
    end if;
    return null;
end
$$;

create trigger pull_request_heads_reading_leaves after delete or update of repo, number on public.pull_request_heads
    for each row execute function public.pull_request_heads_reading_leaves();
`
}
