package syncer

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

var ErrSnapshotChanged = errors.New("file changed while its snapshot was being read")

func LocalSnapshot(ctx context.Context, fullPath string, includeContent bool) (Snapshot, error) {
	return LocalSnapshotFor(ctx, fullPath, includeContent, "")
}

func LocalSnapshotFor(ctx context.Context, fullPath string, includeContent bool, reference string) (Snapshot, error) {
	info, err := os.Lstat(fullPath)
	if errors.Is(err, os.ErrNotExist) {
		return Snapshot{}, nil
	}
	if err != nil {
		return Snapshot{}, err
	}
	if !info.Mode().IsRegular() {
		return Snapshot{}, fmt.Errorf("%s is not a regular file", fullPath)
	}
	version := fmt.Sprintf("local:%d:%d", info.Size(), info.ModTime().UnixNano())
	snapshot := Snapshot{Exists: true, Version: version}
	if !includeContent {
		return snapshot, nil
	}
	file, err := os.Open(fullPath)
	if err != nil {
		return Snapshot{}, err
	}
	defer file.Close()

	algorithm, hasher := "md5:", md5.New()
	switch {
	case strings.HasPrefix(reference, "sha1:"):
		algorithm, hasher = "sha1:", sha1.New()
	case strings.HasPrefix(reference, "sha256:"):
		algorithm, hasher = "sha256:", sha256.New()
	}
	if err := copyWithContext(ctx, hasher, file); err != nil {
		return Snapshot{}, err
	}
	latest, err := os.Lstat(fullPath)
	if err != nil {
		return Snapshot{}, err
	}
	if latest.Size() != info.Size() || !latest.ModTime().Equal(info.ModTime()) || !latest.Mode().IsRegular() {
		return Snapshot{}, ErrSnapshotChanged
	}
	snapshot.ContentID = algorithm + hex.EncodeToString(hasher.Sum(nil))
	return snapshot, nil
}

func RemoteSnapshot(size int64, modTime int64, id string, hashes map[string]string) Snapshot {
	version := fmt.Sprintf("remote:%s:%d:%d", id, size, modTime)
	snapshot := Snapshot{Exists: true, Version: version}
	if len(hashes) == 0 {
		return snapshot
	}
	hashByName := make(map[string]string, 3)
	for algorithm, value := range hashes {
		name := normalizeHashName(algorithm)
		if name == "" || strings.TrimSpace(value) == "" {
			continue
		}
		hashByName[name] = strings.ToLower(strings.TrimSpace(value))
	}
	for _, algorithm := range []string{"md5", "sha1", "sha256"} {
		if value, found := hashByName[algorithm]; found {
			snapshot.ContentID = algorithm + ":" + value
			break
		}
	}
	return snapshot
}

var hashNameCleaner = strings.NewReplacer("-", "", "_", "", " ", "")

func normalizeHashName(value string) string {
	value = hashNameCleaner.Replace(strings.ToLower(strings.TrimSpace(value)))
	switch value {
	case "md5", "sha1", "sha256":
		return value
	default:
		return ""
	}
}

func copyWithContext(ctx context.Context, destination io.Writer, source io.Reader) error {
	buffer := make([]byte, 128*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		readCount, readErr := source.Read(buffer)
		if readCount > 0 {
			if _, err := destination.Write(buffer[:readCount]); err != nil {
				return err
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}
