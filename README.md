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

OMC StepCode OAuth adds a `stepcode` provider to CLIProxyAPI. It reuses the API
key stored by the StepCode client after browser sign-in, discovers the account's
chat models, executes Anthropic Messages requests, and reads the Step Plan usage
endpoint.

The plugin is developed and maintained as part of the
[Oh-My-CPA](https://github.com/WizisCool/oh-my-cpa) ecosystem, the self-hosted
control plane and usage console for CLIProxyAPI.

## Login and credentials

The plugin supports two login entries. The selected profile is stored with the
credential, so model, chat, and usage requests stay on the same regional API host.

| Profile | Login entry | API host |
| --- | --- | --- |
| Step Plan (China) | `step_plan` | `https://api.stepfun.com` |
| Step Plan Oversea | `step_plan_oversea` | `https://api.stepfun.ai` |

Browser sign-in uses the same cloud-polled OAuth flow as StepCode. You can also
import the `step` entry from StepCode's `~/.stepcode/auth.json` as a `stepcode`
credential. The plugin accepts both the wrapped StepCode shape and its own
`stepcode` credential shape.

## Features

- Browser OAuth through the same cloud-polled flow used by StepCode.
- Passport session refresh for browser-created credentials; API-key-only legacy credentials require reauthentication.
- Import of an existing StepCode `auth.json` credential.
- Static fallback catalog and live per-account model discovery.
- Anthropic Messages execution with streaming and non-streaming support;
  CLIProxyAPI translates OpenAI-compatible client requests.
- Step Explore (`step-explore`) support for approved accounts, including the
  gifted 30-day Flash Pro experience, which is drawn from the same Step Plan
  credit pool.
- Step Plan quota, credit buckets, reset time, and subscription metadata.
- Per-credential concurrency and model exclusions.
- Passive plugin resources and an embedded OMC declaration.

## Requirements

- CLIProxyAPI `v8.1.15` or newer with dynamic plugin support.
- A StepCode account with an active Step Plan or usable credits.
- Go `1.27.5+` with `CGO_ENABLED=1` only when building from source.

## Installation

Add the plugin from its GitHub release or install it into your CPA plugin
directory:

```yaml
plugins:
  enabled: true
  dir: /path/to/plugins
  configs:
    omc-stepcode-oauth:
      enabled: true
```

Open the `Step Plan` or `Step Plan Oversea` OAuth card in the panel. You can also
import the `step` entry from StepCode's `~/.stepcode/auth.json` as a `stepcode`
credential. See [docs/USAGE.md](docs/USAGE.md) for sign-in, verification, quota,
and troubleshooting details.

Releases are created by GitHub Actions whenever a `v*` tag is pushed.

## Configuration

| Field | Type | Default | Values |
| --- | --- | --- | --- |
| `site` | enum | `step_plan` | `step_plan`, `step_plan_oversea` |
| `max_concurrency` | integer | `3` | 1–100 requests per credential |
| `app_version` | string | `1.4.2` | StepCode client version sent upstream |
| `cli_version` | string | `1.4.2` | StepCode CLI version reported upstream |
| `exclude_models` | array | `[]` | Model ids hidden from routing |

`site` is the fallback login profile when a login request does not name an entry.
`max_concurrency` limits simultaneous requests per credential, while
`exclude_models` keeps selected model ids out of CPA routing.

## Models and routing

The live model list is authoritative for an authenticated account. The shipped
catalog is used only before sign-in or when live discovery is unavailable.
Non-chat models such as TTS, ASR, and realtime audio are intentionally filtered
out.

`step-explore` is advertised only when Step's model list returns it for the
authenticated account, so an account without the entitlement never sees a model
it cannot call. The gifted allowance uses the same credential, endpoint, and
Step Plan credit pool as the rest of the account.

## Requests

Requests go to the selected profile's `/v1/messages` endpoint using the
Anthropic Messages protocol. CLIProxyAPI translates OpenAI-compatible client
requests and responses, so existing OpenAI clients continue to work without
plugin-specific changes. Both streamed and non-streamed replies are supported.

StepCode does not expose a verified token-count endpoint, so the plugin reports
token counting as unsupported instead of returning an estimate.

The plugin reads `{profile}/v1/usage` with the same credential used for model
requests. The panel shows the plan name and every credit bucket Step returns,
including subscription, top-up, and gifted buckets, with each bucket's remaining
amount, reset time, and expiry.

## Development

The plugin implementation lives in [`go/`](go/). Tests run without network access
after modules are downloaded:

```sh
cd go
go mod download
GOPROXY=off GOSUMDB=off go test ./...
GOPROXY=off GOSUMDB=off go vet ./...
```

A local native build for the current machine:

```sh
cd go
CGO_ENABLED=1 go build -buildmode=c-shared -o ../build/omc-stepcode-oauth.so .
```

Use `.dylib` on macOS and `.dll` on Windows. `build/` is ignored by git.

The release workflow builds these artifacts from a tag:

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

Each archive contains the correctly named `omc-stepcode-oauth.so`,
`omc-stepcode-oauth.dylib` or `omc-stepcode-oauth.dll` at its root.
`checksums.txt` covers every archive. `omc-stepcode-oauth.omc.json` is the public
description declaration; the bytes it publishes are the same bytes the plugin
embeds and serves.

See [CONTRIBUTING.md](CONTRIBUTING.md) for commit conventions, test expectations,
and ecosystem development standards.

## Project layout

```text
assets/logo.png           Plugin store logo
assets/stepcode-logo.png  StepCode mark used by the README
go/                       Go/cgo plugin implementation and tests
go/assets/                Embedded logo and the omc.json declaration
docs/USAGE.md             Operator installation and usage guide
.github/workflows/        Build and release workflow
```

The Go implementation is independent. Protocol provenance is recorded in
[NOTICE.md](NOTICE.md).

## License

[MIT](LICENSE)
