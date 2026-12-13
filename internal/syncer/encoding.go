package syncer

import (
	"errors"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/rclone/rclone/lib/encoder"
)

// Paths in the watcher, queue and baselines are native names with '/' separators.
// Only Rclone's API uses Standard encoding. A lossy conversion could make a
// different object look like the target of an overwrite or deletion.
var ErrPathEncoding = errors.New("文件名无法在本机与 Rclone 之间无损转换，请检查特殊字符或重命名")

func RclonePath(native string) (string, error) {
	return convertPath(native, encoder.OS, true)
}

func NativePath(standard string) (string, error) {
	return convertPath(standard, encoder.OS, false)
}

func convertPath(value string, enc encoder.MultiEncoder, toStandard bool) (string, error) {
	if value == "" {
		return "", nil // Root directory request.
	}
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) || !validRelative(value) {
		return "", ErrPathEncoding
	}
	// The common case needs no allocation, even in large recursive listings.
	if !strings.ContainsFunc(value, needsEncoding) && !strings.HasSuffix(value, ".") && !strings.HasSuffix(value, " ") && !strings.Contains(value, "./") && !strings.Contains(value, " /") {
		return value, nil
	}
	convert, reverse := enc.ToStandardPath, enc.FromStandardPath
	if !toStandard {
		convert, reverse = reverse, convert
	}
	result := convert(value)
	if !utf8.ValidString(result) || !validRelative(result) || reverse(result) != value {
		return "", ErrPathEncoding
	}
	return result, nil
}

func validRelative(s string) bool {
	return s != "." && s != ".." && !strings.HasPrefix(s, "../") && !path.IsAbs(s) && path.Clean(s) == s
}

func needsEncoding(r rune) bool {
	// Includes Rclone's control pictures, quote rune and fullwidth forms.
	switch r {
	case encoder.QuoteRune, '\\', ':', '*', '?', '"', '<', '>', '|':
		return true
	}
	return r < 32 || r == 127 || r >= '␀' && r <= '␡' || r >= '！' && r <= '～'
}
