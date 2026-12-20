package workspacesnapshot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"git.sharegap.net/cascadia/drydock/internal/gitexec"
	"git.sharegap.net/cascadia/drydock/internal/safepath"
)

var ErrNoCommit = errors.New("workspace snapshot: repository or commit not found")

// CreateGitCopy captures the regular blobs of an exact checkout's commit into
// private storage. It neither modifies repository refs nor uses working files.
func (m *Manager) CreateGitCopy(ctx context.Context, repo, ref string, opts MutableCopyOptions) (*Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A nested non-repository directory must not widen scope to a parent repo.
	if _, err := os.Lstat(filepath.Join(repo, ".git")); errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoCommit
	} else if err != nil {
		return nil, err
	}
	top, err := gitexec.Output(ctx, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	if top != repo {
		return nil, ErrOutsideScope
	}
	commit, err := gitexec.Output(ctx, repo, "--no-replace-objects", "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, ErrNoCommit
		}
		return nil, err
	}
	allowlist, err := normalizeAllowlist(opts.Allowlist)
	if err != nil {
		return nil, err
	}
	return m.createCopy(opts, allowlist, commit, func(target string) (map[string]ManifestEntry, error) {
		return copyGitTree(ctx, repo, commit, target, allowlist)
	})
}

func copyGitTree(ctx context.Context, repo, commit, target string, allowlist []string) (_ map[string]ManifestEntry, retErr error) {
	tree, err := gitexec.RunBytes(ctx, repo, "--no-replace-objects", "ls-tree", "-rz", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	// One Git process serves every selected blob, without buffering a blob
	// in memory or passing source paths back to Git.
	cmd := gitexec.Command(ctx, repo, "--no-replace-objects", "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	defer out.Close()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			_ = cmd.Process.Kill()
		}
		_ = in.Close()
		waitErr := cmd.Wait()
		if ctx.Err() != nil {
			retErr = ctx.Err()
		} else if retErr == nil && waitErr != nil {
			retErr = gitexec.WaitError([]string{"cat-file", "--batch"}, waitErr, stderr.Bytes())
		}
	}()
	reader := bufio.NewReader(out)
	entries := make(map[string]ManifestEntry)
	for len(tree) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, rest, terminated := bytes.Cut(tree, []byte{0})
		tree = rest
		meta, pathBytes, ok := bytes.Cut(raw, []byte{'\t'})
		fields := strings.Fields(string(meta))
		if !terminated || !ok || len(fields) != 3 {
			return nil, fmt.Errorf("workspace snapshot: malformed Git tree")
		}
		// Git symlinks and gitlinks are never opened as working files.
		if fields[0] != "100644" && fields[0] != "100755" {
			continue
		}
		path, err := safepath.Normalize(string(pathBytes), false)
		if err != nil || path != string(pathBytes) {
			return nil, ErrInvalidPath
		}
		if !pathAllowed(path, allowlist) {
			continue
		}
		if _, err := fmt.Fprintln(in, fields[2]); err != nil {
			return nil, err
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		header := strings.Fields(line)
		if len(header) != 3 || header[0] != fields[2] || header[1] != "blob" {
			return nil, fmt.Errorf("workspace snapshot: Git blob unavailable")
		}
		size, err := strconv.ParseInt(header[2], 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("workspace snapshot: invalid Git blob size")
		}
		dest := filepath.Join(target, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		hash := sha256.New()
		_, copyErr := io.CopyN(io.MultiWriter(f, hash), ContextReader{Context: ctx, Reader: reader}, size)
		if err := errors.Join(copyErr, f.Close()); err != nil {
			return nil, err
		}
		if end, err := reader.ReadByte(); err != nil || end != '\n' {
			return nil, fmt.Errorf("workspace snapshot: unterminated Git blob")
		}
		mode, _ := strconv.ParseUint(fields[0], 8, 32)
		entries[path] = ManifestEntry{Path: path, Hash: hex.EncodeToString(hash.Sum(nil)), Size: size, Mode: os.FileMode(mode).Perm()}
	}
	return entries, nil
}
