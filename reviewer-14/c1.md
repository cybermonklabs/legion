The tests behind the findings of my review at `b19a5b59320e059c6d8b1e5fa7d34b991d301ff2`. They use the helpers of this pull request. Rename them as you like.

<details><summary>internal/dispatch/github: finding 1, store</summary>

```go
package github

import "testing"

func TestZReviewAnAgreeingEarlierReadHidesItselfFromALaterContradiction(t *testing.T) {
	t.Parallel()
	reads := newOverlappingReads(t)
	private := reads.claim(t, "private.go")
	reads.publish(t, reads.claim(t, "other.go"), "other.go", 0, Private)
	public := reads.claim(t, "public.go")
	if !reads.publish(t, private, "private.go", 0, Private) {
		t.Fatal("the agreeing read is not published")
	}
	if reads.publish(t, public, "public.go", 0, Public) {
		t.Error("a public answer is published over a private one that an overlapping read stored while it ran")
	}
	if reads.servesAnyone(t, "private.go") {
		t.Error("a reader with no GitHub account gets the file of the read that learned the repository is private")
	}
}

func TestZReviewAnEarlierReadOfTheNewGenerationHidesItself(t *testing.T) {
	t.Parallel()
	reads := newOverlappingReads(t)
	private := reads.claim(t, "private.go")
	reads.publish(t, reads.claim(t, "other.go"), "other.go", 0, Public)
	endAuthorityForTest(t, reads.database, AuthorityChange{RepositoryIDs: []int64{7}})
	public := reads.claim(t, "public.go")
	if !reads.publish(t, private, "private.go", 1, Private) {
		t.Fatal("the private read is not published")
	}
	if reads.publish(t, public, "public.go", 1, Public) {
		t.Error("a public answer is published over a private one that an overlapping read stored while it ran")
	}
	if reads.servesAnyone(t, "private.go") {
		t.Error("a reader with no GitHub account gets the file of the read that learned the repository is private")
	}
}
```

</details>

<details><summary>internal/dispatch/api/tests/github: finding 1, route</summary>

```go
//go:build testhooks

package github_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZReviewAPublicAnswerHeldBesideAnAgreeingPrivateReadOpensNoFile(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	asked, letGo := rig.github.holdNextToken()
	defer letGo()
	private := rig.begin(t, 0, "bob", apitest.SnippetCommit, "private.go")
	testwait.Receive(t, "the first read, which has its claim, to ask for its token", asked)
	answer, body := testserver.SnippetAnswer(t, rig.response(t, 1, "bob", apitest.SnippetCommit, "other.go"))
	requireNoSnippet(t, "the reader of the private repository", answer, body)
	rig.github.turn("PUBLIC")
	answered, deliver := rig.github.Hold("ghu_alice")
	defer deliver()
	public := rig.begin(t, 1, "alice", apitest.SnippetCommit, "public.go")
	testwait.Receive(t, "GitHub's public answer to the third read", answered)
	rig.github.turn("PRIVATE")
	letGo()
	answer, body = testserver.SnippetAnswer(t, testwait.Receive(t, "the first read's answer", private))
	requireNoSnippet(t, "the reader whose read learned that the repository is private", answer, body)
	deliver()
	testwait.Receive(t, "the third read's answer", public)
	rig.requireNoLinesForAnyone(t, apitest.SnippetCommit, "private.go")
}
```

</details>

<details><summary>internal/dispatch/github: finding 2</summary>

```go
package github

import "testing"

func TestZLostAPrivateAnswerOfTheLaterReadClosesTheRepositoryAtOnce(t *testing.T) {
	t.Parallel()
	reads := newOverlappingReads(t)
	public := reads.claim(t, "public.go")
	private := reads.claim(t, "private.go")
	reads.publish(t, public, "public.go", 0, Public)
	published := reads.publish(t, private, "private.go", 0, Private)
	t.Logf("the private answer is published: %t", published)
	if reads.servesAnyone(t, "public.go") {
		t.Error("with no second answer from GitHub, the store still serves everybody after a later read learned that the repository is private")
	}
}
```

</details>

<details><summary>internal/dispatch/api/tests/github: finding 3</summary>

```go
//go:build testhooks

package github_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZReopenedALaterPublicReadOfTheSameFileGetsItsLines(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	answered, deliver := rig.github.Hold("ghu_alice")
	defer deliver()
	private := rig.begin(t, 0, "alice", "main", "main.go")
	testwait.Receive(t, "GitHub's private answer to the branch read", answered)
	asked, letGo := rig.github.holdNextToken()
	defer letGo()
	public := rig.begin(t, 1, "bob", apitest.SnippetBranchHead, "main.go")
	testwait.Receive(t, "the later read, which has its claim, to ask for its token", asked)
	rig.github.turn("PUBLIC")
	deliver()
	testwait.Receive(t, "the branch read's answer", private)
	before := rig.github.Count()
	letGo()
	answer, _ := testserver.SnippetAnswer(t, testwait.Receive(t, "the later read's answer", public))
	t.Logf("GitHub requests of the later read: %d", rig.github.Count()-before)
	requireLines(t, answer, apitest.SnippetBranchHead, 10, 12)
}
```

</details>


<!-- legion-key: 7e284868406f7919 -->
