# FnReader-TRE 0.5

**2026-12-06 · 适配 FnReader 服务端 4.1.0：软总线 deviceSecret 设备认证 + 停用书源跳过**

OpenWrt / LEDE / ARM 软总线解析桥，纯静态 Go 二进制，LuCI 管理，解析缓存放 USB。

## 本版变更

### 软总线设备认证（4.0.27 起，4.1.0 强制）

- 首次 `GET /api/m/remote/pending` 时服务端在响应里下发 `deviceSecret`（仅一次），
  引擎立即落盘到 `<缓存目录>/device.secret`（权限 0600）；
- 之后所有 `pending` / `result` 请求带 `X-Device-Secret`；
- 服务端保留 7 天迁移宽限期，超期缺失或错误返回 `401 {code:"device-secret-required"}`；
- **自愈**：密钥丢失（换 U 盘、清缓存）且宽限期已过时，引擎自动轮换设备身份
  （清密钥 + 写新的 `device.id`）让服务端按新设备重新签发，最多 3 次；
  用尽后停止领取并在 LuCI 状态页提示，可手动点「重置设备身份」（`rpcd resetdevice`）；
- 新增 CLI：`fnparse secret`（查看状态）、`fnparse secret -reset`（重置身份）。

### 停用书源（4.1.0 disabledSources）

- 书源列表改请求 `/api/m/sources.json?all=1`，读取 `enabled` 字段；
- 管理端停用的源（`enabled:false`）不再抓详情页，收到对应任务直接回 `unsupported`，
  由服务端跳过本机；老服务端不认识 `all=1`，行为不变；
- 书源缓存 TTL 由 10 分钟收紧到 **5 分钟**，停用能在数分钟内生效。

### TOC 合并任务（4.1.0）

- 服务端可下发 `toc`（payload 含 `chapters`、`mode:"cache-merge"`）；本插件定位只做
  简介/封面，`supports` 仍只声明 `cover,intro,bookinfo`，收到按非媒体类回 `unsupported`，
  由大屏 / 客户端处理。

### 其他

- 版本 0.4 → 0.5；LuCI 状态页新增「设备密钥」「密钥异常」两行与「重置设备身份」按钮；
  新增 rpcd 方法 `secret` / `resetdevice` 并同步 ACL；
- 引擎错误体解析改为结构化 `apiError`（保留 HTTP 状态码 + 服务端 `code`），
  便于识别 401；`unsupported` 现在能正确作为回传错误码（此前落到 `io`）；
- 新增单测：密钥落盘与请求头重放、401 类型、设备身份轮换、停用书源解析。

### 兼容

- 配置项无变化，0.4 升 0.5 直接覆盖安装即可；
- 老服务端（无 `deviceSecret`）不返回该字段，引擎按「无密钥」运行，行为与 0.4 一致；
- 领取策略不变：单线程、`limit=1`、只领媒体类。

---

# FnReader-TRE 0.4

**2026-11-22 · 适配 FnReader 服务端 3.0.0 / 软总线 2.6.19：按执行预算收手 + 能力上报**

## 本版变更

### 按服务端预算收手

- `GET /api/m/remote/pending` 的任务新增 `timeoutMs` / `serverTime`（服务端按任务类 + 设备实测建模）；
- 引擎优先用 `timeoutMs - 300 ms` 作为执行预算，不再一律跑满本地写死的时长，
  避免「服务端早已判超时、插件还在跑，回传只能拿到 `stale`」；
- 长任务保底：`ebook-parse` 不低于 3 分钟（服务端 waitMs 600 s，3 分钟内回传不会被判 stale）、
  `ebook-chapter` 不低于 30 秒；媒体类严格跟随预算；
- 老服务端（无 `timeoutMs`）自动回落到 0.3 的本地默认（整本 12 min / 单章 3 min / 媒体 45 s）。

### 能力上报

- pending 请求带上 `cores`（`runtime.NumCPU()`）、`mem`（`/proc/meminfo` MemTotal，MB）、
  `inflight=1`、`supports=cover,intro,bookinfo`；
- 服务端据此给能力初值分并按 `book/content/media` 切额度；不报则按 50 分默认处理。

### 兼容

- 协议字段全部可选，0.3 的服务端/引擎组合仍可运行；
- 领取策略不变：单线程、`limit=1`、只领媒体类。

---

# FnReader-TRE 0.3

**2026-11-17 · 书源规则解析 + 只承接简介/封面，适配 FnReader 服务端 2.6.17 / 2.6.18**

OpenWrt / LEDE / ARM 软总线解析桥，纯静态 Go 二进制，LuCI 管理，解析缓存放 USB。

## 本版变更

### 书源解析接入（media 任务）

- `cover` / `intro` / `bookinfo` 不再只靠通用网页解析：payload 的 `source`
  （bookSourceUrl）命中服务端 `/api/m/sources.json`（本地缓存 10 分钟）时，
  用该源的 `ruleBookInfo` 规则解析详情页。
- 规则子集（`engine/parse/rulex.go`）：
  - `||` 多段依次尝试，取第一个非空结果；
  - `@` 分步：`class.` / `id.` / `tag.` / `@css:`（tag、.class、#id、[attr=val]、
    后代与子代组合器）选择器 → `text` / `textNodes` / `ownText` / `all` / `html`
    或任意属性名（`src` / `href` / `data-src` …）取值 → 可选 `##正则##`，
    连续两个 `##` 为替换形式；
  - `{{bookUrl}}`、`{{name}}`、`{{author}}` 占位替换；
  - `ruleBookInfo.init` 能换算成 http(s) 地址时按其抓取详情页，否则用 `bookUrl`。
- 规则不命中 / 字段为空时自动回退 og/meta、JSON-LD、封面 img、简介区块等通用解析，
  只补空字段；`@js:` / `@json:` / `@put:` / `@get:` 表达式类规则整段放弃。

### 领取策略写死

- **单线程**：worker 数写死 1，pending 每次 `limit=1`，处理完再领下一个；
- **只领 media 类**：`cover` / `intro` / `bookinfo`；`claim_types` 由引擎强制写死，
  UCI 里的其它取值被忽略；
- **隐藏分等效封顶 50**：服务端隐藏分（成功 +4 / 失败 −8）由 server.js 内部维护，
  协议没有字段让客户端直接写死。插件通过「只领 media + 对误派的 `book`/`content`
  立即回传 `ok:false, unsupported`（−8 分）+ 单线程控制加分频率」把分数压在低分档，
  无法稳定维持高分，效果等同于封顶 50。
- `ebook-parse` / `ebook-chapter` 代码保留但不再领取；0.2 的 `concurrency` 配置废弃，
  升级脚本自动删除。

### 配置与界面

- UCI 默认 `claim_types 'cover,intro,bookinfo'`（展示用，引擎侧写死）；
- LuCI 移除「并发解析数」，更新任务类型说明；
- 升级脚本：旧配置含 `ebook-*` 时强制改为媒体三类，并清理 `concurrency`。

## 产物

| 文件 | 大小 | SHA256 |
| --- | --- | --- |
| `fnparse_0.3_armv7.ipk` | 2.8 MB | `8cfc9d66da0c835041d549eb791058562b1aaf315656a3c172d790e92eb4511a` |
| `fnparse_0.3_armv7.apk` | 2.8 MB | `157db7e70608133022894b1588351ab4e9eaddfde442f16b261d580aaedd1174` |
| `fnparse_0.3_arm64.ipk` | 2.7 MB | `cc32f9b985fe290965678be0af1a1b93ae9cd28923a225cf631324385dade2df` |
| `fnparse_0.3_arm64.apk` | 2.7 MB | `211a481f1507bfd1393cc9438d8cb70f84f1cd2eb39ec498f33c0e01c9e30f09` |

安装：

```sh
opkg install --force-architecture /tmp/fnparse_0.3_armv7.ipk
# 或 OpenWrt apk 分支
apk add --allow-untrusted /tmp/fnparse_0.3_armv7.apk
```

## 校验

- `go test ./...` 通过（新增 rulex 规则引擎用例：选择器、属性、正则、`||`、占位、
  init 换算、sources.json 解析）；
- `go vet ./...` 无告警；
- 四包版本 0.3、ELF 架构 ARM/AArch64、领取类型校验通过（`python scripts/verify_pkg.py`）。

## 已知限制

- 书源规则只支持上述子集；JS 动态渲染、需登录/反爬的详情页取不到时回
  `ok:false` 由服务端兜底；
- 服务端隐藏分无法从客户端真写死，本版实现的是等效封顶（见上）；
- 不实现 `search` / `toc` / `content` / `rank`，不再领取 `ebook-*`。

## 历史版本

- **0.2**：cover/intro/bookinfo 媒体任务、隐藏分路由说明、结果幂等
  duplicate/stale/ignored（四包 SHA 见 `dist/old/` 或 tag `v0.2`）。
- **0.1**：首个稳定版：软总线节点 + EPUB/MOBI/PDF/TXT 解析 + LuCI + USB 缓存。
