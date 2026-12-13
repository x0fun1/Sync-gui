package syncer

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	PartPrefix = ".rclone-sync-part-"
	PartSuffix = ".rcsync-part"
)

var oldCopy = regexp.MustCompile(`\.conflict-([a-f0-9]{8})(-(100|[1-9][0-9]|[2-9]))?(\.[^./]*)?$`)

func LegacySource(name string) (original, signature string) {
	match := oldCopy.FindStringSubmatchIndex(name)
	if match == nil {
		return "", ""
	}
	original = name[:match[0]]
	if match[8] >= 0 {
		original += name[match[8]:match[9]]
	}
	return original, name[match[2]:match[3]]
}

func IsInternalPath(name string) bool {
	base := path.Base(name)
	// Legacy conflict copies are user files. Only staging files are private.
	return strings.HasPrefix(base, PartPrefix) || strings.HasSuffix(base, PartSuffix)
}

func NormalizeRelativePath(value string) (string, error) {
	if strings.TrimSpace(value) == "" || strings.ContainsRune(value, '\x00') {
		return "", errors.New("relative path is required")
	}
	// A backslash is a filename character on macOS. Converting it there
	// would alias a different (nested) file in the queue and baseline.
	cleanPath := path.Clean(filepath.ToSlash(value))
	if cleanPath == "" {
		cleanPath = "."
	}
	if path.IsAbs(cleanPath) || cleanPath == ".." || strings.HasPrefix(cleanPath, "../") {
		return "", errors.New("path must stay inside the sync root")
	}
	if len(cleanPath) >= 3 && cleanPath[1:3] == ":/" || !filepath.IsLocal(filepath.FromSlash(cleanPath)) {
		return "", errors.New("drive-qualified paths are not relative paths")
	}
	return cleanPath, nil
}

func LocalPath(root, relative string) (string, error) {
	clean, err := NormalizeRelativePath(relative)
	if err != nil || clean == "." || clean != relative {
		return "", errors.New("同步文件路径无效")
	}
	if err := CheckRoot(root); err != nil {
		return "", err
	}
	segments := strings.Split(clean, "/")
	current := root
	for index, segment := range segments {
		current = filepath.Join(current, segment)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", err
		}
		if (index < len(segments)-1 && !info.IsDir()) || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("同步路径包含链接或非目录，已停止该文件的操作")
		}
	}
	return filepath.Join(root, filepath.FromSlash(clean)), nil
}

func CheckRoot(root string) error {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("本地同步目录不可用，已阻止传输和删除")
	}
	return nil
}
