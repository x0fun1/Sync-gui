package rclone

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/rclone/rclone/lib/encoder"
	"rclone-gui/internal/syncer"
)

// LocalFilesystem translates a native absolute root, excluding its drive or UNC
// volume. A configured cloud root (remote:folder) is already an Rclone spec.
func LocalFilesystem(root string) (string, error) {
	volume := filepath.VolumeName(root)
	rest := filepath.ToSlash(root[len(volume):])
	encoded := encoder.OS.ToStandardPath(rest)
	if encoder.OS.FromStandardPath(encoded) != rest {
		return "", fmt.Errorf("本地目录 %q 无法转换，%w", root, syncer.ErrPathEncoding)
	}
	return filepath.ToSlash(volume) + encoded, nil
}

func NativeRoot(root string) (string, error) {
	root = strings.TrimPrefix(root, "//?/")
	if strings.HasPrefix(root, "UNC/") {
		root = "//" + strings.TrimPrefix(root, "UNC/")
	}
	volume := filepath.VolumeName(root)
	rest := filepath.ToSlash(root[len(volume):])
	native := encoder.OS.FromStandardPath(rest)
	if encoder.OS.ToStandardPath(native) != rest {
		return "", syncer.ErrPathEncoding
	}
	return filepath.FromSlash(volume + native), nil
}

func (client *Client) resolve(fs, name string) (filesystem, remote string, err error) {
	if filepath.IsAbs(fs) {
		fs, err = LocalFilesystem(fs)
		if err != nil {
			return "", "", err
		}
	}
	remote, err = syncer.RclonePath(name)
	if err != nil {
		return "", "", fmt.Errorf("%q，%w", name, err)
	}
	// Task roots already use Rclone encoding. Never convert them a second
	// time or clean an ambiguous path into a different task's directory.
	connection, dir, found := strings.Cut(fs, ":")
	if !found || client.pikpak[connection+":"] == nil {
		return fs, remote, nil
	}
	dir = strings.Trim(dir, "/")
	if dir != "" {
		if _, err := syncer.NativePath(dir); err != nil {
			return "", "", err
		}
		if remote == "" {
			remote = dir
		} else {
			remote = dir + "/" + remote
		}
	}
	return connection + ":", remote, nil
}

func nativeEntry(item *Entry) error {
	if item.Path == "" {
		return nil
	}
	local, err := syncer.NativePath(item.Path)
	if err != nil {
		return fmt.Errorf("云端路径 %q 无法转换，%w", item.Path, err)
	}
	item.Path = local
	item.Name = path.Base(local)
	return nil
}
