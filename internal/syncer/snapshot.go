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
	"strconv"
	"strings"
	"sync"
	"time"
)

var ErrSnapshotChanged = errors.New("file changed while its snapshot was being read")

type FileMetadata struct {
	Size       int64
	ModifiedNS int64
}

// Version ends in :size:unixNanoseconds. A remote ID can itself contain colons.
func (snapshot Snapshot) Metadata() (FileMetadata, bool) {
	if !snapshot.Exists {
		return FileMetadata{}, false
	}
	v := snapshot.Version
	last := strings.LastIndexByte(v, ':')
	if last <= 0 {
		return FileMetadata{}, false
	}
	prev := strings.LastIndexByte(v[:last], ':')
	if prev < 0 {
		return FileMetadata{}, false
	}
	size, err := strconv.ParseInt(v[prev+1:last], 10, 64)
	if err != nil {
		return FileMetadata{}, false
	}
	modified, err := strconv.ParseInt(v[last+1:], 10, 64)
	return FileMetadata{Size: size, ModifiedNS: modified}, err == nil
}

func ModTimeNS(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	ns := value.UnixNano()
	if !time.Unix(0, ns).Equal(value) {
		return 0
	}
	return ns
}

func LocalMetadata(path string, info os.FileInfo) Snapshot {
	id, changed := changeHint(path, info)
	return Snapshot{Exists: true, Version: fmt.Sprintf("local:%d:%d", info.Size(), ModTimeNS(info.ModTime())), FileID: id, Changed: changed}
}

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
	snapshot := LocalMetadata(fullPath, info)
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
	if !latest.Mode().IsRegular() || !SameMetadata(snapshot, LocalMetadata(fullPath, latest)) || !os.SameFile(info, latest) {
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

var hashBuffers = sync.Pool{New: func() any { return new([64 * 1024]byte) }}

func copyWithContext(ctx context.Context, destination io.Writer, source io.Reader) error {
	data := hashBuffers.Get().(*[64 * 1024]byte)
	defer hashBuffers.Put(data)
	buffer := data[:]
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
