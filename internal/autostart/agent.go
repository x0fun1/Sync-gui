package autostart

import (
	"bytes"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
)

const label = "io.github.x0fun1.rclonesync"

type agentFile string

// launchd reads the per-user agent on login. No KeepAlive or immediate
// bootstrap: quitting from the tray must leave the process stopped.
func agentData(exe string) []byte {
	var buf bytes.Buffer
	buf.WriteString(xml.Header + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key><string>` + label + `</string>
    <key>ProgramArguments</key>
    <array><string>`)
	_ = xml.EscapeText(&buf, []byte(exe))
	buf.WriteString(`</string><string>` + Argument + `</string></array>
    <key>RunAtLoad</key><true/>
    <key>LimitLoadToSessionType</key><string>Aqua</string>
</dict>
</plist>
`)
	return buf.Bytes()
}

func (file agentFile) target() (string, error) {
	info, err := os.Lstat(string(file))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return "", errUnrecognized
	}
	data, err := os.ReadFile(string(file))
	if err != nil {
		return "", err
	}
	var agent struct {
		Args []string `xml:"dict>array>string"`
	}
	if xml.Unmarshal(data, &agent) != nil || len(agent.Args) != 2 || !filepath.IsAbs(agent.Args[0]) || !bytes.Equal(data, agentData(agent.Args[0])) {
		return "", errUnrecognized
	}
	return agent.Args[0], nil
}

func (file agentFile) install(exe string) error {
	dir := filepath.Dir(string(file))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".rclonesync-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(agentData(exe))
	if err := tmp.Close(); err != nil {
		return err
	}
	if writeErr != nil {
		return writeErr
	}
	return os.Rename(tmp.Name(), string(file))
}

func (file agentFile) remove() error {
	err := os.Remove(string(file))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
