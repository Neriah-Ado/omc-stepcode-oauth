# Contributing to OMC StepCode OAuth

`omc-stepcode-oauth` is part of the [Oh-My-CPA](https://github.com/WizisCool/oh-my-cpa) ecosystem. It brings StepCode client credentials and Step Plan quota into CLIProxyAPI.

## Local development

Prerequisites:

- Go 1.27.1+ with `CGO_ENABLED=1`
- `gcc` or an equivalent C toolchain
- Python 3 for release tooling

```bash
cd go
go mod download
GOPROXY=off GOSUMDB=off go test ./...
GOPROXY=off GOSUMDB=off go vet ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o ../build/omc-stepcode-oauth.so .
```

Use `.dylib` on macOS and `.dll` on Windows.

## Commit guidelines

Commits follow the Oh-My-CPA Conventional Commits style:

```text
<type>(<scope>): <imperative subject>
```

Recommended scopes: `auth`, `models`, `executor`, `quota`, `registry`, `readme`, `tooling`, `release`.

For non-trivial changes, record:

1. Why the change is needed.
2. What changed.
3. What was intentionally excluded.
4. How the change was verified.

## Quality standards

- Keep unit tests offline and hermetic.
- Do not add live network calls to tests.
- Do not commit API keys, refresh tokens, or StepCode auth files.
- Model IDs used for CPA routing must be lowercase.
- Keep English and Chinese documentation in sync.

## Security

Never commit access tokens, refresh tokens, credential files, or API keys. Report security issues privately through GitHub Security Advisories.
