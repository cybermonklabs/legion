package pictures

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

var (
	pngHead  = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	jpegHead = []byte{0xff, 0xd8, 0xff, 0xe0}
	riff     = []byte{0x52, 0x49, 0x46, 0x46, 0x24, 0x00, 0x00, 0x00}
)

const mib = 1024 * 1024

func withImages(t *testing.T, files map[string][]byte, images ...string) *cmdtest.Exec {
	t.Helper()
	cmd := &cobra.Command{Use: "create"}
	cmd.Flags().StringArray("image", nil, "")
	for _, image := range images {
		if err := cmd.Flags().Set("image", image); err != nil {
			t.Fatal(err)
		}
	}
	return &cmdtest.Exec{Cmd: cmd, Files: files, Replies: map[string][]cmdtest.Reply{}}
}

func uploaded(slug string, number int) cmdtest.Reply {
	return cmdtest.JSON(map[string]any{
		"artifact": map[string]any{"id": "artifact-" + slug, "slug": slug, "name": slug, "issue_key": "DSP-41"},
		"version":  map[string]any{"number": number},
	})
}

func usageProblems(t *testing.T, err error) []string {
	t.Helper()
	var failure *clikit.CommandError
	if !errors.As(err, &failure) || failure.Exit != clikit.BadUsage {
		t.Fatalf("want a usage refusal (exit 2), got %#v", err)
	}
	return failure.Problem.Problems
}

func remoteError(t *testing.T, err error) *dispatchclient.Error {
	t.Helper()
	var failure *dispatchclient.Error
	if !errors.As(err, &failure) {
		t.Fatalf("want the Dispatch error of the upload, got %#v", err)
	}
	return failure
}

var actor = &issues.Actor{Kind: "session", ID: "01a1058e-f14f-7684-87eb-3dc885955551"}

func TestPostUploadsEachPictureToItsIssueInOrderAndAppendsItsLinesAfterABlankLine(t *testing.T) {
	x := withImages(t, map[string][]byte{"/work/shot.png": pngHead, "photo.png": jpegHead}, "/work/shot.png", "photo.png")
	x.Replies["upload-issue-image"] = []cmdtest.Reply{uploaded("shot-png", 1), uploaded("photo-png", 1)}
	pictures, err := Read(x)
	if err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 0 {
		t.Fatalf("Read sent %v", x.Names())
	}
	text, err := Post(context.Background(), x, "Before and after.", pictures, Issue("DSP-41"), actor)
	if err != nil {
		t.Fatal(err)
	}
	want := "Before and after.\n\n" +
		"![shot.png](dispatch://DSP-41/artifact/shot-png@v1)\n" +
		"![photo.png](dispatch://DSP-41/artifact/photo-png@v1)"
	if text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	if got := x.Names(); !slices.Equal(got, []string{"upload-issue-image", "upload-issue-image"}) {
		t.Fatalf("steps = %v", got)
	}
	actorJSON, _ := json.Marshal(actor)
	for i, want := range []dispatchcli.Multipart{
		{Fields: []dispatchcli.FormField{{Name: "name", Value: "shot.png"}, {Name: "actor", Value: string(actorJSON)}},
			Files: []dispatchcli.FormFile{{Field: "file", Name: "shot.png", ContentType: "image/png", Body: pngHead}}},
		{Fields: []dispatchcli.FormField{{Name: "name", Value: "photo.png"}, {Name: "actor", Value: string(actorJSON)}},
			Files: []dispatchcli.FormFile{{Field: "file", Name: "photo.png", ContentType: "image/jpeg", Body: jpegHead}}},
	} {
		in := x.Calls[i].In
		if !reflect.DeepEqual(in.Path, map[string]string{"key": "DSP-41"}) || len(in.Query) != 0 {
			t.Fatalf("upload %d path %v query %v", i, in.Path, in.Query)
		}
		form, ok := in.Body.(*dispatchcli.Multipart)
		if !ok || !reflect.DeepEqual(*form, want) {
			t.Fatalf("upload %d body = %#v, want %#v", i, in.Body, want)
		}
	}
}

func TestPostNamesTheVersionDispatchGaveTheUpload(t *testing.T) {
	x := withImages(t, map[string][]byte{"again.png": pngHead}, "again.png")
	x.Replies["upload-issue-image"] = []cmdtest.Reply{uploaded("again-png", 2)}
	pictures, err := Read(x)
	if err != nil {
		t.Fatal(err)
	}
	text, err := Post(context.Background(), x, "Two.", pictures, Issue("DSP-41"), actor)
	if err != nil || text != "Two.\n\n![again.png](dispatch://DSP-41/artifact/again-png@v2)" {
		t.Fatalf("text %q err %v", text, err)
	}
}

func TestPostUploadsToAProjectOrToTheSessionsOwnConversation(t *testing.T) {
	session := "01a1058e-f14f-7684-87eb-3dc885955551"
	for _, c := range []struct {
		owner Owner
		step  string
		path  map[string]string
		line  string
	}{
		{Project("DSP"), "upload-project-image", map[string]string{"key": "DSP"}, "![shot.png](dispatch://DSP/artifact/shot-png@v1)"},
		{Agent(session), "upload-agent-image", map[string]string{"session_id": session}, "![shot.png](dispatch://agent/" + session + "/artifact/shot-png@v1)"},
	} {
		x := withImages(t, map[string][]byte{"shot.png": pngHead}, "shot.png")
		x.Replies[c.step] = []cmdtest.Reply{uploaded("shot-png", 1)}
		pictures, err := Read(x)
		if err != nil {
			t.Fatal(err)
		}
		text, err := Post(context.Background(), x, "See.", pictures, c.owner, actor)
		if err != nil || text != "See.\n\n"+c.line {
			t.Fatalf("%s: text %q err %v", c.step, text, err)
		}
		if got := x.Names(); !slices.Equal(got, []string{c.step}) || !reflect.DeepEqual(x.Calls[0].In.Path, c.path) {
			t.Fatalf("steps %v path %v, want %s %v", got, x.Calls[0].In.Path, c.step, c.path)
		}
	}
}

func TestPostWithNoPictureSendsNothingAndKeepsTheText(t *testing.T) {
	x := withImages(t, nil)
	pictures, err := Read(x)
	if err != nil || len(pictures) != 0 {
		t.Fatalf("pictures %v err %v", pictures, err)
	}
	text, err := Post(context.Background(), x, "Plain text.  \n", pictures, Issue("DSP-41"), actor)
	if err != nil || text != "Plain text.  \n" || len(x.Calls) != 0 {
		t.Fatalf("text %q err %v steps %v", text, err, x.Names())
	}
}

func TestPostTrimsTheTextsTrailingSpaceAndGivesOnlyTheLinesForAnEmptyText(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"Done.\n\n  \t", "Done.\n\n![shot.png](dispatch://DSP-41/artifact/shot-png@v1)"},
		{" \n", "![shot.png](dispatch://DSP-41/artifact/shot-png@v1)"},
		{"", "![shot.png](dispatch://DSP-41/artifact/shot-png@v1)"},
	} {
		x := withImages(t, map[string][]byte{"shot.png": pngHead}, "shot.png")
		x.Replies["upload-issue-image"] = []cmdtest.Reply{uploaded("shot-png", 1)}
		pictures, _ := Read(x)
		text, err := Post(context.Background(), x, c.text, pictures, Issue("DSP-41"), actor)
		if err != nil || text != c.want {
			t.Fatalf("text %q: got %q err %v, want %q", c.text, text, err, c.want)
		}
	}
}

func TestReadRefusesEachFileThatIsNoPictureOrCannotBeReadOrIsOver25MiBByPathBeforeAnyRequest(t *testing.T) {
	notes := []byte{0x6e, 0x6f, 0x74, 0x65, 0x73}
	huge := make([]byte, 25*mib+1)
	copy(huge, pngHead)
	x := withImages(t, map[string][]byte{"/work/notes.png": notes, "/work/huge.png": huge}, "/work/notes.png", "missing.png", "/work/huge.png")
	_, err := Read(x)
	problems := usageProblems(t, err)
	if len(problems) != 3 {
		t.Fatalf("problems = %q, want three", problems)
	}
	if problems[0] != "--image: /work/notes.png is not a PNG, JPEG, GIF or WebP picture (judged by its bytes, not its name)" {
		t.Fatalf("problem 1 = %q", problems[0])
	}
	if !strings.HasPrefix(problems[1], "--image: ") || !strings.Contains(problems[1], "missing.png") {
		t.Fatalf("problem 2 = %q", problems[1])
	}
	if !strings.HasPrefix(problems[2], "--image: ") || !strings.Contains(problems[2], "26214400") {
		t.Fatalf("problem 3 = %q, want the 26,214,400-byte limit of one upload", problems[2])
	}
	if len(x.Calls) != 0 {
		t.Fatalf("Read sent %v", x.Names())
	}
}

func TestReadTakesAPictureOfExactly25MiB(t *testing.T) {
	largest := make([]byte, 25*mib)
	copy(largest, pngHead)
	x := withImages(t, map[string][]byte{"largest.png": largest}, "largest.png")
	pictures, err := Read(x)
	if err != nil || len(pictures) != 1 || len(pictures[0].Body) != 25*mib {
		t.Fatalf("pictures %d err %v", len(pictures), err)
	}
}

func TestReadTypesAGifOrAWebPByItsBytesAndRefusesAnotherRiffFile(t *testing.T) {
	gif := []byte{0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00}
	gif87 := []byte{0x47, 0x49, 0x46, 0x38, 0x37, 0x61, 0x01, 0x00}
	webp := append(slices.Clone(riff), 0x57, 0x45, 0x42, 0x50, 0x56, 0x50, 0x38, 0x20)
	wave := append(slices.Clone(riff), 0x57, 0x41, 0x56, 0x45)
	x := withImages(t, map[string][]byte{"moving.gif": gif, "old.gif": gif87, "photo.webp": webp}, "moving.gif", "old.gif", "photo.webp")
	pictures, err := Read(x)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, picture := range pictures {
		types = append(types, picture.ContentType)
	}
	if !slices.Equal(types, []string{"image/gif", "image/gif", "image/webp"}) {
		t.Fatalf("types = %v", types)
	}
	x = withImages(t, map[string][]byte{"sound.webp": wave}, "sound.webp")
	_, err = Read(x)
	if problems := usageProblems(t, err); !slices.Equal(problems, []string{"--image: sound.webp is not a PNG, JPEG, GIF or WebP picture (judged by its bytes, not its name)"}) {
		t.Fatalf("problems = %q", problems)
	}
}

func TestReadSkipsAnEmptyValue(t *testing.T) {
	x := withImages(t, map[string][]byte{"shot.png": pngHead}, "", "shot.png")
	pictures, err := Read(x)
	if err != nil || len(pictures) != 1 || pictures[0].Name != "shot.png" {
		t.Fatalf("pictures %v err %v", pictures, err)
	}
}

func TestPostEscapesWhatWouldEndTheCaptionAndReadsWhitespaceAsASpace(t *testing.T) {
	names := []string{"a`b.png", "shot [1].png", "back\\slash.png", "two\twords\r\nmore  here.png"}
	files := map[string][]byte{}
	for _, name := range names {
		files["/work/"+name] = pngHead
	}
	var paths []string
	for _, name := range names {
		paths = append(paths, "/work/"+name)
	}
	x := withImages(t, files, paths...)
	x.Replies["upload-issue-image"] = []cmdtest.Reply{uploaded("a-b-png", 1), uploaded("shot-1-png", 1), uploaded("back-slash-png", 1), uploaded("two-words-png", 1)}
	pictures, err := Read(x)
	if err != nil {
		t.Fatal(err)
	}
	text, err := Post(context.Background(), x, "Odd names.", pictures, Issue("DSP-41"), actor)
	want := "Odd names.\n\n" +
		"![a\\`b.png](dispatch://DSP-41/artifact/a-b-png@v1)\n" +
		"![shot \\[1\\].png](dispatch://DSP-41/artifact/shot-1-png@v1)\n" +
		"![back\\\\slash.png](dispatch://DSP-41/artifact/back-slash-png@v1)\n" +
		"![two words more here.png](dispatch://DSP-41/artifact/two-words-png@v1)"
	if err != nil || text != want {
		t.Fatalf("text = %q err %v, want %q", text, err, want)
	}
	form := x.Calls[3].In.Body.(*dispatchcli.Multipart)
	if form.Fields[0].Value != "two\twords\r\nmore  here.png" || form.Files[0].Name != "two\twords\r\nmore  here.png" {
		t.Fatalf("the upload renamed the file: %#v", form)
	}
}

func TestPostStopsAtARefusedUploadNamingItsPathAndThePicturesBeforeIt(t *testing.T) {
	x := withImages(t, map[string][]byte{"a.png": pngHead, "b.png": pngHead, "c.png": pngHead}, "a.png", "b.png", "c.png")
	x.Replies["upload-issue-image"] = []cmdtest.Reply{
		uploaded("a-png", 1),
		{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Status: 413, Code: "CAP_EXCEEDED", Detail: "The file is too large."}, Outcome: dispatchclient.NotApplied, Sent: true}},
		uploaded("c-png", 1),
	}
	pictures, _ := Read(x)
	_, err := Post(context.Background(), x, "Three.", pictures, Issue("DSP-41"), actor)
	failure := remoteError(t, err)
	want := "--image: b.png was not uploaded: The file is too large. Nothing was posted; the pictures before it are uploaded (dispatch://DSP-41/artifact/a-png@v1)."
	if failure.Problem.Detail != want || failure.Problem.Code != "CAP_EXCEEDED" || failure.Outcome != dispatchclient.NotApplied || !failure.Sent {
		t.Fatalf("failure = %#v, want detail %q", failure, want)
	}
	if got := x.Names(); len(got) != 2 {
		t.Fatalf("steps = %v, want no upload after the refused one", got)
	}
}

func TestPostSaysAnUploadThatMayHaveLandedMayOrMayNotHaveBeenUploaded(t *testing.T) {
	x := withImages(t, map[string][]byte{"a.png": pngHead}, "a.png")
	x.Replies["upload-issue-image"] = []cmdtest.Reply{{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Status: 502, Code: "BAD_GATEWAY", Detail: "The gateway answered 502."}, Outcome: dispatchclient.Unknown, Sent: true}}}
	pictures, _ := Read(x)
	_, err := Post(context.Background(), x, "One.", pictures, Issue("DSP-41"), actor)
	failure := remoteError(t, err)
	want := "--image: a.png may or may not have been uploaded: The gateway answered 502. Nothing was posted: check whether the picture was uploaded before you run the call again, which uploads it again."
	if failure.Problem.Detail != want || failure.Outcome != dispatchclient.Unknown || !failure.Sent {
		t.Fatalf("failure = %#v, want detail %q", failure, want)
	}
}

func TestPostSaysAnUploadThatLandedWithNoAnswerToRunTheCallAgain(t *testing.T) {
	x := withImages(t, map[string][]byte{"a.png": pngHead, "b.png": pngHead}, "a.png", "b.png")
	x.Replies["upload-issue-image"] = []cmdtest.Reply{
		uploaded("a-png", 3),
		{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "IDEMPOTENCY_ANSWER_NOT_KEPT", Detail: "The write landed, and Dispatch kept no answer for it."}, Outcome: dispatchclient.AnswerLost, Sent: true}},
	}
	pictures, _ := Read(x)
	_, err := Post(context.Background(), x, "Two.", pictures, Issue("DSP-41"), actor)
	failure := remoteError(t, err)
	want := "--image: b.png was uploaded: The write landed, and Dispatch kept no answer for it. That was a picture uploaded before this call's own write, so nothing else was written: run the call again, which uploads it as its next version. Nothing was posted; the pictures before it are uploaded (dispatch://DSP-41/artifact/a-png@v3)."
	if failure.Problem.Detail != want || failure.Outcome != dispatchclient.AnswerLost {
		t.Fatalf("failure = %#v, want detail %q", failure, want)
	}
}

func TestPostPassesOnAFailureThatIsNotDispatchsAnswer(t *testing.T) {
	x := withImages(t, map[string][]byte{"a.png": pngHead}, "a.png")
	refused := clikit.Failure(clikit.Problem{Code: "SERVER_LACKS_OPERATION", Detail: "This Dispatch lacks the upload."})
	x.Replies["upload-issue-image"] = []cmdtest.Reply{{Err: refused}}
	pictures, _ := Read(x)
	_, err := Post(context.Background(), x, "One.", pictures, Issue("DSP-41"), actor)
	if !errors.Is(err, refused) {
		t.Fatalf("err = %#v, want the frame's refusal unchanged", err)
	}
}
