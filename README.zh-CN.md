<p align="center">
  <img src="assets/logo.png" width="96" height="96" alt="OMC StepCode OAuth 标识">
</p>

<h1 align="center">OMC StepCode OAuth</h1>

<p align="center">
  <a href="https://github.com/WizisCool/oh-my-cpa">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/WizisCool/oh-my-cpa/main/web/src/assets/brand/omc-wordmark-dark.svg">
      <img src="https://raw.githubusercontent.com/WizisCool/oh-my-cpa/main/web/src/assets/brand/omc-wordmark-light.svg" alt="Oh-My-CPA" height="22">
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

OMC StepCode OAuth 为 CLIProxyAPI 增加 `stepcode` provider。插件复用 StepCode 浏览器登录后保存的 API Key，发现账号可用对话模型，执行 Anthropic Messages 请求，并读取 Step Plan 额度接口。

插件支持两个登录入口：

| 配置 | 登录入口 | API 主机 |
| --- | --- | --- |
| Step Plan（国内） | `step_plan` | `https://api.stepfun.com` |
| Step Plan Oversea（海外） | `step_plan_oversea` | `https://api.stepfun.ai` |

## 功能

- 使用与 StepCode 相同的浏览器 OAuth 云轮询流程。
- 导入现有 StepCode `auth.json` 凭据。
- 内置静态兜底模型目录，并按账号实时发现模型。
- Anthropic Messages 执行，支持流式与非流式；CLIProxyAPI 负责转换 OpenAI 兼容客户端请求。
- 支持 Step Explore（`step-explore`），包括审核通过账号的 30 天 Flash Pro 赠送体验，该额度从同一个 Step Plan Credit 池扣减。
- Step Plan 配额、额度桶、重置时间与订阅信息。
- 按凭证并发控制和模型排除。
- 被动插件资源与内嵌 OMC 声明。

## 环境要求

- CLIProxyAPI `v8.1.15` 或更新版本，并启用动态插件。
- 具有有效 Step Plan 或可用额度的 StepCode 账号。
- 仅从源码构建时需要 Go `1.27.1+` 和 `CGO_ENABLED=1`。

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

在面板中打开 `Step Plan` 或 `Step Plan Oversea` OAuth 卡片。也可以把 StepCode `~/.stepcode/auth.json` 中的 `step` 条目作为 `stepcode` 凭据导入。

## 配置

| 字段 | 类型 | 默认值 | 取值 |
| --- | --- | --- | --- |
| `site` | enum | `step_plan` | `step_plan`、`step_plan_oversea` |
| `max_concurrency` | integer | `3` | 每凭证 1–100 个并发请求 |
| `app_version` | string | `1.4.2` | 上游收到的 StepCode 客户端版本 |
| `cli_version` | string | `1.4.2` | 上游收到的 StepCode CLI 版本 |
| `exclude_models` | array | `[]` | 不参与路由的模型 ID |

## 开发

实现位于 [`go/`](go/)。

```sh
cd go
go mod download
GOPROXY=off GOSUMDB=off go test ./...
GOPROXY=off GOSUMDB=off go vet ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o ../build/omc-stepcode-oauth.so .
```

macOS 使用 `.dylib`，Windows 使用 `.dll`。`build/` 已被 Git 忽略。

推送 `v*` 标签后，GitHub Actions 会构建 6 个平台压缩包、`checksums.txt` 和公开声明文件 `omc-stepcode-oauth.omc.json`。

## 项目结构

```text
assets/logo.png      插件商店标识
go/                  Go/cgo 实现与测试
go/assets/           内嵌标识与 OMC 声明
docs/USAGE.md        安装与运维指南
.github/workflows/   构建与发布工作流
```

## 许可证

[MIT](LICENSE)
