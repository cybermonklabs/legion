-- Run by hand outside a transaction. Searches at a past time for words in quotes then open each text that holds the words.
drop index concurrently if exists public.search_text_versions_word_pairs;
