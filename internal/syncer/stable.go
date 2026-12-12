package syncer

import (
	"context"
	"errors"
	"os"
	"time"
)

var ErrNotRegularFile = errors.New("path is not a regular file")

func WaitForStableFile(ctx context.Context, filePath string, interval time.Duration, stableObservations int) (os.FileInfo, error) {
	if interval <= 0 {
		return nil, errors.New("stability interval must be positive")
	}
	if stableObservations < 1 {
		return nil, errors.New("stable observations must be at least one")
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var previous os.FileInfo
	stableCount := 0
	for {
		current, err := os.Stat(filePath)
		if err != nil {
			return nil, err
		}
		if !current.Mode().IsRegular() {
			return nil, ErrNotRegularFile
		}
		if previous != nil && current.Size() == previous.Size() && current.ModTime().Equal(previous.ModTime()) {
			stableCount++
			if stableCount >= stableObservations {
				return current, nil
			}
		} else {
			stableCount = 0
		}
		previous = current

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}
