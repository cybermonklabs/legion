-- 20270101155045_search_ask_ends_at_its_closing_line.up.sql
-- search_document_text takes out of a text each ask that the reader of stored documents reads in it,
-- from its opening line to the line that closes it, and no longer everything from :::ask{ to the
-- next three colons anywhere, which a question can quote. It reads the text line by line, as that
-- reader does: quotes, list items and footnotes hold blocks, a fenced or indented code block holds no
-- opening, and an ask ends at a line of its own container that holds only as many colons as its
-- opening or more, after less than four columns of indent. A line of three or more colons and ask,
-- with attributes or none, opens an ask; one with a label does not. That reader refuses an opening
-- with a label and an ask that no line closes outside every container, so no stored document holds
-- one; in an uploaded file's text such an opening takes nothing out. A text without :::ask is
-- returned before the scan.
--
-- With at_cut true the text is the start of a longer one: an ask still open at its end is taken out
-- to the end, and so is a last line that starts with three or more colons, which can be an opening
-- whose attributes the cut ended.
--
-- The release before calls search_document_text with one argument, as this one does, so the way
-- back is an image rollback alone. No stored search item is written again here: an item takes the
-- new rule when its issue, document or file is next saved.
create function public.search_document_text(markdown text, at_cut boolean) returns text
language plpgsql immutable parallel safe strict as $fn$
declare
  blanks constant text := E' \t';
  opener constant text := $re$^[A-Za-z0-9_-]+(?:\{[ \t\v\f]*(?:ITEM(?:[ \t\v\f]+ITEM)*[ \t\v\f]*)?\})?$$re$;
  attribute constant text := $re$(?:#[^\t "#&'.<=>`}]+|\.[A-Za-z0-9_-]+|id="[^"]+"|(?!(?:id|blockId)(?![A-Za-z0-9_-]))[A-Za-z0-9_-]+(?:="[^"]*"|(?= |\}$)))$re$;
  opens constant text := replace(opener, 'ITEM', attribute);
  html_element constant text := '(?:address|article|aside|base|basefont|blockquote|body|caption|center|col|colgroup|dd|details|dialog|dir|div|dl|dt|fieldset|figcaption|figure|footer|form|frame|frameset|h[1-6]|head|header|hr|html|iframe|legend|li|link|main|menu|menuitem|meta|nav|noframes|ol|optgroup|option|p|param|search|section|summary|table|tbody|td|tfoot|th|thead|title|tr|track|ul)';
  html_attributes constant text := $re$(?:[ \t]+[a-z_:][a-z0-9:._-]*(?:[ \t]*=[ \t]*(?:[^"'=<>`\u0001-\u0020]+|'[^']*'|"[^"]*"))?)*$re$;
  html_ends constant text[] := array['</(?:script|pre|style|textarea)>', '-->', '\?>', '>', '\]\]>'];

  -- The containers a line can stand in, and the leaf the deepest of them holds open.
  quote_block constant int := 1;
  item_block constant int := 2;
  footnote_block constant int := 3;
  typed_block constant int := 4;
  paragraph_leaf constant int := 5;
  code_leaf constant int := 6;
  fence_leaf constant int := 7;
  html_leaf constant int := 8;
  closed_leaf constant int := 9;

  -- What the last child of a block was, for the list markers that its text can hold back.
  after_none constant int := 0;
  after_other constant int := 1;
  after_paragraph constant int := 2;
  after_code constant int := 3;
  after_list constant int := 4;
  after_quote constant int := 5;

  -- Level 1 is the document; level n + 1 is a child of level n.
  depth int := 1;
  kind int[] := array_fill(0, array[101]);
  indent int[] := kind;
  colons int[] := kind;
  ask_from int[] := kind;
  typed_to int[] := kind;
  last_child int[] := kind;
  last_child_line int[] := kind;
  previous int[] := kind;
  previous_line int[] := kind;
  typed_top int := 1;
  first_quote int := 0;
  typed_count int := 0;
  leaf int := 0;
  fence_char text;
  fence_width int;
  html_kind int;
  row_before text;
  row_before_below_text boolean;
  table_found boolean;
  table_below_text boolean;
  empty_item_passed boolean := false;

  lines text[];
  total int;
  first int := 1;
  size int := octet_length(markdown);
  has_cr boolean := strpos(markdown, E'\r') > 0;
  line text;
  line_from int := 0;
  line_to int := 0;
  tab_column int;
  body text := '';
  width int := 0;
  lead text := '';
  rest text;
  head text;
  parts text[];

  level int;
  keep int;
  into_level int;
  taken boolean;
  settled boolean;
  interrupting boolean;
  own_paragraph boolean;
  found int;
  number text;
  used int;
  before int;
  before_line int;
  direct boolean;

  cut_from int[] := '{}';
  cut_to int[] := '{}';
  cuts int := 0;
  raw bytea;
  kept text[] := '{}';
begin
  if strpos(markdown, case when at_cut then ':::' else ':::ask' end) = 0 then
    return public.search_text(markdown);
  end if;

  -- A line that CRLF ends keeps two carriage returns, one that CR ends keeps one.
  lines := string_to_array(case when has_cr
    then replace(replace(markdown, E'\r', E'\r\n'), E'\r\n\n', E'\r\r\n') else markdown end, E'\n');
  total := cardinality(lines);
  if left(lines[1], 1) = E'\uFEFF' then
    lines[1] := substr(lines[1], 2);
    line_from := 3;
  end if;
  if rtrim(lines[1], E' \t\r') = '---' then
    first := 2;
    while first <= total and rtrim(lines[first], E' \t\r') <> '---' loop
      first := first + 1;
    end loop;
    if first > total then
      if not at_cut then
        return public.search_text(markdown);
      end if;
      first := total;
    else
      first := first + 1;
    end if;
    for n in 1 .. first - 1 loop
      line := rtrim(lines[n], E'\r');
      line_from := line_from + octet_length(line) + greatest(1, octet_length(lines[n]) - octet_length(line));
    end loop;
  end if;

  for n in first .. total + 1 loop
    taken := n > total;
    if taken then
      keep := case when at_cut then 1 else typed_top end;
    else
      line := lines[n];
      if has_cr then
        line := rtrim(line, E'\r');
      end if;
      line_to := line_from + octet_length(line);
      line_from := line_to + case when has_cr then greatest(1, octet_length(lines[n]) - octet_length(line)) else 1 end;
      tab_column := -1;
      if strpos(line, E'\t') > 0 then
        head := substring(left(line, 1000) from $re$^(?:[ \t>*+.)0-9-]|\[\^(?:[^][\\]|\\.)*\]:)*$re$);
        if strpos(head, E'\t') > 0 then
          parts := string_to_array(head, E'\t');
          rest := parts[1];
          for part in 2 .. cardinality(parts) loop
            tab_column := octet_length(rest);
            rest := rest || repeat(' ', 4 - tab_column % 4) || parts[part];
          end loop;
          line := rest || substr(line, length(head) + 1);
        end if;
      end if;
      body := ltrim(line, blanks);
      width := octet_length(line) - octet_length(body);
      lead := left(body, 1);

      keep := depth;
      level := case
        when body = '' then case when first_quote > 0 then first_quote else depth + 1 end
        when width = 0 and lead <> ':' then typed_top + 1
        else 2 end;
      while level <= depth loop
        if kind[level] = quote_block then
          if lead <> '>' or width > 3 then
            keep := level - 1;
            exit;
          end if;
          rest := substr(body, 2);
          body := ltrim(rest, blanks);
          width := greatest(0, octet_length(rest) - octet_length(body) - 1);
          lead := left(body, 1);
        elsif body = '' then
          null;
        elsif kind[level] = typed_block then
          if lead = ':' and width < 4 then
            rest := rtrim(body, blanks);
            if ltrim(rest, ':') = '' and octet_length(rest) >= colons[level] then
              typed_to[level] := line_to;
              keep := level - 1;
              taken := true;
              exit;
            end if;
          end if;
          typed_to[level] := line_to;
          width := width - least(width, indent[level]);
        elsif kind[level] = footnote_block then
          if width < 4 then
            keep := level - 1;
            exit;
          end if;
          width := width - 4;
        else
          if width < indent[level] or empty_item_passed then
            keep := level - 1;
            exit;
          end if;
          width := width - indent[level];
        end if;
        level := level + 1;
      end loop;

      if keep = depth and not taken then
        if body = '' and kind[depth] = item_block and last_child[depth] = after_none then
          empty_item_passed := true;
        end if;
        if leaf = fence_leaf then
          if width < 4 and lead = fence_char then
            rest := rtrim(body, blanks);
            if ltrim(rest, fence_char) = '' and octet_length(rest) >= fence_width then
              leaf := 0;
            end if;
          end if;
          continue;
        elsif leaf = code_leaf and (body = '' or width > 3) then
          if body <> '' then
            last_child_line[depth] := n;
          end if;
          continue;
        elsif leaf = html_leaf then
          if coalesce(body ~* html_ends[html_kind], body = '') then
            leaf := 0;
          end if;
          continue;
        end if;
      end if;
    end if;

    into_level := keep;
    settled := false;
    interrupting := leaf = paragraph_leaf;
    own_paragraph := interrupting and keep = depth;
    loop
      found := 0;
      if taken or body = '' then
        null;
      elsif width > 3 then
        found := case when interrupting then -1 else code_leaf end;
      else
        if strpos('-*+_=0123456789', lead) > 0 then
          if own_paragraph and lead in ('-', '=') and ltrim(rtrim(body, blanks), lead) = '' then
            if not table_found then
              found := closed_leaf;
            elsif rtrim(body, blanks) = '-' then
              if table_below_text then
                found := closed_leaf;
              else
                own_paragraph := false;
                interrupting := false;
              end if;
            end if;
          end if;
          if found = 0 and lead in ('-', '*', '_') and ltrim(translate(body, blanks, ''), lead) = ''
              and octet_length(translate(body, blanks, '')) > 2 then
            found := closed_leaf;
          end if;
          if found = 0 and lead not in ('_', '=') and into_level < 100 then
            number := case when lead not in ('-', '*', '+') then substring(body from '^([0-9]{1,9})[.)](?:[ \t]|$)') end;
            used := coalesce(octet_length(number), 0) + 1;
            rest := substr(body, used + 1);
            head := ltrim(rest, blanks);
            if number is not null or lead in ('-', '*', '+') and (rest = '' or octet_length(head) < octet_length(rest)) then
              found := item_block;
              if head = '' or number <> '1' then
                if own_paragraph then
                  found := 0;
                else
                  level := into_level;
                  before := last_child[level];
                  before_line := last_child_line[level];
                  direct := before <> after_none;
                  while before = after_none and level > 1 loop
                    before := previous[level];
                    before_line := previous_line[level];
                    level := level - 1;
                  end loop;
                  if before = after_paragraph and not direct and n - before_line <= 1 then
                    found := 0;
                  elsif before = after_code then
                    found := 0;
                    for row_number in before_line + 1 .. n - 1 loop
                      if btrim(lines[row_number], case when direct then E' \t\r>' else E' \t\r' end) <> '' then
                        found := item_block;
                        exit;
                      end if;
                    end loop;
                  end if;
                end if;
              end if;
            end if;
          end if;
        elsif lead = '>' then
          if into_level < 100 then
            found := quote_block;
          end if;
        elsif lead = ':' then
          if body like ':::_%' then
            rest := rtrim(ltrim(body, ':'), blanks);
            if rest !~ opens then
              found := closed_leaf;
            elsif typed_count < 32 and into_level < 100 then
              found := typed_block;
            end if;
          elsif body ~ '^::?[A-Za-z0-9_-]' and (body like '::%' or strpos(body, '{') > 0) then
            found := closed_leaf;
          end if;
        elsif lead = '#' then
          if body ~ '^#{1,6}(?:[ \t]|$)' then
            found := closed_leaf;
          end if;
        elsif lead in ('`', '~') then
          used := octet_length(body) - octet_length(ltrim(body, lead));
          if used > 2 and (lead = '~' or strpos(substr(body, used + 1), '`') = 0) then
            found := fence_leaf;
          end if;
        elsif lead = '[' then
          head := substring(body from $re$^\[\^(?:[^][\\]|\\.)*\]:$re$);
          if head !~ '^\[\^[ \t]*\]:$' and into_level < 100 then
            found := footnote_block;
          end if;
        elsif lead = '<' and (width = 0 or tab_column < octet_length(line) - octet_length(body) - width) then
          html_kind := case
            when body ~* '^<(?:script|pre|style|textarea)(?:\s|/?>|$)' then 1
            when body like '<!--%' then 2
            when body like '<?%' then 3
            when body ~ '^<![A-Za-z]' then 4
            when body like '<![CDATA[%' then 5
            when body ~* ('^<(?:/ *)?' || html_element || '(?: |/?>|$)') then 6
            when body ~* ('^<(?:/ *)?' || html_element || html_attributes || ' */?> *$') then 6
            when not interrupting and body ~* ('^<(?:(?:/ +)?[a-z][a-z0-9-]*' || html_attributes || '|/[a-z][a-z0-9-]*) */?> *$')
              and body !~* '^</? *(?:script|style|pre)(?![a-z0-9-])' then 7
            else 0 end;
          if html_kind > 0 then
            found := case when coalesce(body ~* html_ends[html_kind], false) then closed_leaf else html_leaf end;
          end if;
        end if;
        if found = 0 then
          found := case when interrupting then -1 else paragraph_leaf end;
        end if;
      end if;

      if found = -1 then
        if own_paragraph and not table_found then
          table_below_text := row_before_below_text;
          if width < 4 and body !~ '[^-|: \t]'
              and body ~ '^\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*(?:\|[ \t]*)?$' and body ~ '[^-]' then
            head := regexp_replace(regexp_replace(btrim(row_before, blanks), '\\.', 'x', 'g'), '^\|', '');
            table_found := regexp_count(body, '-+')
              = octet_length(head) - octet_length(replace(head, '|', '')) + case when head ~ '(?:^|\|)[ \t]*$' then 0 else 1 end;
            if table_found then
              last_child[depth] := after_other;
            end if;
          end if;
        end if;
        row_before := case when width < 4 then body else '' end;
        row_before_below_text := true;
        last_child_line[depth] := n;
        exit;
      end if;

      if not settled then
        settled := true;
        leaf := 0;
        for closing in keep + 1 .. depth loop
          if kind[closing] = typed_block then
            typed_count := typed_count - 1;
            if closing > keep + 1 and kind[closing - 1] = typed_block then
              typed_to[closing] := typed_to[closing - 1];
            end if;
            if ask_from[closing] >= 0 then
              while cuts > 0 and cut_from[cuts] > ask_from[closing] loop
                cuts := cuts - 1;
              end loop;
              if cuts = 0 or cut_to[cuts] <= ask_from[closing] then
                cuts := cuts + 1;
                cut_from[cuts] := ask_from[closing];
                cut_to[cuts] := case when n > total and at_cut then size else typed_to[closing] end;
              end if;
            end if;
          end if;
        end loop;
        depth := keep;
        typed_top := least(typed_top, depth);
        if first_quote > depth then
          first_quote := 0;
        end if;
      end if;
      exit when found = 0;
      interrupting := false;
      own_paragraph := false;

      if found >= paragraph_leaf then
        last_child_line[depth] := n;
        if found = paragraph_leaf then
          last_child[depth] := after_paragraph;
          table_found := false;
          row_before := body;
          row_before_below_text := false;
        elsif found = code_leaf and not (last_child[depth] = after_list
            or last_child[depth] = after_quote and btrim(lines[n - 1], E' \t\r') <> '') then
          last_child[depth] := after_code;
        else
          last_child[depth] := after_other;
          if found = fence_leaf then
            fence_char := lead;
            fence_width := used;
          end if;
        end if;
        leaf := case when found = closed_leaf then 0 else found end;
        exit;
      end if;

      depth := depth + 1;
      into_level := depth;
      kind[depth] := found;
      previous[depth] := last_child[depth - 1];
      previous_line[depth] := last_child_line[depth - 1];
      last_child[depth] := after_none;
      last_child[depth - 1] := case found when item_block then after_list when quote_block then after_quote else after_other end;
      if found = item_block then
        empty_item_passed := false;
        used := width + used;
        width := octet_length(rest) - octet_length(head);
        body := head;
        level := case when body = '' or width > 4 then 1 else width end;
        indent[depth] := used + level;
        width := width - level;
      elsif found = quote_block then
        if first_quote = 0 then
          first_quote := depth;
        end if;
        rest := substr(body, 2);
        body := ltrim(rest, blanks);
        width := greatest(0, octet_length(rest) - octet_length(body) - 1);
      elsif found = footnote_block then
        body := ltrim(substr(body, length(head) + 1), blanks);
        width := 0;
      else
        typed_count := typed_count + 1;
        if typed_top = depth - 1 then
          typed_top := depth;
        end if;
        indent[depth] := width;
        colons[depth] := octet_length(body) - octet_length(ltrim(body, ':'));
        ask_from[depth] := case when rest ~ '^ask(?:\{|$)' then line_to - octet_length(body) else -1 end;
        typed_to[depth] := line_to;
        taken := true;
      end if;
      lead := left(body, 1);
    end loop;
  end loop;

  if at_cut and body like ':::%' and (cuts = 0 or cut_to[cuts] <= size - octet_length(body)) then
    cuts := cuts + 1;
    cut_from[cuts] := size - octet_length(body);
    cut_to[cuts] := size;
  end if;
  if cuts = 0 then
    return public.search_text(markdown);
  end if;
  raw := convert_to(markdown, 'UTF8');
  used := 0;
  for cut in 1 .. cuts loop
    kept[cut] := convert_from(substring(raw from used + 1 for cut_from[cut] - used), 'UTF8');
    used := cut_to[cut];
  end loop;
  return public.search_text(array_to_string(kept, '') || convert_from(substring(raw from used + 1), 'UTF8'));
end
$fn$;

create or replace function public.search_document_text(markdown text) returns text
language sql immutable parallel safe strict as $$
  select public.search_document_text(markdown, false)
$$;
