package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

//go:embed assets/cacert.pem
var embeddedCACert []byte

type busJob struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	TaskClass  string          `json:"taskClass"`
	Payload    json.RawMessage `json:"payload"`
	Age        int64           `json:"age"`
	TimeoutMs  int64           `json:"timeoutMs"`
	ServerTime int64           `json:"serverTime"`
}

type pendingResp struct {
	Jobs                 []busJob `json:"jobs"`
	WaitMs               int      `json:"waitMs"`
	ServerTime           int64    `json:"serverTime"`
	Debug                bool     `json:"debug"`
	DeviceSecret         string   `json:"deviceSecret"`
	DeviceSecretRequired bool     `json:"deviceSecretRequired"`
	LegacySecret         bool     `json:"legacySecret"`
}

type apiClient struct {
	base    string
	token   string
	devID   string
	devName string
	devArch string
	ver     string
	root    string
	secret  string
	ctl     *http.Client
	dl      *http.Client
}

// apiError 保留 HTTP 状态码与服务端 code，便于识别 401 device-secret-required。
type apiError struct {
	Status int
	Code   string
	Msg    string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return e.Code + ": " + e.Msg
	}
	if e.Msg != "" {
		return e.Msg
	}
	return fmt.Sprintf("HTTP %d", e.Status)
}

func newHTTPClient() *http.Client {
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	if len(embeddedCACert) > 0 {
		roots.AppendCertsFromPEM(embeddedCACert)
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSClientConfig:       &tls.Config{RootCAs: roots},
		ResponseHeaderTimeout: 40 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   4,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: tr}
}

func newAPIClient(cfg *Config, devID, devName, version string) *apiClient {
	return &apiClient{
		base:    cfg.Server,
		token:   cfg.Token,
		devID:   devID,
		devName: devName,
		devArch: "openwrt",
		ver:     version,
		ctl:     newHTTPClient(),
		dl:      newHTTPClient(),
	}
}

// setRoot 绑定缓存目录并载入设备密钥（4.0.27+ 软总线认证用）。
func (c *apiClient) setRoot(root string) {
	c.root = root
	c.secret = loadDeviceSecret(root)
}

// setSecret 保存服务端新签发的设备密钥（落盘 0600）。
func (c *apiClient) setSecret(secret string) error {
	secret = strings.TrimSpace(secret)
	if secret == "" || secret == c.secret {
		return nil
	}
	c.secret = secret
	return saveDeviceSecret(c.root, secret)
}

func (c *apiClient) hasSecret() bool {
	return strings.TrimSpace(c.secret) != ""
}

func (c *apiClient) absURL(p string) string {
	if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return p
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return c.base + p
}

func (c *apiClient) newRequest(ctx context.Context, method, p string, q url.Values, body io.Reader) (*http.Request, error) {
	u := c.absURL(p)
	if len(q) > 0 {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u = u + sep + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("X-Api-Token", c.token)
	}
	if c.secret != "" {
		req.Header.Set("X-Device-Secret", c.secret)
	}
	req.Header.Set("User-Agent", "fnparse/"+c.ver+" (openwrt)")
	return req, nil
}

// newAPIError 解析服务端错误体（JSON {error,code} 或纯文本）。
func newAPIError(resp *http.Response) *apiError {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	e := &apiError{Status: resp.StatusCode}
	var body struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if json.Unmarshal(b, &body) == nil {
		e.Code = strings.TrimSpace(body.Code)
		e.Msg = strings.TrimSpace(body.Error)
	}
	if e.Msg == "" {
		s := strings.TrimSpace(string(b))
		if len(s) > 200 {
			s = s[:200]
		}
		if s == "" {
			s = resp.Status
		}
		e.Msg = s
	}
	return e
}

func readErrBody(resp *http.Response) string {
	return newAPIError(resp).Error()
}

func (c *apiClient) getJSON(ctx context.Context, p string, q url.Values, out interface{}) error {
	req, err := c.newRequest(ctx, http.MethodGet, p, q, nil)
	if err != nil {
		return err
	}
	resp, err := c.ctl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return newAPIError(resp)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

func (c *apiClient) postJSON(ctx context.Context, p string, q url.Values, in, out interface{}, extra map[string]string) error {
	body, err := jsonNoEscape(in)
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodPost, p, q, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := c.ctl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return newAPIError(resp)
	}
	if out == nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&struct{}{})
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

func jsonNoEscape(v interface{}) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// pendingLimit 写死每次只领 1 个任务：插件固定单线程处理，避免锁定多个任务超时。
const pendingLimit = 1

// memTotalMb 读取 /proc/meminfo 的 MemTotal（单位 MB）。非 Linux 或读不到返回 0，
// 服务端 normalizeCaps 会忽略 0，仍按其余字段算能力分。
func memTotalMb() int {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.Atoi(fields[1])
		if err != nil {
			return 0
		}
		return kb / 1024
	}
	return 0
}

func (c *apiClient) pending(ctx context.Context, wait int) (pendingResp, error) {
	if c.token == "" {
		return pendingResp{}, errors.New("未配置访问令牌（Token）")
	}
	q := url.Values{
		"id":    {c.devID},
		"name":  {c.devName},
		"model": {c.devArch},
		"ver":   {c.ver},
		"wait":  {strconv.Itoa(wait)},
		"limit": {strconv.Itoa(pendingLimit)},
		// 2.6.19 起服务端按能力上报给初值分、按任务类切额度；不报就按 50 分默认处理。
		"cores":    {strconv.Itoa(runtime.NumCPU())},
		"mem":      {strconv.Itoa(memTotalMb())},
		"inflight": {"1"},
		"supports": {"cover,intro,bookinfo"},
	}
	var out pendingResp
	if err := c.getJSON(ctx, "/api/m/remote/pending", q, &out); err != nil {
		return pendingResp{}, err
	}
	// 4.0.27+：首次报到时服务端下发 deviceSecret（仅一次），必须落盘并后续带回。
	if err := c.setSecret(out.DeviceSecret); err != nil {
		return out, fmt.Errorf("保存设备密钥失败：%w", err)
	}
	return out, nil
}

// fetchSources 拉取服务端书源列表（Legado 导出格式），供 media 任务的书源规则解析使用。
// all=1 让服务端把已停用的源也一起返回（带 enabled 字段），
// 引擎据此跳过停用源；老服务端不认识该参数，行为不变。
func (c *apiClient) fetchSources(ctx context.Context) ([]byte, error) {
	req, err := c.newRequest(ctx, http.MethodGet, "/api/m/sources.json", url.Values{"all": {"1"}}, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.ctl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(readErrBody(resp))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

func (c *apiClient) postResult(ctx context.Context, id string, ok bool, data interface{}, errCode string) error {
	body := map[string]interface{}{
		"id":       id,
		"ok":       ok,
		"deviceId": c.devID,
	}
	if ok {
		body["data"] = data
	} else {
		body["error"] = errCode
	}
	var out struct {
		OK       interface{} `json:"ok"`
		Accepted interface{} `json:"accepted"`
	}
	if err := c.postJSON(ctx, "/api/m/remote/result", nil, body, &out, nil); err != nil {
		return err
	}
	return resultError(out.OK, out.Accepted)
}

// resultError 解释 2.6.17+ 的 result 响应：
// duplicate/stale/ignored 都是服务端已处理的终态，不需要重试。
// accepted 可能是 bool，也可能是与 ok 相同的字符串（服务端直接回 ok）。
func resultError(ok, accepted interface{}) error {
	if truthy(accepted) {
		return nil
	}
	switch v := ok.(type) {
	case bool:
		if v {
			return nil
		}
		return errors.New("任务已被服务端回收（可能已兜底）")
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "duplicate", "stale", "ignored", "true", "ok":
			return nil
		}
		return fmt.Errorf("服务端拒绝结果：%s", v)
	default:
		return errors.New("任务已被服务端回收（可能已兜底）")
	}
}

func truthy(v interface{}) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "ok", "accepted", "duplicate", "stale", "ignored":
			return true
		}
	}
	return false
}

// Download 整本下载，支持 Range 续传；expectSize>0 时校验大小。
func (c *apiClient) Download(ctx context.Context, fileURL, dest string, expectSize int64) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	var have int64
	if st, err := os.Stat(dest); err == nil {
		have = st.Size()
	}
	if expectSize > 0 && have == expectSize {
		return nil
	}
	req, err := c.newRequest(ctx, http.MethodGet, fileURL, nil, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := c.dl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		have = 0
	case http.StatusPartialContent:
		if have == 0 {
			return errors.New("服务端返回 206 但本地没有分段文件")
		}
	case http.StatusRequestedRangeNotSatisfiable:
		_ = os.Remove(dest)
		if expectSize > 0 && have >= expectSize {
			return nil
		}
		return fmt.Errorf("服务端拒绝续传（已下载 %d 字节）", have)
	case http.StatusNotFound:
		return errors.New("原文件不存在（404）")
	default:
		return errors.New(readErrBody(resp))
	}

	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if have == 0 {
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(dest, flags, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, resp.Body)
	f.Close()
	if err != nil {
		return err
	}
	total := have + n
	if expectSize > 0 && total != expectSize {
		return fmt.Errorf("下载大小不符：期望 %d，实际 %d", expectSize, total)
	}
	return nil
}

type partResp struct {
	OK       bool        `json:"ok"`
	Chapters int         `json:"chapters"`
	Total    int         `json:"total"`
	Received interface{} `json:"received"` // 服务端 part 响应可能是数组，兼容数字
	Complete bool        `json:"complete"`
}

func (c *apiClient) UploadPart(ctx context.Context, sha1 string, seq, total int, body []byte) (*partResp, error) {
	q := url.Values{"sha1": {sha1}, "seq": {strconv.Itoa(seq)}, "total": {strconv.Itoa(total)}}
	payload := body
	extra := map[string]string{}
	if len(body) > 64<<10 {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write(body); err == nil && zw.Close() == nil && buf.Len() < len(body) {
			payload = buf.Bytes()
			extra["Content-Encoding"] = "gzip"
		}
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/api/m/ebook/part", q, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := c.ctl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(readErrBody(resp))
	}
	var out partResp
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

type partsState struct {
	SHA1     string `json:"sha1"`
	Total    int    `json:"total"`
	Received int    `json:"received"`
	Complete bool   `json:"complete"`
	Status   string `json:"status"`
	Parts    []int  `json:"parts"`
}

func (c *apiClient) PartsReceived(ctx context.Context, sha1 string) (*partsState, error) {
	var out partsState
	err := c.getJSON(ctx, "/api/m/ebook/parts", url.Values{"sha1": {sha1}}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *apiClient) UploadChapter(ctx context.Context, sha1 string, index int, body []byte) error {
	q := url.Values{"sha1": {sha1}, "index": {strconv.Itoa(index)}}
	var out struct {
		OK bool `json:"ok"`
	}
	return c.postJSON(ctx, "/api/m/ebook/chapter", q, json.RawMessage(body), &out, nil)
}

func (c *apiClient) Info(ctx context.Context) (map[string]interface{}, error) {
	var out map[string]interface{}
	err := c.getJSON(ctx, "/api/m/info", nil, &out)
	return out, err
}

func (c *apiClient) Bus(ctx context.Context) (map[string]interface{}, error) {
	var out map[string]interface{}
	err := c.getJSON(ctx, "/api/bus", nil, &out)
	return out, err
}

// deriveDeviceID 用 MAC 或 machine-id 生成稳定设备 id；都拿不到就落盘一个随机值。
func deriveDeviceID(cacheRoot string) string {
	// 缓存目录里的 device.id 是显式覆盖值（设备身份轮换会写新值），优先级最高。
	if v := readDeviceIDOverride(cacheRoot); v != "" {
		return v
	}
	var seed string
	if b, err := os.ReadFile("/etc/machine-id"); err == nil {
		seed = strings.TrimSpace(string(b))
	}
	if seed == "" {
		if ifs, err := net.Interfaces(); err == nil {
			for _, itf := range ifs {
				if itf.Flags&net.FlagLoopback != 0 || len(itf.HardwareAddr) == 0 {
					continue
				}
				seed = itf.HardwareAddr.String()
				break
			}
		}
	}
	if seed != "" {
		h := sha1.Sum([]byte("fnparse:" + seed))
		return "owrt-" + hex.EncodeToString(h[:])[:10]
	}
	if cacheRoot != "" {
		p := filepath.Join(cacheRoot, "device.id")
		if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			return strings.TrimSpace(string(b))
		}
		id := "owrt-" + randomHex(6)
		_ = os.WriteFile(p, []byte(id), 0o644)
		return id
	}
	return "owrt-" + randomHex(6)
}

func randomHex(n int) string {
	b := make([]byte, n)
	now := time.Now().UnixNano()
	for i := range b {
		b[i] = byte(now >> (uint(i%7) * 8))
		now = now*6364136223846793005 + 1442695040888963407
	}
	return hex.EncodeToString(b)
}
