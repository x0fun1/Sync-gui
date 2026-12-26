package rclone

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rclone/rclone/lib/encoder"
	"rclone-gui/internal/syncer"
)

var ErrRemoteNotFound = errors.New("remote object not found")

type Options struct {
	Binary         string
	ConfigPath     string
	Remotes        []RemoteInfo
	Environment    []string
	StartupTimeout time.Duration
	Transfers      int
	Checkers       int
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
	hashes      sync.Map
	pikpak      map[string]*pikPakSession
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
		"--rc-addr", "127.0.0.1:0", "--rc-no-auth=false",
		"--use-json-log", "--log-level", "NOTICE",
		"--partial-suffix", syncer.PartSuffix,
		"--local-encoding", encoder.OS.String(),
	}
	if options.Transfers > 0 {
		arguments = append(arguments, "--transfers", strconv.Itoa(options.Transfers))
	}
	if options.Checkers > 0 {
		arguments = append(arguments, "--checkers", strconv.Itoa(options.Checkers))
	}
	options.Binary = resolvedBinary
	command := options.command(ctx, arguments...)
	command.Env = append(command.Env, "RCLONE_RC_USER="+username, "RCLONE_RC_PASS="+rcPass)
	startup := &startupLog{ready: make(chan string, 1)}
	command.Stdout = io.Discard
	command.Stderr = startup
	if err := command.Start(); err != nil {
		return nil, fmt.Errorf("start rclone RC process: %w", err)
	}

	client := &Client{
		command:  command,
		pikpak:   pikPakSessions(options.Remotes),
		username: username,
		rcPass:   rcPass,
		http: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				Proxy:           nil,
				IdleConnTimeout: 90 * time.Second,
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
	select {
	case client.endpoint = <-startup.ready:
	case <-startupCtx.Done():
		client.Close()
		return nil, fmt.Errorf("启动 Rclone 超时，请检查配置文件或解锁密码 (%w)", startupCtx.Err())
	case <-client.processDone:
		return nil, errors.New("无法启动 Rclone，请检查程序版本、配置文件或解锁密码")
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := client.call(startupCtx, "config/listremotes", map[string]any{}); err == nil {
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

var prepareProcess = func(*exec.Cmd) {}

func (options Options) command(ctx context.Context, arguments ...string) *exec.Cmd {
	if options.ConfigPath != "" {
		arguments = append(arguments, "--config", options.ConfigPath)
	}
	command := exec.CommandContext(ctx, options.Binary, arguments...)
	prepareProcess(command)
	for _, item := range mergeEnvironment(os.Environ(), options.Environment) {
		key, _, _ := strings.Cut(item, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "RCLONE_RC_") || key == "RCLONE_RC" || key == "RCLONE_LOG_FILE" || key == "RCLONE_LOG_SYSTEMD" || key == "RCLONE_SYSLOG" {
			continue
		}
		command.Env = append(command.Env, item)
	}
	command.Env = append(command.Env, "RCLONE_ASK_PASSWORD=false")
	return command
}

var logAddress = regexp.MustCompile(`^Serving remote control on (http://127\.0\.0\.1:[0-9]{1,5})/?$`)

type startupLog struct {
	ready chan string
	data  []byte
	done  bool
}

func (output *startupLog) Write(chunk []byte) (int, error) {
	if !output.done {
		output.data = append(output.data, chunk...)
		for {
			line, tail, found := bytes.Cut(output.data, []byte("\n"))
			if !found {
				break
			}
			output.data = tail
			var entry struct {
				Msg string `json:"msg"`
			}
			if json.Unmarshal(line, &entry) != nil {
				continue
			}
			if match := logAddress.FindStringSubmatch(entry.Msg); match != nil {
				output.ready <- match[1]
				output.done = true
				output.data = nil
				break
			}
		}
		if len(output.data) > 65536 {
			output.data = nil
		}
	}
	return len(chunk), nil
}

func (client *Client) Done() <-chan struct{} { return client.processDone }

func (client *Client) Close() error {
	var closeErr error
	client.close.Do(func() {
		if client.http != nil {
			client.http.CloseIdleConnections()
		}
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
	listOptions := map[string]any{"recurse": recursive, "noMimeType": true}
	root, prefix, err := client.location(ctx, filesystem, "")
	if err != nil {
		return err
	}
	if _, known := client.hashes.Load(root); !known && recursive && client.command != nil {
		if _, err := client.fsInfo(ctx, root); err != nil {
			return err
		}
	}
	client.setHashes(root, listOptions, true)
	parameters := map[string]any{"fs": root, "remote": prefix, "opt": listOptions}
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
	foundList := false
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return err
		}
		key, ok := keyToken.(string)
		if !ok {
			return errors.New("invalid Rclone list response key")
		}
		if key == "error" {
			return errors.New("云端列表返回错误，已取消本次比对")
		}
		if key != "list" {
			var ignored json.RawMessage
			if err := decoder.Decode(&ignored); err != nil {
				return err
			}
			continue
		}
		if foundList {
			return errors.New("duplicate Rclone list")
		}
		foundList = true
		arrayToken, err := decoder.Token()
		if err != nil {
			return err
		}
		if arrayToken != json.Delim('[') {
			return errors.New("invalid Rclone list array")
		}
		for decoder.More() {
			entry, err := readEntry(decoder)
			if err != nil {
				return err
			}
			if entry == nil || entry.Path == "" {
				return errors.New("云端列表中有无效的文件记录")
			}
			if prefix != "" {
				var ok bool
				entry.Path, ok = strings.CutPrefix(entry.Path, prefix+"/")
				if !ok || entry.Path == "" {
					return errors.New("云端列表返回了任务目录以外的路径，已取消本次比对")
				}
			}
			if err := nativeEntry(entry); err != nil {
				return err
			}
			if err := visit(*entry); err != nil {
				return err
			}
		}
		if _, err := decoder.Token(); err != nil {
			return err
		}
	}
	if _, err = decoder.Token(); err != nil {
		return err
	}
	if !foundList {
		return errors.New("missing Rclone list")
	}
	if _, err = decoder.Token(); err != io.EOF {
		return errors.New("invalid trailing Rclone list data")
	}
	return nil
}

func (client *Client) setHashes(filesystem string, options map[string]any, listing bool) {
	value, known := client.hashes.Load(filesystem)
	if !known {
		if !listing {
			options["showHash"] = true
		}
		return
	}
	hash := value.(hashSupport)
	if hash.algorithm != "" && (!listing || hash.fast) {
		options["showHash"] = true
		options["hashTypes"] = []string{hash.algorithm}
	}
}

func readEntry(decoder *json.Decoder) (*Entry, error) {
	type fields Entry
	var wire *struct {
		fields
		Modified string `json:"ModTime"`
		Length   *int64 `json:"Size"`
	}
	if err := decoder.Decode(&wire); err != nil || wire == nil {
		return nil, err
	}
	entry := Entry(wire.fields)
	if wire.Length == nil && !entry.IsDir {
		return nil, errors.New("云端文件记录缺少大小")
	}
	if wire.Length != nil {
		entry.Size = *wire.Length
	}
	if wire.Modified != "" {
		when, err := time.Parse(time.RFC3339Nano, wire.Modified)
		if err != nil {
			return nil, errors.New("云端文件修改时间无效")
		}
		entry.ModTime = when
	}
	return &entry, nil
}

func (client *Client) Stat(ctx context.Context, filesystem, relativePath string) (Entry, error) {
	options := map[string]any{"noMimeType": true}
	root, key, err := client.location(ctx, filesystem, relativePath)
	if err != nil {
		return Entry{}, err
	}
	if relativePath != "" {
		client.setHashes(root, options, false)
	}
	response, err := client.request(ctx, "operations/stat", map[string]any{
		"fs":     root,
		"remote": key,
		"opt":    options,
	})
	if err != nil {
		return Entry{}, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Entry{}, decodeRCError(response)
	}
	decoder := json.NewDecoder(response.Body)
	invalid := errors.New("无效的 Rclone 文件状态，已停止操作")
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return Entry{}, invalid
	}
	if key, err := decoder.Token(); err != nil || key != "item" {
		return Entry{}, invalid
	}
	item, err := readEntry(decoder)
	if err != nil {
		return Entry{}, err
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return Entry{}, invalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Entry{}, invalid
	}
	if item == nil {
		return Entry{}, ErrRemoteNotFound
	}
	if item.Path != key || (relativePath == "" && !item.IsDir) {
		return Entry{}, invalid
	}
	// The full wire path matched exactly. Expose only the caller's native,
	// task-relative name, even when several tasks share the same backend.
	item.Path = relativePath
	item.Name = filepath.Base(relativePath)
	if relativePath == "" {
		item.Name = ""
	}
	return *item, nil
}

func (client *Client) CopyFile(ctx context.Context, sourceFS, sourcePath, destinationFS, destinationPath string) error {
	return client.copy(ctx, sourceFS, sourcePath, destinationFS, destinationPath, false)
}

func (client *Client) HashFile(ctx context.Context, filesystem, relativePath, reference string) (string, error) {
	algorithm, _, _ := strings.Cut(reference, ":")
	size := map[string]int{"md5": 16, "sha1": 20, "sha256": 32}[algorithm]
	if size == 0 {
		return "", errors.New("不支持此文件校验算法")
	}
	root, key, err := client.location(ctx, filesystem, relativePath)
	if err != nil {
		return "", err
	}
	data, err := client.call(ctx, "operations/hashsumfile", map[string]any{
		"fs": root, "remote": key, "hashType": algorithm, "download": true,
	})
	if err != nil {
		return "", err
	}
	var result struct{ Hash string }
	if err := json.Unmarshal(data, &result); err != nil {
		return "", err
	}
	value, err := hex.DecodeString(result.Hash)
	if err != nil || len(value) != size {
		return "", errors.New("无法校验远端文件内容")
	}
	return algorithm + ":" + strings.ToLower(result.Hash), nil
}

func (client *Client) CreateFile(ctx context.Context, sourceFS, sourcePath, destinationFS, destinationPath string) error {
	return client.copy(ctx, sourceFS, sourcePath, destinationFS, destinationPath, true)
}

func (client *Client) CopyNew(ctx context.Context, sourceFS, sourcePath, destinationFS, destinationPath string) error {
	if _, err := client.Stat(ctx, destinationFS, destinationPath); !errors.Is(err, ErrRemoteNotFound) {
		if err == nil {
			return errors.New("目标文件已存在，请更换名称")
		}
		return err
	}
	return client.CreateFile(ctx, sourceFS, sourcePath, destinationFS, destinationPath)
}

func (client *Client) copy(ctx context.Context, sourceFS, sourcePath, destinationFS, destinationPath string, immutable bool) error {
	src, srcKey, err := client.location(ctx, sourceFS, sourcePath)
	if err != nil {
		return err
	}
	dst, dstKey, err := client.location(ctx, destinationFS, destinationPath)
	if err != nil {
		return err
	}
	parameters := map[string]any{
		"srcFs":     src,
		"srcRemote": srcKey,
		"dstFs":     dst,
		"dstRemote": dstKey,
	}
	flags := map[string]any{"IgnoreTimes": true, "IgnoreExisting": false}
	if immutable {
		flags["Immutable"] = true
	}
	parameters["_config"] = flags
	response, err := client.request(ctx, "operations/copyfile", parameters)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		err := decodeRCError(response)
		if errors.Is(err, ErrRemoteNotFound) {
			if filepath.IsAbs(sourceFS) {
				return fmt.Errorf("未找到本地源文件 %q，请检查文件名或文件是否已移动", sourcePath)
			}
			return fmt.Errorf("未找到云端源文件 %q，请检查文件名或文件是否已移动", sourcePath)
		}
		return err
	}
	return nil
}

func (client *Client) DeleteFile(ctx context.Context, filesystem, relativePath string) error {
	root, key, err := client.location(ctx, filesystem, relativePath)
	if err != nil {
		return err
	}
	response, err := client.request(ctx, "operations/deletefile", map[string]any{
		"fs":     root,
		"remote": key,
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
	root, key, err := client.location(ctx, filesystem, relativePath)
	if err != nil {
		return err
	}
	response, err := client.request(ctx, "operations/mkdir", map[string]any{
		"fs":     root,
		"remote": key,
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
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if method == "config/create" || method == "config/update" {
			var result struct{ Error string }
			_ = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result)
			return nil, errors.New(authIssue(result.Error))
		}
		return nil, decodeRCError(response)
	}
	return io.ReadAll(io.LimitReader(response.Body, 4<<20))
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
	message := strings.ToLower(strings.TrimSpace(result.Error))
	switch {
	case message == "object not found" || message == "file not found":
		return ErrRemoteNotFound
	case strings.Contains(message, "directory not found") || strings.Contains(message, "bucket not found"):
		return errors.New("远端目录或存储桶不存在，请检查路径")
	case strings.Contains(message, "proxy") || strings.Contains(message, "socks"):
		return errors.New("代理连接失败，请检查网络设置")
	case strings.Contains(message, "timeout") || strings.Contains(message, "deadline exceeded") || strings.Contains(message, "connection") || strings.Contains(message, "dial tcp"):
		return errors.New("远端连接失败，请检查网络或代理")
	case strings.Contains(message, "too many requests") || strings.Contains(message, "rate limit") || strings.Contains(message, "too_many_requests") || strings.Contains(message, "http 429"):
		return errors.New("远端请求过于频繁，请稍后再试")
	case strings.Contains(message, "captcha_invalid") || strings.Contains(message, "captcha_required") || strings.Contains(message, "verification_required"):
		return errors.New("远端要求安全验证，请在服务商官网或客户端完成验证")
	case strings.Contains(message, "invalid_grant"):
		return errors.New("远端拒绝刷新登录凭据，若持续失败请在管理连接中重新授权")
	case strings.Contains(message, "unauthorized") || strings.Contains(message, "unauthenticated") || strings.Contains(message, "401") || strings.Contains(message, "oauth") || strings.Contains(message, "token"):
		return errors.New("远端认证失败，请检查授权或重新连接")
	case strings.Contains(message, "permission") || strings.Contains(message, "access denied") || strings.Contains(message, "403"):
		return errors.New("访问被拒绝，请检查存储权限")
	default:
		return fmt.Errorf("存储操作失败 (HTTP %d)，请检查存储配置和路径", response.StatusCode)
	}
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
