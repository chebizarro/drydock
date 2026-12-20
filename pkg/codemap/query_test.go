package codemap_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"git.sharegap.net/cascadia/drydock/pkg/codemap"
	"git.sharegap.net/cascadia/drydock/pkg/repository"
)

func TestQuerySnapshotCommittedScopeDirectionsAndBudgets(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runGit("init", "-b", "main")
	write("src/a.go", "package p\nfunc A() { B() }\n")
	write("src/b.go", "package p\nfunc B() { C() }\n")
	write("src/c.go", "package p\nfunc C() {}\n")
	write("other/foreign.go", "package p\nfunc Foreign() { A() }\n")
	runGit("add", ".")
	runGit("commit", "-m", "fixture")
	commit := runGit("rev-parse", "HEAD")
	opened, err := repository.OpenRoot(ctx, repository.RootSpec{
		LocalPath: dir, ID: "scope", SnapshotStore: t.TempDir(), Allowlist: []string{"src"},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := opened.SnapshotCommit(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	write("src/b.go", "package p\nfunc Dirty() {}\n")
	query := codemap.NewBuilder(codemap.BuilderOptions{})
	cases := []struct {
		dir          codemap.Direction
		seed         string
		depth, limit int
		want         []string
		truncated    bool
	}{
		{codemap.Uses, "a", 1, 2, []string{"a", "b"}, false},
		{codemap.Uses, "a", 2, 2, []string{"a", "b"}, true},
		{codemap.Uses, "a", 2, 3, []string{"a", "b", "c"}, false},
		{codemap.UsedBy, "c", 2, 3, []string{"c", "b", "a"}, false},
		{codemap.Both, "b", 1, 3, []string{"b", "a", "c"}, false},
		{codemap.UsedBy, "a", 4, 3, []string{"a"}, false},
	}
	for _, test := range cases {
		req := codemap.GraphRequest{Seeds: []string{"src/" + test.seed + ".go"}, Direction: test.dir,
			Depth: test.depth, MaxFiles: test.limit}
		result, err := query.QuerySnapshot(ctx, snapshot, req)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, file := range result.Files {
			got = append(got, strings.TrimSuffix(filepath.Base(file.Path), ".go"))
			if file.Signatures != nil {
				t.Fatalf("unexpected signatures: %+v", file)
			}
		}
		if !reflect.DeepEqual(got, test.want) || result.Truncated != test.truncated || result.UpdatesPending ||
			result.Snapshot.ID != snapshot.Descriptor().ID || result.Snapshot.Commit != commit || result.Snapshot.RootID != "scope" {
			t.Fatalf("%+v: %+v", test, result)
		}
	}
	req := codemap.GraphRequest{Seeds: []string{"src"}, Signatures: true}
	result, err := query.QuerySnapshot(ctx, snapshot, req)
	if err != nil || result.Truncated || len(result.Files) != 3 || result.Files[1].Signatures[1] != "func B()" {
		t.Fatalf("committed signatures: %+v %v", result, err)
	}
	req.MaxSignatureBytes = 1
	result, err = query.QuerySnapshot(ctx, snapshot, req)
	if err != nil || !result.Truncated || result.UpdatesPending || len(result.Files) != 3 || len(result.Files[1].Signatures) != 0 {
		t.Fatalf("signature budget: %+v %v", result, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := query.QuerySnapshot(cancelled, snapshot, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
}

func TestQuerySnapshotReportsIncompleteIndex(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for name, content := range map[string]string{"a.go": "package p\nfunc A() {}\n", "big.go": strings.Repeat(" ", 3<<20)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := repository.OpenRoot(ctx, repository.RootSpec{LocalPath: dir, SnapshotStore: t.TempDir(), ID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := root.Snapshot(ctx, repository.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := codemap.NewBuilder(codemap.BuilderOptions{}).QuerySnapshot(ctx, snapshot, codemap.GraphRequest{Seeds: []string{"a.go"}, Direction: codemap.Both})
	if err != nil || !result.UpdatesPending || !result.Truncated || len(result.Files) != 1 {
		t.Fatalf("incomplete index: %+v %v", result, err)
	}
}

func ExampleBuilder_QuerySnapshot() {
	ctx := context.Background()
	dir, _ := os.MkdirTemp("", "drydock-graph")
	defer os.RemoveAll(dir)
	source := filepath.Join(dir, "source")
	_ = os.Mkdir(source, 0700)
	for name, code := range map[string]string{"use.go": "package p\nfunc Use() { Target() }\n", "target.go": "package p\nfunc Target() {}\n"} {
		_ = os.WriteFile(filepath.Join(source, name), []byte(code), 0600)
	}
	root, _ := repository.OpenRoot(ctx, repository.RootSpec{LocalPath: source, ID: "example", SnapshotStore: filepath.Join(dir, "snapshots")})
	snapshot, _ := root.Snapshot(ctx, repository.SnapshotOptions{}) // or root.SnapshotCommit(ctx, "HEAD")
	graph, _ := codemap.NewBuilder(codemap.BuilderOptions{}).QuerySnapshot(ctx, snapshot, codemap.GraphRequest{Seeds: []string{"use.go"}, Direction: codemap.Uses})
	for _, file := range graph.Files {
		fmt.Println(file.Distance, file.Path)
	}
	// Output:
	// 0 use.go
	// 1 target.go
}
