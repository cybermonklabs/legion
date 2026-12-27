package invalid

//headcuts:exempt ["cuts.go", "valid", "The output is diagnostic text."]
//headcuts:exempt ["cuts.go", "valid", "A different reason does not make a different site."]
//headcuts:exempt ["cuts.go", "stale", "This declaration no longer cuts text."]
//headcuts:exempt ["before_move.go", "moved", "The cut is in a renamed file."]
//headcuts:exempt ["cuts.go", "deleted", "The declaration no longer exists."]
//headcuts:exempt ["cuts.go", "same", "Two methods have this name in cuts.go."]
//headcuts:exempt ["../missing/cuts.go", "unlisted", "The file is in a sibling package."]
//headcuts:exempt ["cuts_test.go", "ignored", "Test files are outside the rule."]
//headcuts:exempt ["cuts.go", "first.same", "The key is a simple name, not a selector."]
