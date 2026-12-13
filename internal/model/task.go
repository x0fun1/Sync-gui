package model

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Task struct {
	Draft                bool      `json:"draft"`
	ConfigPath           string    `json:"configPath,omitempty"`
	Provider             string    `json:"provider,omitempty"`
	LocalRemote          string    `json:"localRemote,omitempty"`
	LocalDirectoryID     string    `json:"localDirectoryID,omitempty"`
	RemoteDirectoryID    string    `json:"remoteDirectoryID,omitempty"`
	ID                   string    `json:"id"`
	Name                 string    `json:"name"`
	LocalRoot            string    `json:"localRoot"`
	RemoteRoot           string    `json:"remoteRoot"`
	RemotePollSeconds    int       `json:"remotePollSeconds"`
	Enabled              bool      `json:"enabled"`
	CreatedAt            time.Time `json:"createdAt"`
	LastSuccessfulSyncAt time.Time `json:"lastSuccessfulSyncAt,omitempty"`
	LastError            string    `json:"lastError,omitempty"`
}

func NewTask(name, localRoot, remoteRoot string) (Task, error) {
	return newTask(name, localRoot, remoteRoot, false)
}

func NewDraft(name, localRoot string) (Task, error) {
	return newTask(name, localRoot, "", true)
}

func newTask(name, localRoot, remoteRoot string, draft bool) (Task, error) {
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return Task{}, err
	}
	if strings.TrimSpace(localRoot) == "" {
		return Task{}, errors.New("请选择本地文件夹")
	}
	absLocalRoot, err := filepath.Abs(strings.TrimSpace(localRoot))
	if err != nil {
		return Task{}, err
	}
	localInfo, err := os.Stat(absLocalRoot)
	if err != nil {
		return Task{}, err
	}
	if !localInfo.IsDir() {
		return Task{}, errors.New("local root must be a directory")
	}
	absLocalRoot, err = filepath.EvalSymlinks(absLocalRoot)
	if err != nil {
		return Task{}, err
	}
	task := Task{
		ID:                hex.EncodeToString(idBytes[:]),
		Name:              strings.TrimSpace(name),
		LocalRoot:         filepath.Clean(absLocalRoot),
		RemoteRoot:        strings.TrimSpace(remoteRoot),
		RemotePollSeconds: 15,
		Enabled:           !draft,
		Draft:             draft,
		CreatedAt:         time.Now().UTC(),
	}
	if err := task.Validate(); err != nil {
		return Task{}, err
	}
	if !draft {
		if err := task.BindDirectories(); err != nil {
			return Task{}, err
		}
	}
	return task, nil
}

func (task Task) Validate() error {
	if strings.TrimSpace(task.ID) == "" {
		return errors.New("task ID is required")
	}
	if strings.TrimSpace(task.Name) == "" {
		return errors.New("task name is required")
	}
	if task.Draft && task.Enabled {
		return errors.New("草稿需要先选择存储连接")
	}
	if !task.Draft && strings.TrimSpace(task.RemoteRoot) == "" {
		return errors.New("remote path is required")
	}
	if !filepath.IsAbs(task.LocalRoot) {
		return errors.New("local root must be an absolute path")
	}
	if task.RemotePollSeconds < 5 || task.RemotePollSeconds > 3600 {
		return fmt.Errorf("remote poll interval must be between 5 and 3600 seconds")
	}
	return nil
}
