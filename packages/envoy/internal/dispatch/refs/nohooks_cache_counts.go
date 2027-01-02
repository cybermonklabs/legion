//go:build !testhooks

package refs

type questionBlocksTestHooks struct{}

func (*questionBlocksTestHooks) afterMarkdownRead() {}

func (*questionBlocksTestHooks) beforeParse() {}

func (*questionBlocksTestHooks) aroundRead(c *QuestionBlocksCache) *QuestionBlocksCache { return c }

type versionTextsTestHooks struct{}

func (*versionTextsTestHooks) afterParse() {}

func (*versionTextsTestHooks) aroundRead(c *VersionTexts) *VersionTexts { return c }
