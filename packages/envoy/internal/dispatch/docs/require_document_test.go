package docs

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requireDocument(t *testing.T, service *Service, artifactID, want, what string) {
	t.Helper()
	read, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	if read != want {
		t.Fatalf("%s:\n read markdown %q\nwant %q", what, read, want)
	}
	testwait.Until(t, fmt.Sprintf("%s: the latest stored version to read %q", what, want), func() (string, bool) {
		stored, _ := latestVersionOf(t, service.store, artifactID)
		return fmt.Sprintf("stored markdown %q", stored), stored == want
	})
	pmdoc.Walk(liveTree(t, service, artifactID), func(node *pmdoc.Node) bool {
		for index := 1; index < len(node.Children); index++ {
			if left, right := node.Children[index-1], node.Children[index]; left.Type == "text" && right.Type == "text" && reflect.DeepEqual(left.Marks, right.Marks) {
				t.Fatalf("%s leaves the runs %q and %q beside each other under the marks %v", what, left.Text, right.Text, left.Marks)
			}
		}
		return true
	})
}

func requireUnchanged(t *testing.T, service *Service, artifactID, before, markdown, what string) {
	t.Helper()
	read, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	if stored, _ := latestVersionOf(t, service.store, artifactID); (stored != before && stored != markdown) || read != markdown {
		t.Fatalf("after %s in %q:\n stored markdown %q, was %q\n read markdown   %q\nwant both unchanged", what, markdown, stored, before, read)
	}
}
