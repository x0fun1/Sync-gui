package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/zalando/go-keyring"
)

const vaultName = "Rclone Sync"

func StoreLogin(login Login) (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	ref := "proxy-" + hex.EncodeToString(id[:])
	value, err := json.Marshal(login)
	if err != nil {
		return "", err
	}
	if err := keyring.Set(vaultName, ref, string(value)); err != nil {
		return "", errors.New("无法写入系统凭据库，设置未保存")
	}
	return ref, nil
}

func ReadLogin(ref string) (Login, error) {
	if ref == "" {
		return Login{}, nil
	}
	var result Login
	data, err := keyring.Get(vaultName, ref)
	if err != nil || !strings.HasPrefix(ref, "proxy-") || json.Unmarshal([]byte(data), &result) != nil || result.User == "" {
		return Login{}, errors.New("无法读取代理凭据，请重新填写或清除已保存的凭据")
	}
	return result, nil
}

func RemoveLogin(ref string) {
	if strings.HasPrefix(ref, "proxy-") {
		_ = keyring.Delete(vaultName, ref)
	}
}
