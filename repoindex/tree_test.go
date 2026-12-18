package repoindex

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ReadBlobsWithin passes a blob over its bound as ErrBlobTooLarge and goes
// on with the next one.
func TestReadBlobsWithinRefusesLargeBlobs(t *testing.T) {
	repo := newGitRepository(t)
	repo.write(map[string]string{"small.go": "package p\n", "large.go": "package p\n" + strings.Repeat("// x\n", 200)})
	commit := repo.commit("blobs")
	tree := repo.tree(commit)
	objects := map[string]string{}
	if _, err := tree.Walk(context.Background(), 10, func(e TreeEntry) error {
		objects[e.Path] = e.Object
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	order := []string{objects["large.go"], objects["small.go"]}
	var got []string
	err := tree.ReadBlobsWithin(context.Background(), 100, func() (string, bool) {
		if len(order) == 0 {
			return "", false
		}
		object := order[0]
		order = order[1:]
		return object, true
	}, func(content []byte, err error) error {
		switch {
		case errors.Is(err, ErrBlobTooLarge) && content == nil:
			got = append(got, "too large")
		case err == nil:
			got = append(got, string(content))
		default:
			return err
		}
		return nil
	})
	if err != nil || len(got) != 2 || got[0] != "too large" || got[1] != "package p\n" {
		t.Fatalf("got %q, err=%v", got, err)
	}
	if err := tree.ReadBlobsWithin(context.Background(), 0, func() (string, bool) { return "", false }, func([]byte, error) error { return nil }); err == nil {
		t.Fatal("a read without a bound was accepted")
	}
}
