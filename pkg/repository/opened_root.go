package repository

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"git.sharegap.net/cascadia/drydock/internal/workspacesnapshot"
)

// ReadOpenedRoot reads a regular file relative to root without opening root
// again by name. It does not close root. The caller must authorize root and
// the requested path. Symlink components observed during lookup are rejected;
// the root handle also confines lookup if a path component changes.
func ReadOpenedRoot(ctx context.Context, root *os.Root, name string) ([]byte, error) {
	if root == nil {
		return nil, ErrInvalidRoot
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, _, err := workspacesnapshot.OpenRegular(root, name)
	if err != nil {
		return nil, openedRootError(err)
	}
	defer f.Close()
	return io.ReadAll(workspacesnapshot.ContextReader{Context: ctx, Reader: f})
}

// OpenedRootSnapshotOptions describes a handle-relative immutable copy.
// A nil or empty Allowlist includes all regular files, excluding .git
// components. SnapshotStore must be private and outside the source root.
type OpenedRootSnapshotOptions struct {
	ID, SnapshotStore string
	SnapshotOptions
}

// SnapshotOpenedRoot copies an already-authorized directory through root.
// It never reopens root by name and does not close the caller's handle.
func SnapshotOpenedRoot(ctx context.Context, root *os.Root, opts OpenedRootSnapshotOptions) (*Snapshot, error) {
	id := strings.TrimSpace(opts.ID)
	if root == nil || id == "" || strings.TrimSpace(opts.SnapshotStore) == "" {
		return nil, ErrInvalidRoot
	}
	m, err := workspacesnapshot.NewManager(workspacesnapshot.Config{StorageRoot: opts.SnapshotStore})
	if err != nil {
		return nil, err
	}
	allowlist := opts.Allowlist
	if len(allowlist) == 0 {
		allowlist = []string{"."}
	}
	snapshot, err := m.CreateOpened(ctx, root, workspacesnapshot.MutableCopyOptions{Allowlist: allowlist, TTL: opts.TTL})
	if err != nil {
		return nil, openedRootError(err)
	}
	return &Snapshot{rootID: id, inner: snapshot}, nil
}

func openedRootError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	return translateError(err)
}
