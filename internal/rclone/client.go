package rclone

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

var ErrRemoteNotFound = errors.New("remote object not found")

type Options struct {
	Binary         string
	ConfigPath     string
	Environment    []string
	StartupTimeout time.Duration
}

type Entry struct {
	Path    string            `json:"Path"`
	Name    string            `json:"Name"`
	Size    int64             `json:"Size"`
	ModTime time.Time         `json:"ModTime"`
	IsDir   bool              `json:"IsDir"`
	Hashes  map[string]string `json:"Hashes"`
	ID      string            `json:"ID"`
}

type Client struct {
	command     *exec.Cmd
	endpoint    string
	username    string
	rcPass      string
	http        *http.Client
	processDone chan struct{}
	processErr  error
	close       sync.Once
}

func Start(ctx context.Context, options Options) (*Client, error) {
	binary := strings.TrimSpace(options.Binary)
	if binary == "" {
		binary = "rclone"
	}
	resolvedBinary, err := exec.LookPath(binary)
	if err != nil {
		return nil, fmt.Errorf("find rclone executable: %w", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("allocate local RC port: %w", err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return nil, fmt.Errorf("release local RC port: %w", err)
	}
	username, err := randomCredential()
	if err != nil {
		return nil, err
	}
	rcPass, err := randomCredential()
	if err != nil {
		return nil, err
	}
	arguments := []string{
		"rcd",
		"--rc-addr", address,
		"--rc-user", username,
		"--rc-pass", rcPass,
		"--log-level", "ERROR",
	}
	if configPath := strings.TrimSpace(options.ConfigPath); configPath != "" {
		arguments = append(arguments, "--config", configPath)
	}
	command := exec.CommandContext(ctx, resolvedBinary, arguments...)
	command.Env = mergeEnvironment(os.Environ(), options.Environment)
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		return nil, fmt.Errorf("start rclone RC process: %w", err)
	}

	client := &Client{
		command:  command,
		endpoint: "http://" + address,
		username: username,
		rcPass:   rcPass,
		http: &http.Client{
			Transport: &http.Transport{
				Proxy: nil,
			},
		},
		processDone: make(chan struct{}),
	}
	go func() {
		client.processErr = command.Wait()
		close(client.processDone)
	}()

	startupTimeout := options.StartupTimeout
	if startupTimeout <= 0 {
		startupTimeout = 10 * time.Second
	}
	startupCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := client.call(startupCtx, "core/version", map[string]any{}); err == nil {
			return client, nil
		}
		select {
		case <-startupCtx.Done():
			client.Close()
			return nil, fmt.Errorf("rclone RC process did not become ready: %w", startupCtx.Err())
		case <-client.processDone:
			return nil, fmt.Errorf("rclone RC process exited during startup: %v", client.processErr)
		case <-ticker.C:
		}
	}
}

func (client *Client) Close() error {
	var closeErr error
	client.close.Do(func() {
		if client.command == nil || client.command.Process == nil {
			return
		}
		if err := client.command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			closeErr = err
		}
		select {
		case <-client.processDone:
		case <-time.After(3 * time.Second):
			if closeErr == nil {
				closeErr = errors.New("timed out waiting for rclone RC process to exit")
			}
		}
	})
	return closeErr
}

func (client *Client) List(ctx context.Context, filesystem string, recursive bool, visit func(Entry) error) error {
	if visit == nil {
		return errors.New("list visitor is required")
	}
	parameters := map[string]any{
		"fs":     filesystem,
		"remote": "",
		"opt": map[string]any{
			"recurse":  recursive,
			"showHash": true,
		},
	}
	response, err := client.request(ctx, "operations/list", parameters)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return decodeRCError(response)
	}
	decoder := json.NewDecoder(response.Body)
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') {
		return errors.New("invalid Rclone list response")
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return err
		}
		key, ok := keyToken.(string)
		if !ok {
			return errors.New("invalid Rclone list response key")
		}
		if key != "list" {
			var ignored json.RawMessage
			if err := decoder.Decode(&ignored); err != nil {
				return err
			}
			continue
		}
		arrayToken, err := decoder.Token()
		if err != nil {
			return err
		}
		if arrayToken != json.Delim('[') {
			return errors.New("invalid Rclone list array")
		}
		for decoder.More() {
			var entry Entry
			if err := decoder.Decode(&entry); err != nil {
				return err
			}
			if err := visit(entry); err != nil {
				return err
			}
		}
		if _, err := decoder.Token(); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

func (client *Client) Stat(ctx context.Context, filesystem, relativePath string) (Entry, error) {
	response, err := client.request(ctx, "operations/stat", map[string]any{
		"fs":     filesystem,
		"remote": relativePath,
		"opt": map[string]any{
			"showHash": true,
		},
	})
	if err != nil {
		return Entry{}, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Entry{}, decodeRCError(response)
	}
	var result struct {
		Item Entry `json:"item"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return Entry{}, err
	}
	if result.Item.Path == "" && result.Item.Name == "" && result.Item.ID == "" && result.Item.ModTime.IsZero() {
		return Entry{}, ErrRemoteNotFound
	}
	return result.Item, nil
}

func (client *Client) CopyFile(ctx context.Context, sourceFS, sourcePath, destinationFS, destinationPath string) error {
	response, err := client.request(ctx, "operations/copyfile", map[string]any{
		"srcFs":     sourceFS,
		"srcRemote": sourcePath,
		"dstFs":     destinationFS,
		"dstRemote": destinationPath,
	})
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return decodeRCError(response)
	}
	return nil
}

func (client *Client) DeleteFile(ctx context.Context, filesystem, relativePath string) error {
	response, err := client.request(ctx, "operations/deletefile", map[string]any{
		"fs":     filesystem,
		"remote": relativePath,
	})
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return decodeRCError(response)
	}
	return nil
}

func (client *Client) Mkdir(ctx context.Context, filesystem, relativePath string) error {
	response, err := client.request(ctx, "operations/mkdir", map[string]any{
		"fs":     filesystem,
		"remote": relativePath,
	})
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return decodeRCError(response)
	}
	return nil
}

func (client *Client) call(ctx context.Context, method string, parameters any) (json.RawMessage, error) {
	response, err := client.request(ctx, method, parameters)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, decodeRCError(response)
	}
	return body, nil
}

func (client *Client) request(ctx context.Context, method string, parameters any) (*http.Response, error) {
	encoded, err := json.Marshal(parameters)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, client.endpoint+"/"+method, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.SetBasicAuth(client.username, client.rcPass)
	return client.http.Do(request)
}

func decodeRCError(response *http.Response) error {
	defer response.Body.Close()
	var result struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result); err != nil {
		return fmt.Errorf("rclone RC returned HTTP %d", response.StatusCode)
	}
	message := strings.TrimSpace(result.Error)
	if isNotFoundMessage(message) {
		return fmt.Errorf("%w: %s", ErrRemoteNotFound, message)
	}
	if message == "" {
		return fmt.Errorf("rclone RC returned HTTP %d", response.StatusCode)
	}
	return fmt.Errorf("rclone RC: %s", message)
}

func isNotFoundMessage(message string) bool {
	message = strings.ToLower(message)
	return strings.Contains(message, "object not found") ||
		strings.Contains(message, "file not found") ||
		strings.Contains(message, "directory not found") ||
		strings.Contains(message, "doesn't exist") ||
		strings.Contains(message, "does not exist")
}

func randomCredential() (string, error) {
	var data [24]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data[:]), nil
}

func mergeEnvironment(base, additions []string) []string {
	values := make(map[string]string, len(base)+len(additions))
	keyNames := make(map[string]string, len(base)+len(additions))
	for _, item := range append(append([]string(nil), base...), additions...) {
		separator := strings.IndexByte(item, '=')
		if separator <= 0 {
			continue
		}
		key := item[:separator]
		canonical := strings.ToUpper(key)
		values[canonical] = item[separator+1:]
		keyNames[canonical] = key
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	merged := make([]string, 0, len(keys))
	for _, key := range keys {
		merged = append(merged, keyNames[key]+"="+values[key])
	}
	return merged
}
