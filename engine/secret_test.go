package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 首次 pending 下发 deviceSecret → 落盘；后续请求自动带 X-Device-Secret。
func TestPendingCapturesAndReplaysDeviceSecret(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("X-Device-Secret"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"jobs":[],"waitMs":0,"deviceSecret":"s3cr3t","deviceSecretRequired":true}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfg := &Config{Server: srv.URL, Token: "tok"}
	c := newAPIClient(cfg, "owrt-test", "test", "0.5")
	c.setRoot(dir)

	resp, err := c.pending(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if resp.DeviceSecret != "s3cr3t" || !resp.DeviceSecretRequired {
		t.Fatalf("resp = %#v", resp)
	}
	if got := loadDeviceSecret(dir); got != "s3cr3t" {
		t.Fatalf("落盘密钥 = %q", got)
	}
	if _, err := c.pending(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != "" || seen[1] != "s3cr3t" {
		t.Fatalf("X-Device-Secret 头 = %#v", seen)
	}
}

// 401 必须暴露为 apiError，便于引擎识别 device-secret-required 并轮换身份。
func TestPendingAuthErrorIsTyped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"设备密钥无效或缺失","code":"device-secret-required","needDeviceSecret":true}`))
	}))
	defer srv.Close()

	c := newAPIClient(&Config{Server: srv.URL, Token: "tok"}, "owrt-test", "test", "0.5")
	c.setRoot(t.TempDir())
	_, err := c.pending(context.Background(), 0)
	var ae *apiError
	if !errors.As(err, &ae) {
		t.Fatalf("err 类型 = %T (%v)", err, err)
	}
	if ae.Status != http.StatusUnauthorized || ae.Code != "device-secret-required" {
		t.Fatalf("apiError = %#v", ae)
	}
}

// 设备身份轮换：写 device.id 后 deriveDeviceID 必须优先用它；清密钥要真的删掉。
func TestDeviceIDOverrideAndSecretClear(t *testing.T) {
	dir := t.TempDir()
	if err := saveDeviceSecret(dir, "abc"); err != nil {
		t.Fatal(err)
	}
	if loadDeviceSecret(dir) != "abc" {
		t.Fatal("密钥未写入")
	}
	if err := clearDeviceSecret(dir); err != nil {
		t.Fatal(err)
	}
	if loadDeviceSecret(dir) != "" {
		t.Fatal("密钥未清除")
	}
	if err := writeDeviceIDOverride(dir, "owrt-rotate1"); err != nil {
		t.Fatal(err)
	}
	if id := deriveDeviceID(dir); id != "owrt-rotate1" {
		t.Fatalf("deriveDeviceID = %q", id)
	}
}

func TestParseDisabledSources(t *testing.T) {
	data := []byte(`[
		{"bookSourceUrl":"https://a.example","enabled":false},
		{"bookSourceUrl":"https://b.example","enabled":true},
		{"bookSourceUrl":"https://c.example"}
	]`)
	got := parseDisabledSources(data)
	if !got["https://a.example"] || got["https://b.example"] || got["https://c.example"] {
		t.Fatalf("disabled = %#v", got)
	}
}
