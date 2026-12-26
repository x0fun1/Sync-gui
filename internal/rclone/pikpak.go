package rclone

import (
	"context"
	"errors"
	"time"
)

// Rclone caches a backend per fs string. Each PikPak backend owns its own
// token source, so use "connection:" for every folder on that connection.
type pikPakSession struct {
	gate  chan struct{}
	info  FSInfo
	err   error
	until time.Time
}

func pikPakSessions(remotes []RemoteInfo) map[string]*pikPakSession {
	sessions := make(map[string]*pikPakSession)
	for _, remote := range remotes {
		if remote.Type == "pikpak" {
			sessions[remote.Name+":"] = &pikPakSession{gate: make(chan struct{}, 1)}
		}
	}
	return sessions
}

// Two simultaneous cache misses can construct two backends even with the
// same fs string. Prime it once via RC before allowing concurrent operations.
// Recheck on demand before Rclone's default five-minute idle expiry. This
// only asks for backend capabilities, never a directory listing.
func (s *pikPakSession) prepare(ctx context.Context, client *Client, root string) (FSInfo, error) {
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return FSInfo{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return FSInfo{}, err
	}
	if time.Now().Before(s.until) {
		return s.info, s.err
	}
	info, err := client.fsInfo(ctx, root)
	if err != nil {
		// A missing backend is never evidence that a specific file is gone.
		if errors.Is(err, ErrRemoteNotFound) {
			err = errors.New("无法初始化 PikPak 连接，已停止本次核对")
		}
		// A failing login must not trigger one refresh per waiting worker.
		// A paused task's cancellation, however, belongs only to that task.
		if ctx.Err() == nil {
			s.info, s.err = FSInfo{}, err
			s.until = time.Now().Add(3 * time.Second)
		}
		return FSInfo{}, err
	}
	s.info, s.err = info, nil
	s.until = time.Now().Add(4 * time.Minute)
	return info, nil
}

func (client *Client) location(ctx context.Context, fs, name string) (string, string, error) {
	root, key, err := client.resolve(fs, name)
	if err != nil {
		return "", "", err
	}
	if session := client.pikpak[root]; session != nil {
		if _, err := session.prepare(ctx, client, root); err != nil {
			return "", "", err
		}
	}
	return root, key, nil
}
