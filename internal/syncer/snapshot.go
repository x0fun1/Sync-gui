package syncer

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

var ErrSnapshotChanged = errors.New("file changed while its snapshot was being read")

func LocalSnapshot(ctx context.Context, fullPath string, includeContent bool) (Snapshot, error) {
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

	md5Hash := md5.New()
	if err := copyWithContext(ctx, md5Hash, file); err != nil {
		return Snapshot{}, err
	}
	latest, err := os.Lstat(fullPath)
	if err != nil {
		return Snapshot{}, err
	}
	if latest.Size() != info.Size() || !latest.ModTime().Equal(info.ModTime()) || !latest.Mode().IsRegular() {
		return Snapshot{}, ErrSnapshotChanged
	}
	snapshot.ContentID = "md5:" + hex.EncodeToString(md5Hash.Sum(nil))
	return snapshot, nil
}

func RemoteSnapshot(size int64, modTime int64, id string, hashes map[string]string) Snapshot {
	parts := make([]string, 0, len(hashes))
	hashByName := make(map[string]string, len(hashes))
	for algorithm, value := range hashes {
		name := normalizeHashName(algorithm)
		if name == "" || strings.TrimSpace(value) == "" {
			continue
		}
		hashByName[name] = strings.ToLower(strings.TrimSpace(value))
	}
	for algorithm, value := range hashByName {
		parts = append(parts, algorithm+":"+value)
	}
	sort.Strings(parts)
	version := fmt.Sprintf("remote:%s:%d:%d:%s", id, size, modTime, strings.Join(parts, ","))
	snapshot := Snapshot{Exists: true, Version: version}
	for _, algorithm := range []string{"md5", "sha1", "sha256"} {
		if value, found := hashByName[algorithm]; found {
			snapshot.ContentID = algorithm + ":" + value
			break
		}
	}
	return snapshot
}

func normalizeHashName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.NewReplacer("-", "", "_", "", " ", "").Replace(value)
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
