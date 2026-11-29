// Package pcfiles provides an isolated Windows filesystem view for computer task tests.
package pcfiles

import (
	"context"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/toolcontext"
	"github.com/felinics/memoh/internal/workspace/bridge"
	pb "github.com/felinics/memoh/internal/workspace/bridgepb"
)

type Files struct{ root *os.Root }

func local(path string) string {
	path = strings.ReplaceAll(path, `\`, `/`)
	if strings.HasPrefix(path, "//") {
		path = "shares/" + path[2:]
	} else {
		path = strings.Replace(path, ":/", "/", 1)
	}
	return filepath.FromSlash(path)
}

func New(t *testing.T) func(context.Context, toolcontext.ComputerBinding, string, computertarget.Target) (*Files, error) {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return func(_ context.Context, _ toolcontext.ComputerBinding, id string, target computertarget.Target) (*Files, error) {
		if !filepath.IsLocal(id) || strings.ContainsAny(id, `/\`) {
			return nil, os.ErrInvalid
		}
		path := filepath.Join(id, local(target.WorkDir))
		if err := root.MkdirAll(path, 0o700); err != nil {
			return nil, err
		}
		targetRoot, err := root.OpenRoot(id)
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { _ = targetRoot.Close() })
		return &Files{targetRoot}, nil
	}
}

func (f Files) Stat(_ context.Context, path string) (*pb.FileEntry, error) {
	info, err := f.root.Lstat(local(path))
	if err != nil {
		return nil, err
	}
	return &pb.FileEntry{Path: info.Name(), IsDir: info.IsDir(), Size: info.Size(), Mode: info.Mode().String()}, nil
}

func (f Files) Mkdir(_ context.Context, path string) error { return f.root.Mkdir(local(path), 0o700) }

func (f Files) ReadRaw(_ context.Context, path string) (io.ReadCloser, error) {
	return f.root.Open(local(path))
}

func (f Files) WriteRaw(_ context.Context, path string, src io.Reader) (int64, error) {
	w, err := f.root.OpenFile(local(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(w, src)
	closeErr := w.Close()
	if err != nil {
		_ = f.root.Remove(local(path))
		return n, err
	}
	return n, closeErr
}

func (f Files) ListDir(ctx context.Context, path string, _ bool, offset, limit, _ int32) (*bridge.ListDirResult, error) {
	entries, err := fs.ReadDir(f.root.FS(), filepath.ToSlash(strings.TrimRight(local(path), string(filepath.Separator))))
	if err != nil {
		return nil, err
	}
	count := len(entries)
	if count > math.MaxInt32 {
		return nil, fs.ErrInvalid
	}
	result := &bridge.ListDirResult{TotalCount: int32(count)}
	end := min(int(offset+limit), len(entries))
	for i := int(offset); i < end; i++ {
		e, err := f.Stat(ctx, strings.TrimRight(path, `\`)+`\`+entries[i].Name())
		if err != nil {
			return nil, err
		}
		result.Entries = append(result.Entries, e)
	}
	result.Truncated = end < len(entries)
	return result, nil
}
