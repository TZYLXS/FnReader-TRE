package main

import (
	"os"
	"path/filepath"
	"strings"
)

// 软总线设备密钥（服务端 4.0.27+，FnReader 4.1.0 起强制）：
//   - 首次 GET /api/m/remote/pending 时服务端在响应里下发 deviceSecret（仅一次）
//   - 客户端保存后，pending / result 都要带 X-Device-Secret
//   - 7 天宽限期内允许不带；超期缺失或错误返回 401 {code:"device-secret-required"}
//
// 密钥保存在缓存目录（USB 上），权限 0600；与 device.id 放同一目录，
// 换 U 盘或清缓存会导致密钥丢失，此时靠设备身份轮换自愈（见 bus.go handleAuthError）。
const (
	deviceSecretFile = "device.secret"
	deviceIDFile     = "device.id"
)

func secretFilePath(root string) string {
	if root == "" {
		return ""
	}
	return filepath.Join(root, deviceSecretFile)
}

func loadDeviceSecret(root string) string {
	p := secretFilePath(root)
	if p == "" {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func saveDeviceSecret(root, secret string) error {
	p := secretFilePath(root)
	secret = strings.TrimSpace(secret)
	if p == "" || secret == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(secret), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func clearDeviceSecret(root string) error {
	p := secretFilePath(root)
	if p == "" {
		return nil
	}
	err := os.Remove(p)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// readDeviceIDOverride 读缓存目录里的设备 id 覆盖值。
// 有这个文件时优先使用（设备身份轮换会写新值），否则按 machine-id / MAC 推导。
func readDeviceIDOverride(root string) string {
	if root == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(root, deviceIDFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeDeviceIDOverride(root, id string) error {
	if root == "" {
		return nil
	}
	p := filepath.Join(root, deviceIDFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(id), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
