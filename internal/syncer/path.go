package syncer

import (
	"errors"
	"path"
	"strings"
)

func NormalizeRelativePath(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", errors.New("relative path is required")
	}
	cleanPath := path.Clean(strings.ReplaceAll(value, "\\", "/"))
	if cleanPath == "" {
		cleanPath = "."
	}
	if path.IsAbs(cleanPath) || cleanPath == ".." || strings.HasPrefix(cleanPath, "../") {
		return "", errors.New("path must stay inside the sync root")
	}
	if len(cleanPath) >= 2 && cleanPath[1] == ':' {
		return "", errors.New("drive-qualified paths are not relative paths")
	}
	return cleanPath, nil
}
