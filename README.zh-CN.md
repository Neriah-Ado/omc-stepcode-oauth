<p align="center">
  <img src="assets/stepcode-logo.png" height="96" alt="StepCode">
</p>

<h1 align="center">OMC StepCode OAuth</h1>

<p align="center">
  <a href="https://github.com/WizisCool/oh-my-cpa">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/WizisCool/oh-my-cpa/main/apps/web/src/shared/assets/brand/omc-wordmark-dark.svg">
      <img src="https://raw.githubusercontent.com/WizisCool/oh-my-cpa/main/apps/web/src/shared/assets/brand/omc-wordmark-light.svg" alt="Oh-My-CPA" height="22">
    </picture>
  </a>
</p>

<p align="center">
  为 <a href="https://github.com/router-for-me/CLIProxyAPI">CLIProxyAPI</a> 与
  <a href="https://github.com/WizisCool/oh-my-cpa">Oh-My-CPA</a> 接入 StepCode 客户端登录态与套餐额度
</p>

<p align="center">
  <a href="https://github.com/Neriah-Ado/omc-stepcode-oauth/releases"><img src="https://img.shields.io/github/v/release/Neriah-Ado/omc-stepcode-oauth?label=release" alt="Release"></a>
  <a href="https://github.com/Neriah-Ado/omc-stepcode-oauth/actions/workflows/build.yml"><img src="https://github.com/Neriah-Ado/omc-stepcode-oauth/actions/workflows/build.yml/badge.svg" alt="CI"></a>
  <img src="https://img.shields.io/badge/CLIProxyAPI-v8.1.15+-4f46e5" alt="CLIProxyAPI v8.1.15+">
  <img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT license">
</p>

<p align="center">
  <a href="README.md">English</a> · <a href="README.zh-CN.md">简体中文</a>
</p>

OMC StepCode OAuth 为 CLIProxyAPI 增加 `stepcode` provider。插件复用 StepCode
浏览器登录后保存的 API Key，发现账号可用对话模型，执行 Anthropic Messages
请求，并读取 Step Plan 额度接口。

本项目是 [Oh-My-CPA](https://github.com/WizisCool/oh-my-cpa) 生态的一部分：
Oh-My-CPA 是 CLIProxyAPI 的自托管控制面板与用量观测台。

## 登录与凭据

插件支持两个登录入口。所选配置会随凭据保存，因此模型、对话和额度请求始终使用
同一个区域 API 主机。

| 配置 | 登录入口 | API 主机 |
| --- | --- | --- |
| Step Plan（国内） | `step_plan` | `https://api.stepfun.com` |
| Step Plan Oversea（海外） | `step_plan_oversea` | `https://api.stepfun.ai` |

浏览器登录使用与 StepCode 相同的云轮询 OAuth 流程。也可以把 StepCode
`~/.stepcode/auth.json` 中的 `step` 条目作为 `stepcode` 凭据导入。插件同时接受
StepCode 的包装结构和自身的 `stepcode` 凭据结构。

## 功能

- 使用与 StepCode 相同的浏览器 OAuth 云轮询流程。
- 为浏览器创建的凭据刷新 Passport 会话；仅含 API Key 的旧凭据需要重新认证。
- 导入现有 StepCode `auth.json` 凭据。
- 内置静态兜底模型目录，并按账号实时发现模型。
- Anthropic Messages 执行，支持流式与非流式；CLIProxyAPI 负责转换 OpenAI
  兼容客户端请求。
- 支持 Step Explore（`step-explore`），包括审核通过账号的 30 天 Flash Pro
  赠送体验，该额度从同一个 Step Plan Credit 池扣减。
- Step Plan 配额、额度桶、重置时间与订阅信息。
- 按凭证并发控制和模型排除。
- 被动插件资源与内嵌 OMC 声明。

## 环境要求

- CLIProxyAPI `v8.1.15` 或更新版本，并启用动态插件。
- 具有有效 Step Plan 或可用额度的 StepCode 账号。
- 仅从源码构建时需要 Go `1.27.5+` 和 `CGO_ENABLED=1`。

## 安装

从 GitHub Release 安装，或把插件加入 CPA 插件目录：

```yaml
plugins:
  enabled: true
  dir: /path/to/plugins
  configs:
    omc-stepcode-oauth:
      enabled: true
```

在面板中打开 `Step Plan` 或 `Step Plan Oversea` OAuth 卡片。也可以把 StepCode
`~/.stepcode/auth.json` 中的 `step` 条目作为 `stepcode` 凭据导入。登录、验证、
额度和故障排查细节见 [docs/USAGE.md](docs/USAGE.md)。

推送 `v*` 标签后，GitHub Actions 会创建 release。

## 配置

| 字段 | 类型 | 默认值 | 取值 |
| --- | --- | --- | --- |
| `site` | enum | `step_plan` | `step_plan`、`step_plan_oversea` |
| `max_concurrency` | integer | `3` | 每凭证 1–100 个并发请求 |
| `app_version` | string | `1.4.2` | 上游收到的 StepCode 客户端版本 |
| `cli_version` | string | `1.4.2` | 上游收到的 StepCode CLI 版本 |
| `exclude_models` | array | `[]` | 不参与路由的模型 ID |

`site` 是登录请求未指定入口时使用的默认配置。`max_concurrency` 限制每个凭证的
并发请求数，`exclude_models` 则让选定的模型 ID 不参与 CPA 路由。

## 模型与路由

已登录账号以实时模型列表为准；内置目录仅在未登录或实时发现不可用时兜底。
TTS、ASR 和实时音频等非对话模型会被刻意过滤。

只有 Step 的模型列表为当前账号返回 `step-explore` 时，插件才会发布该模型，因此
没有相应权益的账号不会看到无法调用的模型。赠送额度与账号内其他额度使用相同的
凭据、端点和 Step Plan Credit 池。

## 请求

请求使用 Anthropic Messages 协议发往所选配置的 `/v1/messages` 端点。
CLIProxyAPI 负责转换 OpenAI 兼容客户端请求与响应，因此现有 OpenAI 客户端无需
针对插件做额外修改。插件同时支持流式与非流式回复。

StepCode 未提供可验证的 token 计数端点，因此插件返回“不支持”，而不是提供估算值。

插件使用与模型请求相同的凭据读取 `{profile}/v1/usage`。面板展示套餐名称以及
Step 返回的每个额度桶，包括订阅、充值和赠送额度，并显示剩余额度、重置时间
和到期时间。

## 开发

插件实现位于 [`go/`](go/)。模块下载完成后，测试无需网络：

```sh
cd go
go mod download
GOPROXY=off GOSUMDB=off go test ./...
GOPROXY=off GOSUMDB=off go vet ./...
```

为当前机器构建原生库：

```sh
cd go
CGO_ENABLED=1 go build -buildmode=c-shared -o ../build/omc-stepcode-oauth.so .
```

macOS 使用 `.dylib`，Windows 使用 `.dll`。`build/` 已被 Git 忽略。

推送 tag 时，release workflow 构建以下产物：

```text
omc-stepcode-oauth_<version>_linux_amd64.zip
omc-stepcode-oauth_<version>_linux_arm64.zip
omc-stepcode-oauth_<version>_darwin_amd64.zip
omc-stepcode-oauth_<version>_darwin_arm64.zip
omc-stepcode-oauth_<version>_windows_amd64.zip
omc-stepcode-oauth_<version>_windows_arm64.zip
checksums.txt
omc-stepcode-oauth.omc.json
```

每个压缩包根目录包含正确命名的 `omc-stepcode-oauth.so`、
`omc-stepcode-oauth.dylib` 或 `omc-stepcode-oauth.dll`。`checksums.txt` 覆盖所有
压缩包。`omc-stepcode-oauth.omc.json` 是公开描述声明；插件发布与内嵌的是同一份
字节。

提交规范、测试要求和生态开发标准见 [CONTRIBUTING.md](CONTRIBUTING.md)。

## 项目结构

```text
assets/logo.png          插件商店标识
assets/stepcode-logo.png README 使用的 StepCode 标志
go/                      Go/cgo 插件实现与测试
go/assets/               内嵌标识与 omc.json 声明
docs/USAGE.md            运维安装与使用指南
.github/workflows/       构建与发布工作流
```

Go 实现是独立代码。协议来源记录在 [NOTICE.md](NOTICE.md)。

## 许可证

[MIT](LICENSE)
