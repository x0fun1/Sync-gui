package syncer

import (
	"path"
	"sort"
	"strings"
)

type ChangeKind uint8

const (
	ChangeUpsert ChangeKind = iota + 1
	ChangeDelete
	ChangeRescan
)

type Change struct {
	Path  string
	Kind  ChangeKind
	IsDir bool
}

func Coalesce(changes []Change) []Change {
	latest := make(map[string]Change, len(changes))
	for _, change := range changes {
		cleanPath := path.Clean(strings.ReplaceAll(change.Path, "\\", "/"))
		if cleanPath == "" || cleanPath == "." {
			cleanPath = "."
		}
		change.Path = cleanPath
		latest[cleanPath] = change
	}

	paths := make([]string, 0, len(latest))
	for cleanPath := range latest {
		paths = append(paths, cleanPath)
	}
	sort.Strings(paths)

	result := make([]Change, 0, len(paths))
	for _, cleanPath := range paths {
		change := latest[cleanPath]
		if hiddenByAncestor(change, latest) {
			continue
		}
		result = append(result, change)
	}
	return result
}

func hiddenByAncestor(change Change, latest map[string]Change) bool {
	if change.Path == "." {
		return false
	}
	ancestor := path.Dir(change.Path)
	for ancestor != "." && ancestor != "/" {
		if coversSubtree(latest[ancestor]) {
			return true
		}
		ancestor = path.Dir(ancestor)
	}
	return coversSubtree(latest["."])
}

func coversSubtree(change Change) bool {
	return change.IsDir && (change.Kind == ChangeDelete || change.Kind == ChangeRescan)
}
