package desktop

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
	"rclone-gui/internal/config"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/syncer"
)

func testService(t *testing.T) (*Service, string) {
	t.Helper()
	binary, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("Rclone unavailable")
	}
	root := t.TempDir()
	service, err := Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	settings := config.DefaultSettings()
	settings.BinaryPath = binary
	settings.ConfigPath = filepath.Join(root, "test.conf")
	settings.Proxy = config.ProxySetting{Mode: config.ProxyModeCustom, URL: "http://127.0.0.1:9"}
	if err := service.SaveSettings(settings, config.Login{}); err != nil {
		t.Fatal(err)
	}
	if info := service.Status().Rclone; info.Version == "" || info.Issue != "" {
		t.Fatalf("unexpected installation: %#v", info)
	}
	return service, root
}

func addAlias(t *testing.T, service *Service, directory string) {
	t.Helper()
	step, err := service.BeginAuth("qa-target", "alias", false)
	if err != nil {
		t.Fatal(err)
	}
	if step.Question == nil || step.Question.Name != "remote" {
		t.Fatalf("unexpected prompt %#v", step)
	}
	step, err = service.AnswerAuth(filepath.ToSlash(directory))
	for count := 0; err == nil && !step.Done && count < 10; count++ {
		if step.Question == nil || step.Issue != "" {
			t.Fatalf("unexpected question %#v", step)
		}
		step, err = service.AnswerAuth(step.Question.DefaultStr)
	}
	if err != nil || !step.Done {
		t.Fatalf("creating alias: %#v %v", step, err)
	}
	if _, ok := service.Status().Rclone.Remote("qa-target"); !ok {
		t.Fatal("new remote not loaded")
	}
}

func awaitFile(t *testing.T, service *Service, location, want string) {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		data, err := os.ReadFile(location)
		if err == nil && string(data) == want {
			return
		}
		select {
		case <-timeout:
			t.Fatalf("waiting for %s, issue %v, history %v", location, service.Status().Issues, service.Status().History)
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func TestSetupAndSyncLifecycle(t *testing.T) {
	service, root := testService(t)
	local, remote := t.TempDir(), t.TempDir()
	request := TaskRequest{Name: "双向测试", LocalRoot: local, PollSeconds: 5}
	if err := service.SaveTask(request); err != nil {
		t.Fatal(err)
	}
	draft := service.Status().Tasks[0]
	if !draft.Draft || draft.Enabled || service.client != nil {
		t.Fatal("draft must not start transfers")
	}
	addAlias(t, service, remote)
	if err := service.CheckRemote("qa-target", ""); err != nil {
		t.Fatal(err)
	}
	request.ID = draft.ID
	request.RemoteName = "qa-target"
	if err := service.SaveTask(request); err == nil {
		t.Fatal("missing delete confirmation was accepted")
	}
	request.ConfirmDeletes = true
	if err := os.WriteFile(filepath.Join(remote, "云端.txt"), []byte("cloud"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := service.SaveTask(request); err != nil {
		t.Fatal(err)
	}
	awaitFile(t, service, filepath.Join(local, "云端.txt"), "cloud")
	if err := os.WriteFile(filepath.Join(local, "local.txt"), []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	awaitFile(t, service, filepath.Join(remote, "local.txt"), "local")
	before, ok, err := service.store.LoadBaseline(context.Background(), request.ID, "云端.txt")
	if err != nil || !ok {
		t.Fatalf("missing baseline before edit: %v", err)
	}
	if err := service.EditTask(request.ID, "更新名称", 7); err != nil {
		t.Fatal(err)
	}
	updated := service.Status().Tasks[0]
	if updated.Name != "更新名称" || updated.RemotePollSeconds != 7 {
		t.Fatal("task settings not updated")
	}
	after, ok, err := service.store.LoadBaseline(context.Background(), request.ID, "云端.txt")
	if err != nil || !ok || before != after {
		t.Fatal("lost baseline on edit")
	}
	if err := service.SetEnabled(request.ID, false); err != nil {
		t.Fatal(err)
	}
	if service.client != nil || service.Status().Running[request.ID] {
		t.Fatal("paused task still active")
	}
	if err := os.WriteFile(filepath.Join(remote, "paused.txt"), []byte("paused"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := service.SetEnabled(request.ID, true); err != nil {
		t.Fatal(err)
	}
	awaitFile(t, service, filepath.Join(local, "paused.txt"), "paused")
	service.Close()
	if err := os.WriteFile(filepath.Join(remote, "offline.txt"), []byte("restart"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.Refresh(); err != nil {
		t.Fatal(err)
	}
	awaitFile(t, reopened, filepath.Join(local, "offline.txt"), "restart")
	if err := reopened.DeleteTask(request.ID); err != nil {
		t.Fatal(err)
	}
	if len(reopened.Status().Tasks) != 0 || reopened.client != nil {
		t.Fatal("deleted task still present")
	}
	for _, base := range []string{remote, local} {
		if _, err := os.Stat(filepath.Join(base, "offline.txt")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCancelAndRejectConflictingAuth(t *testing.T) {
	service, root := testService(t)
	if _, err := service.BeginAuth("unused", "drive", false); err != nil {
		t.Fatal(err)
	}
	service.CancelAuth()
	if _, err := os.Stat(filepath.Join(root, "test.conf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancel touched config: %v", err)
	}
	addAlias(t, service, t.TempDir())
	if _, err := service.BeginAuth("qa-target", "local", false); err == nil {
		t.Fatal("duplicate name accepted")
	}
	location := filepath.Join(root, "test.conf")
	if _, err := service.BeginAuth("another", "alias", false); err != nil {
		t.Fatal(err)
	}
	replacement := []byte("[other]\ntype = local\n")
	if err := os.WriteFile(location, replacement, 0600); err != nil {
		t.Fatal(err)
	}
	step, err := service.AnswerAuth(filepath.ToSlash(t.TempDir()))
	for count := 0; err == nil && !step.Done && count < 5; count++ {
		step, err = service.AnswerAuth("false")
	}
	if err == nil {
		t.Fatal("external change must prevent commit")
	}
	got, _ := os.ReadFile(location)
	if !bytes.Equal(got, replacement) {
		t.Fatal("overwrote external changes")
	}
	dirs, err := filepath.Glob(filepath.Join(root, ".rclone-sync-auth-*"))
	if err != nil || len(dirs) != 0 {
		t.Fatal("left staged configuration behind")
	}
}

func TestProviderQuestionFlowWithoutRealAccounts(t *testing.T) {
	service, _ := testService(t)
	for _, flow := range []struct{ provider, target string }{
		{"drive", "config_is_local"}, {"s3", "access_key_id"}, {"pikpak", "user"}, {"onedrive", "config_is_local"},
	} {
		t.Run(flow.provider, func(t *testing.T) {
			defer service.CancelAuth()
			step, err := service.BeginAuth("qa-"+flow.provider, flow.provider, false)
			for count := 0; count < 18; count++ {
				if err != nil || step.Question == nil || step.Issue != "" {
					t.Fatalf("stopped before %s: %v, %v", flow.target, err, step.Issue)
				}
				question := step.Question
				if question.Name == flow.target {
					return
				}
				answer := question.DefaultStr
				switch question.Name {
				case "client_id", "client_secret":
					answer = "example-only"
				case "scope":
					answer = "drive"
				case "provider":
					answer = "AWS"
				case "config_is_local":
					t.Fatal("unexpected OAuth request")
				}
				step, err = service.AnswerAuth(answer)
			}
			t.Fatalf("provider never prompted %s", flow.target)
		})
	}
}

func TestProtectedLocationsAndMissingRoot(t *testing.T) {
	service, root := testService(t)
	target := t.TempDir()
	addAlias(t, service, target)
	request := TaskRequest{Name: "Test", LocalRoot: target, RemoteName: "qa-target", ConfirmDeletes: true, PollSeconds: 5}
	if err := service.SaveTask(request); err == nil {
		t.Fatal("alias of sync root accepted")
	}
	request.LocalRoot = root
	if err := service.SaveTask(request); err == nil {
		t.Fatal("database path accepted")
	}
	request.LocalRoot = filepath.Join(t.TempDir(), "local")
	if err := os.Mkdir(request.LocalRoot, 0700); err != nil {
		t.Fatal(err)
	}
	request.RemotePath = "../"
	if err := service.SaveTask(request); err == nil {
		t.Fatal("parent path accepted")
	}
	request.RemotePath = ""
	if err := service.SaveTask(request); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "protected.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	awaitFile(t, service, filepath.Join(request.LocalRoot, "protected.txt"), "keep")
	id := service.Status().Tasks[0].ID
	if err := service.SetEnabled(id, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(request.LocalRoot, request.LocalRoot+".offline"); err != nil {
		t.Fatal(err)
	}
	if err := service.SetEnabled(id, true); err == nil {
		t.Fatal("missing root accepted")
	}
	if err := os.Mkdir(request.LocalRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := service.SetEnabled(id, true); err == nil {
		t.Fatal("empty replacement of the original directory accepted")
	}
	data, err := os.ReadFile(filepath.Join(target, "protected.txt"))
	if err != nil || string(data) != "keep" {
		t.Fatal("missing root propagated as delete")
	}
}

func TestDirectoryAcceptsSharedAndNativeSpelling(t *testing.T) {
	const key = "课程:资料?/报告|1"
	native, err := syncer.NativePath(key)
	if err != nil {
		t.Fatal(err)
	}
	remote := rclone.RemoteInfo{Name: "qa-target", Type: "pikpak"}
	for _, input := range []string{key, native} {
		got, err := directorySpec(remote, "/"+input+"/")
		if err != nil || got != "qa-target:/"+key+"/" {
			t.Fatalf("input %q produced %q: %v", input, got, err)
		}
	}
	if _, err := directorySpec(remote, "../outside"); err == nil {
		t.Fatal("path escape accepted")
	}
}

func TestManualFileTransfer(t *testing.T) {
	service, _ := testService(t)
	local, remote := t.TempDir(), t.TempDir()
	addAlias(t, service, remote)
	local = filepath.Join(local, "文件：来源")
	if err := os.Mkdir(local, 0700); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(local, "src：文件.txt")
	if err := os.WriteFile(original, []byte("manual"), 0600); err != nil {
		t.Fatal(err)
	}
	const remoteName = "资料？/demo：甲｜乙.txt"
	request := ManualRequest{Direction: "upload", LocalPath: original, RemoteName: "qa-target", RemotePath: remoteName}
	transfer := func() {
		t.Helper()
		if err := service.TransferFile(request); err != nil {
			t.Fatal(err)
		}
		select {
		case <-service.manualDone:
		case <-time.After(20 * time.Second):
			t.Fatal("manual transfer timeout")
		}
	}
	transfer()
	awaitFile(t, service, filepath.Join(remote, remoteName), "manual")
	request.LocalPath = filepath.Join(local, "dst？报告.txt")
	request.Direction = "download"
	transfer()
	awaitFile(t, service, request.LocalPath, "manual")
	if err := service.TransferFile(request); err == nil {
		t.Fatal("overwriting download accepted")
	}
	if err := os.WriteFile(original, []byte("overwrite"), 0600); err != nil {
		t.Fatal(err)
	}
	request.Direction = "upload"
	request.LocalPath = original
	transfer()
	data, err := os.ReadFile(filepath.Join(remote, remoteName))
	if err != nil || string(data) != "manual" || service.Status().History[0].Action != "error" {
		t.Fatal("overwriting upload was accepted")
	}
}

func TestSettingsUseVaultAndPersistWithoutRclone(t *testing.T) {
	keyring.MockInit()
	root := t.TempDir()
	service, err := Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	preferences := config.DefaultSettings()
	preferences.MaxParallelTasks = 3
	preferences.Proxy = config.ProxySetting{Mode: config.ProxyModeCustom, URL: "socks5h://127.0.0.1:1080", BypassHosts: []string{"example.org"}}
	login := config.Login{User: "tester", Secret: "secret-for-tests-only"}
	t.Setenv("RCLONE_CONFIG", filepath.Join(root, "test.conf"))
	if err := service.SaveSettings(preferences, login); err != nil {
		t.Fatal(err)
	}
	stored, err := service.Preferences()
	if err != nil || stored.Settings.Proxy.CredentialRef != "" || !stored.HasCredentials || stored.Settings.MaxParallelTasks != 3 {
		t.Fatalf("unexpected settings: %v %v", stored, err)
	}
	ref := service.settings.Proxy.CredentialRef
	if value, err := config.ReadLogin(ref); err != nil || value != login {
		t.Fatal("proxy credential not in vault")
	}
	if err := service.SaveSettings(preferences, config.Login{}); err != nil || ref != service.settings.Proxy.CredentialRef {
		t.Fatal("saved credential was lost")
	}
	if err := service.SaveSettings(config.DefaultSettings(), config.Login{}); err != nil {
		t.Fatal(err)
	}
	if _, err := config.ReadLogin(ref); err == nil {
		t.Fatal("superseded credential not cleared")
	}
	service.Close()
	db, err := os.ReadFile(filepath.Join(root, "state.db"))
	if err != nil || bytes.Contains(db, []byte(login.Secret)) {
		t.Fatal("secret leaked into preferences")
	}
}

func TestPikPakManualTransferKeepsSharedClient(t *testing.T) {
	s, root := testService(t)
	if err := os.WriteFile(filepath.Join(root, "test.conf"), []byte("[shared]\ntype = pikpak\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Refresh(); err != nil {
		t.Fatal(err)
	}
	// Keep the upload queued so it never reaches a provider.
	for range cap(s.slots) {
		s.slots <- struct{}{}
	}
	local := filepath.Join(t.TempDir(), "upload")
	if err := os.WriteFile(local, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.TransferFile(ManualRequest{Direction: "upload", LocalPath: local, RemoteName: "shared", RemotePath: "folder/file"}); err != nil {
		t.Fatal(err)
	}
	client := s.client
	if client == nil {
		t.Fatal("manual transfer started a separate process")
	}
	s.ops.Lock()
	s.runners["first"] = func() {}
	s.runners["second"] = func() {}
	s.stopTask("first")
	s.stopTask("second")
	s.ops.Unlock()
	select {
	case <-client.Done():
		t.Fatal("stopping tasks interrupted the manual transfer")
	default:
	}
	s.CancelTransfer()
	select {
	case <-client.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("idle RC process left running")
	}
	if got := s.Status().History[0].Action; got != "cancel" {
		t.Fatalf("manual action: %s", got)
	}
}
