package rclone

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const DownloadVersion = "v1.76.1"

var distributionSHA256 = map[string]string{
	"windows-amd64": "dd427474e0cdb8bf1461c742340c893f153ec7bede92e5c1c80659248ec1dfa8",
	"windows-arm64": "66b5f01604aa913284689a6b0c1111523c4d8317d47650232cf995a9fe50f805",
	"osx-amd64":     "e87e6578a46f1f4fc6c47f06cc998b738c6ef4499ead8409f1a85fef63386213",
	"osx-arm64":     "f8a11796fca19cf93e8f2ea9975c63ce976b48975af3f3ccf734441479eac292",
	"linux-amd64":   "76e009a1d5d9325eeec3f9e0f6140c48f7b06a8cc66cec4d8ce8f1024ffa6c31",
	"linux-arm64":   "3eef4b7ed3f71f9d8c37ab63939caafb35f61441819bb91c53b4ce5c1181c698",
}

func executableName() string {
	if runtime.GOOS == "windows" {
		return "rclone.exe"
	}
	return "rclone"
}

func ManagedPath(root string) string {
	return filepath.Join(root, "bin", DownloadVersion, executableName())
}

func Install(ctx context.Context, root string, transport *http.Transport, progress func(int)) (string, error) {
	platform := runtime.GOOS
	if platform == "darwin" {
		platform = "osx"
	}
	target := platform + "-" + runtime.GOARCH
	digest, ok := distributionSHA256[target]
	if !ok {
		return "", errors.New("当前平台请从 Rclone 官网下载程序")
	}
	name := "rclone-" + DownloadVersion + "-" + target
	dest := ManagedPath(root)
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return "", err
	}
	downloadCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(downloadCtx, http.MethodGet, "https://downloads.rclone.org/"+DownloadVersion+"/"+name+".zip", nil)
	if err != nil {
		return "", err
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		return "", errors.New("无法连接 Rclone 下载站，请检查网络和代理")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载 Rclone 失败 (HTTP %d)", response.StatusCode)
	}
	if err := installArchive(response.Body, response.ContentLength, name+"/"+executableName(), digest, dest, progress); err != nil {
		return "", err
	}
	return dest, nil
}

func installArchive(reader io.Reader, size int64, entryName, expected, dest string, progress func(int)) error {
	const maxArchive = 128 << 20
	const maxExecutable = 512 << 20
	if size > maxArchive {
		return errors.New("下载包超过大小限制")
	}
	archive, err := os.CreateTemp(filepath.Dir(dest), ".download-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	hash := sha256.New()
	writer := io.MultiWriter(archive, hash)
	if progress != nil && size > 0 {
		writer = io.MultiWriter(writer, &downloadProgress{size: size, notify: progress})
	}
	received, err := io.Copy(writer, io.LimitReader(reader, maxArchive+1))
	if err != nil || received > maxArchive || (size >= 0 && size != received) {
		return errors.New("下载的 Rclone 安装包不完整，请重试")
	}
	if hex.EncodeToString(hash.Sum(nil)) != expected {
		return errors.New("SHA-256 校验失败，已放弃安装")
	}
	bundle, err := zip.NewReader(archive, received)
	if err != nil {
		return err
	}
	for _, member := range bundle.File {
		if member.Name != entryName || !member.Mode().IsRegular() || member.UncompressedSize64 > maxExecutable || member.UncompressedSize64 == 0 {
			continue
		}
		input, err := member.Open()
		if err != nil {
			return err
		}
		defer input.Close()
		binary, err := os.CreateTemp(filepath.Dir(dest), ".install-*")
		if err != nil {
			return err
		}
		defer os.Remove(binary.Name())
		count, copyErr := io.Copy(binary, io.LimitReader(input, maxExecutable+1))
		closeErr := binary.Close()
		if copyErr != nil || closeErr != nil || uint64(count) != member.UncompressedSize64 {
			return errors.New("无法完整解压 Rclone 程序")
		}
		if err := os.Chmod(binary.Name(), 0700); err != nil {
			return err
		}
		return os.Rename(binary.Name(), dest)
	}
	return errors.New("安装包中没有匹配的 Rclone 程序")
}

type downloadProgress struct {
	size, received int64
	last           int
	notify         func(int)
}

func (progress *downloadProgress) Write(data []byte) (int, error) {
	progress.received += int64(len(data))
	percent := int(100 * progress.received / progress.size)
	if percent > progress.last && percent <= 100 {
		progress.last = percent
		progress.notify(percent)
	}
	return len(data), nil
}

func FindBinary(root, configured string) string {
	if configured != "" {
		return configured
	}
	locations := []string{ManagedPath(root)}
	switch runtime.GOOS {
	case "windows":
		if appData := os.Getenv("LOCALAPPDATA"); appData != "" {
			locations = append(locations, filepath.Join(appData, "Microsoft", "WinGet", "Links", executableName()))
		}
	case "darwin":
		locations = append(locations, "/opt/homebrew/bin/rclone", "/usr/local/bin/rclone")
	}
	for _, location := range locations {
		if info, err := os.Stat(location); err == nil && info.Mode().IsRegular() {
			return location
		}
	}
	return ""
}

func ValidBinary(location string) bool {
	return filepath.IsAbs(location) && strings.EqualFold(filepath.Base(location), executableName())
}
