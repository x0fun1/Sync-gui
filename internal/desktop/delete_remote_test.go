package desktop

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeleteRemoteOnlyChangesSelectedConfig(t *testing.T) {
	t.Setenv("RCLONE_CONFIG_ENVONLY_TYPE", "local")
	service, root := testService(t)
	location := filepath.Join(root, "test.conf")
	files := t.TempDir()
	marker := filepath.Join(files, "keep.txt")
	if err := os.WriteFile(marker, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	content := []byte("[cloud]\ntype = alias\nremote = " + filepath.ToSlash(files) + "\n\n[cloud-copy]\ntype = local\nnounc = true\n")
	if err := os.WriteFile(location, content, 0600); err != nil {
		t.Fatal(err)
	}
	if err := service.Refresh(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][3]string{
		{"cloud", "alias", filepath.Join(root, "other.conf")},
		{"cloud", "local", location}, {"envonly", "local", location}, {"Cloud", "alias", location}, {"", "alias", location},
		{"cloud:sub", "alias", location}, {"missing", "alias", location},
	} {
		if err := service.DeleteRemote(bad[0], bad[1], bad[2]); err == nil {
			t.Fatalf("accepted invalid deletion of %q", bad[0])
		}
	}
	if _, err := service.BeginAuth("unused", "alias", false); err != nil {
		t.Fatal(err)
	}
	if err := service.DeleteRemote("cloud", "alias", location); err == nil {
		t.Fatal("deleted during authorization")
	}
	service.CancelAuth()
	service.manualDone = make(chan struct{})
	if err := service.DeleteRemote("cloud", "alias", location); err == nil {
		t.Fatal("deleted during transfer")
	}
	close(service.manualDone)
	unchanged, err := os.ReadFile(location)
	if err != nil || !bytes.Equal(content, unchanged) {
		t.Fatal("failed deletion changed config")
	}
	if err := service.DeleteRemote("cloud", "alias", location); err != nil {
		t.Fatal(err)
	}
	info := service.Status().Rclone
	if _, ok := info.Remote("cloud"); ok || info.Issue != "" {
		t.Fatalf("stale remote after delete, err=%s", info.Issue)
	}
	if _, ok := info.Remote("cloud-copy"); !ok {
		t.Fatal("other connection missing")
	}
	if _, ok := info.Remote("envonly"); !ok {
		t.Fatal("environment connection missing")
	}
	remaining, err := os.ReadFile(location)
	if err != nil || bytes.Contains(remaining, []byte("[cloud]")) || !bytes.Contains(remaining, []byte("nounc = true")) {
		t.Fatal("incorrect persisted config")
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "kept" {
		t.Fatal("remote file changed")
	}
	if err := service.DeleteRemote("cloud-copy", "local", location); err != nil {
		t.Fatal(err)
	}
	if err := service.Refresh(); err != nil {
		t.Fatal(err)
	}
	if _, ok := service.Status().Rclone.Remote("cloud-copy"); ok || service.Status().Rclone.Issue != "" {
		t.Fatal("last connection not removed cleanly")
	}
	addAlias(t, service, files)
	if err := service.CheckRemote("qa-target", ""); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteRemoteProtectsTasksAndReferences(t *testing.T) {
	service, root := testService(t)
	directory := t.TempDir()
	location := filepath.Join(root, "test.conf")
	addAlias(t, service, directory)
	request := TaskRequest{Name: "留存任务", LocalRoot: t.TempDir(), RemoteName: "qa-target", PollSeconds: 5, ConfirmDeletes: true}
	if err := service.SaveTask(request); err != nil {
		t.Fatal(err)
	}
	id := service.Status().Tasks[0].ID
	remove := func() error { return service.DeleteRemote("qa-target", "alias", location) }
	if err := remove(); err == nil || !strings.Contains(err.Error(), request.Name) || !service.Status().Running[id] {
		t.Fatal("running task not protected")
	}
	if err := service.SetEnabled(id, false); err != nil {
		t.Fatal(err)
	}
	if err := remove(); err == nil || !strings.Contains(err.Error(), request.Name) {
		t.Fatal("paused task not protected")
	}
	if err := service.DeleteTask(id); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(location)
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{
		"type = alias\nremote = qa-target:folder",
		"type = crypt\nremote = qa-target,option=value:folder",
		"type = union\nupstreams = other:folder \"qa-target:two words\"",
		"type = combine\nupstreams = a=other:folder b=qa-target:",
	} {
		config := append(original, []byte("\n[dependent]\n"+other+"\n")...)
		if err := os.WriteFile(location, config, 0600); err != nil {
			t.Fatal(err)
		}
		if err := remove(); err == nil || !strings.Contains(err.Error(), "dependent") {
			t.Fatalf("dependency not protected: %v", err)
		}
		if read, err := os.ReadFile(location); err != nil || !bytes.Equal(read, config) {
			t.Fatal("rejected delete changed configuration")
		}
	}
	if err := os.WriteFile(location, original, 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("environment reference", func(t *testing.T) {
		t.Setenv("RCLONE_CONFIG_WRAPPER_TYPE", "alias")
		t.Setenv("RCLONE_CONFIG_WRAPPER_REMOTE", "qa-target:files")
		if err := remove(); err == nil || !strings.Contains(err.Error(), "wrapper") {
			t.Fatalf("unprotected dependency in environment: %v", err)
		}
	})
	if err := remove(); err != nil {
		t.Fatal(err)
	}
	if len(service.Status().Rclone.Remotes) != 0 {
		t.Fatal("last connection still present")
	}
	if err := service.DeleteRemote("qa-target", "alias", location); err == nil {
		t.Fatal("repeat delete unexpectedly succeeded")
	}
}
