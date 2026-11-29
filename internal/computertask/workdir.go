package computertask

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/toolcontext"
	"github.com/felinics/memoh/internal/workspace/bridge"
)

func (s *Service) resolveDispatchWorkDir(ctx context.Context, b toolcontext.ComputerBinding, id string, target computertarget.Target, requested string) (string, error) {
	cwd, children, err := computertarget.DispatchWorkDir(target.WorkDir, requested)
	if err != nil {
		return "", err
	}
	if requested == "" || requested == "." {
		return cwd, nil
	}
	if s.inputFiles == nil {
		return "", invalidField("work_dir")
	}
	files, err := s.inputFiles(ctx, b, id, target)
	if err != nil || files == nil {
		return "", invalidField("work_dir")
	}
	absolute := computertarget.IsAbsoluteWorkDir(requested)
	if absolute {
		entry, err := files.Stat(ctx, cwd)
		if err == nil && entry != nil && entry.IsDir {
			return cwd, nil
		}
		if len(children) == 0 || !errors.Is(err, bridge.ErrNotFound) && !errors.Is(err, fs.ErrNotExist) {
			return "", invalidField("work_dir")
		}
	}
	parent := target.WorkDir
	for _, child := range children {
		if err := inputChildDirectory(ctx, files, parent, child); err != nil {
			return "", invalidField("work_dir")
		}
		parent = strings.TrimRight(parent, `\/`) + `\` + child
	}
	if computertarget.IsAbsoluteWorkDir(requested) {
		entry, err := files.Stat(ctx, cwd)
		if err != nil || entry == nil || !entry.IsDir {
			return "", invalidField("work_dir")
		}
	}
	return cwd, nil
}
