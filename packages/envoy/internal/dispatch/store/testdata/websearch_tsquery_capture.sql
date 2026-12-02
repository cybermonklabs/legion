-- websearch_tsquery_capture.sql selects, in order, each input of the keyword search that
-- TestTheMatchQueryIsASupersetOfStoredVectors reads, and the text PostgreSQL writes for its
-- websearch_to_tsquery('english', input): the text search_text_versions_match parses. Each input
-- is dollar-quoted, so a quote or a backslash in it is read as written. Captured from
-- packages/envoy/internal/dispatch into websearch_tsquery.tsv (input, a tab, the text) with
--
--   psql "$DISPATCH_TEST_DATABASE_URL" -X -A -t -F "$(printf '\t')" -f store/testdata/websearch_tsquery_capture.sql > store/testdata/websearch_tsquery.tsv
select i.input, websearch_to_tsquery('english', i.input)::text
  from unnest(array[
         $input$wombat$input$,
         $input$wombat census$input$,
         $input$wombat or census$input$,
         $input$-wombat$input$,
         $input$"wombat census"$input$,
         $input$"over the lazy dog"$input$,
         $input$-"quick brown"$input$,
         $input$fox -"quick brown"$input$,
         $input$fox or -"quick brown"$input$,
         $input$--"quick brown"$input$,
         $input$o'brien$input$,
         $input$fox-cat$input$,
         $input$INFRA-7359$input$,
         $input$dispatch.example.com$input$,
         $input$the of and$input$,
         $input$-wombat -census$input$,
         $input$"quick brown" "lazy dog"$input$,
         $input$example.com/it's$input$,
         $input$x.org/o'neil''s$input$,
         $input$http://example.com/a'b''c$input$,
         $input$example.com/a\b'c$input$,
         $input$don't stop$input$,
         $input$café naïve$input$,
         $input$3.14 v2.0$input$,
         $input$a:b c:*$input$,
         $input$(wombat census)$input$,
         $input$"a-b c"$input$,
         $input$user@example.com$input$,
         $input$"quick brown" or "lazy dog" -"red fox"$input$
       ]) with ordinality as i (input, n)
 order by i.n;
