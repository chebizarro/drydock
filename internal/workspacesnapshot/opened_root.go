package workspacesnapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"git.sharegap.net/cascadia/drydock/internal/safepath"
)

// OpenRegular opens a regular file relative to an already-authorized root.
func OpenRegular(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	name, err := safepath.Normalize(name, false)
	if err != nil {
		return nil, nil, err
	}
	relative := filepath.FromSlash(name)
	var expected fs.FileInfo
	var prefix string
	for _, part := range strings.Split(name, "/") {
		prefix = filepath.Join(prefix, part)
		expected, err = root.Lstat(prefix)
		if err != nil {
			return nil, nil, err
		}
		if expected.Mode()&fs.ModeSymlink != 0 {
			return nil, nil, ErrSymlink
		}
	}
	if !expected.Mode().IsRegular() {
		return nil, nil, ErrInvalidPath
	}
	f, err := root.OpenFile(relative, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && (!info.Mode().IsRegular() || !os.SameFile(expected, info)) {
		err = ErrInvalidPath
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func (m *Manager) CreateOpened(ctx context.Context, root *os.Root, opts MutableCopyOptions) (*Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	allowlist, err := normalizeAllowlist(opts.Allowlist)
	if err != nil {
		return nil, err
	}
	return m.createCopy(opts, allowlist, "", func(target string) (map[string]ManifestEntry, error) {
		entries := make(map[string]ManifestEntry)
		for _, allowed := range allowlist {
			err := fs.WalkDir(root.FS(), allowed, func(name string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				for _, component := range strings.Split(name, "/") {
					if strings.EqualFold(component, ".git") {
						if d.IsDir() {
							return fs.SkipDir
						}
						return nil
					}
				}
				if d.Type()&fs.ModeSymlink != 0 {
					return fmt.Errorf("%w: %s", ErrSymlink, name)
				}
				if d.IsDir() {
					return nil
				}
				if _, present := entries[name]; present {
					return nil
				}
				f, info, err := OpenRegular(root, name)
				if err != nil {
					return err
				}
				defer f.Close()
				dest := filepath.Join(target, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
					return err
				}
				w, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm()&0o700)
				if err != nil {
					return err
				}
				h := sha256.New()
				size, err := io.Copy(io.MultiWriter(w, h), ContextReader{Context: ctx, Reader: f})
				if err := errors.Join(err, w.Close()); err != nil {
					return err
				}
				entries[name] = ManifestEntry{Path: name, Hash: hex.EncodeToString(h.Sum(nil)), Size: size, Mode: info.Mode().Perm()}
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
		return entries, nil
	})
}

// ContextReader checks cancellation between chunks of a regular-file read.
type ContextReader struct {
	context.Context
	io.Reader
}

func (r ContextReader) Read(p []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
