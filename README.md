<p align="center">
  <img src="assets/logo.png" width="96" height="96" alt="OMC StepCode OAuth logo">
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
  StepCode client credentials and plan quota for
  <a href="https://github.com/router-for-me/CLIProxyAPI">CLIProxyAPI</a>
  and <a href="https://github.com/WizisCool/oh-my-cpa">Oh-My-CPA</a>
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

OMC StepCode OAuth adds a `stepcode` provider to CLIProxyAPI. It reuses the API key stored by the StepCode client after browser sign-in, discovers the account's chat models, executes Anthropic Messages requests, and reads the Step Plan usage endpoint.

The plugin supports two login entries:

| Profile | Login entry | API host |
| --- | --- | --- |
| Step Plan (China) | `step_plan` | `https://api.stepfun.com` |
| Step Plan Oversea | `step_plan_oversea` | `https://api.stepfun.ai` |

## Features

- Browser OAuth through the same cloud-polled flow used by StepCode.
- Import of an existing StepCode `auth.json` credential.
- Static fallback catalog and live per-account model discovery.
- Anthropic Messages execution with streaming and non-streaming support; CLIProxyAPI translates OpenAI-compatible client requests.
- Step Explore (`step-explore`) support for approved accounts, including the gifted 30-day Flash Pro experience, which is drawn from the same Step Plan credit pool.
- Step Plan quota, credit buckets, reset time, and subscription metadata.
- Per-credential concurrency and model exclusions.
- Passive plugin resources and an embedded OMC declaration.

## Requirements

- CLIProxyAPI `v8.1.15` or newer with dynamic plugin support.
- A StepCode account with an active Step Plan or usable credits.
- Go `1.27.1+` with `CGO_ENABLED=1` only when building from source.

## Installation

Add the plugin from its GitHub release or install it into your CPA plugin directory:

```yaml
plugins:
  enabled: true
  dir: /path/to/plugins
  configs:
    omc-stepcode-oauth:
      enabled: true
```

Open the `Step Plan` or `Step Plan Oversea` OAuth card in the panel. You can also import the `step` entry from StepCode's `~/.stepcode/auth.json` as a `stepcode` credential.

## Configuration

| Field | Type | Default | Values |
| --- | --- | --- | --- |
| `site` | enum | `step_plan` | `step_plan`, `step_plan_oversea` |
| `max_concurrency` | integer | `3` | 1–100 requests per credential |
| `app_version` | string | `1.4.2` | StepCode client version sent upstream |
| `cli_version` | string | `1.4.2` | StepCode CLI version reported upstream |
| `exclude_models` | array | `[]` | Model ids hidden from routing |

## Development

The implementation lives in [`go/`](go/).

```sh
cd go
go mod download
GOPROXY=off GOSUMDB=off go test ./...
GOPROXY=off GOSUMDB=off go vet ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o ../build/omc-stepcode-oauth.so .
```

Use `.dylib` on macOS and `.dll` on Windows. `build/` is ignored by Git.

Pushing a `v*` tag builds six platform archives, `checksums.txt`, and the public `omc-stepcode-oauth.omc.json` declaration through GitHub Actions.

## Project structure

```text
assets/logo.png       Plugin store logo
go/                   Go/cgo implementation and tests
go/assets/            Embedded logo and OMC declaration
docs/USAGE.md         Installation and operations guide
.github/workflows/    Build and release workflow
```

## License

[MIT](LICENSE)
