package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchFilteredAppliesAllFiltersBeforeCap(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	writeRepoFixture(t, dir, "a.txt", strings.Repeat("needle\n", 1010))
	writeRepoFixture(t, dir, "b/a.go", "needle\n")
	writeRepoFixture(t, dir, "src/a_skip.go", "needle\n")
	writeRepoFixture(t, dir, "src/a.txt", "needle\n")
	writeRepoFixture(t, dir, "src/b.GO", "needle one\nother\nneedle two\n")
	root, err := OpenRoot(ctx, RootSpec{ID: "r", LocalPath: dir, SnapshotStore: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := root.Snapshot(ctx, SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	old, err := snapshot.Search(ctx, SearchOptions{Query: "needle", MaxResults: 1000})
	if err != nil || len(old) != 1000 || old[999].Path != "a.txt" {
		t.Fatalf("invalid old-behavior control: n=%d err=%v", len(old), err)
	}
	req := FilteredSearchRequest{
		SearchOptions: SearchOptions{Query: "needle", MaxResults: 1},
		Filter:        PathFilter{Include: []string{"src"}, Exclude: []string{"src/*_skip.go"}, Extensions: []string{"go"}},
	}
	for _, limit := range []int{1, 2} {
		req.MaxResults = limit
		got, err := snapshot.SearchFiltered(ctx, req)
		if err != nil || len(got.Hits) != limit || got.Hits[0].Path != "src/b.GO" ||
			got.Hits[0].Line != 1 || got.Truncated != (limit == 1) {
			t.Fatalf("limit %d: %+v, %v", limit, got, err)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := snapshot.SearchFiltered(cancelled, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
}

func TestOpenedRootReadsAndSnapshotsRetainDirectoryIdentity(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	checkout := filepath.Join(base, "checkout")
	writeRepoFixture(t, checkout, "inside/file.txt", "admitted")
	writeRepoFixture(t, checkout, ".git", "not a source file")
	root, err := os.OpenRoot(checkout)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	original := checkout + ".moved"
	if err := os.Rename(checkout, original); err != nil {
		t.Fatal(err)
	}
	writeRepoFixture(t, checkout, "inside/file.txt", "replacement")
	opts := OpenedRootSnapshotOptions{ID: "r", SnapshotStore: t.TempDir()}
	snapshot, err := SnapshotOpenedRoot(ctx, root, opts)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := snapshot.ReadFile(ctx, "inside/file.txt"); err != nil || string(b) != "admitted" {
		t.Fatalf("snapshot crossed root identity: %q, %v", b, err)
	}
	if _, err := snapshot.ReadFile(ctx, ".git"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("administrative marker in snapshot: %v", err)
	}
	if b, err := ReadOpenedRoot(ctx, root, "inside/file.txt"); err != nil || string(b) != "admitted" {
		t.Fatalf("read crossed root identity: %q, %v", b, err)
	}
	if err := os.Symlink(checkout, filepath.Join(original, "escape")); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadOpenedRoot(ctx, root, "escape/inside/file.txt"); !errors.Is(err, ErrUnsafePath) || b != nil {
		t.Fatalf("symlink escape: %q, %v", b, err)
	}
	if _, err := SnapshotOpenedRoot(ctx, root, opts); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("capture accepted symlink: %v", err)
	}
}

func ExampleReadOpenedRoot() {
	dir, _ := os.MkdirTemp("", "drydock-example")
	defer os.RemoveAll(dir)
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("captured root"), 0600)
	root, _ := os.OpenRoot(dir)
	defer root.Close()
	data, _ := ReadOpenedRoot(context.Background(), root, "README.md")
	fmt.Println(string(data))
	// Output: captured root
}

func ExampleSnapshot_SearchFiltered() {
	ctx := context.Background()
	dir, _ := os.MkdirTemp("", "drydock-search")
	defer os.RemoveAll(dir)
	source := filepath.Join(dir, "source")
	_ = os.Mkdir(source, 0700)
	_ = os.WriteFile(filepath.Join(source, "a.txt"), []byte("needle"), 0600)
	_ = os.WriteFile(filepath.Join(source, "b.go"), []byte("// needle\n"), 0600)
	root, _ := OpenRoot(ctx, RootSpec{LocalPath: source, ID: "example", SnapshotStore: filepath.Join(dir, "snapshots")})
	snapshot, _ := root.Snapshot(ctx, SnapshotOptions{})
	found, _ := snapshot.SearchFiltered(ctx, FilteredSearchRequest{
		SearchOptions: SearchOptions{Query: "needle", MaxResults: 1},
		Filter:        PathFilter{Extensions: []string{".go"}},
	})
	fmt.Println(found.Hits[0].Path, found.Truncated)
	// Output: b.go false
}
