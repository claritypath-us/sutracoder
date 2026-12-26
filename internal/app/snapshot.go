package app

import (
	"io/fs"
	"path/filepath"
	"sort"

	"sutracoder/internal/branding"
)

// maxSnapshotFiles bounds the walk, so a workspace that is a whole home
// folder does not stall a run.
const maxSnapshotFiles = 50_000

// fileStamp identifies a file version cheaply.
type fileStamp struct{ mod, size int64 }

// snapshot maps workspace-relative paths to file versions. It sees every
// change, including those made by shell commands.
type snapshot struct {
	files map[string]fileStamp
	// partial is set when the workspace was too large to cover.
	partial bool
}

// takeSnapshot stamps the files under root, leaving out the folders searches
// skip (dependencies, build output, .git).
func takeSnapshot(root string) snapshot {
	s := snapshot{files: map[string]fileStamp{}}
	skip := branding.Current().Tools
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && skip.SkipDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if len(s.files) >= maxSnapshotFiles {
			s.partial = true
			return fs.SkipAll
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if rel, err := filepath.Rel(root, p); err == nil {
			s.files[filepath.ToSlash(rel)] = fileStamp{info.ModTime().UnixNano(), info.Size()}
		}
		return nil
	})
	return s
}

// changedSince lists files added, changed or deleted between old and s.
func (s snapshot) changedSince(old snapshot) []string {
	var out []string
	for p, v := range s.files {
		if o, ok := old.files[p]; !ok || o != v {
			out = append(out, p)
		}
	}
	for p := range old.files {
		if _, ok := s.files[p]; !ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}
