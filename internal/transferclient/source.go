package transferclient

import (
	"os"
	"path/filepath"
	"strings"
)

// Task sources use the invoking OS identity's existing access. Only config,
// credentials, queue and publications require private local durable storage.
// No root spelling/config digest, task identity or stored source ID is rewritten.
func openTaskSourceRoot(path string) (*os.Root, *os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, nil, ErrBinding
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, nil, ErrBinding
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, nil, ErrBinding
	}
	guard, err := guardSourceRoot(root)
	if err != nil {
		_ = root.Close()
		return nil, nil, err
	}
	return root, guard, nil
}

func sourceLeaf(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name && !strings.ContainsAny(name, `\/:`)
}

// openSourceRef walks validated components under the pinned task root.
func openSourceRef(parent *os.Root, ref string) (*os.File, error) {
	segments := strings.Split(ref, "/")
	for _, name := range segments[:len(segments)-1] {
		root, guard, err := openSourceChild(parent, name)
		if err != nil {
			return nil, err
		}
		defer func() {
			closeQueueGuard(guard)
			_ = root.Close()
		}()
		parent = root
	}
	return openSourceFile(parent, segments[len(segments)-1], os.O_RDONLY)
}
